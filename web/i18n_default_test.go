package web

import (
	"strings"
	"testing"
)

// The page speaks English unless the person says otherwise or the browser is
// Thai (owner, 2026-11-30: "UI ปรับเป็น Eng เป็นหลักครับ"). A choice already saved
// in this browser always wins over both, so nobody who picked Thai is moved.
func TestPageDefaultsToEnglishUnlessTheBrowserIsThai(t *testing.T) {
	js := readWebFile(t, "i18n.js")

	if !strings.Contains(js, "var LANG = 'en'") {
		t.Errorf("i18n.js must start from English: var LANG = 'en'")
	}
	if strings.Contains(js, "var LANG = 'th'") {
		t.Errorf("i18n.js must no longer start from Thai")
	}

	nav := strings.Index(js, "navigator.language")
	saved := strings.Index(js, "localStorage.getItem(LANG_KEY)")
	if nav < 0 {
		t.Fatalf("i18n.js must look at navigator.language for a Thai browser")
	}
	if saved < 0 || nav > saved {
		t.Errorf("the browser's language must be read BEFORE the saved choice, so the saved choice overrides it")
	}
	// a Thai browser gets Thai: the check is for the language code th
	seg := js[nav:min(nav+200, len(js))]
	if !strings.Contains(seg, "th") {
		t.Errorf("a browser whose language is th must get Thai; got: %q", seg)
	}
}
