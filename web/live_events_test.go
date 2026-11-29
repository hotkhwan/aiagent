package web

import (
	"strings"
	"testing"
)

// The page polled /snapshot and friends every few seconds and redrew
// everything, and the place the owner was reading jumped (owner, 2026-11-29).
// It now follows GET /api/events: read with fetch() so the token header goes
// with it (EventSource cannot send one), refetching only what an event names,
// falling back to the poll while the stream is down.
func TestPageFollowsTheLiveStream(t *testing.T) {
	app := readWebFile(t, "app.js")
	run := jsFunc(t, app, "runEvents")
	if !strings.Contains(run, "fetch('/aiagent/api/events'") || !strings.Contains(run, "headers: authHeaders()") {
		t.Errorf("runEvents must fetch /aiagent/api/events with authHeaders() (the X-Aiagent-Token header, and X-Aiagent-As)")
	}
	if !strings.Contains(run, "getReader()") || !strings.Contains(run, "TextDecoder") {
		t.Errorf("runEvents must read the stream with a ReadableStream reader")
	}
	if strings.Contains(app, "new EventSource") {
		t.Errorf("EventSource cannot send the token header; use fetch()")
	}
	if !strings.Contains(run, "Math.pow(2, ev.fails)") || !strings.Contains(run, "setTimeout(poll, pollMs)") {
		t.Errorf("a dropped stream must reconnect with backoff and put the normal poll back")
	}
	if !strings.Contains(authHeadersFn(t, app), "'X-Aiagent-Token'") {
		t.Errorf("authHeaders must carry X-Aiagent-Token")
	}

	on := jsFunc(t, app, "onEvent")
	for _, want := range []string{"'hello'", "'snapshot'", "'reviews'", "'session'", "updateChat()"} {
		if !strings.Contains(on, want) {
			t.Errorf("onEvent must handle %s", want)
		}
	}
	if !strings.Contains(on, "st.sel.id === d.id") {
		t.Errorf("a session event refetches only the open chat it names")
	}

	poll := jsFunc(t, app, "poll")
	if !strings.Contains(poll, "ensureEvents()") || !strings.Contains(poll, "streamUp() && !board ? safetyMs : pollMs") {
		t.Errorf("poll must open the stream and slow to the safety poll while it is up")
	}
	if !strings.Contains(app, "const safetyMs = 60000") {
		t.Errorf("the safety poll is 60 s")
	}
	// viewing a room as admin is a different stream
	if !strings.Contains(jsFunc(t, app, "ensureEvents"), "st.ev.as === st.as") {
		t.Errorf("ensureEvents must reconnect when st.as changes")
	}
	if !strings.Contains(jsFunc(t, app, "showLogin"), "stopEvents()") {
		t.Errorf("signing out must close the stream")
	}
}

// A refresh keeps the reader's place: the list keeps unchanged nodes, the
// inspector keeps its chat, and the chat appends instead of rebuilding.
func TestRefreshKeepsTheReadersPlace(t *testing.T) {
	app := readWebFile(t, "app.js")
	if !strings.Contains(jsFunc(t, app, "renderList"), "patch(box,") {
		t.Errorf("renderList must patch the list, not rebuild it")
	}
	if !strings.Contains(jsFunc(t, app, "patch"), "box.scrollTop = top") {
		t.Errorf("patch must keep the box's scroll")
	}
	insp := jsFunc(t, app, "renderInspector")
	if !strings.Contains(insp, "replaceWith(keepLog)") || !strings.Contains(insp, "updateChat(!keepLog)") {
		t.Errorf("a redrawn panel of the same session must keep its chat log and not jump to the foot")
	}
	chat := jsFunc(t, app, "updateChat")
	if strings.Contains(chat, "msgs.map(") || !strings.Contains(chat, "drawMessages(log, msgs)") || !strings.Contains(chat, "!log.querySelector('.msg')") {
		t.Errorf("updateChat must not rebuild the whole log")
	}
	if !strings.Contains(chat, "if (force || nearBottom) log.scrollTop = log.scrollHeight") {
		t.Errorf("the chat follows new messages only for a reader at the bottom")
	}
	draw := jsFunc(t, app, "drawMessages")
	if !strings.Contains(draw, "log.append(msgNode(m))") || !strings.Contains(draw, "log.scrollTop = Math.max(0, log.scrollTop - (before - log.scrollHeight))") {
		t.Errorf("drawMessages must append new messages and keep the place when old ones leave the window")
	}
}

func authHeadersFn(t *testing.T, app string) string {
	t.Helper()
	i := strings.Index(app, "function authHeaders")
	if i < 0 {
		t.Fatal("authHeaders not found")
	}
	return app[i : i+strings.Index(app[i:], "\n")]
}
