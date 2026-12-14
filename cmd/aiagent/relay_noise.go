package main

import (
	"context"
	"net/url"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/hotkhwan/aiagent/internal/relayclient"
	"github.com/hotkhwan/aiagent/internal/world"
)

// relayNoiseOn reports whether the Noise relay is switched on: the --relay-noise flag, or AIAGENT_RELAY_NOISE=1.
// Off by default; any other value of the variable is off.
func relayNoiseOn(flagValue bool, env string) bool { return flagValue || env == "1" }

// startRelay starts the relay client. With noise off it is the relay v0 start, byte for byte what serve did
// before slice A5. With noise on (gate G1: test payloads only) the client serves the mux through the HTTP
// bridge into app (GET /events as a stream, slice A6), and a revoked world device ends its relay device.
// The runtime is nil with noise off.
func startRelay(ctx context.Context, app *fiber.App, store *world.Store, noise bool, o relayclient.Options) (*relayclient.NoiseRuntime, error) {
	if !noise {
		return nil, relayclient.Start(ctx, o)
	}
	o.Stream = relayclient.FiberStream(app, "localhost")
	rt, err := relayclient.StartNoise(ctx, o, relayclient.FiberApp(app, "localhost"))
	if err != nil {
		return nil, err
	}
	store.OnDevicesRevoked = rt.DevicesRevoked
	_, _ = store.Load() // the baseline device list, so a later external removal is seen as one
	go watchState(ctx, store, stateWatchEvery)
	return rt, nil
}

// stateWatchEvery is how often the running service re-reads the switch file when the relay is on, so a
// `aiagent rotate-token|enable|disable` run from the CLI (a different process, no hook of its own) ends the
// relay devices it removed without waiting for the next HTTP request (R7-L1). Load is a stat unless the file
// changed.
var stateWatchEvery = 2 * time.Second

// watchState calls store.Load every `every` until ctx is done. Load tells OnDevicesRevoked about devices that
// another process removed.
func watchState(ctx context.Context, store *world.Store, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _ = store.Load()
		}
	}
}

// wirePairing joins pairing over the relay (slice A3) to the world service: the tickets the service issues
// are offered to the relay, the relay takes them and mints tokens through the service, and the owner's
// digits come in on POST /connect/pair/confirm. With noise off (rt nil) nothing is joined, so the service
// has no relay pairing and the confirm route answers 404.
func wirePairing(rt *relayclient.NoiseRuntime, svc *world.Service) {
	if rt == nil || svc == nil {
		return
	}
	rt.Pairing.Backend = svc
	svc.RelayPairing = rt.Pairing
}

// relayTestOrigin is the origin the page's "Relay (test)" client may connect to: the relay URL's scheme and
// host with http(s) turned into ws(s). Empty when the relay noise path is off, so the page CSP stays as it was.
func relayTestOrigin(rt *relayclient.NoiseRuntime, relayURL string) string {
	if rt == nil {
		return ""
	}
	u, err := url.Parse(relayURL)
	if err != nil || u.Host == "" {
		return ""
	}
	switch u.Scheme {
	case "ws", "wss":
		return u.Scheme + "://" + u.Host
	case "http":
		return "ws://" + u.Host
	case "https":
		return "wss://" + u.Host
	}
	return ""
}
