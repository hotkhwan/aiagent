// internal/world/headlesshost.go
//
// The wake host: `aiagent wake-host`, one process per woken Claude Code
// session, started by the service inside its own tmux server (the one
// aiagent-tmux@ keeps outside the service's systemd sandbox, as runInTmux
// does for `claude --bg`). It owns
//
//	claude -p --resume <id> --input-format stream-json --output-format stream-json
//	       --verbose --permission-prompt-tool stdio [--model m] [--permission-mode p]
//
// and talks to the service over a 0600 unix socket, <state>/headless/<id>.sock:
// one JSON request line in, one JSON reply line out, per connection. Because the
// host is not the service's child, restarting the service does not end a turn:
// the new service finds the socket and goes on (headlesswake.go).
//
// The host alone enforces one writer (the flock on <id>.lock), the handover to
// a terminal that opens the session, and the idle close; it does so even while
// the service is down. When the CLI ends, the host writes why to <id>.ended,
// removes the socket and exits, and tmux closes the pane with it.
package world

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const (
	headlessWatch   = 2 * time.Second
	headlessIdleFor = 15 * time.Minute
	headlessStopFor = 10 * time.Second
	// headlessCtlWait bounds the wait for the CLI's answer to a control
	// request (model, mode, interrupt).
	headlessCtlWait = 15 * time.Second
	// hostProto is the socket protocol's version, in every state reply.
	hostProto = 1
)

// claudeModes the CLI's set_permission_mode takes (2.1.325, measured).
var hostModes = map[string]bool{"default": true, "acceptEdits": true, "plan": true, "auto": true, "bypassPermissions": true, "dontAsk": true}

// hostModelRE is a model alias or id the host passes on (never a flag).
var hostModelRE = regexp.MustCompile(`^[a-z][a-z0-9.\-]{0,63}(\[1m\])?$`)

// WakeHostConfig is what `aiagent wake-host` is started with.
type WakeHostConfig struct {
	SID      string
	Dir      string // the session's folder; the CLI runs there
	StateDir string // the service's state dir; <state>/headless holds lock and socket
	Home     string // whose ~/.claude/sessions shows other holders
	Bin      string // the claude CLI
	Model    string // optional: the model the session last used
	Mode     string // optional: the permission mode the session last had
	Watch    time.Duration
	IdleFor  time.Duration

	newCmd func(name string, args ...string) *exec.Cmd
}

func headlessDir(state string) string { return filepath.Join(state, "headless") }

func hostSock(state, sid string) string { return filepath.Join(headlessDir(state), sid+".sock") }

func hostEnded(state, sid string) string { return filepath.Join(headlessDir(state), sid+".ended") }

