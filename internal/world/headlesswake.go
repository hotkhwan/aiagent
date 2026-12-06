// internal/world/headlesswake.go
//
// Headless wake (serve --wake=headless, off by default): a Claude Code session
// that no process holds is woken as a `claude -p` stream-json process, owned by
// a wake host (headlesshost.go) that runs in aiagent's own tmux server, not as
// this service's child. Each web message is one stream-json user line; each
// permission question and AskUserQuestion arrives as a can_use_tool request and
// is shown on the web and in the app as the session's prompt; stop, model and
// mode are control requests. Nothing is typed and no screen is read. The
// replies reach the web through the session's transcript, which the CLI
// appends as in a terminal.
//
// This file is the service's side: it starts hosts and talks to them over
// their unix sockets. A service restart loses nothing: the hosts, their
// sockets and their CLIs keep running, and the new service finds them.
//
// Never two writers on one session (Claude Code 2.1.325 lets a terminal
// `claude --resume` open a session a -p process still holds, measured):
//   - one host per session: its flock on <state>/headless/<id>.lock;
//   - no start while another live process holds the session (its entry in
//     <home>/.claude/sessions);
//   - handover and idle close, done by the host (headlesshost.go).
//
// docs/maintainers/0001-session-wake-design.md has the measurements and the plan.
package world

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// headlessStartWait bounds a Start's wait for the host's socket.
const headlessStartWait = 20 * time.Second

// codeHeadlessStart: the headless wake could not start (for example a CLI too
// old for its flags); the caller falls back to the tmux relay.
const codeHeadlessStart = "AIAGENT_HEADLESS_START"

// HeadlessWake starts and reaches the wake hosts. A nil *HeadlessWake is off.
type HeadlessWake struct {
	Bin      string // the claude CLI
	Home     string // whose ~/.claude/sessions shows other holders
	StateDir string // <state>/headless holds locks, sockets and woken marks
	Uploads  string // the service's upload folder: pictures named in a message are attached
	// Launch starts a host with argv in dir (the collector's tmux, or a test's
	// goroutine). Exe is the aiagent binary argv starts with.
	Launch func(sid, dir string, argv []string) error
	Exe    string
	// Watch and IdleFor are handed to each host (0: its defaults).
	Watch   time.Duration
	IdleFor time.Duration
	// StartWait bounds a Start (0: headlessStartWait).
	StartWait time.Duration
}

// NewHeadlessWake makes the wake hub for the CLI bin, the home whose sessions
// it wakes, and the service's state dir.
func NewHeadlessWake(bin, home, stateDir string) *HeadlessWake {
	exe, _ := os.Executable()
	return &HeadlessWake{Bin: bin, Home: home, StateDir: stateDir, Exe: exe,
		Uploads: filepath.Join(stateDir, "uploads")}
}

func (h *HeadlessWake) dir() string { return headlessDir(h.StateDir) }

// call sends one request to sid's host. No socket file: no dial.
func (h *HeadlessWake) call(sid string, req hostReq) (*hostReply, error) {
	if !sessionUUIDRE.MatchString(sid) {
		return nil, errors.New("not a session id")
	}
	sock := hostSock(h.StateDir, sid)
	if _, err := os.Stat(sock); err != nil {
		return nil, err
	}
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	wait := 2 * time.Second
	if req.Op == "control" {
		wait = headlessCtlWait + 2*time.Second
	}
	_ = conn.SetDeadline(time.Now().Add(wait))
	b, _ := json.Marshal(req)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var rep hostReply
	if err := json.Unmarshal(line, &rep); err != nil {
		return nil, err
	}
	return &rep, nil
}

// state is sid's host state, nil when no host answers.
func (h *HeadlessWake) state(sid string) *hostState {
	if h == nil {
		return nil
	}
	rep, err := h.call(sid, hostReq{Op: "state"})
	if err != nil || rep.State == nil {
		return nil
	}
	return rep.State
}

// live is sid's host state when it takes messages.
func (h *HeadlessWake) live(sid string) *hostState {
	st := h.state(sid)
	if st == nil || st.Closing != "" || !st.Ready {
		return nil
	}
	return st
}

