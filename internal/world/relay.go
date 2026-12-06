// internal/aiagent/relay.go
//
// Messaging a session directly (not a agcmd workspace):
//
//	agcmd   — the session is the CLI in an agcmd tmux agent pane, or attached
//	          there with `claude attach`: `agcmd dispatch <workspace>`.
//	relay   — an own background Claude session (kind=bg) that no agcmd pane
//	          attaches: this service keeps a private tmux session `aiagent-<id>` whose
//	          ONLY process is `claude attach <id>` (no shell; if attach exits,
//	          the tmux session ends), and types into it. Verified on a dev box:
//	          the attached session receives the text as a user turn, and other
//	          attached clients keep working.
//
//	          The relay is only ever an attach CLIENT. The session itself stays a
//	          background job of Claude Code's daemon, the one every other client
//	          (the operator's terminal, the agent view) opens too. It never runs
//	          `claude --resume` in the pane: that process would own the session,
//	          and everyone else is then told "Can't open — this session is
//	          running in another terminal", or handed a copy under a new id.
//	(none)  — interactive terminal / VS Code sessions: there is no supported
//	          way to type into someone else's terminal, so they stay read-only.
package world

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// relayName is the private tmux session used to reach a background session.
func relayName(short string) string { return "aiagent-" + short }

// reachable: a live session, or a background job that was stopped and is
// kept by the agent view as "done" — a message attaches to it again.
func (ss *Session) reachable() bool {
	return ss.Live || (ss.Kind == "bg" && ss.AgentState == "done")
}

func (c *Collector) decideMessage(ss *Session) {
	// a finished session is not reachable, but a message wakes it (WakeSession)
	why := c.whyNotWakeable(ss)
	ss.Resumable = why == ""
	if !ss.reachable() {
		// one that cannot be woken says why, for the composer to show
		if !ss.Live && why != "" && ss.MessageBlocked == "" {
			ss.MessageBlocked = why
		}
		return
	}
	switch {
	case ss.RuntimeType == "claudeCode" && c.Headless.Live(ss.SessionID):
		// woken headless by this service: messages and answers go over its
		// stdin, nothing is typed (headlesswake.go)
		ss.MessageVia = "headless"
	case ss.managedTmux != "":
		ss.MessageVia = "managed"
	case ss.DispatchVia != "":
		ss.MessageVia = "agcmd"
	case ss.RuntimeType == "claudeCode" && ss.Kind == "bg" && ss.home == c.serviceHome() && shortIDPattern.MatchString(ss.jobShort()):
		ss.MessageVia = "relay"
	case ss.RuntimeType == "claudeCode" && ss.Kind != "bg" && c.Channels.Live(ss.SessionID):
		// the session's own channel process takes the message (channels.go);
		// nothing is typed into the terminal or VS Code that holds it
		ss.MessageVia = "channel"
	case ss.RuntimeType == "claudeCode" && ss.Kind == "bg":
		ss.MessageBlocked = "background session ของผู้ใช้ " + ss.Owner + " — บริการนี้ส่งได้เฉพาะ session ของตัวเอง"
	case c.Headless != nil && ss.RuntimeType == "claudeCode" && ss.home == c.serviceHome() &&
		sessionUUIDRE.MatchString(ss.SessionID) && (!sdkStarted(ss) || c.Headless.Woke(ss.SessionID)):
		// open in Claude Code on the computer: a message waits in the outbox
		// and goes, woken headless, once that window closes (outbox.go)
		ss.MessageVia = "later"
	default:
		ss.MessageBlocked = "session นี้กำลังเปิดใช้อยู่บนคอมพิวเตอร์ จึงดูได้อย่างเดียวจนกว่าหน้านั้นจะปิด"
	}
}

