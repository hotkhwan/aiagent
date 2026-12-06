package world

import (
	"bufio"
	"encoding/json"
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
// logs every stdin line to $FAKE_HOME/stdin.log.
func TestFakeClaudeProcess(t *testing.T) {
	if os.Getenv("AIAGENT_FAKE_CLAUDE") != "1" {
		t.Skip("helper process")
	}
	home := os.Getenv("FAKE_HOME")
	sid := ""
	for i, a := range os.Args {
		if a == "--resume" && i+1 < len(os.Args) {
			sid = os.Args[i+1]
		}
	}
	reg := filepath.Join(home, ".claude", "sessions", fmt.Sprintf("%d.json", os.Getpid()))
	_ = os.MkdirAll(filepath.Dir(reg), 0o700)
	b, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "sessionId": sid, "kind": "interactive", "entrypoint": "sdk-cli"})
	_ = os.WriteFile(reg, b, 0o600)
	defer os.Remove(reg)
	log, _ := os.OpenFile(filepath.Join(home, "stdin.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	defer log.Close()
	out := func(s string) { fmt.Println(s) }
	out(`{"type":"system","subtype":"init","session_id":"` + sid + `"}`)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		line := in.Text()
		fmt.Fprintln(log, line)
		ev, _ := parseStreamLine([]byte(line))
		switch {
		case ev.Type == "user" && strings.Contains(line, "perm"):
			out(capturedCanUseTool)
			if !in.Scan() {
				return
			}
			fmt.Fprintln(log, in.Text())
			out(`{"type":"assistant","message":{"content":[{"type":"text","text":"after verdict"}]}}`)
			out(capturedResult)
		case ev.Type == "user" && strings.Contains(line, "slow"):
			// a long turn: it ends when interrupted (or stdin closes)
			continue
		case ev.Type == "user":
			out(capturedResult)
		case ev.Type == "control_request" && ev.Request != nil && ev.Request.Subtype == "interrupt":
			out(`{"type":"control_response","response":{"subtype":"success","request_id":"` + ev.RequestID + `"}}`)
			out(capturedResult)
		}
	}
}

func fakeWake(t *testing.T, home, state string) *HeadlessWake {
	t.Helper()
	h := NewHeadlessWake("claude", home, state)
	h.Watch = 20 * time.Millisecond
	h.newCmd = func(name string, args ...string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestFakeClaudeProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "AIAGENT_FAKE_CLAUDE=1", "FAKE_HOME="+home)
		return cmd
	}
	t.Cleanup(h.StopAll)
	return h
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

func TestHeadlessWakeCarriesMessagesOnOneStdin(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	h := fakeWake(t, home, state)
	if err := h.Start(wakeTestSID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if !h.Live(wakeTestSID) {
		t.Fatal("a started wake is live")
	}
	for _, m := range []string{"first", "second"} {
		if err := h.Send(wakeTestSID, m); err != nil {
			t.Fatal(err)
		}
		eventually(t, m+" settles", func() bool { return !h.Busy(wakeTestSID) })
	}
	log := stdinLog(home)
	if !strings.Contains(log, `"content":"first"`) || !strings.Contains(log, `"content":"second"`) {
		t.Fatalf("stdin got:\n%s", log)
	}
}

func TestHeadlessWakeStartTwiceKeepsOneProcess(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	h := fakeWake(t, home, state)
	if err := h.Start(wakeTestSID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	pid := h.Pid(wakeTestSID)
	if err := h.Start(wakeTestSID, t.TempDir()); err != nil {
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
		home, state := t.TempDir(), t.TempDir()
		h := fakeWake(t, home, state)
		if err := h.Start(wakeTestSID, t.TempDir()); err != nil {
			t.Fatal(err)
		}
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

func TestHeadlessWakeLockKeepsASecondInstanceOut(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	a := fakeWake(t, home, state)
	b := fakeWake(t, home, state)
	if err := a.Start(wakeTestSID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(wakeTestSID, t.TempDir()); err == nil {
		t.Fatal("a second aiagent on the same state dir must not start a second writer")
	}
	a.Stop(wakeTestSID) // returns once the CLI has ended and the lock is free
	if err := b.Start(wakeTestSID, t.TempDir()); err != nil {
		t.Fatalf("the lock is free once a stopped: %v", err)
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
	home, state := t.TempDir(), t.TempDir()
	writeHolder(t, home, wakeTestSID)
	h := fakeWake(t, home, state)
	if err := h.Start(wakeTestSID, t.TempDir()); err == nil {
		t.Fatal("never a second writer: a terminal holds the session")
	}
}

func TestHeadlessWakeHandsOverWhenATerminalOpensTheSession(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	h := fakeWake(t, home, state)
	if err := h.Start(wakeTestSID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := h.Send(wakeTestSID, "slow work"); err != nil {
		t.Fatal(err)
	}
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
	home, state := t.TempDir(), t.TempDir()
	h := fakeWake(t, home, state)
	if err := h.Start(wakeTestSID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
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
	home, state := t.TempDir(), t.TempDir()
	h := fakeWake(t, home, state)
	h.IdleFor = 50 * time.Millisecond
	if err := h.Start(wakeTestSID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the idle wake stops", func() bool { return h.Ended(wakeTestSID) != "" })
	if why := h.Ended(wakeTestSID); !strings.Contains(why, "idle") {
		t.Fatalf("ended %q", why)
	}
}

func TestHeadlessWakeRemembersWhatItWokeAcrossRestarts(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	h := fakeWake(t, home, state)
	if h.Woke(wakeTestSID) {
		t.Fatal("not woken yet")
	}
	if err := h.Start(wakeTestSID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if !fakeWake(t, home, state).Woke(wakeTestSID) {
		t.Fatal("a restarted service still knows it woke this session")
	}
}

func TestHeadlessWakeRefusesAnythingButASessionID(t *testing.T) {
	h := fakeWake(t, t.TempDir(), t.TempDir())
	if err := h.Start("--dangerously-skip-permissions", t.TempDir()); err == nil {
		t.Fatal("only a session id may become an argument")
	}
}

func TestNilHeadlessWakeIsOff(t *testing.T) {
	var h *HeadlessWake
	if h.Live(wakeTestSID) || h.HasPrompt(wakeTestSID) || h.Prompt(wakeTestSID) != nil || h.Owns(wakeTestSID, 1) || h.Woke(wakeTestSID) {
		t.Fatal("a nil wake is off")
	}
}
