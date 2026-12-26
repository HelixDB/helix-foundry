package gmail

import (
	"net/url"
	"regexp"
)

var (
	threadIDPattern = regexp.MustCompile(`^[0-9a-f]{1,32}$`)
	// threadLinkPattern is the one Gmail address anything of Foundry shows as
	// a link: a thread of a named account. It fits no compose address, so
	// words in a mail can't make Foundry offer a prefilled email. The site's
	// copy is held to the same table (testdata/links.json).
	threadLinkPattern = regexp.MustCompile(`^https://mail\.google\.com/mail/\?authuser=[A-Za-z0-9._%+-]{1,320}#all/[0-9a-f]{1,32}$`)
)

// IsThreadID reports whether id is a Gmail thread's.
func IsThreadID(id string) bool { return threadIDPattern.MatchString(id) }

// ThreadLink is where the thread id opens in address's Gmail, and "" when
// the two make no address IsThreadLink takes. Foundry makes every link
// itself: never one from a mail, nor the one Google answers with.
func ThreadLink(address, id string) string {
	link := "https://mail.google.com/mail/?authuser=" + url.QueryEscape(address) + "#all/" + id
	if !IsThreadLink(link) {
		return ""
	}
	return link
}

// IsThreadLink reports whether link is one ThreadLink makes.
func IsThreadLink(link string) bool { return threadLinkPattern.MatchString(link) }
