package world

import (
	"bytes"
	"encoding/base64"
	"io/fs"
	"regexp"
	"sync"
)

// reviewFrameScript adds a verdict bar to every section of a review page (the
// elements marked data-item, else each h2) and reports the verdicts to the
// window that framed it (in the phone app the page is the top window, so the
// report lands on itself). It also gives every page an enlarge that works
// where the Fullscreen API does not, and says when the page covers its view.
// The frame is sandboxed without same-origin, so the parent can only hear it
// through postMessage. The parent keeps the verdicts as a draft and sends
// them back (aiagentReviewRestore) when the page is opened again, so closing
// the dialog loses nothing.
const reviewFrameScript = `(function () {
  var marked = Array.prototype.slice.call(document.querySelectorAll('[data-item]'));
  var nodes = marked.length ? marked : Array.prototype.slice.call(document.querySelectorAll('h2'));
  var state = nodes.map(function (el, i) {
    var label = marked.length ? (el.getAttribute('data-item') || '') : '';
    var heading = el.tagName === 'H2' ? el : el.querySelector('h2, h3');
    var title = (label || (heading ? heading.textContent : '') || ('ข้อ ' + (i + 1))).replace(/\s+/g, ' ').trim();
    return { el: el, title: title, verdict: '', note: '' };
  });
  function report() {
    window.parent.postMessage({ aiagentReview: true, items: state.map(function (s) {
      return { title: s.title, verdict: s.verdict, note: s.note };
    }) }, '*');
  }
  function button(label, cls) {
    var b = document.createElement('button');
    b.type = 'button';
    b.textContent = label;
    b.className = 'aiagent-verdict ' + cls;
    return b;
  }
  state.forEach(function (s) {
    var bar = document.createElement('div');
    bar.setAttribute('style', 'margin:12px 0;padding:10px 12px;border-radius:12px;background:#FFF4DC;color:#513622;font:15px/1.4 system-ui,sans-serif;display:flex;flex-wrap:wrap;gap:10px;align-items:center');
    var ok = button('ผ่าน', 'ok');
    var fix = button('ต้องแก้ไข', 'fix');
    var area = document.createElement('textarea');
    area.rows = 2;
    area.placeholder = 'ต้องแก้อะไร (บังคับเมื่อเลือกต้องแก้ไข)';
    area.setAttribute('style', 'display:none;flex:1 1 100%;min-height:52px;border-radius:10px;border:1px solid #E2C9A0;padding:8px;font:inherit;color:inherit;background:#fff');
    // an unchosen button has no inline outline at all: WebKit reads 'none'
    // back as "medium", and pages that look at the outline saw it chosen.
    // aria-pressed and data-verdict say the same in every browser.
    function paint() {
      ok.style.outline = s.verdict === 'approve' ? '2px solid #04281A' : '';
      fix.style.outline = s.verdict === 'revise' ? '2px solid #3A2400' : '';
      ok.style.outlineOffset = fix.style.outlineOffset = '2px';
      ok.setAttribute('aria-pressed', String(s.verdict === 'approve'));
      fix.setAttribute('aria-pressed', String(s.verdict === 'revise'));
      bar.setAttribute('data-verdict', s.verdict);
      area.style.display = s.verdict === 'revise' ? 'block' : 'none';
    }
    paint();
    s.paint = paint;
    s.area = area;
    ok.addEventListener('click', function () { s.verdict = 'approve'; paint(); report(); });
    fix.addEventListener('click', function () { s.verdict = 'revise'; paint(); report(); area.focus(); });
    area.addEventListener('input', function () { s.note = area.value; report(); });
    bar.appendChild(ok);
    bar.appendChild(fix);
    bar.appendChild(area);
    if (marked.length) s.el.insertBefore(bar, s.el.firstChild);
    else s.el.parentNode.insertBefore(bar, s.el.nextSibling);
  });
  // one restore per load: a draft that matches nothing reports the page
  // unjudged again, and the parent would answer that with the draft again
  var restored = false;
  window.addEventListener('message', function (e) {
    // the app hooks in after the first report went out: it asks again
    if (e.data && e.data.aiagentReviewAsk === true) { report(); return; }
    if (restored || e.source !== window.parent || !e.data || e.data.aiagentReviewRestore !== true || !Array.isArray(e.data.items)) return;
    restored = true;
    var saved = e.data.items;
    state.forEach(function (s, i) {
      var d = null;
      for (var j = 0; j < saved.length; j++) if (saved[j] && saved[j].title === s.title) { d = saved[j]; break; }
      if (!d && saved.length === state.length) d = saved[i];
      if (!d) return;
      s.verdict = d.verdict === 'approve' || d.verdict === 'revise' ? d.verdict : '';
      s.note = typeof d.note === 'string' ? d.note : '';
      s.area.value = s.note;
      s.paint();
    });
    report();
  });
  report();

  // Enlarge. An iPhone has no Fullscreen API for anything but a video, and a
  // framed page may be refused it: there requestFullscreen covers the view
  // with the element instead, until exitFullscreen or Esc.
  var full = null;
  function cover(el) {
    if (full) uncover();
    full = { el: el, style: el.getAttribute('style') };
    el.style.cssText += ';position:fixed!important;inset:0!important;width:100%!important;height:100%!important;max-width:none!important;max-height:none!important;margin:0!important;z-index:2147483646!important;background:#000;object-fit:contain;overflow:auto';
    document.dispatchEvent(new Event('fullscreenchange'));
    wide();
  }
  function uncover() {
    if (!full) return;
    if (full.style === null) full.el.removeAttribute('style'); else full.el.setAttribute('style', full.style);
    full = null;
    document.dispatchEvent(new Event('fullscreenchange'));
    wide();
  }
  var EP = window.Element && window.Element.prototype;
  if (EP) {
    var realFull = EP.requestFullscreen || EP.webkitRequestFullscreen;
    var able = document.fullscreenEnabled || document.webkitFullscreenEnabled;
    EP.requestFullscreen = EP.webkitRequestFullscreen = function () {
      var el = this;
      if (!realFull || !able) { cover(el); return Promise.resolve(); }
      try {
        var p = realFull.apply(el, arguments);
        return p && p.catch ? p.catch(function () { cover(el); }) : p;
      } catch (err) { cover(el); return Promise.resolve(); }
    };
    var realExit = document.exitFullscreen || document.webkitExitFullscreen;
    document.exitFullscreen = document.webkitExitFullscreen = function () {
      if (full) { uncover(); return Promise.resolve(); }
      return realExit ? realExit.call(document) : Promise.resolve();
    };
    var fe = Object.getOwnPropertyDescriptor(Document.prototype, 'fullscreenElement');
    Object.defineProperty(document, 'fullscreenElement', { configurable: true, get: function () {
      return full ? full.el : fe && fe.get ? fe.get.call(document) : null;
    } });
    document.addEventListener('keydown', function (e) { if (e.key === 'Escape') uncover(); });
  }
  // A page covering its whole view (its own enlarge overlay, or the cover
  // above) asks for room: the web lets the frame fill the window, the app
  // hides its own bar. Looked at after each click and key.
  var wideNow = false;
  function wide() {
    var on = !!full;
    if (!on && document.elementFromPoint) {
      for (var el = document.elementFromPoint(innerWidth / 2, innerHeight / 2); el && el !== document.body; el = el.parentElement) {
        var r = el.getBoundingClientRect();
        if (getComputedStyle(el).position === 'fixed' && r.width >= innerWidth * 0.9 && r.height >= innerHeight * 0.9) { on = true; break; }
      }
    }
    if (on === wideNow) return;
    wideNow = on;
    window.parent.postMessage({ aiagentReviewFull: on }, '*');
  }
  if (document.elementFromPoint) ['click', 'keyup'].forEach(function (k) {
    window.addEventListener(k, function () { setTimeout(wide, 60); }, true);
  });
})();`

