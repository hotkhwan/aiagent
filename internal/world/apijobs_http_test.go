package world

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hotkhwan/aiagent/internal/apijob"
)

const apiTestKey = "sk-ant-api03-ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstuvwxyz-_ZZ"

func jobsEnv(t *testing.T) (*env, string, string) {
	e, admin := envAdmin(t)
	ws := t.TempDir()
	if r, err := filepath.EvalSymlinks(ws); err == nil {
		ws = r
	}
	e.col.Workspaces = []workspaceEntry{{name: "api", session: "api", dir: ws}}
	var gotArgv []string
	e.svc.apiExec = func(ctx context.Context, c apijob.Cmd) ([]byte, []byte, int, error) {
		gotArgv = c.Argv
		return []byte(`{"is_error":false,"result":"hi ` + apiTestKey + `","total_cost_usd":0.4}`), []byte("e " + apiTestKey), 0, nil
	}
	_ = gotArgv
	return e, admin, ws
}

func TestAPIKeyRoutesAreRootAdminOnly(t *testing.T) {
	e, admin, _ := jobsEnv(t)
	_, user, _ := e.store.AddUser("anna", "")
	for _, r := range [][3]string{
		{"GET", "/api-jobs", ""},
		{"PUT", "/api-jobs/key", `{"key":"` + apiTestKey + `"}`},
		{"DELETE", "/api-jobs/key", ""},
		{"PUT", "/api-jobs/config", `{}`},
		{"POST", "/api-jobs", `{"workspace":"api","prompt":"x"}`},
		{"GET", "/api-jobs/abcd", ""},
	} {
		if code, _, body := e.do(t, r[0], apiPrefix+r[1], user, r[2]); code != 403 || strings.Contains(body, apiTestKey) {
			t.Errorf("user token got %d for %s %s", code, r[0], r[1])
		}
		if code, _, _ := e.do(t, r[0], apiPrefix+r[1], "", r[2]); code != 401 {
			t.Errorf("no token got %d for %s %s", code, r[0], r[1])
		}
	}
	for _, re := range append(userRoutes["GET"], append(userRoutes["POST"], userRoutes["PUT"]...)...) {
		if re.MatchString("/api-jobs") || re.MatchString("/api-jobs/key") {
			t.Fatalf("userRoutes reaches the key routes: %s", re)
		}
	}
	if code, _, _ := e.do(t, "GET", apiPrefix+"/api-jobs", admin, ""); code != 200 {
		t.Fatalf("admin got %d", code)
	}
}

func TestAdminDutyAccountIsNotRootAdmin(t *testing.T) {
	if rootAdmin(Identity{Role: RoleAdmin, UserID: "u1", Name: "duty"}) {
		t.Fatal("an admin-duty account passed")
	}
	if rootAdmin(Identity{Role: RoleAdmin, DeviceID: "d1"}) {
		t.Fatal("a phone passed")
	}
	if !rootAdmin(Identity{Role: RoleAdmin}) {
		t.Fatal("the root admin failed")
	}
}

