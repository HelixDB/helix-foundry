package connector

import (
	"bytes"
	"cmp"
	"html"
	"regexp"
	"strings"

	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"github.com/JohannesKaufmann/html-to-markdown/v2/marker"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/base"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/commonmark"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/strikethrough"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/table"
	xhtml "golang.org/x/net/html"
)

// Confluence's storage format is XHTML with its own ac: and ri: elements
// for macros, links and the like. confluenceMarkdown reads it as HTML,
// rewrites those elements into the HTML they stand for, and converts that
// to Markdown (html-to-markdown, with tables and strikethrough):
//   - the code and noformat macros are code blocks, in their language;
//   - the info, note, warning, tip, panel and quote macros, and an ADF
//     panel, are quotes, led by their title in bold when they have one;
//   - the expand macro is its title in bold, then its body;
//   - the status macro is its title, and the jira macro its issue's key;
//   - a link is its text (else the page, attachment or space it names),
//     linked when it names a URL; an emoticon is its emoji;
//   - a task list is a Markdown task list, of "[ ]" and "[x]" items;
//   - an image and a placeholder, which have no text, are left out;
//   - a date is its day;
//   - a table Markdown can't hold (a list in a cell, say) is a row a line,
//     its cells joined by " | ";
//   - any other macro or element keeps its body's text and drops its
//     parameters.
//
// Relative links are made absolute on site.

var (
	// confluenceCDATA is a CDATA section, which an HTML parser reads as a
	// comment: its text is escaped in its place first.
	confluenceCDATA = regexp.MustCompile(`(?s)<!\[CDATA\[(.*?)\]\]>`)
	// confluenceSelfClosing is an empty ac:, ri: or time element written
	// <x/>, which an HTML parser reads as left open: it is closed first.
	confluenceSelfClosing = regexp.MustCompile(`<((?:ac|ri):[a-z-]+|time)((?:\s[^<>]*?)?)\s*/>`)
	// confluenceEmptyQuote is a quote's blank line, which the converter
	// writes with a trailing space.
	confluenceEmptyQuote = regexp.MustCompile(`(?m)^(>+) +$`)
	// confluenceTaskMarks are a task's box while the converter runs, as
	// characters it doesn't escape, and as Markdown once it is done: the
	// converter escapes a "[" that leads text, which unmakes a task item.
	// A pipe in code is kept the same way: a backslash before it would show.
	confluenceTaskMarks = strings.NewReplacer(confluenceTaskOpen, "[ ]", confluenceTaskDone, "[x]", confluenceCodePipe, "|")
)

// A task's box, and a pipe in a cell's code, while the converter runs:
// private-use characters, which no page's text has a reason to hold.
const (
	confluenceTaskOpen = "\ue000"
	confluenceTaskDone = "\ue001"
	confluenceCodePipe = "\ue002"
)

// confluenceQuoteMacros are the macros that become quotes.
var confluenceQuoteMacros = map[string]bool{"info": true, "note": true, "warning": true, "tip": true, "panel": true, "quote": true,
	"success": true, "error": true}

func confluenceMarkdown(storage, site string) (string, error) {
	storage = confluenceCDATA.ReplaceAllStringFunc(storage, func(m string) string {
		return html.EscapeString(confluenceCDATA.FindStringSubmatch(m)[1])
	})
	storage = confluenceSelfClosing.ReplaceAllString(storage, "<$1$2></$1>")
	doc, err := xhtml.Parse(strings.NewReader(storage))
	if err != nil {
		return "", err
	}
	confluenceRewrite(doc)
	conv := converter.NewConverter(converter.WithPlugins(base.NewBasePlugin(), commonmark.NewCommonmarkPlugin(),
		table.NewTablePlugin(), strikethrough.NewStrikethroughPlugin()))
	// Ahead of the table plugin's own fallback, which runs cells together.
	conv.Register.Renderer(confluenceRow, converter.PriorityEarly)
	out, err := conv.ConvertNode(doc, converter.WithDomain(site))
	return confluenceTaskMarks.Replace(confluenceEmptyQuote.ReplaceAllString(string(out), "$1")), err
}

