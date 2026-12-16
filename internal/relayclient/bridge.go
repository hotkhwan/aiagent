package relayclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/hotkhwan/aiagent/internal/relaycrypto"
	"github.com/hotkhwan/aiagent/internal/relaymux"
)

// Request is what the bridge hands to the app: a fixed route and at most the token and Accept headers.
type Request struct {
	Method string
	Path   string // the app's own path, taken from the allowlist table, never from the client
	Header http.Header
}

// Response is what the app answered.
type Response struct {
	Status int
	Header http.Header
	Body   io.ReadCloser
}

// AppFunc runs one request in-process against the real HTTP handler chain.
type AppFunc func(ctx context.Context, r Request) (Response, error)

// Result is what goes back over the mux stream. Stream marks the answer of a stream route (GET /events): its
// body is long-lived and is carried by pumpStream.
type Result struct {
	Status int
	Header map[string]string
	Body   io.ReadCloser
	Stream bool
}

// Bridge executes decoded mux requests against App. Stream serves the stream routes (GET /events, slice A6):
// it returns as soon as the response headers are known and its Body yields the events as the service writes
// them; closing the Body must end the service's subscription and unblock a pending Read. With Stream nil a
// stream route answers 501.
type Bridge struct {
	App    AppFunc
	Stream AppFunc
	Store  *relaycrypto.DeviceStore
	Logger interface{ Printf(string, ...any) }
}

// ViaRelayHeader marks every request the bridge hands to the app. It is the same string as
// world.ViaRelayHeader (a test pins them); the world package is not imported here.
const ViaRelayHeader = "X-Aiagent-Via-Relay"

// routes is the whole relay allowlist (plan 4.4, phase 1). The key is matched byte for byte against what
// the client sent; the value is the path the app is called with, so no client byte ever reaches the app's
// router. Mutations stay closed until gate G2.
var routes = map[string]struct {
	appPath string
	stream  bool
}{
	"/me":       {appPath: "/aiagent/api/me"},
	"/snapshot": {appPath: "/aiagent/api/snapshot"},
	"/events":   {appPath: "/aiagent/api/events", stream: true}, // SSE, carried as a long-lived stream (slice A6)
}

func errResult(status int, code, msg string) Result {
	body := `{"code":"` + code + `","message":"` + msg + `"}`
	return Result{Status: status, Header: map[string]string{"content-type": "application/json; charset=utf-8", "cache-control": "no-store"}, Body: io.NopCloser(strings.NewReader(body))}
}

func (b *Bridge) logf(format string, a ...any) {
	if b.Logger != nil {
		b.Logger.Printf(format, a...)
	}
}

const (
	maxHeaderCount = 16
	maxHeaderValue = 512 // also the token's cap, like the Worker's
)

// pickHeaders keeps only the token (exactly once) and Accept (at most once). Everything else the client
// sent, Host and X-Forwarded-* included, is dropped. ok is false for an ambiguous or oversized block.
func pickHeaders(in headerPairs) (h http.Header, token string, ok bool) {
	if len(in) > maxHeaderCount {
		return nil, "", false
	}
	h = http.Header{}
	tokens, accepts := 0, 0
	for _, kv := range in {
		if len(kv.v) > maxHeaderValue || len(kv.k) > 64 {
			return nil, "", false
		}
		switch strings.ToLower(kv.k) {
		case "x-aiagent-token":
			tokens++
			token = kv.v
			h.Set("X-Aiagent-Token", kv.v)
		case "accept":
			accepts++
			if !printable(kv.v) {
				return nil, "", false
			}
			h.Set("Accept", kv.v)
		}
	}
	if tokens > 1 || accepts > 1 {
		return nil, "", false
	}
	return h, token, true
}