// darkQueryRE finds a page's dark-mode media queries.
var darkQueryRE = regexp.MustCompile(`(?i)prefers-color-scheme\s*:\s*dark`)

// lightOnly keeps a review page in its light design wherever it is shown. A
// browser in dark mode (the web page's own color-scheme: dark, an iPhone in
// dark mode in the app's web view) tells a framed page it is dark, and agents'
// pages often carry half-done dark rules: code chips came out white on white.
// The dark queries are made unknown, so they never match, and the page says
// it is light.
func lightOnly(page []byte) []byte {
	page = darkQueryRE.ReplaceAll(page, []byte("aiagent-light-only"))
	meta := append([]byte(`<meta name="color-scheme" content="light"><style>:root{color-scheme:light}</style>`), maliStyle()...)
	lower := bytes.ToLower(page)
	if i := bytes.Index(lower, []byte("<head>")); i >= 0 {
		i += len("<head>")
		return append(append(append([]byte{}, page[:i]...), meta...), page[i:]...)
	}
	return append(meta, page...)
}

const (
	maliThai  = "U+02D7,U+0303,U+0331,U+0E01-0E5B,U+200C-200D,U+25CC"
	maliLatin = "U+0000-00FF,U+0131,U+0152-0153,U+02BB-02BC,U+02C6,U+02DA,U+02DC,U+0304,U+0308,U+0329,U+2000-206F,U+20AC,U+2122,U+2191,U+2193,U+2212,U+2215,U+FEFF,U+FFFD"
)

