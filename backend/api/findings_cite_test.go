package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/findings"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// A lead cites the words of a Press document by an evidence read of the date property the document states. A viewer
// who doesn't hold the Press source gets the engine's admit "narrowed" for it: they see neither the lead nor its cite.
const (
	pressCiteRead  = `{"evidence":{"entity":{"id":"c1","type":"Company"},"prop":"press_round_on"}}`
	pressCiteWords = "closed a $22M Series B"
	pressCiteReply = `{"kind":"evidence","items":[{"kind":"quote","doc_id":"doc-press","section":0,"start":4,"end":30,"quote":"` + pressCiteWords + `","confidence":0.9}]}`
)

func TestLeadCiteNeedsThePressGrant(t *testing.T) {
	world := func(t *testing.T, forceWhole bool) (*Service, *scriptedRead) {
		s, store, reader := findingsService(t)
		reader.whole = func(_, item string) bool { return forceWhole || !strings.Contains(item, "press_round_on") }
		lead := leadFinding(t, strings.Repeat("d", 64), "g-hunt", "c1")
		stamp := findings.Stamp{LoadID: "load-1", VersionID: "ver-1", AskedOn: findingsDay}
		count, err := findings.NewEvidence("e1", countRead("Company"), findings.AtLive{Stamp: stamp}, countAnswer(5), "/result/count")
		require.NoError(t, err)
		cite, err := findings.NewEvidence(findings.CiteID, json.RawMessage(pressCiteRead), findings.AtLive{Stamp: stamp}, json.RawMessage(pressCiteReply))
		require.NoError(t, err)
		withProof(t, lead, []findings.Evidence{count, cite})
		beyond(t, lead, pressCiteRead)
		lead.QuotedDocs = json.RawMessage(`["doc-press"]`)
		store.add(lead)
		return s, reader
	}
	fp := strings.Repeat("d", 64)

	t.Run("a viewer who holds the Press source sees the lead and the quote", func(t *testing.T) {
		s, _ := world(t, false)
		c, ctx := client(t, s, agent)
		got, err := c.GetFoundryFinding(ctx, &foundryv1.GetFoundryFindingRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Fingerprint: fp})
		require.NoError(t, err)
		assert.Contains(t, shown(t, got), pressCiteWords)
	})

	t.Run("a partial viewer's admit is asked the cite, and says no: nothing of the lead shows", func(t *testing.T) {
		s, reader := world(t, false)
		c, ctx := client(t, s, member)
		list, err := c.ListFoundryFindings(ctx, &foundryv1.ListFoundryFindingsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		require.NoError(t, err)
		assert.Empty(t, list.GetFindings())
		assert.NotContains(t, shown(t, list), pressCiteWords)
		_, err = c.GetFoundryFinding(ctx, &foundryv1.GetFoundryFindingRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Fingerprint: fp})
		assert.Equal(t, codes.NotFound, status.Code(err))
		asked := false
		for _, r := range reader.requests {
			asked = asked || strings.Contains(r.GetReadsJson(), "press_round_on")
		}
		assert.True(t, asked, "the engine's admit was asked the cite")
	})

	t.Run("the negative control: were admit to say whole, the partial viewer would see the quote", func(t *testing.T) {
		s, _ := world(t, true)
		c, ctx := client(t, s, member)
		got, err := c.GetFoundryFinding(ctx, &foundryv1.GetFoundryFindingRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Fingerprint: fp})
		require.NoError(t, err)
		assert.Contains(t, shown(t, got), pressCiteWords)
	})
}
