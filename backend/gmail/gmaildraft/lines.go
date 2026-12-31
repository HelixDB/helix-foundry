package gmaildraft

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"

	"github.com/helixdb/helix-foundry/backend/data/enrichment"
	"github.com/helixdb/helix-foundry/backend/pkg/weblink"
)

// A card points out what its person may not have asked for: an address or a
// link that isn't theirs, and mail or data Founder read that has no place in
// it. Foundry decides from what it knows, never Founder.

// LineKind is what a Line points out: a closed set.
type LineKind int

const (
	// LineSameName is an address whose name another in the thread has.
	LineSameName LineKind = iota + 1
	// LineOutsider is an address that isn't in the thread.
	LineOutsider
	// LineFound is an address of a new email.
	LineFound
	// LineNewInThread is an address in the thread that the person, who
	// wrote in it before, never wrote to.
	LineNewInThread
	// LineFirstTime is an address of a thread the person never wrote in.
	LineFirstTime
	// LineOtherReads is what else Founder read in the chat.
	LineOtherReads
	// LineLink is a link in the body.
	LineLink
	// LineMaybeSent is another draft of the chat no one knows whether was sent.
	LineMaybeSent
)

// Line is one thing a card points out, in words. A page shows one that names
// an Address while that is in To or Cc, and one that names a Host while the
// body holds it.
type Line struct {
	Kind    LineKind
	Warning bool
	Text    string
	Address string
	Host    string
}

// Chat is what the chat a draft was written in did.
type Chat struct {
	// Typed is what its person wrote in it (TypedIn).
	Typed Typed
	// OtherThreads is how many email threads Founder read but the one the
	// draft answers, and Workspace that it read mail and used the workspace.
	OtherThreads int
	Workspace    bool
	// MaybeSent is that another draft of it isn't known to be sent or not.
	MaybeSent bool
}

// quoted finds a line of an email in a message: one that is pasted in names
// people its sender never wrote.
var quoted = regexp.MustCompile(`(?im)^[\s*_]*(?:>|(?:from|to|cc|bcc|reply-to|sent|subject)[\s*_]*:)|(?s:\bon\b.{1,300}?\bwrote\s*:)`)

// addresses finds whole addresses in words.
var addresses = regexp.MustCompile("[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+@[A-Za-z0-9.-]+")

// TypedIn are the addresses and links in what a person wrote, each words a
// message or an answer of theirs. One that holds a line of an email gives
// none.
func TypedIn(words []string) Typed {
	var out Typed
	for _, w := range words {
		if w = Clean(w); quoted.MatchString(w) {
			continue
		}
		for _, a := range addresses.FindAllString(w, -1) {
			if a = strings.ToLower(strings.Trim(a, ".'")); IsAddress(a) {
				out.Addresses = append(out.Addresses, a)
			}
		}
		out.Hosts = append(out.Hosts, hosts(w)...)
	}
	return out
}

// Lines are what d's card points out to the person whose address is own: of
// every recipient and link of the email, of the version Founder changed, which
// Undo brings back, and of any it wrote, which an older page may.
func (d Draft) Lines(own string, chat Chat) []Line {
	versions := []Email{d.Email}
	if d.Before != nil {
		versions = append(versions, *d.Before)
	}
	versions = append(versions, d.Wrote.version())
	typed := Typed{Addresses: slices.Concat(d.Typed.Addresses, chat.Typed.Addresses), Hosts: slices.Concat(d.Typed.Hosts, chat.Typed.Hosts)}
	var out []Line
	alsoRead := chat.OtherThreads > 0 || chat.Workspace
	var seen Typed
	for _, e := range versions {
		for _, a := range e.recipients() {
			if IsAddress(a) && !contains(seen.Addresses, a) {
				seen.Addresses = append(seen.Addresses, a)
				if !contains(typed.Addresses, a) {
					out = append(out, d.addressLines(a, own, alsoRead)...)
				}
			}
		}
	}
	known := append(slices.Clone(typed.Addresses), own)
	for _, p := range d.People {
		known = append(known, p.Address)
	}
	for _, e := range versions {
		// An address of someone here isn't a link Founder found.
		body := addresses.ReplaceAllStringFunc(e.Body, func(a string) string {
			if contains(known, strings.TrimRight(a, ".")) {
				return " "
			}
			return a
		})
		for _, h := range hosts(body) {
			if !slices.Contains(seen.Hosts, h) && !slices.Contains(typed.Hosts, h) {
				seen.Hosts = append(seen.Hosts, h)
				out = append(out, Line{Kind: LineLink, Warning: true, Host: h, Text: fmt.Sprintf("Founder added a link to %s. Check it before you send.", h)})
			}
		}
	}
	if alsoRead {
		var read []string
		threads := "email thread"
		if d.Reply() {
			threads = "other email thread"
		}
		switch {
		case chat.OtherThreads == 1:
			read = append(read, "1 "+threads)
		case chat.OtherThreads > 1:
			read = append(read, fmt.Sprintf("%d %ss", chat.OtherThreads, threads))
		}
		if chat.Workspace {
			read = append(read, "workspace data")
		}
		out = append(out, Line{Kind: LineOtherReads, Warning: true,
			Text: fmt.Sprintf("Founder also read %s in this chat. Check that nothing from there is in here.", strings.Join(read, " and "))})
	}
	if chat.MaybeSent {
		out = append(out, Line{Kind: LineMaybeSent, Warning: true, Text: "An earlier version may already have been sent."})
	}
	return out
}

