package model

import "time"

// foundry_gateway.go is what a customer's Helix Gateway pushes to a
// SharePoint Server connection (plans/SHAREPOINT_SERVER_PUSH.md). The rules
// of a body are package gateway's.

// ConnectorKindSharePointServer is the kind of a SharePoint Server
// connection's connectors row: on-premises SharePoint, pushed by the
// customer's Helix Gateway.
const ConnectorKindSharePointServer = "sharepoint_server"

// FoundryGatewayWrite is who writes to a SharePoint Server connection and
// how: its workspace and connector, the write's client token and the hex
// SHA-256 of its body (gateway.Request), which a replay of the token must
// match, and how long after a write that changes what a sync reads the
// connection syncs, when no sync is due (foundry.events.sync_after).
type FoundryGatewayWrite struct {
	WorkspaceID, ConnectorID string
	ClientToken, Request     string
	SyncAfter                time.Duration
}
