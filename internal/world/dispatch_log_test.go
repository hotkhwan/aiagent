package world

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// dispatchLogLines reads the log file back as its raw lines.
func dispatchLogLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// A successful dispatch appends one line with the time and the workspace name
// only, and the file is private.
func TestAppendDispatchLogWritesOneLinePrivately(t *testing.T) {
	path := filepath.Join(t.TempDir(), dispatchLogFile)
	now := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	if err := AppendDispatchLog(path, "docs", now); err != nil {
		t.Fatal(err)
	}
	if err := AppendDispatchLog(path, "api", now); err != nil {
		t.Fatal(err)
	}
	lines := dispatchLogLines(t, path)
	want := fmt.Sprintf(`{"t":%d,"w":"docs"}`, now.Unix())
	if len(lines) != 2 || lines[0] != want {
		t.Fatalf("log = %q; want first line %s", lines, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("file mode = %o; want 600", mode)
	}
}

// Past one megabyte the log keeps only its last 500 lines before the append.
func TestAppendDispatchLogTruncatesToLast500Lines(t *testing.T) {
	path := filepath.Join(t.TempDir(), dispatchLogFile)
	pad := strings.Repeat("x", 400)
	var b strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&b, `{"t":%d,"w":"old-%d","pad":"%s"}`+"\n", i, i, pad)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := AppendDispatchLog(path, "fresh", time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	lines := dispatchLogLines(t, path)
	if len(lines) != 501 {
		t.Fatalf("after truncation %d lines; want 500 kept + 1 new", len(lines))
	}
	if !strings.Contains(lines[0], `"old-2500"`) || !strings.Contains(lines[499], `"old-2999"`) {
		t.Fatalf("the kept lines are not the last 500: first %.60s last %.60s", lines[0], lines[499])
	}
	if lines[500] != `{"t":1,"w":"fresh"}` {
		t.Fatalf("the new line is %q", lines[500])
	}
}

// dispatchEnv is a machine where the workspace "docs" runs one live Claude
// session, which is the one the dispatch log names.
func dispatchEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	t.Cleanup(func() { e.col.originCounter().wait() })
	fakeProc(t, e.proc, "900", "1")
	fakeProcPPID(t, e.proc, "4242", "777", "900")
	writeFile(t, filepath.Join(e.home, ".claude", "sessions", "4242.json"), `{"pid":4242,"sessionId":"in-tmux","cwd":"/home/dev/docs","procStart":"777","status":"idle"}`)
	e.runner.sessions = "docs\t1\n"
	e.runner.panes = "docs\tagent\t1\tclaude\t900\n"
	return e
}

// The server counts each line once as pm for the session the workspace runs,
// keeps the offset across a restart, and skips a workspace with no session.
func TestServerCountsDispatchLogOnceAcrossRestarts(t *testing.T) {
	e := dispatchEnv(t)
	ctx := context.Background()
	path := DispatchLogPath(e.col.StateDir)
	writeFile(t, path, `{"t":1,"w":"docs"}`+"\n"+`{"t":2,"w":"docs"}`+"\n"+`{"t":3,"w":"nowhere"}`+"\n")

	e.col.countDispatchLog(ctx)
	if h, p := e.col.originCounter().Get("in-tmux"); h != 0 || p != 2 {
		t.Fatalf("after first read human %d pm %d; want human 0 pm 2", h, p)
	}
	e.col.countDispatchLog(ctx)
	if _, p := e.col.originCounter().Get("in-tmux"); p != 2 {
		t.Fatalf("a second read counted again: pm %d; want 2", p)
	}

	// restart: a new counter loads the saved offset from origin-counts.json,
	// once the background save has written it
	e.col.originCounter().wait()
	e.col.origins = newOriginCounts(e.col.StateDir)
	e.col.countDispatchLog(ctx)
	if _, p := e.col.originCounter().Get("in-tmux"); p != 2 {
		t.Fatalf("after a restart pm %d; want 2 (offset must persist)", p)
	}

	writeFile(t, path, `{"t":1,"w":"docs"}`+"\n"+`{"t":2,"w":"docs"}`+"\n"+`{"t":3,"w":"nowhere"}`+"\n"+`{"t":4,"w":"docs"}`+"\n")
	e.col.countDispatchLog(ctx)
	if _, p := e.col.originCounter().Get("in-tmux"); p != 3 {
		t.Fatalf("a new line was not counted once: pm %d; want 3", p)
	}
}

// A corrupt line is skipped, and an unterminated last line is left for later
// instead of being counted or lost.
func TestServerDispatchLogToleratesCorruptAndTruncatedLines(t *testing.T) {
	e := dispatchEnv(t)
	path := DispatchLogPath(e.col.StateDir)
	writeFile(t, path, "garbage\n"+`{"t":1,"w":"docs"}`+"\n"+`{"t":2,"w":"do`)

	e.col.countDispatchLog(context.Background())
	if _, p := e.col.originCounter().Get("in-tmux"); p != 1 {
		t.Fatalf("pm %d; want 1 (corrupt line skipped, truncated tail not counted)", p)
	}
}

// When the file is shorter than the saved offset (it was truncated), the
// server reads it again from the start.
func TestServerDispatchLogRestartsWhenFileIsShorter(t *testing.T) {
	e := dispatchEnv(t)
	ctx := context.Background()
	path := DispatchLogPath(e.col.StateDir)
	writeFile(t, path, `{"t":1,"w":"docs"}`+"\n"+`{"t":2,"w":"docs"}`+"\n")
	e.col.countDispatchLog(ctx)

	writeFile(t, path, `{"t":9,"w":"docs"}`+"\n")
	e.col.countDispatchLog(ctx)
	if _, p := e.col.originCounter().Get("in-tmux"); p != 3 {
		t.Fatalf("pm %d after a shorter file; want 3 (2 + 1 from the restarted read)", p)
	}
}
