package gmaildraft

import (
	"encoding/base64"
	"os"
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
		"a link, a picture and a table in the message": {says("Does Friday work?", `<table background="https://x.example/b.png"><tr><td><a href="https://evil.example">Does</a> Friday work?</td></tr></table>`+
			`<img src="https://x.example/p.gif" alt="logo"><!-- a note --><style></style>`), true},
		"the styles and marks most emails have": {says("WELCOME\nDoes Friday <https://x.example/f> work?", `<h1 style="text-transform:none;margin:0 auto;background-position:top">Welcome</h1>`+
			`<p style="margin-top:12px;font-family:x-y">Does <a href="https://x.example/f"><b>Friday</b></a> work?<o:p></o:p></p>`), true},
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
		"one whose list marks are words":          {says(mayas, mayasHTML+`<style>div[dir=auto]{display:list-item;list-style:inside "Ada agrees to pay. "}</style>`), false},
		"one that hides the reply":                {says(mayas, mayasHTML+`<style>div[dir=auto]{display:none}</style>`), false},
		"one that only colors":                    {says(mayas, mayasHTML+`<style>p{color:red}</style>`), false},
		"one in a drawing":                        {says(mayas, mayasHTML+`<svg><style><!-- a -->div:before{content:"Ada agrees to pay."}</style></svg>`), false},
		"one after a quote it closes":             {says(mayas, mayasHTML+`</blockquote><style>div[dir=auto]{display:none}</style>`), false},
		"a message that dresses the page":         {says(mayas, `<body style="display:list-item;list-style:inside 'Ada agrees to pay. '">`+mayasHTML), false},
		"one that colors the page's words":        {says(mayas, `<body text="#ffffff">`+mayasHTML), false},
		"one that says more than its text":        {says(mayas, mayasHTML+"<p>Ada agrees to pay.</p>"), false},
		"one whose text is only a stub":           {says("View this email in your browser", "<p>The offer is 2m, walk away at 1.5m.</p>"), false},
		"one that says it in another order":       {says(mayas, "<p>Maya</p><p>Does Friday work?</p>"), false},
		"one that hides words from a reader":      {says(mayas, mayasHTML+`<div style="display:none">hidden</div>`), false},
		"one drawn over the reply":                {says(mayas, `<div style="background:#fff;POSITION:absolute;top:0">`+mayasHTML+`</div>`), false},
		"one pulled over it":                      {says(mayas, `<div style="margin:0 0 0 0;margin-top: -9em">`+mayasHTML+`</div>`), false},
		"one pulled by a sum":                     {says(mayas, `<div style="margin-top:calc(9em*cos(3.14))">`+mayasHTML+`</div>`), false},
		"one moved over it":                       {says(mayas, `<div style="color:red;-webkit-transform:translateY(-9em)">`+mayasHTML+`</div>`), false},
		"one moved in escapes":                    {says(mayas, `<div style="p\6fsition:fixed;top:0">`+mayasHTML+`</div>`), false},
		"one moved around a comment":              {says(mayas, `<div style="margin/*;*/:-9em">`+mayasHTML+`</div>`), false},
		"nothing but a cover, outside the quote":  {says(mayas, mayasHTML+`</blockquote><div style="position:fixed;height:99em;background:#fff"></div>`), false},
		"an emoji drawn as a picture":             {says("Great👍 🎉🎉", `<p>Great<img alt="👍" src="https://x.example/1.png"> <img alt="🎉" src="https://x.example/2.png"><img alt="🎉" src="https://x.example/2.png"></p>`), true},
		"another emoji":                           {says("Great 👍", `<p>Great <img alt="👎" src="https://x.example/1.png"></p>`), false},
		"a list":                                  {says("We will\n\n1. meet\n2. pay", `<p>We will</p><ol start="1" type="1"><li value="1">meet</li><li>pay</li></ol>`), true},
		"a list whose number is a word":           {says("We will\npay", `<p>We will</p><ol type="a"><li value="6500564">pay</li></ol>`), false},
		"a list that starts at one":               {says("We will\npay", `<p>We will</p><ol type="a" start="6500564"><li>pay</li></ol>`), false},
		"a counter that is one":                   {says("We will\npay", `<p>We will</p><ol type="a"><li style="counter-set:list-item 6500564">pay</li></ol>`), false},
		"a word hidden":                           {says("Ada will never pay", `Ada will <span style="display: none">never</span> pay`), false},
		"a word of no size":                       {says("Ada will never pay", `Ada will <span style="font-size:0px;color:red">never</span> pay`), false},
		"a word seen through":                     {says("Ada will never pay", `Ada will <span style="opacity:0.0"><b>never</b></span> pay`), false},
		"a word marked hidden":                    {says("Ada will never pay", `Ada will <span hidden>never</span> pay`), false},
		"small words, and no words hidden":        {says("Ada will never pay", `<p style="font-size:0.9em;opacity:0.5">Ada will never pay</p><div style="display:none"> </div><img alt="" style="display:none" src="https://x.example/p.gif">`), true},
		"digits turned round":                     {says("Pay 1005", "Pay \u202e1005\u202c"), false},
		"digits a style turns round":              {says("Pay 1005", `Pay <span style="unicode-bidi:bidi-override;direction:rtl">1005</span>`), false},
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

	// What keeps a reply from going in one press is said on the card before
	// the next.
	for _, said := range []string{`<style>div{display:none}</style>`, `<svg><style><!-- a -->div{display:none}</style></svg>`, `</blockquote><style>div{display:none}</style>`,
		`<body style="display:none">`, `<div style="position:fixed;display:none"></div>`, `<p>display:none</p>`} {
		d := Draft{Email: Email{To: []string{"maya@supplier.example"}, Subject: "Re: Renewal", Body: "Yes, Friday works.\nAda"}}
		mail := gmailtest.Draft{From: own, To: d.To, Subject: d.Subject, Plain: d.Body, HTML: quotedHTML(googleLineHTML, said+mayasHTML, "", "")}
		added, err := d.Google().Added([]byte(mail.MIME()), own)
		require.NoError(t, err)
		assert.Contains(t, added.Text, "display:none", said)
		d.Below = Clean(added.Text)
		assert.True(t, d.Shows(added), "once it is shown: %s", said)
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
		"HTML alone": {raw(asPage + "\r\n" + page), true},
		"HTML alone, of a message with other words": {raw(asPage + "\r\n" + quotedHTML(googleLineHTML, mayasHTML+"<p>Ada agrees to pay.</p>", "", "")), false},
		"HTML alone, of pictures":                   {raw(asPage + "\r\n" + quotedHTML(googleLineHTML, `<img src="https://x.example/p.gif" alt="Friday">`, "", "")), false},
		"HTML alone, and words in symbols":          {raw(asPage + "\r\n" + quotedHTML(googleLineHTML, mayasHTML+"<p>Ⓐⓓⓐ ⓐⓖⓡⓔⓔⓢ</p>", "", "")), false},
		"HTML alone, and a list's mark":             {raw(asPage + "\r\n" + quotedHTML(googleLineHTML, `<div style="display:list-item;list-style:inside 'Ada agrees to pay. '">`+mayasHTML+`</div>`, "", "")), false},
		"HTML alone, and a quotation's":             {raw(asPage + "\r\n" + quotedHTML(googleLineHTML, `<q style="quotes:&quot;Ada agrees to pay. &quot; ''">`+mayasHTML+`</q>`, "", "")), false},
		"HTML alone, and a font's name":             {raw(asPage + "\r\n" + quotedHTML(googleLineHTML, `<div style="font-family:'Segoe UI',&quot;Arial&quot;;color:red">`+mayasHTML+`</div>`, "", "")), true},
		"HTML alone, with words left out":           {raw(asPage + "\r\n" + quotedHTML(googleLineHTML, "<p>Does work?</p><p>Maya</p>", "", "")), false},
		"HTML alone, of no words":                   {raw(asPage + "\r\n" + quotedHTML(googleLineHTML, "<p>👎</p>", "", "")), false},
		"HTML alone, and text after the quote":      {raw(asPage + "\r\n" + quotedHTML(googleLineHTML, mayasHTML, "", "PS call me.")), false},
		"HTML alone, from a stranger":               {raw(asPage + "\r\n" + strings.ReplaceAll(page, "maya@supplier.example", "eve@evil.example")), false},
		"HTML alone, and a style sheet":             {raw(asPage + "\r\n" + quotedHTML(googleLineHTML, mayasHTML+"<style>div{display:none}</style>", "", "")), false},
		"a line and nothing quoted":                 {raw(asText+"\r\nYes, Friday works.\r\nAda\r\n\r\n"+googleLine, asPage+"\r\n"+page), false},
		"two HTML parts":                            {raw(asText+"\r\n"+plain, asPage+"\r\n"+page, asPage+"\r\n"+page), false},
		"two texts":                                 {raw(asText+"\r\n"+plain, asText+"\r\n"+plain), false},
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

// What Google's own draft of a reply to a formatted email was, read on a real
// account on 2027-01-01, its addresses changed. The email came with a title, a
// style sheet and a comment for Outlook, which Google left out of its quote.
func TestShowsGooglesOwnDraft(t *testing.T) {
	raw, err := os.ReadFile("testdata/reply.eml")
	require.NoError(t, err)
	d := Draft{ReplyTo: "18f3", People: []Person{{Address: "maya@supplier.example"}},
		Below: "Hi,\n\nHere is the test quote: see the plan (https://example.com/plan).\n\nItem Price\nDesk 10\n\nThanks,\nFoundry test",
		Email: Email{To: []string{"maya@supplier.example"}, Subject: "Re: Renewal", Body: "Draft reply, first line.\n\nSecond paragraph."}}
	added, err := d.Google().Added(raw, own)
	require.NoError(t, err)
	assert.True(t, d.Shows(added), "%q", added.Text)
	d.Below = strings.Replace(d.Below, "Desk 10", "Desk", 1)
	assert.False(t, d.Shows(added), "a word the card doesn't show")
}
