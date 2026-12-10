package relayclient

import (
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
	seen  map[[32]byte]struct{}
	order [][32]byte
}

// TestSnapshotBody is the fixed document served to a request with the right token.
const TestSnapshotBody = `{"test":true,"relay":"noise-t1"}`

const (
	// maxSeenM1 bounds the replay memory (FIFO). A replayed message 1 older
	// than this still cannot yield a response (the replayer lacks the device's
	// ephemeral key); the memory only stops it from costing a session.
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
	if _, dup := h.seen[sum]; dup {
		h.mu.Unlock()
		return nil, errors.New("noise handler: handshake message replayed")
	}
	if h.seen == nil {
		h.seen = map[[32]byte]struct{}{}
	}
	h.seen[sum] = struct{}{}
	h.order = append(h.order, sum)
	if len(h.order) > maxSeenM1 {
		delete(h.seen, h.order[0])
		h.order = h.order[1:]
	}
	h.mu.Unlock()

	msg2, sess, err := h.Server.AcceptReconnect(msg1)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	if h.conns == nil {
		h.conns = map[uint32]*relaycrypto.Session{}
	}
	h.conns[connID] = sess
	h.mu.Unlock()
	return msg2, nil
}

// Closed implements ConnCloser.
func (h *NoiseHandler) Closed(connID uint32) {
	h.mu.Lock()
	sess := h.conns[connID]
	delete(h.conns, connID)
	h.mu.Unlock()
	if sess != nil {
		sess.Close()
	}
}

func (h *NoiseHandler) respond(pt []byte) FrameResponse {
	var req FrameRequest
	if len(pt) > maxRequestJSON || json.Unmarshal(pt, &req) != nil {
		return FrameResponse{Status: 400}
	}
	if req.Path != "/snapshot" {
		return FrameResponse{Status: 404}
	}
	if req.Method != "GET" {
		return FrameResponse{Status: 405}
	}
	var tok string
	for k, v := range req.Headers {
		if strings.EqualFold(k, "X-Aiagent-Token") {
			tok = v
			break
		}
	}
	if !tokenEqual(tok, h.Token) || h.Token == "" {
		return FrameResponse{Status: 401}
	}
	return FrameResponse{Status: 200, Body: json.RawMessage(TestSnapshotBody)}
}

// tokenEqual compares in constant time; hashing first hides the length too.
func tokenEqual(got, want string) bool {
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}
