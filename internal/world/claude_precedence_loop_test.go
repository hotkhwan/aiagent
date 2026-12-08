package world

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// The room's main Claude session (packaging/agent-loop.sh) follows the same
// rule as the instance: its own sign-in wins over the shared token, decided
// at every start, so a sign-in made from the web reaches the next start.
func TestRoomLoopUsesItsOwnClaudeSignInFirst(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	m := regexp.MustCompile(`(?s)# owntoken:begin\n(.*?)# owntoken:end`).FindStringSubmatch(launcherScript(t, "agent-loop.sh"))
	if m == nil {
		t.Fatal("no # owntoken:begin ... # owntoken:end block in agent-loop.sh")
	}
	cases := []struct {
		name       string
		creds, biz string
		wantShared bool
	}{
		{"no own sign-in", "", `{"enabled":false,"claude":false}`, true},
		{"own sign-in", `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-x"}}`, `{"enabled":false}`, false},
		{"business mode", "", `{"enabled":true,"claude":true}`, false},
		{"business without claude", "", `{"enabled":true,"claude":false}`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			if c.creds != "" {
				writeFile(t, filepath.Join(home, ".claude", ".credentials.json"), c.creds)
			}
			biz := filepath.Join(t.TempDir(), "business.json")
			if err := os.WriteFile(biz, []byte(c.biz), 0o644); err != nil {
				t.Fatal(err)
			}
			// twice: a start after a sign-out gets the shared token back
			cmd := exec.Command("bash", "-c", "set -eu\n"+m[1]+"\nclaude_env; echo \"${CLAUDE_CODE_OAUTH_TOKEN:-none}\"")
			cmd.Env = append(os.Environ(), "HOME="+home, "AIAGENT_BUSINESS_FILE="+biz, "CLAUDE_CODE_OAUTH_TOKEN=shared")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			got := strings.TrimSpace(string(out))
			if (got == "shared") != c.wantShared {
				t.Fatalf("token = %q, want shared=%v", got, c.wantShared)
			}
		})
	}
}

// A sign-in or sign-out of the room's own Claude restarts that room's main
// session at once (the loop's claude ends; the loop starts it again with the
// account now in use). Each switch, either way, does it again.
func TestRoomLoopRestartsWhenItsClaudeSignInChanges(t *testing.T) {
	for _, tool := range []string{"bash", "pkill", "sleep"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not available")
		}
	}
	m := regexp.MustCompile(`(?s)# owntoken:begin\n(.*?)# owntoken:end`).FindStringSubmatch(launcherScript(t, "agent-loop.sh"))
	if m == nil {
		t.Fatal("no owntoken block")
	}
	home, bin := t.TempDir(), t.TempDir()
	// a stand-in named claude: the watcher ends the loop's child by that name
	sleepBin, _ := exec.LookPath("sleep")
	if err := os.Symlink(sleepBin, filepath.Join(bin, "claude")); err != nil {
		t.Fatal(err)
	}
	creds := filepath.Join(home, ".claude", ".credentials.json")
	// one switch per start: own sign-in, then sign-out
	script := "set -u\n" + m[1] + `
for i in 1 2; do
	start=$(claude_state)
	watch_login "$start" $$ &
	w=$!
	"$BIN/claude" 20 && echo "ran-out" || echo "restarted:$start"
	kill $w 2>/dev/null
	wait $w 2>/dev/null
done
`
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "HOME="+home, "BIN="+bin, "AIAGENT_LOGIN_POLL=0.2",
		"AIAGENT_BUSINESS_FILE="+filepath.Join(home, "none"), "CLAUDE_CODE_OAUTH_TOKEN=shared")
	out := &lockedBuf{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor := func(n int) {
		t.Helper()
		for i := 0; i < 100 && strings.Count(out.String(), "restarted") < n; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}
	time.Sleep(500 * time.Millisecond)
	writeFile(t, creds, `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-own"}}`)
	waitFor(1)
	time.Sleep(500 * time.Millisecond)
	if err := os.Remove(creds); err != nil {
		t.Fatal(err)
	}
	waitFor(2)
	_ = cmd.Wait()
	if got := out.String(); !strings.Contains(got, "restarted:shared") || !strings.Contains(got, "restarted:own") || strings.Contains(got, "ran-out") {
		t.Fatalf("loop output: %q", got)
	}
}

// lockedBuf is a strings.Builder the command writes while the test reads.
type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
