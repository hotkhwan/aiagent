// A WebSocket as a queue of binary messages. Text messages are relay control notes and are ignored.
import { RelayError } from './relay.mjs';

const SUB_RELAY = 'aiagent.relay.v1';

// openChannel dials `${origin}/v0/device/${serverId}` offering the relay subprotocol and the device hash
// (ADR 0003). It rejects when the socket never opens (a refused device looks like this to a browser).
export function openChannel(origin, serverId, deviceHash, WS = globalThis.WebSocket) {
  return new Promise((res, rej) => {
    let ws;
    try {
      ws = new WS(`${origin}/v0/device/${serverId}`, [SUB_RELAY, `aiagent.device.${deviceHash}`]);
    } catch {
      rej(new RelayError('connect', 'relay: cannot open the connection'));
      return;
    }
    ws.binaryType = 'arraybuffer';
    const queue = [];
    const waiters = [];
    let closed = false;
    const fail = () => {
      closed = true;
      while (waiters.length) {
        const w = waiters.shift();
        clearTimeout(w.timer);
        w.rej(new RelayError('closed', 'relay: connection closed'));
      }
    };
    ws.onmessage = (ev) => {
      if (typeof ev.data === 'string') return;
      const b = new Uint8Array(ev.data);
      const w = waiters.shift();
      w ? (clearTimeout(w.timer), w.res(b)) : queue.push(b);
    };
    ws.onclose = () => {
      fail();
      rej(new RelayError('connect', 'relay: the relay refused or dropped the connection'));
    };
    ws.onerror = () => {};
    ws.onopen = () => {
      if (ws.protocol !== SUB_RELAY) {
        ws.close();
        rej(new RelayError('connect', 'relay: unexpected subprotocol'));
        return;
      }
      res({
        send: (b) => {
          if (closed) throw new RelayError('closed', 'relay: connection closed');
          ws.send(b);
        },
        recv: (ms = 15000) =>
          queue.length
            ? Promise.resolve(queue.shift())
            : closed
              ? Promise.reject(new RelayError('closed', 'relay: connection closed'))
              : new Promise((r, j) => {
                  const w = { res: r, rej: j, timer: setTimeout(() => { const at = waiters.indexOf(w); if (at >= 0) waiters.splice(at, 1); j(new RelayError('timeout', 'relay: no answer')); }, ms) };
                  waiters.push(w);
                }),
        close: () => { fail(); try { ws.close(); } catch {} },
        get isClosed() { return closed; },
      });
    };
  });
}
