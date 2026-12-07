package mime

// The build side of MailSo\Base\HtmlUtils (R3): BuildHtml() and
// ConvertHtmlToPlain(), used by DoSaveMessage()/DoSendMessage() through
// handler.buildMessage().
//
// PHP rebuilds the document with DOMDocument::loadHTML()/saveHTML(), so the
// contract is the raw stream handed to SMTP rather than the input HTML. The
// rewrite order below is the order of HtmlUtils::BuildHtml():
//
//	<o:p> normalisation, empty <p>/doctype/<?xml?> removal, <body> attribute
//	capture and <head>/<body>/<html> stripping, xmlns removal, then the per
//	element attribute rewrites (data-x-src-broken/-hidden element removal,
//	data-x-src-cid, data-x-src, data-x-style-url, all remaining data-*), the
//	data: image -> cid: rewrite, and the wrapper header PHP emits.
//
// Two implementation choices keep the output close to libxml:
//
//   - the document is walked with the x/net/html *tokenizer*, not its tree
//     builder, so no HTML5 fixups happen (no implied <tbody>/<p>, no moving of
//     misnested nodes) — libxml2's HTML4 parser does none of that either;
//   - the serialiser reproduces htmlNodeDumpOutput(): lowercased names,
//     double quoted attributes, &/</>/" escaped, boolean attributes bare,
//     void elements without an end tag, and blank text nodes dropped like
//     DOMDocument::$preserveWhiteSpace = false does.
//
// Known deviations, both recorded in SPEC.md:
//
//   - PHP iterates the *live* DOMNodeList of getElementsByTagName() while
//     removing nodes, which skips every other same-name sibling; this port
//     removes all occurrences (identical for the single element cases).
//   - the <html> attribute set is captured by PHP into a document that is then
//     never serialised (saveHTML($oBody) only dumps the body), so it has no
//     effect here either.

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// The regular expressions of HtmlUtils::BuildHtml().
var emptyParagraphRegexp = mustRegexp(`(?i)<p[^>]*></p>`)
var doctypeRegexp = mustRegexp(`(?i)<!doctype[^>]*>`)
var xmlDeclarationRegexp = mustRegexp(`<\?xml [^>]*\?>`)

var bodyTagRegexp = mustRegexp(`(?im)<body([^>]+)>`)

// documentTagRegexp is /<\/?(head|body|html)(\\s[^>]*)?>/si.
var documentTagRegexp = mustRegexp(`(?is)</?(head|body|html)(\s[^>]*)?>`)

var xmlnsPrefixedDoubleRegexp = mustRegexp(`(?i)xmlns:[a-z]="[^"]*"`)
var xmlnsPrefixedSingleRegexp = mustRegexp(`(?i)xmlns:[a-z]='[^']*'`)
var xmlnsDoubleRegexp = mustRegexp(`(?i)xmlns="[^"]*"`)
var xmlnsSingleRegexp = mustRegexp(`(?i)xmlns='[^']*'`)

var styleURLCamelCaseRegexp = mustRegexp(`([A-Z])`)

// The regular expressions of HtmlUtils::ConvertHtmlToPlain(), in the order PHP
// applies them.
var plainHeadingOpenRegexp = mustRegexp(`<h([1-6])[^>]*>`)
var plainCarriageRegexp = mustRegexp(`\r`)
var plainNewlineTabRegexp = mustRegexp(`[\n\t]+`)
var plainScriptRegexp = mustRegexp(`(?i)<script[^>]*>.*?</script>|<style[^>]*>.*?</style>|<title[^>]*>.*?</title>`)
var plainHeadingCloseRegexp = mustRegexp(`(?i)</h[1-6]>`)
var plainParagraphRegexp = mustRegexp(`(?i)<p[^>]*>`)
var plainBreakRegexp = mustRegexp(`(?i)<br[^>]*>`)
var plainBoldRegexp = mustRegexp(`(?i)<b[^>]*>(.+?)</b>`)
var plainItalicRegexp = mustRegexp(`(?i)<i[^>]*>(.+?)</i>`)
var plainListRegexp = mustRegexp(`(?i)<ul[^>]*>|</ul>|<ol[^>]*>|</ol>`)
var plainListItemRegexp = mustRegexp(`(?i)<li[^>]*>`)
var plainLinkRegexp = mustRegexp(`(?i)<a[^>]*href="([^"]+)"[^>]*>(.+?)</a>`)
var plainRuleRegexp = mustRegexp(`(?i)<hr[^>]*>`)
var plainTableRegexp = mustRegexp(`(?i)(<table[^>]*>|</table>)`)
var plainTableRowRegexp = mustRegexp(`(?i)(<tr[^>]*>|</tr>)`)
var plainTableCellRegexp = mustRegexp(`(?i)<td[^>]*>(.+?)</td>`)
var plainTableHeadRegexp = mustRegexp(`(?i)<th[^>]*>(.+?)</th>`)
var plainDivRegexp = mustRegexp(`(?i)<div>`)
var plainBlankLineRegexp = mustRegexp("\n\\s+\n")
var plainManyNewlineRegexp = mustRegexp(`\n{3,}`)

