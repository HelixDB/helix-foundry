package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

func ExampleNewAnswerStyle() {
	style, err := NewAnswerStyle("PT-br", AnswerShort, "  Use plain words. \n")
	fmt.Printf("%q %s %q %v\n", style.Language, style.Length, style.Instruction, err)
	_, err = NewAnswerStyle("klingon please", AnswerStandard, "")
	fmt.Println(err)
	// Output:
	// "pt-BR" short "Use plain words." <nil>
	// invalid answer style: language "klingon please" is not a BCP 47 tag of a known language, such as fr or pt-BR
}

func ExampleParseAnswerLength() {
	fmt.Println(ParseAnswerLength("detailed"))
	fmt.Println(ParseAnswerLength("brief"))
	// Output:
	// detailed true
	// standard false
}

// Every length reads back as it is written, and the zero value is standard.
func TestAnswerLengthRoundTrips(t *testing.T) {
	for _, l := range []AnswerLength{AnswerStandard, AnswerShort, AnswerDetailed} {
		if got, ok := ParseAnswerLength(l.String()); !ok || got != l {
			t.Errorf("%s reads back as %s, %v", l, got, ok)
		}
	}
	var zero AnswerLength
	if zero != AnswerStandard || AnswerLength(9).String() != "standard" {
		t.Error("the zero length, and any other, is standard")
	}
	if _, ok := ParseAnswerLength(""); ok {
		t.Error("an empty length is none")
	}
}

func TestNewAnswerStyle(t *testing.T) {
	widest := strings.Repeat("😀", MaxAnswerInstruction)
	for _, c := range []struct {
		name, language, instruction string
		want                        AnswerStyle
	}{
		{name: "nothing is the default", want: AnswerStyle{}},
		{name: "a language in its canonical form", language: "zh-hant-tw", want: AnswerStyle{Language: "zh-Hant-TW"}},
		{name: "a bare language", language: " fr ", want: AnswerStyle{Language: "fr"}},
		{name: "a blank instruction is none", instruction: " \t\u00a0\uFEFF\n", want: AnswerStyle{}},
		{name: "300 characters, counted as code points", instruction: widest, want: AnswerStyle{Instruction: widest}},
		{name: "trimmed of its line ends", instruction: "\r\nBe brief.\u0085\n", want: AnswerStyle{Instruction: "Be brief."}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := NewAnswerStyle(c.language, AnswerStandard, c.instruction)
			if err != nil || got != c.want {
				t.Fatalf("got %#v, %v; want %#v", got, err, c.want)
			}
			if got.IsDefault() != (c.want == AnswerStyle{}) {
				t.Errorf("IsDefault %v", got.IsDefault())
			}
		})
	}
	for _, c := range []struct{ name, language, instruction, says string }{
		{name: "an unknown language", language: "xx", says: "known language"},
		{name: "a word", language: "english", says: "known language"},
		{name: "undetermined", language: "und", says: "known language"},
		{name: "a region alone", language: "und-US", says: "known language"},
		{name: "spaces in a tag", language: "en US", says: "known language"},
		{name: "a private use tag", language: "x-klingon", says: "known language"},
		{name: "past 35 bytes", language: "en-" + strings.Repeat("abcdefgh-", 4), says: "known language"},
		{name: "301 characters", instruction: widest + "!", says: "301 characters, at most 300"},
		{name: "two lines", instruction: "One.\nTwo.", says: "one line"},
		{name: "a tab", instruction: "One.\tTwo.", says: "one line"},
		{name: "a line separator", instruction: "One.\u2028Two.", says: "one line"},
		{name: "a paragraph separator", instruction: "One.\u2029Two.", says: "one line"},
		{name: "a C1 control", instruction: "One.\u0085Two.", says: "one line"},
		{name: "DEL", instruction: "One.\u007fTwo.", says: "one line"},
		{name: "not UTF-8", instruction: "caf\xe9", says: "not UTF-8"},
	} {
		t.Run("refuses "+c.name, func(t *testing.T) {
			_, err := NewAnswerStyle(c.language, AnswerShort, c.instruction)
			if !errors.Is(err, ErrAnswerStyle) || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("got %v, want an answer style error saying %q", err, c.says)
			}
		})
	}
	if s, _ := NewAnswerStyle("", AnswerDetailed, ""); s.IsDefault() {
		t.Error("a length alone is a style")
	}
}

// The site checks a style's language as NewAnswerStyle does
// (src/shared/answer-style.ts); both read testdata/answer-languages.json, so
// either drifting fails its own tests. Where the two libraries read a tag
// apart, what the site sends is one the backend keeps as it is.
func TestAnswerLanguagesShared(t *testing.T) {
	raw, err := os.ReadFile("testdata/answer-languages.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Tag                      string
			Canonical, Backend, Site *string
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("no cases")
	}
	keeps := func(tag string) (string, bool) {
		s, err := NewAnswerStyle(tag, AnswerStandard, "")
		return s.Language, err == nil
	}
	for _, c := range fixture.Cases {
		want := c.Canonical
		if c.Backend != nil || c.Site != nil {
			want = c.Backend
			if c.Site != nil {
				if got, ok := keeps(*c.Site); !ok || got != *c.Site {
					t.Errorf("%q: the site sends %q, which the backend reads as %q (kept %v)", c.Tag, *c.Site, got, ok)
				}
			}
		}
		got, ok := keeps(c.Tag)
		switch {
		case want == nil && ok:
			t.Errorf("%q: kept as %q, want refused", c.Tag, got)
		case want != nil && (!ok || got != *want):
			t.Errorf("%q: got %q (kept %v), want %q", c.Tag, got, ok, *want)
		}
	}
}
