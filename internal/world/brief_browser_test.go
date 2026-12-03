//go:build browser

// The Evening Brief in a real browser: the embedded web UI is served from an
// httptest-style listener on 127.0.0.1, task records are seeded through the
// admin API, and a headless Chrome drives the page over the DevTools
// protocol. Nothing leaves the machine.
//
// It needs Chrome, so it sits behind the "browser" build tag and `go test
// ./...` never builds it:
//
//	go test -tags browser -run TestBriefInBrowser ./internal/world/ -count=1
//
// AIAGENT_CHROME names the Chrome binary when it is not in a usual place.
package world

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gofiber/fiber/v3"
)

func chromePath(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("AIAGENT_CHROME"); p != "" {
		return p
	}
	for _, p := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	for _, n := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	t.Skip("no Chrome found; set AIAGENT_CHROME")
	return ""
}

// cdpPage is the smallest DevTools client the test needs: send a command,
// wait for its answer, and keep every console line and uncaught exception.
type cdpPage struct {
	conn    *websocket.Conn
	mu      sync.Mutex
	seq     int
	waiting map[int]chan json.RawMessage
	console []string
}

func startChrome(t *testing.T) *cdpPage {
	t.Helper()
	bin := chromePath(t)
	profile := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin,
		"--headless=new", "--remote-debugging-port=0", "--user-data-dir="+profile,
		"--no-first-run", "--no-default-browser-check", "--disable-background-networking",
		"--disable-component-update", "--disable-sync", "--disable-extensions",
		"--disable-default-apps", "--metrics-recording-only", "--lang=en-US",
		"--window-size=1400,1000", "about:blank")
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start chrome: %v", err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })

	var port string
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		b, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort"))
		if err == nil {
			if line, _, _ := strings.Cut(string(b), "\n"); line != "" {
				port = line
				break
			}
		}
	}
	if port == "" {
		t.Fatal("chrome never wrote DevToolsActivePort")
	}
	var targets []struct{ Type, WebSocketDebuggerURL string }
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		resp, err := http.Get("http://127.0.0.1:" + port + "/json/list")
		if err != nil {
			continue
		}
		_ = json.NewDecoder(resp.Body).Decode(&targets)
		resp.Body.Close()
		if len(targets) > 0 {
			break
		}
	}
	var wsURL string
	for _, tg := range targets {
		if tg.Type == "page" {
			wsURL = tg.WebSocketDebuggerURL
			break
		}
	}
	if wsURL == "" {
		t.Fatalf("no page target: %+v", targets)
	}
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial devtools: %v", err)
	}
	conn.SetReadLimit(64 << 20)
	p := &cdpPage{conn: conn, waiting: map[int]chan json.RawMessage{}}
	go p.read(ctx)
	p.call(t, "Runtime.enable", nil)
	p.call(t, "Page.enable", nil)
	return p
}

func (p *cdpPage) read(ctx context.Context) {
	for {
		_, b, err := p.conn.Read(ctx)
		if err != nil {
			return
		}
		var m struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		p.mu.Lock()
		switch {
		case m.ID != 0:
			if ch := p.waiting[m.ID]; ch != nil {
				if m.Error != nil {
					ch <- append(json.RawMessage(`{"cdpError":`), append(m.Error, '}')...)
				} else {
					ch <- m.Result
				}
				delete(p.waiting, m.ID)
			}
		case m.Method == "Runtime.consoleAPICalled" || m.Method == "Runtime.exceptionThrown":
			p.console = append(p.console, string(m.Params))
		}
		p.mu.Unlock()
	}
}

func (p *cdpPage) call(t *testing.T, method string, params any) json.RawMessage {
	t.Helper()
	p.mu.Lock()
	p.seq++
	id := p.seq
	ch := make(chan json.RawMessage, 1)
	p.waiting[id] = ch
	p.mu.Unlock()
	msg, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := p.conn.Write(ctx, websocket.MessageText, msg); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	select {
	case r := <-ch:
		if strings.HasPrefix(string(r), `{"cdpError":`) {
			t.Fatalf("%s: %s", method, r)
		}
		return r
	case <-ctx.Done():
		t.Fatalf("%s: no answer", method)
	}
	return nil
}

