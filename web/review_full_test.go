package web

import (
	"strings"
	"testing"
)

// Owner, 2026-12-05: a review page's enlarge view squeezed its picture to a
// strip inside the dialog's frame. When the framed page says it covers its
// view (aiagentReviewFull), the frame fills the window until it says it no
// longer does, and a page may use the real Fullscreen API.
func TestReviewFrameFillsTheWindowWhenThePageEnlarges(t *testing.T) {
	app := readWebFile(t, "app.js")
	dlg := jsFunc(t, app, "openReview")
	for _, want := range []string{"aiagentReviewFull", "classList.toggle('rvFull'", "classList.remove('rvFull')"} {
		if !strings.Contains(dlg, want) {
			t.Errorf("openReview is missing %q", want)
		}
	}
	css := readWebFile(t, "styles.css")
	if !strings.Contains(css, ".reviewWrap iframe.rvFull") {
		t.Errorf("styles.css has no rule for the enlarged review frame")
	}
	html := readWebFile(t, "index.html")
	if !strings.Contains(html, `id="reviewFrame" title="หน้าตรวจงาน" sandbox="allow-scripts allow-popups" allow="fullscreen"`) {
		t.Errorf("the review frame must allow fullscreen, still sandboxed as before")
	}
}

// Owner, 2026-12-07: the verdict bar inside a review page stayed in Thai on
// the English web page. When the frame reports, openReview sends it the bar's
// labels in the page's language.
func TestReviewFrameGetsLabelsInThePageLanguage(t *testing.T) {
	dlg := jsFunc(t, readWebFile(t, "app.js"), "openReview")
	for _, want := range []string{"aiagentReviewLabels", "tr('ผ่าน')", "tr('ต้องแก้ไข')", "tr('ต้องแก้อะไร (บังคับเมื่อเลือกต้องแก้ไข)')"} {
		if !strings.Contains(dlg, want) {
			t.Errorf("openReview is missing %q", want)
		}
	}
}
