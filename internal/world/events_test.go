package world

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/hotkhwan/aiagent/internal/taskstore"
)

// serveEnv puts the test app on a real loopback listener: a stream cannot be
// read through app.Test, which waits for the whole body.
func serveEnv(t *testing.T, app *fiber.App) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() { _ = app.ShutdownWithTimeout(time.Second) })
	return "http://" + ln.Addr().String()
}

type sseGot struct {
	name, data string
}

type sseConn struct {
	resp   *http.Response
	cancel context.CancelFunc
	ch     chan sseGot
	mu     sync.Mutex
	raw    strings.Builder
}

func openEvents(t *testing.T, base, token string, hdr map[string]string) (*sseConn, int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", base+apiPrefix+"/events", nil)
	if token != "" {
		req.Header.Set(TokenHeader, token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		cancel()
		return nil, resp.StatusCode
	}
	sc := &sseConn{resp: resp, cancel: cancel, ch: make(chan sseGot, 64)}
	t.Cleanup(sc.close)
	go func() {
		defer close(sc.ch)
		r := bufio.NewReader(resp.Body)
		var name, data string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			sc.mu.Lock()
			sc.raw.WriteString(line)
			sc.mu.Unlock()
			line = strings.TrimRight(line, "\n")
			switch {
			case line == ": ping":
				sc.ch <- sseGot{name: "ping"}
			case strings.HasPrefix(line, "event: "):
				name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = strings.TrimPrefix(line, "data: ")
			case line == "" && name != "":
				sc.ch <- sseGot{name, data}
				name, data = "", ""
			}
		}
	}()
	return sc, 200
}

func (sc *sseConn) close() { sc.cancel(); sc.resp.Body.Close() }

func (sc *sseConn) text() string {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.raw.String()
}

// wait returns the first event named name (and matching id for "session"),
// skipping others.
func (sc *sseConn) wait(t *testing.T, name, id string, within time.Duration) sseGot {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case ev, ok := <-sc.ch:
			if !ok {
				t.Fatalf("stream ended while waiting for %s %s", name, id)
			}
			if ev.name != name {
				continue
			}
			if id != "" {
				var d struct{ ID string }
				_ = json.Unmarshal([]byte(ev.data), &d)
				if d.ID != id {
					continue
				}
			}
			return ev
		case <-deadline:
			t.Fatalf("no %s %s within %s", name, id, within)
		}
	}
}

func fastEvents(e *env) {
	e.svc.events.tick = 40 * time.Millisecond
	e.svc.events.ping = 80 * time.Millisecond
}

// liveTranscript makes a live idle Claude session and returns its transcript.
func liveTranscript(t *testing.T, e *env, pid, start, id string) string {
	t.Helper()
	fakeProc(t, e.proc, pid, start)
	writeFile(t, filepath.Join(e.home, ".claude", "sessions", pid+".json"), `{"pid":`+pid+`,"sessionId":"`+id+`","cwd":"/root","procStart":"`+start+`","status":"idle"}`)
	tr := filepath.Join(e.home, ".claude", "projects", "-root", id+".jsonl")
	writeFile(t, tr, evLine("m0", "hello"))
	return tr
}