const maliStack = "'Mali','IBM Plex Sans Thai','Noto Sans Thai',system-ui,sans-serif"

// verdictCSS styles the pass / needs-fix buttons like the product's pills.
const verdictCSS = `button.aiagent-verdict{font:600 14px/1.2 ` + maliStack + `;min-height:40px;padding:0 18px;border:1px solid #B8BED6;border-radius:999px;background:transparent;color:#0E1324;cursor:pointer;transition:background .12s,border-color .12s}` +
	`button.aiagent-verdict:hover{border-color:#0E1324;background:rgba(14,19,36,.06)}` +
	`button.aiagent-verdict:focus-visible{outline:2px solid #00DC82;outline-offset:2px}` +
	`button.aiagent-verdict.ok[aria-pressed=true]{background:#00DC82;border-color:#00DC82;color:#04281A}` +
	`button.aiagent-verdict.fix[aria-pressed=true]{background:#F5B84B;border-color:#F5B84B;color:#3A2400}` +
	`@media (min-width:700px){button.aiagent-verdict{min-height:36px}}`

// maliStyle is the base style of every review page: the product's Mali font
// (embedded as data: URLs, the only font source the frame's CSP allows) as the
// default for text, headings and form controls. It sits before the agent's own
// CSS, so a page that sets its own font still wins; code keeps the browser's
// monospace because no rule here touches it. Built once.
var maliStyle = sync.OnceValue(func() []byte {
	var b bytes.Buffer
	b.WriteString("<style id=\"aiagent-mali\">")
	for _, w := range []string{"400", "600", "700"} {
		for _, sub := range []struct{ name, rng string }{{"thai", maliThai}, {"latin", maliLatin}} {
			f, err := fs.ReadFile(uiFS, "fonts/mali-"+w+"-"+sub.name+".woff2")
			if err != nil {
				continue
			}
			b.WriteString("@font-face{font-family:'Mali';font-style:normal;font-weight:" + w + ";font-display:swap;src:url(data:font/woff2;base64," +
				base64.StdEncoding.EncodeToString(f) + ") format('woff2');unicode-range:" + sub.rng + "}")
		}
	}
	b.WriteString("html{font-family:" + maliStack + ";font-synthesis:style}button,input,select,textarea,option{font:inherit}html,body,body :not(pre):not(code):not(kbd):not(samp):not(pre *):not(code *):not(kbd *):not(samp *){font-family:" + maliStack + " !important}" + verdictCSS + "</style>")
	return b.Bytes()
})

// withReviewFrame returns the page, light only, with the verdict script before </body>.
func withReviewFrame(page []byte) []byte {
	page = lightOnly(page)
	tag := []byte("<script>" + reviewFrameScript + "</script>")
	i := bytes.LastIndex(bytes.ToLower(page), []byte("</body>"))
	if i < 0 {
		return append(append([]byte{}, page...), tag...)
	}
	out := make([]byte, 0, len(page)+len(tag))
	out = append(out, page[:i]...)
	out = append(out, tag...)
	return append(out, page[i:]...)
}