// jobShort is the id `claude attach` and `claude stop` know a background job
// by: its jobId. It is the first part of the session id it started with, and
// stays when the job's conversation moves to a new session id (/clear): the
// session id's own prefix then names no job, and every attach failed (502).
func (ss *Session) jobShort() string {
	if ss.jobID != "" {
		return ss.jobID
	}
	return shortID(ss.SessionID)
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func (c *Collector) sleep(d time.Duration) {
	if c.Sleep != nil {
		c.Sleep(d)
		return
	}
	time.Sleep(d)
}

// SendToSession types a message into one specific live session.
func (c *Collector) SendToSession(ctx context.Context, id, message string) (string, error) {
	message, err := cleanText(message)
	if err != nil {
		return "", err
	}
	c.invalidate()
	snap := c.Snapshot(ctx)
	var target *Session
	for i := range snap.Sessions {
		if snap.Sessions[i].SessionID == id {
			target = &snap.Sessions[i]
		}
	}
	if target == nil || !target.reachable() {
		return "", ErrNotFound("ไม่พบ session ที่เปิดอยู่ด้วยรหัสนี้")
	}
	switch target.MessageVia {
	case "managed":
		return "managed " + target.managedTmux, c.sendManaged(ctx, target.managedTmux, message)
	case "agcmd":
		return "agcmd dispatch " + target.DispatchVia, c.Message(ctx, target.DispatchVia, message)
	case "relay":
		short := target.jobShort()
		for _, o := range snap.Sessions {
			if o.Live && o.SessionID != target.SessionID && (strings.HasPrefix(o.SessionID, short) || o.jobShort() == short) {
				return "", ErrConflict("รหัสย่อ " + short + " ซ้ำกับ session อื่น")
			}
		}
		return "relay " + relayName(short), c.relaySend(ctx, target, message)
	case "channel":
		return "channel", c.Channels.Send(target.SessionID, message)
	case "headless":
		return "headless", c.Headless.Send(target.SessionID, message)
	case "later":
		return "", errHeldElsewhere()
	}
	return "", ErrConflict(target.MessageBlocked)
}

// ModelAliases are the short names; full ids (claude-haiku-5-5) are accepted
// too, nothing else (claudeModelRE).
var ModelAliases = []string{"opus", "sonnet", "haiku", "fable"}

// SetModel switches a Claude Code session's model by typing the /model
// command through the session's normal channel (agcmd or relay). Only the
// fixed aliases are accepted, so this cannot carry any other command.
func (c *Collector) SetModel(ctx context.Context, id, alias string) (string, error) {
	alias = strings.TrimSpace(alias)
	if err := c.ValidateModel("claude", alias); err != nil {
		return "", &APIError{400, "AIAGENT_BAD_MODEL", "โมเดลต้องเป็นหนึ่งใน " + strings.Join(ModelAliases, ", ") + " หรือรหัสโมเดล Claude แบบเต็ม (claude-haiku-5-5)"}
	}
	snap := c.Snapshot(ctx)
	for _, s := range snap.Sessions {
		if s.SessionID == id && s.RuntimeType != "claudeCode" {
			return "", ErrConflict("สลับโมเดลจากเว็บได้เฉพาะ session ของ Claude Code")
		}
	}
	if c.Headless.Live(id) {
		// the CLI's set_model control request: nothing is typed
		defer c.invalidate()
		return "headless set_model", c.Headless.SetModel(id, alias)
	}
	return c.SendToSession(ctx, id, "/model "+alias)
}

// RenameInCLI asks the session to rename itself, by typing /rename down the
// same channel a message goes down.
//
// There is no `claude rename` on the command line — `/rename` inside a running
// session is the only supported way to change the name Claude Code holds — so
// this is the only route that leaves the CLI and the web agreeing. A local
// alias can only ever disagree with one of them.
//
// The name is sanitised by cleanSessionName before it arrives: one line, no
// control characters, so it cannot carry a second command after the first.
func (c *Collector) RenameInCLI(ctx context.Context, id, name string) (string, error) {
	if name == "" {
		return "", ErrBadRequest("ต้องใส่ชื่อเพื่อเปลี่ยนชื่อใน CLI")
	}
	snap := c.Snapshot(ctx)
	for _, s := range snap.Sessions {
		if s.SessionID == id && s.RuntimeType != "claudeCode" {
			return "", ErrConflict("เปลี่ยนชื่อผ่าน CLI ได้เฉพาะ session ของ Claude Code")
		}
	}
	return c.SendToSession(ctx, id, "/rename "+name)
}

// wakeable is a finished Claude Code session of this machine that a message
// may start again: the conditions ResumeSession checks, minus its admin-only
// route. Protection is not known here; the message route checks it.
func (c *Collector) wakeable(ss *Session) bool {
	return c.whyNotWakeable(ss) == ""
}

// startNew is what a finished session that cannot be resumed points to instead.
const startNew = " — กด + เปิด session เพื่อเริ่มงานใหม่"

// whyNotWakeable is "" for a session wakeable names, and otherwise why not, in
// words the operator can act on: it is shown in the composer of a finished
// session (decideMessage). It never names the plumbing (tmux, agcmd).
func (c *Collector) whyNotWakeable(ss *Session) string {
	switch {
	case ss.Live:
		return "session นี้ยังทำงานอยู่"
	case ss.RuntimeType != "claudeCode":
		return "session นี้จบแล้ว และเปิดต่อจากเว็บได้เฉพาะ session ของ Claude Code" + startNew
	case ss.ReadOnly:
		return "session นี้ดูได้อย่างเดียว"
	case ss.home != c.serviceHome():
		return "session นี้จบแล้ว และเป็นของผู้ใช้อื่นในเครื่อง จึงเปิดต่อจากที่นี่ไม่ได้" + startNew
	case ss.Cwd == "":
		return "session นี้จบแล้ว และไม่รู้ว่าเคยทำงานในโฟลเดอร์ไหน จึงเปิดต่อไม่ได้" + startNew
	case !sessionUUIDRE.MatchString(ss.SessionID):
		return "session นี้จบแล้ว และรหัสของมันเปิดต่อไม่ได้" + startNew
	case sdkStarted(ss) && !c.Headless.Woke(ss.SessionID):
		return "session นี้จบแล้ว และโปรแกรมเปิดขึ้นเอง (Agent SDK) ไม่ใช่ agent ที่คนเปิด จึงเปิดต่อไม่ได้" + startNew
	}
	return ""
}

// sdkStarted: a program started this session with the Agent SDK (for example a
// memory or review tool's background workers), not a person. Waking it would
// bring back a run that was never anyone's agent, and listing it as asleep fills
// the lounge with them.
func sdkStarted(ss *Session) bool {
	return strings.HasPrefix(ss.entrypoint, "sdk")
}

// wakeNeeded: the message must wake the session first. A session that is
// live, or a background job the daemon keeps as done (reached by attach), is
// messaged as it is.
//
// This runs for every message, so it reads the cached snapshot: a wrong
// "no wake" for a session that ended a moment ago only gives the old answer
// (not found), and a wrong "wake" is settled by WakeSession, which looks again
// with a fresh snapshot under the session's lock.
func (c *Collector) wakeNeeded(ctx context.Context, id string) bool {
	t := c.lookupSession(ctx, id, false)
	return t != nil && (!t.reachable() || c.headlessTakes(t)) && c.wakeable(t)
}

// headlessTakes: with headless wake on, a background job the daemon keeps as
// done (no process holds it) is woken headless like any finished session,
// rather than attached through a relay pane.
func (c *Collector) headlessTakes(ss *Session) bool {
	return c.Headless != nil && !ss.Live && ss.RuntimeType == "claudeCode" &&
		ss.Kind == "bg" && ss.AgentState == "done" && ss.home == c.serviceHome()
}

// wake starts a finished session for a message: headless when it is on,
// and the tmux relay when it is off or the headless start fails outright.
func (c *Collector) wake(ctx context.Context, ss *Session) error {
	dir := c.resumeDir(ss)
	if c.Headless != nil {
		err := c.Headless.Start(ss.SessionID, dir, ss.Model, lastPermissionMode(ss.sourcePath))
		if !isHeadlessStart(err) {
			return err
		}
		log.Printf("headless wake of %s did not start (%v); waking it through tmux", shortID(ss.SessionID), err)
		if c.headlessTakes(ss) {
			// a done job is reached by attach: nothing to start
			return errRelayReaches
		}
	}
	return c.wakeInBackground(ctx, ss, dir)
}

// errRelayReaches: the headless wake did not start, and the relay reaches the
// session as it is (a background job kept as done).
var errRelayReaches = errors.New("the relay reaches this session")

// sessionByID reads the session from a fresh snapshot, nil when unknown.
func (c *Collector) sessionByID(ctx context.Context, id string) *Session {
	return c.lookupSession(ctx, id, true)
}

// lookupSession finds a session in the snapshot, asking for a fresh one first
// when fresh is true.
func (c *Collector) lookupSession(ctx context.Context, id string, fresh bool) *Session {
	if fresh {
		c.invalidate()
	}
	snap := c.Snapshot(ctx)
	for i := range snap.Sessions {
		if snap.Sessions[i].SessionID == id {
			return &snap.Sessions[i]
		}
	}
	return nil
}

// wakeRounds and wakeRoundWait bound a wake's wait for the daemon to list the
// session: about twenty seconds, one look a second.
const (
	wakeRounds    = 20
	wakeRoundWait = time.Second
)

// WakeSession starts a finished Claude Code session so a message can reach it,
// and returns once the daemon lists it as reachable. It is what the message
// route calls for a session wakeNeeded names; the route has already checked
// who may message it. It returns woken true when the session is reachable
// because of this call, or because a concurrent wake for it just finished.
//
// The per-session lock is the one ResumeSession takes, and it is held across
// the check, the start and the wait: a second message for the same session
// waits here, then finds the session reachable and starts nothing.
func (c *Collector) WakeSession(ctx context.Context, id string) (bool, error) {
	defer c.lockSend("relay:" + relayName(shortID(id)))()
	target := c.sessionByID(ctx, id)
	if target == nil {
		return false, ErrNotFound("ไม่พบ session รหัสนี้")
	}
	if target.reachable() && !c.headlessTakes(target) {
		return true, nil
	}
	if !c.wakeable(target) {
		return false, ErrConflict("session นี้ปลุกจากที่นี่ไม่ได้ จึงส่งข้อความไม่ได้")
	}
	if err := c.wake(ctx, target); errors.Is(err, errRelayReaches) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	for i := 0; i < wakeRounds; i++ {
		if t := c.sessionByID(ctx, id); t != nil && t.reachable() && !c.headlessTakes(t) {
			return true, nil
		}
		if !c.waitRound(ctx) {
			break
		}
	}
	return false, &APIError{statusShown, "AIAGENT_WAKE_TIMEOUT", "ปลุก session ไม่ทันใน 20 วินาที ยังไม่ได้ส่งข้อความ ลองส่งอีกครั้ง"}
}

// waitRound waits one wake poll; false when the context ends first.
func (c *Collector) waitRound(ctx context.Context) bool {
	if c.Sleep != nil {
		c.Sleep(wakeRoundWait)
		return ctx.Err() == nil
	}
	t := time.NewTimer(wakeRoundWait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// ResumeSession starts a Claude Code session that is not running, on its own
// conversation in its own folder, and types nothing into it. The state says
// whether it was started now or was already running.
func (c *Collector) ResumeSession(ctx context.Context, id string) (string, error) {
	c.invalidate()
	snap := c.Snapshot(ctx)
	var target *Session
	for i := range snap.Sessions {
		if snap.Sessions[i].SessionID == id {
			target = &snap.Sessions[i]
		}
	}
	if target == nil {
		return "", ErrNotFound("ไม่พบ session รหัสนี้")
	}
	if target.Live {
		return "running", nil
	}
	if target.RuntimeType != "claudeCode" || target.home != c.serviceHome() {
		return "", ErrConflict("เปิดต่อได้เฉพาะ session Claude Code ของเครื่องนี้")
	}
	if target.Cwd == "" {
		return "", ErrConflict("session นี้ไม่มีโฟลเดอร์ให้เปิดต่อ")
	}
	short := shortID(target.SessionID)
	for _, o := range snap.Sessions {
		if o.Live && o.SessionID != target.SessionID && strings.HasPrefix(o.SessionID, short) {
			return "", ErrConflict("รหัสย่อ " + short + " ซ้ำกับ session อื่น")
		}
	}
	defer c.lockSend("relay:" + relayName(short))()
	if err := c.wake(ctx, target); err != nil && !errors.Is(err, errRelayReaches) {
		return "", err
	}
	c.invalidate()
	return "started", nil
}

// backgrounded matches the short id `claude --bg` prints on stdout for the job
// it started.
var backgrounded = regexp.MustCompile(`backgrounded · ([0-9a-f]{8})\b`)

// noJobReason is how `claude attach` refuses a session its daemon does not list.
const noJobReason = "No job matching"

// wakeInBackground brings a session the daemon does not list back as a
// background job under its own id, with `claude --bg --resume <id>`. Any client
// can attach to that job, this service's relay among them.
//
// It runs in dir, because the folder it is run in becomes the job's folder.
//
// The CLI continues the session itself only when no other process has it open.
// Otherwise it starts a COPY under a new id and still exits 0; the id it prints
// is then not the session's own (measured on Claude Code 2.1.325, which adds a
// note on stderr). A copy is a different conversation from the one the operator
// picked, so it is stopped and removed, and the caller is told the session is
// open elsewhere.
func (c *Collector) wakeInBackground(ctx context.Context, ss *Session, dir string) error {
	// The id becomes an argument of the CLI; nothing but a session id may.
	if !sessionUUIDRE.MatchString(ss.SessionID) {
		return ErrConflict("Claude Code เปิดต่อ session รหัสนี้ไม่ได้")
	}
	c.trustFolder(dir)
	cctx, cancel := context.WithTimeout(ctx, wakeTimeout)
	defer cancel()
	out, status, err := c.runInTmux(cctx, wakeName(shortID(ss.SessionID)), dir, c.ClaudeBin(), "--bg", "--resume", ss.SessionID)
	if err != nil || status != 0 {
		why := paneReason(out)
		switch {
		case errors.Is(err, errWakeTimeout):
			why = "Claude Code ไม่ตอบภายใน 30 วินาที" + optional(" · ", paneReason(out))
		case err != nil && strings.TrimSpace(out) == "":
			why = err.Error()
		}
		return &APIError{statusShown, "AIAGENT_RESUME_FAILED", "เปิด session ต่อไม่สำเร็จ: " + why}
	}
	m := backgrounded.FindStringSubmatch(out)
	if m == nil {
		return &APIError{statusShown, "AIAGENT_RESUME_FAILED", "เปิด session ต่อแล้วแต่ไม่รู้ว่าเป็นงานไหน: " + paneReason(out)}
	}
	if m[1] != ss.jobShort() {
		_, _ = c.Runner.Run(cctx, c.ClaudeBin(), "stop", m[1])
		_, _ = c.Runner.Run(cctx, c.ClaudeBin(), "rm", m[1])
		return ErrConflict("session นี้กำลังเปิดใช้อยู่บนคอมพิวเตอร์ จึงทำต่อจากที่นี่ไม่ได้จนกว่าหน้านั้นจะปิด")
	}
	return nil
}

// statusShown is the status of a failure whose message the operator must
// read. Not 502 or 504: a proxy in front (Cloudflare on example-aiagent-host-2) may answer
// those with a page of its own, and the web was left with "HTTP 502" (owner,
// 2026-12-03: Resume failed and said nothing else).
const statusShown = 500

// proxySafe turns a status a proxy in front would answer with a page of its
// own (Cloudflare: 502, 504, 520-527, 530) into statusShown, so the reason in
// the body reaches the web.
func proxySafe(status int) int {
	if status == 502 || status == 504 || (status >= 520 && status <= 527) || status == 530 {
		return statusShown
	}
	return status
}

// wakeTimeout bounds one `claude --bg --resume`, as it did when the service
// ran it itself.
const wakeTimeout = 30 * time.Second

var errWakeTimeout = errors.New("timeout")

// wakeName is the private tmux session a wake runs in, apart from the relay's
// (relayName), so a wake never replaces a relay pane or the other way round.
func wakeName(short string) string { return "aiagent-wake-" + short }

// runInTmux runs argv in a new pane of the tmux server and returns what the
// pane showed and the command's exit status once it ends.
//
// Why tmux: a service under systemd's ProtectSystem=strict (example-aiagent-host-2) sees
// /tmp and ~/.claude read-only, so `claude --bg --resume` started by the
// service itself could neither write its job nor start the daemon, and exited
// 1 (owner, 2026-12-03: Resume on "Example Project"). The tmux server is the one the
// relay already starts `claude attach` in: the same OS user as the service,
// outside its sandbox. argv goes to tmux as separate arguments, which tmux runs
// without a shell, so no id or path is ever parsed as shell.
//
// remain-on-exit is set in the same tmux call as the start: a CLI that fails
// at once would otherwise take its pane, and its words, with it.
func (c *Collector) runInTmux(ctx context.Context, name, dir string, argv ...string) (string, int, error) {
	target := "=" + name + ":"
	cleanup := context.WithoutCancel(ctx)
	_, _ = c.tmux(cleanup, "kill-session", "-t", "="+name)
	// the relay's size: a tall pane keeps the CLI's last lines on screen
	start := []string{"new-session", "-d", "-s", name, "-x", strconv.Itoa(relayCols), "-y", strconv.Itoa(relayRows)}
	if dir != "" {
		start = append(start, "-c", dir)
	}
	start = append(start, argv...)
	start = append(start, ";", "set-option", "-w", "-t", target, "remain-on-exit", "on")
	if out, err := c.tmux(ctx, start...); err != nil {
		return "", 0, errors.New("tmux: " + attachReason(out+"\n"+err.Error()))
	}
	defer func() { _, _ = c.tmux(cleanup, "kill-session", "-t", "="+name) }()
	screen := func() string {
		// -S -: the whole history. A CLI that prints and exits at once leaves
		// its words above the visible screen (measured with tmux 3.8: without
		// it only "Pane is dead" came back)
		s, _ := c.tmux(cleanup, "capture-pane", "-p", "-J", "-S", "-", "-t", target)
		return s
	}
	const round = 250 * time.Millisecond
	for i := 0; i < int(wakeTimeout/round); i++ {
		st, err := c.tmux(ctx, "display-message", "-p", "-t", target, "#{pane_dead} #{pane_dead_status}")
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			return "", 0, errors.New("tmux: " + attachReason(st+"\n"+err.Error()))
		}
		if f := strings.Fields(st); len(f) > 0 && f[0] == "1" {
			code := 0
			if len(f) > 1 {
				code, _ = strconv.Atoi(f[1])
			}
			return screen(), code, nil
		}
		c.sleep(round)
		if ctx.Err() != nil {
			break
		}
	}
	return screen(), 0, errWakeTimeout
}

// paneReason is the CLI's own last words on a pane: its last two lines that
// are not tmux's "Pane is dead" note, redacted.
func paneReason(screen string) string {
	var keep []string
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0 && len(keep) < 2; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" || strings.HasPrefix(l, "Pane is dead") {
			continue
		}
		keep = append([]string{l}, keep...)
	}
	if len(keep) == 0 {
		return noReason
	}
	return truncateRunes(Redact(strings.Join(keep, " · ")), 240)
}

