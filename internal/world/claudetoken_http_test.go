package world

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// setupTokenTmux fakes the tmux server for `claude setup-token`: the pane runs
// until a code is typed, then shows the token and exits; the save pane runs
// `aiagent claude-token save`, which here writes the file itself.
type setupTokenTmux struct {
	mu      sync.Mutex
	calls   [][]string
	started bool
	typed   bool
	env     ClaudeEnv // what the save pane writes with
	saveRan []string
}

func (r *setupTokenTmux) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, append([]string{bin}, args...))
	if bin != "tmux" || len(args) == 0 {
		return nil, nil
	}
	target := ""
	for i, a := range args {
		if a == "-t" && i+1 < len(args) {
			target = args[i+1]
		}
	}
	setup := strings.HasPrefix(target, "=aiagent-login-claude-token")
	switch args[0] {
	case "new-session":
		for i, a := range args {
			if a == "-s" && args[i+1] == "aiagent-login-claude-token" {
				r.started, r.typed = true, false
			}
			if a == "save" {
				r.saveRan = args
				if _, err := r.env.Set(ctx, testOAT); err != nil {
					return []byte(err.Error()), err
				}
			}
		}
	case "has-session":
		if setup && !r.started {
			return nil, os.ErrNotExist
		}
	case "kill-session":
		if setup {
			r.started = false
		}
	case "send-keys":
		if setup && args[len(args)-1] == "Enter" {
			r.typed = true
		}
	case "capture-pane":
		if setup && r.typed {
			return []byte(testOAT + "\n"), nil
		}
		if setup {
			return []byte("Browser didn't open? Use the url below to sign in:\nhttps://claude.ai/oauth/authorize?code=true&x=1\nPaste code here if prompted >\n"), nil
		}
		return []byte("saved; rooms restarted: 0\n"), nil
	case "list-panes":
		if setup && r.typed {
			return []byte("1 0\n"), nil
		}
		return []byte("0\n"), nil
	case "display-message":
		if setup && !r.typed {
			return []byte("0 \n"), nil
		}
		return []byte("1 0\n"), nil
	}
	return nil, nil
}

func newClaudeTokenEnv(t *testing.T) (*env, *setupTokenTmux, string) {
	t.Helper()
	e := newEnv(t)
	adminTok, err := e.store.Enable("test")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "aiagent", "claude.env")
	r := &setupTokenTmux{env: ClaudeEnv{Path: path, Runner: &systemdRunner{}}}
	e.col.Runner = r
	e.svc.ClaudeToken = &ClaudeTokenSetup{Env: ClaudeEnv{Path: path}, Exe: "/usr/local/bin/aiagent"}
	return e, r, adminTok
}

