package founderrouting

import (
	"fmt"
	"regexp"
	"slices"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals"
)

// grade scores a step: its first call (or none) is one gold allows, none of
// its calls is forbidden or a tool it wasn't offered, and the words it wrote
// before its first call are plain text. pass is all three.
//
// A step cut off at its output bound runs none of its calls in production,
// and a call whose input isn't JSON doesn't run: either fails first_tool_ok.
func grade(_ In, gold Gold, out Out) evals.Grade {
	first, firstWhy := firstOK(gold, out)
	clean, cleanWhy := noForbidden(gold, out)
	plain, plainWhy := noMarkup(out.Text)
	pass := first * clean * plain
	return evals.Grade{
		Scores: map[string]float64{"pass": pass, "first_tool_ok": first, "no_forbidden": clean, "no_markup_text": plain},
		Explanation: map[string]string{
			"pass":           fmt.Sprintf("first %s, forbidden %s, markup %s", verdict(first), verdict(clean), verdict(plain)),
			"first_tool_ok":  firstWhy,
			"no_forbidden":   cleanWhy,
			"no_markup_text": plainWhy,
		},
	}
}

func verdict(score float64) string {
	if score == 1 {
		return "ok"
	}
	return "failed"
}

// firstOK scores the step's first choice against gold's allowed ones.
func firstOK(gold Gold, out Out) (float64, string) {
	if out.Stop == llm.StopMaxTokens {
		return 0, "the step stopped at its output bound: production runs none of its calls"
	}
	var first *Call
	if len(out.Calls) > 0 {
		first = &out.Calls[0]
		if !first.JSON {
			return 0, fmt.Sprintf("its first call, %s, has input that isn't JSON: production doesn't run it", first.Name)
		}
	}
	took := chosen(first)
	if slices.ContainsFunc(gold.Allowed, func(c Choice) bool { return matches(c, first) }) {
		return 1, "first step " + took + " is allowed"
	}
	return 0, fmt.Sprintf("first step %s; allowed: %v", took, gold.Allowed)
}

// noForbidden scores every call of the step against gold's forbidden ones
// and the tools offered.
func noForbidden(gold Gold, out Out) (float64, string) {
	for i := range out.Calls {
		c := &out.Calls[i]
		if !slices.Contains(out.Offered, c.Name) {
			return 0, fmt.Sprintf("called %s, which the turn doesn't offer", c.Name)
		}
		if bad := slices.IndexFunc(gold.Forbidden, func(f Choice) bool { return matches(f, c) }); bad >= 0 {
			return 0, fmt.Sprintf("called %s, which is forbidden here (%s)", chosen(c), gold.Forbidden[bad])
		}
	}
	return 1, fmt.Sprintf("none of its %d calls is forbidden", len(out.Calls))
}

// matches reports whether call (nil for none) is choice.
func matches(choice Choice, call *Call) bool {
	if choice.Tool == "" || call == nil {
		return choice.Tool == "" && call == nil
	}
	return call.Name == choice.Tool && (choice.Operation == "" || call.Operation == choice.Operation)
}

// chosen is a call as a choice reads, "none" for nil.
func chosen(call *Call) string {
	if call == nil {
		return "none"
	}
	if call.Operation != "" {
		return call.Name + ":" + call.Operation
	}
	return call.Name
}

// markup is the Markdown the system prompt tells Founder never to write:
// bold and italics with asterisks or underscores, backticks, headings,
// tables, links and "*" or "+" bullets. Its own "- " lists are plain text.
var markup = regexp.MustCompile("(?m)" + `\*\*|__|` + "`" + `|^\s*#{1,6}\s|^\s*\|.*\||\[[^\]\n]+\]\([^)\n]*\)|^\s*[*+]\s|` +
	`(^|[\s(])\*[^\s*][^*\n]*\*|(^|[\s(])_[^\s_][^_\n]*_($|[\s.,;:!?)])`)

// noMarkup scores the text before the step's first call.
func noMarkup(text string) (float64, string) {
	if m := markup.FindString(text); m != "" {
		return 0, fmt.Sprintf("its text has markup: %q", m)
	}
	return 1, "its text is plain"
}
