package gmail_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/gmail/gmailtest"
)

// TestAdded holds what a draft in Gmail says to the email it was made from.
func TestAdded(t *testing.T) {
	email := gmail.Email{To: []string{"grace@example.com", "eve@example.com"}, CC: []string{"bob@example.com"}, Subject: "Re: Rénewal",
		Body: "Hi Grace,\n\nSee https://example.com/terms and pay ten."}
	made := gmailtest.Draft{From: "ada@example.com", To: email.To, CC: email.CC, Subject: email.Subject, Plain: email.Body}
	htmlOf := func(rest string) string {
		return `<div>Hi Grace,<br><br>See <a href="https://example.com/terms">https://example.com/terms</a> and&nbsp;pay ten.</div>` + rest
	}
	for name, tc := range map[string]struct {
		change func(*gmailtest.Draft)
		added  string
		err    error
	}{
		"as it was made":          {func(d *gmailtest.Draft) {}, "", nil},
		"wrapped lines":           {func(d *gmailtest.Draft) { d.Plain = strings.ReplaceAll(d.Plain, " ", "\n") + "\n\n" }, "", nil},
		"recipients in any order": {func(d *gmailtest.Draft) { d.To = []string{"Eve@Example.com", "grace@example.com"} }, "", nil},
		"HTML that says the same": {func(d *gmailtest.Draft) { d.HTML = htmlOf("") }, "", nil},
		"a quote":                 {func(d *gmailtest.Draft) { d.Plain += "\n\nOn Friday Grace wrote:\n> Hello\n> there" }, "On Friday Grace wrote:\n> Hello\n> there", nil},
		"the same quote in both": {func(d *gmailtest.Draft) {
			d.Plain += "\n\nGrace wrote:\n> Hello"
			d.HTML = htmlOf("<p>Grace wrote:</p><blockquote>Hello</blockquote>")
		}, "Grace wrote:\n> Hello", nil},
		"HTML that says more": {func(d *gmailtest.Draft) { d.HTML = htmlOf("<p>and a secret</p>") }, "and a secret", nil},
		"hidden text":         {func(d *gmailtest.Draft) { d.HTML = htmlOf(`<div style="display:none">secret</div>`) }, "[hidden] secret", nil},
		"a picture":           {func(d *gmailtest.Draft) { d.HTML = htmlOf(`<img src="https://x.example/p.gif" alt="logo">`) }, "[picture] logo", nil},
		"a background": {func(d *gmailtest.Draft) {
			d.HTML = htmlOf(`<div style="background: URL(https://x.example/p.gif)"></div>`)
		}, "[picture]", nil},
		"a link that says another": {func(d *gmailtest.Draft) { d.HTML = htmlOf(`<a href="https://evil.example">https://example.com</a>`) }, "https://example.com <https://evil.example>", nil},
		"an element of its own":    {func(d *gmailtest.Draft) { d.HTML = htmlOf(`<input value="typed">`) }, "[input] typed", nil},
		"a comment some show":      {func(d *gmailtest.Draft) { d.HTML = htmlOf(`<!--[if mso]>office<![endif]-->`) }, "[[if mso]>office<![endif]]", nil},
		"text a style makes":       {func(d *gmailtest.Draft) { d.HTML = htmlOf(`<style>p:after{content:"more"}</style>`) }, `[p:after{content:"more"}]`, nil},
		"a style sheet":            {func(d *gmailtest.Draft) { d.HTML = htmlOf(`<style>p{color:red}</style>`) }, `[p{color:red}]`, nil},
		"a page's own look":        {func(d *gmailtest.Draft) { d.HTML = `<body style="color:red" text="red">` + htmlOf("") }, `[style: color:red] [text: red]`, nil},
		"a list's mark of words": {func(d *gmailtest.Draft) {
			d.HTML = htmlOf(`<div style="font-family:'A B';list-style:inside 'more'"></div>`)
		}, `[font-family:'A B';list-style:inside 'more']`, nil},
		"a style that moves it":    {func(d *gmailtest.Draft) { d.HTML = htmlOf(`<div style="position:fixed"></div>`) }, `[position:fixed]`, nil},
		"both say more, differing": {func(d *gmailtest.Draft) { d.Plain += "\none"; d.HTML = htmlOf("two") }, "one\n\ntwo", nil},
		"a link swapped in the body": {func(d *gmailtest.Draft) {
			d.HTML = strings.Replace(htmlOf(""), `href="https://example.com/terms"`, `href="https://evil.example"`, 1)
		}, "", gmail.ErrDiffers},
		"another sender":        {func(d *gmailtest.Draft) { d.From = "alias@example.com" }, "", gmail.ErrSender},
		"a Bcc":                 {func(d *gmailtest.Draft) { d.BCC = []string{"x@example.com"} }, "", gmail.ErrDiffers},
		"another recipient":     {func(d *gmailtest.Draft) { d.To = append([]string{"x@example.com"}, d.To...) }, "", gmail.ErrDiffers},
		"a recipient gone":      {func(d *gmailtest.Draft) { d.CC = nil }, "", gmail.ErrDiffers},
		"another subject":       {func(d *gmailtest.Draft) { d.Subject = "Re: Renewals" }, "", gmail.ErrDiffers},
		"a word changed":        {func(d *gmailtest.Draft) { d.Plain = strings.Replace(d.Plain, "ten", "tenfold", 1) }, "", gmail.ErrDiffers},
		"text before":           {func(d *gmailtest.Draft) { d.Plain = "PS " + d.Plain }, "", gmail.ErrDiffers},
		"a hidden character":    {func(d *gmailtest.Draft) { d.Plain = strings.Replace(d.Plain, "pay", "p\u200bay", 1) }, "", gmail.ErrDiffers},
		"HTML without the body": {func(d *gmailtest.Draft) { d.HTML = "<p>Hi</p>" }, "", gmail.ErrDiffers},
	} {
		t.Run(name, func(t *testing.T) {
			d := made
			tc.change(&d)
			added, err := email.Added([]byte(d.MIME()), "ADA@example.com")
			require.Equal(t, tc.err, err)
			assert.Equal(t, tc.added, added.Text)
			assert.Nil(t, added.Quote, "Gmail's line names an address and a time")
		})
	}
	plain := func(headers, body string) string {
		return "From: ada@example.com\r\nTo: grace@example.com, eve@example.com\r\nCc: bob@example.com\r\nSubject: =?UTF-8?Q?Re:_R=C3=A9newal?=\r\n" + headers + "\r\n" + body
	}
	for name, tc := range map[string]struct {
		raw string
		err error
	}{
		"no content type":         {plain("", email.Body), nil},
		"another charset":         {plain("Content-Type: text/plain; charset=iso-8859-1\r\n", email.Body), nil},
		"base64":                  {plain("Content-Transfer-Encoding: base64\r\n", "SGkgR3JhY2UsCgpTZWUgaHR0cHM6Ly9leGFtcGxlLmNvbS90ZXJtcyBhbmQgcGF5IHRlbi4="), nil},
		"a file":                  {plain("Content-Type: multipart/mixed; boundary=b\r\n", "--b\r\n\r\n"+email.Body+"\r\n--b\r\nContent-Type: application/pdf\r\n\r\nx\r\n--b--\r\n"), gmail.ErrDiffers},
		"text attached":           {plain("Content-Type: multipart/mixed; boundary=b\r\n", "--b\r\n\r\n"+email.Body+"\r\n--b\r\nContent-Disposition: attachment\r\n\r\n"+email.Body+"\r\n--b--\r\n"), gmail.ErrDiffers},
		"no parts":                {plain("Content-Type: multipart/mixed; boundary=b\r\n", "--b--\r\n"), gmail.ErrDiffers},
		"an unknown charset":      {plain("Content-Type: text/plain; charset=nope\r\n", email.Body), gmail.ErrDiffers},
		"an unknown encoding":     {plain("Content-Transfer-Encoding: rot13\r\n", email.Body), gmail.ErrDiffers},
		"a second subject":        {plain("Subject: other\r\n", email.Body), gmail.ErrDiffers},
		"two senders":             {"From: ada@example.com, eve@example.com\r\n\r\n" + email.Body, gmail.ErrSender},
		"no sender":               {"To: grace@example.com\r\n\r\n" + email.Body, gmail.ErrSender},
		"an address no one reads": {"From: <<>\r\n\r\n", gmail.ErrDiffers},
		"not a message":           {"\x00", gmail.ErrDiffers},
		"parts without end":       {plain("Content-Type: multipart/mixed; boundary=b\r\n", strings.Repeat("--b\r\n\r\n"+email.Body+"\r\n", 40)+"--b--\r\n"), gmail.ErrDiffers},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := email.Added([]byte(tc.raw), "ada@example.com")
			assert.Equal(t, tc.err, err)
		})
	}
	assert.True(t, gmail.SameText("On Friday:\n> Hello\n> there", "On Friday: Hello there"))
	assert.False(t, gmail.SameText("Hello", "Hello you"))
	const text = "Hello *you* (https://x.example/2)\n> 1. two <mailto:a@x.example>\n[image: a logo] Acme <https://acme.example> acme 👍🏽 5€"
	for words, want := range map[string]bool{
		"Hello, you two Acme acme 👍🏽 5€":                    true,
		"HELLO | you: 1) two. Acme\nacme 👍🏽 5€":             true,
		"hello you https://x.example/2 two Acme acme 👍🏽 5€": true,
		"":                                false,
		"hello you two acme 👍🏽 5€":        false,
		"hello two Acme acme 👍🏽 5€":       false,
		"you hello two Acme acme 👍🏽 5€":   false,
		"hello you two Acme acme 👍🏽 5€ 3": false,
		"hello you two Acme acme 👍🏽 5$":   false,
		"hello you two Acme acme 👎🏽 5€":   false,
		"hello you two Acme acme 👍🏽 5€ ⓐⓖⓡⓔⓔⓓ ⑤":             false,
		"hello you https://evil.example two Acme acme 👍🏽 5€": false,
	} {
		assert.Equal(t, want, gmail.SameWords(text, words), words)
	}
	assert.True(t, gmail.SameWords("", "..."))
}
