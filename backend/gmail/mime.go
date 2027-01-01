package gmail

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

// What a draft in the person's Gmail says is read before it is sent, from the
// MIME message itself: the person pressed Send on a card, and nothing but
// what it showed may go.

var (
	// ErrDiffers is a draft that isn't the email it was made from: another
	// recipient, subject or text, or a part that isn't text.
	ErrDiffers = errors.New("gmail: the draft isn't the email it was made from")
	// ErrSender is a draft from another address than the account's own.
	ErrSender = errors.New("gmail: the draft is from another address")
)

// maxParts bounds the parts of a message, and maxDepth how deep they nest.
const (
	maxParts = 20
	maxDepth = 5
)

// Added is what a draft holds under its own body.
type Added struct {
	// Text is all a reader could see of it, in any part, "" for nothing:
	// hidden text, pictures and links whose address their words don't show
	// among it. The same draft always gives the same text.
	Text string
	// Quote is set when it is Gmail's quote of one message and nothing more.
	Quote *Quote
}

// Quote is the message Gmail quotes under a reply: From is the address its
// line, "On … <address> wrote:", names, and Text what follows that line in
// the plain part. The HTML part holds the message as it was formatted, which
// may show more: pictures, and where its links go.
type Quote struct{ From, Text string }

// Both print as what they are, never what they say.
func (Added) String() string   { return "gmail added text" }
func (Added) GoString() string { return "gmail added text" }
func (Quote) String() string   { return "gmail quote" }
func (Quote) GoString() string { return "gmail quote" }

// Added is what raw, a draft as Raw gives it, holds under e's own body.
// ErrSender when raw isn't from the account from, and ErrDiffers when it
// isn't e otherwise: its recipients, with no Bcc, its subject and, first in
// every part, its body, spacing aside.
func (e Email) Added(raw []byte, from string) (Added, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return Added{}, ErrDiffers
	}
	senders, err := addressList(msg.Header, "From")
	switch {
	case err != nil:
		return Added{}, ErrDiffers
	case len(senders) != 1 || !strings.EqualFold(senders[0], from):
		return Added{}, ErrSender
	}
	for _, header := range []struct {
		name string
		want []string
	}{{"To", e.To}, {"Cc", e.CC}, {"Bcc", nil}} {
		got, err := addressList(msg.Header, header.name)
		if err != nil || !sameAddresses(got, header.want) {
			return Added{}, ErrDiffers
		}
	}
	words := mime.WordDecoder{CharsetReader: charset.NewReaderLabel}
	subject, err := words.DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || spaced(subject) != spaced(e.Subject) || len(msg.Header["Subject"]) > 1 {
		return Added{}, ErrDiffers
	}
	left := maxParts
	parts, err := textParts(map[string][]string(msg.Header), msg.Body, 0, &left)
	if err != nil || len(parts) == 0 {
		return Added{}, ErrDiffers
	}
	var added []string
	for _, p := range parts {
		rest, ok := after(p.text, e.Body)
		if !ok {
			return Added{}, ErrDiffers
		}
		// The same words in the plain text and the HTML are shown once.
		if rest = strings.TrimSpace(rest); rest != "" && !slices.ContainsFunc(added, func(a string) bool { return SameText(a, rest) }) {
			added = append(added, rest)
		}
	}
	return Added{Text: strings.Join(added, "\n\n"), Quote: quoteUnder(e.Body, parts)}, nil
}

// quoteLine is the line Gmail writes over a message it quotes, up to "wrote:"
// and with every run of space as one: when the message was sent, then who
// sent it. Gmail may write the day first, leave out AM and PM, or say "at".
var quoteLine = regexp.MustCompile(`^(On [A-Z][a-z]{2}, (?:[A-Z][a-z]{2} \d{1,2}|\d{1,2} [A-Z][a-z]{2,3}),? \d{4},? (?:at )?\d{1,2}:\d{2}(?: ?[AP]M)?,? [^<>]{0,200})< ?([^<> ]+) ?>$`)

// quoteUnder is Gmail's quote of a message, when that is all parts hold under
// body: in the plain part its line, then the message; in the HTML part, when
// there is one, the same line, then the message in one quote, last. Nil for
// anything else: another language's line, another order, a word between, or
// HTML alone, whose quote nothing would say the words of.
func quoteUnder(body string, parts []part) *Quote {
	if len(parts) > 2 || len(parts) == 2 && parts[0].html == parts[1].html {
		return nil
	}
	var quote *Quote
	var line []string
	for _, p := range parts {
		above := p.text
		if p.html {
			above = p.aboveQuote
		}
		rest, _ := after(above, body)
		head, text, _ := strings.Cut(rest, "wrote:")
		found := quoteLine.FindStringSubmatch(spaced(head))
		switch {
		case found == nil, line != nil && !slices.Equal(found[1:], line), p.html && spaced(text) != "":
			return nil
		case !p.html:
			quote = &Quote{From: found[2], Text: text}
		}
		line = found[1:]
	}
	return quote
}

