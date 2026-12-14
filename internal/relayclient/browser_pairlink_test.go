//go:build browser

package relayclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
)

// TestPairLinkInBrowser is the pairing slice end to end with the real UI on both sides: the owner's page (Chrome
// one) creates the relay link in its pairing dialog (server side: relayLink from the real keys and relay URL), a
// second Chrome (its own profile) opens that link with "Relay (test)" on and pairs through the real local Worker,
// the owner types the 6 digits into the owner's page, and the second browser reaches /snapshot. Negative paths:
// wrong digits, a tampered ticket, a tampered key, a link used twice, a replaced (cancelled) code, the owner's
// page seeing the code expire, and digits typed while no device waits.
//
//	go test -tags browser -run PairLinkInBrowser ./internal/relayclient/ -count=1
//
// RELAY_PAIRLINK_SHOTS=<dir> writes screenshots at 360, 768 and 1280 px.
func TestPairLinkInBrowser(t *testing.T) {
	base := startWorker(t)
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

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = f.app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() { _ = f.app.ShutdownWithTimeout(2 * time.Second) })
	page := "http://" + ln.Addr().String()
	waitUntil(t, "the server to reach the Worker", 40*time.Second, func() bool { return rt.Client.cur.Load() != nil })
	time.Sleep(500 * time.Millisecond)
	shots := os.Getenv("RELAY_PAIRLINK_SHOTS")

	click := func(p *cdpPage, id string) {
		t.Helper()
		p.eval(t, fmt.Sprintf(`(() => { document.getElementById(%q).click(); return true })()`, id), nil)
	}
	// owner = the browser that creates the link; dev = the other device
	owner, dev := startChrome(t), startChrome(t)
	for _, p := range []*cdpPage{owner, dev} {
		p.signIn(t, page, f.rootTok)
	}
	switchOn := func(p *cdpPage) {
		t.Helper()
		click(p, "helpBtn")
		p.waitFor(t, "the switch", "document.getElementById('relayTestSwitch')")
		click(p, "relayTestSwitch")
	}
	devState := func() string {
		var s string
		dev.eval(t, `(document.querySelector('#relayDlg .relayState') || {dataset: {}}).dataset.state || ''`, &s)
		return s
	}
	waitDev := func(what string, want ...string) {
		t.Helper()
		var got string
		for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(150 * time.Millisecond) {
			got = devState()
			for _, w := range want {
				if got == w {
					return
				}
			}
		}
		var txt string
		dev.eval(t, "document.getElementById('relayDlg') ? document.getElementById('relayDlg').innerText : ''", &txt)
		t.Fatalf("waiting for %s: device state %q, want %v; panel:\n%s\nconsole:\n%s", what, got, want, txt, dev.consoleText())
	}
	shot := func(p *cdpPage, name string) {
		if shots == "" {
			return
		}
		for _, w := range []int{360, 768, 1280} {
			p.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": 900, "deviceScaleFactor": 1, "mobile": w < 700})
			p.eval(t, `(() => { const b = document.getElementById('relayOwner'); if (b) b.scrollIntoView({block: 'center'}); return true })()`, nil)
			time.Sleep(300 * time.Millisecond)
			var s struct{ Data string }
			_ = json.Unmarshal(p.call(t, "Page.captureScreenshot", map[string]any{"format": "png"}), &s)
			b, _ := base64.StdEncoding.DecodeString(s.Data)
			_ = os.WriteFile(filepath.Join(shots, fmt.Sprintf("pairlink-%s-%d.png", name, w)), b, 0o644)
		}
		p.call(t, "Emulation.clearDeviceMetricsOverride", nil)
	}

	// 1. the owner's dialog: with the switch off there is no relay step, though the server sent the link
	click(owner, "connectBtn")
	owner.waitFor(t, "the phone code", "document.querySelector('#connectBody .connectQR')")
	time.Sleep(300 * time.Millisecond)
	var has bool
	owner.eval(t, `!!document.getElementById('relayOwner')`, &has)
	if has {
		t.Fatal("the relay step is shown with the Relay (test) switch off")
	}
	owner.eval(t, `(() => { document.getElementById('connectDlg').close(); return true })()`, nil)
	switchOn(owner)
	switchOn(dev)
	owner.waitFor(t, "the relay panel", "document.getElementById('relayDlg')")
	owner.eval(t, `(() => { document.getElementById('relayDlg').close(); return true })()`, nil)
	click(owner, "connectBtn")
	owner.waitFor(t, "the relay step", "document.getElementById('relayOwnerLink') && document.getElementById('relayOwnerLink').value")
	ownerLink := func() string {
		var s string
		owner.eval(t, `document.getElementById('relayOwnerLink').value`, &s)
		return s
	}
	newLink := func() string {
		t.Helper()
		old := ownerLink()
		owner.eval(t, `(() => { drawPair(); return true })()`, nil)
		owner.waitFor(t, "a new link", fmt.Sprintf("document.getElementById('relayOwnerLink') && document.getElementById('relayOwnerLink').value && document.getElementById('relayOwnerLink').value !== %q", old))
		return ownerLink()
	}
	link := ownerLink()
	linkRE := regexp.MustCompile(`^` + regexp.QuoteMeta(page) + `/#v=1&s=` + rt.ServerID() + `&k=[A-Za-z0-9_-]{86}&t=pair_[A-Za-z0-9_-]{43}&r=` + regexp.QuoteMeta(base) + `$`)
	if !linkRE.MatchString(link) {
		t.Fatalf("link shape: %q", link)
	}
	if strings.Contains(link, f.rootTok) {
		t.Fatal("the link carries the root token")
	}
	var lbl string
	owner.eval(t, `document.getElementById('relayOwner').innerText`, &lbl)
	if !strings.Contains(lbl, "test only") || !strings.Contains(lbl, "6 digits") {
		t.Fatalf("the relay step must say test only and ask for the digits: %q", lbl)
	}
	shot(owner, "1-owner")

	// the device opens a link as its own page fragment, confirms it, and (optionally) pairs
	openOnDevice := func(l string) {
		t.Helper()
		dev.call(t, "Page.navigate", map[string]any{"url": "about:blank"})
		dev.call(t, "Page.navigate", map[string]any{"url": l})
		dev.waitFor(t, "the device's page", "document.readyState === 'complete' && st.me && st.snap")
		dev.waitFor(t, "the confirmation", "document.getElementById('relayConfirmPair')")
		click(dev, "relayConfirmPair")
	}
	devSAS := func() string {
		dev.waitFor(t, "the six digits", "document.getElementById('relaySas') && /^[0-9]{6}$/.test(document.getElementById('relaySas').textContent)")
		var s string
		dev.eval(t, `document.getElementById('relaySas').textContent`, &s)
		return s
	}
	ownerMsg := func() string {
		var s string
		owner.eval(t, `document.getElementById('relayOwnerMsg').textContent`, &s)
		return s
	}
	typeDigits := func(d string) {
		t.Helper()
		owner.eval(t, fmt.Sprintf(`(() => { document.getElementById('relayOwnerSas').value = %q; document.querySelector('#relayOwner form').requestSubmit(); return true })()`, d), nil)
	}
	// typeUntil types the digits again until the owner's page shows want (the device's confirm frame may not
	// have reached the server yet; "no pairing waiting" burns nothing)
	typeUntil := func(d, want string) {
		t.Helper()
		deadline := time.Now().Add(25 * time.Second)
		for time.Now().Before(deadline) {
			typeDigits(d)
			time.Sleep(700 * time.Millisecond)
			if strings.Contains(ownerMsg(), want) {
				return
			}
		}
		t.Fatalf("the owner's page never showed %q, it shows %q", want, ownerMsg())
	}
	snapshotOnDevice := func() {
		t.Helper()
		click(dev, "relayGetSnapshot")
		dev.waitFor(t, "the snapshot", "document.getElementById('relayResultHead') && document.getElementById('relayResultHead').textContent.includes('/snapshot')")
		var head, body string
		dev.eval(t, `document.getElementById('relayResultHead').textContent`, &head)
		dev.eval(t, `document.getElementById('relayResult').textContent`, &body)
		if !strings.Contains(head, "→ 200") || !strings.Contains(body, `"version"`) {
			t.Fatalf("snapshot over the relay: %q %.200q", head, body)
		}
	}

	// 2. wrong digits: refused, the owner is told, the device fails, nothing is minted
	openOnDevice(link)
	sas := devSAS()
	shot(dev, "2-device-sas")
	time.Sleep(time.Second)
	typeDigits(fmt.Sprintf("%06d", (atoi(sas)+1)%1000000))
	owner.waitFor(t, "a refusal", "document.getElementById('relayOwnerMsg').classList.contains('bad')")
	if m := ownerMsg(); !strings.Contains(m, "not accepted") || !strings.Contains(m, "one try") {
		t.Fatalf("refusal text: %q", m)
	}
	waitDev("wrong digits", "failed")
	var typed string
	owner.eval(t, `document.getElementById('relayOwnerSas').value`, &typed)
	if typed != "" {
		t.Fatalf("the digits stayed in the input: %q", typed)
	}
	shot(owner, "2-owner-refused")

	// 3. a tampered ticket: the handshake fails in the device, the owner is never asked for digits
	link = newLink()
	tampered := regexp.MustCompile(`(t=pair_.{8})(.)`).ReplaceAllStringFunc(link, func(s string) string {
		c := s[len(s)-1]
		n := byte('A')
		if c == 'A' {
			n = 'B'
		}
		return s[:len(s)-1] + string(n)
	})
	if tampered == link {
		t.Fatal("tamper did nothing")
	}
	openOnDevice(tampered)
	waitDev("a tampered ticket", "failed")

	// 4. a tampered key: the device recomputes the server id and refuses before it sends anything, so the
	// untouched link still works afterwards
	link = newLink()
	badKey := regexp.MustCompile(`(&k=.{10})(.)`).ReplaceAllStringFunc(link, func(s string) string {
		c := s[len(s)-1]
		n := byte('A')
		if c == 'A' {
			n = 'B'
		}
		return s[:len(s)-1] + string(n)
	})
	openOnDevice(badKey)
	waitDev("a tampered key", "failed")

	// 5. the good flow: the link, the digits typed in the owner's page, then /snapshot over the relay
	openOnDevice(link)
	sas = devSAS()
	typeUntil(sas, "Paired")
	if m := ownerMsg(); strings.Contains(m, sas) {
		t.Fatalf("the owner's page echoes the digits: %q", m)
	}
	waitDev("the pairing", "connected")
	snapshotOnDevice()
	shot(dev, "3-device-connected")
	shot(owner, "3-owner-paired")
	var okDigits string
	owner.eval(t, `document.getElementById('relayOwnerSas').value`, &okDigits)
	if okDigits != "" {
		t.Fatal("the digits stayed in the input after success")
	}

	// 6. the same link a second time is refused (single use), even after the device forgot its pairing
	click(dev, "relayForget")
	waitDev("forget", "not_paired")
	openOnDevice(link)
	waitDev("a used link", "failed")

	// 7. a replaced code: "new code" cancels the old one, so the old link opens nothing
	oldLink := newLink()
	_ = newLink()
	openOnDevice(oldLink)
	waitDev("a replaced code", "failed")

	// 8. the code runs out while the owner reads the digits: the page says expired, and sends nothing
	owner.eval(t, `(() => { window.__realNow = Date.now; Date.now = () => window.__realNow() + 11 * 60 * 1000; return true })()`, nil)
	typeDigits("123456")
	owner.waitFor(t, "the expiry message", "document.getElementById('relayOwnerMsg').textContent.includes('expired')")
	owner.eval(t, `(() => { Date.now = window.__realNow; return true })()`, nil)

	// 9. digits typed while no device waits: one generic refusal
	typeDigits("123456")
	owner.waitFor(t, "the no-one-waiting answer", "document.getElementById('relayOwnerMsg').textContent.includes('not accepted')")

	// 10. hygiene: the digits are in no storage, no URL, no console, and the dialog's close removes the input
	typeDigits("654321")
	time.Sleep(700 * time.Millisecond)
	var hyg struct{ Local, Session, Href, Dom string }
	owner.eval(t, `({Local: JSON.stringify(localStorage), Session: JSON.stringify(sessionStorage), Href: location.href, Dom: document.body.innerText + [...document.querySelectorAll('*')].flatMap(e => [...e.attributes].map(a => a.value)).join(' ')})`, &hyg)
	for name, v := range map[string]string{"localStorage": hyg.Local, "sessionStorage": hyg.Session, "url": hyg.Href, "dom": hyg.Dom, "console": owner.consoleText()} {
		if strings.Contains(v, "654321") || strings.Contains(v, "123456") {
			t.Errorf("the typed digits are in the %s", name)
		}
	}
	owner.eval(t, `(() => { document.getElementById('connectDlg').close(); return true })()`, nil)
	var gone struct{ Box, Ref bool }
	owner.eval(t, `({Box: !!document.getElementById('relayOwner'), Ref: relayOwnerSas !== null})`, &gone)
	if gone.Box || gone.Ref {
		t.Fatalf("closing the dialog must remove the step and drop the input: %+v", gone)
	}
	for _, p := range []*cdpPage{owner, dev} {
		if m := regexp.MustCompile(`kaw_[A-Za-z0-9_-]{43}`).FindAllString(p.consoleText(), -1); len(m) > 0 {
			t.Errorf("a token reached the console")
		}
		if strings.Contains(p.consoleText(), "pair_") {
			t.Errorf("a ticket reached the console")
		}
	}
}
