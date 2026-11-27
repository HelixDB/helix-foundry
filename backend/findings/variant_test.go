package findings

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDeltaApply(t *testing.T) {
	c := vcCriteria(t)
	before, _ := c.JSON()
	str := func(s string) json.RawMessage { return mustJSON(s) }

	t.Run("a synonym adds a branch", func(t *testing.T) {
		d := AddValues{At: CondAt{"thesis", 0, -1, 0}, Values: []json.RawMessage{str("Developer Tools"), str("dev tools")}}
		out, err := d.Apply(c)
		require.NoError(t, err)
		require.Len(t, out.Match[0].Any, 3)
		require.Contains(t, string(out.Match[0].Any[1]), "Developer Tools")
		require.Contains(t, string(out.Match[0].Any[2]), "dev tools")
		_, err = out.Check(vcSchema())
		require.NoError(t, err)
		after, _ := c.JSON()
		require.Equal(t, string(before), string(after), "the confirmed criteria are not touched")
	})
	t.Run("too many branches", func(t *testing.T) {
		d := AddValues{At: CondAt{"thesis", 0, -1, 0}, Values: []json.RawMessage{str("a"), str("b"), str("c"), str("d")}}
		_, err := d.Apply(c)
		require.Error(t, err)
	})
	t.Run("exclude values narrows the branch", func(t *testing.T) {
		out, err := ExcludeValues{At: CondAt{"thesis", 0, -1, 0}, Values: []json.RawMessage{str("crypto devtools")}}.Apply(c)
		require.NoError(t, err)
		require.Contains(t, string(out.Match[0].Any[0]), `"op":"!="`)
		require.Contains(t, string(out.Match[0].Any[0]), "crypto devtools")
	})
	t.Run("drop a condition", func(t *testing.T) {
		out, err := DropCondition{At: CondAt{"thesis", 0, -1, 0}}.Apply(c)
		require.NoError(t, err)
		require.NotContains(t, string(out.Match[0].Any[0]), "devtools")
	})
	t.Run("never from an anchor or a success", func(t *testing.T) {
		for _, name := range []string{"passed_deal", "later_round", "crm_known"} {
			_, err := DropCondition{At: CondAt{name, 0, 0, 0}}.Apply(c)
			require.ErrorContains(t, err, "cannot be dropped", name)
		}
		out, err := DropCondition{At: CondAt{"no_deal", 0, 0, 0}}.Apply(c)
		require.Error(t, err, "an absence with no conditions has none to drop")
		_ = out
	})
	t.Run("an absence's condition may go", func(t *testing.T) {
		raw := string(mustMarshal(t, c))
		_ = raw
		out, err := DropCondition{At: CondAt{"thesis", 0, -1, 0}}.Apply(c)
		require.NoError(t, err)
		require.NotNil(t, out)
	})
	t.Run("a condition that does not exist", func(t *testing.T) {
		for _, at := range []CondAt{{"thesis", 0, -1, 5}, {"thesis", 3, -1, 0}, {"thesis", 0, 4, 0}, {"nope", 0, -1, 0}} {
			_, err := AddValues{At: at, Values: []json.RawMessage{str("x")}}.Apply(c)
			require.Error(t, err, "%+v", at)
			_, err = ExcludeValues{At: at, Values: []json.RawMessage{str("x")}}.Apply(c)
			require.Error(t, err, "%+v", at)
		}
	})
	t.Run("a query is added to a criterion", func(t *testing.T) {
		q := c.Match[0].Any[0]
		out, err := AddAny{Criterion: "later_round", Query: q}.Apply(c)
		require.NoError(t, err)
		require.Len(t, out.Alts[0].Success.Any, 2)
		out, err = AddAny{Criterion: "passed_deal", Query: q}.Apply(c)
		require.NoError(t, err)
		require.Len(t, out.Alts[0].Anchor.criterion().Any, 2)
		_, err = AddAny{Criterion: "no_deal", Query: q}.Apply(c)
		require.NoError(t, err)
	})
	t.Run("an alternative is added, up to three", func(t *testing.T) {
		alt := Alternative{Name: "path", Anchor: Known{Criterion{Name: "path_known", Any: c.Alts[1].Anchor.criterion().Any}, 1}}
		out, err := AddAlternative{Alternative: alt}.Apply(c)
		require.NoError(t, err)
		require.Len(t, out.Alts, 3)
		alt.Name = "path2"
		alt.Anchor = Known{Criterion{Name: "path_known2", Any: alt.Anchor.criterion().Any}, 1}
		_, err = AddAlternative{Alternative: alt}.Apply(out)
		require.Error(t, err)
		_, err = AddAlternative{Alternative: Alternative{Name: "dup", Anchor: c.Alts[0].Anchor}}.Apply(c)
		require.Error(t, err, "its criteria names are already taken")
	})
}

