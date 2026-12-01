package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

// A hand-written hunt for the fixture's "never decided on or spoke to in the last six months" text, with the period as a
// moving window, finds the set the text means over the fund's tables: what the scorer measures is the draft.
func TestAMovingWindowDraftFindsWhatTheTextMeans(t *testing.T) {
	const fixtures, bundle = "../../tests/findings/vc/", "../sample/vc.json"
	engine, err := score.LoadVCEngine(fixtures+"vc.sql", bundle)
	require.NoError(t, err)
	schema, err := score.SampleSchema(bundle)
	require.NoError(t, err)
	drafts, err := score.LoadDrafts(fixtures + "drafts.json")
	require.NoError(t, err)
	planted, err := score.LoadVCPlanted(fixtures + "planted.json")
	require.NoError(t, err)

	where := func(prop string, values ...string) string {
		var qs []string
		for _, v := range values {
			qs = append(qs, fmt.Sprintf(`{"start":{"type":"Company","where":[{"prop":%q,"op":%q,"value":%q}]},"steps":[]}`, prop, "contains", v))
		}
		return strings.Join(qs, ",")
	}
	// the region is a property of the company, or the one it was first seen in when that is empty
	region := func(prop, op, value string) string {
		return fmt.Sprintf(`{"start":{"type":"Company","where":[{"prop":%q,"op":%q,"value":%q}]},"steps":[]}`, prop, op, value)
	}
	deal := func(cond string) string {
		return `{"start":{"type":"Company","where":[]},"steps":[{"via":"deal_for","dir":"in","to":"Deal","where":[` + cond + `]}]}`
	}
	round := func(currency string) string {
		return fmt.Sprintf(`{"start":{"type":"Company","where":[]},"steps":[{"via":"raised","dir":"out","to":"FundingRound","where":[{"prop":"amount","op":">=","value":5000000},{"prop":"amount_currency","op":"=","value":%q}]}],"date":{"at":1,"prop":"announced_on"}}`, currency)
	}
	sketch := `{"subject":"Company","identity":"domain",
	 "match":[{"name":"sector","any":[` + where("sector", "evtools", "ev tools", "eloper Tools", "eloper tools") + `]},
	          {"name":"region","any":[` + region("region", "starts_with", "US") + "," + region("region", "=", "United States") + "," +
		region("region_at_first_seen", "starts_with", "US") + "," + region("region_at_first_seen", "=", "United States") + `]}],
	 "alternatives":[{"name":"known","anchor":{"known":{"name":"in_crm","any":[{"start":{"type":"Company","where":[]},"steps":[],"date":{"at":0,"prop":"created_at"}}]}},
	  "absent":[{"name":"no_decision","said":"never decided on","any":[` + deal(`{"prop":"decided_on","op":"not_null"}`) + `]},
	            {"name":"no_recent_contact","said":"spoke to in the last six months","any":[` + deal(`{"prop":"last_interaction_on","op":">=","value":"today-180d"}`) + `]}],
	  "success":{"name":"round","any":[` + round("USD") + `,` + round("EUR") + `,` + round("GBP") + `]}}]}`
	require.True(t, json.Valid([]byte(sketch)))
	var goal string
	for _, d := range drafts {
		if d.ID == "devtools_us_cold" {
			goal = d.Text
		}
	}
	world := vcWorld(t, goal, nil)
	got, err := parseDraft(world, json.RawMessage(sketch))
	require.NoError(t, err)

	leads, err := engine.Leads(got.criteria, schema.Fills)
	require.NoError(t, err)
	for _, d := range drafts {
		if d.ID != "devtools_us_cold" {
			continue
		}
		recall, precision := score.SetScore(leads, planted.WithoutDocuments(d.Answer))
		assert.Equal(t, 1.0, recall, "found %v", leads)
		assert.Equal(t, 1.0, precision, "found %v", leads)
		return
	}
	t.Fatal("no devtools_us_cold draft case")
}

func TestAMovingDayTheEngineCannotReadIsFixedOrRefused(t *testing.T) {
	w := supportWorld("x", nil)
	for value, want := range map[string]string{"today-180": "today-180d", "today": "today", "today-30d": "today-30d", "today+7": "today+7d"} {
		h := huntOf(t, `{"subject":"Customer","match":[{"name":"fit","any":[{"start":{"type":"Customer","where":[{"prop":"joined_on","op":"<=","value":"`+value+`"}]},"steps":[]}]}],"alternatives":[]}`)
		require.NoError(t, h.readMovingDays(w), value)
		assert.Equal(t, `"`+want+`"`, string(h.Match[0].Any[0].Start.Where[0].Value), value)
	}
	for _, value := range []string{"today-six months", "today-180 days", "today-6m", "todayish", "today-"} {
		h := huntOf(t, `{"subject":"Customer","match":[{"name":"fit","any":[{"start":{"type":"Customer","where":[{"prop":"joined_on","op":"<=","value":"`+value+`"}]},"steps":[]}]}],"alternatives":[]}`)
		err := h.derive(w)
		require.Error(t, err, value)
		assert.Contains(t, err.Error(), "is not a day", value)
	}
	h := huntOf(t, `{"subject":"Customer","match":[{"name":"fit","any":[{"start":{"type":"Customer","where":[{"prop":"area","op":"=","value":"today-in-history"},{"prop":"employees","op":">=","value":5}]},"steps":[]}]}],"alternatives":[]}`)
	require.NoError(t, h.readMovingDays(w), "a text that starts with today is no day")
	assert.Equal(t, `"today-in-history"`, string(h.Match[0].Any[0].Start.Where[0].Value))
}
