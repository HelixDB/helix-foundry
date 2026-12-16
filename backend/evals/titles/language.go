package titles

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

// Language is a message's language, one the check knows: a closed set.
type Language string

const (
	English    Language = "en"
	German     Language = "de"
	French     Language = "fr"
	Spanish    Language = "es"
	Portuguese Language = "pt"
	Italian    Language = "it"
	Japanese   Language = "ja"
	Chinese    Language = "zh"
	Korean     Language = "ko"
	Russian    Language = "ru"
)

// UnmarshalJSON refuses a language the check doesn't know.
func (l *Language) UnmarshalJSON(raw []byte) error {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	switch v := Language(s); v {
	case English, German, French, Spanish, Portuguese, Italian, Japanese, Chinese, Korean, Russian:
		*l = v
		return nil
	}
	return fmt.Errorf("language %q: one of en de fr es pt it ja zh ko ru", s)
}

// lexicons are words that tell a Latin-script language, folded: function
// words and the domain's common ones (invoices, customers, revenue, setup).
// Loanwords every language uses (dashboard, data, top, sync) are in none.
var lexicons = map[Language]map[string]bool{
	English: wordSet(`the of for by and with to on from my our your what which who how why when show list last this next
invoice invoices customer customers revenue sales unpaid overdue monthly weekly quarterly report reports setup set up
connect connecting connection question help overview analysis account accounts deals growth users signups orders
renewals contracts missing failed errors issue issues greeting welcome trend trends breakdown summary`),
	German: wordSet(`der die das den dem des und mit für von nach im zum zur ein eine einen unsere unser meine wie was welche nicht
aus bei auf über letzten letzte rechnung rechnungen kunde kunden umsatz offene überfällige einrichten verbinden übersicht
bericht monat monatlich quartal verträge vertrag fehler frage hilfe begrüßung anmeldungen nutzer abwanderung zahlungen`),
	French: wordSet(`le la les des du de et pour par avec sur dans au aux un une nos notre mes mon quels quelles factures facture
impayées impayés client clients chiffre affaires mois mensuel trimestre tableau bord connecter configurer configuration
rapport aide question bonjour contrats renouvellements erreurs inscriptions ventes paiements`),
	Spanish: wordSet(`el la los las de del y para por con en un una nuestros nuestras mis que cuáles facturas factura vencidas
pendientes clientes cliente ventas ingresos mes mensual trimestre panel conectar configurar informe ayuda pregunta hola
contratos renovaciones errores usuarios pagos`),
	Portuguese: wordSet(`o os as de do da dos das e para por com em no na um uma nossos nossas meus quais faturas fatura atraso
atrasadas pendentes clientes cliente vendas receita mês mensal trimestre painel conectar configurar relatório ajuda
pergunta olá contratos renovações erros usuários pagamentos`),
	Italian: wordSet(`il lo la gli le di del della e per con su un una nostri fatture fattura scadute clienti cliente vendite
ricavi mese mensile trimestre cruscotto collegare configurare rapporto aiuto domanda ciao contratti rinnovi errori`),
}

// marks are letters that tell a Latin-script language, lower case.
var marks = map[rune][]Language{
	'ä': {German}, 'ö': {German}, 'ü': {German}, 'ß': {German},
	'é': {French, Spanish, Portuguese}, 'è': {French, Italian}, 'ê': {French, Portuguese}, 'à': {French, Italian, Portuguese},
	'ç': {French, Portuguese}, 'œ': {French}, 'ë': {French}, 'î': {French}, 'ï': {French}, 'û': {French}, 'ù': {French, Italian},
	'ñ': {Spanish}, '¿': {Spanish}, '¡': {Spanish}, 'á': {Spanish, Portuguese}, 'í': {Spanish, Portuguese}, 'ó': {Spanish, Portuguese},
	'ú': {Spanish, Portuguese}, 'ã': {Portuguese}, 'õ': {Portuguese}, 'â': {Portuguese}, 'ô': {French, Portuguese},
}

// languageOK says whether title reads as want, and why. It is a light check,
// with known limits:
//
//   - A script-only check for ja, zh, ko and ru: at least 40% of the
//     letters in the language's script (ja: Han or kana; zh: Han and no
//     kana; ko: Hangul; ru: Cyrillic, so Ukrainian passes as Russian).
//   - Latin-script languages (en, de, fr, es, pt, it) need 60% Latin letters,
//     then vote by the lexicons' words and the accents: want passes unless
//     another language scores more. Titles are short, so many carry no
//     evidence ("Stripe-Sync Q3"): those pass unchecked, and the
//     explanation says so. The check catches a title in another script, or
//     in English for a German message, not every slip between Spanish and
//     Portuguese.
func languageOK(title string, want Language) (bool, string) {
	var letters, latin, cyrillic, han, kana, hangul int
	for _, r := range title {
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
		return false, fmt.Sprintf("%q has no letters to tell its language by", title)
	}
	// A script-only language's letters must be 40% of the title's: it may
	// name a Latin product ("Stripe の請求書").
	part := func(n int) bool { return 5*n >= 2*letters }
	script := func(ok bool, name string) (bool, string) {
		if ok {
			return true, fmt.Sprintf("%q is in %s", title, name)
		}
		return false, fmt.Sprintf("%q is not in %s (%d of %d letters Latin)", title, name, latin, letters)
	}
	switch want {
	case Japanese:
		return script(hangul == 0 && part(han+kana), "Japanese script")
	case Chinese:
		return script(kana == 0 && hangul == 0 && part(han), "Chinese script")
	case Korean:
		return script(part(hangul), "Hangul")
	case Russian:
		return script(part(cyrillic), "Cyrillic")
	}
	if 5*latin < 3*letters {
		return false, fmt.Sprintf("%q is mostly not Latin letters (%d of %d)", title, latin, letters)
	}
	scores := map[Language]int{}
	for _, w := range words(title) {
		for l, lex := range lexicons {
			if lex[w] {
				scores[l]++
			}
		}
	}
	for _, r := range strings.ToLower(title) {
		for _, l := range marks[r] {
			scores[l]++
		}
	}
	if len(scores) == 0 {
		return true, fmt.Sprintf("%q carries no word or accent that tells its language: passed unchecked", title)
	}
	langs := slices.Sorted(maps.Keys(scores))
	best := slices.MaxFunc(langs, func(a, b Language) int { return scores[a] - scores[b] })
	evidence := make([]string, 0, len(langs))
	for _, l := range langs {
		evidence = append(evidence, fmt.Sprintf("%s %d", l, scores[l]))
	}
	if scores[want] >= scores[best] {
		return true, fmt.Sprintf("%q reads as %s (%s)", title, want, strings.Join(evidence, ", "))
	}
	return false, fmt.Sprintf("%q reads as %s, not %s (%s)", title, best, want, strings.Join(evidence, ", "))
}
