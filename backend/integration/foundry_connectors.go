package integration

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

func (s *Service) ListFoundryConnectors(
	ctx context.Context, identity *Identity, call *Call, input FoundryWorkspaceInput,
) (ListFoundryConnectorsOutput, int, error) {
	call.ResourceKind, call.ResourceID = "workspace", input.WorkspaceID
	if !ValidIDs([]string{input.WorkspaceID}) {
		return ListFoundryConnectorsOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.ListConnectorsRequest{WorkspaceId: input.WorkspaceID}
	// Only a host with API sources reads their batches, and a local install doesn't serve them.
	methods := []string{"ListConnectors", "ListFoundryDocumentSets"}
	if s.Events {
		methods = append(methods, "ListFoundryEventBatches")
	}
	if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, methods...); err != nil {
		return ListFoundryConnectorsOutput{}, 0, err
	}
	response, err := s.Foundry.ListConnectors(ctx, req)
	if err != nil {
		return ListFoundryConnectorsOutput{}, 0, FoundryError(err)
	}
	// An API source with a text field keeps its pieces as documents of its own set: one read of
	// the Workspace's sets finds every source's, and none is made when no source has one.
	var sets []*foundryv1.FoundryDocumentSet
	if s.Events && slices.ContainsFunc(response.GetConnectors(), func(c *foundryv1.Connector) bool { return EventSourceConfigOf(c.GetConfig()).GetTextField() != "" }) {
		listed, err := s.Foundry.ListFoundryDocumentSets(ctx, &foundryv1.ListFoundryDocumentSetsRequest{WorkspaceId: input.WorkspaceID})
		if err != nil {
			return ListFoundryConnectorsOutput{}, 0, FoundryError(err)
		}
		sets = listed.GetSets()
	}
	out := ListFoundryConnectorsOutput{ContentTrust: contentTrustUntrusted, Connectors: make([]FoundryConnectorOutput, 0, len(response.GetConnectors()))}
	for _, c := range response.GetConnectors() {
		connector := s.FoundryConnector(input.WorkspaceID, c)
		if s.Events && foundrymodel.TakesPieces(c.GetKind()) {
			if connector.EventSource, err = s.FoundryEventSource(ctx, input.WorkspaceID, c, sets); err != nil {
				return ListFoundryConnectorsOutput{}, 0, FoundryError(err)
			}
		}
		out.Connectors = append(out.Connectors, connector)
	}
	return out, len(out.Connectors), nil
}

// FoundryConnector is a connector's kind, name, tables, last sync, missed documents, account and
// whether it syncs only when asked, with its page.
func (s *Service) FoundryConnector(workspaceID string, c *foundryv1.Connector) FoundryConnectorOutput {
	connector := FoundryConnectorOutput{
		ID: c.GetId(), URL: s.FoundryLink(workspaceID, "data", "connections", c.GetId()), Kind: c.GetKind(), Name: c.GetName(),
		Tables: make([]FoundryTableOutput, 0, len(c.GetTables())), Account: FoundryConnectorAccount(c.GetAccount()),
		ManualOnly: c.GetSchedule().GetEverySeconds() < 0,
	}
	for _, table := range c.GetTables() {
		columns := make([]string, 0, len(table.GetColumns()))
		for _, c := range table.GetColumns() {
			columns = append(columns, c.GetName())
		}
		connector.Tables = append(connector.Tables, FoundryTableOutput{
			Name: table.GetName(), RowCount: table.GetRowCount(), SyncedAt: protoTimestamp(table.GetSyncedAt()), Columns: columns,
		})
	}
	for _, missed := range c.GetMissedDocuments() {
		connector.MissedDocuments = append(connector.MissedDocuments, FoundryMissedDocumentsOutput{
			Stream: missed.GetStream(), Count: missed.GetCount(), Reason: missed.GetReason(),
		})
	}
	if c.GetLastSync() != nil {
		sync := FoundrySync(c.GetLastSync())
		connector.LastSync = &sync
	}
	return connector
}