// FoundDataURL is one entry of HtmlUtils::BuildHtml()'s $aFoundDataURL: an
// inline data: image rewritten to a cid:.
type FoundDataURL struct {
	// ContentID is the "md5(src)@md5(microtime)" key, without the "<>" the
	// attachment loop adds.
	ContentID string
	// URL is the original data: URL PHP keeps for the attachment body.
	URL string
}

// FoundParts is the by-reference result of HtmlUtils::BuildHtml(): the cids the
// document references and the data: images that were extracted.
// ContentLocationURLs mirrors the fourth PHP parameter, which BuildHtml()
// never fills.
type FoundParts struct {
	Cids                []string
	DataURLs            []FoundDataURL
	ContentLocationURLs []string
}

// HasCid is in_array($sCid, $aFoundCids): the linked flag of an attachment.
func (f FoundParts) HasCid(cid string) bool {
	for _, found := range f.Cids {
		if found == cid {
			return true
		}
	}
	return false
}

// dataURLID is the md5(microtime()) suffix of the generated content ids. It is
// randomised like PHP, so the differential harness has to mask it; the tests
// replace it to stay deterministic.
var dataURLID = newDataURLID

// newDataURLID is md5(microtime()): md5 of a microtime-like "<fraction> <seconds>"
// string. Only the shape matters — PHP's value is random per request.
func newDataURLID() string {
	now := time.Now()
	return md5Hex(strconv.FormatFloat(float64(now.UnixNano())/1e9, 'f', 8, 64))
}

// md5Hex is md5() rendered as lowercase hexadecimal.
func md5Hex(value string) string {
	sum := md5.Sum([]byte(value))
	return hex.EncodeToString(sum[:])
}

// removedTagNames are the element names HtmlUtils::BuildHtml() deletes together
// with their content ($aRemoveTags).
var removedTagNames = map[string]struct{}{
	"svg": {}, "link": {}, "base": {}, "meta": {}, "title": {}, "script": {},
	"bgsound": {}, "keygen": {}, "source": {}, "object": {}, "embed": {},
	"applet": {}, "mocha": {}, "iframe": {}, "frame": {}, "frameset": {},
	"video": {}, "audio": {}, "area": {}, "map": {}, "head": {}, "style": {},
}

// isRemovedTag reports a name of the $aRemoveTags list.
func isRemovedTag(name string) bool {
	_, ok := removedTagNames[name]
	return ok
}

// voidElements are the HTML void elements: libxml writes a single start tag and
// a DOM parse gives them no children.
var voidElements = map[string]struct{}{
	"area": {}, "base": {}, "basefont": {}, "bgsound": {}, "br": {}, "col": {},
	"embed": {}, "frame": {}, "hr": {}, "img": {}, "input": {}, "isindex": {},
	"keygen": {}, "link": {}, "meta": {}, "param": {}, "source": {},
	"track": {}, "wbr": {},
}

// isVoidElement reports whether name is written without an end tag.
func isVoidElement(name string) bool {
	_, ok := voidElements[name]
	return ok
}

