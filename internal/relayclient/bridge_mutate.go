package relayclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"regexp"
	"sync"
	"time"
)

// Slice G2: mutations over the relay. Design and threat model: docs/V6_RELAY_G2_DESIGN.md.

type routeKind int

const (
	kindJSON   routeKind = iota + 1 // a small JSON body, capped by maxJSONBody
	kindUpload                      // raw file bytes, capped by maxRelayUpload
)

const (
	maxJSONBody    = 1 << 20 // a JSON mutation body
	maxRelayUpload = 8 << 20 // an upload over the relay; direct HTTP still takes up to world.MaxUploadBody
	// maxUploadsInFlight bounds the memory a device can hold in staged uploads (2 x maxRelayUpload).
	maxUploadsInFlight = 2

	jsonBodyTimeout = 15 * time.Second
	// the mux ends a stream whose response HEADERS are not out 30 s after the request (relaymux ResponseTimeout), so
	// the whole upload, app time included, has to fit in that; 25 s leaves the app 5 s
	uploadBodyTimeout = 25 * time.Second

	idemTTL        = 15 * time.Minute
	idemMaxEntries = 256      // per device
	idemMaxBody    = 64 << 10 // largest stored answer; a bigger one is not kept
	idemMaxBytes   = 2 << 20  // stored answer bytes per device
	idemWaitLimit  = 2 * time.Minute
)

// IdempotencyHeader names the retry key every mutation over the relay carries.
const IdempotencyHeader = "Idempotency-Key"

var (
	idemKeyRE = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	// a session id and a review id as the world's deviceRoutes spell them, bounded and never starting with a dot
	idSeg  = `[A-Za-z0-9-]{1,64}`
	revSeg = `[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}`
)

// mutRoutes is the mutation allowlist: method and anchored path, no wildcard, no query. It is a subset of the
// paired-phone routes of world.deviceRoutes (the gate of the app still applies on top).
var mutRoutes = []struct {
	re   *regexp.Regexp
	kind routeKind
}{
	{regexp.MustCompile(`^/messages$`), kindJSON},
	{regexp.MustCompile(`^/sessions$`), kindJSON},
	{regexp.MustCompile(`^/sessions/` + idSeg + `/(message|answer|stop|model|mode|keys|resume|pending/cancel)$`), kindJSON},
	{regexp.MustCompile(`^/reviews/` + revSeg + `/(compose|decision)$`), kindJSON},
	{regexp.MustCompile(`^/push/devices(/remove)?$`), kindJSON},
	{regexp.MustCompile(`^/uploads$`), kindUpload},
}

func mutRoute(method, path string) (routeKind, bool) {
	if method != "POST" || len(path) > 160 {
		return 0, false
	}
	for _, r := range mutRoutes {
		if r.re.MatchString(path) {
			return r.kind, true
		}
	}
	return 0, false
}

// Error codes of G2.
const (
	CodeIdemKey      = "AIAGENT_RELAY_IDEMPOTENCY_KEY"
	CodeIdemConflict = "AIAGENT_RELAY_IDEMPOTENCY_CONFLICT"
	CodeIdemNoReplay = "AIAGENT_RELAY_IDEMPOTENCY_NO_REPLAY"
	CodeTooLarge     = "AIAGENT_RELAY_BODY_TOO_LARGE"
	CodeBodyTimeout  = "AIAGENT_RELAY_BODY_TIMEOUT"
	CodeBusy         = "AIAGENT_RELAY_BUSY"
)

var errBodyTimeout = errors.New("relay: request body timed out")
var errBodyTooLarge = errors.New("relay: request body over the cap")

// readCapped reads r to its end, at most max bytes, within d. A reader that blocks is left to the caller to
// unblock (the stream ends when the handler returns); its goroutine ends with that read.
func readCapped(ctx context.Context, r io.Reader, max int, d time.Duration) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	type out struct {
		b   []byte
		err error
	}
	ch := make(chan out, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(r, int64(max)+1))
		ch <- out{b, err}
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case o := <-ch:
		if o.err != nil {
			return nil, o.err
		}
		if len(o.b) > max {
			return nil, errBodyTooLarge
		}
		return o.b, nil
	case <-t.C:
		return nil, errBodyTimeout
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// idemEntry is one remembered mutation. done is closed when the answer (or the abort) is known.
type idemEntry struct {
	hash   [32]byte
	done   chan struct{}
	at     time.Time // when it was started, then when it finished
	status int
	header map[string]string
	body   []byte
	kept   bool // false: the answer was too large to keep
	gone   bool // aborted: the waiter must start over
}

type idemKey struct{ dev, route, key string }

// idemStore remembers (device, route, key, body hash) for idemTTL with the stored answer. Bounded per device.
type idemStore struct {
	mu    sync.Mutex
	m     map[idemKey]*idemEntry
	count map[string]int // entries per device
	bytes map[string]int // stored answer bytes per device
}

