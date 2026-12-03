package world

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The owner renamed a finished session on the web. Nothing could be typed into
// it, so only a web alias was kept, and when the session ran again Claude Code
// still had the old name: web and CLI disagreed for good. The rename now waits
// and is typed in once, the first time the session can safely take it.

const deferredName = "ชื่อใหม่"

func renameOnWeb(t *testing.T, e *env, tok, id, name string) map[string]any {
	t.Helper()
	code, m, raw := e.do(t, "POST", apiPrefix+"/sessions/"+id+"/name", tok, `{"name":"`+name+`"}`)
	if code != 200 {
		t.Fatalf("rename: %d %s", code, raw)
	}
	return m["details"].(map[string]any)
}

func shownName(e *env, id string) string {
	e.col.invalidate()
	for _, s := range e.svc.applyNames(e.col.Snapshot(context.Background()).Sessions) {
		if s.SessionID == id {
			return s.DisplayName
		}
	}
	return ""
}

func TestRenameOfAFinishedSessionIsTypedInWhenItIsResumed(t *testing.T) {
	e := wakeEnv(t)
	tok, _ := e.store.Enable("test")

	d := renameOnWeb(t, e, tok, wakeSession, deferredName)
	if d["syncedToCli"] != false || d["cliPending"] != true {
		t.Fatalf("a finished Claude Code session must keep the rename for later; got %v", d)
	}
	if n := timesTyped(e, "/rename "+deferredName); n != 0 {
		t.Fatalf("nothing runs behind a finished session, yet /rename was typed %d times", n)
	}
	if got := shownName(e, wakeSession); got != deferredName {
		t.Fatalf("the web shows %q while the rename waits, want %q", got, deferredName)
	}

	e.svc.lastWrite = time.Time{} // one write a second; this is the next one
	code, m, raw := e.do(t, "POST", apiPrefix+"/sessions/"+wakeSession+"/resume", tok, "")
	if code != 200 || m["details"].(map[string]any)["state"] != "started" {
		t.Fatalf("resume: %d %s", code, raw)
	}
	if n := timesTyped(e, "/rename "+deferredName); n != 1 {
		t.Fatalf("after Resume the waiting rename must be typed exactly once; typed %d times", n)
	}

	// Later polls must not type it again.
	e.svc.applyDeferredRenames(context.Background())
	e.svc.applyDeferredRenames(context.Background())
	if n := timesTyped(e, "/rename "+deferredName); n != 1 {
		t.Fatalf("an applied rename was typed again; %d times", n)
	}
	// Until the CLI reports the new name, the web keeps showing it.
	if got := shownName(e, wakeSession); got != deferredName {
		t.Fatalf("the web shows %q after the rename was sent, want %q", got, deferredName)
	}

	log, _ := os.ReadFile(e.auditFP)
	if c := strings.Count(string(log), "aiagent.renameSessionDeferred"); c != 2 {
		t.Fatalf("the deferred rename must be audited as intent + result like the direct one; found %d records:\n%s", c, log)
	}
	if strings.Contains(string(log), deferredName) {
		t.Fatal("the audit log holds the name itself")
	}
}

func TestDeferredRenameNeverTypesIntoABusySession(t *testing.T) {
	e := wakeEnv(t)
	tok, _ := e.store.Enable("test")
	renameOnWeb(t, e, tok, wakeSession, deferredName)

	// The session comes back working on something.
	e.runner.agentsJSON = `[{"id":"cccc3333","sessionId":"` + wakeSession + `","name":"exampleApp","kind":"background","state":"working"}]`
	e.col.invalidate()
	e.svc.applyDeferredRenames(context.Background())
	if n := timesTyped(e, "/rename "+deferredName); n != 0 {
		t.Fatalf("typed into a working session %d times", n)
	}

	// The daemon says idle but the pane shows no prompt yet: the relay refuses,
	// and the rename keeps waiting rather than being lost.
	e.runner.agentsJSON = `[{"id":"cccc3333","sessionId":"` + wakeSession + `","name":"exampleApp","kind":"background","state":"idle"}]`
	e.runner.relayBusy = true
	e.col.invalidate()
	e.svc.applyDeferredRenames(context.Background())
	if n := timesTyped(e, "/rename "+deferredName); n != 0 {
		t.Fatalf("typed into a pane with no prompt %d times", n)
	}
	if a := e.svc.loadNames()[wakeSession]; !a.Pending {
		t.Fatalf("a refused rename must keep waiting; entry %+v", a)
	}

	// It frees up; after the retry pause the rename goes in, once.
	e.runner.relayBusy = false
	e.now = e.now.Add(deferredRenameRetry + 1)
	e.col.invalidate()
	e.svc.applyDeferredRenames(context.Background())
	e.svc.applyDeferredRenames(context.Background())
	if n := timesTyped(e, "/rename "+deferredName); n != 1 {
		t.Fatalf("an idle session should get the rename exactly once; typed %d times", n)
	}
}

func TestDeferredRenameNeverTypesIntoATerminalSession(t *testing.T) {
	e := wakeEnv(t)
	tok, _ := e.store.Enable("test")
	renameOnWeb(t, e, tok, wakeSession, deferredName)

	// The owner opens it in a terminal: live and idle, but nothing aiagent can
	// type into safely.
	fakeProcPPID(t, e.proc, "5001", "51", "1")
	writeFile(t, filepath.Join(e.home, ".claude", "sessions", "5001.json"),
		`{"pid":5001,"sessionId":"`+wakeSession+`","cwd":"/root","procStart":"51","kind":"interactive","status":"idle","name":"exampleApp"}`)
	e.col.invalidate()
	e.svc.applyDeferredRenames(context.Background())
	if n := timesTyped(e, "/rename "+deferredName); n != 0 {
		t.Fatalf("typed into a terminal session %d times", n)
	}
	if a := e.svc.loadNames()[wakeSession]; !a.Pending {
		t.Fatalf("the rename must keep waiting; entry %+v", a)
	}
	if got := shownName(e, wakeSession); got != deferredName {
		t.Fatalf("the web shows %q, want the waiting name %q", got, deferredName)
	}
}

// A live terminal session will never take a /rename from here, so the web
// must not promise it.
func TestRenameOfATerminalSessionSaysWebOnly(t *testing.T) {
	e := newEnv(t)
	tok, _ := e.store.Enable("test")
	fakeProcPPID(t, e.proc, "5001", "51", "1")
	writeFile(t, filepath.Join(e.home, ".claude", "sessions", "5001.json"),
		`{"pid":5001,"sessionId":"`+wakeSession+`","cwd":"/root","procStart":"51","kind":"interactive","status":"idle","name":"exampleApp"}`)

	d := renameOnWeb(t, e, tok, wakeSession, deferredName)
	if d["syncedToCli"] != false || d["cliPending"] != false {
		t.Fatalf("want a web-only alias with nothing pending; got %v", d)
	}
	if a := e.svc.loadNames()[wakeSession]; a.Pending {
		t.Fatalf("nothing may wait to be typed into a terminal session; entry %+v", a)
	}
}
