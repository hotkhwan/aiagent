package main

import (
	"context"

	"github.com/gofiber/fiber/v3"

	"github.com/hotkhwan/aiagent/internal/relayclient"
	"github.com/hotkhwan/aiagent/internal/world"
)

// relayNoiseOn reports whether the Noise relay is switched on: the --relay-noise flag, or AIAGENT_RELAY_NOISE=1.
// Off by default; any other value of the variable is off.
func relayNoiseOn(flagValue bool, env string) bool { return flagValue || env == "1" }

// startRelay starts the relay client. With noise off it is the relay v0 start, byte for byte what serve did
// before slice A5. With noise on (gate G1: test payloads only) the client serves the mux through the HTTP
// bridge into app, and a revoked world device ends its relay device.
func startRelay(ctx context.Context, app *fiber.App, store *world.Store, noise bool, o relayclient.Options) error {
	if !noise {
		return relayclient.Start(ctx, o)
	}
	rt, err := relayclient.StartNoise(ctx, o, relayclient.FiberApp(app, "localhost"))
	if err != nil {
		return err
	}
	store.OnDevicesRevoked = rt.DevicesRevoked
	return nil
}