func (s *idemStore) init() {
	if s.m == nil {
		s.m = map[idemKey]*idemEntry{}
		s.count = map[string]int{}
		s.bytes = map[string]int{}
	}
}

func (s *idemStore) size(dev string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count[dev]
}

func (s *idemStore) removeLocked(k idemKey, e *idemEntry) {
	delete(s.m, k)
	s.count[k.dev]--
	s.bytes[k.dev] -= len(e.body)
}

// pruneLocked drops expired entries of dev, then the oldest finished ones until there is room for one more.
func (s *idemStore) pruneLocked(dev string, now time.Time) bool {
	for k, e := range s.m {
		if k.dev == dev && e.finished() && now.Sub(e.at) > idemTTL {
			s.removeLocked(k, e)
		}
	}
	for s.count[dev] >= idemMaxEntries || s.bytes[dev] > idemMaxBytes {
		var ok idemKey
		var oe *idemEntry
		for k, e := range s.m {
			if k.dev == dev && e.finished() && (oe == nil || e.at.Before(oe.at)) {
				ok, oe = k, e
			}
		}
		if oe == nil {
			return false // everything left is still running
		}
		s.removeLocked(ok, oe)
	}
	return true
}

func (e *idemEntry) finished() bool {
	select {
	case <-e.done:
		return true
	default:
		return false
	}
}

type idemOutcome int

const (
	idemRun      idemOutcome = iota // the caller owns the entry and must finish or abort it
	idemReplay                      // the stored answer is in the entry
	idemConflict                    // same key, another body
	idemNoReplay                    // same key and body, but the answer was too large to keep
	idemFull                        // every slot of the device is running
)

// begin claims the key or finds the earlier claim. For a claim still running it waits for the answer.
func (s *idemStore) begin(ctx context.Context, dev, route, key string, hash [32]byte, now func() time.Time) (*idemEntry, idemOutcome) {
	k := idemKey{dev, route, key}
	for {
		s.mu.Lock()
		s.init()
		t := now()
		e := s.m[k]
		if e != nil && e.finished() && t.Sub(e.at) > idemTTL {
			s.removeLocked(k, e)
			e = nil
		}
		if e == nil {
			if !s.pruneLocked(dev, t) {
				s.mu.Unlock()
				return nil, idemFull
			}
			e = &idemEntry{hash: hash, done: make(chan struct{}), at: t}
			s.m[k] = e
			s.count[dev]++
			s.mu.Unlock()
			return e, idemRun
		}
		s.mu.Unlock()
		if e.hash != hash {
			return nil, idemConflict
		}
		select {
		case <-e.done:
		case <-ctx.Done():
			return nil, idemFull
		case <-time.After(idemWaitLimit):
			return nil, idemFull
		}
		if e.gone {
			continue // the first try was aborted before it ran: take the key over
		}
		if !e.kept {
			return e, idemNoReplay
		}
		return e, idemReplay
	}
}

// finish stores the answer; keep=false stores only that it ran. A refused answer (aborted) is dropped.
func (s *idemStore) finish(dev, route, key string, e *idemEntry, status int, header map[string]string, body []byte, keep bool, now time.Time) {
	k := idemKey{dev, route, key}
	s.mu.Lock()
	defer s.mu.Unlock()
	e.status, e.header, e.at, e.kept = status, header, now, keep
	if keep {
		e.body = body
		if s.m[k] == e { // not dropped meanwhile
			s.bytes[dev] += len(body)
		}
	}
	close(e.done)
}

// abort forgets a claim that never ran the handler (refused, canceled, revoked); a waiter starts over.
func (s *idemStore) abort(dev, route, key string, e *idemEntry) {
	k := idemKey{dev, route, key}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m[k] == e {
		s.removeLocked(k, e)
	}
	e.gone = true
	close(e.done)
}

// dropDevice forgets everything of a revoked device.
func (s *idemStore) dropDevice(dev string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	for k, e := range s.m {
		if k.dev == dev && e.finished() { // a running one ends by itself: its context ends with the session
			s.removeLocked(k, e)
		}
	}
}

// notExecuted lists the answers that mean the handler did not act, so a retry must run: refusals by the
// gate and the rate limiter. Anything else may mean the action ran, and is replayed.
func notExecuted(status int) bool { return status == 401 || status == 403 || status == 429 }