func mustMarshal(t *testing.T, c Criteria) []byte {
	raw, err := c.JSON()
	require.NoError(t, err)
	return raw
}

func TestVariantFingerprint(t *testing.T) {
	a := AddValues{At: CondAt{"thesis", 0, -1, 0}, Values: []json.RawMessage{mustJSON("b"), mustJSON("a")}}
	b := AddValues{At: CondAt{"thesis", 0, -1, 0}, Values: []json.RawMessage{mustJSON("a"), mustJSON("b")}}
	require.Equal(t, VariantFingerprint(a), VariantFingerprint(b), "the order of values is not part of it")
	require.NotEqual(t, VariantFingerprint(a), VariantFingerprint(ExcludeValues(a)))
	require.NotEqual(t, VariantFingerprint(a), VariantFingerprint(AddValues{At: CondAt{"thesis", 1, -1, 0}, Values: a.Values}))
	require.NotEqual(t, VariantFingerprint(DropCondition{At: a.At}), VariantFingerprint(AddAny{Criterion: "thesis", Query: json.RawMessage(`{"a":1}`)}))
	c := vcCriteria(t)
	require.NotEqual(t, VariantFingerprint(AddAlternative{Alternative: c.Alts[0]}), VariantFingerprint(AddAlternative{Alternative: c.Alts[1]}))

	samples := []EntityRef{{"C", "1"}, {"C", "2"}, {"C", "3"}, {"C", "4"}, {"C", "5"}, {"C", "6"}}
	v := NewVariant(3, a, WhySynonym, DryRun{Counts: map[string]uint32{"thesis": 12}, New: 7, Samples: samples})
	require.Equal(t, uint32(3), v.Base)
	require.Len(t, v.DryRun.Samples, MaxVariantSamples)
	require.IsType(t, VariantPending{}, v.State)
	require.Equal(t, VariantFingerprint(a), v.Fingerprint)
}

func TestDeltaWords(t *testing.T) {
	c := vcCriteria(t)
	str := func(s string) json.RawMessage { return mustJSON(s) }
	say := func(d Delta) string { return plainText(DeltaWords(c, d, PlainNames{})) }
	at := CondAt{"thesis", 0, -1, 0}
	require.Equal(t, "Add Developer Tools, dev tools to the sector condition of thesis", say(AddValues{At: at, Values: []json.RawMessage{str("Developer Tools"), str("dev tools")}}))
	require.Equal(t, "Leave out crypto from the sector condition of thesis", say(ExcludeValues{At: at, Values: []json.RawMessage{str("crypto")}}))
	require.Equal(t, "Drop the sector condition of thesis", say(DropCondition{At: at}))
	require.Equal(t, "Drop the condition of thesis", say(DropCondition{At: CondAt{"thesis", 0, 7, 0}}), "a condition the criteria do not hold has no name")
	require.Equal(t, "Also match later_round by Company, raised FundingRound", say(AddAny{Criterion: "later_round", Query: mustJSON(map[string]any{
		"start": map[string]any{"type": "Company"}, "steps": []any{map[string]any{"via": "raised", "dir": "out", "to": "FundingRound"}},
		"return": map[string]any{"rows": map[string]any{"columns": []any{map[string]any{"at": 0}}}}})}))
	require.Equal(t, "Also match later_round by another query", say(AddAny{Criterion: "later_round", Query: json.RawMessage(`{`)}))
	alt := c.Alts[0]
	alt.Name = "path"
	require.Contains(t, say(AddAlternative{Alternative: alt}), "Add the way of missing path: ")
	require.Equal(t, "", say(nil))
	require.Equal(t, "a b", SegmentsText([]Segment{Text{"a "}, SegmentValue{Display: "b"}}))
}