func evLine(id, text string) string {
	return `{"type":"assistant","timestamp":"2026-11-04T03:00:01Z","message":{"id":"` + id + `","role":"assistant","content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
}

func appendFile(t *testing.T, p, s string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func TestEventsNeedAToken(t *testing.T) {
	e := newEnv(t)
	if _, err := e.store.Enable("t"); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := e.do(t, "GET", apiPrefix+"/events", "", ""); code != 401 {
		t.Fatalf("no token = %d", code)
	}
	if code, _, _ := e.do(t, "GET", apiPrefix+"/events", "kaw_wrong", ""); code != 401 {
		t.Fatalf("wrong token = %d", code)
	}
	if !localPath("/events") {
		t.Fatal("a room's request for /events would be forwarded")
	}
}

func TestEventsTellWhatChanged(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.store.Enable("t")
	fastEvents(e)
	tr := liveTranscript(t, e, "4646", "1001", "s-ev-0001")
	base := serveEnv(t, e.app)

	sc, code := openEvents(t, base, admin, nil)
	if code != 200 {
		t.Fatalf("open = %d", code)
	}
	if ct := sc.resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type %q", ct)
	}
	if sc.resp.Header.Get("Cache-Control") != "no-store" || sc.resp.Header.Get("X-Accel-Buffering") != "no" || sc.resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("headers %v", sc.resp.Header)
	}
	hello := sc.wait(t, "hello", "", 5*time.Second)
	var h0 struct{ Rev uint64 }
	if json.Unmarshal([]byte(hello.data), &h0) != nil {
		t.Fatalf("hello data %q", hello.data)
	}

	// a new message in the transcript: that session, by id only
	appendFile(t, tr, evLine("m1", "SECRET-REPLY"))
	ev := sc.wait(t, "session", "s-ev-0001", 5*time.Second)
	var d struct {
		ID  string
		Rev uint64
	}
	_ = json.Unmarshal([]byte(ev.data), &d)
	if d.Rev <= h0.Rev {
		t.Fatalf("rev did not grow: hello %d, session %d", h0.Rev, d.Rev)
	}

	// the session list changes: a new live session
	liveTranscript(t, e, "4747", "1002", "s-ev-0002")
	ev = sc.wait(t, "snapshot", "", 5*time.Second)
	var d2 struct{ Rev uint64 }
	_ = json.Unmarshal([]byte(ev.data), &d2)
	if d2.Rev <= d.Rev {
		t.Fatalf("rev did not grow: %d then %d", d.Rev, d2.Rev)
	}
	sc.wait(t, "ping", "", time.Second)
	if strings.Contains(sc.text(), "SECRET") || strings.Contains(sc.text(), "hello\"") {
		t.Fatalf("an event carried content: %s", sc.text())
	}
}

func TestEventsNeverNameAProtectedSessionToAUser(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.store.Enable("t")
	_, user, _ := e.store.AddUser("anna", "")
	fastEvents(e)
	const prot = "adm-0000-4000-8000-000000000001"
	ptr := liveTranscript(t, e, "4646", "1001", prot)
	otr := liveTranscript(t, e, "4747", "1002", "open-0000-4000-8000-000000000002")
	if err := os.WriteFile(filepath.Join(e.store.dir, protectedFile), []byte(`{"sessions":["`+prot+`"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	base := serveEnv(t, e.app)
	us, code := openEvents(t, base, user, nil)
	if code != 200 {
		t.Fatalf("user open = %d", code)
	}
	as, _ := openEvents(t, base, admin, nil)
	us.wait(t, "hello", "", 5*time.Second)
	as.wait(t, "hello", "", 5*time.Second)

	appendFile(t, ptr, evLine("m1", "admin work"))
	as.wait(t, "session", prot, 5*time.Second)
	// the user's stream then hears of the open session only
	appendFile(t, otr, evLine("m1", "open work"))
	us.wait(t, "session", "open-0000-4000-8000-000000000002", 5*time.Second)
	if strings.Contains(us.text(), prot) || strings.Contains(us.text(), "adm-") {
		t.Fatalf("the user's stream named the admin's session: %s", us.text())
	}

	// revoking the token ends its stream
	st, _ := e.store.Load()
	if err := e.store.RevokeUser(st.Users[0].ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-us.ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("a revoked token's stream stayed open")
		}
	}
}

func TestEventsLimitStreamsAndFreeSlots(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.store.Enable("t")
	_, user, _ := e.store.AddUser("anna", "")
	fastEvents(e)
	base := serveEnv(t, e.app)
	var open []*sseConn
	for i := 0; i < eventPerWho; i++ {
		sc, code := openEvents(t, base, admin, nil)
		if code != 200 {
			t.Fatalf("stream %d = %d", i+1, code)
		}
		sc.wait(t, "hello", "", 5*time.Second)
		open = append(open, sc)
	}
	// A page that reloads, or a phone that drops off a tunnel, leaves its old
	// stream open until a write to it fails (the next ping, 20 s or more;
	// behind cloudflared longer). Refusing the newest stream then locked the
	// one page the owner was looking at out of live updates (owner,
	// 2026-11-29: "doesn't work on aiagent.joinanny.com"). The newest stream
	// takes the slot of the oldest instead.
	fifth, code := openEvents(t, base, admin, nil)
	if code != 200 {
		t.Fatalf("fifth stream = %d, want 200 (the oldest gives way)", code)
	}
	fifth.wait(t, "hello", "", 5*time.Second)
	ended := time.After(3 * time.Second)
	for gone := false; !gone; {
		select {
		case _, ok := <-open[0].ch:
			gone = !ok
		case <-ended:
			t.Fatal("the oldest stream stayed open after a newer one took its slot")
		}
	}
	if n := e.svc.openStreams(); n != eventPerWho {
		t.Fatalf("%d streams open, want %d", n, eventPerWho)
	}
	open = append(open[1:], fifth)
	// another token has its own slots, and takes none of the admin's
	if sc, code := openEvents(t, base, user, nil); code != 200 {
		t.Fatalf("user stream = %d", code)
	} else {
		sc.wait(t, "hello", "", 5*time.Second)
		sc.close()
	}
	for _, sc := range open {
		select {
		case _, ok := <-sc.ch:
			if !ok {
				t.Fatal("another token's stream ended one of the admin's")
			}
		default:
		}
	}
	open[0].close()
	deadline := time.Now().Add(3 * time.Second)
	for e.svc.openStreams() > eventPerWho-1 {
		if time.Now().After(deadline) {
			t.Fatalf("a closed client kept its slot: %d open", e.svc.openStreams())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sc, code := openEvents(t, base, admin, nil); code != 200 {
		t.Fatalf("after a close = %d", code)
	} else {
		sc.wait(t, "hello", "", 5*time.Second)
	}
	for _, sc := range open[1:] {
		sc.close()
	}
}

// The real service has a 60 s WriteTimeout, which fasthttp sets once per
// response: a stream must refresh it or die a minute in.
func TestEventsOutliveTheWriteTimeout(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.store.Enable("t")
	fastEvents(e)
	app := fiber.New(fiber.Config{WriteTimeout: 300 * time.Millisecond})
	e.svc.Mount(app)
	base := serveEnv(t, app)
	sc, code := openEvents(t, base, admin, nil)
	if code != 200 {
		t.Fatalf("open = %d", code)
	}
	sc.wait(t, "hello", "", 5*time.Second)
	end := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(end) {
		sc.wait(t, "ping", "", time.Second)
	}
}

func TestEventsStreamEndsAfterMaxAge(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.store.Enable("t")
	fastEvents(e)
	e.svc.events.maxAge = 300 * time.Millisecond
	base := serveEnv(t, e.app)
	sc, _ := openEvents(t, base, admin, nil)
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-sc.ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("the stream outlived its age")
		}
	}
}

// With --os-users a user's stream follows their room's snapshot, watched by
// the main service over the room's socket.
func TestEventsFollowAUsersRoom(t *testing.T) {
	e, _, o := osUserEnv(t)
	admin, _ := e.store.Enable("t")
	_, user, _ := e.store.AddUser("anna", "anna")
	fastEvents(e)
	var mu sync.Mutex
	at, status := "2026-11-04T03:00:01Z", "idle"
	instance(t, o, "anna", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/reviews") {
			_, _ = w.Write([]byte(`{"code":"SUCCESS","details":{"reviews":[]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":"SUCCESS","details":{"generatedAt":"` + time.Now().Format(time.RFC3339Nano) + `","sessions":[{"sessionId":"anna-sess","live":true,"status":"` + status + `","lastEventAt":"` + at + `"}]}}`))
	})
	base := serveEnv(t, e.app)
	us, code := openEvents(t, base, user, nil)
	if code != 200 {
		t.Fatalf("user open = %d", code)
	}
	us.wait(t, "hello", "", 5*time.Second)
	mu.Lock()
	at = "2026-11-04T03:00:09Z"
	mu.Unlock()
	us.wait(t, "session", "anna-sess", 5*time.Second)
	mu.Lock()
	status = "running"
	mu.Unlock()
	us.wait(t, "snapshot", "", 5*time.Second)

	// the admin viewing that room follows it too; an unknown room is refused
	as, code := openEvents(t, base, admin, map[string]string{AsHeader: "anna"})
	if code != 200 {
		t.Fatalf("admin as anna = %d", code)
	}
	as.wait(t, "hello", "", 5*time.Second)
	mu.Lock()
	at = "2026-11-04T03:00:20Z"
	mu.Unlock()
	as.wait(t, "session", "anna-sess", 5*time.Second)
	if _, code := openEvents(t, base, admin, map[string]string{AsHeader: "nobody"}); code != 404 {
		t.Fatalf("admin as an unknown room = %d", code)
	}
}

