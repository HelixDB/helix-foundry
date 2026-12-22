package api

import (
	"context"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/connector"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type offlineREST struct {
	connector.Kind
	connector.Targeted
	calls int
}

func (r *offlineREST) Discover(context.Context, connector.Source) (connector.Discovery, error) {
	r.calls++
	return connector.Discovery{Tables: []connector.Table{{Name: "tickets", PrimaryKey: []string{"id"}}}}, nil
}

func TestRESTCredentialStaysWithOrigin(t *testing.T) {
	s, _, _ := connectorService(t, "http://unused", proPlan)
	k, err := s.deps.ConnectorCatalog.Kind("rest")
	if err != nil {
		t.Fatal(err)
	}
	probe := &offlineREST{Kind: k, Targeted: k.(connector.Targeted)}
	s.deps.ConnectorCatalog = connector.NewCatalogOf(probe)
	config := func(origin, key string) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Rest{
			Rest: &foundryv1.RESTConnectorConfig{
				DefinitionJson: `{"url":"` + origin + `","auth":"bearer","request_limit":2000,"root":{"name":"tickets","path":"/tickets","rows":"data","key":["id"],"pagination":{"cursor_params":{"cursor":"next.cursor","cursor_id":"next.id"},"has_more":"has_more"}}}`,
				Credential:     key,
			},
		}}
	}
	ctx := t.Context()
	created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{
		WorkspaceId: "ws-1", Name: "REST", Config: config("https://helpdesk.example", "synthetic-read-key"), SyncEverySeconds: proto.Int64(-1),
	})
	if err != nil {
		t.Fatal(err)
	}
	c := created.GetConnector()
	stored := c.GetConfig().GetRest()
	if stored == nil || stored.GetCredential() != "" ||
		!strings.Contains(stored.GetDefinitionJson(), `"cursor_id":"next.id"`) ||
		strings.Contains(stored.GetDefinitionJson(), "synthetic-read-key") || c.GetSecretHint() != "Configured" {
		t.Fatal("REST credential leaked or settings were lost")
	}
	change := func(origin, key string) error {
		_, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{
			WorkspaceId: "ws-1", Id: c.GetId(), Config: config(origin, key),
		})
		return err
	}
	if err := change("https://HELPDESK.example/", ""); err != nil {
		t.Fatalf("same origin should keep the credential: %v", err)
	}
	before := probe.calls
	if err := change("https://different.example", ""); status.Code(err) != codes.InvalidArgument || probe.calls != before {
		t.Fatalf("origin change must be rejected before discovery: %v", err)
	}

	windowed := config("https://helpdesk.example", "")
	windowed.GetRest().DefinitionJson = `{"url":"https://helpdesk.example","auth":"bearer","root":{"name":"tickets","path":"/tickets","rows":"data","key":["id"],"query":{"start":"{from}","end":"{to}"}},"window":{"column":"date","days":7}}`
	_, err = s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{
		WorkspaceId: "ws-1", Id: c.GetId(), Config: windowed,
	})
	if status.Code(err) != codes.InvalidArgument || probe.calls != before {
		t.Fatalf("switching to windowed reads would retain unrelated old rows: %v", err)
	}
}