// GetFoundrySync is one sync of the connector the caller names: the backend finds a sync by its
// Workspace alone, so one of another connector is not found.
func (s *Service) GetFoundrySync(
	ctx context.Context, identity *Identity, call *Call, input GetFoundrySyncInput,
) (GetFoundrySyncOutput, int, error) {
	started := time.Now() // the wait is bounded from here
	call.ResourceKind, call.ResourceID = "connector", input.ConnectorID
	if !ValidIDs([]string{input.WorkspaceID, input.ConnectorID, input.SyncID}) {
		return GetFoundrySyncOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.GetConnectorSyncRequest{WorkspaceId: input.WorkspaceID, Id: input.SyncID}
	if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "GetConnectorSync"); err != nil {
		return GetFoundrySyncOutput{}, 0, err
	}
	get := func(ctx context.Context) (*foundryv1.ConnectorSync, error) {
		response, err := s.Foundry.GetConnectorSync(ctx, req)
		return response.GetSync(), err
	}
	sync, err := get(ctx)
	if err == nil && sync.GetConnectorId() != input.ConnectorID {
		return GetFoundrySyncOutput{}, 0, errCodeNotFound
	}
	if err == nil && input.Wait {
		sync, err = waitOrTask(ctx, s, started, s.jobWait(), sync, func(sync *foundryv1.ConnectorSync) bool {
			return sync.GetStatus() == foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_QUEUED ||
				sync.GetStatus() == foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_RUNNING
		}, get, syncTask{input.WorkspaceID, input.ConnectorID, input.SyncID},
			func(sync *foundryv1.ConnectorSync) string {
				return "Sync " + EnumName(sync.GetStatus().String(), "CONNECTOR_SYNC_STATUS_")
			})
	}
	if err != nil {
		return GetFoundrySyncOutput{}, 0, FoundryError(err)
	}
	return GetFoundrySyncOutput{ContentTrust: contentTrustUntrusted, Sync: FoundrySync(sync)}, 1, nil
}

func (s *Service) ListFoundryConnectorKinds(
	ctx context.Context, identity *Identity, call *Call, input FoundryWorkspaceInput,
) (ListFoundryConnectorKindsOutput, int, error) {
	call.ResourceKind, call.ResourceID = "workspace", input.WorkspaceID
	if !ValidIDs([]string{input.WorkspaceID}) {
		return ListFoundryConnectorKindsOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.ListConnectorKindsRequest{WorkspaceId: input.WorkspaceID}
	if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, "ListConnectorKinds"); err != nil {
		return ListFoundryConnectorKindsOutput{}, 0, err
	}
	response, err := s.Foundry.ListConnectorKinds(ctx, req)
	if err != nil {
		return ListFoundryConnectorKindsOutput{}, 0, FoundryError(err)
	}
	out := ListFoundryConnectorKindsOutput{ContentTrust: contentTrustUntrusted, Kinds: make([]FoundryConnectorKindOutput, 0, len(response.GetKinds()))}
	for _, kind := range response.GetKinds() {
		if !s.Events && needsDoor(kind.GetKind()) {
			continue
		}
		out.Kinds = append(out.Kinds, FoundryConnectorKindOutput{
			Kind: kind.GetKind(), DisplayName: kind.GetDisplayName(), RequiresPro: kind.GetRequiresPro(), Available: kind.GetAvailable(),
			SignIn: kind.GetSignIn(),
		})
		switch kind.GetKind() {
		case foundrymodel.ConnectorKindClay:
			// Its rows come from Clay, whose HTTP API column the form's steps set up.
			out.Kinds[len(out.Kinds)-1].Create = "Its form in Foundry makes one, its send tokens and the steps to take in Clay: " + toolFoundryConnect + " links it."
		case foundrymodel.ConnectorKindEvents:
			out.Kinds[len(out.Kinds)-1].Create = "Create one with the create_event_source operation (" + toolPrepareFoundry + "), then send it pieces with " + toolFoundrySendPieces + "."
			if _, person := identity.Confirm.(ConfirmByPerson); person {
				// Its person confirms what it prepares, and create_event_source isn't one of those.
				out.Kinds[len(out.Kinds)-1].Create = "Its form in Foundry makes one, and its send tokens: " + toolFoundryConnect + " links it."
			}
		}
	}
	return out, len(out.Kinds), nil
}

// FoundryLink is the Foundry website's page at the path's segments, in the Workspace, or empty
// on a stamp that doesn't name the website.
func (s *Service) FoundryLink(workspaceID string, segments ...string) string {
	if s.FoundryURL == "" {
		return ""
	}
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return s.FoundryURL + "/" + strings.Join(segments, "/") + "?" + url.Values{"workspace": {workspaceID}}.Encode()
}

func FoundrySync(sync *foundryv1.ConnectorSync) FoundrySyncOutput {
	out := FoundrySyncOutput{
		ID: sync.GetId(), Status: EnumName(sync.GetStatus().String(), "CONNECTOR_SYNC_STATUS_"), Error: sync.GetError(),
		RowsSynced: sync.GetRowsSynced(), Attempts: sync.GetAttempts(),
		CreatedAt: protoTimestamp(sync.GetCreatedAt()), FinishedAt: protoTimestamp(sync.GetFinishedAt()),
	}
	switch sync.GetStatus() {
	case foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_QUEUED:
		out.NextAttemptAt = protoTimestamp(sync.GetNextAttemptAt())
	case foundryv1.ConnectorSyncStatus_CONNECTOR_SYNC_STATUS_RUNNING:
		out.LastProgressAt = protoTimestamp(sync.GetLastProgressAt())
		out.TablesTotal, out.TablesDone = sync.GetTablesTotal(), sync.GetTablesDone()
		out.CurrentTable, out.RowsRead, out.WaitingOnReport = sync.GetCurrentTable(), sync.GetRowsRead(), sync.GetWaitingOnReport()
	}
	return out
}
