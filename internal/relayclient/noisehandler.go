package relayclient

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/hotkhwan/aiagent/internal/relaycrypto"
)

// NoiseHandler is the relay v1 slice T1 handler: it terminates the Noise IK
// handshake with a device and then serves exactly one framed request,
// GET /snapshot, returning a fixed TEST document. It has no access to the API,
// sessions, files or a shell, and it is not wired into cmd/aiagent.
//
// Per relayed connection: the first payload is IK message 1 (answered with
// message 2), every later payload is one Noise transport frame holding a
// request, answered with one frame holding the response. Any failure returns
// an error, which closes that connection only. Nothing here logs keys,
// tokens or payloads.
type NoiseHandler struct {
	// Server holds the identity and the allowlist (provisioned with
	// Server.AllowDevice in T1).
	Server *relaycrypto.Server
	// Token is the value X-Aiagent-Token must carry.
	Token string

	mu    sync.Mutex
	conns map[uint32]*relaycrypto.Session
	// pending marks a handshake in flight on a connection id. Closed removes
	// the mark, so a handshake that finishes after Closed (or after the id was
	// reused) finds its mark gone and installs nothing.
	pending map[uint32]uint64
	gen     uint64 // last handshake generation issued
	seen    map[[32]byte]struct{}
	order   [][32]byte
}

// nextGenLocked issues a handshake generation. It is a counter, not a pointer
// to a zero-size value: those may compare equal in Go, which would let an old
// handshake pass for its replacement.
//
// 0 is never issued: a missing pending entry reads as 0, so a counter that
// wrapped onto 0 would let a closed handshake pass for the current one.
func (h *NoiseHandler) nextGenLocked() uint64 {
	h.gen++
	if h.gen == 0 {
		h.gen = 1
	}
	return h.gen
}

// RequiresGeneration implements GenerationRequirer: Noise connections are only
// accepted when the relay numbers them, so a stale close can never end a
// replacement that reused the connection id.
func (h *NoiseHandler) RequiresGeneration() bool { return true }

// TestSnapshotBody is the fixed document served to a request with the right token.
const TestSnapshotBody = `{"test":true,"relay":"noise-t1"}`

const (
	// maxSeenM1 bounds the replay memory (FIFO). Only messages that
	// authenticated (an allowlisted device's static key) are kept, so junk
	// cannot flush it. A replayed message 1 older than this still cannot yield
	// a response (the replayer lacks the device's ephemeral key); the memory
	// only stops it from costing a session.
	maxSeenM1 = 4096
	// maxRequestJSON bounds what is parsed after decryption.
	maxRequestJSON = 8 * 1024
)

// FrameRequest and FrameResponse are the JSON inside a Noise transport frame.
type FrameRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers,omitempty"`
}

type FrameResponse struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// Serve implements Handler.
func (h *NoiseHandler) Serve(connID uint32, payload []byte) ([]byte, error) {
	h.mu.Lock()
	sess := h.conns[connID]
	h.mu.Unlock()
	if sess == nil {
		return h.handshake(connID, payload)
	}
	pt, err := sess.Open(payload)
	if err != nil {
		h.Closed(connID)
		return nil, err
	}
	resp := h.respond(pt)
	b, err := json.Marshal(resp)
	if err != nil {
		h.Closed(connID)
		return nil, err
	}
	frame, err := sess.Seal(b)
	if err != nil {
		h.Closed(connID)
		return nil, err
	}
	return frame, nil
}

func (h *NoiseHandler) handshake(connID uint32, msg1 []byte) ([]byte, error) {
	sum := sha256.Sum256(msg1)
	h.mu.Lock()
	mark := h.nextGenLocked()
	if _, dup := h.seen[sum]; dup {
		h.mu.Unlock()
		return nil, errors.New("noise handler: handshake message replayed")
	}
	if h.seen == nil {
		h.seen = map[[32]byte]struct{}{}
	}
	if h.pending == nil {
		h.pending = map[uint32]uint64{}
	}
	// Reserve the hash now so two identical messages racing cannot both pass;
	// it joins the bounded FIFO only if the handshake authenticates, so junk
	// that fails can never push a real entry out.
	h.seen[sum] = struct{}{}
	h.pending[connID] = mark
	h.mu.Unlock()

	fail := func(err error) ([]byte, error) {
		h.mu.Lock()
		delete(h.seen, sum)
		if h.pending[connID] == mark {
			delete(h.pending, connID)
		}
		h.mu.Unlock()
		return nil, err
	}
	msg2, sess, err := h.Server.AcceptReconnect(msg1)
	if err != nil {
		return fail(err)
	}
	h.mu.Lock()
	if h.pending[connID] != mark { // closed (or id reused) while we were answering
		h.mu.Unlock()
		sess.Close()
		return fail(errors.New("noise handler: connection closed during handshake"))
	}
	delete(h.pending, connID)
	if h.conns == nil {
		h.conns = map[uint32]*relaycrypto.Session{}
	}
	h.conns[connID] = sess
	h.order = append(h.order, sum)
	if len(h.order) > maxSeenM1 {
		delete(h.seen, h.order[0])
		h.order = h.order[1:]
	}
	h.mu.Unlock()
	return msg2, nil
}

// Closed implements ConnCloser.
func (h *NoiseHandler) Closed(connID uint32) {
	h.mu.Lock()
	sess := h.conns[connID]
	delete(h.conns, connID)
	delete(h.pending, connID)
	h.mu.Unlock()
	if sess != nil {
		sess.Close()
	}
}

// headerPairs reads a JSON object of string values and keeps every pair,
// duplicates included (a map would silently keep one).
type headerPairs []struct{ k, v string }

func (p *headerPairs) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if t == nil { // null
		return nil
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return errors.New("headers: not an object")
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		k, _ := kt.(string)
		vt, err := dec.Token()
		if err != nil {
			return err
		}
		v, ok := vt.(string)
		if !ok {
			return errors.New("headers: value is not a string")
		}
		*p = append(*p, struct{ k, v string }{k, v})
	}
	_, err = dec.Token()
	return err
}

type wireRequest struct {
	Method  string      `json:"method"`
	Path    string      `json:"path"`
	Headers headerPairs `json:"headers"`
}

func (h *NoiseHandler) respond(pt []byte) FrameResponse {
	var req wireRequest
	if len(pt) > maxRequestJSON || json.Unmarshal(pt, &req) != nil {
		return FrameResponse{Status: 400}
	}
	if req.Path != "/snapshot" {
		return FrameResponse{Status: 404}
	}
	if req.Method != "GET" {
		return FrameResponse{Status: 405}
	}
	// Fail closed on ambiguity: the token header must appear exactly once
	// (names compared case-insensitively), otherwise which value counts would
	// depend on map order or parser choice.
	var tok string
	n := 0
	for _, kv := range req.Headers {
		if strings.EqualFold(kv.k, "X-Aiagent-Token") {
			tok = kv.v
			n++
		}
	}
	if n != 1 || h.Token == "" || !tokenEqual(tok, h.Token) {
		return FrameResponse{Status: 401}
	}
	return FrameResponse{Status: 200, Body: json.RawMessage(TestSnapshotBody)}
}

// tokenEqual compares in constant time; hashing first hides the length too.
func tokenEqual(got, want string) bool {
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}