const noReason = "จบการทำงานโดยไม่บอกเหตุผล"

// optional is sep+s, or nothing when s says nothing.
func optional(sep, s string) string {
	if s == "" || s == noReason {
		return ""
	}
	return sep + s
}

// resumeDir is where --resume must run: the folder the transcript is filed
// under. An agent that moved into a worktree reports that worktree as its cwd,
// and --resume run there finds no conversation and exits at once.
func (c *Collector) resumeDir(ss *Session) string {
	home := ss.home
	if home == "" {
		home = c.serviceHome()
	}
	m, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", ss.SessionID+".jsonl"))
	if len(m) == 0 {
		return ss.Cwd
	}
	slug := filepath.Base(filepath.Dir(m[0]))
	for d := ss.Cwd; d != "" && d != "."; d = filepath.Dir(d) {
		if projectSlug(d) == slug {
			return d
		}
		if d == "/" {
			break
		}
	}
	return ss.Cwd
}

// projectSlug is the name Claude Code files a folder's transcripts under.
func projectSlug(dir string) string {
	b := []byte(dir)
	for i, ch := range b {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9') {
			b[i] = '-'
		}
	}
	return string(b)
}

func (c *Collector) tmux(ctx context.Context, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := c.Runner.Run(cctx, c.TmuxPath, args...)
	return string(out), err
}

