package web

import (
	"strings"
	"testing"
)

// Each message sent shows what became of it (owner, 2026-12-09): a chip for
// queued (with its place), sending, delivered, started and failed; a queue bar
// that lists the queued ones to edit or cancel; send again on failed. The
// "sent" live event brings the list up to date, and every text the user or
// the server wrote goes in as a text node.
func TestChatShowsEachSentMessagesStatus(t *testing.T) {
	app := readWebFile(t, "app.js")

	if !strings.Contains(app, "'session', 'sent',") || !strings.Contains(jsFunc(t, app, "onEvent"), "name === 'sent'") {
		t.Error("the page must listen for the sent event and reload the list")
	}
	chip := jsFunc(t, app, "sentChip")
	for _, st := range []string{"queued:", "sending:", "delivered:", "started:", "failed:", "m.position"} {
		if !strings.Contains(chip, st) {
			t.Errorf("sentChip does not handle %s", st)
		}
	}
	item := jsFunc(t, app, "queueItem")
	if !strings.Contains(item, "m.canEdit") || !strings.Contains(item, "m.canCancel") || !strings.Contains(item, "'/edit'") {
		t.Error("the queue list must offer edit and cancel only where the server allows them")
	}
	if !strings.Contains(jsFunc(t, app, "drawOutgoing"), "resendSent(") {
		t.Error("a failed message must offer send again")
	}
	if !strings.Contains(jsFunc(t, app, "drawQueueBar"), "tr('คิว ')") {
		t.Error("the queue bar must say how many are queued")
	}
	for _, fn := range []string{"sentChip", "drawOutgoing", "drawQueueBar", "queueItem", "loadSent", "cancelSent", "resendSent"} {
		if body := jsFunc(t, app, fn); strings.Contains(body, "innerHTML") || strings.Contains(body, "mdBody(") {
			t.Errorf("%s must put text in as text nodes", fn)
		}
	}
	if !strings.Contains(jsFunc(t, app, "sendChat"), "mine.messageId") {
		t.Error("sendChat must hand a sent message over to its status chip")
	}
}
