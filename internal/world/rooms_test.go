package world

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRoomModelPublishesClaudeNewWithoutRestartingRooms(t *testing.T) {
	e, r, o := osUserEnv(t)
	o.ModelDir = t.TempDir()
	_, _ = e.store.Enable("t")
	_, _, _ = e.store.AddUser("anna", "anna")
	r.calls = nil // ignore osuser-add unit call

	e.svc.StartRooms(context.Background())
	got, _ := os.ReadFile(filepath.Join(o.ModelDir, "model"))
	if strings.TrimSpace(string(got)) != DefaultClaudeNewModel {
		t.Fatalf("seeded room model = %q, want %q", strings.TrimSpace(string(got)), DefaultClaudeNewModel)
	}

	if _, err := e.svc.SetModelDefaults(ModelDefaults{
		ClaudeAdmin: "claude-sonnet-5-5",
		ClaudeNew:   "sonnet",
		Agy:         "gemini-4-carbon-medium",
		Codex:       "gpt-6.1-terra",
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(filepath.Join(o.ModelDir, "model"))
	if strings.TrimSpace(string(got)) != "sonnet" {
		t.Fatalf("updated room model = %q, want sonnet", strings.TrimSpace(string(got)))
	}
	if len(r.calls) != 0 {
		t.Fatalf("SetModelDefaults restarted services: %v", r.calls)
	}
}

// The room files are written through fixed-name temp files, so a planted
// model.tmp directory or a defaults.json.tmp symlink used to break the write or
// redirect it to another file. A temp file is now made fresh, under a unique name.
func TestRoomFilesIgnorePlantedTempNames(t *testing.T) {
	e, _, o := osUserEnv(t)
	o.ModelDir = t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(o.ModelDir, "defaults.json.tmp")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(o.ModelDir, "model.tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	defs := ModelDefaults{ClaudeAdmin: "claude-sonnet-5-5", ClaudeNew: "sonnet", Agy: "gemini-4-carbon-medium", Codex: "gpt-6.1-terra"}
	e.svc.writeRoomModel("sonnet", defs)

	if got, _ := os.ReadFile(victim); string(got) != "keep" {
		t.Fatalf("a planted symlink redirected the write: victim = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(o.ModelDir, "model")); strings.TrimSpace(string(got)) != "sonnet" {
		t.Fatalf("room model = %q, want sonnet", got)
	}
	var back ModelDefaults
	raw, _ := os.ReadFile(filepath.Join(o.ModelDir, "defaults.json"))
	if err := json.Unmarshal(raw, &back); err != nil || back != defs {
		t.Fatalf("defaults.json = %q (%v)", raw, err)
	}
}

// Concurrent publishes must leave each file as one whole value, never a mix.
func TestRoomFilesStayValidUnderConcurrentWrites(t *testing.T) {
	e, _, o := osUserEnv(t)
	o.ModelDir = t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			m := "sonnet"
			if i%2 == 1 {
				m = "haiku"
			}
			e.svc.writeRoomModel(m, ModelDefaults{ClaudeNew: m, ClaudeAdmin: "claude-sonnet-5-5", Agy: "gemini-4-carbon-medium", Codex: "gpt-6.1-terra"})
		}(i)
	}
	wg.Wait()
	got, _ := os.ReadFile(filepath.Join(o.ModelDir, "model"))
	if s := strings.TrimSpace(string(got)); s != "sonnet" && s != "haiku" {
		t.Fatalf("room model = %q, not one of the written values", got)
	}
	var back ModelDefaults
	raw, _ := os.ReadFile(filepath.Join(o.ModelDir, "defaults.json"))
	if err := json.Unmarshal(raw, &back); err != nil || (back.ClaudeNew != "sonnet" && back.ClaudeNew != "haiku") {
		t.Fatalf("defaults.json = %q (%v)", raw, err)
	}
}

func TestUserCannotTypeModelCommands(t *testing.T) {
	for _, m := range []string{"/model", "/model haiku", " /model sonnet", "\u200b/model x", "\x01/mod", "/m", "/config", "/fast", "/odel", "/", "/settings\nx", "/login", "/compactx", "/model/x", "/home/x/docs อ่านให้หน่อย", "/tmp/x"} {
		if userText(m) {
			t.Errorf("%q was let through", m)
		}
	}
	for _, m := range []string{"สวัสดี", "ใช้ /model ได้ไหม", "/compact", "/rename งานใหม่", "อ่าน /home/x/docs ให้หน่อย"} {
		if !userText(m) {
			t.Errorf("%q was blocked", m)
		}
	}
}

func TestBusinessModePerProviderUserAccessAndFiltering(t *testing.T) {
	e, _, o := osUserEnv(t)
	o.ModelDir = t.TempDir()
	admin, _ := e.store.Enable("t")
	_, user, _ := e.store.AddUser("anna", "anna")

	var hits []string
	instance(t, o, "anna", func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == apiPrefix+"/accounts" {
			_, _ = w.Write([]byte(`{"code":"SUCCESS","details":{"accounts":[{"provider":"claude","loggedIn":true,"email":"anna@example.com"},{"provider":"codex","loggedIn":false},{"provider":"agy","loggedIn":true,"email":"secret-admin@example.com"}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":"SUCCESS","details":{"ok":true}}`))
	})

	// Off by default: user cannot access /accounts or login
	if code, _, _ := e.do(t, "GET", apiPrefix+"/accounts", user, ""); code != 403 {
		t.Fatalf("business off GET /accounts = %d, want 403", code)
	}
	if code, _, _ := e.do(t, "POST", apiPrefix+"/accounts/claude/login", user, `{}`); code != 403 {
		t.Fatalf("business off POST login = %d, want 403", code)
	}

	// Admin enables Business Mode for claude + codex (leaving agy shared with admin)
	e.svc.lastWrite = time.Time{}
	code, _, raw := e.do(t, "POST", apiPrefix+"/rooms", admin, `{"enabled":true,"weeklyPct":80,"business":{"enabled":true,"claude":true,"codex":true,"agy":false}}`)
	if code != 200 {
		t.Fatalf("POST /rooms = %d %s", code, raw)
	}
	// business.json written in ModelDir for room scripts
	b, err := os.ReadFile(filepath.Join(o.ModelDir, "business.json"))
	if err != nil {
		t.Fatalf("business.json missing: %v", err)
	}
	var saved BusinessPolicy
	if err := json.Unmarshal(b, &saved); err != nil || !saved.Enabled || !saved.Claude || !saved.Codex || saved.Agy {
		t.Fatalf("business.json = %s, parsed=%+v", b, saved)
	}

	// /me exposes business flags to the user's browser
	code, meResp, raw := e.do(t, "GET", apiPrefix+"/me", user, "")
	if code != 200 {
		t.Fatalf("GET /me = %d %s", code, raw)
	}
	bizMap := meResp["details"].(map[string]any)["business"].(map[string]any)
	if bizMap["enabled"] != true || bizMap["claude"] != true || bizMap["codex"] != true || bizMap["agy"] != false {
		t.Fatalf("GET /me business = %+v", bizMap)
	}

	// GET /accounts forwards to anna's room and hides agy behind sharedWithAdmin
	code, accResp, raw := e.do(t, "GET", apiPrefix+"/accounts", user, "")
	if code != 200 {
		t.Fatalf("business on GET /accounts = %d %s", code, raw)
	}
	accs := accResp["details"].(map[string]any)["accounts"].([]any)
	if len(accs) != 3 {
		t.Fatalf("accounts len = %d: %s", len(accs), raw)
	}
	agy := accs[2].(map[string]any)
	if agy["provider"] != "agy" || agy["sharedWithAdmin"] != true || agy["email"] != nil {
		t.Fatalf("disabled provider must be sharedWithAdmin without email: %+v", agy)
	}

	// Enabled providers allow login; disabled provider (agy) is still 403
	e.svc.lastWrite = time.Time{}
	if code, _, raw := e.do(t, "POST", apiPrefix+"/accounts/claude/login", user, `{}`); code != 200 {
		t.Fatalf("claude login = %d %s", code, raw)
	}
	e.svc.lastWrite = time.Time{}
	if code, _, raw := e.do(t, "POST", apiPrefix+"/accounts/codex/login", user, `{}`); code != 200 {
		t.Fatalf("codex login = %d %s", code, raw)
	}
	e.svc.lastWrite = time.Time{}
	if code, _, _ := e.do(t, "POST", apiPrefix+"/accounts/agy/login", user, `{}`); code != 403 {
		t.Fatalf("disabled agy login = %d, want 403", code)
	}

	// Master switch OFF falls back to admin account immediately
	e.svc.lastWrite = time.Time{}
	if code, _, raw := e.do(t, "POST", apiPrefix+"/rooms", admin, `{"enabled":true,"weeklyPct":80,"business":{"enabled":false,"claude":true,"codex":true,"agy":true}}`); code != 200 {
		t.Fatalf("disable business = %d %s", code, raw)
	}
	if code, _, _ := e.do(t, "GET", apiPrefix+"/accounts", user, ""); code != 403 {
		t.Fatalf("master off GET /accounts = %d, want 403", code)
	}
	if code, _, _ := e.do(t, "POST", apiPrefix+"/accounts/claude/login", user, `{}`); code != 403 {
		t.Fatalf("master off POST login = %d, want 403", code)
	}
}
