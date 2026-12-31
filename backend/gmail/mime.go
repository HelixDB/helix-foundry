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

// Added is the text raw, a draft as Raw gives it, holds under e's own body,
// "" for none: the message Google quotes under a reply, say. It is all a
// reader could see that e doesn't hold, in any part, hidden text, pictures
// and links whose address their words don't show among it; the same draft
// always gives the same text. ErrSender when raw isn't from the account from,
// and ErrDiffers when it isn't e otherwise: its recipients, with no Bcc, its
// subject and, first in every part, its body, spacing aside.
func (e Email) Added(raw []byte, from string) (string, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return "", ErrDiffers
	}
	senders, err := addressList(msg.Header, "From")
	switch {
	case err != nil:
		return "", ErrDiffers
	case len(senders) != 1 || !strings.EqualFold(senders[0], from):
		return "", ErrSender
	}
	for _, header := range []struct {
		name string
		want []string
	}{{"To", e.To}, {"Cc", e.CC}, {"Bcc", nil}} {
		got, err := addressList(msg.Header, header.name)
		if err != nil || !sameAddresses(got, header.want) {
			return "", ErrDiffers
		}
	}
	words := mime.WordDecoder{CharsetReader: charset.NewReaderLabel}
	subject, err := words.DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || spaced(subject) != spaced(e.Subject) || len(msg.Header["Subject"]) > 1 {
		return "", ErrDiffers
	}
	left := maxParts
	texts, err := partTexts(map[string][]string(msg.Header), msg.Body, 0, &left)
	if err != nil || len(texts) == 0 {
		return "", ErrDiffers
	}
	var added []string
	for _, text := range texts {
		rest, ok := after(text, e.Body)
		if !ok {
			return "", ErrDiffers
		}
		// The same words in the plain text and the HTML are shown once.
		if rest = strings.TrimSpace(rest); rest != "" && !slices.ContainsFunc(added, func(a string) bool { return SameText(a, rest) }) {
			added = append(added, rest)
		}
	}
	return strings.Join(added, "\n\n"), nil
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

// partTexts are the texts of a part and those it holds, in order: every one
// must be plain text or HTML, shown in place.
func partTexts(header map[string][]string, body io.Reader, depth int, left *int) ([]string, error) {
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
		var out []string
		for parts := multipart.NewReader(body, params["boundary"]); ; {
			part, err := parts.NextRawPart()
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			if err != nil {
				return nil, ErrDiffers
			}
			texts, err := partTexts(part.Header, part, depth+1, left)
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
		return []string{htmlText(string(text))}, nil
	}
	return []string{strings.ReplaceAll(string(text), "\r\n", "\n")}, nil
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
// show (a comment's condition, text a style makes).
func htmlText(source string) string {
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return "[unreadable]" // Never: Parse takes any text.
	}
	var b strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			b.WriteString(n.Data)
			return
		case html.CommentNode:
			if strings.Contains(n.Data, "[if") || strings.Contains(n.Data, "[endif") {
				b.WriteString(" [" + n.Data + "] ")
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
			if n.FirstChild != nil && strings.Contains(strings.ToLower(n.FirstChild.Data), "content") {
				b.WriteString(" [" + n.FirstChild.Data + "] ")
			}
			return
		case n.DataAtom == atom.Img:
			b.WriteString(" [picture] " + attr("alt") + " ")
			return
		case !block && !slices.Contains(inlineTags, n.DataAtom) || n.Namespace != "":
			b.WriteString(" [" + n.Data + "] " + attr("value") + " " + attr("placeholder") + " " + attr("alt") + " ")
		}
		from := b.Len()
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if href := attr("href"); href != "" && !shows(b.String()[from:], href) {
			b.WriteString(" <" + href + "> ")
		}
		if block {
			b.WriteString("\n")
		}
	}
	walk(doc)
	// A page's own line breaks are spaces, but no one here counts them.
	lines := strings.Split(b.String(), "\n")
	out := lines[:0]
	for _, line := range lines {
		if line = spaced(line); line != "" || len(out) > 0 && out[len(out)-1] != "" {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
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
