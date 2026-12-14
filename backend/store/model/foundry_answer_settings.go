package model

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/language"
)

// AnswerLength is how long a workspace's answers run. The zero value is
// AnswerStandard, as answers always read, so a style that names no length
// has one form.
type AnswerLength uint8

const (
	// AnswerStandard is as answers always read.
	AnswerStandard AnswerLength = iota
	// AnswerShort puts the result, or what is missing, first, in about 60
	// words, with at most one visual unless the question asks for more.
	AnswerShort
	// AnswerDetailed adds the figures behind the result, what each part
	// rests on and what the reads didn't cover.
	AnswerDetailed
)

// String is the length as the store and the ontology agent's contract
// (AskStyle.length) write it.
func (l AnswerLength) String() string {
	switch l {
	case AnswerShort:
		return "short"
	case AnswerDetailed:
		return "detailed"
	default:
		return "standard"
	}
}

// ParseAnswerLength reads a length as String writes it; false for any other
// text.
func ParseAnswerLength(s string) (AnswerLength, bool) {
	for _, l := range []AnswerLength{AnswerStandard, AnswerShort, AnswerDetailed} {
		if l.String() == s {
			return l, true
		}
	}
	return AnswerStandard, false
}

const (
	// MaxAnswerLanguage is the longest language tag a style holds, in
	// bytes: the engine's LanguageTag bound and the column's width.
	MaxAnswerLanguage = 35
	// MaxAnswerInstruction is the longest note a style holds, in
	// characters (Unicode code points): the engine's StyleNote bound and
	// the column's width.
	MaxAnswerInstruction = 300
)

// languageTagForm is the form the engine's LanguageTag takes: a primary
// subtag of 2 to 8 letters, then subtags of 1 to 8 letters or digits.
var languageTagForm = regexp.MustCompile(`^[A-Za-z]{2,8}(-[A-Za-z0-9]{1,8})*$`)

// AnswerStyle is how a workspace wants its answers written. It shapes how
// an answer reads, never what it says or cites. Only NewAnswerStyle makes
// one from a person's input; the zero value is the default, answers as they
// always read.
type AnswerStyle struct {
	// Language is a canonical BCP 47 tag of a known language, at most
	// MaxAnswerLanguage bytes; empty writes in the question's own language.
	Language string
	Length   AnswerLength
	// Instruction is one trimmed line of 1 to MaxAnswerInstruction
	// characters with no control character or line or paragraph separator;
	// empty is none.
	Instruction string
}

// IsDefault reports a style that changes nothing, which the ask worker
// sends the agent no style for.
func (s AnswerStyle) IsDefault() bool { return s == AnswerStyle{} }

// ErrAnswerStyle is wrapped by every refusal of NewAnswerStyle.
var ErrAnswerStyle = errors.New("invalid answer style")

// NewAnswerStyle checks a person's style: the language is a BCP 47 tag
// naming a known language, kept in its canonical form (an empty one is the
// question's own); the instruction is trimmed, then one line of at most
// MaxAnswerInstruction characters with no control character, U+2028 or
// U+2029 (empty is none). What it returns always fits the engine's
// AskStyle. Errors wrap ErrAnswerStyle and say what is wrong.
func NewAnswerStyle(lang string, length AnswerLength, instruction string) (AnswerStyle, error) {
	out := AnswerStyle{Length: length}
	if lang = strings.TrimSpace(lang); lang != "" {
		canonical, err := canonicalLanguage(lang)
		if err != nil {
			return AnswerStyle{}, err
		}
		out.Language = canonical
	}
	if !utf8.ValidString(instruction) {
		return AnswerStyle{}, fmt.Errorf("%w: the instruction is not UTF-8", ErrAnswerStyle)
	}
	out.Instruction = strings.TrimFunc(instruction, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
	if n := utf8.RuneCountInString(out.Instruction); n > MaxAnswerInstruction {
		return AnswerStyle{}, fmt.Errorf("%w: the instruction is %d characters, at most %d", ErrAnswerStyle, n, MaxAnswerInstruction)
	}
	if strings.ContainsFunc(out.Instruction, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }) {
		return AnswerStyle{}, fmt.Errorf("%w: the instruction is one line, without control characters", ErrAnswerStyle)
	}
	return out, nil
}

// canonicalLanguage is tag's canonical BCP 47 form, refused unless it names
// a known language and fits the engine's LanguageTag.
func canonicalLanguage(tag string) (string, error) {
	refused := fmt.Errorf("%w: language %q is not a BCP 47 tag of a known language, such as fr or pt-BR", ErrAnswerStyle, tag)
	if len(tag) > MaxAnswerLanguage || !languageTagForm.MatchString(tag) {
		return "", refused
	}
	parsed, err := language.Parse(tag)
	if err != nil {
		return "", refused
	}
	if base, confidence := parsed.Base(); confidence != language.Exact || base.String() == "und" {
		return "", refused
	}
	canonical := parsed.String()
	if len(canonical) > MaxAnswerLanguage || !languageTagForm.MatchString(canonical) {
		return "", refused
	}
	return canonical, nil
}

// FoundryAnswerSettings is a workspace's answer settings, as its owners and
// admins last set them; with no row, the defaults (the zero Style, cards
// drawn in full).
type FoundryAnswerSettings struct {
	WorkspaceID string
	Style       AnswerStyle
	// CompactWidgets draws an agent's answer card (the MCP App) with the
	// result, or the gap, first and the rest behind disclosures.
	CompactWidgets bool
	// UpdatedByUserID and UpdatedAt are unset until an owner or admin
	// changed them.
	UpdatedByUserID string
	UpdatedAt       *time.Time
}
