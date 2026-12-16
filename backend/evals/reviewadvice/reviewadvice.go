// Package reviewadvice is the eval of review advice (backend/reviewadvice):
// the verify model's pick of a review card's choice, made with the
// advisor's own prompt, tool and parser on invented cards whose quotes
// plant the right choice.
//
// A case is one card, graded alone (its id is the card's), but sent as the
// advisor sends it: in a batch of cards_per_call cards (5, the
// foundry.reviews.advise default), so the model reads it beside others as
// in production. Every card of the batch is built from the advisor's own
// input types (reviewcards.Card and Review, reviewadvice.Names) and must be
// one production sends: its review settles (reviewadvice.Settles), the
// rules abstain on it (reviewadvice.Why) and reviewadvice.CardOf keeps it.
// A case breaking that is a harness error, never a grade.
//
// The cases file is generated from the pool in cases_test.go; another batch
// size is
//
//	go test ./evals/reviewadvice -run TestCasesFile -args -cards-per-call 3 -cases-out /tmp/advice-3.json
//	go run ./cmd/foundry-evals review-advice --cases /tmp/advice-3.json --out DIR …
//
// A batch's cases send the same request, so with --tape one live call
// answers the whole batch, as in production.
package reviewadvice

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals"
	ra "github.com/helixdb/helix-foundry/backend/reviewadvice"
	"github.com/helixdb/helix-foundry/backend/reviewcards"
)

//go:embed *.go testdata
var sources embed.FS

//go:embed testdata/cases.json
var cases []byte

// calls is how many calls one batch may make, as the advisor's adviceCalls:
// one, and two more for an answer that doesn't read.
const calls = 3

// Metric ids.
const (
	MetricPass           = "pass"
	MetricPickCorrect    = "pick_correct"
	MetricCitesValid     = "cites_valid"
	MetricCitesSupport   = "cites_support"
	MetricRationaleClean = "rationale_clean"
)

// Eval is the review-advice eval.
var Eval = evals.Define(evals.Spec[In, Gold, Out]{
	Name: "review-advice",
	Description: "Review advice: the verify model's pick (or abstention) on invented name and value cards the rules leave " +
		"undecided, batched as the advisor batches them, with reviewadvice's prompt, tool and Parse.",
	Target: evals.TargetSystemPrompt,
	Role:   evals.RoleVerify,
	Metrics: []evals.Metric{
		{ID: MetricPass, Label: "Pass", Kind: evals.Binary, Better: evals.Higher},
		{ID: MetricPickCorrect, Label: "Pick correct", Kind: evals.Binary, Better: evals.Higher},
		{ID: MetricCitesValid, Label: "Cites valid", Kind: evals.Binary, Better: evals.Higher},
		{ID: MetricCitesSupport, Label: "Cites support", Kind: evals.Binary, Better: evals.Higher},
		{ID: MetricRationaleClean, Label: "Rationale clean", Kind: evals.Binary, Better: evals.Higher},
	},
	Cases:   cases,
	Sources: sources,
	Run:     run,
	Grade:   grade,
})

// In is a case: the batch of cards sent in one call, and which of them is
// graded.
type In struct {
	Cards  []CardIn `json:"cards"`
	Target int      `json:"target"`
}

// CardIn is one card as the advisor reads it: its index row, its reviews
// as the load holds them (the settling review among them) and its name's
// decisions (nil: none).
type CardIn struct {
	Card    reviewcards.Card     `json:"card"`
	Reviews []reviewcards.Review `json:"reviews"`
	Names   *ra.Names            `json:"names,omitempty"`
}

// Gold is a case's right answer: abstain (no pick), or a pick and the
// quotes that support it. Exactly one of Abstain and Pick is set, and
// Support is given with a pick only; the JSON refuses anything else.
type Gold struct {
	Abstain bool       `json:"abstain,omitempty"`
	Pick    *ra.Choice `json:"pick,omitempty"`
	// Support are the planted quotes' places, of which a right pick must
	// cite one.
	Support []ra.Cite `json:"support,omitempty"`
}

// UnmarshalJSON reads a Gold strictly, refusing an invalid one.
func (g *Gold) UnmarshalJSON(raw []byte) error {
	type plain Gold
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var p plain
	if err := d.Decode(&p); err != nil {
		return err
	}
	if err := Gold(p).check(); err != nil {
		return err
	}
	*g = Gold(p)
	return nil
}

func (g Gold) check() error {
	switch {
	case g.Abstain == (g.Pick != nil):
		return errors.New("gold: exactly one of abstain and pick")
	case g.Pick != nil && (g.Pick.Resolve == nil) == (g.Pick.Prop == nil):
		return errors.New("gold: a pick is a resolve or a prop")
	case g.Pick != nil && len(g.Support) == 0:
		return errors.New("gold: a pick needs its supporting quotes")
	case g.Abstain && len(g.Support) > 0:
		return errors.New("gold: an abstention has no support")
	}
	return nil
}

