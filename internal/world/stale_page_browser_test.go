//go:build browser

// A tab left open across an upgrade (owner, 2026-12-09: "+ Open session"
// still said "No workspace configured" after v1.28.1 was installed).
//
//	go test -tags browser -run TestStalePageReloadsAfterAnUpgradeInBrowser ./internal/world/ -count=1
package world

import (
	"net"
	"testing"

	"github.com/gofiber/fiber/v3"
)

func TestStalePageReloadsAfterAnUpgradeInBrowser(t *testing.T) {
	e, root, _, _, _, _ := roomAdminEnv(t)
	usableRooms(t, e)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = e.app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() { _ = e.app.Shutdown() })
	base := "http://" + ln.Addr().String()
	p := startChrome(t)

	p.signIn(t, base, root)
	p.waitFor(t, "the live stream", "streamUp()")
	p.eval(t, "window.oldPage = true", nil)

	// the same stream after the service came back as another release:
	// nothing reloads while the version is the same...
	p.eval(t, "stopEvents(), ensureEvents(), true", nil)
	p.waitFor(t, "the stream again", "streamUp()")
	var still bool
	p.eval(t, "window.oldPage === true", &still)
	if !still {
		t.Fatal("the page reloaded without an upgrade")
	}
	// ...and the page loads itself again once it is another
	e.svc.setVersion("9.9.9")
	p.eval(t, "stopEvents(), ensureEvents(), true", nil)
	p.waitFor(t, "the new page", "typeof st === 'object' && !window.oldPage && st.snap && streamUp()")
	// it is still signed in, with the rooms' workspaces in its form
	p.waitFor(t, "the rooms' workspaces", "(st.snap.roomWorkspaces || []).length === 2")
}