// attachReason pulls the CLI's own complaint off a dead relay pane, so the
// operator is told what the tool said rather than a guess about it.
func attachReason(screen string) string {
	for _, l := range strings.Split(screen, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "Pane is dead") {
			continue
		}
		return truncateRunes(Redact(l), 160)
	}
	return "จบการทำงานโดยไม่บอกเหตุผล"
}

// relayDead reports whether the relay's pane has exited, and what it last said.
func (c *Collector) relayDead(ctx context.Context, name string) (bool, string) {
	out, err := c.tmux(ctx, "list-panes", "-t", "="+name, "-F", "#{pane_dead}")
	if err != nil {
		return false, ""
	}
	f := strings.Fields(strings.TrimSpace(out))
	if len(f) == 0 || f[0] != "1" {
		return false, ""
	}
	screen, _ := c.tmux(ctx, "capture-pane", "-p", "-J", "-t", "="+name+":")
	return true, attachReason(screen)
}

// relayWait waits for the CLI's prompt. It returns ready, or the reason the
// pane died; an empty reason with ready false means it is alive but busy.
//
// capture-pane needs "=name:" like the window options, NOT "=name": with the
// bare form it answers `can't find pane` on every attempt, so the screen was
// always empty, the prompt was never found, and every relayed message failed
// with RELAY_NOT_READY after the full 16-second wait.
func (c *Collector) relayWait(ctx context.Context, name, dir string) (bool, string) {
	for i := 0; i < 40; i++ {
		if dead, why := c.relayDead(ctx, name); dead {
			if why == "" {
				why = "จบการทำงานโดยไม่บอกเหตุผล"
			}
			return false, why
		}
		cmd, err := c.tmux(ctx, "list-panes", "-t", "="+name, "-F", "#{pane_current_command}")
		if err == nil && agentReady(strings.TrimSpace(cmd)) {
			screen, _ := c.tmux(ctx, "capture-pane", "-p", "-t", "="+name+":")
			// The folder-trust dialog draws its own ❯ beside "No, exit": typed
			// text and Enter there would close the session, not message it.
			if strings.Contains(screen, trustDialog) {
				return false, c.relayTrustReason(ctx, name, dir)
			}
			// Any other question or menu draws a ❯ beside its highlighted
			// option too, and Enter there picks that option.
			if onDialog(screen) || strings.Contains(screen, agentViewBox) {
				return false, dialogReason(name)
			}
			if strings.Contains(screen, "❯") {
				return true, ""
			}
		}
		c.sleep(400 * time.Millisecond)
	}
	return false, ""
}

