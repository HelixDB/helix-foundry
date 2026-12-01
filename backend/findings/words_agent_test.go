package findings

import (
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

// Every sentence an agent may choose says what its numbers are about, in a name of the version (a property, a rule), so
// "40 before, 110 now" is never a bare comparison of counts. The name is a slot like any other: code renders it from the
// version, the model only binds it.
func TestEveryAgentTemplateSaysWhatItIsAbout(t *testing.T) {
	for _, id := range []TemplateID{"agent.count", "agent.share", "agent.change", "agent.gap"} {
		require.Equal(t, "name", TemplateSlots(id)["what"], string(id))
	}
}

func TestAgentSentencesNameTheirSubject(t *testing.T) {
	num := func(s string) Slot { return Slot{V: Num{D: decimal.RequireFromString(s)}} }
	count := func(s string) Slot {
		sl := num(s)
		sl.Unit = UnitCount{Type: "Subscription"}
		return sl
	}
	what := Slot{Unit: UnitName{Kind: NameProp, Type: "Subscription", Name: "ended_on"}}
	for want, r := range map[string]Rendered{
		"61 Subscriptions ended_on.": {Template: "agent.count", Slots: map[string]Slot{"n": count("61"), "what": what}},
		"ended_on: 61 Subscriptions of 455 Subscriptions, 13.4%.": {Template: "agent.share", Slots: map[string]Slot{
			"what": what, "part": count("61"), "total": count("455"), "share": {V: Num{D: decimal.RequireFromString("0.134")}, Unit: UnitPercent{}}}},
		"ended_on: 40 Subscriptions before, 110 Subscriptions now (175%).": {Template: "agent.change", Slots: map[string]Slot{
			"what": what, "before": count("40"), "after": count("110"), "rel": {V: Num{D: decimal.RequireFromString("1.75")}, Unit: UnitPercent{}}}},
		"ended_on: 110 Subscriptions against 40 Subscriptions, a gap of 70 Subscriptions.": {Template: "agent.gap", Slots: map[string]Slot{
			"what": what, "a": count("110"), "b": count("40"), "gap": count("70")}},
	} {
		require.Equal(t, want, plainText(r.Segments(PlainNames{})))
	}
}
