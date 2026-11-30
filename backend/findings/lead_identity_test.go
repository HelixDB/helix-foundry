package findings

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The reads that name a lead's identity are the first Match criterion's, and the identity is the one the proof takes.
func TestIdentityOfASubjectBeforeItsProof(t *testing.T) {
	lf := newLeadFixture(t, "c1", "Acme.io")
	reads, err := lf.crit.IdentityReads("c1")
	require.NoError(t, err)
	require.NotEmpty(t, reads)
	for _, r := range reads {
		require.Equal(t, lf.crit.Match[0].Name, r.Criterion)
	}
	in := lf.input()
	id, ok := lf.crit.IdentityOf(reads, in.Outcomes)
	require.True(t, ok)
	d, err := lf.crit.Derive(in)
	require.NoError(t, err)
	require.Equal(t, d.Candidate.Body.(Lead).Identity, id, "what Derive takes")
	require.Equal(t, "acme.io", id, "normalised")

	t.Run("an unanswered read leaves it unknown", func(t *testing.T) {
		out := map[EvidenceID]Outcome{reads[0].ID: Failed{Code: "budget"}}
		_, ok := lf.crit.IdentityOf(reads, out)
		require.False(t, ok)
	})
	t.Run("a criteria with no identity column has no reads to make", func(t *testing.T) {
		c := lf.crit
		c.Identity = nil
		r, err := c.IdentityReads("c1")
		require.NoError(t, err)
		require.Empty(t, r)
		_, ok := c.IdentityOf(nil, in.Outcomes)
		require.False(t, ok)
	})
}