// trustDialog is the text of Claude Code's folder-trust question.
const trustDialog = "trust this folder"

// agentViewBox is the placeholder of the agent view's input box. A CLI showing
// it has left the conversation: text typed there starts a new session.
const agentViewBox = "describe a task for a new session"

// dialogFooters are the key hints Claude Code prints under a question or menu
// it draws over the input box ("Teach auto mode…", the rewind menu, a picker).
// The idle prompt never ends with one. Seen 2026-11-23: two sessions sat on
// such dialogs, every send was typed into them and reported ok.
var dialogFooters = []string{"Esc to cancel", "Esc to clear", "Type to filter", "Enter to confirm", "Enter to continue", "Enter to select", "enter continue", "enter Select", "↑/↓ Navigate", "esc to cancel"}

var askSubmitRE = regexp.MustCompile(`^(❯\s*)?1\.\s+Submit answers$`)

// onDialog reports a dialog on screen, judged by the last few lines only, so a
// footer quoted in the conversation above the prompt does not count.
func onDialog(screen string) bool {
	lines := strings.Split(screen, "\n")
	seen := 0
	for i := len(lines) - 1; i >= 0 && seen < 3; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		seen++
		// the Submit tab of AskUserQuestion prints no key hints
		if askSubmitRE.MatchString(l) {
			return true
		}
		for _, f := range dialogFooters {
			if strings.Contains(l, f) {
				return true
			}
		}
	}
	return false
}

// OnDialog is onDialog for agcmd: text typed into a question answers it, and
// on an agent CLI that can mean approving a command.
func OnDialog(screen string) bool { return onDialog(screen) }

var (
	agySurveyRE = regexp.MustCompile(`(?i)^\s*[✦●•?>❯›]?\s*\[1\]\s*good\b.*\[2\]\s*fine\b.*\[3\]\s*bad\b`)
	agySetupRE  = regexp.MustCompile(`(?i)(choose your color scheme:|how would you like to authenticate|select authentication)`)
	// agyPickerFooters are dialog/menu key hints other than bare "esc to cancel",
	// which Antigravity can also print under its idle input box.
	agyPickerFooters = []string{
		"Esc to clear", "Type to filter", "Type to search",
		"Enter to confirm", "enter Confirm",
		"Enter to continue", "enter continue",
		"Enter to select", "enter Select",
		"↑/↓ Navigate", "↑/↓ to navigate",
	}
)

// paneOnDialog reports whether a pane's screen shows an active question,
// survey, or menu where typed text would become an answer. Claude Code and
// Codex use onDialog; Antigravity (agy) can show "esc to cancel" under its idle
// input box, so an agy pane is on a dialog only when it shows a real menu
// (parsePrompt), a survey bar, a setup screen, picker navigation hints, or a
// permission question in the active bottom block.
func paneOnDialog(screen string, agy bool) bool {
	plain := sgrRE.ReplaceAllString(screen, "")
	if !agy {
		return onDialog(plain)
	}
	return agyOnDialog(plain)
}