// booleanAttributes is libxml's htmlIsBooleanAttr() list: their value is never
// written, only the name.
var booleanAttributes = map[string]struct{}{
	"checked": {}, "compact": {}, "declare": {}, "defer": {}, "disabled": {},
	"ismap": {}, "multiple": {}, "nohref": {}, "noresize": {}, "noshade": {},
	"nowrap": {}, "readonly": {}, "selected": {},
}

// BuildHTML is MailSo\Base\HtmlUtils::BuildHtml(): sanitise a composed HTML body
// and collect the inline images it references.
func BuildHTML(document string) (string, FoundParts) {
	value := strings.ReplaceAll(document, "<o:p></o:p>", "")
	value = strings.ReplaceAll(value, "<o:p>", "<span>")
	value = strings.ReplaceAll(value, "</o:p>", "</span>")

	value = emptyParagraphRegexp.ReplaceAllString(value, "")
	value = doctypeRegexp.ReplaceAllString(value, "")
	value = xmlDeclarationRegexp.ReplaceAllString(value, "")

	// Only the <body> attribute set survives: the rebuilt <html> element is
	// never serialised, because saveHTML($oBody) dumps the body alone.
	bodyAttrs := ""
	if match := bodyTagRegexp.FindStringSubmatch(value); 2 <= len(match) && "" != match[1] {
		bodyAttrs = match[1]
	}

	value = documentTagRegexp.ReplaceAllString(value, "")

	bodyAttrs = xmlnsPrefixedDoubleRegexp.ReplaceAllString(bodyAttrs, "")
	bodyAttrs = xmlnsPrefixedSingleRegexp.ReplaceAllString(bodyAttrs, "")
	bodyAttrs = xmlnsDoubleRegexp.ReplaceAllString(bodyAttrs, "")
	bodyAttrs = xmlnsSingleRegexp.ReplaceAllString(bodyAttrs, "")

	builder := &htmlBuilder{idRight: dataURLID()}
	builder.writeBody("<body "+strings.TrimSpace(bodyAttrs)+">", Utf8Clear(value))
	builder.out.WriteString("</body>")

	return `<!DOCTYPE html><html><head><meta http-equiv="Content-Type" content="text/html; charset=utf-8"></head>` +
		builder.out.String() + "</html>", builder.found
}

// htmlBuilder accumulates the serialised body and the collected parts.
type htmlBuilder struct {
	out     strings.Builder
	found   FoundParts
	idRight string

	// skipTag is the element being dropped with its subtree; skipDepth counts
	// the nested elements of the same name.
	skipTag   string
	skipDepth int

	// preDepth counts the pre/textarea elements, where blank text nodes are
	// significant.
	preDepth int
}

// writeBody tokenises the synthetic "<body …>content" document and serialises
// the result. The caller writes the trailing "</body>" so an unclosed element
// inside the content cannot swallow it.
func (b *htmlBuilder) writeBody(bodyTag, content string) {
	tokenizer := html.NewTokenizer(strings.NewReader(bodyTag + content))
	root := true

	for {
		token := tokenizer.Next()
		if html.ErrorToken == token {
			// io.EOF or a tokenizer error: the rest of the input is unparsed,
			// like a libxml parse error drops the remainder.
			return
		}

		switch token {
		case html.TextToken:
			if "" != b.skipTag {
				continue
			}
			text := string(tokenizer.Text())
			if 0 == b.preDepth && isBlankText(text) {
				continue
			}
			b.out.WriteString(escapeHTMLText(text))

		case html.CommentToken:
			if "" != b.skipTag {
				continue
			}
			b.out.WriteString("<!--")
			b.out.WriteString(string(tokenizer.Text()))
			b.out.WriteString("-->")

		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := tokenizer.TagName()
			tag := string(name)
			attributes := readTagAttributes(tokenizer, hasAttr)

			if "" != b.skipTag {
				if tag == b.skipTag && !isVoidElement(tag) {
					b.skipDepth++
				}
				continue
			}

			// The synthetic <body> is the document element; PHP's XPath never
			// removes it either (it has no parent to remove it from).
			if !root {
				if isRemovedTag(tag) ||
					hasTagAttribute(attributes, "data-x-src-broken") ||
					hasTagAttribute(attributes, "data-x-src-hidden") {
					if !isVoidElement(tag) {
						b.skipTag, b.skipDepth = tag, 1
					}
					continue
				}
			}

			attributes = b.rewriteAttributes(tag, attributes)

			b.out.WriteString("<")
			b.out.WriteString(tag)
			b.writeAttributes(attributes)
			b.out.WriteString(">")

			if "pre" == tag || "textarea" == tag {
				b.preDepth++
			}
			root = false

		case html.EndTagToken:
			name, _ := tokenizer.TagName()
			tag := string(name)

			if "" != b.skipTag {
				if tag == b.skipTag {
					b.skipDepth--
					if 0 >= b.skipDepth {
						b.skipTag, b.skipDepth = "", 0
					}
				}
				continue
			}

			if isVoidElement(tag) {
				continue
			}
			if ("pre" == tag || "textarea" == tag) && 0 < b.preDepth {
				b.preDepth--
			}
			b.out.WriteString("</")
			b.out.WriteString(tag)
			b.out.WriteString(">")

		default:
			// Doctype and shape tokens have no representation in PHP's output:
			// DOMDocument::saveHTML($oBody) dumps the body alone.
		}
	}
}

