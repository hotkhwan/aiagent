// internal/world/askrelay.go
//
// A question asked by a background session (Claude Code's daemon job,
// kind=bg). The daemon draws the session's screen in its own pty, which no
// tmux pane shows, so the screen reader in the collector never saw the
// AskUserQuestion dialog: the agent view said "blocked", the web "รอคุณตอบ",
// and nothing could be picked (owner, 2026-11-28).
//
// Reading: the relay pane (`claude attach <id>` in aiagent-<id>, relay.go) is
// read like an agcmd pane when it is up; otherwise the dialog is the pending
// AskUserQuestion tool call in the transcript (askPrompt), shown only while the
// agent view says the job is blocked. A blocked job with neither gets its relay
// opened just to read the screen (relayLook): the CLI writes that tool call
// only once it is answered.
//
// Answering: the relay pane is opened if it is not up, and the keys go to it
// only once its screen shows the dialog; the ask driver then checks every key
// against the screen as for an agcmd pane.
package world

import (
	"context"
	"os"
	"strings"
	"time"
)

// relayPrompt fills in the question of a blocked background session, and a
// menu (readMenu) shown on its relay pane whatever the agent view says: a
// slash-command menu opened by someone attached to aiagent-<id> leaves the job
// "working" or "idle". A menu opened in the job's own terminal (`claude
// attach` in a window this service does not own) is drawn on no pane it can
// read, so it is not seen; no relay is started just to look for one.
func (c *Collector) relayPrompt(ctx context.Context, ss *Session, listed map[string]time.Time) {
	if ss.Prompt != nil || ss.MessageVia != "relay" || ss.RuntimeType != "claudeCode" {
		return
	}
	name := relayName(ss.jobShort())
	blocked := ss.AgentState == "blocked"
	if _, up := listed[name]; !blocked && !up {
		return
	}
	var qs []AskQuestion
	if tp := c.sessionTranscript(ss); blocked && tp != "" {
		if fi, err := os.Stat(tp); err == nil {
			qs = pendingAsk(readTail(tp, fi.Size(), askTailBytes))
		}
	}
	if blocked && len(qs) == 0 {
		c.relayLook(ctx, ss, name)
	}
	if _, err := c.tmux(ctx, "has-session", "-t", "="+name); err == nil {
		if dead, _ := c.relayDead(ctx, name); !dead {
			screen, _ := c.tmux(ctx, "capture-pane", "-e", "-p", "-t", "="+name+":")
			if onDialog(sgrRE.ReplaceAllString(screen, "")) {
				if p := readPrompt(screen); p != nil {
					if p.Ask != nil {
						p.Ask.withQuestions(qs)
						if blocked {
							p.Ask.withJobQuestions(c.jobAskQuestions(ss))
						}
					}
					ss.Prompt = p
					if !blocked && !p.ReadOnly {
						ss.Status = StatusNeedsInput
					}
					return
				}
			}
		}
	}
	if blocked {
		ss.Prompt = askPrompt(qs)
	}
}

func (c *Collector) sessionTranscript(ss *Session) string {
	if ss.sourcePath != "" {
		return ss.sourcePath
	}
	return c.claudeTranscript(ss.home, ss.SessionID)
}

// openRelay starts the relay pane: the same attach client relaySend opens, which
// never owns the session.
func (c *Collector) openRelay(ctx context.Context, ss *Session, name, dir string) error {
	pane := "=" + name + ":"
	argv := []string{"new-session", "-d", "-s", name, "-x", "220", "-y", "50"}
	if dir != "" {
		argv = append(argv, "-c", dir)
		c.trustFolder(dir)
	}
	argv = append(argv, c.ClaudeBin(), "attach", ss.jobShort())
	if _, err := c.tmux(ctx, argv...); err != nil {
		return err
	}
	_, _ = c.tmux(ctx, "set-option", "-w", "-t", pane, "remain-on-exit", "on")
	_, _ = c.tmux(ctx, "set-option", "-w", "-t", pane, "window-size", "manual")
	_, _ = c.tmux(ctx, "resize-window", "-t", pane, "-x", "220", "-y", "50")
	return nil
}

// relayLookBackoff is how long the snapshot leaves a job alone after opening
// its relay to look: the web and the phone poll every few seconds, and each
// look starts a `claude attach`.
const relayLookBackoff = 30 * time.Second

