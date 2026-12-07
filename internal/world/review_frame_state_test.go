package world

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// barState runs reviewFrameScript on two sections, then after, and prints
// what a page's script can read from each bar: the inline outline of its two
// buttons, their aria-pressed, the bar's data-verdict, and how many reports
// went to the parent.
func barState(t *testing.T, after string) (bars []map[string]string, posts int) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not on PATH")
	}
	src := `var TITLES = ["ข้อ A", "ข้อ B"];` + "\n" + frameDOM + reviewFrameScript + "\n" + after + `
console.log(JSON.stringify({ posts: posted.length, bars: body.kids.map(function (b) {
  return { okOutline: b.kids[0].style.outline, fixOutline: b.kids[1].style.outline,
    okPressed: b.kids[0].getAttribute('aria-pressed'), fixPressed: b.kids[1].getAttribute('aria-pressed'),
    verdict: b.getAttribute('data-verdict') }
}) }))`
	raw, err := exec.Command("node", "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, raw)
	}
	var got struct {
		Posts int                 `json:"posts"`
		Bars  []map[string]string `json:"bars"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &got); err != nil {
		t.Fatalf("node output is not JSON: %v\n%s", err, raw)
	}
	return got.Bars, got.Posts
}

// Owner, 2026-12-05: in the phone app (and Safari) a click on a review page's
// picture never stuck. The page read the verdict from the bar buttons' inline
// outline; WebKit reads outline 'none' back as "medium", so the page saw both
// buttons lit and reset the answer, over and over. An unchosen button now has
// no inline outline at all, and the choice is also said in attributes a page
// can read the same way in every browser.
func TestReviewFrameUnchosenButtonHasNoOutline(t *testing.T) {
	bars, _ := barState(t, `
body.kids[0].kids[1].on.click()`)
	b := bars[0]
	if b["okOutline"] != "" {
		t.Fatalf("unchosen ผ่าน outline = %q, want empty (WebKit reads 'none' back as 'medium')", b["okOutline"])
	}
	if b["fixOutline"] == "" {
		t.Fatalf("the chosen ต้องแก้ไข has no outline")
	}
	if b["okPressed"] != "false" || b["fixPressed"] != "true" || b["verdict"] != "revise" {
		t.Fatalf("bar attributes = %+v, want ผ่าน aria-pressed=false, ต้องแก้ไข true, data-verdict=revise", b)
	}
	u := bars[1]
	if u["okOutline"] != "" || u["fixOutline"] != "" || u["okPressed"] != "false" || u["fixPressed"] != "false" || u["verdict"] != "" {
		t.Fatalf("an unjudged bar = %+v, want no outline, both aria-pressed=false, data-verdict empty", u)
	}
}

// The app hooks into the page only after it has loaded, after the frame's
// first report. It asks, and the frame reports again; a page's own window
// asking is the same window in the app, so the source is not checked.
func TestReviewFrameReportsAgainWhenAsked(t *testing.T) {
	_, before := barState(t, ``)
	_, after := barState(t, `
deliver(window, { aiagentReviewAsk: true })`)
	if after != before+1 {
		t.Fatalf("reports after an ask = %d, want %d", after, before+1)
	}
}

// Owner, 2026-12-07: with the web page in English the verdict bar still said
// ผ่าน / ต้องแก้ไข. The frame cannot read the page's language (it is
// sandboxed), so the parent sends the labels in its own language and the
// frame uses them on every bar.
func TestReviewFrameTakesLabelsFromTheParent(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not on PATH")
	}
	src := `var TITLES = ["ข้อ A", "ข้อ B"];` + "\n" + frameDOM + reviewFrameScript + `
deliver(parentWin, { aiagentReviewLabels: { pass: 'Pass', fix: 'Needs fix', note: 'What needs fixing?' } })
deliver({}, { aiagentReviewLabels: { pass: 'X', fix: 'X', note: 'X' } })
console.log(JSON.stringify(body.kids.map(function (b) { return [b.kids[0].textContent, b.kids[1].textContent, b.kids[2].placeholder] })))`
	raw, err := exec.Command("node", "-e", src).CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, raw)
	}
	want := `[["Pass","Needs fix","What needs fixing?"],["Pass","Needs fix","What needs fixing?"]]`
	if got := strings.TrimSpace(string(raw)); got != want {
		t.Fatalf("bar labels = %s, want %s (labels from a window other than the parent are ignored)", got, want)
	}
}