// hostReq is one request on the socket.
type hostReq struct {
	Op string `json:"op"` // state | send | answer | control | stop
	// send: the stdin line's content (a JSON string or content blocks)
	Line json.RawMessage `json:"line,omitempty"`
	// answer: the question answered, allow or deny, the tool input to run
	// with (nil: as asked), the reason given on deny
	RequestID string          `json:"requestId,omitempty"`
	Allow     bool            `json:"allow,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	Message   string          `json:"message,omitempty"`
	// control: interrupt | set_model | set_permission_mode
	Subtype string `json:"subtype,omitempty"`
	Model   string `json:"model,omitempty"`
	Mode    string `json:"mode,omitempty"`
	Why     string `json:"why,omitempty"`
}

// hostPerm is an open permission question.
type hostPerm struct {
	RequestID   string          `json:"requestId"`
	Tool        string          `json:"tool"`
	Description string          `json:"description,omitempty"`
	Input       json.RawMessage `json:"input,omitempty"`
}

// hostState is what the host reports about its session.
type hostState struct {
	V       int       `json:"v"`
	SID     string    `json:"sid"`
	Pid     int       `json:"pid"`
	Ready   bool      `json:"ready"` // the CLI answered initialize: it speaks the protocol
	Busy    bool      `json:"busy"`
	Perm    *hostPerm `json:"perm,omitempty"`
	Model   string    `json:"model,omitempty"`
	Mode    string    `json:"mode,omitempty"`
	Closing string    `json:"closing,omitempty"`
}

type hostReply struct {
	OK    bool       `json:"ok"`
	Err   string     `json:"err,omitempty"`
	State *hostState `json:"state,omitempty"`
}

type wakeHost struct {
	cfg   WakeHostConfig
	cmd   *exec.Cmd
	stdin io.WriteCloser
	done  chan struct{}
	wmu   sync.Mutex // one stdin line at a time

	mu      sync.Mutex
	ready   bool
	busy    bool
	perm    *hostPerm
	last    time.Time
	closing string
	model   string
	mode    string
	seq     int
	waits   map[string]chan *streamControlReply
}

var errHostLocked = errors.New("another wake host holds this session")

// RunWakeHost runs one wake host until its CLI ends. It returns errHostLocked
// at once when another host holds the session.
func RunWakeHost(cfg WakeHostConfig) error {
	if !sessionUUIDRE.MatchString(cfg.SID) {
		return errors.New("--sid must be a session id")
	}
	if cfg.Mode != "" && !hostModes[cfg.Mode] {
		return fmt.Errorf("--mode %q is not a permission mode", cfg.Mode)
	}
	if cfg.Model != "" && !hostModelRE.MatchString(cfg.Model) {
		return fmt.Errorf("--model %q is not a model name", cfg.Model)
	}
	if cfg.Watch <= 0 {
		cfg.Watch = headlessWatch
	}
	if cfg.IdleFor <= 0 {
		cfg.IdleFor = headlessIdleFor
	}
	if cfg.newCmd == nil {
		cfg.newCmd = exec.Command
	}
	dir := headlessDir(cfg.StateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, cfg.SID+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close() // releases the flock
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errHostLocked
	}
	ended := hostEnded(cfg.StateDir, cfg.SID)
	_ = os.Remove(ended)
	why, err := runHost(cfg)
	if err != nil {
		why = "start failed: " + err.Error()
	}
	_ = os.WriteFile(ended, []byte(why), 0o600)
	return err
}

func runHost(cfg WakeHostConfig) (string, error) {
	args := []string{"-p", "--resume", cfg.SID,
		"--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--permission-prompt-tool", "stdio"}
	if cfg.Model != "" {
		args = append(args, "--model", cfg.Model)
	}
	if cfg.Mode != "" {
		args = append(args, "--permission-mode", cfg.Mode)
	}
	cmd := cfg.newCmd(cfg.Bin, args...)
	cmd.Dir = cfg.Dir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	// the CLI's own complaints, for an admin who looks; never shown on the web
	if f, err := os.OpenFile(filepath.Join(headlessDir(cfg.StateDir), cfg.SID+".log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err == nil {
		defer f.Close()
		cmd.Stderr = f
	}
	sock := hostSock(cfg.StateDir, cfg.SID)
	_ = os.Remove(sock) // a dead host's; the flock says none is alive
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return "", err
	}
	defer os.Remove(sock)
	defer ln.Close()
	_ = os.Chmod(sock, 0o600)
	if err := cmd.Start(); err != nil {
		return "", err
	}
	h := &wakeHost{cfg: cfg, cmd: cmd, stdin: stdin, done: make(chan struct{}), last: time.Now(),
		model: cfg.Model, mode: cfg.Mode, waits: map[string]chan *streamControlReply{}}
	go h.serve(ln)
	go h.watch()
	go h.initialize()
	h.read(stdout)
	h.mu.Lock()
	why := h.closing
	h.mu.Unlock()
	if why == "" {
		why = "exited"
		if st, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && st.ExitStatus() != 0 {
			why = "exited " + strconv.Itoa(st.ExitStatus())
		}
	}
	return why, nil
}

// initialize asks the CLI the SDK's first question; its answer shows the CLI
// runs and speaks this protocol (0.25 s on 2.1.325). A CLI that does not
// answer is let go, and the service falls back to the relay.
func (h *wakeHost) initialize() {
	if err := h.control(hostReq{Subtype: "initialize"}); err != nil {
		h.stop("start failed: " + err.Error())
		return
	}
	h.mu.Lock()
	h.ready = true
	h.mu.Unlock()
}

// read handles the CLI's stdout until it ends.
func (h *wakeHost) read(stdout io.Reader) {
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		ev, err := parseStreamLine(sc.Bytes())
		if err != nil {
			continue
		}
		h.mu.Lock()
		switch {
		case ev.Type == "system" && ev.Subtype == "init":
			h.model, h.mode = orStr(ev.Model, h.model), orStr(ev.PermissionMode, h.mode)
		case ev.Type == "system" && ev.PermissionMode != "":
			h.mode = ev.PermissionMode
		case ev.Type == "assistant":
			// a turn the CLI starts by itself (a background task ended) is
			// work in progress too
			h.busy = true
		case ev.Type == "result":
			h.busy, h.perm, h.last = false, nil, time.Now()
		case ev.Type == "control_request" && ev.Request != nil && ev.Request.Subtype == "can_use_tool":
			h.busy = true
			h.perm = &hostPerm{RequestID: ev.RequestID, Tool: clip(ev.Request.ToolName, 80),
				Description: clip(ev.Request.Description, channelTextMax), Input: ev.Request.Input}
		case ev.Type == "control_request":
			h.mu.Unlock()
			_ = h.write(controlErrorLine(ev.RequestID, "not supported by aiagent"))
			continue
		case ev.Type == "control_cancel_request":
			if h.perm != nil && h.perm.RequestID == ev.RequestID {
				h.perm = nil
			}
		case ev.Type == "control_response":
			if r := ev.controlReply(); r != nil {
				if ch := h.waits[r.RequestID]; ch != nil {
					ch <- r
					delete(h.waits, r.RequestID)
				}
			}
		}
		h.mu.Unlock()
	}
	_ = h.cmd.Wait()
	close(h.done)
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// watch hands the session over to another holder, and closes an idle host.
func (h *wakeHost) watch() {
	t := time.NewTicker(h.cfg.Watch)
	defer t.Stop()
	for {
		select {
		case <-h.done:
			return
		case <-t.C:
		}
		h.mu.Lock()
		idle := !h.busy && h.perm == nil && time.Since(h.last) > h.cfg.IdleFor
		h.mu.Unlock()
		switch {
		case heldByOther(h.cfg.Home, h.cfg.SID, h.cmd.Process.Pid):
			h.stop("handover: another Claude Code opened the session")
			return
		case idle:
			h.stop("idle")
			return
		}
	}
}

// stop lets the session go cleanly: deny an open question, interrupt a turn,
// close stdin, and kill only a CLI that does not end within headlessStopFor.
func (h *wakeHost) stop(why string) {
	h.mu.Lock()
	if h.closing != "" {
		h.mu.Unlock()
		<-h.done
		return
	}
	h.closing = why
	perm, busy := h.perm, h.busy
	h.perm = nil
	id := h.nextID()
	h.mu.Unlock()
	if perm != nil {
		_ = h.write(permissionReplyLine(perm.RequestID, false, nil))
	}
	if busy || perm != nil {
		_ = h.write(interruptLine(id))
	}
	_ = h.stdin.Close()
	select {
	case <-h.done:
	case <-time.After(headlessStopFor):
		_ = h.cmd.Process.Kill()
		<-h.done
	}
}

// nextID is a request id of aiagent's own; h.mu is held.
func (h *wakeHost) nextID() string {
	h.seq++
	return "aiagent-" + strconv.Itoa(h.seq)
}

func (h *wakeHost) write(line []byte) error {
	h.wmu.Lock()
	defer h.wmu.Unlock()
	_, err := h.stdin.Write(line)
	return err
}

func (h *wakeHost) state() *hostState {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := &hostState{V: hostProto, SID: h.cfg.SID, Pid: h.cmd.Process.Pid, Ready: h.ready, Busy: h.busy,
		Model: h.model, Mode: h.mode, Closing: h.closing}
	if h.perm != nil {
		p := *h.perm
		st.Perm = &p
	}
	return st
}

func (h *wakeHost) serve(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go h.handle(conn)
	}
}

func (h *wakeHost) handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(headlessCtlWait + 5*time.Second))
	var req hostReq
	r := bufio.NewReader(io.LimitReader(conn, 64<<20))
	line, err := r.ReadBytes('\n')
	if err != nil || json.Unmarshal(line, &req) != nil {
		return
	}
	rep := hostReply{OK: true}
	if err := h.do(req); err != nil {
		rep = hostReply{Err: err.Error()}
	}
	rep.State = h.state()
	b, _ := json.Marshal(rep)
	_, _ = conn.Write(append(b, '\n'))
}

func (h *wakeHost) do(req hostReq) error {
	if req.Op == "state" {
		return nil
	}
	h.mu.Lock()
	closing := h.closing
	h.mu.Unlock()
	if closing != "" {
		return errors.New("closing: " + closing)
	}
	switch req.Op {
	case "send":
		if !json.Valid(req.Line) {
			return errors.New("send: not one JSON line")
		}
		h.mu.Lock()
		h.busy, h.last = true, time.Now()
		h.mu.Unlock()
		return h.write(append(append([]byte(nil), req.Line...), '\n'))
	case "answer":
		h.mu.Lock()
		p := h.perm
		if p == nil || p.RequestID != req.RequestID {
			h.mu.Unlock()
			return errors.New("no such question")
		}
		h.perm = nil
		h.mu.Unlock()
		switch {
		case !req.Allow && req.Message != "":
			return h.write(permissionDenyLine(p.RequestID, req.Message))
		case !req.Allow:
			return h.write(permissionReplyLine(p.RequestID, false, nil))
		case len(req.Input) > 0:
			return h.write(permissionReplyLine(p.RequestID, true, req.Input))
		}
		return h.write(permissionReplyLine(p.RequestID, true, p.Input))
	case "control":
		if req.Subtype == "initialize" {
			return errors.New("control: not allowed")
		}
		return h.control(req)
	case "stop":
		go h.stop(orStr(req.Why, "stopped"))
		return nil
	}
	return errors.New("unknown op " + strconv.Quote(req.Op))
}

// control sends one control request and waits for the CLI's answer.
func (h *wakeHost) control(req hostReq) error {
	h.mu.Lock()
	id := h.nextID()
	var line []byte
	switch {
	case req.Subtype == "initialize":
		line = controlLine(id, streamControlSubtype{Subtype: "initialize"})
	case req.Subtype == "interrupt":
		line = interruptLine(id)
		if p := h.perm; p != nil {
			// an open question is refused first, as Esc does on a dialog
			h.perm = nil
			h.mu.Unlock()
			_ = h.write(permissionReplyLine(p.RequestID, false, nil))
			h.mu.Lock()
		}
	case req.Subtype == "set_model" && hostModelRE.MatchString(req.Model):
		line = setModelLine(id, req.Model)
	case req.Subtype == "set_permission_mode" && hostModes[req.Mode]:
		line = setModeLine(id, req.Mode)
	default:
		h.mu.Unlock()
		return errors.New("control: not allowed")
	}
	ch := make(chan *streamControlReply, 1)
	h.waits[id] = ch
	h.mu.Unlock()
	if err := h.write(line); err != nil {
		return err
	}
	select {
	case r := <-ch:
		if r.Subtype != "success" {
			return errors.New(orStr(r.Error, "refused"))
		}
		if req.Subtype == "set_permission_mode" {
			h.mu.Lock()
			h.mode = req.Mode
			h.mu.Unlock()
		}
		if req.Subtype == "set_model" {
			h.mu.Lock()
			h.model = req.Model // the next init line names the full id
			h.mu.Unlock()
		}
		return nil
	case <-time.After(headlessCtlWait):
	case <-h.done:
	}
	h.mu.Lock()
	delete(h.waits, id)
	h.mu.Unlock()
	return errors.New("control: no answer from Claude Code")
}

// heldByOther: a live process other than self holds sid, by the CLI's own pid
// registry in home. A dead pid's leftover entry does not count.
func heldByOther(home, sid string, self int) bool {
	regs, _ := filepath.Glob(filepath.Join(home, ".claude", "sessions", "*.json"))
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
