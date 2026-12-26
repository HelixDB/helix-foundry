package llm

import (
	"errors"
	"iter"
	"regexp"
	"slices"
	"sync"
)

// claudeThinking is what a call that no effort was picked for says of
// Claude's thinking, so that it doesn't think, or thinks little: a closed
// set, one rule a model (claudeThinkingOf). Leaving the setting out means no
// thinking to Claude Opus 4.8 and older, and adaptive thinking at the model's
// default effort to those since: medium on Opus 5.5 and Haiku 5.5, high on
// the others.
type claudeThinking uint8

const (
	// claudeUnsaid sends nothing: models that don't think unasked, and ids
	// this package doesn't know, whose thinking, if any, goes back to them.
	claudeUnsaid claudeThinking = iota
	// claudeDisabled sends {"type":"disabled"}.
	claudeDisabled
	// claudeLeast sends adaptive thinking at low effort: the least a model
	// that always thinks takes, and what two that take less are asked for.
	// Without thinking, Claude Opus 5 may write a tool call as text, which
	// ends the reply as its answer. Claude Sonnet 5.5 takes only
	// {"type":"between_tools"} for less, and told so it declines ordinary work
	// with files that it does at low effort. That says why it isn't told so,
	// not how low compares with its default, high.
	claudeLeast
)

// claudeID is Claude's id as Anthropic names it, or as Bedrock does: after an
// ARN's path or an inference profile's prefix, and before a release's date
// and version.
var claudeID = regexp.MustCompile(`^(?:.*/)?(?:(?:[a-z-]+\.)?anthropic\.)?claude-([a-z0-9-]+?)(?:-\d{8})?(?:-v\d+(?::\d+)?)?$`)

// claudeThinkingOf is the rule of the model of id, by Anthropic's
// documentation of each. An id that isn't a Claude model's, or one it doesn't
// know, is claudeUnsaid.
//
//	claudeThinkingOf("claude-haiku-5-5")                 // claudeDisabled
//	claudeThinkingOf("global.anthropic.claude-opus-5-5") // claudeLeast
//	claudeThinkingOf("claude-opus-4-8")                  // claudeUnsaid
func claudeThinkingOf(id string) claudeThinking {
	m := claudeID.FindStringSubmatch(id)
	if m == nil {
		return claudeUnsaid
	}
	switch m[1] {
	case "sonnet-5", "haiku-5-5":
		return claudeDisabled
	case "sonnet-5-5", "opus-5", "opus-5-5", "fable-5", "fable-5-1", "fable-5-2", "mythos-5", "mythos-5-1", "mythos-5-2":
		return claudeLeast
	default:
		return claudeUnsaid
	}
}

// fields are the request's fields that say so, as the Messages API takes them
// and Bedrock's additionalModelRequestFields passes them on: nil for
// claudeUnsaid.
func (t claudeThinking) fields() map[string]any {
	switch t {
	case claudeDisabled:
		return map[string]any{"thinking": map[string]any{"type": "disabled"}}
	case claudeLeast:
		return map[string]any{"thinking": map[string]any{"type": "adaptive"}, "output_config": map[string]any{"effort": EffortLow.String()}}
	default:
		return nil
	}
}

// refusedThinking is the thinking a Claude model wrote and then refused to
// take back, which none of the calls after sends again. Its zero value is
// ready, and is safe for calls at once.
type refusedThinking struct{ blocks sync.Map }

// accepted streams r without the thinking refused before, and, when Claude
// refuses it as invalid before a word while it holds more of writer's own
// thinking, once more without that. Claude Opus 5.5, Sonnet 5.5, Haiku 5.5
// and the models after them may take their thinking back only after the very
// words it followed, and a transcript may have changed since: its oldest
// turns left out for room, or a turn another version of the worker went on
// with. A refused call costs nothing but its time.
func (refused *refusedThinking) accepted(writer string, r Request, stream func(Request) iter.Seq2[Chunk, error]) iter.Seq2[Chunk, error] {
	own := func(b Block) bool {
		thought, ok := b.(Reasoning)
		return ok && thought.Writer == writer
	}
	without := func(left func(Block) bool) Request {
		bare := r
		bare.Messages = make([]Message, len(r.Messages))
		for i, m := range r.Messages {
			bare.Messages[i] = Message{Role: m.Role, Content: slices.DeleteFunc(slices.Clone(m.Content), left)}
		}
		return bare
	}
	r = without(func(b Block) bool {
		if !own(b) {
			return false
		}
		_, known := refused.blocks.Load(b)
		return known
	})
	if !slices.ContainsFunc(r.Messages, func(m Message) bool { return slices.ContainsFunc(m.Content, own) }) {
		return stream(r)
	}
	return func(yield func(Chunk, error) bool) {
		heard, again := false, false
		for chunk, err := range stream(r) {
			var failed *Error
			if again = !heard && errors.As(err, &failed) && failed.Kind == ErrInvalid; again {
				break
			}
			heard = true
			if !yield(chunk, err) {
				return
			}
		}
		if !again {
			return
		}
		for _, m := range r.Messages {
			for _, b := range m.Content {
				if own(b) {
					refused.blocks.Store(b, struct{}{})
				}
			}
		}
		for chunk, err := range stream(without(own)) {
			if !yield(chunk, err) {
				return
			}
		}
	}
}
