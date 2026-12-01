package foundryfindingsworker

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A verified decision whose family and words code took from its explains says so in the candidate row a person reads:
// the rule, the explain reads and the family it replaced. One the model wrote as it stands records nothing.
func TestACandidateRowSaysWhatCodeDerived(t *testing.T) {
	verified := findings.Verified{Fingerprint: "fp"}
	p := swarm.Proposal{Lens: "goal", Verdict: verified, Refuter: swarm.RefuteReport{Outcome: "skipped"},
		Derived: &swarm.Derivation{Rule: "renewal_due", Reads: []findings.EvidenceID{"e4"}, From: model.FamilyOutlier, To: model.FamilyFlags}}
	var got struct {
		Fingerprint string
		Derived     *struct {
			Rule  string
			Reads []string
			From  string
			To    string
		}
	}
	row := candidateRow(p, 2, "m")
	require.NoError(t, json.Unmarshal(row.JSON, &got))
	require.NotNil(t, got.Derived, string(row.JSON))
	assert.Equal(t, "renewal_due", got.Derived.Rule)
	assert.Equal(t, []string{"e4"}, got.Derived.Reads)
	assert.Equal(t, "outlier", got.Derived.From)
	assert.Equal(t, "flags", got.Derived.To)
	assert.Equal(t, "fp", got.Fingerprint)
	assert.Equal(t, "verified", row.Verdict)
	assert.EqualValues(t, 2, row.Seq)

	p.Derived = nil
	assert.NotContains(t, string(candidateRow(p, 0, "m").JSON), "derived")
}
