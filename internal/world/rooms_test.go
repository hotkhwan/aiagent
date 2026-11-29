package world

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRoomModelFollowsWeeklyUsage(t *testing.T) {
	p := RoomPolicy{Enabled: true, WeeklyPct: 80}
	for _, c := range []struct {
		weekly float64
		known  bool
		cur    string
		want   string
	}{
		{80, true, roomMainModel, roomMainModel}, // "more than", not "at"
		{81, true, roomMainModel, roomLowModel},
		{78, true, roomLowModel, roomLowModel}, // no flapping on the line
		{74, true, roomLowModel, roomMainModel},
		{99, false, roomLowModel, roomMainModel}, // never guessed
	} {
		if got := roomModel(p, c.weekly, c.known, c.cur); got != c.want {
			t.Errorf("%+v = %s", c, got)
		}
	}
	if roomModel(RoomPolicy{WeeklyPct: 80}, 99, true, "") != roomMainModel {
		t.Error("a disabled rule switched")
	}
}

func TestRoomRestartsOnceAndOnlyWhenNeeded(t *testing.T) {
	at := func(m int) *time.Time { x := time.Unix(int64(m)*60, 0); return &x }
	chg := *at(10)
	for _, c := range []struct {
		name string
		s    Session
		want bool
	}{
		{"started before the change", Session{Live: true, StartedAt: at(5)}, true},
		{"restarted, last reply still the old model", Session{Live: true, StartedAt: at(11), LastEventAt: at(9), Model: "claude-opus-5-5"}, false},
		{"answered on another model after start", Session{Live: true, StartedAt: at(11), LastEventAt: at(12), Model: "claude-opus-5-5"}, true},
		{"right model", Session{Live: true, StartedAt: at(11), LastEventAt: at(12), Model: "claude-haiku-5-5"}, false},
		{"ended", Session{StartedAt: at(5)}, false},
	} {
		if got := needsModel(c.s, roomLowModel, chg); got != c.want {
			t.Errorf("%s = %v", c.name, got)
		}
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
