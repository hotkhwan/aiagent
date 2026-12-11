package relayclient

import (
	"testing"
	"time"
)

// Round 5 review (docs/review-results/R5_FINDINGS.md), permanent tests.

// gateHandler holds the worker inside ServeGen until released, so the test
// decides the order of ServeGen and ClosedGen without sleeping.
type gateHandler struct {
	*NoiseHandler
	entered chan struct{}
	release chan struct{}
}

func (g *gateHandler) ServeGen(id, gen uint32, p []byte) ([]byte, error) {
	close(g.entered)
	<-g.release
	return g.NoiseHandler.ServeGen(id, gen, p)
}

func (h *NoiseHandler) connCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.conns)
}

// ---- R5-1: ServeGen after ClosedGen must not re-create a session ----

func TestServeGenAfterClosedGenCreatesNoSession(t *testing.T) {
	r := newHandlerRig(t)
	_, m1, err := r.dev.StartReconnect()
	if err != nil {
		t.Fatal(err)
	}
	r.h.ClosedGen(7, 1)
	if out, err := r.h.ServeGen(7, 1, m1); err == nil || len(out) != 0 {
		t.Fatalf("ServeGen(7,1) after ClosedGen(7,1) answered %d bytes, err=%v", len(out), err)
	}
	if n := r.h.connCount(); n != 0 {
		t.Fatalf("leaked %d Noise session(s) for a closed connection", n)
	}
	// the refused message 1 was not spent: another generation still works
	if _, err := r.h.ServeGen(7, 2, m1); err != nil {
		t.Fatalf("a different generation of the same id was refused: %v", err)
	}
}

func TestServeGenRacingClosedGenThroughClient(t *testing.T) {
	r := newHandlerRig(t)
	g := &gateHandler{NoiseHandler: r.h, entered: make(chan struct{}), release: make(chan struct{})}
	s := newR4Session(t, g)
	s.control([]byte(`{"op":"open","conn":7,"gen":1}`))
	_, m1, err := r.dev.StartReconnect()
	if err != nil {
		t.Fatal(err)
	}
	s.dispatch(7, m1)
	select {
	case <-g.entered: // the worker is inside ServeGen, the handshake has not started
	case <-time.After(5 * time.Second):
		t.Fatal("worker never reached ServeGen")
	}
	s.control([]byte(`{"op":"closed","conn":7,"gen":1}`)) // ClosedGen(7,1) runs first
	close(g.release)
	s.cancel()
	s.wg.Wait()
	if n := r.h.connCount(); n != 0 {
		t.Fatalf("leaked %d Noise session(s) after the connection was closed", n)
	}
}

func TestIDOnlyClosedAlsoRefusesItsGenerations(t *testing.T) {
	r := newHandlerRig(t)
	_, m1, _ := r.dev.StartReconnect()
	if _, err := r.h.ServeGen(7, 1, m1); err != nil {
		t.Fatal(err)
	}
	r.h.Closed(7)
	_, m2, _ := r.dev.StartReconnect()
	if _, err := r.h.ServeGen(7, 1, m2); err == nil {
		t.Fatal("generation 1 of id 7 was served again after Closed(7)")
	}
	if n := r.h.connCount(); n != 0 {
		t.Fatalf("%d session(s) left", n)
	}
}

func TestClosedPairMemoryIsBoundedAndEvictsOldestFirst(t *testing.T) {
	h := &NoiseHandler{}
	total := uint32(maxClosedGens + 500)
	for g := uint32(1); g <= total; g++ {
		h.ClosedGen(7, g)
	}
	h.mu.Lock()
	n, ring := len(h.closedGen), len(h.closedRing)
	_, oldest := h.closedGen[connRef{7, 1}]
	_, newest := h.closedGen[connRef{7, total}]
	_, firstKept := h.closedGen[connRef{7, total - maxClosedGens + 1}]
	h.mu.Unlock()
	if n > maxClosedGens || ring > maxClosedGens {
		t.Fatalf("closed memory grew to %d entries (ring %d), cap %d", n, ring, maxClosedGens)
	}
	if oldest {
		t.Error("the oldest closed pair was not evicted")
	}
	if !newest || !firstKept {
		t.Errorf("recent pairs lost: newest=%v firstKept=%v", newest, firstKept)
	}
	// the same pair closed twice must not take two slots
	h.ClosedGen(7, total)
	h.mu.Lock()
	n = len(h.closedGen)
	h.mu.Unlock()
	if n != maxClosedGens {
		t.Errorf("closing a known pair again changed the size to %d", n)
	}
}

// Only eviction reopens a pair. Generations are issued once by the relay (a
// counter, 0 never) and a Worker connection lives far shorter than 2^32
// connections, so a pair that is evicted is never legitimately reused, and an
// evicted pair that is replayed is just a handshake again (replay memory and the
// device allowlist still apply).
func TestEvictedPairIsTheOnlyWayToReopen(t *testing.T) {
	r := newHandlerRig(t)
	r.h.ClosedGen(9, 1)
	_, m1, _ := r.dev.StartReconnect()
	if _, err := r.h.ServeGen(9, 1, m1); err == nil {
		t.Fatal("closed pair served before eviction")
	}
	for g := uint32(2); g < 2+maxClosedGens; g++ {
		r.h.ClosedGen(9, g)
	}
	_, m2, _ := r.dev.StartReconnect()
	if _, err := r.h.ServeGen(9, 1, m2); err != nil {
		t.Fatalf("evicted pair (9,1) still refused: %v", err)
	}
}

// Generation 0 is the id-only legacy path where an id IS reused, so it must
// never be remembered as closed (see V6_RELAY_T1_NOTES.md, R5-1).
func TestLegacyIDReuseAfterClosedStillServes(t *testing.T) {
	r := newHandlerRig(t)
	r.open(t, 5)
	r.h.Closed(5)
	r.h.ClosedGen(5, 0)
	r.open(t, 5)
	if n := r.h.connCount(); n != 1 {
		t.Fatalf("expected the reused id to hold 1 session, have %d", n)
	}
}
