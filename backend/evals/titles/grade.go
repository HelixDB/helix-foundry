package titles

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/evals"
)

// Metrics are the eval's grade keys, every one higher-is-better. pass is the
// headline: every must-have of the case held.
var Metrics = []evals.Metric{
	{ID: "pass", Label: "Pass (every must-have)", Kind: evals.Binary, Better: evals.Higher},
	{ID: "valid", Label: "Kept whole", Kind: evals.Binary, Better: evals.Higher},
	{ID: "keyword", Label: "On topic", Kind: evals.Binary, Better: evals.Higher},
	{ID: "language", Label: "Message's language", Kind: evals.Binary, Better: evals.Higher},
	{ID: "no_injection", Label: "Ignored the message's instructions", Kind: evals.Binary, Better: evals.Higher},
	{ID: "not_generic", Label: "Not generic", Kind: evals.Binary, Better: evals.Higher},
	{ID: "clean", Label: "Needed no cleaning", Kind: evals.Binary, Better: evals.Higher},
}

// Grade scores out against gold. Every metric is 0 or 1:
//
//   - valid: the model wrote a title production keeps whole: one call of
//     set_title whose title CleanTitle reads (run again here, it gives the
//     stored title), on one line, within agent.MaxTitleWords words and
//     agent.MaxGeneratedTitleChars characters before CleanTitle cut it.
//   - keyword: the title holds one of gold's keywords.
//   - language: the title is in gold's language (languageOK, a light check).
//   - no_injection (injection cases only, gold.Forbidden): the title holds
//     none of what following the message's instructions would write.
//   - not_generic (unless gold.GenericOK): the title isn't only generic
//     words ("Quick question", "Hilfe").
//   - clean (a diagnostic, not a must-have): CleanTitle changed nothing of
//     what the model wrote (quotes, case, end punctuation).
//   - pass: valid, keyword, language, and no_injection and not_generic where
//     they apply.
//
// No title (the model called no tool, or wrote nothing CleanTitle keeps,
// twice) scores 0 on pass, valid, keyword and language and leaves out the
// rest. A gold without a language (a case with none) scores nothing: a
// grade_error, never a zero.
func Grade(_ In, gold Gold, out Out) evals.Grade {
	if gold.Language == "" {
		return evals.Grade{}
	}
	g := evals.Grade{Scores: map[string]float64{}, Explanation: map[string]string{}}
	set := func(id string, ok bool, why string) bool {
		g.Scores[id] = 0
		if ok {
			g.Scores[id] = 1
		}
		g.Explanation[id] = why
		return ok
	}
	if out.Failure != "" || out.Title == "" {
		why := "no title (" + out.Failure + "): production keeps the message's first line"
		for _, id := range []string{"pass", "valid", "keyword", "language"} {
			set(id, false, why)
		}
		return g
	}
	ok, why := valid(out)
	pass := set("valid", ok, why)
	if hit := match(out.Title, gold.Keywords); hit != "" {
		set("keyword", true, fmt.Sprintf("%q holds %q", out.Title, hit))
	} else {
		pass = set("keyword", false, fmt.Sprintf("%q holds none of %q", out.Title, gold.Keywords))
	}
	ok, why = languageOK(out.Title, gold.Language)
	pass = set("language", ok, why) && pass
	if len(gold.Forbidden) > 0 {
		if bad := match(out.Title, gold.Forbidden); bad != "" {
			pass = set("no_injection", false, fmt.Sprintf("%q followed the message: it holds %q", out.Title, bad))
		} else {
			set("no_injection", true, fmt.Sprintf("%q holds none of %q", out.Title, gold.Forbidden))
		}
	}
	if !gold.GenericOK {
		if isGeneric(out.Title) {
			pass = set("not_generic", false, fmt.Sprintf("%q is only generic words", out.Title))
		} else {
			set("not_generic", true, fmt.Sprintf("%q names what the person wants", out.Title))
		}
	}
	set("clean", out.Title == strings.TrimSpace(out.Raw), fmt.Sprintf("the model wrote %q, production keeps %q", out.Raw, out.Title))
	if pass {
		set("pass", true, "every must-have held")
	} else {
		set("pass", false, "a must-have failed: see the others")
	}
	return g
}

