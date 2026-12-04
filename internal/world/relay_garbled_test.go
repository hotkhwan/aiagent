package world

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// attachmentsMessage is what the app sends with nine pictures: a Thai line and
// one "รูปแนบ N: <path>" line per upload (aiagentMobile lib/core/attachments.dart),
// about 900 characters.
func attachmentsMessage(n int) string {
	lines := []string{"แก้ฉากนี้ตามรูปที่แนบ ล้อเล็กกับล้อใหญ่ต้องต่างกันชัดเจน"}
	for i := 0; i < n; i++ {
		lines = append(lines, fmt.Sprintf("รูปแนบ %d: /Users/dev/.local/state/aiagent/uploads/20261204-064840-0529e37d215ab6f%d.png", i+1, i))
	}
	return strings.Join(lines, "\n")
}

// Owner, 2026-12-04 (Global PM): a Thai message with nine pictures reached the
// agent as "15ab6f9.png", then "ng", then "g" — the tail of its last path —
// while the send answered ok. The relay typed the text with send-keys -l;
// Claude Code takes a burst of more than 800 typed characters for a paste and
// keeps only what came after the first read. The message must arrive whole,
// once, and Thai intact.
func TestARelayedMessageWithManyAttachmentsArrivesWhole(t *testing.T) {
	for _, n := range []int{0, 2, 9, 30} {
		t.Run(fmt.Sprintf("%d attachments", n), func(t *testing.T) {
			e := outboxEnv(t)
			e.runner.claudeInput = true
			msg := attachmentsMessage(n)
			if _, err := e.col.SendToSession(context.Background(), outboxSession, msg); err != nil {
				t.Fatalf("send: %v", err)
			}
			if got := e.runner.submitted; len(got) != 1 || got[0] != msg {
				t.Fatalf("the agent received %q, want the whole message (%d characters) once", got, len([]rune(msg)))
			}
		})
	}
}

// The box is read before Enter: text that is not what was sent is never
// submitted, it is cleared, and the sender is told — not "ok".
func TestSubmitClearsAndReportsABoxThatDoesNotHoldTheMessage(t *testing.T) {
	msg := attachmentsMessage(9)
	f := &fakeBox{keepTail: 12}
	err := f.typer().Submit(msg)
	var ns *ErrNotSubmitted
	if !errors.As(err, &ns) || !ns.Cleared {
		t.Fatalf("err = %v, want ErrNotSubmitted that says the box was cleared", err)
	}
	if len(f.sent) != 0 || f.enters != 0 {
		t.Fatalf("a cut message was submitted: sent %q, %d Enters", f.sent, f.enters)
	}
	if f.box != "" {
		t.Fatalf("the cut text was left in the box: %q", f.box)
	}
}

// A long message pasted in one piece shows as Claude Code's chip and is sent.
func TestSubmitSendsAMessageFoldedIntoAPasteChip(t *testing.T) {
	msg := attachmentsMessage(9)
	f := &fakeBox{chip: true}
	if err := f.typer().Submit(msg); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 || f.sent[0] != msg {
		t.Fatalf("sent %q, want the message once", f.sent)
	}
}

// A bare image path is pasted as "[Image #N]": that is the message, not a cut.
func TestSubmitSendsABareImagePathShownAsAnImageChip(t *testing.T) {
	const msg = "/Users/dev/.local/state/aiagent/uploads/20261204-064840-0529e37d215ab6f9.png"
	f := &fakeBox{image: true}
	if err := f.typer().Submit(msg); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 1 || f.sent[0] != msg {
		t.Fatalf("sent %q, want the message once", f.sent)
	}
}
