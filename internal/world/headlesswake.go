// internal/world/headlesswake.go
//
// Headless wake (serve --wake=headless, off by default): a Claude Code session
// that no process holds is woken as
//
//	claude -p --resume <id> --input-format stream-json --output-format stream-json
//	       --verbose --permission-prompt-tool stdio
//
// started by this service, with stdin kept open. Each web message is one
// stream-json user line; each permission question arrives on stdout as a
// can_use_tool control_request and is shown on the web and in the app as the
// session's prompt; the owner's pick goes back as the control_response. Nothing
// is typed and no screen is read. The replies reach the web through the
// session's transcript, which the CLI appends as in a terminal.
//
// Never two writers on one session (Claude Code 2.1.325 lets a terminal
// `claude --resume` open a session a -p process still holds, measured):
//   - one wake per session in this process (runs), and an flock on
//     <state>/headless/<id>.lock across aiagent processes sharing a state dir;
//   - no start while another live process holds the session (its entry in
//     <home>/.claude/sessions);
//   - handover: a watcher looks at that registry every Watch; once any other
//     process holds the session (the owner's terminal, a daemon job), the wake
//     denies an open question, interrupts a turn in progress, closes stdin and
//     lets go. The terminal then has the session to itself, history included.
//   - an idle wake (no turn, no question for IdleFor) closes too, so finished
//     sessions do not keep processes.
//
// docs/maintainers/0001-session-wake-design.md has the measurements and the plan.
package world

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const (
	headlessWatch   = 2 * time.Second
	headlessIdleFor = 15 * time.Minute
	headlessStopFor = 10 * time.Second
)

// HeadlessWake runs and reaches the headless wakes. A nil *HeadlessWake is off.
type HeadlessWake struct {
	Bin      string // the claude CLI
	Home     string // whose ~/.claude/sessions shows other holders
	StateDir string // <state>/headless holds the locks and the woken marks
	// Watch is how often a wake looks for another holder; IdleFor is how long
	// an idle wake stays.
	Watch   time.Duration
	IdleFor time.Duration

	newCmd func(name string, args ...string) *exec.Cmd

	mu    sync.Mutex
	runs  map[string]*wakeRun
	ended map[string]string
	seq   int
}

type wakePermission struct {
	requestID   string
	toolName    string
	description string
	input       json.RawMessage
}

type wakeRun struct {
	sid   string
	cmd   *exec.Cmd
	lock  *os.File
	done  chan struct{}
	stdin io.WriteCloser

	// guarded by HeadlessWake.mu
	busy    bool
	perm    *wakePermission
	last    time.Time
	closing string
}

// NewHeadlessWake makes the wake hub for the CLI bin, the home whose sessions
// it wakes, and the service's state dir.
func NewHeadlessWake(bin, home, stateDir string) *HeadlessWake {
	return &HeadlessWake{Bin: bin, Home: home, StateDir: stateDir,
		Watch: headlessWatch, IdleFor: headlessIdleFor, newCmd: exec.Command,
		runs: map[string]*wakeRun{}, ended: map[string]string{}}
}

func (h *HeadlessWake) dir() string { return filepath.Join(h.StateDir, "headless") }