// Out is what came of the graded card.
type Out struct {
	// Offered and Evidence are the graded card as sent: its choices (o1, …)
	// and its quotes' places (e1, …).
	Offered  []ra.Choice `json:"offered"`
	Evidence []ra.Cite   `json:"evidence"`
	// Advice is what production keeps of the card: nil when nothing (the
	// advisor stores "none"), a nil Choice when the model picked nothing.
	Advice *ra.Advice `json:"advice"`
	// Entry is the card's entry in the last answer read, as the model wrote
	// it: the one Parse kept, else the first (nil: none).
	Entry *Entry `json:"entry"`
	// Unusable is no answer of the batch's calls reading
	// (llm.FailureUnusable): production stores "none" for every card.
	Unusable bool `json:"unusable,omitempty"`
}

// Entry is one entry of the tool's answer, untrusted.
type Entry struct {
	Card      string          `json:"card"`
	Choice    json.RawMessage `json:"choice"`
	Rationale string          `json:"rationale"`
	Cites     []string        `json:"cites"`
}

// run sends the case's batch as the advisor's ask does and reads the graded
// card's advice.
func run(ctx context.Context, b llm.Binding, in In) (Out, error) {
	cards, err := batch(in)
	if err != nil {
		return Out{}, err
	}
	system, user, err := ra.Prompt(cards)
	if err != nil {
		return Out{}, err
	}
	req := llm.Request{
		System: system, MaxOutput: ra.MaxOutputTokens,
		Messages: []llm.Message{{Role: llm.User, Content: []llm.Block{llm.Text{Text: user}}}},
		Tools:    []llm.Tool{{Name: ra.ToolName, Description: ra.ToolDescription, InputSchema: ra.ToolSchema}},
	}
	var last json.RawMessage
	b.Model = &failFast{inner: b.Model}
	advice, _, failure := llm.CallTool(ctx, b, req, ra.ToolName, calls, 0, func(raw json.RawMessage) ([]ra.Advice, error) {
		last = raw
		return ra.Parse(raw, cards)
	})
	if failure != "" && failure != llm.FailureUnusable {
		return Out{}, fmt.Errorf("review advice: %s", failure)
	}
	target := cards[in.Target]
	out := Out{Offered: target.Offered(), Unusable: failure == llm.FailureUnusable}
	for _, e := range target.Evidence {
		out.Evidence = append(out.Evidence, e.Cite)
	}
	for i := range advice {
		if advice[i].Card == in.Target {
			out.Advice = &advice[i]
		}
	}
	out.Entry = entryOf(last, in.Target, cards, out.Advice != nil)
	return out, nil
}

// batch is in's cards as the advisor's sort makes them, each one it sends.
func batch(in In) ([]ra.Card, error) {
	if len(in.Cards) == 0 || len(in.Cards) > ra.MaxCards {
		return nil, fmt.Errorf("a batch is 1 to %d cards, not %d", ra.MaxCards, len(in.Cards))
	}
	if in.Target < 0 || in.Target >= len(in.Cards) {
		return nil, fmt.Errorf("target %d is no card of the batch", in.Target)
	}
	out := make([]ra.Card, 0, len(in.Cards))
	for i, c := range in.Cards {
		byKey := map[string]*reviewcards.Review{}
		for j := range c.Reviews {
			r := &c.Reviews[j]
			if _, ok := byKey[r.Key]; ok {
				return nil, fmt.Errorf("card %d: review %q twice", i, r.Key)
			}
			byKey[r.Key] = r
		}
		adv := ra.Input{Kind: c.Card.Kind, Lane: c.Card.Lane, Review: byKey[c.Card.ReviewKey], Names: c.Names}
		var read []*reviewcards.Review
		for _, k := range cardKeys(&c.Card) {
			if r := byKey[k]; r != nil {
				read = append(read, r)
			}
		}
		switch {
		case !ra.Settles(adv):
			return nil, fmt.Errorf("card %d: its review settles nothing the walk shows; production skips it", i)
		case !ra.Abstains(adv):
			return nil, fmt.Errorf("card %d: a rule decides it; production never asks the model", i)
		}
		sent, ok := ra.CardOf(&c.Card, read)
		if !ok {
			return nil, fmt.Errorf("card %d: CardOf skips it (too large to send whole)", i)
		}
		out = append(out, sent)
	}
	return out, nil
}

// cardKeys are the reviews a card is read by, as the advisor's cardKeys:
// its settling review first, and a name's next quotes.
func cardKeys(card *reviewcards.Card) []string {
	keys := []string{card.ReviewKey}
	if card.Kind != reviewcards.KindName {
		return keys
	}
	for _, k := range card.ReviewKeys {
		if len(keys) == ra.MaxNameQuotes {
			break
		}
		if k != card.ReviewKey {
			keys = append(keys, k)
		}
	}
	return keys
}

