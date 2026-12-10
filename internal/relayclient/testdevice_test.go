package relayclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/hotkhwan/aiagent/internal/relaycrypto"
)

// recorder keeps every WebSocket message that crosses a connection it wraps,
// in both directions: exactly what the relay Worker is handed or hands out
// (decoded from the WebSocket frame, so masking cannot hide a plaintext).
type recorder struct {
	mu     sync.Mutex
	all    bytes.Buffer
	binIn  int // binary messages read
	binOut int // binary messages written
	m1     [][]byte
}

func (r *recorder) note(in bool, t MsgType, b []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.all.Write(b)
	r.all.WriteByte(0)
	if t == Binary {
		if in {
			r.binIn++
		} else {
			r.binOut++
		}
	}
}

func (r *recorder) contains(s string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bytes.Contains(r.all.Bytes(), []byte(s))
}

func (r *recorder) size() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.all.Len()
}

func (r *recorder) counts() (in, out int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.binIn, r.binOut
}

type recConn struct {
	Conn
	rec *recorder
}

func (c recConn) Read(ctx context.Context) (MsgType, []byte, error) {
	t, b, err := c.Conn.Read(ctx)
	if err == nil {
		c.rec.note(true, t, b)
	}
	return t, b, err
}

func (c recConn) Write(ctx context.Context, t MsgType, b []byte) error {
	c.rec.note(false, t, b)
	return c.Conn.Write(ctx, t, b)
}

// recordingDial is a DialFunc for Client that records everything it carries.
func recordingDial(rec *recorder) DialFunc {
	return func(ctx context.Context, url string, h http.Header) (Conn, error) {
		c, err := dialWebSocket(ctx, url, h)
		if err != nil {
			return nil, err
		}
		return recConn{c, rec}, nil
	}
}

// testDevice is a Go device: it dials the device endpoint of the relay, runs
// Noise IK and sends framed requests. Test helper only.
type testDevice struct {
	conn Conn
	dev  *relaycrypto.Device
	sess *relaycrypto.Session
	m1   []byte
}

const deviceTimeout = 10 * time.Second

// dialDevice opens the device WebSocket (no handshake yet).
func dialDevice(base, sid string, dev *relaycrypto.Device, rec *recorder) (*testDevice, error) {
	ctx, cancel := context.WithTimeout(context.Background(), deviceTimeout)
	defer cancel()
	c, err := dialWebSocket(ctx, fmt.Sprintf("%s/v0/device/%s?device=%s", base, sid, dev.Hash()), nil)
	if err != nil {
		return nil, err
	}
	if rec != nil {
		c = recConn{c, rec}
	}
	return &testDevice{conn: c, dev: dev}, nil
}

// readBinary returns the next binary message, skipping relay control text.
func (d *testDevice) readBinary() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), deviceTimeout)
	defer cancel()
	for {
		t, b, err := d.conn.Read(ctx)
		if err != nil {
			return nil, err
		}
		if t == Binary {
			return b, nil
		}
	}
}

func (d *testDevice) writeBinary(b []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), deviceTimeout)
	defer cancel()
	return d.conn.Write(ctx, Binary, b)
}

// handshake sends IK message 1 and finishes on message 2.
func (d *testDevice) handshake() error {
	rc, m1, err := d.dev.StartReconnect()
	if err != nil {
		return err
	}
	d.m1 = m1
	if err := d.writeBinary(m1); err != nil {
		return err
	}
	m2, err := d.readBinary()
	if err != nil {
		return fmt.Errorf("no handshake reply: %w", err)
	}
	d.sess, err = rc.Finish(m2)
	return err
}

type reply struct {
	Status int
	Body   string
}

// send seals one request and returns the decrypted response.
func (d *testDevice) send(req FrameRequest) (reply, error) {
	b, _ := json.Marshal(req)
	frame, err := d.sess.Seal(b)
	if err != nil {
		return reply{}, err
	}
	return d.sendRaw(frame)
}

// sendRaw sends an already-built frame and decrypts the answer.
func (d *testDevice) sendRaw(frame []byte) (reply, error) {
	if err := d.writeBinary(frame); err != nil {
		return reply{}, err
	}
	enc, err := d.readBinary()
	if err != nil {
		return reply{}, err
	}
	pt, err := d.sess.Open(enc)
	if err != nil {
		return reply{}, err
	}
	var r FrameResponse
	if err := json.Unmarshal(pt, &r); err != nil {
		return reply{}, err
	}
	return reply{r.Status, string(r.Body)}, nil
}

func (d *testDevice) close() { _ = d.conn.Close() }

// expectNoReply reports an error if a binary message arrives before the
// connection is closed (or the short wait ends).
func (d *testDevice) expectNoReply(wait time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	for {
		t, _, err := d.conn.Read(ctx)
		if err != nil {
			return nil // closed or quiet: no response
		}
		if t == Binary {
			return errors.New("received a binary response, expected none")
		}
	}
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

// expectClosed requires the relay to close this connection within wait, with
// no binary response before that.
func (d *testDevice) expectClosed(wait time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	for {
		t, _, err := d.conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return errors.New("connection still open after the wait")
			}
			return nil
		}
		if t == Binary {
			return errors.New("received a binary response, expected none")
		}
	}
}
