package connector

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
)

// slackAttachment is what a message attachment says: the card an
// integration or bot posts (Jira, GitHub, PagerDuty, alerting), whose
// message text is often empty or a one-line notification.
type slackAttachment struct {
	Fallback string `json:"fallback,omitempty"`
	Pretext  string `json:"pretext,omitempty"`
	Title    string `json:"title,omitempty"`
	Text     string `json:"text,omitempty"`
	Fields   []struct {
		Title string `json:"title,omitempty"`
		Value string `json:"value,omitempty"`
	} `json:"fields,omitempty"`
	// Blocks are the card of an app that lays it out in Block Kit, often
	// all it says beside a Fallback of "[no preview available]".
	Blocks slackBlocks `json:"blocks,omitempty"`
	// FromURL is a link's preview, of a link the text already holds,
	// unless it is a message's: IsMsgUnfurl, or IsShare, a message shared
	// from another channel.
	FromURL     string `json:"from_url,omitempty"`
	IsMsgUnfurl bool   `json:"is_msg_unfurl,omitempty"`
	IsShare     bool   `json:"is_share,omitempty"`
}

// slackBlock is a Block Kit block, or an element of one, as far as its text
// goes: a section's or header's text and fields, a context's or rich text's
// elements, a table's rows of cells, and a rich text element's text, link,
// mention or emoji.
type slackBlock struct {
	Type      string           `json:"type,omitempty"`
	Text      slackBlockText   `json:"text,omitempty"`
	Fields    []slackBlockText `json:"fields,omitempty"`
	Elements  []slackBlock     `json:"elements,omitempty"`
	Rows      []slackBlocks    `json:"rows,omitempty"`
	URL       string           `json:"url,omitempty"`
	UserID    string           `json:"user_id,omitempty"`
	ChannelID string           `json:"channel_id,omitempty"`
	Range     string           `json:"range,omitempty"`
	Name      string           `json:"name,omitempty"`
}

// slackBlocks are a message's or an attachment's blocks, each read on its
// own: one that isn't a block is left out, and anything but a list of them
// reads as none.
type slackBlocks []slackBlock

func (bs *slackBlocks) UnmarshalJSON(b []byte) error {
	var parts []json.RawMessage
	_ = json.Unmarshal(b, &parts) // not a list: no parts
	*bs = nil
	for _, part := range parts {
		var block slackBlock
		if json.Unmarshal(part, &block) == nil {
			*bs = append(*bs, block)
		}
	}
	return nil
}

// slackBlockText is a block's text in mrkdwn: a text object ({"type",
// "text"}) in a section, header or field, a string in a rich text element
// or a context's text element. A plain_text object's text is as typed, so
// it reads escaped (slackEscape), as a mrkdwn one already is. It encodes
// as the string. Any other shape reads as no text, so an integration's odd
// block never fails its message.
type slackBlockText string

func (t *slackBlockText) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = slackBlockText(s)
		return nil
	}
	var object struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(b, &object) == nil {
		if object.Type == "plain_text" {
			object.Text = slackEscape.Replace(object.Text)
		}
		*t = slackBlockText(object.Text)
	}
	return nil
}

// slackFile is a file shared in a message: its name, never its content.
// A deleted one is a tombstone, and one past a free workspace's history
// limit is hidden_by_limit, without a name.
type slackFile struct {
	Name  string `json:"name,omitempty"`
	Title string `json:"title,omitempty"`
	Mode  string `json:"mode,omitempty"`
}

