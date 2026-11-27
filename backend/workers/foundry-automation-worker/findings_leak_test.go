package foundryautomationworker

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// wordyView is an owner's session whose findings carry the leak matrix's word in every place a finding has words.
type wordyView struct{ ownersView }

func (v *wordyView) GetFoundryFinding(ctx context.Context, r *foundryv1.GetFoundryFindingRequest, opts ...grpc.CallOption) (*foundryv1.FoundryFindingResponse, error) {
	resp, err := v.ownersView.GetFoundryFinding(ctx, r, opts...)
	if err != nil {
		return nil, err
	}
	resp.Finding.Segments = []*foundryv1.FoundryFindingSegment{{Part: &foundryv1.FoundryFindingSegment_Value{Value: &foundryv1.FoundryFindingSegmentValue{Display: "SENTINEL", Slot: "n"}}}}
	resp.Finding.Targets = []*foundryv1.FoundryFindingEntity{{Type: "Company", Id: "c1", Label: "SENTINEL"}}
	return resp, nil
}

// The trigger cells of the leak matrix (plan §14): for a finding of every kind, the owner's own check decides whether
// it fires; what fires says the ids and enums of the finding and none of its words, and what the owner cannot see is
// never named.
func TestFindingOpenedLeaksNothingOfAnyKind(t *testing.T) {
	for _, kind := range []string{"insight", "change", "decision", "lead", "emerging"} {
		for _, hidden := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s hidden=%v", kind, hidden), func(t *testing.T) {
				w := newFindingWatch(t, spec(`[{"from":"start","to":"mail"}]`,
					node("start", "trigger", fmt.Sprintf(`{"kind":"finding_opened","ontology_id":"ont1","finding_kind":%q}`, kind)), node("mail", "notify", `{"message":""}`)))
				w.f.host.service.Foundry = &wordyView{ownersView: *w.view}
				view := w.f.host.service.Foundry.(*wordyView)
				view.hidden["fp"] = hidden
				w.poll(w.found("fp", "new", kind, "volume", "", 1))
				fire := w.f.lastFire(t)
				assert.Equal(t, "fp", fire.Advance.(model.FoundryCursorAdvance).To.ID, "the cursor moves past it either way")
				if hidden {
					assert.Nil(t, fire.Run, "no run, so nothing of it is said anywhere")
					return
				}
				require.NotNil(t, fire.Run)
				for _, said := range []json.RawMessage{fire.Run.TriggerEvent, fire.TriggerOutput} {
					assert.NotContains(t, string(said), "SENTINEL")
				}
			})
		}
	}
}
