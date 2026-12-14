// The shipped entry (bundled to relay-client.js): the only thing the page can reach. No test hooks,
// no fixed ephemeral keys, no server role.
import { createRelayClient } from './client.mjs';
import { createStore, browserBackend } from './store.mjs';
import { parsePairLink, takePairFragment, hasPairFragment } from './link.mjs';
import { requireX25519 } from './webcrypto.mjs';

globalThis.AiagentRelay = Object.freeze({
  createRelayClient,
  browserStore: () => createStore(browserBackend()),
  parsePairLink,
  takePairFragment,
  hasPairFragment,
  requireX25519,
});
