package mime

// Tests of R3: HtmlUtils::BuildHtml() and HtmlUtils::ConvertHtmlToPlain().
//
// The BuildHtml() assertions check the rewrite order of the PHP method (removed
// element list, data-x-src* rewrites, remaining data-* stripping, the data:
// image extraction), the libxml style serialisation and the wrapper PHP emits.
// The md5(microtime()) id is stubbed so the documents are stable.

import (
	"strings"
	"testing"
)

// buildHTMLWithID runs BuildHTML() with a fixed md5(microtime()) suffix.
func buildHTMLWithID(t *testing.T, document string) (string, FoundParts) {
	t.Helper()

	previous := dataURLID
	dataURLID = func() string { return "fixedid" }
	t.Cleanup(func() { dataURLID = previous })

	return BuildHTML(document)
}

// wrapper is the header/footer HtmlUtils::BuildHtml() emits around the body.
const (
	htmlPrefix = `<!DOCTYPE html><html><head><meta http-equiv="Content-Type" content="text/html; charset=utf-8"></head>`
	htmlSuffix = `</html>`
)

// TestBuildHTMLRemovesTheTagList checks the $aRemoveTags elements and the
// <p></p>/doctype/<?xml?> removal, plus the body attribute capture.
func TestBuildHTMLRemovesTheTagList(t *testing.T) {
	document := `<?xml version="1.0"?><!DOCTYPE html><html xmlns="x"><head><title>T</title></head>` +
		`<body class="c"><p></p><p>Hi<script>alert(1)</script><iframe src="x"></iframe><object data="y"></object>` +
		`<svg><text>s</text></svg><style>p{}</style></p></body></html>`

	got, found := buildHTMLWithID(t, document)

	want := htmlPrefix + `<body class="c"><p>Hi</p></body>` + htmlSuffix
	if got != want {
		t.Errorf("BuildHTML =\n%s\nwant\n%s", got, want)
	}
	if 0 != len(found.Cids) || 0 != len(found.DataURLs) {
		t.Errorf("found = %+v, want nothing", found)
	}
}

// TestBuildHTMLOfficeMarkup checks the <o:p> normalisation.
func TestBuildHTMLOfficeMarkup(t *testing.T) {
	got, _ := buildHTMLWithID(t, `<p><o:p></o:p><o:p>text</o:p></p>`)
	if want := htmlPrefix + `<body><p><span>text</span></p></body>` + htmlSuffix; got != want {
		t.Errorf("BuildHTML =\n%s\nwant\n%s", got, want)
	}
}

// TestBuildHTMLDataXSrcCid checks the data-x-src-cid rewrite and the collected
// cid.
func TestBuildHTMLDataXSrcCid(t *testing.T) {
	got, found := buildHTMLWithID(t, `<p><img data-x-src-cid="abc" src="stale" alt="a"><img data-x-src-cid="def"></p>`)

	want := htmlPrefix + `<body><p><img src="cid:abc" alt="a"><img src="cid:def"></p></body>` + htmlSuffix
	if got != want {
		t.Errorf("BuildHTML =\n%s\nwant\n%s", got, want)
	}
	if want := []string{"abc", "def"}; !equalStrings(found.Cids, want) {
		t.Errorf("Cids = %v, want %v", found.Cids, want)
	}
	if !found.HasCid("abc") || found.HasCid("zzz") {
		t.Errorf("HasCid is wrong: %+v", found.Cids)
	}
}

// TestBuildHTMLDataXSrc checks the data-x-src rewrite.
func TestBuildHTMLDataXSrc(t *testing.T) {
	got, _ := buildHTMLWithID(t, `<img data-x-src="https://example.com/a.png">`)
	if want := htmlPrefix + `<body><img src="https://example.com/a.png"></body>` + htmlSuffix; got != want {
		t.Errorf("BuildHTML =\n%s\nwant\n%s", got, want)
	}
}

// TestBuildHTMLDataXStyleURL checks the style attribute image rewrite: an
// existing declaration is replaced, a missing one appended.
func TestBuildHTMLDataXStyleURL(t *testing.T) {
	got, found := buildHTMLWithID(t,
		`<div style="color:red;background-image:url(old)" data-x-style-url='{"backgroundImage":"cid1"}'></div>`+
			`<span data-x-style-url='{"listStyleImage":"cid2","borderColor":"ignored"}'></span>`)

	want := htmlPrefix + `<body><div style="color:red;background-image:url(cid:cid1)"></div>` +
		`<span style="list-style-image:url(cid:cid2)"></span></body>` + htmlSuffix
	if got != want {
		t.Errorf("BuildHTML =\n%s\nwant\n%s", got, want)
	}
	if want := []string{"cid1", "cid2"}; !equalStrings(found.Cids, want) {
		t.Errorf("Cids = %v, want %v", found.Cids, want)
	}
}

// TestBuildHTMLRemovesDataXBroken checks the data-x-src-broken/-hidden element
// removal (element and subtree) and the stripping of every other data-*.
func TestBuildHTMLRemovesDataXBroken(t *testing.T) {
	got, found := buildHTMLWithID(t,
		`<p data-foo="1" data-bar="2">keep</p><span data-x-src-broken="1">gone<i>x</i></span>`+
			`<b data-x-src-hidden="1">gone</b>`)

	want := htmlPrefix + `<body><p>keep</p></body>` + htmlSuffix
	if got != want {
		t.Errorf("BuildHTML =\n%s\nwant\n%s", got, want)
	}
	if 0 != len(found.Cids) {
		t.Errorf("Cids = %v", found.Cids)
	}
}