// confluenceRow writes a row of a table the table plugin gave up on; the rows
// of a Markdown table never come here.
func confluenceRow(ctx converter.Context, w converter.Writer, n *xhtml.Node) converter.RenderStatus {
	if n.Data != "tr" {
		return converter.RenderTryNext
	}
	var cells []string
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Data != "td" && c.Data != "th" {
			continue
		}
		// A code block or a table inside the cell needs its own lines.
		own := confluenceOwnLines(c)
		if !own {
			confluenceFlatten(c)
		}
		var b bytes.Buffer
		ctx.RenderNodes(ctx, &b, c)
		cell := strings.TrimSpace(b.String())
		if own {
			cell = "\n\n" + cell + "\n\n"
		} else {
			// A pipe is marked so it is no cell's end. Text still carries the
			// converter's escape byte before one; a list's no longer does.
			cell = strings.ReplaceAll(cell, "<!--THE END-->", "") // the converter's, between two lists
			cell = strings.ReplaceAll(strings.Join(strings.Fields(cell), " "), string(marker.MarkerEscaping)+"|", "|")
			cell = strings.ReplaceAll(cell, "|", `\|`)
		}
		cells = append(cells, cell)
	}
	if line := strings.Join(cells, " | "); strings.Trim(line, " |") != "" {
		_, _ = w.WriteString("\n\n" + line + "\n\n")
	}
	return converter.RenderSuccess
}

// confluenceOwnLines reports whether n holds a code block or a table.
func confluenceOwnLines(n *xhtml.Node) bool {
	for c := range n.Descendants() {
		if c.Type == xhtml.ElementNode && (c.Data == "pre" || c.Data == "table") {
			return true
		}
	}
	return false
}

// confluenceFlatten readies a cell for one line: a heading or a quote in it is
// plain text, as its mark would take the whole row, and a pipe in code is
// told from one in text.
func confluenceFlatten(cell *xhtml.Node) {
	for n := range cell.Descendants() {
		switch n.Data {
		case "h1", "h2", "h3", "h4", "h5", "h6", "blockquote":
			n.Data = "div"
		case "code", "var", "samp", "kbd", "tt":
			for t := range n.Descendants() {
				if t.Type == xhtml.TextNode {
					t.Data = strings.ReplaceAll(t.Data, "|", confluenceCodePipe)
				}
			}
		}
	}
}

// confluenceRewrite replaces every ac:, ri: and time element under n with the
// HTML it stands for, rewriting what that holds in turn.
func confluenceRewrite(n *xhtml.Node) {
	for c := n.FirstChild; c != nil; {
		if c.Type != xhtml.ElementNode || c.Data != "time" && !strings.Contains(c.Data, ":") {
			confluenceRewrite(c)
			c = c.NextSibling
			continue
		}
		with := confluenceReplace(c)
		for _, r := range with {
			n.InsertBefore(r, c)
		}
		next := c.NextSibling
		n.RemoveChild(c)
		if len(with) > 0 {
			c = with[0]
		} else {
			c = next
		}
	}
}

// confluenceReplace is what an ac:, ri: or time element stands for: new nodes,
// or its own children taken out of it. Never the element itself.
func confluenceReplace(n *xhtml.Node) []*xhtml.Node {
	switch n.Data {
	case "time": // a date's day is only in its datetime attribute
		if day := confluenceAttr(n, "datetime"); n.FirstChild == nil && day != "" {
			return []*xhtml.Node{confluenceText(day)}
		}
		return confluenceChildren(n)
	case "ac:structured-macro", "ac:macro":
		return confluenceMacro(n)
	case "ac:adf-node":
		if confluenceAttr(n, "type") == "panel" {
			return []*xhtml.Node{confluenceElement("blockquote", nil, confluenceChildren(confluenceChild(n, "ac:adf-content"))...)}
		}
		return confluenceChildren(n)
	case "ac:link":
		return confluenceLink(n)
	case "ac:emoticon":
		return []*xhtml.Node{confluenceText(confluenceEmoji(n))}
	case "ac:task-list":
		var items []*xhtml.Node
		for _, task := range confluenceChildrenNamed(n, "ac:task") {
			mark := confluenceTaskOpen + " "
			if strings.TrimSpace(confluenceTextOf(confluenceChild(task, "ac:task-status"))) == "complete" {
				mark = confluenceTaskDone + " "
			}
			body := append([]*xhtml.Node{confluenceText(mark)}, confluenceChildren(confluenceChild(task, "ac:task-body"))...)
			items = append(items, confluenceElement("li", nil, body...))
		}
		return []*xhtml.Node{confluenceElement("ul", nil, items...)}
	case "ac:image", "ac:placeholder", "ac:parameter", "ac:adf-attribute", "ac:adf-fallback", "ac:task-id", "ac:task-status",
		"ac:task-uuid":
		return nil
	}
	if strings.HasPrefix(n.Data, "ri:") {
		return nil
	}
	return confluenceChildren(n)
}