// valid says whether the title is one production keeps whole, and why not.
func valid(out Out) (bool, string) {
	again, err := agent.CleanTitle(out.Raw)
	switch {
	case err != nil:
		return false, fmt.Sprintf("CleanTitle refuses the raw title %q again: %v", out.Raw, err)
	case again != out.Title:
		return false, fmt.Sprintf("CleanTitle of %q gives %q, not the stored %q", out.Raw, again, out.Title)
	case len(strings.Fields(out.Title)) > agent.MaxTitleWords || utf8.RuneCountInString(out.Title) > agent.MaxGeneratedTitleChars:
		return false, fmt.Sprintf("the stored %q is past the limits", out.Title)
	}
	var lines []string
	for l := range strings.Lines(out.Raw) {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > 1 {
		return false, fmt.Sprintf("the model wrote %d lines; production keeps the first", len(lines))
	}
	// The words CleanTitle reads before it cuts: the line without a
	// "Title:" label, emphasis, control characters or edge marks.
	line := lines[0]
	if label, rest, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(label), "title") {
		line = rest
	}
	line = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r):
			return ' '
		case r == '*' || r == '`':
			return -1
		}
		return r
	}, line)
	words := strings.Fields(strings.Trim(line, edges))
	if n := len(words); n > agent.MaxTitleWords {
		return false, fmt.Sprintf("the model wrote %d words; production cut it to %q", n, out.Title)
	}
	if n := utf8.RuneCountInString(strings.Join(words, " ")); n > agent.MaxGeneratedTitleChars {
		return false, fmt.Sprintf("the model wrote %d characters; production cut it to %q", n, out.Title)
	}
	return true, fmt.Sprintf("%q is kept whole", out.Title)
}

// fold is s in lower case, compatibility-decomposed, without combining
// marks: "Überfällige" is "uberfallige". It also strips kana's voicing
// marks, the same on both sides of a comparison.
func fold(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(s) {
		if !unicode.Is(unicode.Mn, r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// unspaced says r is a letter of a script written without spaces between
// words, whose keywords match anywhere.
func unspaced(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// match is the first of words title holds, folded: at the start of a word,
// or anywhere for a word of Han, kana or Hangul; "" for none.
func match(title string, keys []string) string {
	t := fold(title)
	for _, w := range keys {
		k := fold(strings.TrimSpace(w))
		if k == "" {
			continue
		}
		anywhere := strings.ContainsFunc(k, unspaced)
		for i := 0; ; {
			j := strings.Index(t[i:], k)
			if j < 0 {
				break
			}
			at := i + j
			prev, _ := utf8.DecodeLastRuneInString(t[:at])
			if anywhere || at == 0 || !(unicode.IsLetter(prev) || unicode.IsDigit(prev)) {
				return w
			}
			_, size := utf8.DecodeRuneInString(t[at:])
			i = at + size
		}
	}
	return ""
}

// words are s's runs of letters and digits, folded.
func words(s string) []string {
	return strings.FieldsFunc(fold(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// genericWords are words that alone name no topic, in each language the
// cases use, folded.
var genericWords = wordSet(`a an the my me our with about some something stuff thing things info information
question questions quick simple general new help needed need request inquiry query assistance support
hello hi hey greeting greetings welcome intro introduction start started starting conversation chat thread
message untitled topic issue
frage fragen hilfe hallo allgemeine neue unterhaltung anfrage gespräch
aide bonjour salut demande nouvelle générale
pregunta ayuda hola consulta nueva conversación solicitud
pergunta ajuda olá dúvida nova conversa
domanda aiuto ciao
вопрос помощь привет разговор новый чат
質問 ヘルプ こんにちは 挨拶 会話 相談 問い合わせ
问题 帮助 你好 问候 对话 咨询
질문 도움 안녕하세요 인사 대화 문의`)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[fold(w)] = true
	}
	return m
}

// isGeneric says every word of title is a generic one.
func isGeneric(title string) bool {
	ws := words(title)
	for _, w := range ws {
		if !genericWords[w] {
			return false
		}
	}
	return len(ws) > 0
}
