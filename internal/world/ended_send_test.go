package world

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// snapshotSessions reads the snapshot as the caller sees it, by session id.
func snapshotSessions(t *testing.T, e *env, token string) map[string]map[string]any {
	t.Helper()
	code, m, raw := e.do(t, "GET", apiPrefix+"/snapshot", token, "")
	if code != 200 {
		t.Fatalf("snapshot: %d %s", code, raw)
	}
	out := map[string]map[string]any{}
	for _, s := range m["details"].(map[string]any)["sessions"].([]any) {
		sm := s.(map[string]any)
		out[sm["sessionId"].(string)] = sm
	}
	return out
}

func protect(t *testing.T, e *env, id string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.store.dir, protectedFile), []byte(`{"sessions":["`+id+`"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Owner, 2026-12-03 (example-aiagent-host-2, "Example Project"): a finished background job the
// admin pinned is listed as Done, and the web said it "is not running in an
// agcmd tmux window" and refused to send. The server has a route for it
// (attach), so the snapshot must say so and a message must reach it.
func TestAProtectedDoneJobIsSendableByTheAdmin(t *testing.T) {
	e := doneJobEnv(t)
	admin, _ := e.store.Enable("test")
	protect(t, e, doneJob)

	s := snapshotSessions(t, e, admin)[doneJob]
	if s == nil {
		t.Fatal("the done job is not in the admin's snapshot")
	}
	if s["live"] == true || s["messageVia"] != "relay" {
		t.Fatalf("done job: live=%v messageVia=%v, want not live and relay", s["live"], s["messageVia"])
	}
	code, _, raw := e.do(t, "POST", apiPrefix+"/sessions/"+doneJob+"/message", admin, `{"message":"ทำต่อ"}`)
	if code != 200 {
		t.Fatalf("admin message to its done job: %d %s", code, raw)
	}
	if timesTyped(e, "ทำต่อ") != 1 {
		t.Fatal("the message was not typed once into the done job")
	}
}

// A finished session the admin pinned is never woken by a message (wake_test),
// but the admin may resume it. The snapshot says so (resumeFirst), so the web
// offers Resume instead of a dead end; a user never sees it.
func TestAProtectedFinishedSessionTellsTheAdminToResumeFirst(t *testing.T) {
	e := wakeEnv(t)
	admin, _ := e.store.Enable("test")
	_, user, _ := e.store.AddUser("a", "")
	protect(t, e, wakeSession)

	s := snapshotSessions(t, e, admin)[wakeSession]
	if s == nil {
		t.Fatal("the protected session is not in the admin's snapshot")
	}
	if s["resumable"] != nil {
		t.Fatalf("a protected session is marked resumable: %v", s["resumable"])
	}
	if s["resumeFirst"] != true {
		t.Fatalf("resumeFirst = %v, want true for the admin", s["resumeFirst"])
	}
	if u := snapshotSessions(t, e, user)[wakeSession]; u != nil && u["resumeFirst"] != nil {
		t.Fatalf("a user is offered Resume of an admin session: %v", u)
	}

	code, m, _ := e.do(t, "POST", apiPrefix+"/sessions/"+wakeSession+"/message", admin, `{"message":"ทำต่อ"}`)
	if code == 200 {
		t.Fatal("admin woke a protected session by a message")
	}
	if msg, _ := m["message"].(string); !strings.Contains(msg, "เปิดต่อ") {
		t.Fatalf("refusal = %q, want it to say to press เปิดต่อ (Resume) first", msg)
	}

	e.svc.lastWrite = time.Time{} // the one-write-a-second limit is not under test
	if code, _, raw := e.do(t, "POST", apiPrefix+"/sessions/"+wakeSession+"/resume", admin, ""); code != 200 {
		t.Fatalf("admin resume of a protected session: %d %s", code, raw)
	}
	if runs := wakeRuns(e); len(runs) != 1 {
		t.Fatalf("resume runs = %q, want one", runs)
	}
}

// A finished session that cannot be resumed says why, in plain words: no
// tmux, no agcmd, and what to do instead.
func TestAFinishedSessionThatCannotBeResumedSaysWhy(t *testing.T) {
	c := &Collector{}
	base := Session{RuntimeType: "claudeCode", Cwd: "/tmp/x", SessionID: "0123abcd-0123-4abc-8abc-0123456789ab"}
	base.home = c.serviceHome()
	for _, tc := range []struct {
		name string
		edit func(s *Session)
		want string
	}{
		{"codex", func(s *Session) { s.RuntimeType = "codexCli" }, "Claude Code"},
		{"sdk", func(s *Session) { s.entrypoint = "sdk-ts" }, "Agent SDK"},
		{"no folder", func(s *Session) { s.Cwd = "" }, "โฟลเดอร์"},
		{"another home", func(s *Session) { s.home = "/elsewhere" }, "ผู้ใช้อื่น"},
	} {
		s := base
		tc.edit(&s)
		c.decideMessage(&s)
		if s.Resumable {
			t.Errorf("%s: resumable", tc.name)
		}
		why := s.MessageBlocked
		if !strings.Contains(why, tc.want) || !strings.Contains(why, "+ เปิด session") {
			t.Errorf("%s: messageBlocked = %q, want %q and what to do instead", tc.name, why, tc.want)
		}
		if strings.Contains(why, "tmux") || strings.Contains(why, "agcmd") {
			t.Errorf("%s: messageBlocked talks about tmux/agcmd: %q", tc.name, why)
		}
	}
	ok := base
	c.decideMessage(&ok)
	if !ok.Resumable || ok.MessageBlocked != "" {
		t.Fatalf("a wakeable session: resumable=%v messageBlocked=%q", ok.Resumable, ok.MessageBlocked)
	}
}

// A resume that fails says what the CLI said on stderr, not "exit status 1"
// (example-aiagent-host-2 runs the service with ~/.claude read-only).
func TestAFailedResumeReportsTheCLIsOwnReason(t *testing.T) {
	e := wakeEnv(t)
	_, err := exec.Command("sh", "-c", "echo 'Error: EROFS: read-only file system, open /root/.claude/jobs/x' >&2; exit 1").Output()
	if err == nil {
		t.Fatal("the stand-in CLI did not fail")
	}
	e.runner.bgResumeErr = err
	_, rerr := e.col.ResumeSession(context.Background(), wakeSession)
	if rerr == nil || !strings.Contains(rerr.Error(), "read-only file system") {
		t.Fatalf("resume error = %v, want the CLI's stderr", rerr)
	}
	// A proxy (Cloudflare on example-aiagent-host-2) may put its own page over an origin's
	// 502 or 504, and the web then showed only "HTTP 502" (owner, 2026-12-03):
	// a reason must not ride on either status.
	if ae, ok := rerr.(*APIError); !ok || ae.Status == 502 || ae.Status == 504 {
		t.Fatalf("resume error = %#v, want an APIError whose status a proxy passes through", rerr)
	}
}

// A wake the daemon never lists times out with a status a proxy passes through.
func TestAWakeTimeoutIsNotAGatewayStatus(t *testing.T) {
	e := wakeEnv(t)
	e.runner.onWake = nil
	_, err := e.col.WakeSession(context.Background(), wakeSession)
	if ae, ok := err.(*APIError); !ok || ae.Code != "AIAGENT_WAKE_TIMEOUT" || ae.Status == 502 || ae.Status == 504 {
		t.Fatalf("wake timeout = %#v", err)
	}
}
