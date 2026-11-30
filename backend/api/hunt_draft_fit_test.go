package api

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestADateAtAPositionThePathDoesNotReachIsPointedAtTheRecordThatHasIt(t *testing.T) {
	w := vcWorld(t, "x", nil)
	round := func(at int, prop string) string {
		return fmt.Sprintf(`{"subject":"Company","match":[],"alternatives":[{"name":"a","anchor":{"known":{"name":"k","any":[{"start":{"type":"Company","where":[]},"steps":[],"date":{"at":0,"prop":"first_seen_on"}}]}},"absent":[],
		 "success":{"name":"s","any":[{"start":{"type":"Company","where":[]},"steps":[{"via":"raised","dir":"out","to":"FundingRound","where":[]}],"date":{"at":%d,"prop":%q}}]}}]}`, at, prop)
	}
	for name, tc := range map[string]struct {
		at   int
		prop string
		want uint
	}{
		"past the path":                  {2, "announced_on", 1},
		"a record that lacks it":         {0, "announced_on", 1},
		"right already":                  {1, "announced_on", 1},
		"a property no record has":       {2, "nothing_here", 2},
		"the subject's own, said deeper": {1, "first_seen_on", 0},
	} {
		h := huntOf(t, round(tc.at, tc.prop))
		h.fixDatePositions(w)
		assert.Equal(t, tc.want, h.Alternatives[0].Success.Any[0].Date.At, name)
	}
}

func TestAHuntOverTheQueryLimitGivesUpTheLinkedRecordsThenIsRefusedWithWhy(t *testing.T) {
	w := vcWorld(t, "x", nil)
	many := func(n int) string {
		var cs []string
		for i := range n {
			cs = append(cs, fmt.Sprintf(`{"start":{"type":"Company","where":[{"prop":"sector","op":"=","value":"s%d"}]},"steps":[]}`, i))
		}
		return strings.Join(cs, ",")
	}
	h := huntOf(t, `{"subject":"Company","match":[{"name":"a","any":[`+many(4)+`]},{"name":"b","any":[`+many(4)+`]},{"name":"region","any":[{"start":{"type":"Company","where":[{"prop":"region","op":"=","value":"EU"}]},"steps":[]},
	  {"start":{"type":"Company","where":[{"prop":"region","op":"=","value":"UK"}]},"steps":[]}]}],"alternatives":[]}`)
	h.Match[1].Name = "b"
	h.readTwins(w)
	require.Equal(t, 12, h.queryCount(), "four, four and the place on each record that keeps it")
	h.Match = append(h.Match, draftCriterion{Name: "c", Any: h.Match[0].Any[:3]}, draftCriterion{Name: "d", Any: h.Match[0].Any[:3]})
	h.dropLinkedTwins(w)
	assert.Equal(t, 16, h.queryCount(), "the place stays on the company's own record alone")
	assert.NotEmpty(t, h.notes)
	assert.NoError(t, h.checkQueryCount())
	h.Match = append(h.Match, draftCriterion{Name: "e", Any: h.Match[0].Any[:3]})
	err := h.checkQueryCount()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "19 queries")
}
