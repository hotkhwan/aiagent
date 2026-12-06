package world

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const wakeTestSID = "3536e346-726e-4436-8c97-369293f4366e"

// TestFakeClaudeProcess is not a test: run with AIAGENT_FAKE_CLAUDE=1 it plays
// `claude -p --input-format stream-json --output-format stream-json
// --permission-prompt-tool stdio`, with the line shapes measured on 2.1.325.
// It registers itself in $FAKE_HOME/.claude/sessions as the real CLI does, and
// logs its argv and every stdin line to $FAKE_HOME/stdin.log.
// FAKE_EXIT=1 makes it fail at once, as a CLI without these flags does.
func TestFakeClaudeProcess(t *testing.T) {
	if os.Getenv("AIAGENT_FAKE_CLAUDE") != "1" {
		t.Skip("helper process")
	}
	if os.Getenv("FAKE_EXIT") == "1" {
		fmt.Fprintln(os.Stderr, "error: unknown option '--permission-prompt-tool'")
		os.Exit(1)
	}
	home := os.Getenv("FAKE_HOME")
	sid, mode := "", "default"
	for i, a := range os.Args {
		if a == "--resume" && i+1 < len(os.Args) {
			sid = os.Args[i+1]
		}
		if a == "--permission-mode" && i+1 < len(os.Args) {
			mode = os.Args[i+1]
		}
	}
	reg := filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", os.Getpid()))
	_ = os.MkdirAll(filepath.Dir(reg), 0o700)
	b, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "sessionId": sid, "kind": "interactive", "entrypoint": "sdk-cli"})
	_ = os.WriteFile(reg, b, 0o600)
	defer os.Remove(reg)
	log, _ := os.OpenFile(filepath.Join(home, "stdin.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	defer log.Close()
	fmt.Fprintln(log, "ARGV", strings.Join(os.Args, " "))
	out := func(s string) { fmt.Println(s) }
	ctlOK := func(id string) {
		out(`{"type":"control_response","response":{"subtype":"success","request_id":"` + id + `","response":{}}}`)
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for in.Scan() {
		line := in.Text()
		fmt.Fprintln(log, line)
		ev, _ := parseStreamLine([]byte(line))
		switch {
		case ev.Type == "user":
			out(`{"type":"system","subtype":"init","session_id":"` + sid + `","model":"claude-haiku-5-5","permissionMode":"` + mode + `"}`)
		}
		switch {
		case ev.Type == "user" && strings.Contains(line, "perm"):
			out(capturedCanUseTool)
		case ev.Type == "user" && strings.Contains(line, "ask"):
			out(capturedAsk)
		case ev.Type == "user" && strings.Contains(line, "slow"):
			// a long turn: it ends when interrupted (or stdin closes)
			out(`{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}`)
		case ev.Type == "user":
			out(capturedResult)
		case ev.Type == "control_response":
			// a verdict on the open question: the turn goes on and ends
			out(`{"type":"assistant","message":{"content":[{"type":"text","text":"after verdict"}]}}`)
			out(capturedResult)
		case ev.Type == "control_request" && ev.Request != nil && ev.Request.Subtype == "interrupt":
			ctlOK(ev.RequestID)
			out(capturedResult)
		case ev.Type == "control_request" && strings.Contains(line, "bogus"):
			out(`{"type":"control_response","response":{"subtype":"error","request_id":"` + ev.RequestID + `","error":"Model 'bogus' not found"}}`)
		case ev.Type == "control_request" && strings.Contains(line, "set_permission_mode"):
			var r struct {
				Request struct{ Mode string } `json:"request"`
			}
			_ = json.Unmarshal([]byte(line), &r)
			mode = r.Request.Mode
			ctlOK(ev.RequestID)
			out(`{"type":"system","subtype":"status","status":null,"permissionMode":"` + mode + `"}`)
		case ev.Type == "control_request":
			ctlOK(ev.RequestID)
		}
	}
}

// shortTemp is a temp dir short enough for a unix socket path inside it.
func shortTemp(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "hw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// fakeWake is a HeadlessWake whose hosts run in this test process (as the
// tmux pane would run `aiagent wake-host`), each with the fake CLI.
func fakeWake(t *testing.T, home, state string, env ...string) *HeadlessWake {
	t.Helper()
	h := NewHeadlessWake("claude", home, state)
	h.Watch = 20 * time.Millisecond
	h.StartWait = 5 * time.Second
	h.Exe = "aiagent"
	h.Launch = func(sid, dir string, argv []string) error {
		cfg := hostConfigFromArgv(t, argv)
		cfg.newCmd = func(name string, args ...string) *exec.Cmd {
			cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestFakeClaudeProcess$", "--"}, args...)...)
			cmd.Env = append(append(os.Environ(), "AIAGENT_FAKE_CLAUDE=1", "FAKE_HOME="+home), env...)
			return cmd
		}
		go func() { _ = RunWakeHost(cfg) }()
		return nil
	}
	t.Cleanup(func() { stopAllHosts(h) })
	return h
}

// hostConfigFromArgv reads the argv Start hands to Launch, as wakeHostCmd does.
func hostConfigFromArgv(t *testing.T, argv []string) WakeHostConfig {
	t.Helper()
	if len(argv) < 2 || argv[1] != "wake-host" {
		t.Fatalf("argv %q", argv)
	}
	var cfg WakeHostConfig
	for i := 2; i+1 < len(argv); i += 2 {
		v := argv[i+1]
		switch argv[i] {
		case "--sid":
			cfg.SID = v
		case "--dir":
			cfg.Dir = v
		case "--state":
			cfg.StateDir = v
		case "--home":
			cfg.Home = v
		case "--bin":
			cfg.Bin = v
		case "--model":
			cfg.Model = v
		case "--mode":
			cfg.Mode = v
		case "--watch":
			cfg.Watch, _ = time.ParseDuration(v)
		case "--idle":
			cfg.IdleFor, _ = time.ParseDuration(v)
		default:
			t.Fatalf("unknown flag %q", argv[i])
		}
	}
	return cfg
}

// stopAllHosts stops every host of h and waits for each to end.
func stopAllHosts(h *HeadlessWake) {
	socks, _ := filepath.Glob(filepath.Join(headlessDir(h.StateDir), "*.sock"))
	for _, s := range socks {
		sid := strings.TrimSuffix(filepath.Base(s), ".sock")
		_ = h.Stop(sid)
		deadline := time.Now().Add(15 * time.Second)
		for h.state(sid) != nil && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func stdinLog(home string) string {
	b, _ := os.ReadFile(filepath.Join(home, "stdin.log"))
	return string(b)
}

func startFake(t *testing.T, env ...string) (h *HeadlessWake, home string) {
	t.Helper()
	home = shortTemp(t)
	h = fakeWake(t, home, shortTemp(t), env...)
	if err := h.Start(wakeTestSID, t.TempDir(), "haiku", "auto"); err != nil {
		t.Fatal(err)
	}
	return h, home
}

func TestHeadlessWakeCarriesMessagesOnOneStdin(t *testing.T) {
	h, home := startFake(t)
	if !h.Live(wakeTestSID) {
		t.Fatal("a started wake is live")
	}
	for _, m := range []string{"first", "สวัสดีครับ " + strings.Repeat("ข้อความยาวภาษาไทย ", 400)} {
		if err := h.Send(wakeTestSID, m); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the turn settles", func() bool { return !h.Busy(wakeTestSID) })
	}
	log := stdinLog(home)
	if !strings.Contains(log, `"content":"first"`) || !strings.Contains(log, strings.Repeat("ข้อความยาวภาษาไทย ", 400)) {
		t.Fatalf("stdin got:\n%.400s", log)
	}
}

func TestHeadlessWakeStartsWithTheSessionsModelAndMode(t *testing.T) {
	_, home := startFake(t)
	eventually(t, "the argv is logged", func() bool { return strings.Contains(stdinLog(home), "ARGV") })
	if log := stdinLog(home); !strings.Contains(log, "--model haiku") || !strings.Contains(log, "--permission-mode auto") {
		t.Fatalf("argv:\n%s", log)
	}
}

func TestHeadlessWakeStartTwiceKeepsOneProcess(t *testing.T) {
	h, _ := startFake(t)
	pid := h.Pid(wakeTestSID)
	if err := h.Start(wakeTestSID, t.TempDir(), "", ""); err != nil {
		t.Fatal(err)
	}
	if h.Pid(wakeTestSID) != pid {
		t.Fatal("a second Start must reuse the running wake")
	}
	if !h.Owns(wakeTestSID, pid) || h.Owns(wakeTestSID, pid+1) {
		t.Fatal("Owns names exactly the wake's own process")
	}
}

func TestHeadlessWakePermissionBecomesAPromptAnsweredFromTheWeb(t *testing.T) {
	for _, tc := range []struct {
		pick int
		want string
	}{{1, `"behavior":"allow","updatedInput":{"command":"echo hello > out.txt"`}, {2, `"behavior":"deny"`}} {
		h, home := startFake(t)
		if err := h.Send(wakeTestSID, "needs perm"); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the question shows", func() bool { return h.Prompt(wakeTestSID) != nil })
		p := h.Prompt(wakeTestSID)
		if !strings.Contains(p.Question, "Bash") || len(p.Options) != 2 || !strings.Contains(p.Options[0].Detail, "echo hello") {
			t.Fatalf("prompt %+v", p)
		}
		if err := h.Answer(wakeTestSID, tc.pick); err != nil {
			t.Fatal(err)
		}
		if h.HasPrompt(wakeTestSID) {
			t.Fatal("an answered question is gone")
		}
		if err := h.Answer(wakeTestSID, 1); err == nil {
			t.Fatal("a second answer has no question to go to")
		}
		eventually(t, "the turn ends", func() bool { return !h.Busy(wakeTestSID) })
		if log := stdinLog(home); !strings.Contains(log, `"request_id":"0fe8f41d-b9b2-416c-ad45-7854c5b64316"`) || !strings.Contains(log, tc.want) {
			t.Fatalf("pick %d: stdin got:\n%s", tc.pick, log)
		}
	}
}

func TestHeadlessWakeAskUserQuestionIsTheWebsAskDialog(t *testing.T) {
	h, home := startFake(t)
	if err := h.Send(wakeTestSID, "please ask me"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the question shows", func() bool { return h.HasPrompt(wakeTestSID) })
	p := h.Prompt(wakeTestSID)
	if p.Ask == nil || len(p.Ask.Questions) != 2 || !p.Ask.Questions[1].MultiSelect || !p.Ask.Questions[0].FreeText {
		t.Fatalf("ask %+v", p.Ask)
	}
	if err := h.Answer(wakeTestSID, 1); err == nil {
		t.Fatal("one option cannot answer two questions")
	}
	req := AskRequest{Tabs: []string{"Color", "Size"}, Submit: true, Answers: []AskAnswer{
		{Tab: 0, Question: p.Ask.Questions[0].Question, Text: "เขียวอ่อน"},
		{Tab: 1, Question: p.Ask.Questions[1].Question, Options: []string{"S", "L"}},
	}}
	if err := req.check(); err != nil {
		t.Fatal(err)
	}
	if err := h.AnswerAsk(wakeTestSID, req); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the turn ends", func() bool { return !h.Busy(wakeTestSID) })
	if log := stdinLog(home); !strings.Contains(log, `"answers":{"คุณชอบสีอะไรมากกว่ากัน?":"เขียวอ่อน","คุณต้องการขนาดอะไร? (เลือกได้มากกว่า 1)":"S, L"}`) {
		t.Fatalf("stdin got:\n%s", log)
	}
}

func TestHeadlessWakeAskChatAboutThisDeclines(t *testing.T) {
	h, home := startFake(t)
	_ = h.Send(wakeTestSID, "please ask me")
	eventually(t, "the question shows", func() bool { return h.HasPrompt(wakeTestSID) })
	if err := h.AnswerAsk(wakeTestSID, AskRequest{Tabs: []string{"Color", "Size"}, Chat: true}); err != nil {
		t.Fatal(err)
	}
	if log := stdinLog(home); !strings.Contains(log, `"behavior":"deny","message":"`+chatInstead) {
		t.Fatalf("stdin got:\n%s", log)
	}
}

func TestHeadlessWakeModelModeAndInterruptAreControlRequests(t *testing.T) {
	h, home := startFake(t)
	if err := h.SetModel(wakeTestSID, "sonnet"); err != nil {
		t.Fatal(err)
	}
	if err := h.SetModel(wakeTestSID, "bogus"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("a refused model says why: %v", err)
	}
	mode, footer, err := h.CycleMode(wakeTestSID) // auto → default
	if err != nil || mode != "" || footer == "" {
		t.Fatalf("cycle from auto: %q %q %v", mode, footer, err)
	}
	if mode, _, _ = h.CycleMode(wakeTestSID); mode != "accept-edits" {
		t.Fatalf("default → %q", mode)
	}
	_ = h.Send(wakeTestSID, "slow work")
	eventually(t, "busy", func() bool { return h.Busy(wakeTestSID) })
	if err := h.Interrupt(wakeTestSID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the turn ends", func() bool { return !h.Busy(wakeTestSID) })
	log := stdinLog(home)
	for _, want := range []string{`"subtype":"set_model","model":"sonnet"`, `"subtype":"set_permission_mode","mode":"default"`,
		`"subtype":"set_permission_mode","mode":"acceptEdits"`, `"subtype":"interrupt"`} {
		if !strings.Contains(log, want) {
			t.Fatalf("missing %s in:\n%s", want, log)
		}
	}
}

func TestHeadlessWakeSurvivesAServiceRestart(t *testing.T) {
	home, state := shortTemp(t), shortTemp(t)
	before := fakeWake(t, home, state)
	if err := before.Start(wakeTestSID, t.TempDir(), "", ""); err != nil {
		t.Fatal(err)
	}
	_ = before.Send(wakeTestSID, "slow work")
	eventually(t, "busy", func() bool { return before.Busy(wakeTestSID) })
	// the service restarts: a new hub with nothing in memory
	after := NewHeadlessWake("claude", home, state)
	if !after.Live(wakeTestSID) || !after.Busy(wakeTestSID) || !after.Woke(wakeTestSID) {
		t.Fatal("a restarted service finds the running turn")
	}
	if err := after.Interrupt(wakeTestSID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the turn ends", func() bool { return !after.Busy(wakeTestSID) })
	if err := after.Send(wakeTestSID, "next"); err != nil {
		t.Fatal(err)
	}
}

func TestHeadlessWakeHostLockKeepsASecondHostOut(t *testing.T) {
	h, home := startFake(t)
	cfg := WakeHostConfig{SID: wakeTestSID, Dir: t.TempDir(), StateDir: h.StateDir, Home: home, Bin: "claude",
		newCmd: func(string, ...string) *exec.Cmd { t.Fatal("a locked-out host starts no CLI"); return nil }}
	if err := RunWakeHost(cfg); !errors.Is(err, errHostLocked) {
		t.Fatalf("a second host on the same session: %v", err)
	}
	if !h.Live(wakeTestSID) {
		t.Fatal("the first host is untouched")
	}
}

func TestHeadlessWakeStartFailureSaysSoForTheFallback(t *testing.T) {
	h := fakeWake(t, shortTemp(t), shortTemp(t), "FAKE_EXIT=1")
	err := h.Start(wakeTestSID, t.TempDir(), "", "")
	if !isHeadlessStart(err) {
		t.Fatalf("a CLI that cannot run headless is a start failure: %v", err)
	}
	if why := h.Ended(wakeTestSID); !strings.Contains(why, "exited 1") {
		t.Fatalf("ended %q", why)
	}
	if h.Live(wakeTestSID) {
		t.Fatal("nothing is left running")
	}
}

// writeHolder registers another live Claude Code process (this test process)
// as holding sid, as a terminal `claude --resume` does.
func writeHolder(t *testing.T, home, sid string) {
	t.Helper()
	p := filepath.Join(home, ".claude", "sessions", "holder.json")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	b, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "sessionId": sid, "kind": "interactive", "entrypoint": "cli"})
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestHeadlessWakeRefusesASessionATerminalHolds(t *testing.T) {
	home := shortTemp(t)
	writeHolder(t, home, wakeTestSID)
	h := fakeWake(t, home, shortTemp(t))
	err := h.Start(wakeTestSID, t.TempDir(), "", "")
	if err == nil || isHeadlessStart(err) {
		t.Fatalf("never a second writer, and no tmux fallback either: %v", err)
	}
	for _, w := range []string{"เทอร์มินัล", "terminal", "tmux", "ปิดที่นั่น"} {
		if strings.Contains(err.Error(), w) {
			t.Fatalf("the reason asks nothing of the person: %v", err)
		}
	}
}

func TestHeadlessWakeHandsOverWhenATerminalOpensTheSession(t *testing.T) {
	h, home := startFake(t)
	if err := h.Send(wakeTestSID, "slow work"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "busy", func() bool { return h.Busy(wakeTestSID) })
	writeHolder(t, home, wakeTestSID)
	eventually(t, "the wake stops", func() bool { return h.Ended(wakeTestSID) != "" })
	if !strings.Contains(stdinLog(home), `"subtype":"interrupt"`) {
		t.Fatalf("a busy wake is interrupted before it lets go:\n%s", stdinLog(home))
	}
	if why := h.Ended(wakeTestSID); !strings.Contains(why, "handover") {
		t.Fatalf("ended %q", why)
	}
	if err := h.Send(wakeTestSID, "late"); err == nil {
		t.Fatal("a handed-over session takes no more messages here")
	}
}

func TestHeadlessWakeHandoverDeniesAnOpenQuestion(t *testing.T) {
	h, home := startFake(t)
	if err := h.Send(wakeTestSID, "needs perm"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the question shows", func() bool { return h.HasPrompt(wakeTestSID) })
	writeHolder(t, home, wakeTestSID)
	eventually(t, "the wake stops", func() bool { return h.Ended(wakeTestSID) != "" })
	if !strings.Contains(stdinLog(home), `"behavior":"deny"`) {
		t.Fatalf("an open question is denied, never left hanging:\n%s", stdinLog(home))
	}
}

func TestHeadlessWakeStopsWhenIdle(t *testing.T) {
	home := shortTemp(t)
	h := fakeWake(t, home, shortTemp(t))
	h.IdleFor = 500 * time.Millisecond
	if err := h.Start(wakeTestSID, t.TempDir(), "", ""); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the idle wake stops", func() bool { return h.Ended(wakeTestSID) != "" })
	if why := h.Ended(wakeTestSID); !strings.Contains(why, "idle") {
		t.Fatalf("ended %q", why)
	}
}

func TestHeadlessWakeStopFromTheWeb(t *testing.T) {
	h, _ := startFake(t)
	if err := h.Stop(wakeTestSID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it ends", func() bool { return h.Ended(wakeTestSID) != "" })
	if err := h.Start(wakeTestSID, t.TempDir(), "", ""); err != nil {
		t.Fatalf("the next message wakes it again: %v", err)
	}
}

func TestHeadlessWakeAttachesUploadedPicturesOnly(t *testing.T) {
	state := shortTemp(t)
	h := NewHeadlessWake("claude", shortTemp(t), state)
	_ = os.MkdirAll(h.Uploads, 0o700)
	pic := filepath.Join(h.Uploads, "20261206-091500-0123456789abcdef.png")
	_ = os.WriteFile(pic, []byte("PNGDATA"), 0o600)
	other := filepath.Join(state, "20261206-091500-0123456789abcdef.png") // not in uploads
	_ = os.WriteFile(other, []byte("SECRET"), 0o600)
	got := h.pictures("รูปแนบ 1: " + pic + "\nรูปแนบ 2: " + other + "\nอีกครั้ง " + pic)
	if len(got) != 1 || got[0].MediaType != "image/png" || got[0].Data != "UE5HREFUQQ==" {
		t.Fatalf("got %+v", got)
	}
}

func TestLastPermissionModeReadsTheTranscriptsLast(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.jsonl")
	_ = os.WriteFile(p, []byte(`{"type":"user","permissionMode":"default"}`+"\n"+`{"type":"user","permissionMode":"auto"}`+"\n"), 0o600)
	if got := lastPermissionMode(p); got != "auto" {
		t.Fatalf("got %q", got)
	}
	if got := lastPermissionMode(filepath.Join(t.TempDir(), "none")); got != "" {
		t.Fatalf("missing file: %q", got)
	}
}

func TestHeadlessWakeRefusesAnythingButASessionID(t *testing.T) {
	h := fakeWake(t, shortTemp(t), shortTemp(t))
	if err := h.Start("--dangerously-skip-permissions", t.TempDir(), "", ""); err == nil {
		t.Fatal("only a session id may become an argument")
	}
	if err := RunWakeHost(WakeHostConfig{SID: wakeTestSID, Mode: "--x", StateDir: shortTemp(t)}); err == nil {
		t.Fatal("the host takes only a known mode")
	}
	if err := RunWakeHost(WakeHostConfig{SID: wakeTestSID, Model: "--settings=/x", StateDir: shortTemp(t)}); err == nil {
		t.Fatal("the host takes only a model name")
	}
}

func TestNilHeadlessWakeIsOff(t *testing.T) {
	var h *HeadlessWake
	if h.Live(wakeTestSID) || h.HasPrompt(wakeTestSID) || h.Prompt(wakeTestSID) != nil || h.Owns(wakeTestSID, 1) || h.Woke(wakeTestSID) {
		t.Fatal("a nil wake is off")
	}
}

// Owner, 2026-12-06: any session the person can see, they can message. With
// headless wake on, a session open in Claude Code on the computer takes a
// message into the outbox; it goes, woken headless, once that window closes.
func TestASessionOpenOnTheComputerTakesAMessageLater(t *testing.T) {
	c := &Collector{Headless: NewHeadlessWake("claude", shortTemp(t), shortTemp(t))}
	s := Session{RuntimeType: "claudeCode", Kind: "interactive", Live: true, Cwd: "/tmp/x", SessionID: wakeTestSID}
	s.home = c.serviceHome()
	c.decideMessage(&s)
	if s.MessageVia != "later" || s.MessageBlocked != "" {
		t.Fatalf("via=%q blocked=%q", s.MessageVia, s.MessageBlocked)
	}
	if err := errHeldElsewhere(); !isRelayBusy(err) || !isHeld(err) {
		t.Fatal("a held session's message waits in the outbox")
	}
	for _, w := range []string{"เทอร์มินัล", "terminal", "tmux", "ปิดที่นั่น"} {
		if strings.Contains(heldElsewhere, w) {
			t.Fatalf("the reason asks nothing of the person: %q", heldElsewhere)
		}
	}
	// one this service woke before keeps "sdk-cli" in its transcript, and is
	// still the owner's session
	_ = os.MkdirAll(c.Headless.dir(), 0o700)
	_ = os.WriteFile(filepath.Join(c.Headless.dir(), wakeTestSID+".woken"), nil, 0o600)
	w := s
	w.MessageVia, w.entrypoint = "", "sdk-cli"
	c.decideMessage(&w)
	if w.MessageVia != "later" {
		t.Fatalf("a session this service woke: via=%q blocked=%q", w.MessageVia, w.MessageBlocked)
	}
	off := &Collector{}
	o := Session{RuntimeType: "claudeCode", Kind: "interactive", Live: true, Cwd: "/tmp/x", SessionID: wakeTestSID}
	o.home = off.serviceHome()
	off.decideMessage(&o)
	if o.MessageVia != "" {
		t.Fatalf("with headless off nothing changes: via=%q", o.MessageVia)
	}
}