func TestFingerprintIgnoresVolatileFields(t *testing.T) {
	a := fingerprint([]byte(`{"generatedAt":"1","sessions":[{"sessionId":"x","lastEventAt":"1","usage":{"inputTokens":1},"doing":{"detail":"d","at":"1"},"status":"idle"}]}`))
	b := fingerprint([]byte(`{"sessions":[{"status":"idle","doing":{"at":"2","detail":"d"},"usage":{"inputTokens":9},"lastEventAt":"2","sessionId":"x"}],"generatedAt":"2"}`))
	c := fingerprint([]byte(`{"sessions":[{"sessionId":"x","status":"running"}]}`))
	if a != b || a == c {
		t.Fatalf("a %s b %s c %s", a, b, c)
	}
}

// Tasks, PM and policy are admin-browser routes (roles.go refuses users;
// devicegate.go refuses paired phones). The admin browser hears each change
// by event name and rev only; a user token and a paired phone never do.
func TestEventsTasksPMAndPolicyAreAdminOnly(t *testing.T) {
	e, admin := pmEnv(t, &fakePM{plan: twoStepPlan()})
	_, user, err := e.store.AddUser("anna", "")
	if err != nil {
		t.Fatal(err)
	}
	_, phone, err := e.store.AddDevice(Identity{Role: RoleAdmin}, "iPhone")
	if err != nil {
		t.Fatal(err)
	}
	fastEvents(e)
	base := serveEnv(t, e.app)

	as, code := openEvents(t, base, admin, nil)
	if code != 200 {
		t.Fatalf("admin open = %d", code)
	}
	us, code := openEvents(t, base, user, nil)
	if code != 200 {
		t.Fatalf("user open = %d", code)
	}
	ps, code := openEvents(t, base, phone, nil)
	if code != 200 {
		t.Fatalf("phone open = %d", code)
	}
	var lastRev uint64
	if h := as.wait(t, "hello", "", 5*time.Second); json.Unmarshal([]byte(h.data), &struct{ Rev *uint64 }{&lastRev}) != nil {
		t.Fatalf("hello data %q", h.data)
	}
	us.wait(t, "hello", "", 5*time.Second)
	ps.wait(t, "hello", "", 5*time.Second)

	checkRev := func(ev sseGot) {
		t.Helper()
		var d struct{ Rev uint64 }
		if err := json.Unmarshal([]byte(ev.data), &d); err != nil || d.Rev <= lastRev {
			t.Fatalf("%s event bad rev: got %q after %d", ev.name, ev.data, lastRev)
		}
		lastRev = d.Rev
	}

	if _, err := e.svc.Tasks.Create(taskstore.NewTask{
		ProjectID:          "api",
		Title:              "SECRET-TASK-TITLE",
		AcceptanceCriteria: []string{"pass"},
	}, taskstore.ActorUser, ""); err != nil {
		t.Fatal(err)
	}
	checkRev(as.wait(t, "tasks", "", 5*time.Second))

	if _, err := e.svc.PMThread.Ask("SECRET-PM-NOTE"); err != nil {
		t.Fatal(err)
	}
	checkRev(as.wait(t, "pm", "", 5*time.Second))

	if _, err := e.svc.SetPolicy(true, 80, "claude-haiku-5-5", "gpt-6-luna"); err != nil {
		t.Fatal(err)
	}
	checkRev(as.wait(t, "policy", "", 5*time.Second))

	if strings.Contains(as.text(), "SECRET") {
		t.Fatalf("admin stream leaked content: %s", as.text())
	}

	// Prove both the user stream and the admin phone stream ticked after all
	// three admin-only changes, and still received none of them.
	liveTranscript(t, e, "4848", "1003", "open-ev-0003")
	us.wait(t, "snapshot", "", 5*time.Second)
	ps.wait(t, "snapshot", "", 5*time.Second)

	for label, body := range map[string]string{"user": us.text(), "phone": ps.text()} {
		for _, forbidden := range []string{"event: tasks", "event: pm", "event: policy", "SECRET"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("%s stream received %q:\n%s", label, forbidden, body)
			}
		}
	}
}