// Only the admin's own token on the web may see or change the rooms' token:
// a user token and a phone (the admin's too) are refused.
func TestClaudeTokenRoutesAreAdminOnly(t *testing.T) {
	e, r, _ := newClaudeTokenEnv(t)
	_, userTok, err := e.store.AddUser("bob", "bob")
	if err != nil {
		t.Fatal(err)
	}
	_, phone, err := e.store.AddDevice(Identity{Role: RoleAdmin}, DeviceInfo{Name: "AdminPhone"})
	if err != nil {
		t.Fatal(err)
	}
	routes := [][3]string{
		{"GET", "/claude-token", ""},
		{"POST", "/claude-token/start", `{}`},
		{"POST", "/claude-token/code", `{"code":"abcdefgh12345#state"}`},
		{"POST", "/claude-token/cancel", `{}`},
		{"POST", "/claude-token/remove", `{}`},
	}
	for _, tok := range []string{userTok, phone} {
		for _, rt := range routes {
			if code, _, raw := e.do(t, rt[0], apiPrefix+rt[1], tok, rt[2]); code != 403 {
				t.Errorf("%s %s with a non-admin token: %d %s", rt[0], rt[1], code, raw)
			}
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("a refused request ran %q", r.calls)
	}
}

// Without --os-users there are no rooms to hand a token to.
func TestClaudeTokenNeedsRooms(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.store.Enable("test")
	if code, m, _ := e.do(t, "GET", apiPrefix+"/claude-token", admin, ""); code != 200 || m["details"].(map[string]any)["available"] != false {
		t.Errorf("GET = %d %v", code, m)
	}
	if code, _, _ := e.do(t, "POST", apiPrefix+"/claude-token/start", admin, `{}`); code != 409 {
		t.Errorf("start without rooms = %d", code)
	}
}

// Set from the web: start setup-token, open its link, paste the code back.
// The file is written (by the save pane), the status says set and when, and
// the token is nowhere in what the browser gets or in the audit log.
func TestClaudeTokenSetFromTheWeb(t *testing.T) {
	e, r, admin := newClaudeTokenEnv(t)
	code, _, raw := e.do(t, "POST", apiPrefix+"/claude-token/start", admin, `{}`)
	if code != 200 || !strings.Contains(raw, "https://claude.ai/oauth/authorize") {
		t.Fatalf("start = %d %s", code, raw)
	}
	var startArgv []string
	for _, c := range r.calls {
		if len(c) > 1 && c[1] == "new-session" {
			startArgv = c[:slices.Index(c, ";")] // the pane's own command, before tmux's remain-on-exit
		}
	}
	if got := strings.Join(startArgv[len(startArgv)-2:], " "); got != "claude setup-token" {
		t.Errorf("started %q, want claude setup-token", startArgv)
	}
	e.svc.lastWrite = time.Time{} // the next write is a second later in real life
	code, _, raw = e.do(t, "POST", apiPrefix+"/claude-token/code", admin, `{"code":"abcdefgh12345#state"}`)
	if code != 200 {
		t.Fatalf("code = %d %s", code, raw)
	}
	if strings.Contains(raw, "sk-ant") {
		t.Errorf("the answer carries the token: %s", raw)
	}
	if got := r.saveRan; len(got) == 0 || got[0] != "new-session" {
		t.Fatalf("save pane not started: %q", r.calls)
	}
	if strings.Contains(strings.Join(r.saveRan, " "), "sk-ant") {
		t.Errorf("the token is on the save command line: %q", r.saveRan)
	}
	if !strings.Contains(strings.Join(r.saveRan, " "), "/usr/local/bin/aiagent claude-token save --pane aiagent-login-claude-token") {
		t.Errorf("save argv = %q", r.saveRan)
	}
	b, err := os.ReadFile(e.svc.ClaudeToken.Env.Path)
	if err != nil || string(b) != "CLAUDE_CODE_OAUTH_TOKEN="+testOAT+"\n" {
		t.Errorf("file = %q, %v", b, err)
	}
	code, m, raw := e.do(t, "GET", apiPrefix+"/claude-token", admin, "")
	d, _ := m["details"].(map[string]any)
	if code != 200 || d["set"] != true || d["setAt"] == nil || strings.Contains(raw, "sk-ant") {
		t.Errorf("status = %d %s", code, raw)
	}
	log, _ := os.ReadFile(e.auditFP)
	if strings.Contains(string(log), "sk-ant") || !strings.Contains(string(log), "aiagent.claudeTokenCode") {
		t.Errorf("audit log: %s", log)
	}
}

// Remove runs `aiagent claude-token remove` outside the sandbox, as argv.
func TestClaudeTokenRemoveFromTheWeb(t *testing.T) {
	e, r, admin := newClaudeTokenEnv(t)
	if code, _, raw := e.do(t, "POST", apiPrefix+"/claude-token/remove", admin, `{}`); code != 200 {
		t.Fatalf("remove = %d %s", code, raw)
	}
	found := false
	for _, c := range r.calls {
		if strings.Contains(strings.Join(c, " "), "/usr/local/bin/aiagent claude-token remove --env "+e.svc.ClaudeToken.Env.Path) {
			found = true
		}
		if len(c) > 1 && c[1] == "run-shell" {
			t.Errorf("a shell line was run: %q", c)
		}
	}
	if !found {
		t.Errorf("calls = %q", r.calls)
	}
}

// A code of the wrong shape is refused before anything is typed.
func TestClaudeTokenCodeShape(t *testing.T) {
	e, r, admin := newClaudeTokenEnv(t)
	if code, _, _ := e.do(t, "POST", apiPrefix+"/claude-token/code", admin, `{"code":"a b; rm"}`); code != 400 {
		t.Errorf("bad code = %d", code)
	}
	for _, c := range r.calls {
		if len(c) > 1 && c[1] == "send-keys" {
			t.Errorf("typed %q", c)
		}
	}
}