// rewriteAttributes applies the attribute rewrites of BuildHtml() to one
// element, in PHP's order.
func (b *htmlBuilder) rewriteAttributes(tag string, attributes []html.Attribute) []html.Attribute {
	// //*[@data-x-src-cid]
	if cid, ok := takeTagAttribute(&attributes, "data-x-src-cid"); ok {
		if "" != cid {
			b.found.Cids = append(b.found.Cids, cid)
			setTagAttribute(&attributes, "src", "cid:"+cid)
		}
	}

	// //*[@data-x-src]
	if source, ok := takeTagAttribute(&attributes, "data-x-src"); ok {
		setTagAttribute(&attributes, "src", source)
	}

	// //*[@data-x-style-url]: the images behind a style attribute
	if raw, ok := takeTagAttribute(&attributes, "data-x-style-url"); ok {
		for _, pair := range decodeOrderedObject(raw) {
			name := styleURLName(pair[0])
			switch name {
			case "background-image", "list-style-image", "content":
			default:
				continue
			}

			styles := ""
			if value, found := tagAttributeValue(attributes, "style"); found {
				styles = strings.Trim(strings.TrimSpace(value), ";")
			}

			back := name + ":url(cid:" + pair[1] + ")"
			styles = stylePropertyRegexp(name).ReplaceAllLiteralString(styles, back)
			if !strings.Contains(styles, back) {
				styles += ";" + back
			}

			setTagAttribute(&attributes, "style", strings.Trim(styles, ";"))
			b.found.Cids = append(b.found.Cids, pair[1])
		}
	}

	// Remove all remaining data-* attributes
	filtered := make([]html.Attribute, 0, len(attributes))
	for _, attribute := range attributes {
		if strings.HasPrefix(strings.ToLower(attribute.Key), "data-") {
			continue
		}
		filtered = append(filtered, attribute)
	}
	attributes = filtered

	// img src="data:image/…" -> cid:<md5(src)>@<md5(microtime)>
	if "img" == tag {
		if source, ok := tagAttributeValue(attributes, "src"); ok &&
			11 <= len(source) && "data:image/" == strings.ToLower(source[:11]) {
			hash := md5Hex(source) + "@" + b.idRight
			b.addDataURL(hash, source)
			setTagAttribute(&attributes, "src", "cid:"+hash)
		}
	}

	return attributes
}

// addDataURL is $aFoundDataURL[$sHash] = $sDataUrlString: keep the insertion
// order and collapse duplicate keys like the PHP array does.
func (b *htmlBuilder) addDataURL(hash, url string) {
	for index := range b.found.DataURLs {
		if b.found.DataURLs[index].ContentID == hash {
			b.found.DataURLs[index].URL = url
			return
		}
	}
	b.found.DataURLs = append(b.found.DataURLs, FoundDataURL{ContentID: hash, URL: url})
}