// eval runs an expression in the page (awaiting a promise) and decodes its
// JSON value into out.
func (p *cdpPage) eval(t *testing.T, expr string, out any) {
	t.Helper()
	r := p.call(t, "Runtime.evaluate", map[string]any{"expression": expr, "awaitPromise": true, "returnByValue": true})
	var v struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(r, &v); err != nil {
		t.Fatal(err)
	}
	if v.ExceptionDetails != nil {
		t.Fatalf("page threw on %q: %s", expr, v.ExceptionDetails)
	}
	if out != nil {
		if err := json.Unmarshal(v.Result.Value, out); err != nil {
			t.Fatalf("decode %s: %v", v.Result.Value, err)
		}
	}
}

// waitFor polls a boolean expression until it is true.
func (p *cdpPage) waitFor(t *testing.T, what, expr string) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(150 * time.Millisecond) {
		var ok bool
		p.eval(t, "!!("+expr+")", &ok)
		if ok {
			return
		}
	}
	var html string
	p.eval(t, "document.body ? document.body.innerText.slice(0, 2000) : ''", &html)
	t.Fatalf("timed out waiting for %s; page text:\n%s", what, html)
}

func (p *cdpPage) consoleText() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.console, "\n")
}

// signIn opens the page fresh and signs in through the real login form.
func (p *cdpPage) signIn(t *testing.T, base, token string) {
	t.Helper()
	p.call(t, "Page.navigate", map[string]any{"url": base + "/aiagent/?lang=en"})
	p.waitFor(t, "the app script", "document.readyState === 'complete' && typeof signIn === 'function'")
	// a clean browser: no token, view or language left by an earlier sign-in
	p.eval(t, "localStorage.clear(), sessionStorage.clear(), true", nil)
	p.call(t, "Page.navigate", map[string]any{"url": base + "/aiagent/?lang=en"})
	p.waitFor(t, "the login dialog", "document.readyState === 'complete' && document.getElementById('login') && document.getElementById('login').open")
	p.eval(t, fmt.Sprintf(`(() => {
  document.getElementById('loginToken').value = %q
  document.getElementById('loginForm').requestSubmit()
  return true
})()`, token), nil)
	p.waitFor(t, "sign-in", "!document.getElementById('login').open && st.me && st.snap")
}

type briefSection struct {
	Title string   `json:"title"`
	Text  string   `json:"text"`
	Rows  []string `json:"rows"`
}

const readBriefJS = `JSON.stringify(Array.from(document.querySelectorAll('#brief section.briefSec')).map(s => ({
  title: s.querySelector('h3').textContent,
  text: s.innerText,
  rows: Array.from(s.querySelectorAll('.briefRow')).map(r => r.innerText.replace(/\s+/g, ' ').trim())
})))`