// addressLines is what is said of a, which the person didn't type: nothing,
// or the first that fits.
func (d Draft) addressLines(a, own string, alsoRead bool) []Line {
	line := func(kind LineKind, warning bool, text string) []Line {
		return []Line{{Kind: kind, Warning: warning, Text: text, Address: a}}
	}
	if strings.EqualFold(a, own) {
		return nil
	}
	if !d.Reply() {
		return line(LineFound, true, fmt.Sprintf("Founder found %s; you didn’t write it. Check it before you send.", a))
	}
	i := slices.IndexFunc(d.People, func(p Person) bool { return strings.EqualFold(p.Address, a) })
	if i < 0 {
		return line(LineOutsider, true, fmt.Sprintf("%s isn’t in this email thread, and you didn’t write it. Check it before you send.", a))
	}
	person := d.People[i]
	if person.WroteTo {
		return nil
	}
	if person.Name != "" {
		same := func(p Person) bool {
			return !strings.EqualFold(p.Address, a) && strings.EqualFold(strings.Join(strings.Fields(p.Name), " "), strings.Join(strings.Fields(person.Name), " "))
		}
		// One they wrote to is the one they know.
		other := slices.IndexFunc(d.People, func(p Person) bool { return same(p) && p.WroteTo })
		if other < 0 {
			other = slices.IndexFunc(d.People, same)
		}
		if other >= 0 {
			return line(LineSameName, true, fmt.Sprintf("“%s” is also %s in this thread. This one is %s.", person.Name, d.People[other].Address, a))
		}
	}
	_, domain, _ := strings.Cut(strings.ToLower(a), "@")
	if _, work, _ := strings.Cut(strings.ToLower(own), "@"); domain == work && !enrichment.FreeMail(work) {
		return nil
	}
	if slices.ContainsFunc(d.People, func(p Person) bool { return p.WroteTo }) {
		return line(LineNewInThread, true, fmt.Sprintf("%s is new in this thread. Check it before you send.", a))
	}
	return line(LineFirstTime, alsoRead, fmt.Sprintf("You haven’t written to %s in this thread before.", a))
}

// hosts are the hosts text links to, each once, in lower case and ASCII,
// without a www: web addresses, bare domains under a real top-level domain,
// and the domain of an email address.
func hosts(text string) []string {
	var out []string
	for _, match := range weblink.Pattern.FindAllString(text, -1) {
		_, host, web := strings.Cut(match, "://")
		if !web {
			host = match
			if scheme, after, ok := strings.Cut(match, ":"); ok && !strings.Contains(scheme, ".") {
				if !strings.EqualFold(scheme, "mailto") {
					continue // A phone number, say: no address of the web.
				}
				host, web = after, true
			}
		}
		// What a browser reads the host as: up to the path, which a
		// backslash starts too, past what signs in and without a port.
		host, _, _ = strings.Cut(strings.ReplaceAll(host, "\\", "/"), "/")
		host, _, _ = strings.Cut(host, "?")
		host, _, _ = strings.Cut(host, "#")
		host = host[strings.LastIndex(host, "@")+1:]
		if !strings.HasPrefix(host, "[") {
			host, _, _ = strings.Cut(host, ":")
		}
		host = strings.ToLower(strings.Trim(host, ".,;!)}>'\"’”…*_"))
		if ascii, err := idna.ToASCII(host); err == nil {
			host = strings.ToLower(ascii)
		}
		if bare := strings.TrimPrefix(host, "www."); strings.Contains(bare, ".") {
			host = bare
		}
		// report.pdf is a file; a web address under no real domain still
		// goes somewhere.
		suffix, listed := publicsuffix.PublicSuffix(host)
		if host == "" || !web && net.ParseIP(host) == nil && !listed && !strings.Contains(suffix, ".") || slices.Contains(out, host) {
			continue
		}
		out = append(out, host)
	}
	return out
}