// Start wakes sid headless in dir, with the model and permission mode the
// session last had, or does nothing when a host already has it. A failure to
// start at all is an APIError with code codeHeadlessStart.
func (h *HeadlessWake) Start(sid, dir, model, mode string) error {
	// The id becomes an argument of the CLI; nothing but a session id may.
	if !sessionUUIDRE.MatchString(sid) {
		return ErrConflict("Claude Code เปิดต่อ session รหัสนี้ไม่ได้")
	}
	if h.live(sid) != nil {
		return nil
	}
	if heldByOther(h.Home, sid, 0) {
		return errHeldElsewhere()
	}
	if !hostModelRE.MatchString(model) {
		model = ""
	}
	if !hostModes[mode] {
		mode = ""
	}
	if err := os.MkdirAll(h.dir(), 0o700); err != nil {
		return err
	}
	ended := hostEnded(h.StateDir, sid)
	_ = os.Remove(ended)
	argv := []string{h.Exe, "wake-host", "--sid", sid, "--dir", dir, "--state", h.StateDir, "--home", h.Home, "--bin", h.Bin}
	if model != "" {
		argv = append(argv, "--model", model)
	}
	if mode != "" {
		argv = append(argv, "--mode", mode)
	}
	if h.Watch > 0 {
		argv = append(argv, "--watch", h.Watch.String())
	}
	if h.IdleFor > 0 {
		argv = append(argv, "--idle", h.IdleFor.String())
	}
	if err := h.Launch(sid, dir, argv); err != nil {
		return &APIError{statusShown, codeHeadlessStart, "เปิด session ต่อไม่สำเร็จ: " + err.Error()}
	}
	wait := h.StartWait
	if wait <= 0 {
		wait = headlessStartWait
	}
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if st := h.live(sid); st != nil && st.Ready {
			// the woken mark: the CLI marks the transcript as SDK-started from
			// now on, and the session must still count as the owner's
			// (relay.go sdkStarted)
			_ = os.WriteFile(filepath.Join(h.dir(), sid+".woken"), nil, 0o600)
			return nil
		}
		if b, err := os.ReadFile(ended); err == nil {
			return &APIError{statusShown, codeHeadlessStart, "เปิด session ต่อไม่สำเร็จ: " + truncateRunes(Redact(string(b)), 200)}
		}
	}
	return &APIError{statusShown, codeHeadlessStart, "เปิด session ต่อไม่ทันเวลา"}
}

// heldElsewhere: the session is open in Claude Code on the computer. Said
// without asking the person to do anything there.
const heldElsewhere = "session นี้กำลังเปิดใช้อยู่บนคอมพิวเตอร์ ข้อความจะรอและส่งให้เองเมื่อหน้านั้นปิด"

// errHeldElsewhere: the session is open in Claude Code on the computer; a
// message for it waits in the outbox (isRelayBusy).
func errHeldElsewhere() error { return &APIError{409, codeHeldElsewhere, heldElsewhere} }

const codeHeldElsewhere = "AIAGENT_HELD_ELSEWHERE"

func isHeld(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == codeHeldElsewhere
}

// isHeadlessStart: err says the headless wake did not start at all.
func isHeadlessStart(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == codeHeadlessStart
}

// Live reports a host that takes messages for sid.
func (h *HeadlessWake) Live(sid string) bool { return h.live(sid) != nil }

// Busy reports a turn in progress.
func (h *HeadlessWake) Busy(sid string) bool {
	st := h.live(sid)
	return st != nil && st.Busy
}

// Pid is the host's CLI process, 0 when none.
func (h *HeadlessWake) Pid(sid string) int {
	if st := h.state(sid); st != nil {
		return st.Pid
	}
	return 0
}

// Owns: pid is the CLI a host runs for sid (its registry entry says
// "sdk-cli", and it is still the owner's session).
func (h *HeadlessWake) Owns(sid string, pid int) bool {
	st := h.state(sid)
	return st != nil && st.Pid == pid
}

// Woke reports a session this service has woken headless, even before a
// restart.
func (h *HeadlessWake) Woke(sid string) bool {
	if h == nil || !sessionUUIDRE.MatchString(sid) {
		return false
	}
	_, err := os.Stat(filepath.Join(h.dir(), sid+".woken"))
	return err == nil
}

// Ended says why sid's last host ended ("" while running or never run).
func (h *HeadlessWake) Ended(sid string) string {
	if h.live(sid) != nil {
		return ""
	}
	b, _ := os.ReadFile(hostEnded(h.StateDir, sid))
	return string(b)
}

// do sends one request and turns a refusal into the error the web shows.
func (h *HeadlessWake) do(sid string, req hostReq, failed string) error {
	rep, err := h.call(sid, req)
	if err != nil {
		return &APIError{statusShown, "AIAGENT_WAKE_SEND", failed + " ลองอีกครั้ง"}
	}
	if !rep.OK {
		return &APIError{statusShown, "AIAGENT_WAKE_SEND", failed + ": " + truncateRunes(Redact(rep.Err), 200)}
	}
	return nil
}

