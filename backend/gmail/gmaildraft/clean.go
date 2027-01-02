package gmaildraft

import (
	"strings"
	"unicode"
)

// Clean is s without what doesn't show: control characters but line breaks
// and tabs, format characters, variation selectors and the other characters
// Unicode has programs ignore. What a reader would miss stays: a joiner or an
// emoji's selector inside an emoji, a joiner between two letters of a script
// that writes with them, and the Arabic marks that are format characters but
// show. A line break of another kind is an ordinary one.
func Clean(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n").Replace(strings.ToValidUTF8(s, ""))
	runes := []rune(s)
	at := func(i int) rune {
		if i < 0 || i >= len(runes) {
			return 0
		}
		return runes[i]
	}
	var b strings.Builder
	for i, r := range runes {
		switch {
		case r == '\n' || r == '\t':
		case r == '\ufe0f':
			// After an emoji, or a digit whose keycap follows.
			if !emoji(at(i-1)) && !(at(i+1) == '\u20e3' && strings.ContainsRune("0123456789#*", at(i-1))) {
				continue
			}
		case r == '\u200d' || r == '\u200c':
			before := at(i - 1)
			if before == '\ufe0f' {
				before = at(i - 2)
			}
			if !(r == '\u200d' && emoji(before) && emoji(at(i+1))) && !joins(at(i-1), at(i+1)) {
				continue
			}
		case unicode.Is(unicode.Prepended_Concatenation_Mark, r):
		case unicode.IsControl(r), unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point),
			// The tags and what is set aside beside them, and the braille
			// pattern of no dots.
			r >= 0xe0000 && r <= 0xe0fff, r == '\u2800':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// emoji reports whether r can be one's base: a picture or its skin tone, or
// one of the marks an emoji's selector makes a picture.
func emoji(r rune) bool {
	return r > 0x7f && unicode.In(r, unicode.So) || r >= 0x1f000 && r <= 0x1faff || strings.ContainsRune("‼⁉〰〽↔▶◀◽◾◻◼♾⤴⤵", r)
}

// joining are the scripts that write some words with a joiner, or with one
// that keeps two letters apart.
var joining = []*unicode.RangeTable{unicode.Arabic, unicode.Syriac, unicode.Mongolian, unicode.Nko, unicode.Devanagari, unicode.Bengali, unicode.Gurmukhi,
	unicode.Gujarati, unicode.Oriya, unicode.Tamil, unicode.Telugu, unicode.Kannada, unicode.Malayalam, unicode.Sinhala, unicode.Khmer, unicode.Myanmar, unicode.Tibetan}

// joins reports whether a and b, on either side of a joiner, are of one
// script that needs it: letters, or the marks a letter carries.
func joins(a, b rune) bool {
	for _, script := range joining {
		if unicode.Is(script, a) && unicode.Is(script, b) {
			return unicode.In(a, unicode.L, unicode.M) && unicode.In(b, unicode.L, unicode.M)
		}
	}
	return false
}

// cleanFounders is Clean of text a model wrote, which may hide something in
// its spacing: one space for each run of any kind, none at either end of a
// line, and at most two line breaks in a row.
func cleanFounders(s string) string {
	lines := strings.Split(Clean(s), "\n")
	out := lines[:0]
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" || len(out) > 0 && out[len(out)-1] != "" {
			out = append(out, line)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// oneLine is s with a space for each line break and tab.
func oneLine(s string) string {
	return strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ", "\u2028", " ", "\u2029", " ").Replace(s)
}
