//go:build browser

package relayclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/hotkhwan/aiagent/internal/world"
)

// TestRelayTestClientInBrowser is slice W2 end to end: headless Chrome loads the real page from the real world
// app, the "Relay (test)" switch loads the JavaScript Noise client, which pairs through the real local Worker
// (wrangler dev --local) with the Go server (StartNoise joined to the world as cmd/aiagent does), shows the
// 6-digit code, the owner's digits go through POST /connect/pair/confirm, and /snapshot and /me come back over
// the relay. Then: reload and reconnect with the stored keys, revoke at the server and the next call fails,
// and the negative cases (wrong ticket, wrong digits, a used link, a wiped key store).
//
//	go test -tags browser -run InBrowser ./internal/relayclient/ -count=1
//
// RELAY_W2_SHOTS=<dir> also writes screenshots at 360, 768 and 1280 px. Nothing leaves the machine; no
// production Worker, no token, only test keys.
func TestRelayTestClientInBrowser(t *testing.T) {
	base := startWorker(t) // ws://127.0.0.1:<port>
	f := newWorldFix(t)
	f.svc.RelayTestOrigin = base
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	rt, err := StartNoise(ctx, Options{URL: base, StateDir: dir}, FiberApp(f.app, "localhost"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cancel)
	f.store.OnDevicesRevoked = rt.DevicesRevoked
	rt.Pairing.Backend = f.svc
	f.svc.RelayPairing = rt.Pairing
	rig := &pairRig{t: t, f: f}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = f.app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() { _ = f.app.ShutdownWithTimeout(2 * time.Second) })
	page := "http://" + ln.Addr().String()
	waitUntil(t, "the server to reach the Worker", 40*time.Second, func() bool { return rt.Client.cur.Load() != nil })
	time.Sleep(500 * time.Millisecond)

	keys := append(append([]byte{}, mustPub(t, dir)...), mustSign(t, dir)...)
	link := func(ticket string) string {
		return "https://www.joinanny.com/pair#v=1&s=" + rt.ServerID() + "&k=" + base64.RawURLEncoding.EncodeToString(keys) + "&t=" + ticket + "&r=" + url.QueryEscape(base)
	}
	shots := os.Getenv("RELAY_W2_SHOTS")

	p := startChrome(t)
	p.signIn(t, page, f.rootTok)
	rootTokRE := regexp.MustCompile(`kaw_[A-Za-z0-9_-]{43}`)

	// 1. off by default: nothing of the relay client is fetched or defined
	var off struct {
		Defined bool
		Fetched bool
		Key     string
	}
	p.eval(t, `({Defined: typeof AiagentRelay !== 'undefined', Fetched: performance.getEntriesByType('resource').some(r => r.name.includes('/relay/')), Key: Object.keys(localStorage).filter(k => k.startsWith('aiagentRelayTest')).join()})`, &off)
	if off.Defined || off.Fetched || off.Key != "" {
		t.Fatalf("the relay client must be off by default: %+v", off)
	}

	// 2. the switch loads the client and opens the panel
	p.eval(t, `(() => { document.getElementById('helpBtn').click(); return true })()`, nil)
	p.waitFor(t, "the switch", "document.getElementById('relayTestSwitch')")
	p.eval(t, `(() => { document.getElementById('relayTestSwitch').click(); return true })()`, nil)
	state := func() string {
		var s string
		p.eval(t, `(document.querySelector('#relayDlg .relayState') || {dataset: {}}).dataset.state || ''`, &s)
		return s
	}
	waitState := func(what string, want ...string) string {
		t.Helper()
		var got string
		for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(150 * time.Millisecond) {
			got = state()
			for _, w := range want {
				if got == w {
					return got
				}
			}
		}
		var txt string
		p.eval(t, "document.getElementById('relayDlg') ? document.getElementById('relayDlg').innerText : ''", &txt)
		t.Fatalf("waiting for %s: state %q, want %v; panel:\n%s\nconsole:\n%s", what, got, want, txt, p.consoleText())
		return ""
	}
	waitState("the panel", "not_paired")
	shot := func(name string) {
		if shots == "" {
			return
		}
		for _, w := range []int{360, 768, 1280} {
			p.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": 800, "deviceScaleFactor": 1, "mobile": w < 700})
			time.Sleep(250 * time.Millisecond)
			r := p.call(t, "Page.captureScreenshot", map[string]any{"format": "png"})
			var s struct{ Data string }
			_ = json.Unmarshal(r, &s)
			b, _ := base64.StdEncoding.DecodeString(s.Data)
			_ = os.WriteFile(filepath.Join(shots, fmt.Sprintf("relay-%s-%d.png", name, w)), b, 0o644)
		}
		p.call(t, "Emulation.clearDeviceMetricsOverride", nil)
	}
	shot("1-not-paired")

	pairWith := func(text string) {
		p.eval(t, fmt.Sprintf(`(() => { const i = document.getElementById('relayLink'); i.value = %q; document.querySelector('#relayDlg .relayPair').click(); return true })()`, text), nil)
	}
	confirm := func(sas string) int {
		var last int
		waitUntil(t, "the server to take the confirm frame", 20*time.Second, func() bool {
			last, _ = rig.post("/aiagent/api/connect/pair/confirm", f.rootTok, `{"sas":"`+sas+`"}`)
			return last == 200
		})
		return last
	}
	readSAS := func() string {
		p.waitFor(t, "the six digits", "document.getElementById('relaySas') && /^[0-9]{6}$/.test(document.getElementById('relaySas').textContent)")
		var s string
		p.eval(t, `document.getElementById('relaySas').textContent`, &s)
		return s
	}

	// 3. wrong ticket: the handshake fails in the page, nothing is stored
	good := rig.issue()
	wrong := "pair_" + strings.Repeat("A", 43)
	pairWith(link(wrong))
	waitState("a wrong ticket", "failed")
	var stored bool
	p.eval(t, `new Promise(res => { const r = indexedDB.open('aiagent-relay-test'); r.onsuccess = () => { const db = r.result; const ok = db.objectStoreNames.contains('kv'); if (!ok) { db.close(); return res(false) } const g = db.transaction('kv').objectStore('kv').get('secret'); g.onsuccess = () => { db.close(); res(!!g.result) } }; r.onerror = () => res(false) })`, &stored)
	if stored {
		t.Fatal("a failed pairing left a secret record behind")
	}
	_ = good // the wrong attempt took the open ticket (win or lose, plan 4.2): a fresh one is needed

	// 4. wrong digits: the owner types other digits, the server mints nothing, the page fails
	tk := rig.issue()
	p.eval(t, `(() => { document.querySelector('#relayDlg .relayPair'); return true })()`, nil)
	pairWith(link(tk))
	sas := readSAS()
	shot("2-sas")
	wrongSAS := fmt.Sprintf("%06d", (atoi(sas)+1)%1000000)
	time.Sleep(time.Second) // the confirm frame reaches the server; every refusal is one generic 404
	if code, _ := rig.post("/aiagent/api/connect/pair/confirm", f.rootTok, `{"sas":"`+wrongSAS+`"}`); code == 200 {
		t.Fatal("the server accepted the wrong digits")
	}
	waitState("wrong digits", "failed")

	// 5. the good flow, by pasting the link
	tk = rig.issue()
	pairWith(link(tk))
	sas = readSAS()
	if code := confirm(sas); code != 200 {
		t.Fatalf("confirm = %d", code)
	}
	waitState("the pairing", "connected")
	shot("3-connected")
	var head, body string
	p.eval(t, `(() => { document.getElementById('relayGetSnapshot').click(); return true })()`, nil)
	p.waitFor(t, "the snapshot", "document.getElementById('relayResultHead') && document.getElementById('relayResultHead').textContent.includes('/snapshot')")
	p.eval(t, `document.getElementById('relayResultHead').textContent`, &head)
	p.eval(t, `document.getElementById('relayResult').textContent`, &body)
	if !strings.Contains(head, "→ 200") || !strings.HasPrefix(strings.TrimSpace(body), "{") {
		t.Fatalf("snapshot over the relay: %q %.200q", head, body)
	}
	hs, _, hb := f.http(t, "/snapshot", f.rootTok)
	if hs != 200 || !strings.Contains(hb, `"version"`) || !strings.Contains(body, `"version"`) {
		t.Fatalf("the relay's snapshot differs from HTTP (version missing): http %d", hs)
	}
	p.eval(t, `(() => { document.getElementById('relayGetMe').click(); return true })()`, nil)
	p.waitFor(t, "/me", "document.getElementById('relayResultHead').textContent.includes('/me')")

	// 6. hygiene: no pairing secret in storage, URL, DOM or console; the device key is non-extractable
	var hyg struct {
		Hash, Cookie, Local, Session, Text string
		Extractable                        bool
		HasSecret                          bool
	}
	p.eval(t, `new Promise(res => { const r = indexedDB.open('aiagent-relay-test'); r.onsuccess = () => { const db = r.result; const tx = db.transaction('kv'); const s = tx.objectStore('kv'); const d = s.get('device'); const k = s.get('secret'); tx.oncomplete = () => { db.close(); res({ Hash: location.href, Cookie: document.cookie, Local: JSON.stringify(localStorage), Session: JSON.stringify(sessionStorage), Text: document.body.innerText, Extractable: !!(d.result && d.result.privateKey.extractable), HasSecret: !!(k.result && k.result.ct) }) } } })`, &hyg)
	if hyg.Extractable || !hyg.HasSecret || strings.Contains(hyg.Hash, "pair_") || strings.Contains(hyg.Hash, "#v=1") {
		t.Fatalf("storage hygiene: %+v", hyg)
	}
	for name, v := range map[string]string{"url": hyg.Hash, "cookie": hyg.Cookie, "local": hyg.Local, "session": hyg.Session, "dom": hyg.Text, "console": p.consoleText()} {
		for _, m := range rootTokRE.FindAllString(v, -1) {
			if m != f.rootTok {
				t.Errorf("a token other than the root login is in the %s: %.8s…", name, m)
			}
		}
		if strings.Contains(v, tk) || strings.Contains(v, strings.TrimPrefix(tk, "pair_")) {
			t.Errorf("the pairing ticket is in the %s", name)
		}
	}

	// 7. a page reload reconnects with IK from the stored keys
	p.call(t, "Page.navigate", map[string]any{"url": page + "/aiagent/?lang=en"})
	p.waitFor(t, "the app", "document.readyState === 'complete' && st.me && st.snap")
	p.eval(t, `(() => { document.getElementById('helpBtn').click(); return true })()`, nil)
	p.waitFor(t, "the open button", "document.getElementById('relayTestOpen')")
	p.eval(t, `(() => { document.getElementById('relayTestOpen').click(); return true })()`, nil)
	waitState("the reconnect", "connected")
	p.eval(t, `(() => { document.getElementById('relayGetMe').click(); return true })()`, nil)
	p.waitFor(t, "/me after reconnect", "document.getElementById('relayResultHead') && document.getElementById('relayResultHead').textContent.includes('→ 200')")

	// 8. the used link is not usable again (single use), even after "forget"
	p.eval(t, `(() => { document.getElementById('relayForget').click(); return true })()`, nil)
	waitState("forget", "not_paired")
	pairWith(link(tk))
	waitState("a used link", "failed")

	// 9. the link as a page fragment: read once, removed from the address bar, then pairs
	tk2 := rig.issue()
	p.eval(t, `(() => { document.querySelector('#relayDlg') && document.querySelector('#relayDlg').close(); return true })()`, nil)
	p.call(t, "Page.navigate", map[string]any{"url": "about:blank"}) // a hash-only change would not reload the page
	p.call(t, "Page.navigate", map[string]any{"url": page + "/aiagent/?lang=en#" + strings.SplitN(link(tk2), "#", 2)[1]})
	p.waitFor(t, "the app", "document.readyState === 'complete' && st.me && st.snap")
	var hashAfter string
	p.waitFor(t, "the panel from the fragment", "document.getElementById('relaySas') || document.querySelector('#relayDlg .relayState')")
	p.eval(t, `location.hash + '|' + location.href`, &hashAfter)
	if strings.Contains(hashAfter, "pair_") || strings.Contains(hashAfter, "v=1") {
		t.Fatalf("the fragment is still in the address bar: %s", hashAfter)
	}
	sas = readSAS()
	if code := confirm(sas); code != 200 {
		t.Fatalf("confirm = %d", code)
	}
	waitState("the fragment pairing", "connected")

	// 10. revoke at the server: the next call fails visibly
	_, _, devs := f.http(t, "/connect/devices", f.rootTok)
	var devID string
	for _, m := range regexp.MustCompile(`"id":"([^"]+)"`).FindAllStringSubmatch(devs, -1) {
		if m[1] != f.adminDev.ID && m[1] != f.userDev.ID {
			devID = m[1]
		}
	}
	if devID == "" {
		t.Fatalf("no relay-paired device in %s", devs)
	}
	if err := f.store.RevokeDevice(world.Identity{Role: world.RoleAdmin}, devID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	p.eval(t, `(() => { document.getElementById('relayGetSnapshot').click(); return true })()`, nil)
	waitState("the revoked device", "revoked")
	var alert string
	p.eval(t, `(document.querySelector('#relayDlg [role=alert]') || {textContent: ''}).textContent`, &alert)
	if alert == "" {
		t.Fatal("a revoked device must show an alert")
	}
	shot("4-revoked")

	// 11. the stored keys are wiped (another tab, "clear site data"): the page says it is not paired
	tk3 := rig.issue()
	p.eval(t, `(() => { document.getElementById('relayForget').click(); return true })()`, nil)
	waitState("forget", "not_paired")
	pairWith(link(tk3))
	sas = readSAS()
	if code := confirm(sas); code != 200 {
		t.Fatalf("confirm = %d", code)
	}
	waitState("pairing again", "connected")
	p.eval(t, `new Promise(res => { const r = indexedDB.deleteDatabase('aiagent-relay-test'); r.onsuccess = () => res(true); r.onerror = () => res(false) })`, nil)
	p.eval(t, `(() => { document.getElementById('relayGetMe').click(); return true })()`, nil)
	waitState("the wiped store", "not_paired")

	// the page never logged a token or a ticket
	for _, c := range []string{tk, tk2, tk3} {
		if strings.Contains(p.consoleText(), strings.TrimPrefix(c, "pair_")) {
			t.Error("a pairing ticket reached the console")
		}
	}
	for _, m := range rootTokRE.FindAllString(p.consoleText(), -1) {
		t.Errorf("a token reached the console: %.8s…", m)
	}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}
