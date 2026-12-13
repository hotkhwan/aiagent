package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/hotkhwan/aiagent/internal/relayclient"
	"github.com/hotkhwan/aiagent/internal/world"
)

func TestRelayNoiseIsOffUnlessAskedFor(t *testing.T) {
	for _, c := range []struct {
		flag bool
		env  string
		want bool
	}{{false, "", false}, {false, "0", false}, {false, "true", false}, {false, "yes", false}, {false, " 1", false}, {false, "1", true}, {true, "", true}} {
		if got := relayNoiseOn(c.flag, c.env); got != c.want {
			t.Errorf("relayNoiseOn(%v, %q) = %v, want %v", c.flag, c.env, got, c.want)
		}
	}
}

// relaySpy is a stand-in relay: it counts connection attempts.
func relaySpy(t *testing.T) (url string, hits *atomic.Int32) {
	t.Helper()
	hits = new(atomic.Int32)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); http.Error(w, "no", 404) }))
	t.Cleanup(s.Close)
	return "ws" + strings.TrimPrefix(s.URL, "http"), hits
}

// Flag off: nothing changes. No relay connection, no new route, no revoke hook, nothing in the state dir.
func TestFlagOffOpensNoRelayConnectionAndAddsNothing(t *testing.T) {
	url, hits := relaySpy(t)
	dir := t.TempDir()
	app := fiber.New()
	app.Get("/x", func(c fiber.Ctx) error { return c.SendString("x") })
	routesBefore := len(app.GetRoutes())
	store := world.NewStore(dir)

	// the serve flags as an operator who never heard of the relay leaves them: no URL, no noise
	if rt, err := startRelay(context.Background(), app, store, relayNoiseOn(false, ""), relayclient.Options{StateDir: dir}); err != nil || rt != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("flag off made %d relay connection(s)", hits.Load())
	}
	if len(app.GetRoutes()) != routesBefore {
		t.Fatalf("routes %d -> %d", routesBefore, len(app.GetRoutes()))
	}
	if store.OnDevicesRevoked != nil {
		t.Fatal("revoke hook set with the flag off")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("state dir touched: %v", ents)
	}
	_ = url
}

// Flag on: the relay client dials, the hook is set, and no route is added to the app.
func TestFlagOnDialsRelayAndHooksRevoke(t *testing.T) {
	url, hits := relaySpy(t)
	dir := t.TempDir()
	app := fiber.New()
	routesBefore := len(app.GetRoutes())
	store := world.NewStore(dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt, err := startRelay(ctx, app, store, true, relayclient.Options{URL: url, StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if rt == nil || rt.Handler.Bridge.Stream == nil {
		t.Fatal("GET /events is not carried over the relay (no stream app, A6)")
	}
	deadline := time.Now().Add(5 * time.Second)
	for hits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if hits.Load() == 0 {
		t.Fatal("flag on never dialed the relay")
	}
	if store.OnDevicesRevoked == nil {
		t.Fatal("revoke hook not set")
	}
	if len(app.GetRoutes()) != routesBefore {
		t.Fatal("the relay added routes to the app")
	}
	// bad combination is an error, not a silent fallback
	if _, err := startRelay(ctx, app, store, true, relayclient.Options{StateDir: dir}); err == nil {
		t.Fatal("noise without a URL accepted")
	}
}