// TestBuildHTMLDataImageExtraction checks the img src="data:image/…" rewrite and
// the collected data URL.
func TestBuildHTMLDataImageExtraction(t *testing.T) {
	source := "data:image/png;base64,iVBORw0KGgo="
	got, found := buildHTMLWithID(t, `<p><img src="`+source+`"></p>`)

	contentID := md5Hex(source) + "@fixedid"
	want := htmlPrefix + `<body><p><img src="cid:` + contentID + `"></p></body>` + htmlSuffix
	if got != want {
		t.Errorf("BuildHTML =\n%s\nwant\n%s", got, want)
	}

	if 1 != len(found.DataURLs) {
		t.Fatalf("DataURLs = %+v, want one entry", found.DataURLs)
	}
	if contentID != found.DataURLs[0].ContentID || source != found.DataURLs[0].URL {
		t.Errorf("DataURLs[0] = %+v", found.DataURLs[0])
	}

	// The same data URL twice keeps a single entry, like the PHP array keyed by
	// the hash.
	if _, duplicated := buildHTMLWithID(t, `<img src="`+source+`"><img src="`+source+`">`); 1 != len(duplicated.DataURLs) {
		t.Errorf("duplicate DataURLs = %+v", duplicated.DataURLs)
	}
}

// TestBuildHTMLSerialisation checks the libxml details: blank text nodes
// dropped, void elements without a slash, attribute escaping and the boolean
// attributes.
func TestBuildHTMLSerialisation(t *testing.T) {
	got, _ := buildHTMLWithID(t,
		"<div>\n  <p>a &amp; b</p>\n  <br/>\n  <input type=\"text\" disabled>\n  <pre>  x\n y</pre>\n</div>")

	want := htmlPrefix + `<body><div><p>a &amp; b</p><br><input type="text" disabled>`+
		"<pre>  x\n y</pre></div></body>" + htmlSuffix
	if got != want {
		t.Errorf("BuildHTML =\n%q\nwant\n%q", got, want)
	}
}

// TestBuildHTMLEscapesAttributes checks that a quote in an attribute value is
// re-escaped instead of breaking the document.
func TestBuildHTMLEscapesAttributes(t *testing.T) {
	got, _ := buildHTMLWithID(t, `<p title='a "b" &amp; c'>x</p>`)
	if !strings.Contains(got, `title="a &quot;b&quot; &amp; c"`) {
		t.Errorf("BuildHTML =\n%s", got)
	}
}

// TestBuildHTMLEmptyBody checks the empty input.
func TestBuildHTMLEmptyBody(t *testing.T) {
	got, _ := buildHTMLWithID(t, "")
	if want := htmlPrefix + `<body></body>` + htmlSuffix; got != want {
		t.Errorf("BuildHTML = %s", got)
	}
}

// TestConvertHTMLToPlain checks the replacement chain of
// HtmlUtils::ConvertHtmlToPlain().
func TestConvertHTMLToPlain(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain", `<p>Hello <b>bold</b> and <i>it</i>.</p>`, "Hello bold and it."},
		{"heading", `<h1>Hi</h1>`, "# Hi"},
		{"list", `<ul><li>a</li></ul>`, "* a"},
		{"link", `<a href="http://x">link</a>`, "link (http://x)"},
		{"table", `<table><tr><td>c1</td></tr></table>`, "c1"},
		{"rule", `a<hr>b`, "a\n------------------------------------\nb"},
		{"scripts", `a<script>x</script><style>y</style><title>z</title>b`, "ab"},
		{"entities", `<p>a &amp; b &lt;c&gt;</p>`, "a & b <c>"},
		{"breaks", `a<br>b`, "a\nb"},
		// StripSpaces() collapses every whitespace run to one space, so the
		// newline squeezes below never see the input's own newlines.
		{"whitespace", "  a\n\n\n\nb  ", "a b"},
	}

	for _, test := range tests {
		if got := ConvertHTMLToPlain(test.in); got != test.want {
			t.Errorf("%s: ConvertHTMLToPlain(%q) = %q, want %q", test.name, test.in, got, test.want)
		}
	}
}

// TestConvertHTMLToPlainKeepsNBSP checks that the final trim() does not strip a
// decoded &nbsp; (PHP's trim() is ASCII only).
func TestConvertHTMLToPlainKeepsNBSP(t *testing.T) {
	if got := ConvertHTMLToPlain("<p>a&nbsp;b</p>"); "a\u00a0b" != got {
		t.Errorf("ConvertHTMLToPlain = %q", got)
	}
}

// TestStripTags checks the PHP strip_tags() subset.
func TestStripTags(t *testing.T) {
	tests := []struct{ in, want string }{
		{"a<b>c</b>", "ac"},
		{"a <b", "a "},
		{"<!-- comment -->x", "x"},
		{"no tags", "no tags"},
	}
	for _, test := range tests {
		if got := stripTags(test.in); got != test.want {
			t.Errorf("stripTags(%q) = %q, want %q", test.in, got, test.want)
		}
	}
}

// equalStrings compares two string slices.
func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