// Start wakes sid headless in dir, or does nothing when this hub already has
// it running.
func (h *HeadlessWake) Start(sid, dir string) error {
	// The id becomes an argument of the CLI; nothing but a session id may.
	if !sessionUUIDRE.MatchString(sid) {
		return ErrConflict("Claude Code เปิดต่อ session รหัสนี้ไม่ได้")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.runs[sid]; ok {
		return nil
	}
	if h.heldByOther(sid, 0) {
		return ErrConflict("session นี้เปิดอยู่ใน Claude Code อีกที่ (เทอร์มินัลหรือ VS Code) จึงทำต่อจากที่นี่ไม่ได้ ให้ปิดที่นั่นก่อน หรือส่งจากที่นั่น")
	}
	if err := os.MkdirAll(h.dir(), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(h.dir(), sid+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return ErrConflict("session นี้กำลังถูกปลุกโดย aiagent อีกตัวในเครื่องนี้")
	}
	cmd := h.newCmd(h.Bin, "-p", "--resume", sid,
		"--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--permission-prompt-tool", "stdio")
	cmd.Dir = dir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		lock.Close()
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		lock.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		lock.Close()
		return &APIError{statusShown, "AIAGENT_RESUME_FAILED", "เปิด session ต่อไม่สำเร็จ: " + err.Error()}
	}
	// the woken mark: the CLI marks the transcript as SDK-started from now on,
	// and the session must still count as the owner's (relay.go sdkStarted)
	_ = os.WriteFile(filepath.Join(h.dir(), sid+".woken"), nil, 0o600)
	r := &wakeRun{sid: sid, cmd: cmd, lock: lock, done: make(chan struct{}), stdin: stdin, last: time.Now()}
	h.runs[sid] = r
	delete(h.ended, sid)
	go h.read(r, stdout)
	go h.watch(r)
	return nil
}

// read handles the CLI's stdout until it ends, then lets the session go.
func (h *HeadlessWake) read(r *wakeRun, stdout io.Reader) {
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		ev, err := parseStreamLine(sc.Bytes())
		if err != nil {
			continue
		}
		switch {
		case ev.Type == "result":
			h.mu.Lock()
			r.busy, r.last = false, time.Now()
			h.mu.Unlock()
		case ev.Type == "control_request" && ev.Request != nil && ev.Request.Subtype == "can_use_tool":
			h.mu.Lock()
			r.perm = &wakePermission{requestID: ev.RequestID, toolName: clip(ev.Request.ToolName, 80),
				description: clip(ev.Request.Description, channelTextMax), input: ev.Request.Input}
			h.mu.Unlock()
		case ev.Type == "control_request":
			h.write(r, controlErrorLine(ev.RequestID, "not supported by aiagent"))
		}
	}
	_ = r.cmd.Wait()
	h.mu.Lock()
	why := r.closing
	if why == "" {
		why = "exited"
	}
	h.ended[r.sid] = why
	if h.runs[r.sid] == r {
		delete(h.runs, r.sid)
	}
	h.mu.Unlock()
	r.lock.Close() // releases the flock
	close(r.done)
}

// watch hands the session over to another holder, and closes an idle wake.
func (h *HeadlessWake) watch(r *wakeRun) {
	t := time.NewTicker(h.Watch)
	defer t.Stop()
	for {
		select {
		case <-r.done:
			return
		case <-t.C:
		}
		h.mu.Lock()
		pid := r.cmd.Process.Pid
		idle := !r.busy && r.perm == nil && time.Since(r.last) > h.IdleFor
		h.mu.Unlock()
		switch {
		case h.heldByOther(r.sid, pid):
			h.stop(r, "handover: another Claude Code opened the session")
			return
		case idle:
			h.stop(r, "idle")
			return
		}
	}
}

// stop lets the session go cleanly: deny an open question, interrupt a turn,
// close stdin, and kill only a CLI that does not end within headlessStopFor.
func (h *HeadlessWake) stop(r *wakeRun, why string) {
	h.mu.Lock()
	if r.closing != "" {
		h.mu.Unlock()
		<-r.done
		return
	}
	r.closing = why
	perm, busy := r.perm, r.busy
	r.perm = nil
	h.seq++
	id := "aiagent-stop-" + strconv.Itoa(h.seq)
	h.mu.Unlock()
	if perm != nil {
		h.write(r, permissionReplyLine(perm.requestID, false, nil))
	}
	if busy || perm != nil {
		h.write(r, interruptLine(id))
	}
	_ = r.stdin.Close()
	select {
	case <-r.done:
	case <-time.After(headlessStopFor):
		_ = r.cmd.Process.Kill()
		<-r.done
	}
}

func (h *HeadlessWake) write(r *wakeRun, line []byte) error {
	_, err := r.stdin.Write(line)
	return err
}

// heldByOther: a live process other than self holds sid, by the CLI's own pid
// registry. A dead pid's leftover entry does not count.
func (h *HeadlessWake) heldByOther(sid string, self int) bool {
	regs, _ := filepath.Glob(filepath.Join(h.Home, ".claude", "sessions", "*.json"))
	for _, p := range regs {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var reg claudeRegistry
		if json.Unmarshal(b, &reg) != nil || reg.SessionID != sid || reg.Pid <= 0 || reg.Pid == self {
			continue
		}
		if err := syscall.Kill(reg.Pid, 0); err == nil || errors.Is(err, syscall.EPERM) {
			return true
		}
	}
	return false
}

