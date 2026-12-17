package titles

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxConstructedKeywords bounds a constructed gold's keywords.
const maxConstructedKeywords = 12

// GoldFromMessage is a gold made from a real message alone, for cases drawn
// from production (package prodsample), so they are graded without a person:
// the message's language, only when its script or its words tell it plainly,
// and as keywords the message's own topic words, one of which a title of it
// should hold.
//
// ok is false when the message doesn't tell its language plainly, is written
// in a script without spaces (whose topic words can't be told apart here),
// names no topic word (a greeting), or more than a gold holds (a long message
// whose ask can't be told from its background): a person labels those.
//
// A title that names the topic in other words ("Revenue trend" for "how much
// money did we make") misses every keyword: constructed gold is scored apart
// from hand-written gold for that reason.
func GoldFromMessage(msg string) (Gold, bool) {
	lang, ok := guessLanguage(msg)
	if !ok {
		return Gold{}, false
	}
	switch lang {
	case Japanese, Chinese, Korean:
		return Gold{}, false
	}
	seen := map[string]bool{}
	var keys []string
	for _, w := range words(msg) {
		if lang == English {
			w = englishStem(w)
		}
		if utf8.RuneCountInString(w) < 4 || genericWords[w] || stopWords[w] || seen[w] || isNumber(w) {
			continue
		}
		if len(keys) == maxConstructedKeywords {
			return Gold{}, false
		}
		seen[w] = true
		keys = append(keys, w)
	}
	if len(keys) == 0 {
		return Gold{}, false
	}
	return Gold{Language: lang, Keywords: keys}, true
}

// guessLanguage is msg's language when it is plain: a script only one
// language here writes in, or Latin words that one lexicon claims at least
// twice and more often than any other.
func guessLanguage(msg string) (Language, bool) {
	var letters, latin, cyrillic, han, kana, hangul int
	for _, r := range msg {
		if !unicode.IsLetter(r) {
			continue
		}
		letters++
		switch {
		case unicode.Is(unicode.Latin, r):
			latin++
		case unicode.Is(unicode.Cyrillic, r):
			cyrillic++
		case unicode.Is(unicode.Han, r):
			han++
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana++
		case unicode.Is(unicode.Hangul, r):
			hangul++
		}
	}
	if letters == 0 {
		return "", false
	}
	part := func(n int) bool { return 5*n >= 2*letters }
	switch {
	case part(hangul):
		return Korean, true
	case kana > 0 && part(han+kana):
		return Japanese, true
	case kana == 0 && part(han):
		return Chinese, true
	case part(cyrillic):
		return Russian, true
	case 5*latin < 3*letters:
		return "", false
	}
	scores := map[Language]int{}
	for _, w := range words(msg) {
		for l, lex := range lexicons {
			if lex[w] {
				scores[l]++
			}
		}
	}
	var best Language
	top, second := 0, 0
	for l, n := range scores {
		switch {
		case n > top:
			best, top, second = l, n, top
		case n > second:
			second = n
		}
	}
	if top < 2 || top == second {
		return "", false
	}
	return best, true
}

// stopWords are words of four letters or more that name no topic, in the
// languages the check knows, folded: the lexicons can't serve, as they hold
// topic words ("invoice") that tell a language too.
var stopWords = wordSet(`about above after again against also because been before being below between both
could does doing done down during each every from further have having here into just like more most much must
need only other over right same should some such than that their theirs them then there these they this those
through today under until very want were what when where which while whom whose will with would your yours
please thanks thank tell give show list find many much know now
understand understanding looking working trying make making check checking think going using used
currently really last next month week year time first latest recent recently whole able also anything everything
zeig zeigen letzte letzten nächste monat woche jahr
dernier dernière mois semaine année
último última semana
aber alle als auch bitte dass dein diese dieser dieses durch eine einem einen einer haben heute hier können mehr
nach nicht noch oder sein sind über unser unsere viele vom wann warum welche welcher welches wenn werden wie wieviel zeige
avec avoir bien ceux cette dans donne elle être faire leurs mais même montre nous pour plus quand quel quelle
quelles quels sans sont tous tout votre vous
algo como cuál cuáles cuándo cuántos dame donde ellos esta este esto estos hacer muestra nuestro para pero
porque quién sobre tiene todos
algum como dessa desse esta este isso mostre nosso para pelo quais quando quanto quantos sobre todos você
alla anche come dove della delle dello mostra nostro però perché quale quali quando quanti sono tutti
какие какой когда сколько покажи наши наших почему этот эта этой этих для есть`)

// englishStem cuts an English plural to what its singular and plural both
// start with, since a keyword matches from a word's start: "invoices" →
// "invoice", "companies" → "compan", "businesses" → "business", "taxes" →
// "tax". It leaves "business", "status" and short words.
func englishStem(w string) string {
	switch {
	case len(w) > 5 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3]
	case len(w) > 4 && hasAnySuffix(w, "sses", "shes", "ches", "xes", "zes", "uses"):
		return w[:len(w)-2]
	case len(w) > 4 && strings.HasSuffix(w, "s") && !hasAnySuffix(w, "ss", "us", "is"):
		return w[:len(w)-1]
	}
	return w
}

func hasAnySuffix(w string, sufs ...string) bool {
	for _, s := range sufs {
		if strings.HasSuffix(w, s) {
			return true
		}
	}
	return false
}

func isNumber(w string) bool {
	return strings.IndexFunc(w, func(r rune) bool { return !unicode.IsDigit(r) }) < 0
}
