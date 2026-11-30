package findings

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// rankedCriteria is the VC criteria with a Rank on the amount of the passed alternative's later round (column 2).
func rankedCriteria(t *testing.T) Criteria {
	t.Helper()
	raw := vcCriteriaJSON()
	raw = strings.Replace(raw, `{"at":1,"prop":"announced_on"}]`, `{"at":1,"prop":"announced_on"},{"at":1,"prop":"amount_usd"}]`, 1)
	raw = strings.TrimSuffix(strings.TrimSpace(raw), "}") + `,"rank":{"criterion":"later_round","col":2,"scale":"10000000"}}`
	c, err := ParseCriteria([]byte(raw))
	require.NoError(t, err)
	return c
}

func rankGroups(pairs ...any) string {
	var gs []string
	for i := 0; i < len(pairs); i += 2 {
		gs = append(gs, `{"key":`+entityValue("Company", pairs[i].(string))+`,"results":{"max":`+pairs[i+1].(string)+`},"values":1}`)
	}
	return `{"kind":"fold","groups":[` + strings.Join(gs, ",") + `],"total_groups":` + strconv.Itoa(len(pairs)/2) + `,"total":{"results":{"max":null},"values":` + strconv.Itoa(len(pairs)/2) + `}}`
}

// A criteria with a Rank folds the greatest rank number of its criterion at the screen, and the survivors come
// largest first, newest first among equals; a fold that failed only leaves the order.
func TestScreenFoldsTheRankAndOrdersSurvivorsByIt(t *testing.T) {
	c := rankedCriteria(t)
	ids := []string{"c1", "c2", "c3"}
	reads, err := c.ScreenReads(ids)
	require.NoError(t, err)
	var rank []ScreenRead
	for _, r := range reads {
		if r.Rank {
			rank = append(rank, r)
		}
	}
	require.Len(t, rank, 1, "one fold of the rank column, on the criterion the Rank names")
	require.Equal(t, "later_round", rank[0].Criterion)
	require.Contains(t, string(rank[0].Read), `"fns":["max"]`)
	require.Contains(t, string(rank[0].Read), `"prop":"amount_usd"`)
	require.Len(t, reads, 11)

	out := map[string]Outcome{
		"thesis.0.count":      screenOutcome(groupsOf("c1", "c2", "c3")),
		"passed_deal.0.count": screenOutcome(groupsOf("c1", "c2", "c3")),
		"passed_deal.0.date":  screenOutcome(dateGroups("c1", "2023-01-01", "c2", "2023-01-01", "c3", "2023-01-01")),
		"later_round.0.count": screenOutcome(groupsOf("c1", "c2", "c3")),
		"later_round.0.date":  screenOutcome(dateGroups("c1", "2025-01-01", "c2", "2025-03-01", "c3", "2025-02-01")),
		"later_round.0.rank":  screenOutcome(rankGroups("c1", "6000000", "c2", "9000000", "c3", "58000000")),
	}
	for _, k := range []string{"crm_known.0.count", "no_deal.0.count", "later_round_known.0.count"} {
		out[k] = screenOutcome(groupsOf())
	}
	out["crm_known.0.date"], out["later_round_known.0.date"] = screenOutcome(dateGroups()), screenOutcome(dateGroups())
	got, err := c.Screen(ids, out)
	require.NoError(t, err)
	order := func(s []Screened) (ids []string) {
		for _, x := range Survivors(s, 10) {
			ids = append(ids, x.ID)
		}
		return
	}
	require.Equal(t, []string{"c3", "c2", "c1"}, order(got), "the largest round first, not the newest")

	t.Run("a fold that failed leaves the order by date", func(t *testing.T) {
		out["later_round.0.rank"] = Failed{Code: "budget"}
		got, err := c.Screen(ids, out)
		require.NoError(t, err)
		for _, s := range got {
			require.Equal(t, ScreenPass, s.Verdict, "a rank fold decides nothing")
		}
		require.Equal(t, []string{"c2", "c3", "c1"}, order(got))
	})
	t.Run("a negative number ranks below none read", func(t *testing.T) {
		// c1, the oldest, has no row in the fold; c2 and c3 hold numbers below 0
		out["later_round.0.rank"] = screenOutcome(rankGroups("c2", "-5", "c3", "-2"))
		got, err := c.Screen(ids, out)
		require.NoError(t, err)
		rank := map[string]float64{}
		for _, s := range got {
			rank[s.ID] = s.Rank
		}
		require.Equal(t, map[string]float64{"c1": 0, "c2": -5, "c3": -2}, rank)
		require.Equal(t, []string{"c1", "c3", "c2"}, order(got), "a negative number is a number: it does not stand at 0")
	})
	t.Run("no Rank, no fold", func(t *testing.T) {
		reads, err := vcCriteria(t).ScreenReads(ids)
		require.NoError(t, err)
		for _, r := range reads {
			require.False(t, r.Rank)
		}
	})
}