// writeAttributes is htmlAttrDumpOutput().
func (b *htmlBuilder) writeAttributes(attributes []html.Attribute) {
	for _, attribute := range attributes {
		name := strings.ToLower(attribute.Key)
		if "" == name {
			continue
		}
		b.out.WriteString(" ")
		b.out.WriteString(name)
		if _, boolean := booleanAttributes[name]; boolean {
			continue
		}
		b.out.WriteString(`="`)
		b.out.WriteString(escapeHTMLAttribute(attribute.Val))
		b.out.WriteString(`"`)
	}
}

// stylePropertyRegexp is '/'.\preg_quote($sCidName).'\\s*:\\s*[^;]+/i'.
func stylePropertyRegexp(name string) *regexp.Regexp {
	return mustRegexp(`(?i)` + regexpQuote(name) + `\s*:\s*[^;]+`)
}

// regexpQuote is preg_quote() for the property names BuildHtml() quotes: they
// are plain lowercase words, so only "-" needs escaping.
func regexpQuote(value string) string {
	return strings.ReplaceAll(value, "-", `\-`)
}

// styleURLName is strtolower(preg_replace('/([A-Z])/', '-\1', $sName)).
func styleURLName(name string) string {
	return strings.ToLower(styleURLCamelCaseRegexp.ReplaceAllString(name, "-$1"))
}

// readTagAttributes drains the attributes of the current tag token.
func readTagAttributes(tokenizer *html.Tokenizer, hasAttr bool) []html.Attribute {
	if !hasAttr {
		return nil
	}
	var attributes []html.Attribute
	for {
		key, value, more := tokenizer.TagAttr()
		attributes = append(attributes, html.Attribute{Key: string(key), Val: string(value)})
		if !more {
			return attributes
		}
	}
}

// tagAttributeValue is DOMElement::getAttribute().
func tagAttributeValue(attributes []html.Attribute, name string) (string, bool) {
	for _, attribute := range attributes {
		if strings.EqualFold(attribute.Key, name) {
			return attribute.Val, true
		}
	}
	return "", false
}

// hasTagAttribute reports whether the element carries the attribute.
func hasTagAttribute(attributes []html.Attribute, name string) bool {
	_, ok := tagAttributeValue(attributes, name)
	return ok
}

// takeTagAttribute removes the attribute and returns its value
// (DOMElement::removeAttribute() plus the value read before it).
func takeTagAttribute(attributes *[]html.Attribute, name string) (string, bool) {
	for index := range *attributes {
		if !strings.EqualFold((*attributes)[index].Key, name) {
			continue
		}
		value := (*attributes)[index].Val
		*attributes = append((*attributes)[:index], (*attributes)[index+1:]...)
		return value, true
	}
	return "", false
}

// setTagAttribute is DOMElement::setAttribute(): replace in place or append.
func setTagAttribute(attributes *[]html.Attribute, name, value string) {
	for index := range *attributes {
		if strings.EqualFold((*attributes)[index].Key, name) {
			(*attributes)[index].Val = value
			return
		}
	}
	*attributes = append(*attributes, html.Attribute{Key: name, Val: value})
}

// decodeOrderedObject is json_decode($sValue, true) for a flat object, keeping
// the key order of the JSON document (the order of the PHP array). A value that
// is not a cid string is skipped, like the PHP loop that would build a
// "url(cid:Array)" it can never match.
func decodeOrderedObject(raw string) [][2]string {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()

	token, err := decoder.Token()
	if nil != err || json.Delim('{') != token {
		return nil
	}

	var result [][2]string
	for {
		token, err = decoder.Token()
		if nil != err || json.Delim('}') == token {
			return result
		}
		key, ok := token.(string)
		if !ok {
			return result
		}

		var value any
		if err := decoder.Decode(&value); nil != err {
			return result
		}
		switch typed := value.(type) {
		case string:
			result = append(result, [2]string{key, typed})
		case json.Number:
			result = append(result, [2]string{key, typed.String()})
		}
	}
}

// isBlankText reports whether text is a whitespace node only (libxml's
// areBlanks()).
func isBlankText(text string) bool {
	for index := 0; index < len(text); index++ {
		switch text[index] {
		case ' ', '\t', '\n', '\r', '\f':
		default:
			return false
		}
	}
	return true
}