func (h *HeadlessWake) run(sid string) *wakeRun {
	r := h.runs[sid]
	if r == nil || r.closing != "" {
		return nil
	}
	return r
}

// Live reports a running wake for sid.
func (h *HeadlessWake) Live(sid string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.run(sid) != nil
}

// Busy reports a turn in progress.
func (h *HeadlessWake) Busy(sid string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.run(sid)
	return r != nil && r.busy
}

// Pid is the wake's CLI process, 0 when none.
func (h *HeadlessWake) Pid(sid string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.runs[sid]; r != nil {
		return r.cmd.Process.Pid
	}
	return 0
}

// Owns: pid is this hub's wake of sid (its registry entry says "sdk-cli", and
// it is still the owner's session).
func (h *HeadlessWake) Owns(sid string, pid int) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.runs[sid]
	return r != nil && r.cmd.Process.Pid == pid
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

// Ended says why sid's last wake ended ("" while running or never run).
func (h *HeadlessWake) Ended(sid string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ended[sid]
}

// Send hands text to sid's wake as a user turn. A turn in progress takes it
// next, as a terminal queues what is typed meanwhile.
func (h *HeadlessWake) Send(sid, text string) error {
	h.mu.Lock()
	r := h.run(sid)
	if r == nil {
		h.mu.Unlock()
		return ErrConflict("session นี้ไม่ได้ถูกปลุกไว้แล้ว ลองส่งใหม่")
	}
	r.busy, r.last = true, time.Now()
	h.mu.Unlock()
	if err := h.write(r, streamUserLine(text)); err != nil {
		return &APIError{statusShown, "AIAGENT_WAKE_SEND", "ส่งข้อความเข้า session ไม่สำเร็จ: " + err.Error()}
	}
	return nil
}

// Prompt is sid's open permission question as the web's two-choice prompt.
// Its text came from the session and is shown, never executed.
func (h *HeadlessWake) Prompt(sid string) *Prompt {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.run(sid)
	if r == nil || r.perm == nil {
		return nil
	}
	p := r.perm
	q := "Claude ขอใช้ " + p.toolName
	if p.description != "" {
		q += ": " + p.description
	}
	return &Prompt{Question: q, Options: []PromptOption{
		{N: 1, Label: "Yes", Detail: clip(string(p.input), channelTextMax)},
		{N: 2, Label: "No"},
	}}
}

// HasPrompt reports an open question on sid.
func (h *HeadlessWake) HasPrompt(sid string) bool { return h.Prompt(sid) != nil }

// Answer sends the owner's pick (1 allow, 2 deny) on sid's question.
func (h *HeadlessWake) Answer(sid string, n int) error {
	if n != 1 && n != 2 {
		return ErrBadRequest("ตอบได้แค่ 1 (Yes) หรือ 2 (No)")
	}
	h.mu.Lock()
	r := h.run(sid)
	if r == nil || r.perm == nil {
		h.mu.Unlock()
		return ErrConflict("agent ไม่ได้แสดงคำถามแล้ว")
	}
	p := r.perm
	r.perm = nil
	h.mu.Unlock()
	if err := h.write(r, permissionReplyLine(p.requestID, n == 1, p.input)); err != nil {
		return fmt.Errorf("answer: %w", err)
	}
	return nil
}

// Stop lets sid's wake go, as a handover does.
func (h *HeadlessWake) Stop(sid string) {
	h.mu.Lock()
	r := h.runs[sid]
	h.mu.Unlock()
	if r != nil {
		h.stop(r, "stopped")
	}
}

// StopAll lets every wake go (service shutdown).
func (h *HeadlessWake) StopAll() {
	if h == nil {
		return
	}
	h.mu.Lock()
	var all []*wakeRun
	for _, r := range h.runs {
		all = append(all, r)
	}
	h.mu.Unlock()
	for _, r := range all {
		h.stop(r, "service stopped")
	}
}