// SameText reports whether two texts say the same, spacing and the marks of
// a quoted line aside.
func SameText(a, b string) bool { return spaced(unquoted(a)) == spaced(unquoted(b)) }

// spaced is s with every run of space as one.
func spaced(s string) string { return strings.Join(strings.Fields(s), " ") }

// unquoted is s without the marks each line of a quoted message starts with.
func unquoted(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimLeft(line, "> \t")
	}
	return strings.Join(lines, "\n")
}

// after is what of text follows body, when text starts with body's words.
func after(text, body string) (string, bool) {
	rest := text
	for _, word := range strings.Fields(body) {
		// The first word of what is left, whole: "ten" doesn't start "tenfold".
		rest = strings.TrimSpace(rest)
		end := strings.IndexFunc(rest, unicode.IsSpace)
		if end < 0 {
			end = len(rest)
		}
		if rest[:end] != word {
			return "", false
		}
		rest = rest[end:]
	}
	return rest, true
}

// addressList is a header's plain addresses, none for one that isn't there.
func addressList(h mail.Header, name string) ([]string, error) {
	var out []string
	for _, line := range h[name] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		list, err := (&mail.AddressParser{WordDecoder: &mime.WordDecoder{CharsetReader: charset.NewReaderLabel}}).ParseList(line)
		if err != nil {
			return nil, err
		}
		for _, a := range list {
			out = append(out, a.Address)
		}
	}
	return out, nil
}