// Send hands text to sid as a user turn, with the uploaded pictures it names
// attached. A turn in progress takes it next, as a terminal queues what is
// typed meanwhile.
func (h *HeadlessWake) Send(sid, text string) error {
	line := strings.TrimSpace(string(streamUserContentLine(text, h.pictures(text))))
	return h.do(sid, hostReq{Op: "send", Line: json.RawMessage(line)}, "ส่งข้อความเข้า session ไม่สำเร็จ")
}

// picturePath is an uploaded picture's path in a message (http.go uploadName).
var picturePath = regexp.MustCompile(`/\S*/[0-9]{8}-[0-9]{6}-[0-9a-f]{16}\.(png|jpg|gif|webp)\b`)

// headlessPicMax is the largest picture sent inline; a bigger one stays a path
// the agent opens itself.
const headlessPicMax = 3 << 20

// pictures reads the pictures text names from the upload folder, nothing else.
func (h *HeadlessWake) pictures(text string) []streamImage {
	var out []streamImage
	seen := map[string]bool{}
	for _, m := range picturePath.FindAllStringSubmatch(text, 8) {
		p := filepath.Clean(m[0])
		if seen[p] || h.Uploads == "" || filepath.Dir(p) != filepath.Clean(h.Uploads) {
			continue
		}
		seen[p] = true
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > headlessPicMax {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		mt := "image/" + m[1]
		if m[1] == "jpg" {
			mt = "image/jpeg"
		}
		out = append(out, streamImage{MediaType: mt, Data: base64.StdEncoding.EncodeToString(b)})
	}
	return out
}

// Prompt is sid's open question: AskUserQuestion as the web's ask dialog with
// every question, any other tool as Yes/No. Its text came from the session and
// is shown, never executed.
func (h *HeadlessWake) Prompt(sid string) *Prompt {
	st := h.live(sid)
	if st == nil || st.Perm == nil {
		return nil
	}
	return permPrompt(st.Perm)
}

func permPrompt(p *hostPerm) *Prompt {
	if p.Tool == "AskUserQuestion" {
		if qs := askQuestionsFromInput(p.Input); len(qs) > 0 {
			return askPrompt(qs)
		}
	}
	q := "Claude ขอใช้ " + p.Tool
	if p.Description != "" {
		q += ": " + p.Description
	}
	return &Prompt{Question: q, Options: []PromptOption{
		{N: 1, Label: "Yes", Detail: clip(Redact(string(p.Input)), channelTextMax)},
		{N: 2, Label: "No"},
	}}
}

// HasPrompt reports an open question on sid.
func (h *HeadlessWake) HasPrompt(sid string) bool { return h.Prompt(sid) != nil }

// Answer sends the owner's pick on sid's question: 1 allow, 2 deny; on an
// AskUserQuestion of one question, the option picked (as the phone sends it).
func (h *HeadlessWake) Answer(sid string, n int) error {
	st := h.live(sid)
	if st == nil || st.Perm == nil {
		return ErrConflict("agent ไม่ได้ถามอะไรอยู่แล้ว")
	}
	if p := permPrompt(st.Perm); p.Ask != nil {
		req, err := p.Ask.optionAnswer(n)
		if err != nil {
			return err
		}
		return h.AnswerAsk(sid, req)
	}
	if n != 1 && n != 2 {
		return ErrBadRequest("ตอบได้แค่ 1 (Yes) หรือ 2 (No)")
	}
	return h.do(sid, hostReq{Op: "answer", RequestID: st.Perm.RequestID, Allow: n == 1}, "ส่งคำตอบไม่สำเร็จ")
}

// chatInstead is what the agent is told when the owner picks "Chat about this".
const chatInstead = "The user chose to chat about this instead of answering. Ask them what they would like to discuss."

// AnswerAsk answers sid's AskUserQuestion with the page's whole answer.
func (h *HeadlessWake) AnswerAsk(sid string, req AskRequest) error {
	st := h.live(sid)
	if st == nil || st.Perm == nil || st.Perm.Tool != "AskUserQuestion" {
		return ErrConflict("agent ไม่ได้ถามอะไรอยู่แล้ว")
	}
	if req.Chat {
		return h.do(sid, hostReq{Op: "answer", RequestID: st.Perm.RequestID, Message: chatInstead}, "ส่งคำตอบไม่สำเร็จ")
	}
	in, err := askAnswerInput(st.Perm.Input, req)
	if err != nil {
		return err
	}
	return h.do(sid, hostReq{Op: "answer", RequestID: st.Perm.RequestID, Allow: true, Input: in}, "ส่งคำตอบไม่สำเร็จ")
}

// Interrupt stops the turn in progress, as Esc does; an open question is
// refused first.
func (h *HeadlessWake) Interrupt(sid string) error {
	return h.do(sid, hostReq{Op: "control", Subtype: "interrupt"}, "หยุดงานไม่สำเร็จ")
}

// SetModel switches sid's model, as /model does.
func (h *HeadlessWake) SetModel(sid, model string) error {
	return h.do(sid, hostReq{Op: "control", Subtype: "set_model", Model: model}, "เปลี่ยนโมเดลไม่สำเร็จ")
}

// headlessModeCycle is Shift+Tab's order in a terminal; a mode outside it
// (bypass, dontAsk) goes back to the default.
var headlessModeCycle = []string{"default", "acceptEdits", "plan", "auto"}

// headlessModeShown is each mode as sessionmode.go's footer reading names it,
// and the footer Claude Code prints for it.
var headlessModeShown = map[string][2]string{
	"default":     {"", "? for shortcuts"},
	"acceptEdits": {"accept-edits", "⏵⏵ accept edits on"},
	"plan":        {"plan", "⏸ plan mode on"},
	"auto":        {"auto", "⏵⏵ auto mode on"},
}

// CycleMode moves sid to the next permission mode, as Shift+Tab does, and
// returns it the way CycleMode does for a pane.
func (h *HeadlessWake) CycleMode(sid string) (mode, footer string, err error) {
	st := h.live(sid)
	if st == nil {
		return "", "", ErrConflict("session นี้ไม่ได้ทำงานอยู่")
	}
	next := "default"
	for i, m := range headlessModeCycle {
		if m == orStr(st.Mode, "default") {
			next = headlessModeCycle[(i+1)%len(headlessModeCycle)]
		}
	}
	if err := h.do(sid, hostReq{Op: "control", Subtype: "set_permission_mode", Mode: next}, "สลับโหมดไม่สำเร็จ"); err != nil {
		return "", "", err
	}
	s := headlessModeShown[next]
	return s[0], s[1], nil
}

// Stop lets sid's wake go: an open question is refused, a turn interrupted,
// and the CLI closes. The next message wakes it again.
func (h *HeadlessWake) Stop(sid string) error {
	return h.do(sid, hostReq{Op: "stop", Why: "stopped from the web"}, "หยุด session ไม่สำเร็จ")
}

// askQuestionsFromInput reads an AskUserQuestion tool input as the dialog's
// questions, as pendingAsk does from the transcript.
func askQuestionsFromInput(input json.RawMessage) []AskQuestion {
	b, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": "x", "name": "AskUserQuestion", "input": input}}}})
	return pendingAsk([][]byte{b})
}

// lastPermissionMode is the permission mode a transcript's last user line
// records ("" when none does), read from its last 512 KB.
func lastPermissionMode(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	const tail = 512 << 10
	if fi, err := f.Stat(); err == nil && fi.Size() > tail {
		_, _ = f.Seek(fi.Size()-tail, 0)
	}
	b, _ := io.ReadAll(io.LimitReader(f, tail))
	m := permissionModeRE.FindAllSubmatch(b, -1)
	if len(m) == 0 {
		return ""
	}
	return string(m[len(m)-1][1])
}

var permissionModeRE = regexp.MustCompile(`"permissionMode":"([A-Za-z]+)"`)

// wakeHostName is the private tmux session a wake host runs in.
func wakeHostName(sid string) string { return "aiagent-host-" + shortID(sid) }

// LaunchWakeHost starts a wake host in the service's tmux server, which runs
// outside the service's systemd sandbox (aiagent-tmux@), as runInTmux does for
// `claude --bg`. The pane's only process is the host: when it ends, the tmux
// session ends with it. A pane left from a host that no longer answers is
// closed first.
func (c *Collector) LaunchWakeHost(sid, dir string, argv []string) error {
	ctx := context.Background()
	name := wakeHostName(sid)
	_, _ = c.tmux(ctx, "kill-session", "-t", "="+name)
	args := append([]string{"new-session", "-d", "-s", name, "-c", dir}, argv...)
	if out, err := c.tmux(ctx, args...); err != nil {
		return errors.New("tmux: " + attachReason(out+"\n"+err.Error()))
	}
	return nil
}
