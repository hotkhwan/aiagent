package relaymux

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// R7-M1: a canceled stream frees its map entry at once, but its handler may
// still be running. The open-stream limit must count running handlers, or a
// peer doing OPEN+CANCEL in a loop runs unbounded work.
func TestR7CanceledStreamHandlerStillCountsAgainstLimit(t *testing.T) {
	release := make(chan struct{})
	var started atomic.Int32
	h := func(ctx context.Context, s *Stream) {
		started.Add(1)
		<-release // ignores ctx on purpose: an app that keeps working after cancel
	}
	_, rp := startServer(t, Options{Limits: Limits{MaxStreams: 2}, Handler: h})
	t.Cleanup(func() { close(release) }) // runs before closeAndWait

	rp.send(hdrF(1, true, `{}`))
	rp.send(hdrF(3, true, `{}`))
	waitFor(t, "two handlers", func() bool { return started.Load() == 2 })
	rp.send(cancelF(1))
	rp.send(cancelF(3))
	time.Sleep(50 * time.Millisecond) // let the reader process both CANCELs

	rp.send(hdrF(5, true, `{}`))
	rp.expectError(5, CodeLimit)
	if n := started.Load(); n != 2 {
		t.Fatalf("a third handler started while two were still running: %d", n)
	}
}

// Once the handlers return, their slots come back.
func TestR7SlotFreedWhenHandlerReturns(t *testing.T) {
	release := make(chan struct{})
	var started atomic.Int32
	h := func(ctx context.Context, s *Stream) {
		started.Add(1)
		<-release
	}
	_, rp := startServer(t, Options{Limits: Limits{MaxStreams: 1}, Handler: h})
	rp.send(hdrF(1, true, `{}`))
	waitFor(t, "handler", func() bool { return started.Load() == 1 })
	rp.send(cancelF(1))
	close(release)
	id := uint32(1)
	waitFor(t, "slot back", func() bool {
		id += 2
		rp.send(hdrF(id, true, `{}`))
		time.Sleep(10 * time.Millisecond)
		return started.Load() >= 2
	})
}
