// Package weblink finds what reads as a link in plain text.
package weblink

import "regexp"

// Pattern matches what reads as a link in text a model wrote, or what a mail
// client would make one of. It takes a URL with a scheme (or one of the
// schemes written without slashes, such as mailto:), www., an email address,
// an IPv4 address, and a bare domain: labels, a dot and a top-level domain of
// letters, with any port or path after it. A file name such as report.pdf
// reads as a domain too, and goes with them: Gmail and Outlook link names
// under top-level domains like .zip and .mov.
var Pattern = regexp.MustCompile(`(?i)` +
	`(?:\b[a-z][a-z0-9+.-]*://|\bwww\.)\S*` +
	`|\b(?:mailto|tel|sms|callto|javascript|data|file|news|xmpp):\S+` +
	`|[\p{L}\p{N}._%+-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)+` +
	`|\b\d{1,3}(?:\.\d{1,3}){3}(?:[:/?#]\S*)?` +
	`|(?:[\p{L}\p{N}](?:[\p{L}\p{N}-]*[\p{L}\p{N}])?\.)+(?:xn--[a-z0-9-]+|\p{L}{2,63})(?:[:/?#]\S*)?`)