// confluenceMacro is a structured macro's HTML.
func confluenceMacro(n *xhtml.Node) []*xhtml.Node {
	name := confluenceAttr(n, "ac:name")
	rich := confluenceChild(n, "ac:rich-text-body")
	switch {
	case name == "code" || name == "noformat":
		code := confluenceText(confluenceTextOf(confluenceChild(n, "ac:plain-text-body")))
		var attrs []xhtml.Attribute
		if lang := confluenceParameter(n, "language"); lang != "" {
			attrs = []xhtml.Attribute{{Key: "class", Val: "language-" + lang}}
		}
		return []*xhtml.Node{confluenceElement("pre", nil, confluenceElement("code", attrs, code))}
	case confluenceQuoteMacros[name]:
		return []*xhtml.Node{confluenceElement("blockquote", nil, confluenceTitled(confluenceParameter(n, "title"), rich)...)}
	case name == "expand":
		return confluenceTitled(confluenceParameter(n, "title"), rich)
	case name == "status":
		return []*xhtml.Node{confluenceText(confluenceParameter(n, "title"))}
	case name == "jira":
		return []*xhtml.Node{confluenceText(confluenceParameter(n, "key"))}
	case rich != nil:
		return confluenceChildren(rich)
	}
	if plain := confluenceChild(n, "ac:plain-text-body"); plain != nil {
		return []*xhtml.Node{confluenceElement("p", nil, confluenceText(confluenceTextOf(plain)))}
	}
	return nil
}

// confluenceTitled is a body's nodes led by its title in bold, when it has one.
func confluenceTitled(title string, body *xhtml.Node) []*xhtml.Node {
	nodes := confluenceChildren(body)
	if title = strings.TrimSpace(title); title != "" {
		nodes = append([]*xhtml.Node{confluenceElement("p", nil, confluenceElement("strong", nil, confluenceText(title)))}, nodes...)
	}
	return nodes
}

// confluenceLink is a link's text: its body, else what it links to; an
// anchor to the URL when it names one.
func confluenceLink(n *xhtml.Node) []*xhtml.Node {
	var text, href string
	for _, body := range []string{"ac:link-body", "ac:plain-text-link-body"} {
		text = cmp.Or(text, strings.TrimSpace(confluenceTextOf(confluenceChild(n, body))))
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		var named string
		switch c.Data {
		case "ri:page", "ri:blogpost":
			named = confluenceAttr(c, "ri:content-title")
		case "ri:attachment":
			named = confluenceAttr(c, "ri:filename")
		case "ri:space":
			named = confluenceAttr(c, "ri:space-key")
		case "ri:user":
			named = "@" + cmp.Or(confluenceAttr(c, "ri:account-id"), "user")
		case "ri:url":
			href = confluenceAttr(c, "ri:value")
			named = href
		}
		text = cmp.Or(text, named)
	}
	switch {
	case text == "":
		return nil
	case href != "":
		return []*xhtml.Node{confluenceElement("a", []xhtml.Attribute{{Key: "href", Val: href}}, confluenceText(text))}
	}
	return []*xhtml.Node{confluenceText(text)}
}

// confluenceEmoji is an emoticon's emoji, else its name between colons.
func confluenceEmoji(n *xhtml.Node) string {
	if e := confluenceAttr(n, "ac:emoji-fallback"); e != "" {
		return e
	}
	if name := confluenceAttr(n, "ac:name"); name != "" {
		return ":" + name + ":"
	}
	return ""
}

// confluenceParameter is a macro's parameter's text.
func confluenceParameter(n *xhtml.Node, name string) string {
	for _, p := range confluenceChildrenNamed(n, "ac:parameter") {
		if confluenceAttr(p, "ac:name") == name {
			return strings.TrimSpace(confluenceTextOf(p))
		}
	}
	return ""
}

func confluenceAttr(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// confluenceChild is n's first child element named name; nil for none or a nil n.
func confluenceChild(n *xhtml.Node, name string) *xhtml.Node {
	if n == nil {
		return nil
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode && c.Data == name {
			return c
		}
	}
	return nil
}

func confluenceChildrenNamed(n *xhtml.Node, name string) []*xhtml.Node {
	var out []*xhtml.Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode && c.Data == name {
			out = append(out, c)
		}
	}
	return out
}

// confluenceChildren takes n's children out of it; none for a nil n.
func confluenceChildren(n *xhtml.Node) []*xhtml.Node {
	if n == nil {
		return nil
	}
	var out []*xhtml.Node
	for c := n.FirstChild; c != nil; c = n.FirstChild {
		n.RemoveChild(c)
		out = append(out, c)
	}
	return out
}

// confluenceTextOf is the text n holds; "" for a nil n.
func confluenceTextOf(n *xhtml.Node) string {
	if n == nil {
		return ""
	}
	if n.Type == xhtml.TextNode {
		return n.Data
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(confluenceTextOf(c))
	}
	return b.String()
}

func confluenceText(s string) *xhtml.Node { return &xhtml.Node{Type: xhtml.TextNode, Data: s} }

func confluenceElement(tag string, attrs []xhtml.Attribute, children ...*xhtml.Node) *xhtml.Node {
	n := &xhtml.Node{Type: xhtml.ElementNode, Data: tag, Attr: attrs}
	for _, c := range children {
		n.AppendChild(c)
	}
	return n
}
