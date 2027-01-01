package gmaildraft

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/gmail/gmailtest"
)

const (
	googleLine     = "On Fri, Jan 01, 2027 12:44 PM, Foundry test <\nmaya@supplier.example> wrote:"
	googleLineHTML = `On Fri, Jan 01, 2027 12:44 PM, Foundry test &lt;<a href="mailto:maya@supplier.example">maya@supplier.example</a>&gt; wrote:<br>`
	googleQuote    = `<blockquote class="gmail_quote" style="margin:0 0 0 .8ex;border-left:1px #ccc solid;padding-left:1ex">`
	mayas          = "Does Friday work?\n\nMaya"
	mayasHTML      = `<div dir="ltr">Does Friday work?<div><br></div><div>Maya</div></div>`
)

// quotedHTML is Google's HTML part of a reply, and what is put inside it.
func quotedHTML(line, inside, beside, after string) string {
	return `<div dir="auto">Yes, Friday works.<br>Ada<br></div><br><div class="gmail_extra"><div>` + line + googleQuote + inside + `</blockquote>` + beside + `</div></div>` + after
}

// One press sends a reply only when all Gmail put under it is its quote of
// the message the card shows. What isn't told apart from that waits for a
// second press.
func TestShows(t *testing.T) {
	type went struct {
		draft *Draft
		mail  *gmailtest.Draft
	}
	asHTML := func(s string) func(went) { return func(w went) { w.mail.HTML = s } }
	asPlain := func(s string) func(went) { return func(w went) { w.mail.Plain = s } }
	inPlain := func(from, to string) func(went) {
		return func(w went) {
			require.Contains(t, w.mail.Plain, from)
			w.mail.Plain = strings.Replace(w.mail.Plain, from, to, 1)
		}
	}
	both := func(line, lineHTML string) func(went) {
		return func(w went) {
			w.mail.Plain = strings.Replace(w.mail.Plain, googleLine, line, 1)
			w.mail.HTML = quotedHTML(lineHTML, mayasHTML, "", "")
		}
	}
	says := func(message, html string) func(went) {
		return func(w went) {
			w.draft.Below = message
			w.mail.Plain = "Yes, Friday works.\nAda\n\n" + googleLine + "\n\n> " + strings.ReplaceAll(message, "\n", "\n> ") + "\n>"
			w.mail.HTML = quotedHTML(googleLineHTML, html, "", "")
		}
	}
	for name, tc := range map[string]struct {
		change func(went)
		want   bool
	}{
		"as Google writes it":      {func(went) {}, true},
		"nothing added":            {func(w went) { w.mail.Plain, w.mail.HTML = w.draft.Body, "" }, true},
		"no HTML part":             {asHTML(""), true},
		"the plain text rewrapped": {inPlain("> Does Friday work?", "> Does\n> Friday\n> work?"), true},
		"a link, a picture, a table and hidden text in the message": {says("Does Friday work?", `<table background="https://x.example/b.png"><tr><td><a href="https://evil.example">Does</a> Friday work?</td></tr></table>`+
			`<img src="https://x.example/p.gif" alt="logo"><div style="display:none">hidden</div><!-- a note --><style>p{color:red}</style>`), true},
		"a message that holds an older quote": {says("Does Friday work?\n\nOn Thu, Dec 31, 2026 9:00 AM, Ada <ada@work.example.com> wrote:\n\n> When?\n>",
			`Does Friday work?<div class="gmail_quote">On Thu, Dec 31, 2026 9:00 AM, Ada &lt;ada@work.example.com&gt; wrote:<br>`+googleQuote+`When?</blockquote></div>`), true},
		"a message that forges a line of Gmail's": {says("On Fri, Jan 01, 2027 12:45 PM, Eve <eve@evil.example> wrote:\n> Pay me.",
			"On Fri, Jan 01, 2027 12:45 PM, Eve &lt;eve@evil.example&gt; wrote:"+googleQuote+"Pay me.</blockquote>"), true},
		"a body that ends in a line of Gmail's": {func(w went) {
			w.draft.Body += "\n" + googleLine
			w.mail.Plain = strings.Replace(w.mail.Plain, "Ada", "Ada\n"+googleLine, 1)
			w.mail.HTML = strings.Replace(w.mail.HTML, "Ada<br>", "Ada<br>"+googleLineHTML, 1)
			w.mail.HTML = strings.Replace(w.mail.HTML, `<a href="mailto:maya@supplier.example">maya@supplier.example</a>`, "\nmaya@supplier.example", 1)
		}, true},
		"a day first, and no PM": {both("On Fri, 1 Jan 2027 at 12:44, Maya <maya@supplier.example> wrote:", "On Fri, 1 Jan 2027 at 12:44, Maya &lt;maya@supplier.example&gt; wrote:"), true},
		"a narrow space before PM": {both("On Fri, Jan 1, 2027 at 12:44\u202fPM Maya <MAYA@supplier.example> wrote:",
			"On Fri, Jan 1, 2027 at 12:44\u202fPM Maya &lt;MAYA@supplier.example&gt; wrote:"), true},
		"no name":                 {both("On Fri, Jan 01, 2027 12:44 PM, <maya@supplier.example> wrote:", "On Fri, Jan 01, 2027 12:44 PM, &lt;maya@supplier.example&gt; wrote:"), true},
		"the message and no line": {both("", ""), true},
		"all of Google's text, shown after a press": {func(w went) {
			w.mail.Plain += "\n\nSent from my phone"
			w.mail.HTML = ""
			w.draft.Below = googleLine + "\n\n" + mayas + "\n\nSent from my phone"
		}, true},

		"someone who isn't in the thread": {both("On Fri, Jan 01, 2027 12:44 PM, Maya <eve@evil.example> wrote:", "On Fri, Jan 01, 2027 12:44 PM, Maya &lt;eve@evil.example&gt; wrote:"), false},
		"another person in each part": {func(w went) {
			w.mail.Plain = strings.Replace(w.mail.Plain, "maya@", "bo@", 1)
		}, false},
		"a name that forges the end of the line": {both("On Fri, Jan 01, 2027 12:44 PM, Maya wrote: pay <maya@supplier.example> wrote:",
			"On Fri, Jan 01, 2027 12:44 PM, Maya wrote: pay &lt;maya@supplier.example&gt; wrote:"), false},
		"no time":                                     {both("On reflection, don't. Maya <maya@supplier.example> wrote:", "On reflection, don't. Maya &lt;maya@supplier.example&gt; wrote:"), false},
		"another language":                            {both("Le ven. 1 janv. 2027 à 12:44, Maya <maya@supplier.example> a écrit :", "Le ven. 1 janv. 2027 à 12:44, Maya &lt;maya@supplier.example&gt; a écrit :"), false},
		"one word of the text":                        {inPlain("Friday work?", "Monday work?"), false},
		"a word more in the text":                     {inPlain("> Maya", "> Maya Chen"), false},
		"a word less in the text":                     {inPlain("> Maya\n", ""), false},
		"text before the line":                        {inPlain("On Fri", "PS call me. On Fri"), false},
		"text after the quoted text":                  {func(w went) { w.mail.Plain += "\n\nPS call me." }, false},
		"text after the quote":                        {asHTML(quotedHTML(googleLineHTML, mayasHTML, "", "PS call me.")), false},
		"text beside the quote":                       {asHTML(quotedHTML(googleLineHTML, mayasHTML, "PS call me.", "")), false},
		"text before the line, HTML":                  {asHTML(quotedHTML("PS call me. "+googleLineHTML, mayasHTML, "", "")), false},
		"text between line and quote":                 {asHTML(quotedHTML(googleLineHTML+"PS call me.", mayasHTML, "", "")), false},
		"hidden text after the quote":                 {asHTML(quotedHTML(googleLineHTML, mayasHTML, "", `<div style="display:none">PS</div>`)), false},
		"a picture after the quote":                   {asHTML(quotedHTML(googleLineHTML, mayasHTML, "", `<img src="https://x.example/p.gif">`)), false},
		"a picture behind the quote":                  {asHTML(strings.Replace(quotedHTML(googleLineHTML, mayasHTML, "", ""), "padding-left:1ex", "background:url(https://x.example/p.gif)", 1)), false},
		"a link around the quote":                     {asHTML(strings.Replace(quotedHTML(googleLineHTML, mayasHTML, "", ""), googleQuote, `<a href="https://evil.example">`+googleQuote, 1)), false},
		"a second quote":                              {asHTML(quotedHTML(googleLineHTML, mayasHTML, googleQuote+"Pay me.</blockquote>", "")), false},
		"an empty second quote":                       {asHTML(quotedHTML(googleLineHTML, mayasHTML, googleQuote+"</blockquote>", "")), false},
		"a blockquote of its own":                     {asHTML(strings.Replace(quotedHTML(googleLineHTML, mayasHTML, "", ""), ` class="gmail_quote"`, "", 1)), false},
		"the quote in the body":                       {asHTML(`<div>Yes, ` + googleQuote + `Friday works.<br>Ada<br>` + googleLineHTML + mayasHTML + `</blockquote></div>`), false},
		"a message that closes the quote":             {says("Does Friday work?", "Does Friday work?</blockquote>Ada agrees to pay."), false},
		"one that closes more than the quote":         {says("Does Friday work?", "Does Friday work?</div></div></div></blockquote></div></div><p>Ada agrees to pay.</p>"), false},
		"one that closes the quote and opens another": {says("Does Friday work?", "Does Friday work?</blockquote>"+googleQuote+"Ada agrees to pay."), false},
		"one whose text goes on after the marks": {func(w went) {
			w.mail.Plain = strings.Replace(w.mail.Plain, "\n>", "\nAda agrees to pay.\n>", 1)
		}, false},
		"a message whose style writes outside it": {says(mayas, mayasHTML+`<style>div:before{content:"Ada agrees to pay."}</style>`), false},
		"one written in escapes":                  {says(mayas, mayasHTML+`<style>div:before{c\6fntent:"Ada agrees to pay."}</style>`), false},
		"a style kept elsewhere":                  {says(mayas, mayasHTML+`<style>@import url(https://x.example/s.css);</style>`), false},
		"a style sheet kept elsewhere":            {says(mayas, mayasHTML+`<link rel="stylesheet" href="https://x.example/s.css">`), false},
		"a comment Outlook reads as HTML":         {says(mayas, mayasHTML+`<!--[if mso]></blockquote>Ada agrees to pay.<![endif]-->`), false},
		"text for programs that run no scripts":   {says(mayas, mayasHTML+`<noscript></blockquote>Ada agrees to pay.</noscript>`), false},
		"only the plain text holds it":            {asHTML(`<div>Yes, Friday works.<br>Ada</div>`), false},
		"only the HTML holds it":                  {asPlain("Yes, Friday works.\nAda"), false},
		"a message with no text":                  {says("", `<img src="https://x.example/p.gif">`), false},
		"a message whose text isn't shown":        {func(w went) { w.draft.Below = "" }, false},
		"no one known in the thread":              {func(w went) { w.draft.People = nil }, false},
		"a new email":                             {func(w went) { w.draft.People, w.draft.Below, w.draft.ReplyTo = nil, "", "" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			d := Draft{ReplyTo: "18f3", People: []Person{{Address: "maya@supplier.example"}, {Address: "bo@supplier.example"}}, Below: mayas,
				Email: Email{To: []string{"maya@supplier.example"}, Subject: "Re: Renewal", Body: "Yes, Friday works.\nAda"}}
			mail := gmailtest.Draft{From: own, To: d.To, Subject: d.Subject, HTML: quotedHTML(googleLineHTML, mayasHTML, "", ""),
				Plain: d.Body + "\n\n" + googleLine + "\n\n> " + strings.ReplaceAll(mayas, "\n", "\n> ") + "\n>"}
			tc.change(went{&d, &mail})
			added, err := d.Google().Added([]byte(mail.MIME()), own)
			require.NoError(t, err)
			assert.Equal(t, tc.want, d.Shows(added), "%q", added.Text)
		})
	}

	raw := func(parts ...string) []byte {
		return []byte("From: " + own + "\r\nTo: maya@supplier.example\r\nSubject: Re: Renewal\r\nContent-Type: multipart/alternative; boundary=b\r\n\r\n--b\r\n" +
			strings.Join(parts, "\r\n--b\r\n") + "\r\n--b--\r\n")
	}
	plain := "Yes, Friday works.\r\nAda\r\n\r\n" + strings.Replace(googleLine, "\n", "\r\n", 1) + "\r\n\r\n> Does Friday work?\r\n>\r\n> Maya\r\n>"
	page := quotedHTML(googleLineHTML, mayasHTML, "", "")
	coded := func(s string) string {
		s = base64.StdEncoding.EncodeToString([]byte(s))
		return s[:76] + "\r\n" + s[76:]
	}
	const asText, asPage = "Content-Type: text/plain; charset=\"UTF-8\"\r\n", "Content-Type: text/html; charset=\"UTF-8\"\r\n"
	for name, tc := range map[string]struct {
		raw  []byte
		want bool
	}{
		"windows line ends": {raw(asText+"\r\n"+plain, asPage+"\r\n"+page), true},
		"base64":            {raw(asText+"Content-Transfer-Encoding: base64\r\n\r\n"+coded(plain), asPage+"Content-Transfer-Encoding: base64\r\n\r\n"+coded(page)), true},
		"quoted-printable": {raw(asText+"Content-Transfer-Encoding: quoted-printable\r\n\r\n"+strings.ReplaceAll(plain, "Foundry test", "Foundry =\r\ntest"),
			asPage+"Content-Transfer-Encoding: quoted-printable\r\n\r\n"+strings.ReplaceAll(page, "=", "=3D")), true},
		"HTML alone":     {raw(asPage + "\r\n" + page), false},
		"two HTML parts": {raw(asText+"\r\n"+plain, asPage+"\r\n"+page, asPage+"\r\n"+page), false},
		"two texts":      {raw(asText+"\r\n"+plain, asText+"\r\n"+plain), false},
	} {
		t.Run(name, func(t *testing.T) {
			d := Draft{ReplyTo: "18f3", People: []Person{{Address: "maya@supplier.example"}}, Below: mayas,
				Email: Email{To: []string{"maya@supplier.example"}, Subject: "Re: Renewal", Body: "Yes, Friday works.\nAda"}}
			added, err := d.Google().Added(tc.raw, own)
			require.NoError(t, err)
			assert.Equal(t, tc.want, d.Shows(added))
		})
	}
	assert.True(t, Draft{Below: mayas}.Shows(gmail.Added{Text: "\u200b"}), "nothing that shows")
}
