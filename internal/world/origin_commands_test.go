package world

import (
	"context"
	"strings"
	"testing"
)

// countsEnv is outboxEnv that waits for the background counter write before
// the temp directory is removed.
func countsEnv(t *testing.T) *env {
	t.Helper()
	e := outboxEnv(t)
	t.Cleanup(func() { e.col.originCounter().wait() })
	return e
}

// A person's message sent straight to a session counts as human, once, and the
// session's JSON carries the count.
func TestHumanMessageCountsAndShowsOnSnapshot(t *testing.T) {
	e := countsEnv(t)
	tok, _ := e.store.Enable("test")
	code, m, _ := e.do(t, "POST", "/aiagent/api/sessions/"+outboxSession+"/message", tok, `{"message":"ทำต่อเลย"}`)
	if code != 200 {
		t.Fatalf("send: %d %v", code, m)
	}
	if h, p := e.col.originCounter().Get(outboxSession); h != 1 || p != 0 {
		t.Fatalf("after one human send human %d pm %d; want 1 0", h, p)
	}

	_, _, body := e.do(t, "GET", apiPrefix+"/snapshot", tok, "")
	if !strings.Contains(body, `"commands":{"human":1,"pm":0}`) {
		t.Fatalf("snapshot does not carry the commands counts: %s", body)
	}
}

// A session nobody has messaged has no commands field at all.
func TestSessionWithoutCommandsOmitsTheField(t *testing.T) {
	e := countsEnv(t)
	tok, _ := e.store.Enable("test")
	_, _, body := e.do(t, "GET", apiPrefix+"/snapshot", tok, "")
	if strings.Contains(body, `"commands"`) {
		t.Fatalf("an unmessaged session shows commands: %s", body)
	}
}

// The PM's relay counts as pm, and a refused relay counts nothing.
func TestPMDeliveryCountsAsPMOnlyWhenSent(t *testing.T) {
	e := countsEnv(t)
	ctx := context.Background()
	if err := e.svc.deliverPM(ctx, outboxSession, "ทำ task ต่อ"); err != nil {
		t.Fatalf("deliverPM: %v", err)
	}
	if h, p := e.col.originCounter().Get(outboxSession); h != 0 || p != 1 {
		t.Fatalf("after one PM delivery human %d pm %d; want 0 1", h, p)
	}

	e.runner.paneDead = true
	if err := e.svc.deliverPM(ctx, outboxSession, "refused"); err == nil {
		t.Fatal("a dead pane must refuse the PM delivery")
	}
	if _, p := e.col.originCounter().Get(outboxSession); p != 1 {
		t.Fatalf("a refused PM delivery was counted: pm %d; want 1", p)
	}
}

// A human message held in the outbox counts when it is typed, not when queued.
func TestQueuedHumanMessageCountsWhenTyped(t *testing.T) {
	e := countsEnv(t)
	if _, err := e.svc.enqueue(outboxSession, "ข้อความรอ", "", originHuman, e.now); err != nil {
		t.Fatal(err)
	}
	if h, _ := e.col.originCounter().Get(outboxSession); h != 0 {
		t.Fatalf("a queued message counted before it was typed: human %d", h)
	}
	if sent := e.svc.FlushOutbox(context.Background(), e.now); sent != 1 {
		t.Fatalf("flush sent %d, want 1", sent)
	}
	if h, _ := e.col.originCounter().Get(outboxSession); h != 1 {
		t.Fatalf("after the flush human %d; want 1", h)
	}
}