// relayLook opens the relay of a blocked background job whose question nothing
// else shows, so the reader in relayPrompt can read the dialog off its screen.
// Claude Code 2.1.325 writes the AskUserQuestion tool_use to the transcript
// only once it is answered (measured 2026-11-28): while the dialog is open it
// is drawn only on the daemon's pty and on attached clients.
//
// It only reads: no key is sent. The pane is kept, so the next snapshot reads
// it without a new attach and an answer reuses it. It does nothing while a send
// or an answer holds the relay, for a session a terminal or VS Code holds, or
// within relayLookBackoff of its last look.
func (c *Collector) relayLook(ctx context.Context, ss *Session, name string) {
	if _, err := c.tmux(ctx, "has-session", "-t", "="+name); err == nil {
		if dead, _ := c.relayDead(ctx, name); !dead {
			return // up already: relayPrompt reads it
		}
	}
	key := ss.jobShort()
	now := c.now()
	if at, ok := c.relayLooked[key]; ok && now.Sub(at) < relayLookBackoff {
		return
	}
	unlock, ok := c.tryLockSend("relay:" + name)
	if !ok {
		return
	}
	defer unlock()
	if c.relayLooked == nil {
		c.relayLooked = map[string]time.Time{}
	}
	c.relayLooked[key] = now
	if c.heldElsewhere(ctx, ss, name) {
		return
	}
	dir := c.resumeDir(ss)
	if dead, _ := c.relayDead(ctx, name); dead {
		_, _ = c.tmux(ctx, "kill-session", "-t", "="+name)
	}
	if c.openRelay(ctx, ss, name, dir) != nil {
		return
	}
	// a moment for the attach client to draw the screen
	for i := 0; i < 5; i++ {
		if dead, _ := c.relayDead(ctx, name); dead {
			return
		}
		screen, _ := c.tmux(ctx, "capture-pane", "-p", "-t", "="+name+":")
		if strings.Contains(screen, trustDialog) || strings.Contains(screen, agentViewBox) {
			// never in the conversation: its dialog is not the job's question
			_, _ = c.tmux(ctx, "kill-session", "-t", "="+name)
			return
		}
		if onDialog(screen) {
			return
		}
		c.sleep(300 * time.Millisecond)
	}
}

// relayForAnswer brings up the relay pane of a background session and waits
// until it shows a question. It returns the pane target; the caller holds the
// relay's send lock.
func (c *Collector) relayForAnswer(ctx context.Context, ss *Session, name string) (string, error) {
	pane := "=" + name + ":"
	if c.heldElsewhere(ctx, ss, name) {
		return "", &APIError{409, "AIAGENT_RELAY_HELD", "session นี้เปิดอยู่ใน Claude Code ที่เทอร์มินัลหรือ VS Code อยู่แล้ว ให้ตอบคำถามจากที่นั่น"}
	}
	dir := c.resumeDir(ss)
	if dead, _ := c.relayDead(ctx, name); dead {
		_, _ = c.tmux(ctx, "kill-session", "-t", "="+name)
	}
	if c.relayOnTrust(ctx, name) {
		c.trustFolder(dir)
		_, _ = c.tmux(ctx, "kill-session", "-t", "="+name)
	}
	if _, err := c.tmux(ctx, "has-session", "-t", "="+name); err != nil {
		if err := c.openRelay(ctx, ss, name, dir); err != nil {
			return "", &APIError{502, "AIAGENT_RELAY_FAILED", "เปิด relay ไม่สำเร็จ: " + err.Error()}
		}
	}
	for i := 0; i < 40; i++ {
		if dead, why := c.relayDead(ctx, name); dead {
			if why == "" {
				why = "จบการทำงานโดยไม่บอกเหตุผล"
			}
			return "", &APIError{502, "AIAGENT_RELAY_FAILED", "CLI ของ agent ไม่ยอมให้ต่อ: " + why}
		}
		screen, _ := c.tmux(ctx, "capture-pane", "-e", "-p", "-t", pane)
		plain := sgrRE.ReplaceAllString(screen, "")
		switch {
		case strings.Contains(plain, trustDialog):
			// its own Enter to confirm would pass for the question
			return "", ErrConflict(trustReason(dir))
		case strings.Contains(plain, agentViewBox):
			return "", ErrConflict("relay อยู่ที่หน้ารายการ agent ไม่ใช่ในบทสนทนา ให้ลองตอบใหม่อีกครั้ง")
		case onDialog(plain):
			return pane, nil
		}
		c.sleep(400 * time.Millisecond)
	}
	return "", ErrConflict("agent ไม่ได้แสดงคำถามแล้ว")
}