// attach reads what a message says beyond its text from raw, its JSON in
// Slack's pages, into m: its blocks' text when that says more than its text
// (an app's message whose text is only its notification), and each
// attachment and file, a line each. The decoded trees are not kept, only
// their text, which the read's budgets count. Each attachment, block and
// file is read on its own: one of a shape Slack's docs don't give is left
// out, never the message.
func (m *slackMessage) attach(raw json.RawMessage) {
	var parts struct {
		Attachments []json.RawMessage `json:"attachments"`
		Blocks      slackBlocks       `json:"blocks"`
		Files       []json.RawMessage `json:"files"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return
	}
	var more []string
	for _, part := range parts.Attachments {
		var a slackAttachment
		if json.Unmarshal(part, &a) != nil || a.FromURL != "" && !a.IsMsgUnfurl && !a.IsShare {
			continue
		}
		var said []string
		for _, s := range []string{a.Pretext, a.Title, a.Text} {
			if s = strings.TrimSpace(s); s != "" {
				said = append(said, s)
			}
		}
		for _, f := range a.Fields {
			if title, value := strings.TrimSpace(f.Title), strings.TrimSpace(f.Value); value != "" {
				said = append(said, strings.TrimPrefix(title+": ", ": ")+value)
			}
		}
		if text := slackBlocksText(a.Blocks); text != "" {
			// An app may say the same in the older fields, for older clients.
			words := slackWords(text)
			said = append(slices.DeleteFunc(said, func(s string) bool { return strings.Contains(words, slackWords(s)) }), text)
		}
		if fallback := strings.TrimSpace(a.Fallback); len(said) == 0 && fallback != "" {
			said = append(said, fallback)
		}
		more = append(more, said...)
	}
	for _, part := range parts.Files {
		var f slackFile
		if json.Unmarshal(part, &f) != nil {
			continue
		}
		if name := strings.TrimSpace(cmp.Or(f.Title, f.Name)); name != "" && f.Mode != "tombstone" {
			more = append(more, "[File: "+name+"]")
		}
	}
	m.blocks, m.more = "", strings.Join(more, "\n")
	if text := slackBlocksText(parts.Blocks); len(text) > len(strings.TrimSpace(m.Text)) {
		m.blocks = text
	}
}

// slackWords is text's words alone, each between spaces, so that one text is
// found in another by whole words, whatever the marks: "Status: Open" in
// "*Status:* Open", and not "Up" in "Updated". Text without a word is two
// spaces, found in none.
func slackWords(text string) string {
	return " " + strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	}), " ") + " "
}

// content is m as its document shows it, in Slack's mrkdwn: its text, or
// its blocks' text when that says more, then what its attachments and
// files say (attach). extra is what of it isn't its text: empty for a
// message that is only text, as every message of the app's mirror is.
func (m slackMessage) content() (shown, extra string) {
	join := func(parts ...string) string {
		return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "\n")
	}
	body := cmp.Or(m.blocks, m.Text)
	if strings.TrimSpace(body) == "" {
		body = ""
	}
	return join(body, m.more), join(m.blocks, m.more)
}

// size is how many bytes m holds as a read keeps it, its text, its blocks'
// text and its attachments' and files' with slackMessageOverhead for the
// rest, which the read's budgets count.
func (m slackMessage) size() int {
	return len(m.Text) + len(m.blocks) + len(m.more) + slackMessageOverhead
}

// slackBlocksText is blocks' text in mrkdwn: a block or rich text section
// a line, mentions and links as the tokens a message's text holds them as.
func slackBlocksText(blocks []slackBlock) string {
	var lines []string
	for _, b := range blocks {
		var line strings.Builder
		slackBlockWrite(&line, b)
		if s := strings.TrimSpace(line.String()); s != "" {
			lines = append(lines, s)
		}
	}
	return strings.Join(lines, "\n")
}

// slackEscape escapes text as Slack escapes a message's text, the reverse of
// slackUnescape.
var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// slackBlockWrite writes one block or element's text to out.
func slackBlockWrite(out *strings.Builder, b slackBlock) {
	switch b.Type {
	case "image", "divider", "actions", "input", "file", "video":
		return
	case "text", "plain_text", "raw_text", "raw_number":
		// A rich text element's text, a context's plain_text element's, and
		// a table cell's raw text or number, is as typed, where a message's
		// text escapes &, < and > (slackUnescape), which mrkdwn reads it by.
		out.WriteString(slackEscape.Replace(string(b.Text)))
		return
	case "link":
		if b.Text != "" {
			out.WriteString("<" + slackEscape.Replace(b.URL) + "|" + slackEscape.Replace(string(b.Text)) + ">")
		} else {
			out.WriteString("<" + slackEscape.Replace(b.URL) + ">")
		}
		return
	case "user":
		out.WriteString("<@" + b.UserID + ">")
		return
	case "channel":
		out.WriteString("<#" + b.ChannelID + ">")
		return
	case "broadcast":
		out.WriteString("<!" + b.Range + ">")
		return
	case "emoji":
		out.WriteString(":" + b.Name + ":")
		return
	}
	out.WriteString(string(b.Text))
	for _, f := range b.Fields {
		out.WriteString("\n" + string(f))
	}
	for i, e := range b.Elements {
		// A context's elements, and a rich text block's sections, lists
		// and quotes, read a line each; a section's inline elements run on.
		if i > 0 && (b.Type == "context" || b.Type == "rich_text" || b.Type == "rich_text_list") {
			out.WriteString("\n")
		}
		slackBlockWrite(out, e)
	}
	// A table reads a row a line, whatever lines a cell holds.
	for i, row := range b.Rows {
		if i > 0 {
			out.WriteString("\n")
		}
		for j, cell := range row {
			if j > 0 {
				out.WriteString(" | ")
			}
			var text strings.Builder
			slackBlockWrite(&text, cell)
			out.WriteString(strings.ReplaceAll(strings.TrimSpace(text.String()), "\n", " "))
		}
	}
}
