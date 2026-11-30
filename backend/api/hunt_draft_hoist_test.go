package api

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// declined is a hunt over companies of a sector that were passed on, with the conditions each branch of its anchor makes.
func declined(anchors ...string) string {
	alts := ""
	for i, where := range anchors {
		if i > 0 {
			alts += ","
		}
		alts += fmt.Sprintf(`{"name":"a%d","anchor":{"decided":{"name":"passed%d","any":[%s]}},"absent":[]}`, i, i, where)
	}
	return `{"subject":"Company","match":[{"name":"sector","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"contains","value":"ecurity"}]},"steps":[]}]}],"alternatives":[` + alts + `]}`
}

func passed(conds string) string {
	return `{"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"status","op":"=","value":"passed"}` + conds + `]}],"date":{"at":1,"prop":"decided_on"}}`
}

func TestAStageOfADecisionDescribesTheCompany(t *testing.T) {
	w := vcWorld(t, "x", nil)
	h := huntOf(t, declined(passed(`,{"prop":"stage_at_decision","op":"=","value":"series_a"}`)))
	require.NoError(t, h.derive(w))
	assert.Equal(t, []string{`Company -deal_for in-> Deal[status = "passed"]`}, lines(h.Alternatives[0].Anchor["decided"]), "the decision keeps only what is about the decision")
	assert.Equal(t, []string{`Company[sector contains "ecurity"]`}, lines(h.Match[0]))
	assert.Equal(t, []string{
		`Company[stage_at_first_seen = "series_a"]`,
		`Company -deal_for in-> Deal[stage_at_decision = "series_a"]`,
	}, lines(h.Match[1]), "the stage is the company's whether it was kept on its own record or on any deal")
}

func TestAStageAndAPlaceOfADecisionAreHoistedTogether(t *testing.T) {
	w := vcWorld(t, "x", nil)
	h := huntOf(t, declined(
		passed(`,{"prop":"stage_at_decision","op":"=","value":"seed"},{"prop":"region_at_decision","op":"=","value":"EU"}`),
		passed(`,{"prop":"stage_at_decision","op":"=","value":"seed"},{"prop":"region_at_decision","op":"=","value":"EU"}`)))
	require.NoError(t, h.derive(w))
	assert.Equal(t, []string{`Company -deal_for in-> Deal[status = "passed"]`}, lines(h.Alternatives[1].Anchor["decided"]))
	assert.Len(t, h.Match, 2)
	assert.Equal(t, []string{
		`Company[region_at_first_seen = "EU"][stage_at_first_seen = "seed"]`,
		`Company -deal_for in-> Deal[region_at_decision = "EU"][stage_at_decision = "seed"]`,
	}, lines(h.Match[1]), "a stage and a place the company had at once stay one record")
}

func TestBranchesOfOneAnchorAreEachAPlace(t *testing.T) {
	w := vcWorld(t, "x", nil)
	h := huntOf(t, declined(passed(`,{"prop":"region_at_decision","op":"=","value":"EU"}`)+","+passed(`,{"prop":"region_at_decision","op":"=","value":"UK"}`)))
	require.NoError(t, h.derive(w))
	assert.Equal(t, []string{`Company -deal_for in-> Deal[status = "passed"]`}, lines(h.Alternatives[0].Anchor["decided"]), "two branches that differ only in what was moved are one")
	assert.Equal(t, []string{
		`Company[region_at_first_seen = "EU"]`,
		`Company -deal_for in-> Deal[region_at_decision = "EU"]`,
		`Company[region_at_first_seen = "UK"]`,
		`Company -deal_for in-> Deal[region_at_decision = "UK"]`,
	}, lines(h.Match[1]))
}

func TestWhatTheAlternativesDoNotShareStaysWithTheirDecision(t *testing.T) {
	w := vcWorld(t, "x", nil)
	for name, hunt := range map[string]string{
		"a branch with no such test":   declined(passed(`,{"prop":"stage_at_decision","op":"=","value":"seed"}`), passed(``)),
		"branches that differ in them": declined(passed(`,{"prop":"stage_at_decision","op":"=","value":"seed"}`), passed(`,{"prop":"stage_at_decision","op":"=","value":"series_a"}`)),
		"a test that is no equality":   declined(passed(`,{"prop":"stage_at_decision","op":"!=","value":"seed"}`)),
		"a property with no twin":      declined(passed(`,{"prop":"sector_at_decision","op":"=","value":"security"}`)),
	} {
		h := huntOf(t, hunt)
		before := lines(h.Alternatives[0].Anchor["decided"])
		_ = h.derive(w)
		assert.Len(t, h.Match, 1, name)
		assert.Equal(t, before, lines(h.Alternatives[0].Anchor["decided"]), name)
	}
}

func TestAStageTheMatchAlreadyTestsIsNotAskedTwice(t *testing.T) {
	w := vcWorld(t, "x", nil)
	h := huntOf(t, `{"subject":"Company","match":[{"name":"stage","any":[{"start":{"type":"Company","where":[{"prop":"stage","op":"=","value":"seed"}]},"steps":[]}]}],
	 "alternatives":[{"name":"a","anchor":{"decided":{"name":"p","any":[`+passed(`,{"prop":"stage_at_decision","op":"=","value":"seed"}`)+`]}},"absent":[]}]}`)
	require.NoError(t, h.derive(w))
	assert.Len(t, h.Match, 1)
	assert.Equal(t, []string{`Company -deal_for in-> Deal[status = "passed"]`}, lines(h.Alternatives[0].Anchor["decided"]))
}

func TestAHuntWithNoRoomInItsMatchIsLeftAsWritten(t *testing.T) {
	w := vcWorld(t, "x", nil)
	h := huntOf(t, declined(passed(`,{"prop":"stage_at_decision","op":"=","value":"seed"}`)))
	for i := 0; i < 5; i++ {
		h.Match = append(h.Match, draftCriterion{Name: fmt.Sprintf("m%d", i), Any: h.Match[0].Any})
	}
	h.hoistTwins(w)
	assert.Len(t, h.Match, 6)
	assert.Contains(t, lines(h.Alternatives[0].Anchor["decided"])[0], `stage_at_decision = "seed"`)
}

func TestTheHoistedCriterionHasAFreeName(t *testing.T) {
	w := vcWorld(t, "x", nil)
	h := huntOf(t, declined(passed(`,{"prop":"stage_at_decision","op":"=","value":"seed"}`)))
	h.Match[0].Name = "subject_as_it_was"
	h.hoistTwins(w)
	assert.Equal(t, "subject_as_it_was_2", h.Match[1].Name)
}

func TestAnAnchorThatIsTheSubjectsOwnRecordIsLeftAlone(t *testing.T) {
	w := vcWorld(t, "x", nil)
	h := huntOf(t, `{"subject":"Company","match":[{"name":"sector","any":[{"start":{"type":"Company","where":[{"prop":"sector","op":"contains","value":"ecurity"}]},"steps":[]}]}],
	 "alternatives":[{"name":"a","anchor":{"known":{"name":"seen","any":[{"start":{"type":"Company","where":[{"prop":"stage_at_first_seen","op":"=","value":"seed"}]},"steps":[],"date":{"at":0,"prop":"first_seen_on"}}]}},"absent":[]}]}`)
	h.hoistTwins(w)
	assert.Len(t, h.Match, 1)
}