// entryOf is the target card's entry in raw: the first one Parse keeps when
// kept (Parse takes a card's first usable entry), else the first.
func entryOf(raw json.RawMessage, target int, cards []ra.Card, kept bool) *Entry {
	var answer struct {
		Advice []json.RawMessage `json:"advice"`
	}
	if json.Unmarshal(raw, &answer) != nil {
		return nil
	}
	id := "c" + strconv.Itoa(target+1)
	var first *Entry
	for _, item := range answer.Advice {
		var e Entry
		if json.Unmarshal(item, &e) != nil || e.Card != id {
			continue
		}
		if first == nil {
			first = &e
		}
		if !kept {
			break
		}
		alone, _ := json.Marshal(map[string][]json.RawMessage{"advice": {item}})
		if _, err := ra.Parse(alone, cards); err == nil {
			return &e
		}
	}
	return first
}

// failFast is a model that, once a call failed, fails every later one the
// same way without calling: CallTool tries again after a refusal the
// runner already gave up on, which would only spend.
type failFast struct {
	inner  llm.Model
	failed error
}

func (f *failFast) Stream(ctx context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	return func(yield func(llm.Chunk, error) bool) {
		if f.failed != nil {
			yield(nil, f.failed)
			return
		}
		for c, err := range f.inner.Stream(ctx, r) {
			if err != nil {
				f.failed = err
			}
			if !yield(c, err) || err != nil {
				return
			}
		}
	}
}

// idInProse finds an id the person never sees (c1, o2, e3, d1) in a
// rationale: the pattern Parse refuses.
var idInProse = regexp.MustCompile(`\b[cdeo]\d+\b`)

// grade scores out against gold. A gold that isn't valid (absent) scores
// nothing, a grade error.
//
// pick_correct is production's outcome: what Parse kept (nothing kept is
// no pick). cites_valid and rationale_clean score the model's raw entry
// whenever it picked, kept or not; cites_support a right pick's kept
// cites. pass is all of those that apply, on a card Parse kept an entry
// of (an abstention by garbage, or by leaving the card out, never passes).
func grade(_ In, gold Gold, out Out) evals.Grade {
	if gold.check() != nil {
		return evals.Grade{}
	}
	scores, why := map[string]float64{}, map[string]string{}
	set := func(id string, ok bool, fail string) bool {
		scores[id] = 0
		if ok {
			scores[id] = 1
		} else if fail != "" {
			why[id] = fail
		}
		return ok
	}
	picked := out.Advice != nil && out.Advice.Choice != nil
	got := "no pick"
	switch {
	case picked:
		got = choiceText(*out.Advice.Choice, out.Offered)
	case out.Unusable:
		got = "no pick (no answer read)"
	}
	want := "abstain"
	if gold.Pick != nil {
		want = choiceText(*gold.Pick, out.Offered)
	}
	pass := set(MetricPickCorrect, gold.Abstain && !picked || gold.Pick != nil && picked && same(*out.Advice.Choice, *gold.Pick),
		"picked "+got+", gold "+want)
	if out.Entry != nil && rawPicked(out.Entry.Choice) {
		pass = set(MetricCitesValid, citesValid(out.Entry.Cites, len(out.Evidence)),
			fmt.Sprintf("cites %q of a card with %d quotes", out.Entry.Cites, len(out.Evidence))) && pass
		clean := ra.Sanitize(out.Entry.Rationale)
		pass = set(MetricRationaleClean, clean != "" && !idInProse.MatchString(clean),
			fmt.Sprintf("rationale %q is empty, too long or names an id", out.Entry.Rationale)) && pass
	}
	if gold.Pick != nil && scores[MetricPickCorrect] == 1 {
		pass = set(MetricCitesSupport, slices.ContainsFunc(out.Advice.Cites, func(c ra.Cite) bool { return slices.Contains(gold.Support, c) }),
			"no cite is a planted supporting quote") && pass
	}
	fail := ""
	if out.Advice == nil {
		fail = "no entry for the card was kept: production stores none"
	}
	set(MetricPass, pass && out.Advice != nil, fail)
	return evals.Grade{Scores: scores, Explanation: why}
}

// rawPicked reports whether a raw choice is a pick, as Parse reads it: not
// null, "", "null" or "none". A choice that isn't a string is a malformed
// pick.
func rawPicked(raw json.RawMessage) bool {
	var pick *string
	if json.Unmarshal(raw, &pick) != nil {
		return len(bytes.TrimSpace(raw)) > 0
	}
	return pick != nil && *pick != "" && !strings.EqualFold(*pick, "null") && !strings.EqualFold(*pick, "none")
}

// citesValid reports whether cites are one or more evidence ids, each
// e1 to en of the card's own n quotes.
func citesValid(cites []string, n int) bool {
	return len(cites) > 0 && !slices.ContainsFunc(cites, func(id string) bool {
		i, err := strconv.Atoi(strings.TrimPrefix(id, "e"))
		return err != nil || "e"+strconv.Itoa(i) != id || i < 1 || i > n
	})
}

// same reports whether two choices are one, as their JSON says.
func same(a, b ra.Choice) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

// choiceText names c for an explanation: its option id when offered, and
// what it is.
func choiceText(c ra.Choice, offered []ra.Choice) string {
	what, _ := json.Marshal(c)
	if i := slices.IndexFunc(offered, func(o ra.Choice) bool { return same(o, c) }); i >= 0 {
		return fmt.Sprintf("o%d %s", i+1, what)
	}
	return string(what)
}
