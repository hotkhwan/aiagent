package world

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// roomCollector is a room's instance (IsUserRoom) that systemd handed the
// host's shared Claude token (claude.env).
func roomCollector(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.col.IsUserRoom = true
	e.col.ClaudeEnv = func(k string) string {
		if k == "CLAUDE_CODE_OAUTH_TOKEN" {
			return "sk-ant-oat01-shared-token-for-every-room"
		}
		return ""
	}
	e.col.ProcRoot = filepath.Join(t.TempDir(), "no-proc")
	e.col.Workspaces = []workspaceEntry{{name: "w", session: "w", dir: t.TempDir(), provider: "claude"}}
	return e
}

func signInRoom(t *testing.T, e *env) {
	t.Helper()
	writeFile(t, filepath.Join(e.home, ".claude", ".credentials.json"), `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-anna-own","subscriptionType":"pro"}}`)
}

func spawnedClaude(t *testing.T, e *env) []string {
	t.Helper()
	no := false
	if _, err := e.col.CreateSession(context.Background(), CreateSessionRequest{Workspace: "w", Provider: "claude", Worktree: &no, Role: RoleUser}); err != nil {
		t.Fatal(err)
	}
	for _, c := range e.runner.callsTo("tmux") {
		if len(c) > 0 && c[0] == "new-session" {
			return c[slices.Index(c, "--")+1:]
		}
	}
	t.Fatal("no new-session")
	return nil
}

const dropShared = "env -u CLAUDE_CODE_OAUTH_TOKEN "

// Until the room signs in itself it runs on the shared token, and its
// Accounts page says so.
func TestRoomWithoutItsOwnClaudeSignInUsesTheSharedToken(t *testing.T) {
	e := roomCollector(t)
	if argv := strings.Join(spawnedClaude(t, e), " "); strings.HasPrefix(argv, dropShared) {
		t.Fatalf("the shared token was dropped with no own sign-in: %s", argv)
	}
	if a := e.col.claudeAccount(context.Background()); !a.Shared || !a.RoomRestart {
		t.Fatalf("account = %+v, want shared, in a room that restarts", a)
	}
}

// A room that signed in itself uses its own account: the shared token,
// which Claude Code would otherwise put first, is kept out of what it
// starts and of the status it shows.
func TestRoomsOwnClaudeSignInWinsOverTheSharedToken(t *testing.T) {
	e := roomCollector(t)
	signInRoom(t, e)
	if argv := strings.Join(spawnedClaude(t, e), " "); !strings.HasPrefix(argv, dropShared+"claude ") {
		t.Fatalf("spawned with the shared token: %s", argv)
	}
	a := e.col.claudeAccount(context.Background())
	if a.Shared {
		t.Fatalf("account = %+v, want own", a)
	}
	if cur, ok := e.col.claudeCreds().Current(); !ok || cur.Where != "file" {
		t.Fatalf("current sign-in = %+v %v, want the room's file", cur, ok)
	}
	var status []string
	for _, c := range e.runner.calls {
		if slices.Contains(c, "status") {
			status = c
		}
	}
	if !strings.HasPrefix(strings.Join(status, " "), dropShared) {
		t.Fatalf("status read with the shared token: %v", status)
	}
}

// Signing in and out in a room always works on the room's own sign-in.
func TestRoomSignInAndOutNeverUseTheSharedToken(t *testing.T) {
	e := roomCollector(t)
	bin, args, err := e.col.loginArgv("claude", "")
	if err != nil || !strings.HasPrefix(bin+" "+strings.Join(args, " "), dropShared) {
		t.Fatalf("login argv = %s %v %v", bin, args, err)
	}
	// the main service (not a room) keeps the admin's environment as it is
	e.col.IsUserRoom = false
	if bin, _, _ := e.col.loginArgv("claude", ""); bin == "env" {
		t.Fatal("the main service dropped its own token")
	}
}