func bodyHash(parts ...[]byte) [32]byte {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
		h.Write([]byte{0})
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// mutate runs one mutation: token binding, key, body under its cap, idempotency, binding again, the app.
// Nothing reaches the app unless every step passed, and the answer of a run is stored under the key.
func (b *Bridge) mutate(ctx context.Context, dev string, w wireRequest, kind routeKind, body io.Reader) Result {
	h, tok, ok := pickHeaders(w.Headers)
	if !ok {
		return errResult(400, CodeBadRequest, "bad request")
	}
	if be := CheckTokenBinding(b.Store, dev, tok); be != nil {
		b.logf("device %.8s: request refused (token binding)", dev)
		return errResult(be.Status, be.Code, "token does not belong to this device")
	}
	key := h.Get(IdempotencyHeader)
	if !idemKeyRE.MatchString(key) {
		return errResult(400, CodeIdemKey, "an Idempotency-Key header (8 to 64 of A-Z a-z 0-9 _ -) is required")
	}
	h.Del(IdempotencyHeader)
	hint := h.Get("X-Upload-Hint")
	if kind != kindUpload {
		hint = ""
		h.Del("X-Upload-Hint")
	} else if hint != "" && hint != "md" && hint != "txt" {
		return errResult(400, CodeBadRequest, "bad upload hint")
	}
	maxBody, wait, ctype := maxJSONBody, jsonBodyTimeout, "application/json"
	if kind == kindUpload {
		maxBody, wait, ctype = maxRelayUpload, uploadBodyTimeout, "application/octet-stream"
		b.setup()
		select {
		case b.upSem <- struct{}{}:
			defer func() { <-b.upSem }()
		default:
			return errResult(429, CodeBusy, "too many uploads at once, try again")
		}
	}
	if b.BodyTimeout > 0 {
		wait = b.BodyTimeout
	}
	data, err := readCapped(ctx, body, maxBody, wait)
	switch {
	case errors.Is(err, errBodyTooLarge):
		return errResult(413, CodeTooLarge, "request body too large for the relay")
	case errors.Is(err, errBodyTimeout):
		return errResult(408, CodeBodyTimeout, "request body too slow")
	case err != nil:
		return errResult(400, CodeBadRequest, "request body not received")
	}
	st := b.idem()
	e, out := st.begin(ctx, dev, w.Path, key, bodyHash([]byte(hint), data), b.now)
	switch out {
	case idemConflict:
		return errResult(409, CodeIdemConflict, "this Idempotency-Key was used with a different request")
	case idemNoReplay:
		return errResult(409, CodeIdemNoReplay, "this request already ran; its answer was too large to keep")
	case idemFull:
		return errResult(429, CodeBusy, "too many requests in flight, try again")
	case idemReplay:
		hd := map[string]string{"idempotent-replay": "true"}
		for k, v := range e.header {
			hd[k] = v
		}
		return Result{Status: e.status, Header: hd, Body: io.NopCloser(bytes.NewReader(e.body))}
	}
	// this call owns the key. The device may have been revoked, or the session may have ended, while the body
	// was coming or a duplicate was waiting: look again right before the app runs.
	if be := CheckTokenBinding(b.Store, dev, tok); be != nil || ctx.Err() != nil {
		st.abort(dev, w.Path, key, e)
		if be != nil {
			return errResult(be.Status, be.Code, "token does not belong to this device")
		}
		return errResult(400, CodeBadRequest, "request canceled")
	}
	h.Set(ViaRelayHeader, "1")
	h.Set("Content-Type", ctype)
	resp, err := b.App(ctx, Request{Method: "POST", Path: "/aiagent/api" + w.Path, Header: h, Body: data})
	if err != nil {
		b.logf("device %.8s: app error", dev)
		if ctx.Err() != nil { // never started or abandoned before it did anything
			st.abort(dev, w.Path, key, e)
			return errResult(400, CodeBadRequest, "request canceled")
		}
		// the app may have acted before it failed: remember the failure rather than let a retry act twice
		res := errResult(502, CodeInternal, "app error")
		st.finish(dev, w.Path, key, e, res.Status, res.Header, []byte(`{"code":"`+CodeInternal+`","message":"app error"}`), true, b.now())
		return res
	}
	hd := passHeaders(resp.Header)
	var first []byte
	if resp.Body != nil {
		first, _ = io.ReadAll(io.LimitReader(resp.Body, idemMaxBody+1))
	}
	var rest io.ReadCloser = io.NopCloser(bytes.NewReader(first))
	keep := len(first) <= idemMaxBody
	if !keep && resp.Body != nil {
		rest = &joinedBody{io.MultiReader(bytes.NewReader(first), resp.Body), resp.Body}
	} else if resp.Body != nil {
		resp.Body.Close()
	}
	if notExecuted(resp.Status) {
		st.abort(dev, w.Path, key, e)
	} else {
		st.finish(dev, w.Path, key, e, resp.Status, hd, first, keep, b.now())
	}
	return Result{Status: resp.Status, Header: hd, Body: rest}
}

type joinedBody struct {
	io.Reader
	c io.Closer
}

func (j *joinedBody) Close() error { return j.c.Close() }