func agyOnDialog(plain string) bool {
	if parsePrompt(plain) != nil {
		return true
	}
	lines := strings.Split(plain, "\n")
	var tail []string
	for i := len(lines) - 1; i >= 0 && len(tail) < 6; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			tail = append(tail, lines[i])
		}
	}
	idleShortcuts := false
	for i := 0; i < len(tail) && i < 3; i++ {
		l := strings.TrimSpace(tail[i])
		if strings.Contains(l, "? for shortcuts") {
			idleShortcuts = true
		}
		for _, f := range agyPickerFooters {
			if strings.Contains(l, f) {
				return true
			}
		}
	}
	for _, l := range tail {
		if idleShortcuts && promptRuleRE.MatchString(l) {
			break
		}
		if agySurveyRE.MatchString(l) || agySetupRE.MatchString(l) {
			return true
		}
	}
	if onDialog(plain) && !idleShortcuts {
		for _, l := range tail {
			if promptRuleRE.MatchString(l) {
				break
			}
			if promptPermRE.MatchString(l) {
				return true
			}
		}
	}
	return false
}

// dialogReasonPrefix starts every dialogReason, so the sender can tell it
// from a refused attach.
const dialogReasonPrefix = "Claude Code กำลังแสดงคำถามหรือเมนู"

func dialogReason(name string) string {
	return dialogReasonPrefix + " ใน session นี้ ตอบคำถามนั้นที่การ์ดของ session นี้ก่อน แล้วส่งข้อความนี้อีกครั้ง"
}

// trustReason tells the operator where to answer the trust question. It is
// answered for them only under a trusted root (trust.go): trusting a folder
// lets the CLI run its code. root is the trusted root the folder is under, or
// "" when there is none: the two need different words, since a folder under a
// root is one aiagent has already said Yes for.
func trustReason(dir, root string) string {
	if dir == "" {
		return "Claude Code ถามว่าเชื่อถือโฟลเดอร์นี้หรือไม่ ให้ตอบคำถามนี้ที่การ์ดของ session นี้ (เลือก \"Yes, I trust this folder\" ถ้าเชื่อถือ) ข้อความที่ส่งไว้จะรอจนตอบแล้วจึงส่ง"
	}
	if root != "" {
		return "Claude Code ถามว่าเชื่อถือโฟลเดอร์นี้หรือไม่: " + dir + " ทั้งที่โฟลเดอร์นี้อยู่ใต้ trusted root " + root + " และ ~/.claude.json บันทึกว่าเชื่อถือแล้ว aiagent ตอบ Yes ให้ไม่สำเร็จ ให้ตอบคำถามนี้ที่การ์ดของ session นี้ (เลือก \"Yes, I trust this folder\") ข้อความที่ส่งไว้จะรอจนตอบแล้วจึงส่ง"
	}
	return "Claude Code ถามว่าเชื่อถือโฟลเดอร์นี้หรือไม่: " + dir + " ซึ่งไม่อยู่ใต้ trusted root ให้ตอบคำถามนี้ที่การ์ดของ session นี้ (เลือก \"Yes, I trust this folder\" ถ้าเชื่อถือ) ข้อความที่ส่งไว้จะรอจนตอบแล้วจึงส่ง"
}

// relayTrustReason is trustReason for the question on the relay pane: it names
// the folder the question shows (falling back to dir) and says whether a
// trusted root covers it.
func (c *Collector) relayTrustReason(ctx context.Context, name, dir string) string {
	screen, _ := c.tmux(ctx, "capture-pane", "-p", "-t", "="+name+":")
	if f := trustDialogFolder(sgrRE.ReplaceAllString(screen, "")); f != "" {
		dir = f
	}
	return trustReason(dir, c.trustRootOf(dir))
}

// trustRootOf is the configured trusted root that covers dir, or "".
func (c *Collector) trustRootOf(dir string) string {
	if c.TrustedRoots == nil || dir == "" {
		return ""
	}
	for _, r := range c.TrustedRoots() {
		if _, ok := trustForms(dir, []string{r}); ok {
			return r
		}
	}
	return ""
}

// trustDialogFolder is the folder Claude Code's trust question names: the
// first line after "Accessing workspace:" that is not blank. It is "" unless
// that line is an absolute path followed by a blank line; a path wider than
// the pane wraps, and its first row alone would name a different folder.
func trustDialogFolder(plain string) string {
	lines := strings.Split(plain, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != "Accessing workspace:" {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			f := strings.TrimSpace(lines[j])
			if f == "" {
				continue
			}
			if !filepath.IsAbs(f) || j+1 >= len(lines) || strings.TrimSpace(lines[j+1]) != "" {
				return ""
			}
			return filepath.Clean(f)
		}
		return ""
	}
	return ""
}

// answerTrustUnderRoot says Yes to the trust question on the relay pane when
// the folder it names is under a trusted root: the owner trusted every folder
// there in advance (docs/INSTALL.md, "Trusted roots"). Claude Code can ask
// although ~/.claude.json already has that folder trusted (the Mac mini,
// 2026-12-06: a worktree under /home/user/Projects); a new attach may
// ask the same, so the question is answered rather than the pane replaced.
// Keys are pressed only through menuDriver, which checks the menu and its
// cursor before each one. It reports whether the question went away.
func (c *Collector) answerTrustUnderRoot(ctx context.Context, name string) bool {
	pane := "=" + name + ":"
	screen, err := c.tmux(ctx, "capture-pane", "-e", "-p", "-t", pane)
	if err != nil {
		return false
	}
	plain := sgrRE.ReplaceAllString(screen, "")
	folder := trustDialogFolder(plain)
	root := c.trustRootOf(folder)
	if root == "" {
		return false
	}
	p := readMenu(plain)
	yes := 0
	if p != nil {
		for _, o := range p.Options {
			if strings.Contains(o.Label, "Yes, I trust this folder") {
				yes = o.N
			}
		}
	}
	if yes == 0 {
		return false
	}
	d := &menuDriver{
		read:  func() (string, error) { return c.tmux(ctx, "capture-pane", "-e", "-p", "-t", pane) },
		key:   func(k string) error { _, err := c.tmux(ctx, "send-keys", "-t", pane, k); return err },
		sleep: c.sleep,
		want:  p,
	}
	if err := d.pick(yes); err != nil {
		log.Printf("trusted roots: could not answer Yes on %s for %s: %v", name, folder, err)
		return false
	}
	log.Printf("trusted roots: answered Yes on %s for %s (under %s; Claude Code asked although it is trusted)", name, folder, root)
	if c.OnTrust != nil {
		c.OnTrust(folder, []string{folder}, nil) // audited as aiagent.autoTrust
	}
	for i := 0; i < 20; i++ {
		s, _ := c.tmux(ctx, "capture-pane", "-p", "-t", pane)
		if !strings.Contains(s, trustDialog) {
			return true
		}
		c.sleep(250 * time.Millisecond)
	}
	return false
}

