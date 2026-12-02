import type { RelayRoom } from '../src/room';

declare global {
  namespace Cloudflare {
    interface Env {
      RELAY: DurableObjectNamespace<RelayRoom>;
    }
  }
}
export {};
