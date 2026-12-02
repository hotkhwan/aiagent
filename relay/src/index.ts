// aiagent relay v0 Worker: validates the path, applies a per-IP connection limit,
// then hands the upgrade to the Durable Object of that serverId.
// Dummy/test payloads only. NOT end-to-end encrypted. Never logs payloads.
import { routeRequest } from './proto';
import type { RelayRoom } from './room';

export { RelayRoom } from './room';

export interface RateLimiter {
  limit(o: { key: string }): Promise<{ success: boolean }>;
}

export interface Env {
  RELAY: DurableObjectNamespace<RelayRoom>;
  CONNECT_LIMIT?: RateLimiter;
}

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    const route = routeRequest(request.method, new URL(request.url));
    if (!route) return new Response('not found', { status: 404 });
    if (request.headers.get('Upgrade')?.toLowerCase() !== 'websocket') {
      return new Response('websocket upgrade required', { status: 426 });
    }
    if (env.CONNECT_LIMIT) {
      const ip = request.headers.get('CF-Connecting-IP') ?? 'unknown';
      let ok = true;
      try {
        ok = (await env.CONNECT_LIMIT.limit({ key: ip })).success;
      } catch {
        ok = true; // a failing limiter must not take the relay down
      }
      if (!ok) return new Response('too many connections', { status: 429, headers: { 'Retry-After': '60' } });
    }
    return env.RELAY.get(env.RELAY.idFromName(route.serverId)).fetch(request);
  },
} satisfies ExportedHandler<Env>;