// relayAwaitsTrust reports a live relay pane on the trust question that
// aiagent may not answer: the folder is under no trusted root, or the CLI asks
// even though it is (the home folder: Claude Code 2.1.337 keeps a Yes there for
// one session only). A new attach would ask the same, so the pane is kept for
// the operator. One whose folder a root covers is trusted here and not kept,
// nor is an old `claude --resume` relay (relayHoldsSession): that one is
// replaced by an attach.
func (c *Collector) relayAwaitsTrust(ctx context.Context, name, dir string) bool {
	if _, err := c.tmux(ctx, "has-session", "-t", "="+name); err != nil {
		return false
	}
	if c.relayHoldsSession(ctx, name) {
		return false
	}
	if dead, _ := c.relayDead(ctx, name); dead {
		return false
	}
	screen, _ := c.tmux(ctx, "capture-pane", "-p", "-t", "="+name+":")
	if !strings.Contains(screen, trustDialog) {
		return false
	}
	if _, changed := c.trustFolder(dir); changed {
		return false
	}
	return !c.answerTrustUnderRoot(ctx, name)
}

// promptIsTrust reports the folder-trust question read as a menu.
func promptIsTrust(p *Prompt) bool {
	if p == nil {
		return false
	}
	for _, o := range p.Options {
		if strings.Contains(o.Label, trustDialog) {
			return true
		}
	}
	return false
}

// trustReasonPrefix starts every trustReason, so a caller can tell the trust
// question from other refusals.
const trustReasonPrefix = "Claude Code ถามว่าเชื่อถือโฟลเดอร์นี้หรือไม่"

// relayOnTrust reports a live relay pane that is showing the trust question.
// Such a pane never loaded the conversation, so replacing it loses nothing.
func (c *Collector) relayOnTrust(ctx context.Context, name string) bool {
	if _, err := c.tmux(ctx, "has-session", "-t", "="+name); err != nil {
		return false
	}
	screen, _ := c.tmux(ctx, "capture-pane", "-p", "-t", "="+name+":")
	// The agent view likewise: that CLI has left the conversation.
	return strings.Contains(screen, trustDialog) || strings.Contains(screen, agentViewBox)
}

// relayHoldsSession reports a relay pane running the CLI itself rather than an
// attach client: one started with `claude --resume` before the relay became
// attach-only. Such a pane owns the session and locks every other client out.
func (c *Collector) relayHoldsSession(ctx context.Context, name string) bool {
	cmd, err := c.tmux(ctx, "list-panes", "-t", "="+name, "-F", "#{pane_start_command}")
	return err == nil && strings.Contains(cmd, "--resume") && !strings.Contains(cmd, " attach ")
}

// heldElsewhere reports a live Claude Code process, other than this relay's own
// pane, that holds the session. The registry (<home>/.claude/sessions/<pid>.json)
// names each process and its kind: a terminal or VS Code CLI is "interactive",
// while a daemon job the relay may attach to is "bg". Only a registry entry
// whose process is still the one recorded (pid and procStart both match) counts,
// so a stale file from a dead CLI does not block a send.
//
// It only refuses; it never signals or types into the holder. The snapshot
// keeps one row per session id, so the registry is read again here rather
// than trusting that row.
func (c *Collector) heldElsewhere(ctx context.Context, ss *Session, name string) bool {
	home := ss.home
	if home == "" {
		home = c.serviceHome()
	}
	regs, _ := filepath.Glob(filepath.Join(home, ".claude", "sessions", "*.json"))
	if len(regs) == 0 {
		return false
	}
	pt := c.readProcTable(ctx)
	pane := c.relayPanePid(ctx, name)
	for _, p := range regs {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var reg claudeRegistry
		if json.Unmarshal(b, &reg) != nil || reg.SessionID != ss.SessionID || reg.Pid <= 0 || reg.Kind == "bg" {
			continue
		}
		start, alive := pt.startTime(reg.Pid)
		if !alive || (reg.ProcStart != "" && start != reg.ProcStart) {
			continue
		}
		if pane > 0 && pt.descendsFrom(reg.Pid, pane) {
			continue
		}
		return true
	}
	return false
}

// relayPanePid is the pid of the relay's pane process, or 0 when there is no
// such pane. Its descendants are ours, not another holder.
func (c *Collector) relayPanePid(ctx context.Context, name string) int {
	out, err := c.tmux(ctx, "list-panes", "-t", "="+name, "-F", "#{pane_pid}")
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(out))
	return pid
}

