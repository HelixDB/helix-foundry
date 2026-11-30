package findings

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The alternatives are tried in order, so a lead is derived, and gated, from the reads of the match and of the
// alternatives up to the one that holds: the reads of a later one are never made.
func TestALeadIsDerivedFromTheAlternativesUpToTheOneThatHolds(t *testing.T) {
	lf := newLeadFixture(t, "c1", "acme.io")
	full := lf.lead(t)
	require.Equal(t, uint8(0), full.Body.(Lead).Alt)

	first, err := lf.crit.SubjectReadsFor("c1", 1)
	require.NoError(t, err)
	all, err := lf.crit.SubjectReads("c1")
	require.NoError(t, err)
	require.Less(t, len(first), len(all), "the second alternative has reads of its own")
	for _, r := range first {
		require.Less(t, r.Alt, 1)
	}

	t.Run("the first alternative's reads alone derive the same lead", func(t *testing.T) {
		in := lf.input()
		in.Alts = 1
		for _, r := range all {
			if r.Alt >= 1 {
				delete(in.Outcomes, r.ID)
			}
		}
		d, err := lf.crit.Derive(in)
		require.NoError(t, err)
		require.Empty(t, d.Undecided)
		require.NotNil(t, d.Candidate)
		want, err := MarshalProof(full.Proof)
		require.NoError(t, err)
		got, err := MarshalProof(d.Candidate.Proof)
		require.NoError(t, err)
		require.Equal(t, string(want), string(got))
	})
	t.Run("without saying so, a missing read of a later alternative leaves it undecided", func(t *testing.T) {
		in := lf.input()
		for _, r := range all {
			if r.Alt >= 1 {
				delete(in.Outcomes, r.ID)
			}
		}
		d, err := lf.crit.Derive(in)
		require.NoError(t, err)
		require.Nil(t, d.Candidate)
		require.NotEmpty(t, d.Undecided)
	})
	t.Run("the gate verifies it with no answer of a later alternative's reads", func(t *testing.T) {
		for _, r := range all {
			if r.Alt >= 1 {
				k, err := ReadKey(r.Read)
				require.NoError(t, err)
				delete(lf.run.Answers, k)
			}
		}
		_, ok := Gate(clone(t, full), lf.run).(Verified)
		require.True(t, ok, "%+v", Gate(clone(t, full), lf.run))
	})
	t.Run("a lead claimed on a later alternative, when the first holds, is refused", func(t *testing.T) {
		forged := clone(t, full)
		b := forged.Body.(Lead)
		b.Alt = 1
		forged.Body = b
		v, ok := Gate(forged, lf.run).(Rejected)
		require.True(t, ok)
		require.Contains(t, []Reason{OffCriteria, BadShape, ClaimFalse}, v.Reason)
	})
}
