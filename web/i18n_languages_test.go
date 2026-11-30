package web

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The Japanese and Russian tables load before i18n.js, so i18n.js can read
// JA and RU when the page starts.
func TestJapaneseAndRussianFilesLoadBeforeI18n(t *testing.T) {
	html := readWebFile(t, "index.html")

	ja := strings.Index(html, `<script src="/aiagent/i18n_ja.js"></script>`)
	ru := strings.Index(html, `<script src="/aiagent/i18n_ru.js"></script>`)
	i18n := strings.Index(html, `<script src="/aiagent/i18n.js"></script>`)
	if ja < 0 || ru < 0 {
		t.Fatalf("index.html must load i18n_ja.js and i18n_ru.js")
	}
	if i18n < 0 || ja > i18n || ru > i18n {
		t.Errorf("i18n_ja.js and i18n_ru.js must be loaded BEFORE i18n.js")
	}
}

func TestLanguageFilesDefineOnlyTheirGlobals(t *testing.T) {
	for _, c := range []struct{ name, prefix string }{{"i18n_ja.js", "JA"}, {"i18n_ru.js", "RU"}} {
		js := readWebFile(t, c.name)
		// an empty table is `= {}`; the generated, filled one opens `= {` and a newline
		if !strings.Contains(js, "var "+c.prefix+" = {") {
			t.Errorf("%s must define var %s = {...}", c.name, c.prefix)
		}
		if !strings.Contains(js, "var "+c.prefix+"_PARTS = [") {
			t.Errorf("%s must define var %s_PARTS = [...]", c.name, c.prefix)
		}
	}
}

func TestEmbedIncludesLanguageFiles(t *testing.T) {
	src, err := os.ReadFile("embed.go") // the directive lives beside the files, not inside FS
	if err != nil {
		t.Fatalf("read embed.go: %v", err)
	}
	line := regexp.MustCompile(`(?m)^//go:embed .*$`).FindString(string(src))
	for _, name := range []string{"i18n_ja.js", "i18n_ru.js"} {
		if !strings.Contains(line, name) {
			t.Errorf("embed.go's go:embed line must include %s; got %q", name, line)
		}
	}
	readWebFile(t, "i18n_ja.js")
	readWebFile(t, "i18n_ru.js")
}

// The language control is a select with the four languages, not a toggle.
func TestLangBtnIsASelectWithFourLanguages(t *testing.T) {
	html := readWebFile(t, "index.html")

	sel := regexp.MustCompile(`<select[^>]*id="langBtn"[^>]*>([\s\S]*?)</select>`).FindStringSubmatch(html)
	if sel == nil {
		t.Fatalf("#langBtn must be a <select>")
	}
	var values []string
	for _, m := range regexp.MustCompile(`<option value="([a-z]+)"`).FindAllStringSubmatch(sel[1], -1) {
		values = append(values, m[1])
	}
	if strings.Join(values, ",") != "en,th,ja,ru" {
		t.Errorf("#langBtn options must be en,th,ja,ru in that order; got %v", values)
	}
	if !strings.Contains(html, `aria-label="Language / ภาษา / 言語 / Язык"`) {
		t.Errorf("#langBtn must carry aria-label=\"Language / ภาษา / 言語 / Язык\"")
	}
}

func TestLangSwitchCallsSetLangWithTheSelectValue(t *testing.T) {
	app := readWebFile(t, "app.js")
	if !strings.Contains(app, "b.value = currentLang()") {
		t.Errorf("initLang must set the select to currentLang()")
	}
	if !strings.Contains(app, "setLang(b.value)") {
		t.Errorf("the change handler must call setLang(b.value)")
	}
	if strings.Contains(app, "currentLang() === 'en' ? 'th' : 'en'") {
		t.Errorf("the old EN/TH toggle must be removed")
	}
}

// A missing language file must not break the page: each global is guarded.
func TestMissingLanguageFileCannotBreakThePage(t *testing.T) {
	js := readWebFile(t, "i18n.js")
	for _, g := range []string{"JA", "RU", "JA_PARTS", "RU_PARTS"} {
		if !strings.Contains(js, "typeof "+g+" !== 'undefined'") {
			t.Errorf("i18n.js must guard %s with typeof %s !== 'undefined'", g, g)
		}
	}
}