// escapeHTMLText is xmlEncodeEntitiesReentrant() for a text node.
func escapeHTMLText(value string) string {
	var builder strings.Builder
	builder.Grow(len(value))
	for index := 0; index < len(value); index++ {
		switch value[index] {
		case '&':
			builder.WriteString("&amp;")
		case '<':
			builder.WriteString("&lt;")
		case '>':
			builder.WriteString("&gt;")
		case '\r':
			builder.WriteString("&#13;")
		default:
			builder.WriteByte(value[index])
		}
	}
	return builder.String()
}

// escapeHTMLAttribute is xmlBufAttrSerializeTxtContent().
func escapeHTMLAttribute(value string) string {
	var builder strings.Builder
	builder.Grow(len(value))
	for index := 0; index < len(value); index++ {
		switch value[index] {
		case '&':
			builder.WriteString("&amp;")
		case '<':
			builder.WriteString("&lt;")
		case '>':
			builder.WriteString("&gt;")
		case '"':
			builder.WriteString("&quot;")
		case '\n':
			builder.WriteString("&#10;")
		case '\t':
			builder.WriteString("&#9;")
		case '\r':
			builder.WriteString("&#13;")
		default:
			builder.WriteByte(value[index])
		}
	}
	return builder.String()
}

// ConvertHTMLToPlain is MailSo\Base\HtmlUtils::ConvertHtmlToPlain().
func ConvertHTMLToPlain(text string) string {
	text = StripSpaces(text)

	text = plainHeadingOpenRegexp.ReplaceAllStringFunc(text, func(match string) string {
		level := plainHeadingOpenRegexp.FindStringSubmatch(match)[1]
		return "\n\n" + strings.Repeat("#", int(level[0]-'0')) + " "
	})

	text = plainCarriageRegexp.ReplaceAllString(text, "")
	text = plainNewlineTabRegexp.ReplaceAllString(text, " ")
	text = plainScriptRegexp.ReplaceAllString(text, "")
	text = plainHeadingCloseRegexp.ReplaceAllString(text, "\n\n")
	text = plainParagraphRegexp.ReplaceAllString(text, "\n\n\t")
	text = plainBreakRegexp.ReplaceAllString(text, "\n")
	text = plainBoldRegexp.ReplaceAllString(text, "$1")
	text = plainItalicRegexp.ReplaceAllString(text, "$1")
	text = plainListRegexp.ReplaceAllString(text, "\n\n")
	text = plainListItemRegexp.ReplaceAllString(text, "\n\t* ")
	text = plainLinkRegexp.ReplaceAllString(text, "$2 ($1)")
	text = plainRuleRegexp.ReplaceAllString(text, "\n------------------------------------\n")
	text = plainTableRegexp.ReplaceAllString(text, "\n")
	text = plainTableRowRegexp.ReplaceAllString(text, "\n")
	text = plainTableCellRegexp.ReplaceAllString(text, "\t$1\n")
	text = plainTableHeadRegexp.ReplaceAllString(text, "\t$1\n")

	text = plainDivRegexp.ReplaceAllString(text, "\n<div>")
	text = stripTags(text)
	text = plainBlankLineRegexp.ReplaceAllString(text, "\n")
	text = plainManyNewlineRegexp.ReplaceAllString(text, "\n\n")

	text = html.UnescapeString(text)

	// trim() only knows the ASCII whitespace; a decoded &nbsp; survives it.
	return strings.Trim(text, " \t\n\r\x00\x0b")
}

// stripTags is PHP's strip_tags($sValue, ''): remove every "<…>" span, and drop
// an unterminated tag together with the rest of the string.
func stripTags(value string) string {
	var builder strings.Builder
	builder.Grow(len(value))

	for index := 0; index < len(value); {
		if '<' != value[index] {
			builder.WriteByte(value[index])
			index++
			continue
		}
		end := strings.IndexByte(value[index:], '>')
		if 0 > end {
			break
		}
		index += end + 1
	}

	return builder.String()
}
