package connector

import (
	"cmp"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Atlassian Document Format (ADF) is the JSON tree Jira's REST API v3 gives
// rich text in: descriptions, comments and rich text custom fields. adfText
// reads it as plain text, which is what a table column holds:
//   - paragraphs, headings and other blocks are separated by a blank line;
//   - list items start "- ", or "1. " counting from the list's order, and
//     tasks "[ ] " or "[x] ", with nested lists indented under their item;
//   - a code block keeps its text as it is, a quote's lines start "> ",
//     and a rule is "---";
//   - a table's rows are lines, their cells joined by " | ";
//   - a mention is its text (@Name), an emoji its text or short name, a
//     date its day, a status its text, and a card its URL;
//   - a link is its text, then its address in parentheses when they differ;
//   - media, which has no text, is left out.
//
// A node of a type it doesn't know keeps its children's text.

// adfInline are the node types that sit in a line of text.
var adfInline = map[string]bool{"text": true, "hardBreak": true, "mention": true, "emoji": true, "inlineCard": true,
	"date": true, "status": true, "mediaInline": true, "placeholder": true, "inlineExtension": true}

// adfBlankLines are runs of blank lines, kept to one.
var adfBlankLines = regexp.MustCompile(`\n{3,}`)

// adfText is v's plain text: an ADF document's, or v itself when it is a
// string (rich text a v2 field gives as text); "" for anything else.
func adfText(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case map[string]any:
		return strings.TrimSpace(adfBlankLines.ReplaceAllString(adfNode(v), "\n\n"))
	}
	return ""
}

// adfNode is one node's text.
func adfNode(n map[string]any) string {
	attrs, _ := n["attrs"].(map[string]any)
	attr := func(key string) string {
		s, _ := attrs[key].(string)
		return s
	}
	content, _ := n["content"].([]any)
	nodeType, _ := n["type"].(string)
	switch nodeType {
	case "text":
		text, _ := n["text"].(string)
		marks, _ := n["marks"].([]any)
		for _, m := range marks {
			mark, _ := m.(map[string]any)
			markAttrs, _ := mark["attrs"].(map[string]any)
			if href, _ := markAttrs["href"].(string); mark["type"] == "link" && href != "" && href != text {
				text += " (" + href + ")"
			}
		}
		return text
	case "hardBreak":
		return "\n"
	case "mention":
		return cmp.Or(attr("text"), "@"+attr("id"))
	case "emoji":
		return cmp.Or(attr("text"), attr("shortName"))
	case "inlineCard", "blockCard", "embedCard":
		return attr("url")
	case "date":
		ms, err := strconv.ParseInt(attr("timestamp"), 10, 64)
		if err != nil {
			return attr("timestamp")
		}
		return time.UnixMilli(ms).UTC().Format(time.DateOnly)
	case "status":
		return attr("text")
	case "media", "mediaInline", "mediaGroup", "placeholder":
		return ""
	case "rule":
		return "---"
	case "codeBlock":
		var b strings.Builder
		for _, c := range content {
			if m, ok := c.(map[string]any); ok {
				b.WriteString(adfNode(m))
			}
		}
		return b.String()
	case "bulletList", "orderedList", "taskList", "decisionList":
		return adfList(nodeType, attrs, content)
	case "taskItem", "decisionItem", "listItem":
		return adfChildren(content, "\n")
	case "blockquote":
		lines := strings.Split(adfChildren(content, "\n\n"), "\n")
		for i, line := range lines {
			lines[i] = strings.TrimRight("> "+line, " ")
		}
		return strings.Join(lines, "\n")
	case "expand", "nestedExpand":
		return strings.TrimSpace(attr("title") + "\n\n" + adfChildren(content, "\n\n"))
	case "table":
		return adfChildren(content, "\n")
	case "tableRow":
		cells := make([]string, 0, len(content))
		for _, c := range content {
			if m, ok := c.(map[string]any); ok {
				cells = append(cells, strings.Join(strings.Fields(adfNode(m)), " "))
			}
		}
		return strings.Join(cells, " | ")
	}
	return adfChildren(content, "\n\n")
}

// adfChildren is the text of content: a run of inline nodes is one line
// of text, and the blocks between them are joined by sep. A block with no
// text is left out.
func adfChildren(content []any, sep string) string {
	var blocks []string
	var run strings.Builder
	flush := func() {
		if strings.TrimSpace(run.String()) != "" {
			blocks = append(blocks, run.String())
		}
		run.Reset()
	}
	for _, c := range content {
		m, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := m["type"].(string); adfInline[t] {
			run.WriteString(adfNode(m))
			continue
		}
		flush()
		if text := adfNode(m); strings.TrimSpace(text) != "" {
			blocks = append(blocks, text)
		}
	}
	flush()
	return strings.Join(blocks, sep)
}

// adfList is a list's items, one marker each, their following lines
// indented under the marker.
func adfList(listType string, attrs map[string]any, items []any) string {
	order := 1
	if n, ok := attrs["order"].(float64); ok && n >= 0 {
		order = int(n)
	}
	var lines []string
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		var marker string
		switch {
		case listType == "orderedList":
			marker = strconv.Itoa(order) + ". "
			order++
		case m["type"] == "taskItem":
			marker = "[ ] "
			if state, _ := jiraPath(m, "attrs", "state").(string); state == "DONE" {
				marker = "[x] "
			}
		case m["type"] == "taskList": // a nested task list sits beside its items
			marker = "  "
		default:
			marker = "- "
		}
		indent := strings.Repeat(" ", len(marker))
		for i, line := range strings.Split(adfNode(m), "\n") {
			if i == 0 {
				lines = append(lines, marker+line)
			} else if line == "" {
				lines = append(lines, "")
			} else {
				lines = append(lines, indent+line)
			}
		}
	}
	return strings.Join(lines, "\n")
}