func TestBriefInBrowser(t *testing.T) {
	e := newEnv(t)
	admin, err := e.store.Enable("test")
	if err != nil {
		t.Fatal(err)
	}
	_, user, err := e.store.AddUser("anna", "")
	if err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = e.app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() { _ = e.app.Shutdown() })
	base := "http://" + ln.Addr().String()

	// ---- seed through the admin API, as the PM would ----
	post := func(path, body string) {
		t.Helper()
		req, _ := http.NewRequest("POST", base+apiPrefix+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(TokenHeader, admin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("POST %s %s = %d %s", path, body, resp.StatusCode, b)
		}
	}
	create := func(id, mission, goal string) {
		post("/task-records", fmt.Sprintf(`{"taskId":%q,"missionId":%q,"goal":%q,"acceptanceCriteria":["it works"],"testCommands":["go test ./x"]}`, id, mission, goal))
	}
	move := func(id string, to ...string) {
		for _, s := range to {
			post("/task-records/"+id+"/status", fmt.Sprintf(`{"to":%q}`, s))
		}
	}
	create("ver-1", "v6-week01", "Verified landing")
	move("ver-1", "running", "reportedDone")
	post("/task-records/ver-1/evidence", `{"type":"test","ref":"go test ./x","revision":"abc1234","command":"go test ./x","exitCode":0,"result":"passed","criterion":0,"by":"verifier"}`)
	move("ver-1", "evidenceVerified")
	create("said-done-1", "v6-week01", "Claimed but unproven")
	move("said-done-1", "running", "reportedDone")
	create("blk-1", "v6-week01", "Stuck on a key")
	move("blk-1", "blocked")
	create("fail-1", "v6-week02", "Broke the build")
	move("fail-1", "running", "failed")
	create("chg-1", "v6-week02", "Asked to redo")
	move("chg-1", "running", "reportedDone", "needsChanges")
	create("next-1", "v6-week02", "Planned next")

	// tokens one provider counted today; Antigravity is never counted
	writeUsageLedger(t, e.store.dir, usageRecord{T: time.Now().Format(time.RFC3339), SID: "s1", Prov: "anthropic", Model: "claude-opus-5-5", Name: "agent s1", In: 9000, Out: 3300})

	p := startChrome(t)

	// ---- admin ----
	p.signIn(t, base, admin)
	p.waitFor(t, "the brief button for an admin", "!document.getElementById('viewBrief').hidden")
	p.eval(t, "document.getElementById('viewBrief').click(), true", nil)
	p.waitFor(t, "the brief to load", "document.querySelectorAll('#brief section.briefSec').length === 6")

	var raw string
	p.eval(t, readBriefJS, &raw)
	var secs []briefSection
	if err := json.Unmarshal([]byte(raw), &secs); err != nil {
		t.Fatal(err)
	}
	byTitle := map[string]briefSection{}
	for _, s := range secs {
		byTitle[s.Title] = s
	}
	sec := func(t *testing.T, title string) briefSection {
		t.Helper()
		s, ok := byTitle[title]
		if !ok {
			t.Fatalf("no section %q; have %v", title, secs)
		}
		return s
	}
	rowOf := func(s briefSection, id string) string {
		for _, r := range s.Rows {
			if strings.HasPrefix(r, id+" ") {
				return r
			}
		}
		return ""
	}

	t.Run("today's missions", func(t *testing.T) {
		missions := sec(t, "Today's missions and what changed")
		for _, m := range []string{"v6-week01", "v6-week02"} {
			if !strings.Contains(missions.Text, m) {
				t.Errorf("today's missions lack %s:\n%s", m, missions.Text)
			}
		}
	})

	t.Run("changed today", func(t *testing.T) {
		missions := sec(t, "Today's missions and what changed")
		for id, goal := range map[string]string{
			"ver-1": "Verified landing", "said-done-1": "Claimed but unproven", "blk-1": "Stuck on a key",
			"fail-1": "Broke the build", "chg-1": "Asked to redo", "next-1": "Planned next",
		} {
			if r := rowOf(missions, id); r == "" || !strings.Contains(r, goal) {
				t.Errorf("changed today lacks a card for %s showing its goal %q", id, goal)
			}
		}
		for _, s := range secs {
			if strings.Contains(s.Text, "[object ") {
				t.Errorf("section %q prints a JS object instead of drawing it:\n%s", s.Title, s.Text)
			}
		}
	})

	t.Run("verified deliverables", func(t *testing.T) {
		verified := sec(t, "Verified deliverables")
		if r := rowOf(verified, "ver-1"); r == "" || !strings.Contains(r, "go test ./x") || !strings.Contains(r, "abc1234") {
			t.Errorf("verified must show ver-1 with its evidence: %v", verified.Rows)
		}
		// said-done-1 is reportedDone with no evidence: claimed, not verified
		for _, id := range []string{"said-done-1", "blk-1", "fail-1", "chg-1", "next-1"} {
			if rowOf(verified, id) != "" {
				t.Errorf("%s is not verified but is listed under Verified deliverables: %v", id, verified.Rows)
			}
		}
		if len(verified.Rows) != 1 {
			t.Errorf("verified rows = %v, want only ver-1", verified.Rows)
		}
	})

	t.Run("needs decision", func(t *testing.T) {
		needs := sec(t, "Needs a decision / blocked / failed")
		for id, next := range map[string]string{
			"blk-1":       "Remove the blocker, or cancel",
			"fail-1":      "Try again, or cancel",
			"chg-1":       "Waiting for the requested changes",
			"said-done-1": "Check the evidence for this task",
			"ver-1":       "Accept it or ask for changes",
		} {
			if r := rowOf(needs, id); r == "" || !strings.Contains(r, next) {
				t.Errorf("needs decision: %s should say %q, got %q (rows %v)", id, next, r, needs.Rows)
			}
		}
		if rowOf(needs, "next-1") != "" {
			t.Errorf("an assigned task waits on nobody: %v", needs.Rows)
		}
	})

	t.Run("usage shows Unknown, not 0", func(t *testing.T) {
		usage := sec(t, "Provider usage and quota")
		var cells [][]string
		p.eval(t, `Array.from(document.querySelectorAll('#brief table.runs tbody tr')).map(tr => Array.from(tr.cells).map(c => c.textContent))`, &cells)
		rows := map[string][]string{}
		for _, c := range cells {
			rows[c[0]] = c
		}
		if c := rows["Claude"]; len(c) < 3 || c[1] != "12.3k" {
			t.Errorf("Claude counted 12.3k tokens today: %v", c)
		}
		if c := rows["Codex"]; len(c) < 3 || c[1] != "Unknown" || c[2] != "Unknown" {
			t.Errorf("Codex has no counter and no reading, so Unknown: %v", c)
		}
		if c := rows["Antigravity"]; len(c) < 3 || c[1] != "Unknown" {
			t.Errorf("Antigravity tokens are never counted, so Unknown: %v", c)
		}
		for name, c := range rows {
			if len(c) > 2 && (c[1] == "0" || c[2] == "0%") {
				t.Errorf("%s shows a zero where nothing was recorded: %v", name, c)
			}
		}
		if !strings.Contains(usage.Text, "No token numbers from Antigravity") {
			t.Errorf("the uncounted provider must be named:\n%s", usage.Text)
		}
	})

	t.Run("human minutes Unknown, not 0", func(t *testing.T) {
		human := sec(t, "Human time")
		if !strings.Contains(human.Text, "Unknown") || strings.Contains(human.Text, "0 min") || strings.Contains(human.Text, "0/") {
			t.Errorf("no minutes were recorded, so human time is Unknown, not 0:\n%s", human.Text)
		}
	})

	t.Run("next planned work", func(t *testing.T) {
		next := sec(t, "Next planned work")
		if rowOf(next, "next-1") == "" || len(next.Rows) != 1 {
			t.Errorf("next tasks = %v, want only next-1", next.Rows)
		}
	})

	noToken := func(t *testing.T, who, tok string) {
		t.Helper()
		var dom string
		p.eval(t, `document.documentElement.outerHTML + '\n' + Array.from(document.querySelectorAll('input, textarea')).map(i => i.value).join('\n')`, &dom)
		if strings.Contains(dom, tok) {
			t.Errorf("the %s token is in the DOM", who)
		}
		if strings.Contains(p.consoleText(), tok) {
			t.Errorf("the %s token reached the console", who)
		}
	}
	t.Run("admin token not in DOM or console", func(t *testing.T) { noToken(t, "admin", admin) })

	// a user token: no brief button, no brief, even when the last view was the brief
	t.Run("user token does not see the brief", func(t *testing.T) {
		p.signIn(t, base, user)
		var state struct {
			Role       string `json:"role"`
			BtnHidden  bool   `json:"btnHidden"`
			PaneHidden bool   `json:"paneHidden"`
			View       string `json:"view"`
			Text       string `json:"text"`
			Status     int    `json:"status"`
		}
		// a saved 'brief' view must not be restored for a user on reload
		p.eval(t, `localStorage.setItem('aiagentView', 'brief'), true`, nil)
		p.call(t, "Page.reload", nil)
		p.waitFor(t, "the user page", "document.readyState === 'complete' && typeof st !== 'undefined' && st.me && st.snap")
		p.eval(t, `(async () => {
  const r = await fetch('/aiagent/api/brief', { headers: { 'X-Aiagent-Token': st.token } })
  return {
    role: st.me.role,
    btnHidden: document.getElementById('viewBrief').hidden,
    paneHidden: document.getElementById('brief').hidden,
    view: st.view,
    text: document.getElementById('brief').innerText,
    status: r.status
  }
})()`, &state)
		if state.Role != "user" {
			t.Fatalf("signed in as %q, want user", state.Role)
		}
		if !state.BtnHidden || !state.PaneHidden || state.View == "brief" {
			t.Errorf("a user must not see the brief: %+v", state)
		}
		for _, id := range []string{"ver-1", "said-done-1", "blk-1", "next-1"} {
			if strings.Contains(state.Text, id) {
				t.Errorf("a user's page holds the admin's task %s", id)
			}
		}
		if state.Status != 403 {
			t.Errorf("GET /brief with a user token = %d, want 403", state.Status)
		}
		noToken(t, "user", user)
		noToken(t, "admin", admin)
	})

	t.Run("no page errors", func(t *testing.T) {
		if c := p.consoleText(); strings.Contains(c, "exceptionDetails") || strings.Contains(c, `"type":"error"`) {
			t.Errorf("the page logged errors:\n%s", c)
		}
	})
}
