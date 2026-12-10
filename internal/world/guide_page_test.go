package world

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

// The usage page is open to anyone who can reach the service, like the page
// itself, and is invisible while the service is off.
func TestGuidePageIsInvisibleWhileDisabled(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/guide", "/aiagent/guide", "/aiagent/guide.js"} {
		code, _, body := e.do(t, "GET", p, "", "")
		if code != 404 || strings.Contains(body, "WEBINIT-SPA") {
			t.Fatalf("%s while disabled: %d %q", p, code, body)
		}
	}
}

func TestGuidePageIsServedWhenEnabled(t *testing.T) {
	e := newEnv(t)
	if _, err := e.store.Enable("test"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/guide", "/aiagent/guide"} {
		resp, err := e.app.Test(httptest.NewRequest("GET", p, nil))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		body := string(b)
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s = %d", p, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Errorf("GET %s Content-Type = %q", p, ct)
		}
		if csp := resp.Header.Get("Content-Security-Policy"); csp != securityHeader {
			t.Errorf("GET %s CSP = %q", p, csp)
		}
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-transform") {
			t.Errorf("GET %s Cache-Control = %q, want no-transform", p, cc)
		}
		for _, want := range []string{`id="w1"`, `id="w10"`, `id="guideDownload"`, `/aiagent/guide.js`, `/aiagent/styles.css`} {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s lacks %s", p, want)
			}
		}
		// CSP: no inline script, no inline style attribute
		if strings.Contains(body, "<script>") || strings.Contains(body, ` style="`) {
			t.Errorf("GET %s carries inline script or style that the CSP blocks", p)
		}
	}
	resp, err := e.app.Test(httptest.NewRequest("GET", "/aiagent/guide.js", nil))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("guide.js: %v %v", err, resp)
	}
}
