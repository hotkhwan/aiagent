package world

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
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
