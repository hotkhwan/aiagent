package web

import (
	"strings"
	"testing"
)

// The Evening Brief page: an admin-only view whose facts come from GET /brief.
// The pure helpers run in node; the wiring is checked as text, like the other
// view tests (there is no browser in this repo's test run).

const briefJSStub = `
const providerName = { openai: 'Codex', anthropic: 'Claude', google: 'Antigravity' }
function windowName (m) { return m >= 10080 ? 'weekly' : Math.round(m / 60) + 'h' }
`

func TestBriefIsAnAdminOnlyViewWiredIntoTheNav(t *testing.T) {
	app := readWebFile(t, "app.js")
	html := readWebFile(t, "index.html")
	if !strings.Contains(app, "['viewBrief', 'brief', 'brief']") {
		t.Error("views must have a row for the brief")
	}
	if !strings.Contains(html, `id="viewBrief"`) || !strings.Contains(html, `id="brief"`) {
		t.Fatal("index.html needs the nav button viewBrief and the pane brief")
	}
	btn := html[strings.Index(html, `id="viewBrief"`):]
	btn = btn[:strings.Index(btn, ">")]
	if !strings.Contains(btn, "hidden") {
		t.Error("the brief button must start hidden: only an admin sees it")
	}
	if !strings.Contains(jsFunc(t, app, "showMenu"), "viewBrief") {
		t.Error("showMenu must reveal the brief button for an admin only")
	}
	if !strings.Contains(app, "saved === 'brief'") {
		t.Error("a saved brief view must not be restored for a user token")
	}
	if !strings.Contains(app, "st.view === 'brief') renderBrief()") {
		t.Error("render() must draw the brief view")
	}
	if !strings.Contains(app, "(st.view === 'pm' || st.view === 'tasks' || st.view === 'brief')") {
		t.Error("a user token on the brief view must be sent back to the list")
	}
}

func TestBriefAsksTheServerAndNeverInventsProgress(t *testing.T) {
	app := readWebFile(t, "app.js")
	fetch := jsFunc(t, app, "loadBrief")
	if !strings.Contains(fetch, "api('/brief')") {
		t.Error("loadBrief must read GET /brief")
	}
	var all strings.Builder
	for _, fn := range []string{"renderBrief", "loadBrief", "briefBody", "briefUsage", "briefEvidence", "briefTaskRow"} {
		all.WriteString(jsFunc(t, app, fn))
	}
	for _, bad := range []string{"progress", "Progress", "track", "style.width", "'fill'"} {
		if strings.Contains(all.String(), bad) {
			t.Errorf("the brief must not draw a progress bar (found %q)", bad)
		}
	}
	// the only link a brief draws is to a web address; a path stays text
	if !strings.Contains(jsFunc(t, app, "briefEvidence"), "^https?:") {
		t.Error("evidence refs become links only when they are http(s) URLs")
	}
	if !strings.Contains(jsFunc(t, app, "briefEvidence"), "noopener noreferrer") {
		t.Error("evidence links must carry rel=noopener noreferrer")
	}
}

func TestBriefMinutesAreUnknownUntilRecorded(t *testing.T) {
	var got []string
	runChipJS(t, []string{"durationText", "briefMinutesText"}, briefJSStub+`
console.log(JSON.stringify([
  briefMinutesText({ recorded: null, tasksWithMinutes: 0, tasksTotal: 3 }),
  briefMinutesText({ recorded: 0, tasksWithMinutes: 1, tasksTotal: 3 }),
  briefMinutesText({ recorded: 95, tasksWithMinutes: 2, tasksTotal: 3 }),
  briefMinutesText(null)
]))`, &got)
	want := []string{"ไม่ทราบ", "0 นาที · 1/3", "1 ชม. 35 นาที · 2/3", "ไม่ทราบ"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("briefMinutesText = %q, want %q", got, want)
	}
}

func TestBriefUsageRowsShowUnknownWhereNothingWasCounted(t *testing.T) {
	var got []map[string]string
	runChipJS(t, []string{"tokenText", "tokensOf", "briefUsageRows"}, briefJSStub+`
const usage = {
  byProvider: [{ prov: 'anthropic', in: 9000, out: 3300, cache: 1 }],
  notCounted: ['antigravity'],
  quotas: [
    { providerId: 'anthropic', windowMinutes: 300, confidence: 'actual', usedPercent: 42.4, source: 'claude status line 5-hour' },
    { providerId: 'openai', windowMinutes: 300, confidence: 'unknown', usedPercent: null, source: 'no reading' },
    { providerId: 'google', windowMinutes: 300, confidence: 'stale', usedPercent: null, source: 'Antigravity /usage' }
  ]
}
console.log(JSON.stringify(briefUsageRows(usage)))`, &got)
	by := map[string]map[string]string{}
	for _, r := range got {
		by[r["name"]] = r
	}
	if by["Claude"]["tokens"] != "12.3k" || by["Claude"]["quota"] != "5h 42%" {
		t.Errorf("Claude row = %v", by["Claude"])
	}
	if by["Codex"]["tokens"] != "ไม่ทราบ" || by["Codex"]["quota"] != "ไม่ทราบ" {
		t.Errorf("Codex row = %v: no counter and no reading is Unknown", by["Codex"])
	}
	if by["Antigravity"]["tokens"] != "ไม่ทราบ" {
		t.Errorf("Antigravity tokens must be Unknown: %v", by["Antigravity"])
	}
	if by["Antigravity"]["quota"] != "ไม่ทราบ" {
		t.Errorf("a stale quota has no percentage: %v", by["Antigravity"])
	}
	if by["Claude"]["source"] == "" {
		t.Error("each row names the source of its quota")
	}
}