func TestAPIKeyNeverEchoedOrLogged(t *testing.T) {
	e, admin, _ := jobsEnv(t)
	bad := strings.Replace(apiTestKey, "ABC", "A C", 1) // a space: rejected
	code, _, body := e.do(t, "PUT", apiPrefix+"/api-jobs/key", admin, `{"key":"`+bad+`"}`)
	if code != 400 || strings.Contains(body, "ABCDEFGHIJ") || strings.Contains(body, "A CDEF") {
		t.Fatalf("bad key: %d %s", code, body)
	}
	e.next()
	code, _, body = e.do(t, "PUT", apiPrefix+"/api-jobs/key", admin, `{"key":"`+apiTestKey+`"}`)
	if code != 200 || strings.Contains(body, apiTestKey) {
		t.Fatalf("set: %d %s", code, body)
	}
	_, m, body := e.do(t, "GET", apiPrefix+"/api-jobs", admin, "")
	d, _ := m["details"].(map[string]any)
	if d["keySet"] != true || d["last4"] != "…"+apiTestKey[len(apiTestKey)-4:] || strings.Contains(body, apiTestKey[10:40]) {
		t.Fatalf("status: %s", body)
	}
	// the snapshot and the audit log never hold it
	_, _, snap := e.do(t, "GET", apiPrefix+"/snapshot", admin, "")
	aud, _ := os.ReadFile(e.auditFP)
	for name, s := range map[string]string{"snapshot": snap, "audit": string(aud)} {
		if strings.Contains(s, apiTestKey) || strings.Contains(s, apiTestKey[10:40]) {
			t.Errorf("%s holds the key", name)
		}
	}
	if !strings.Contains(string(aud), "aiagent.apiKey") {
		t.Errorf("no audit line: %s", aud)
	}
	// the file is 0600 under the state dir
	st, err := os.Stat(filepath.Join(e.store.dir, "api-jobs", "key"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", st, err)
	}
	e.next()
	if code, _, _ := e.do(t, "DELETE", apiPrefix+"/api-jobs/key", admin, ""); code != 200 {
		t.Fatalf("delete %d", code)
	}
	if _, err := os.Stat(filepath.Join(e.store.dir, "api-jobs", "key")); err == nil {
		t.Fatal("key file still there")
	}
}

func TestResearchJobOverHTTP(t *testing.T) {
	e, admin, ws := jobsEnv(t)
	_ = os.Mkdir(filepath.Join(ws, "sub"), 0o755)
	e.do(t, "PUT", apiPrefix+"/api-jobs/key", admin, `{"key":"`+apiTestKey+`"}`)
	e.next()
	code, m, body := e.do(t, "POST", apiPrefix+"/api-jobs", admin, `{"workspace":"api","subdir":"..","prompt":"x"}`)
	if code != 400 {
		t.Fatalf("escape accepted: %d %s", code, body)
	}
	e.next()
	code, _, _ = e.do(t, "POST", apiPrefix+"/api-jobs", admin, `{"workspace":"nope","prompt":"x"}`)
	if code != 400 {
		t.Fatalf("unknown workspace: %d", code)
	}
	e.next()
	code, m, body = e.do(t, "POST", apiPrefix+"/api-jobs", admin, `{"workspace":"api","subdir":"sub","prompt":"review it","model":"sonnet","web":false}`)
	if code != 200 {
		t.Fatalf("create: %d %s", code, body)
	}
	id, _ := m["details"].(map[string]any)["id"].(string)
	if id == "" {
		t.Fatalf("no id: %s", body)
	}
	var st map[string]any
	for i := 0; i < 200; i++ {
		_, m, body = e.do(t, "GET", apiPrefix+"/api-jobs/"+id, admin, "")
		st, _ = m["details"].(map[string]any)
		if st["status"] != "running" {
			break
		}
	}
	if st["status"] != "done" || st["costUsd"] != 0.4 || strings.Contains(body, apiTestKey) {
		t.Fatalf("status: %s", body)
	}
	if rp, _ := st["resultPath"].(string); !strings.HasPrefix(rp, filepath.Join(ws, ".aiagent", "jobs", id)) {
		t.Errorf("result path %q", rp)
	}
	_, _, sum := e.do(t, "GET", apiPrefix+"/api-jobs", admin, "")
	if !strings.Contains(sum, `"spentToday":0.4`) {
		t.Errorf("summary: %s", sum)
	}
	if code, _, _ := e.do(t, "GET", apiPrefix+"/api-jobs/..%2f..", admin, ""); code == 200 {
		t.Error("odd id answered 200")
	}
}

// A room's instance never holds the key: no folder, no routes.
func TestRoomInstanceHasNoKeyStoreOrRoutes(t *testing.T) {
	e := newEnv(t)
	col := &Collector{IsUserRoom: true}
	svc := NewService(NewStore(filepath.Join(t.TempDir(), "state")), col, e.svc.Auditor)
	if svc.jobStore() != nil {
		t.Fatal("a room instance opened the store")
	}
	if _, err := os.Stat(filepath.Join(svc.Store.dir, "api-jobs")); err == nil {
		t.Fatal("a room instance made the folder")
	}
}
