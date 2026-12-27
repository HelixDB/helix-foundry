package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/data/connector"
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
		!strings.Contains(stored.GetDefinitionJson(), `"cursor_id": "next.id"`) ||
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

	// No table of a definition can be left out of it.
	excluded := config("https://helpdesk.example", "")
	excluded.ExcludedTables = &foundryv1.ConnectorExcludedTables{Tables: []string{"tickets"}}
	if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: c.GetId(), Config: excluded}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("excluded tables: %v", err)
	}
	// Another auth mode sends the credential another way, so it is entered again.
	basic := config("https://helpdesk.example", "")
	basic.GetRest().DefinitionJson = strings.Replace(basic.GetRest().GetDefinitionJson(), `"bearer"`, `"basic"`, 1)
	if _, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: c.GetId(), Config: basic}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("another auth mode kept the credential: %v", err)
	}
	broken := config("https://helpdesk.example", "")
	broken.GetRest().DefinitionJson = "{\n  \"url\": \"https://helpdesk.example\",\n  \"auth\": pasted-secret\n}"
	_, err = s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: c.GetId(), Config: broken})
	if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "check line 3") || strings.Contains(err.Error(), "pasted") {
		t.Fatalf("a definition that isn't JSON: %v", err)
	}
}

// A windowed connection keeps rows older than its window, so an edit may
// change how much it reads but never what a row is.
func TestRESTWindowEdits(t *testing.T) {
	s, _, _ := connectorService(t, "http://unused", proPlan)
	k, err := s.deps.ConnectorCatalog.Kind("rest")
	if err != nil {
		t.Fatal(err)
	}
	s.deps.ConnectorCatalog = connector.NewCatalogOf(&offlineREST{Kind: k, Targeted: k.(connector.Targeted)})
	definition := func(path string, days, limit int) *foundryv1.ConnectorConfig {
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Rest{Rest: &foundryv1.RESTConnectorConfig{
			DefinitionJson: fmt.Sprintf(`{"url":"https://helpdesk.example","auth":"bearer","request_limit":%d,
			  "root":{"name":"tickets","path":%q,"key":["id"],"query":{"start":"{from}","end":"{to}"}},"window":{"column":"date","days":%d}}`, limit, path, days),
			Credential: "synthetic-read-key",
		}}}
	}
	ctx := t.Context()
	created, err := s.CreateConnector(ctx, &foundryv1.CreateConnectorRequest{
		WorkspaceId: "ws-1", Name: "REST", Config: definition("/tickets", 7, 1000), SyncEverySeconds: proto.Int64(-1),
	})
	if err != nil {
		t.Fatal(err)
	}
	change := func(config *foundryv1.ConnectorConfig) (string, error) {
		updated, err := s.UpdateConnector(ctx, &foundryv1.UpdateConnectorRequest{WorkspaceId: "ws-1", Id: created.GetConnector().GetId(), Config: config})
		return updated.GetConnector().GetConfig().GetRest().GetDefinitionJson(), err
	}
	// The form edits the text it is shown, and saves it unchanged at times.
	shown := definition("/tickets", 7, 1000)
	shown.GetRest().DefinitionJson = created.GetConnector().GetConfig().GetRest().GetDefinitionJson()
	if stored, err := change(shown); err != nil || stored != shown.GetRest().GetDefinitionJson() || !strings.Contains(stored, "\n  \"root\": {\n") {
		t.Fatalf("the definition as it is shown: %s, %v", stored, err)
	}
	if _, err := change(definition("/archive", 7, 1000)); status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "request_limit") {
		t.Fatalf("another path under a window: %v", err)
	}
	if stored, err := change(definition("/tickets", 30, 5000)); err != nil || !strings.Contains(stored, `"days": 30`) || !strings.Contains(stored, `"request_limit": 5000`) {
		t.Fatalf("request_limit and days under a window: %s, %v", stored, err)
	}
}