// relaySend types into the session, opening a relay for it if there is none.
//
// The way in is always `claude attach <id>`: it joins the daemon's job, waking
// it when it is finished or stopped (measured on Claude Code 2.1.325), and
// leaves the session open to every other client. A session the daemon does not
// list at all answers "No job matching <id>"; the operator still wants to give
// it more work (owner, 2026-11-14: "complete แล้วจริง แต่ก็ต้องพิมพ์สั่งเพิ่มได้"), so
// it is first brought back as a background job (wakeInBackground) and then
// attached the same way.
func (c *Collector) relaySend(ctx context.Context, ss *Session, message string) error {
	short := ss.jobShort()
	name := relayName(short)
	defer c.lockSend("relay:" + name)()
	if c.heldElsewhere(ctx, ss, name) {
		return &APIError{409, "AIAGENT_RELAY_HELD", "session นี้กำลังเปิดใช้อยู่บนคอมพิวเตอร์ ส่งจากที่นี่ได้เมื่อหน้านั้นปิดแล้ว"}
	}
	dir := c.resumeDir(ss)
	// A trust question aiagent may not answer stays for the operator, who
	// answers it from the web or the phone; the message waits in the outbox.
	if c.relayAwaitsTrust(ctx, name, dir) {
		return &APIError{409, "AIAGENT_RELAY_DIALOG", c.relayTrustReason(ctx, name, dir)}
	}
	// A relay left on the trust question by an earlier try blocked every later
	// send (owner, 2026-11-22: "ส่งให้ agent" did nothing). It never loaded the
	// conversation, so it is replaced.
	if c.relayOnTrust(ctx, name) {
		c.trustFolder(dir)
		_, _ = c.tmux(ctx, "kill-session", "-t", "="+name)
	}
	if c.relayHoldsSession(ctx, name) {
		// Free the session, but only from a CLI that is idle at its prompt:
		// ending one mid-task would lose the work, and a dead one says nothing.
		if dead, _ := c.relayDead(ctx, name); !dead {
			if ready, why := c.relayWait(ctx, name, dir); !ready {
				if strings.HasPrefix(why, dialogReasonPrefix) {
					return &APIError{409, "AIAGENT_RELAY_DIALOG", why}
				}
				return &APIError{statusShown, "AIAGENT_RELAY_NOT_READY",
					"session ยังไม่พร้อมรับข้อความ น่าจะยังทำงานอยู่ ลองใหม่เมื่อว่าง"}
			}
		}
		_, _ = c.tmux(ctx, "kill-session", "-t", "="+name)
	}
	// Two goes. remain-on-exit leaves a dead pane behind when an attach ends,
	// and a leftover one is not evidence that the CLI would refuse now — the
	// first pass replaces it, and only a fresh attach that also dies is
	// reported as a refusal. Without this every send after the first exit
	// failed instantly with "refused to attach".
	reason := ""
	woken := false
	trustRetried := false
	for attempt := 0; attempt < 2; attempt++ {
		if c.relayOnTrust(ctx, name) {
			c.trustFolder(dir)
			_, _ = c.tmux(ctx, "kill-session", "-t", "="+name)
		}
		if dead, why := c.relayDead(ctx, name); dead {
			if why != "" {
				reason = why
			}
			_, _ = c.tmux(ctx, "kill-session", "-t", "="+name)
		}
		if _, err := c.tmux(ctx, "has-session", "-t", "="+name); err != nil {
			if attempt > 0 && !woken && strings.Contains(reason, noJobReason) {
				if err := c.wakeInBackground(ctx, ss, dir); err != nil {
					return err
				}
				woken = true
			}
			argv := []string{"new-session", "-d", "-s", name, "-x", strconv.Itoa(relayCols), "-y", strconv.Itoa(relayRows)}
			if dir != "" {
				argv = append(argv, "-c", dir)
				c.trustFolder(dir)
			}
			argv = append(argv, c.ClaudeBin(), "attach", short)
			if _, err := c.tmux(ctx, argv...); err != nil {
				return &APIError{statusShown, "AIAGENT_RELAY_FAILED", "เปิด relay ไม่สำเร็จ: " + err.Error()}
			}
			// Keep the pane after the client exits, so a refused attach can be
			// read back instead of vanishing. `claude attach` answers "No job
			// matching <id>" for a session its daemon does not list, and without
			// this the tmux session was simply gone a moment later — which the
			// wait below could only report as "not ready yet", i.e. as a busy
			// agent. That sent the operator off waiting for an agent to finish
			// something it was never doing.
			_, _ = c.tmux(ctx, "set-option", "-w", "-t", "="+name+":", "remain-on-exit", "on")
		}
		// pin the pane size: a pane shorter than the job's screen loses the
		// input box at its bottom, and the relay then never sees the prompt
		c.pinRelaySize(ctx, "="+name+":")
		ready, why := c.relayWait(ctx, name, dir)
		if ready {
			reason = ""
			break
		}
		if !trustRetried && strings.HasPrefix(why, trustReasonPrefix) {
			// Stuck on the question: trust the folder if a root covers it and
			// start this attempt again, once.
			if _, changed := c.trustFolder(dir); changed {
				trustRetried = true
				_, _ = c.tmux(ctx, "kill-session", "-t", "="+name)
				attempt--
				continue
			}
			// Asked although the folder is trusted: answer it under a root.
			if c.answerTrustUnderRoot(ctx, name) {
				trustRetried = true
				attempt--
				continue
			}
		}
		if strings.HasPrefix(why, dialogReasonPrefix) || strings.HasPrefix(why, trustReasonPrefix) {
			// Not a refusal and not busy: a second attempt would find the same
			// dialog, and only the operator can answer it.
			return &APIError{409, "AIAGENT_RELAY_DIALOG", why}
		}
		if why == "" {
			// Alive, just busy: the outbox holds the message and tries later.
			return &APIError{statusShown, "AIAGENT_RELAY_NOT_READY",
				"session ยังไม่พร้อมรับข้อความ น่าจะยังทำงานอยู่ ลองใหม่เมื่อว่าง"}
		}
		reason = why
		if attempt > 0 && !strings.Contains(why, noJobReason) {
			// Refused for a reason waking cannot cure, such as the session
			// being open in another terminal: say what the CLI said.
			break
		}
	}
	if reason != "" {
		return &APIError{statusShown, "AIAGENT_RELAY_FAILED", "CLI ของ agent ไม่ยอมให้ต่อ: " + reason}
	}
	// "=name:" again, not "=name": send-keys takes a pane target too.
	switch err := c.submit(ctx, "="+name+":", message).(type) {
	case nil:
	case *ErrOnDialog:
		return &APIError{409, "AIAGENT_RELAY_DIALOG", dialogReason(name)}
	case *ErrNotSubmitted:
		return errNotSubmittedFor(err)
	case *ErrTypedIntoDialog:
		return typedIntoDialogError()
	default:
		return &APIError{statusShown, "AIAGENT_RELAY_FAILED", "พิมพ์ข้อความเข้า agent ไม่สำเร็จ"}
	}
	return nil
}
