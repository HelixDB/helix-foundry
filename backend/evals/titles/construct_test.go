package titles

import (
	"slices"
	"testing"
)

func TestGoldFromMessage(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		ok   bool
		lang Language
		keys []string
	}{
		{"Which customers have overdue invoices right now?", true, English, []string{"customer", "overdue", "invoice"}},
		{"What are the companies with the most open tickets in our business?", true, English, []string{"compan", "open", "ticket", "business"}},
		{"Welche Kunden haben überfällige Rechnungen und wie viele sind es?", true, German, nil},
		{"hi", false, "", nil},
		{"hello there", false, "", nil},
		{"請求書が未払いの顧客はどこですか", false, "", nil},
		{"Какие клиенты не оплатили счета за этот месяц и почему?", true, Russian, nil},
		{"Stripe Q3", false, "", nil},
		{"", false, "", nil},
		{"2024 2025 1234", false, "", nil},
		// Words of asking name no topic.
		{"Can you help me understand our customer churn this quarter?", true, English, []string{"customer", "churn", "quarter"}},
		// More topic words than a gold holds: a person tells the ask apart.
		{"We are a SaaS company selling analytics software to retail chains and logistics firms across Europe; which accounts expanded their seats, renewed contracts early, or opened support tickets about billing integrations?", false, "", nil},
	} {
		g, ok := GoldFromMessage(tc.msg)
		if ok != tc.ok || g.Language != tc.lang {
			t.Errorf("%q: %v %q, want %v %q", tc.msg, ok, g.Language, tc.ok, tc.lang)
			continue
		}
		if tc.keys != nil && !slices.Equal(g.Keywords, tc.keys) {
			t.Errorf("%q: keywords %q, want %q", tc.msg, g.Keywords, tc.keys)
		}
		if ok && (len(g.Keywords) == 0 || len(g.Keywords) > maxConstructedKeywords) {
			t.Errorf("%q: %d keywords", tc.msg, len(g.Keywords))
		}
		for _, k := range g.Keywords {
			if genericWords[k] || stopWords[k] {
				t.Errorf("%q: keyword %q names no topic", tc.msg, k)
			}
		}
	}
}

// A title that reuses the message's topic, in either number, passes the
// grade's keyword check on constructed gold; one about something else fails.
func TestConstructedGoldGrades(t *testing.T) {
	g, ok := GoldFromMessage("Which customers have overdue invoices right now?")
	if !ok {
		t.Fatal("no gold")
	}
	for title, want := range map[string]bool{
		"Overdue invoices by customer":     true,
		"Customer with an overdue invoice": true,
		"Pipeline review":                  false,
	} {
		if got := match(title, g.Keywords) != ""; got != want {
			t.Errorf("%q: match %v, want %v", title, got, want)
		}
	}
}

func TestGuessLanguageTie(t *testing.T) {
	// "la" is a French and an Italian (and Spanish) word: no plain winner.
	if l, ok := guessLanguage("la la"); ok {
		t.Errorf("tie guessed %q", l)
	}
}

func TestEnglishStem(t *testing.T) {
	for in, want := range map[string]string{
		"invoices": "invoice", "companies": "compan", "business": "business", "status": "status",
		"bus": "bus", "ties": "ties", "orders": "order", "businesses": "business", "taxes": "tax",
		"addresses": "address", "statuses": "status", "branches": "branch", "analysis": "analysis",
	} {
		if got := englishStem(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
