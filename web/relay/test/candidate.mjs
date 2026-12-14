// The V2 harness adapter for the shipped JS client (src/) with the test-only server role.
import { x25519 } from '@noble/curves/ed25519.js';
import { makeInitiator } from '../src/noise.mjs';
import * as relay from '../src/relay.mjs';
import { createTestServer } from './testserver.mjs';

export async function load() {
  return {
    name: 'web/relay (noble + JS Noise)',
    constants: relay.constants,
    publicKey: (priv) => x25519.getPublicKey(priv),
    serverId: relay.serverId,
    deviceHash: relay.deviceHash,
    prologue: relay.prologue,
    // a fixed ephemeral key is replayed through makeInitiator: the shipped entry cannot do that
    device: ({ testEphemeral, ...o }) =>
      relay.createDevice(o, makeInitiator(() => (testEphemeral ? testEphemeral.slice() : x25519.utils.randomSecretKey()))),
    server: (o) => createTestServer(o),
    mux: relay.mux,
  };
}
