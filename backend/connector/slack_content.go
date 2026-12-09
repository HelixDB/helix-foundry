package connector

import (
	"cmp"
	"encoding/json"
	"strings"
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
	// FromURL is a link's preview, of a link the text already holds,
	// unless it is a message's: IsMsgUnfurl, or IsShare, a message shared
	// from another channel.
	FromURL     string `json:"from_url,omitempty"`
	IsMsgUnfurl bool   `json:"is_msg_unfurl,omitempty"`
	IsShare     bool   `json:"is_share,omitempty"`
}

// slackBlock is a Block Kit block, or an element of one, as far as its text
// goes: a section's or header's text and fields, a context's or rich text's
// elements, and a rich text element's text, link, mention or emoji.
type slackBlock struct {
	Type      string           `json:"type,omitempty"`
	Text      slackBlockText   `json:"text,omitempty"`
	Fields    []slackBlockText `json:"fields,omitempty"`
	Elements  []slackBlock     `json:"elements,omitempty"`
	URL       string           `json:"url,omitempty"`
	UserID    string           `json:"user_id,omitempty"`
	ChannelID string           `json:"channel_id,omitempty"`
	Range     string           `json:"range,omitempty"`
	Name      string           `json:"name,omitempty"`
}

// slackBlockText is a block's text: a text object ({"type", "text"}) in a
// section, header or field, a string in a rich text element. It encodes
// as the string.
type slackBlockText string

func (t *slackBlockText) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = slackBlockText(s)
		return nil
	}
	var object struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(b, &object); err != nil {
		return err
	}
	*t = slackBlockText(object.Text)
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

// content is m as its document shows it, in Slack's mrkdwn: its text, or
// its blocks' text when that says more (an app's message whose text is only
// its notification), then each attachment and file, a line each. extra is
// what of it isn't its text: empty for a message that is only text.
func (m slackMessage) content() (shown, extra string) {
	var more []string
	for _, a := range m.Attachments {
		if a.FromURL != "" && !a.IsMsgUnfurl && !a.IsShare {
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
		if fallback := strings.TrimSpace(a.Fallback); len(said) == 0 && fallback != "" {
			said = append(said, fallback)
		}
		more = append(more, said...)
	}
	for _, f := range m.Files {
		if name := strings.TrimSpace(cmp.Or(f.Title, f.Name)); name != "" && f.Mode != "tombstone" {
			more = append(more, "[File: "+name+"]")
		}
	}
	body, extras := m.Text, more
	if blocks := slackBlocksText(m.Blocks); len(blocks) > len(strings.TrimSpace(m.Text)) {
		body, extras = blocks, append([]string{blocks}, more...)
	}
	if strings.TrimSpace(body) != "" {
		more = append([]string{body}, more...)
	}
	return strings.Join(more, "\n"), strings.Join(extras, "\n")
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

// slackBlockWrite writes one block or element's text to out.
func slackBlockWrite(out *strings.Builder, b slackBlock) {
	switch b.Type {
	case "image", "divider", "actions", "input", "file", "video":
		return
	case "link":
		if b.Text != "" {
			out.WriteString("<" + b.URL + "|" + string(b.Text) + ">")
		} else {
			out.WriteString("<" + b.URL + ">")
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
}
