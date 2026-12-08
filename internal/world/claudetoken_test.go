package world

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// a token of the shape `claude setup-token` prints
var testOAT = "sk-ant-oat01-" + strings.Repeat("Ab3_-", 20)

// systemdRunner fakes systemctl and tmux for the host-wide Claude token.
type systemdRunner struct {
	mu     sync.Mutex
	calls  [][]string
	active string // what `systemctl list-units` prints
	screen string // what `tmux capture-pane` prints
	fail   string // the first argument of calls that fail
}

func (r *systemdRunner) Run(_ context.Context, bin string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, append([]string{bin}, args...))
	if len(args) > 0 && args[0] == r.fail {
		return []byte("refused"), errors.New("exit status 1")
	}
	switch {
	case bin == "systemctl" && len(args) > 0 && args[0] == "list-units":
		return []byte(r.active), nil
	case len(args) > 0 && args[0] == "capture-pane":
		return []byte(r.screen), nil
	}
	return nil, nil
}

func (r *systemdRunner) ran(prefix ...string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if len(c) >= len(prefix) && strings.Join(c[:len(prefix)], "\x00") == strings.Join(prefix, "\x00") {
			return true
		}
	}
	return false
}

// The file is the one packaging/claude-token.sh writes: one line, root only,
// in a root-only folder, so systemd hands the same thing to the rooms.
func TestClaudeEnvSetWritesTheScriptsFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "aiagent")
	r := &systemdRunner{}
	e := ClaudeEnv{Path: filepath.Join(dir, "claude.env"), Runner: r}
	if _, err := e.Set(t.Context(), "  "+testOAT+"\n"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(e.Path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "CLAUDE_CODE_OAUTH_TOKEN=" + testOAT + "\n"; string(b) != want {
		t.Errorf("file = %q, want %q", b, want)
	}
	if fi, _ := os.Stat(e.Path); fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v, want 0600", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("folder mode = %v, want 0700", fi.Mode().Perm())
	}
	if _, err := os.Stat(e.Path + ".new"); !os.IsNotExist(err) {
		t.Errorf("the temporary file is left behind: %v", err)
	}
	if set, at := e.Status(); !set || at.IsZero() {
		t.Errorf("Status() = %v, %v after Set", set, at)
	}
}

// Anything that is not a setup-token token changes nothing, and the error
// never repeats what was given.
func TestClaudeEnvSetRefusesOtherShapes(t *testing.T) {
	for _, bad := range []string{"", "sk-ant-api03-" + strings.Repeat("a", 40), "sk-ant-oat01-short", "sk-ant-oat01-" + strings.Repeat("a", 30) + "\nX=1", "sk-ant-oat01-" + strings.Repeat("a", 30) + ";rm"} {
		dir := t.TempDir()
		r := &systemdRunner{}
		e := ClaudeEnv{Path: filepath.Join(dir, "claude.env"), Runner: r}
		_, err := e.Set(t.Context(), bad)
		if err == nil {
			t.Errorf("Set(%q) accepted", bad)
			continue
		}
		if bad != "" && strings.Contains(err.Error(), bad) {
			t.Errorf("the error repeats the input: %v", err)
		}
		if _, err := os.Stat(e.Path); !os.IsNotExist(err) {
			t.Errorf("Set(%q) wrote the file", bad)
		}
		if len(r.calls) != 0 {
			t.Errorf("Set(%q) restarted rooms: %q", bad, r.calls)
		}
	}
}

// Running rooms are restarted so they read the new token; nothing else is.
func TestClaudeEnvSetRestartsTheRooms(t *testing.T) {
	r := &systemdRunner{active: "aiagent-user-tmux@lew.service loaded active running agent of lew\naiagent-user@lew.service loaded active running AI Agent World instance (lew)\nsshd.service loaded active running x\n"}
	e := ClaudeEnv{Path: filepath.Join(t.TempDir(), "claude.env"), Runner: r}
	rooms, err := e.Set(t.Context(), testOAT)
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 2 {
		t.Fatalf("rooms = %q", rooms)
	}
	if !r.ran("systemctl", "restart", "--no-block", "aiagent-user-tmux@lew.service", "aiagent-user@lew.service") {
		t.Errorf("calls = %q", r.calls)
	}
}

// Remove takes the file away and restarts the rooms, as `remove` in the script.
func TestClaudeEnvRemove(t *testing.T) {
	r := &systemdRunner{active: "aiagent-user@lew.service loaded active running x\n"}
	e := ClaudeEnv{Path: filepath.Join(t.TempDir(), "claude.env"), Runner: r}
	if _, err := e.Set(t.Context(), testOAT); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if set, _ := e.Status(); set {
		t.Error("still set after Remove")
	}
	if _, err := e.Remove(t.Context()); err != nil {
		t.Errorf("a second Remove: %v", err)
	}
}

// save reads the token off the setup-token pane, closes the pane whatever
// happens, and writes the file.
func TestClaudeEnvSaveFromPane(t *testing.T) {
	screen := "Your OAuth token (valid for 1 year):\n\n" + testOAT + "\n\nStore this token securely.\n"
	r := &systemdRunner{screen: screen}
	e := ClaudeEnv{Path: filepath.Join(t.TempDir(), "claude.env"), Runner: r, Tmux: "/usr/bin/tmux"}
	if _, err := e.SaveFromPane(t.Context(), "aiagent-login-claude-token"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(e.Path)
	if string(b) != "CLAUDE_CODE_OAUTH_TOKEN="+testOAT+"\n" {
		t.Errorf("file = %q", b)
	}
	if !r.ran("/usr/bin/tmux", "kill-session", "-t", "=aiagent-login-claude-token") {
		t.Errorf("the pane holding the token was not closed: %q", r.calls)
	}
}

func TestClaudeEnvSaveFromPaneWithoutAToken(t *testing.T) {
	for name, screen := range map[string]string{
		"none": "Paste code here if prompted >\n",
		"two":  testOAT + "\n" + testOAT + "x\n",
	} {
		r := &systemdRunner{screen: screen}
		e := ClaudeEnv{Path: filepath.Join(t.TempDir(), "claude.env"), Runner: r, Tmux: "tmux"}
		_, err := e.SaveFromPane(t.Context(), "aiagent-login-claude-token")
		if err == nil {
			t.Errorf("%s: saved", name)
		} else if strings.Contains(err.Error(), "sk-ant") {
			t.Errorf("%s: the error carries the token: %v", name, err)
		}
		if set, _ := e.Status(); set {
			t.Errorf("%s: a file was written", name)
		}
		if !r.ran("tmux", "kill-session", "-t", "=aiagent-login-claude-token") {
			t.Errorf("%s: the pane was left open", name)
		}
	}
}