// sameAddresses reports whether a and b name the same addresses, in any
// order and case.
func sameAddresses(a, b []string) bool {
	set := func(list []string) []string {
		out := make([]string, len(list))
		for i, address := range list {
			out[i] = strings.ToLower(address)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(set(a), set(b))
}

// part is one text of a message, as a reader could see it.
type part struct {
	text string
	html bool
	// aboveQuote is what HTML shows before Gmail's quote of a message, when
	// the quote is its only one, and last: nothing shows after it. "" otherwise.
	aboveQuote string
}

// textParts are the texts of a part and those it holds, in order: every one
// must be plain text or HTML, shown in place.
func textParts(header map[string][]string, body io.Reader, depth int, left *int) ([]part, error) {
	if *left--; *left < 0 || depth > maxDepth {
		return nil, ErrDiffers
	}
	get := func(name string) string {
		if values := header[name]; len(values) > 0 {
			return values[0]
		}
		return ""
	}
	mediaType, params := "text/plain", map[string]string{}
	if ct := get("Content-Type"); ct != "" {
		var err error
		if mediaType, params, err = mime.ParseMediaType(ct); err != nil {
			return nil, ErrDiffers
		}
	}
	if shown := get("Content-Disposition"); shown != "" {
		if disposition, _, err := mime.ParseMediaType(shown); err != nil || disposition != "inline" {
			return nil, ErrDiffers
		}
	}
	if strings.HasPrefix(mediaType, "multipart/") {
		var out []part
		for parts := multipart.NewReader(body, params["boundary"]); ; {
			next, err := parts.NextRawPart()
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			if err != nil {
				return nil, ErrDiffers
			}
			texts, err := textParts(next.Header, next, depth+1, left)
			if err != nil {
				return nil, err
			}
			out = append(out, texts...)
		}
	}
	if mediaType != "text/plain" && mediaType != "text/html" {
		return nil, ErrDiffers
	}
	switch strings.ToLower(strings.TrimSpace(get("Content-Transfer-Encoding"))) {
	case "quoted-printable":
		body = quotedprintable.NewReader(body)
	case "base64":
		body = base64.NewDecoder(base64.StdEncoding, body)
	case "", "7bit", "8bit", "binary":
	default:
		return nil, ErrDiffers
	}
	label := params["charset"]
	if label == "" {
		label = "utf-8"
	}
	decoded, err := charset.NewReaderLabel(label, body)
	if err != nil {
		return nil, ErrDiffers
	}
	text, err := io.ReadAll(decoded)
	if err != nil {
		return nil, ErrDiffers
	}
	if mediaType == "text/html" {
		shown, aboveQuote := htmlText(string(text))
		return []part{{text: shown, html: true, aboveQuote: aboveQuote}}, nil
	}
	return []part{{text: strings.ReplaceAll(string(text), "\r\n", "\n")}}, nil
}

// inlineTags are the elements of an email that show their text and nothing
// else, and blockTags those that start a line of their own. Any other element
// may show something of its own, so it is named in the text.
var (
	inlineTags = []atom.Atom{atom.Html, atom.Head, atom.Body, atom.Meta, atom.A, atom.B, atom.Strong, atom.I, atom.Em, atom.U, atom.S, atom.Strike, atom.Del, atom.Ins,
		atom.Span, atom.Font, atom.Small, atom.Big, atom.Sub, atom.Sup, atom.Code, atom.Tt, atom.Kbd, atom.Samp, atom.Mark, atom.Abbr, atom.Cite, atom.Q, atom.Wbr,
		atom.Label, atom.Time, atom.Colgroup, atom.Col}
	blockTags = []atom.Atom{atom.Title, atom.Div, atom.P, atom.Br, atom.Hr, atom.Blockquote, atom.Pre, atom.Ul, atom.Ol, atom.Li, atom.Dl, atom.Dt, atom.Dd,
		atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Table, atom.Caption, atom.Thead, atom.Tbody, atom.Tfoot, atom.Tr, atom.Td, atom.Th, atom.Center,
		atom.Address, atom.Section, atom.Article, atom.Header, atom.Footer, atom.Main, atom.Aside, atom.Nav, atom.Figure, atom.Figcaption}
)

// htmlText is all an HTML part could show anyone, as plain text: its text,
// whether or not its styles hide it, "[picture]" for a picture, a link's
// address after words that don't show it, and what only some mail programs
// show (a comment's condition, text a style makes). aboveQuote is part's.
func htmlText(source string) (text, aboveQuote string) {
	// No mail program runs scripts, so each reads what noscript holds.
	doc, err := html.ParseWithOptions(strings.NewReader(source), html.ParseOptionEnableScripting(false))
	if err != nil {
		return "[unreadable]", "" // Never: Parse takes any text.
	}
	var b strings.Builder
	// Gmail's quotes, the outermost alone: how many, whether the walk is in
	// one, and where the last starts and ends in b. reaches is that something
	// in one may show text outside it: a style, or a comment some programs
	// read as HTML.
	var quotes, start, end int
	var quoted, reaches bool
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			b.WriteString(n.Data)
			return
		case html.CommentNode:
			if strings.Contains(n.Data, "[if") || strings.Contains(n.Data, "[endif") {
				b.WriteString(" [" + n.Data + "] ")
				reaches = reaches || quoted
			}
			return
		case html.ElementNode:
		default:
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
			return
		}
		attr := func(name string) string {
			for _, a := range n.Attr {
				if a.Namespace == "" && a.Key == name {
					return strings.TrimSpace(a.Val)
				}
			}
			return ""
		}
		block := slices.Contains(blockTags, n.DataAtom)
		if block {
			b.WriteString("\n")
		}
		if attr("background") != "" || strings.Contains(strings.ToLower(attr("style")), "url(") {
			b.WriteString(" [picture] ")
		}
		switch {
		case n.DataAtom == atom.Style:
			if n.FirstChild == nil {
				return
			}
			css := strings.ToLower(n.FirstChild.Data)
			if strings.Contains(css, "content") {
				b.WriteString(" [" + n.FirstChild.Data + "] ")
			}
			// Written in escapes, or kept elsewhere, it can't be told.
			reaches = reaches || quoted && (strings.Contains(css, "content") || strings.Contains(css, "@import") || strings.Contains(css, `\`))
			return
		case n.DataAtom == atom.Img:
			b.WriteString(" [picture] " + attr("alt") + " ")
			return
		case !block && !slices.Contains(inlineTags, n.DataAtom) || n.Namespace != "":
			b.WriteString(" [" + n.Data + "] " + attr("value") + " " + attr("placeholder") + " " + attr("alt") + " ")
		}
		reaches = reaches || quoted && n.DataAtom == atom.Link
		from := b.Len()
		outermost := !quoted && n.DataAtom == atom.Blockquote && slices.Contains(strings.Fields(attr("class")), "gmail_quote")
		if outermost {
			quotes, start, quoted = quotes+1, from, true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if outermost {
			end, quoted = b.Len(), false
		}
		if href := attr("href"); href != "" && !shows(b.String()[from:], href) {
			b.WriteString(" <" + href + "> ")
		}
		if block {
			b.WriteString("\n")
		}
	}
	walk(doc)
	if all := b.String(); quotes == 1 && !reaches && strings.TrimSpace(all[end:]) == "" {
		aboveQuote = all[:start]
	}
	// A page's own line breaks are spaces, but no one here counts them.
	lines := strings.Split(b.String(), "\n")
	out := lines[:0]
	for _, line := range lines {
		if line = spaced(line); line != "" || len(out) > 0 && out[len(out)-1] != "" {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n"), aboveQuote
}

// shows reports whether a link's words hold the address it goes to, which
// may be written without its scheme.
func shows(words, href string) bool {
	bare := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		for _, scheme := range []string{"https://", "http://", "mailto:"} {
			s = strings.TrimPrefix(s, scheme)
		}
		return strings.TrimSuffix(s, "/")
	}
	if u, err := url.Parse(href); err != nil || u.User != nil {
		return false
	}
	return bare(words) == bare(href)
}
