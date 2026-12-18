package reviewadvice

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	ra "github.com/helixdb/helix-foundry/backend/reviewadvice"
	"github.com/helixdb/helix-foundry/backend/reviewcards"
)

// defaultCardsPerCall is foundry.reviews.advise.cards_per_call's default,
// which testdata/cases.json is batched by.
const defaultCardsPerCall = 5

var (
	update       = flag.Bool("update", false, "rewrite testdata/cases.json from the pool")
	cardsPerCall = flag.Int("cards-per-call", defaultCardsPerCall, "cards one call is sent with -cases-out, 1 to 10")
	casesOut     = flag.String("cases-out", "", "write the pool's cases, batched -cards-per-call a call, to this file")
)

// The cases file is the pool batched by the default; -cases-out writes
// another batch size for --cases.
func TestCasesFile(t *testing.T) {
	if *casesOut != "" {
		raw, err := casesFile(*cardsPerCall)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(*casesOut, raw, 0o644))
		t.Logf("wrote %s, %d cards a call", *casesOut, *cardsPerCall)
		return
	}
	raw, err := casesFile(defaultCardsPerCall)
	require.NoError(t, err)
	if *update {
		require.NoError(t, os.WriteFile("testdata/cases.json", raw, 0o644))
		return
	}
	assert.True(t, bytes.Equal(raw, cases), "testdata/cases.json is stale: go test ./evals/reviewadvice -run TestCasesFile -update")
}

func readCases(t *testing.T, raw []byte) []caseJSON {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var out []caseJSON
	require.NoError(t, d.Decode(&out))
	return out
}

// Every case loads, is a card production sends, and has a gold its card
// can show; every stratum has at least 4 cases, 40 in all.
func TestEveryCaseIsSent(t *testing.T) {
	loaded, err := Eval.Load(cases)
	require.NoError(t, err)
	all := readCases(t, cases)
	require.Len(t, loaded, len(all))
	require.GreaterOrEqual(t, len(all), 40)
	per := map[string]int{}
	for _, c := range all {
		per[c.Tags[0]]++
		sent, err := batch(c.Input)
		require.NoError(t, err, c.ID)
		target := sent[c.Input.Target]
		in := c.Input.Cards[c.Input.Target]
		why := ra.Why(ra.Input{Kind: in.Card.Kind, Lane: in.Card.Lane, Review: &in.Reviews[0], Names: in.Names})
		assert.Contains(t, []string{ra.WhyTiedCandidates, ra.WhyValuesSplit, ra.WhyFewQuotes}, why, c.ID)
		if c.Tags[0] == stratumFew {
			assert.Equal(t, ra.WhyFewQuotes, why, c.ID)
			assert.True(t, c.Gold.Abstain, c.ID)
		}
		require.NoError(t, c.Gold.check(), c.ID)
		var places []ra.Cite
		for _, e := range target.Evidence {
			places = append(places, e.Cite)
		}
		for _, s := range c.Gold.Support {
			assert.Contains(t, places, s, "%s: a supporting quote the card doesn't send", c.ID)
		}
		if c.Gold.Pick == nil {
			continue
		}
		at := slices.IndexFunc(target.Offered(), func(o ra.Choice) bool { return same(o, *c.Gold.Pick) })
		require.GreaterOrEqual(t, at, 0, "%s: gold isn't offered", c.ID)
		for _, e := range target.Evidence {
			if slices.Contains(c.Gold.Support, e.Cite) && target.Kind == reviewcards.KindValue {
				assert.Equal(t, at, e.States, "%s: a supporting quote states another value", c.ID)
			}
		}
	}
	for _, st := range strata {
		assert.GreaterOrEqual(t, per[st], 4, st)
	}
	assert.Len(t, per, len(strata))
}

// Every batch size the setting allows makes cases production sends; any
// other is refused.
func TestBatchSizes(t *testing.T) {
	for n := 1; n <= ra.MaxCards; n++ {
		raw, err := casesFile(n)
		require.NoError(t, err)
		for _, c := range readCases(t, raw) {
			assert.LessOrEqual(t, len(c.Input.Cards), n)
			_, err := batch(c.Input)
			require.NoError(t, err, "%d a call: %s", n, c.ID)
		}
	}
	for _, n := range []int{0, ra.MaxCards + 1} {
		_, err := casesFile(n)
		assert.Error(t, err, n)
	}
}

// What one call sends, as a rough input-token estimate (bytes of the system
// prompt, the user message and the tool, over 4).
func TestRequestSize(t *testing.T) {
	seen := map[string]bool{}
	total, batches := 0, 0
	for _, c := range readCases(t, cases) {
		sent, err := batch(c.Input)
		require.NoError(t, err)
		system, user, err := ra.Prompt(sent)
		require.NoError(t, err)
		if seen[user] {
			continue
		}
		seen[user] = true
		total += len(system) + len(user) + len(ra.ToolName) + len(ra.ToolDescription) + len(ra.ToolSchema)
		batches++
	}
	t.Logf("%d batches; about %d input tokens a call (bytes/4, an estimate)", batches, total/batches/4)
}
