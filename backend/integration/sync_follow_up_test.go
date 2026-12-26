package integration

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// liveSync answers a sync of a connector that has one live: AlreadyExists, and
// with follow_up what the source takes.
type liveSync struct {
	FoundryActionAPI
	followUp error
}

func (a liveSync) SyncConnector(_ context.Context, r *foundryv1.SyncConnectorRequest, _ ...grpc.CallOption) (*foundryv1.ConnectorSyncResponse, error) {
	if !r.GetFollowUp() {
		return nil, status.Error(codes.AlreadyExists, "a sync of this connector is already queued or running")
	}
	if a.followUp != nil {
		return nil, a.followUp
	}
	return &foundryv1.ConnectorSyncResponse{Sync: &foundryv1.ConnectorSync{Id: "next"}}, nil
}

type liveConnector struct{ FoundryBackendAPI }

func (liveConnector) GetConnector(context.Context, *foundryv1.GetConnectorRequest, ...grpc.CallOption) (*foundryv1.ConnectorResponse, error) {
	return &foundryv1.ConnectorResponse{Connector: &foundryv1.Connector{LastSync: &foundryv1.ConnectorSync{Id: "live"}}}, nil
}

func TestSyncConnectorBesideALiveSync(t *testing.T) {
	op := SyncConnectorOperation{req: &foundryv1.SyncConnectorRequest{WorkspaceId: "ws1", Id: "c1"}}
	run := func(followUp error) (any, error) {
		return op.Execute(context.Background(), &Service{Actions: liveSync{followUp: followUp}, Foundry: liveConnector{}}, nil, "")
	}

	got, err := run(nil)
	assert.NoError(t, err)
	assert.Equal(t, FoundrySync(&foundryv1.ConnectorSync{Id: "next"}), got)

	got, err = run(status.Error(codes.FailedPrecondition, "this source syncs when pieces arrive"))
	assert.NoError(t, err)
	assert.Equal(t, FoundrySync(&foundryv1.ConnectorSync{Id: "live"}), got, "a source without follow-ups answers the live sync")

	_, err = run(status.Error(codes.Unavailable, "gone"))
	assert.Equal(t, codes.Unavailable, status.Code(err))
}