func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// Do is the whole decision for one request. It never forwards anything it did not validate.
func (b *Bridge) Do(ctx context.Context, deviceHash string, reqJSON []byte, hasBody bool) Result {
	var w wireRequest
	if len(reqJSON) > maxRequestJSON || json.Unmarshal(reqJSON, &w) != nil {
		return errResult(400, CodeBadRequest, "bad request")
	}
	rt, ok := routes[w.Path]
	if !ok || w.Method != "GET" {
		return errResult(404, CodeRoute, "route not available over the relay")
	}
	// Binding first: the token must be this session's device's own. The root admin token, another
	// device's token, no token and a revoked device all end here, before any handler runs.
	h, tok, ok := pickHeaders(w.Headers)
	if !ok {
		return errResult(400, CodeBadRequest, "bad request")
	}
	if be := CheckTokenBinding(b.Store, deviceHash, tok); be != nil {
		b.logf("device %.8s: request refused (token binding)", deviceHash)
		return errResult(be.Status, be.Code, "token does not belong to this device")
	}
	if hasBody {
		return errResult(400, CodeBadRequest, "a GET carries no body")
	}
	// every request that reaches the app through the relay is marked, so a handler that must never run over the
	// relay (the bind proof, G2) can refuse it even if a route were added to the allowlist by mistake
	h.Set(ViaRelayHeader, "1")
	app := b.App
	if rt.stream {
		if b.Stream == nil {
			return errResult(501, CodeNotImplemented, "event streams are not carried here")
		}
		app = b.Stream
	}
	resp, err := app(ctx, Request{Method: "GET", Path: rt.appPath, Header: h})
	if err != nil {
		b.logf("device %.8s: app error", deviceHash)
		return errResult(502, CodeInternal, "app error")
	}
	out := map[string]string{}
	for _, k := range []string{"Content-Type", "Cache-Control", "X-Content-Type-Options"} {
		if v := resp.Header.Get(k); v != "" {
			out[strings.ToLower(k)] = v
		}
	}
	return Result{Status: resp.Status, Header: out, Body: resp.Body, Stream: rt.stream}
}

// Error codes of the bridge (docs/V6_RELAY_A5_NOTES.md). CodeDeviceMismatch is in revoke.go.
const (
	CodeRoute          = "AIAGENT_RELAY_ROUTE"
	CodeBadRequest     = "AIAGENT_RELAY_BAD_REQUEST"
	CodeNotImplemented = "AIAGENT_RELAY_NOT_IMPLEMENTED"
	CodeInternal       = "AIAGENT_RELAY_INTERNAL"
)

// bodyWait bounds how long the bridge waits to learn whether a request has a body.
const bodyWait = 5 * time.Second

// Handler serves request streams of one Noise session; deviceHash is that session's device (from
// Session.DeviceHash), the only identity the token is held against.
func (b *Bridge) Handler(deviceHash string) relaymux.Handler {
	return func(ctx context.Context, s *relaymux.Stream) {
		hdr, err := s.Header(ctx)
		if err != nil {
			return
		}
		res := b.Do(ctx, deviceHash, hdr, requestHasBody(ctx, s))
		if res.Body != nil {
			defer res.Body.Close()
		}
		wh, err := json.Marshal(struct {
			Status  int               `json:"status"`
			Headers map[string]string `json:"headers,omitempty"`
		}{res.Status, res.Header})
		if err != nil {
			_ = s.Reset(relaymux.CodeInternal)
			return
		}
		if err := s.WriteHeaders(wh, false); err != nil {
			return
		}
		if res.Body == nil {
			return
		}
		if res.Stream {
			pumpStream(ctx, s, res.Body, streamQueueBytes)
			return
		}
		buf := make([]byte, 32<<10)
		for {
			n, rerr := res.Body.Read(buf)
			if n > 0 {
				if _, werr := s.Write(buf[:n]); werr != nil {
					return
				}
			}
			if rerr != nil {
				if rerr != io.EOF {
					_ = s.Reset(relaymux.CodeInternal)
				}
				return
			}
		}
	}
}

// requestHasBody reports whether the request stream carries any body byte. Anything but a clean end of the
// request (data, an error, no answer in time) counts as a body: a GET is refused unless it is empty.
func requestHasBody(ctx context.Context, s *relaymux.Stream) bool {
	got := make(chan bool, 1)
	go func() {
		var one [1]byte
		n, err := s.Read(one[:])
		got <- n > 0 || err != io.EOF
	}()
	t := time.NewTimer(bodyWait)
	defer t.Stop()
	select {
	case v := <-got:
		return v
	case <-t.C:
	case <-ctx.Done():
	}
	return true
}
