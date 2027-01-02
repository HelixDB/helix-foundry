package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/pressly/goose/v3"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/migrations"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// The security set's events are staged in the transaction of the change
// they record. These tests run each of its FoundryService methods through
// the hook on the test MySQL server (HELIX_TEST_ROOT_DSN), in a schema of
// their own, with a handler that makes the store calls the method's handler
// makes: its other work (Slack's OAuth, a connector's test, a sign-in's
// broker, a dashboard's tile reads) needs services these tests don't run,
// and changes nothing the event records.

// auditTxSchema is the schema the tests run in, created afresh.
const auditTxSchema = "foundry_api_audit_tx_test"

// auditTxUser is the person who makes every change.
const auditTxUser = "user-ada"

var auditTxDB struct {
	once sync.Once
	db   *sql.DB
	err  error
}

// auditTxStore is the Foundry store on the test schema, which the first
// call creates with Foundry's migrations and a host table of workspaces.
func auditTxStore(t *testing.T) (*sql.DB, foundrystore.Store) {
	t.Helper()
	auditTxDB.once.Do(func() { auditTxDB.db, auditTxDB.err = openAuditTxSchema() })
	if auditTxDB.err != nil {
		t.Fatalf("audit transaction tests: %v. Run `docker compose -f compose.test.yaml up -d --wait` first.", auditTxDB.err)
	}
	return auditTxDB.db, foundrystore.NewMySQL(auditTxDB.db, auditTxWorkspaces{})
}

func openAuditTxSchema() (*sql.DB, error) {
	rootDSN := os.Getenv("HELIX_TEST_ROOT_DSN")
	if rootDSN == "" {
		rootDSN = "root:helix@tcp(127.0.0.1:3307)/"
	}
	root, err := sql.Open("mysql", rootDSN)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	for _, stmt := range []string{"DROP DATABASE IF EXISTS " + auditTxSchema, "CREATE DATABASE " + auditTxSchema} {
		if _, err := root.Exec(stmt); err != nil {
			return nil, fmt.Errorf("%s: %w", stmt, err)
		}
	}
	mc, err := gomysql.ParseDSN(rootDSN + auditTxSchema)
	if err != nil {
		return nil, err
	}
	mc.ParseTime, mc.ClientFoundRows = true, true // as the app opens it
	db, err := sql.Open("mysql", mc.FormatDSN())
	if err != nil {
		return nil, err
	}
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("mysql"); err != nil {
		return nil, err
	}
	goose.SetLogger(goose.NopLogger())
	if err := goose.Up(db, "."); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if _, err := db.Exec(`CREATE TABLE workspaces (id CHAR(26) NOT NULL PRIMARY KEY, status VARCHAR(16) NOT NULL DEFAULT 'active',
  deleted_at DATETIME(6) NULL)`); err != nil {
		return nil, err
	}
	return db, nil
}

// auditTxWorkspaces is the tests' host table of workspaces.
type auditTxWorkspaces struct{}

func (auditTxWorkspaces) Table() string { return "workspaces" }

func (auditTxWorkspaces) Lock(ctx context.Context, q foundrystore.Executor, id string) error {
	var locked string
	err := q.QueryRowContext(ctx, `SELECT id FROM workspaces WHERE id=? AND deleted_at IS NULL FOR UPDATE`, id).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return foundrystore.ErrNotFound
	}
	return err
}

func (auditTxWorkspaces) Deleting(ctx context.Context, q foundrystore.Executor, id string) (bool, error) {
	var deleting bool
	err := q.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL OR status IN ('deleting', 'deleted') FROM workspaces WHERE id=?`, id).Scan(&deleting)
	if errors.Is(err, sql.ErrNoRows) {
		return false, foundrystore.ErrNotFound
	}
	return deleting, err
}

func (auditTxWorkspaces) Stopped(string) string { return "FALSE" }

// auditTxRefusal makes every write of an audit event fail, as a database
// refusing the row would, until the returned func drops it.
func auditTxRefusal(t *testing.T, db *sql.DB) (restore func()) {
	t.Helper()
	if _, err := db.Exec(`CREATE TRIGGER foundry_audit_events_refused BEFORE INSERT ON foundry_audit_events FOR EACH ROW
SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'audit event refused'`); err != nil {
		t.Fatalf("refuse audit events: %v", err)
	}
	dropped := false
	restore = func() {
		if dropped {
			return
		}
		dropped = true
		if _, err := db.Exec(`DROP TRIGGER foundry_audit_events_refused`); err != nil {
			t.Fatalf("accept audit events again: %v", err)
		}
	}
	t.Cleanup(restore)
	return restore
}

// auditTxEvents is the workspace's log, newest first.
func auditTxEvents(t *testing.T, st foundrystore.Store, ws string) []audit.Event {
	t.Helper()
	page, err := st.ListFoundryAuditEvents(context.Background(), audit.Query{WorkspaceID: ws, Limit: 100, Window: audit.DefaultWindow})
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	return page.Events
}

// auditTxTrue is a boolean SQL expression over the test schema.
func auditTxTrue(t *testing.T, db *sql.DB, query string, args ...any) bool {
	t.Helper()
	var ok bool
	if err := db.QueryRow(query, args...).Scan(&ok); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return ok
}

// securityFixture is one change of the security set: a workspace's state
// before it (seed), the call's request, the store calls its handler makes
// (change), whether the change is in the database (changed), and the
// resource its event names.
type securityFixture struct {
	name   string
	method string
	// seed stores what the change needs, in workspace ws, with no event.
	seed func(t *testing.T, st foundrystore.Store, f *securityState)
	req  func(f *securityState) proto.Message
	// change makes the change as the method's handler does, on st.
	change  func(ctx context.Context, st foundrystore.Store, f *securityState) error
	changed func(t *testing.T, db *sql.DB, f *securityState) bool
	want    func(f *securityState) audit.Resource
}

// securityState is a fixture's workspace and the ids of what it holds.
type securityState struct {
	ws, connector, other, install, slackUser string
}

func (f *securityState) connectorRow(kind, name string) *foundrymodel.Connector {
	cfg := `{}`
	if kind == foundrymodel.ConnectorKindEvents {
		cfg = `{"description":"Orders from the shop"}`
	}
	return &foundrymodel.Connector{ID: f.connector, WorkspaceID: f.ws, Kind: kind, Name: name, Config: json.RawMessage(cfg),
		SecretCiphertext: []byte("sealed"), SecretKeyID: "k1"}
}

func (f *securityState) slackInstall() *foundrymodel.SlackInstall {
	return &foundrymodel.SlackInstall{ID: f.install, WorkspaceID: f.ws, TeamID: "T" + f.ws, TeamName: "Acme", AppID: "A1", BotUserID: "UBOT",
		Scopes: []string{"chat:write"}, InstalledByUserID: auditTxUser, InstalledBySlackUserID: "UADA"}
}

// userToken is the person's Slack user token for search, as a sign-in
// keeps it.
func (f *securityState) userToken() *foundrymodel.SlackUserToken {
	return &foundrymodel.SlackUserToken{InstallID: f.install, SlackUserID: f.slackUser, UserID: auditTxUser, SlackName: "Ada",
		Token: foundrymodel.SlackSealedToken{Sealed: []byte("xoxp"), KeyID: "k1"}, Scopes: []string{"search:read.public"}}
}

// gmail is the person's Gmail sign-in, and sealGmail its token's seal.
func (f *securityState) gmail() foundrymodel.GmailConnection {
	return foundrymodel.GmailConnection{NewID: f.other, WorkspaceID: f.ws, UserID: auditTxUser, GoogleSub: "sub-" + f.ws, Address: "ada@example.com"}
}

func sealGmail(string) (foundrymodel.GmailLive, error) {
	return foundrymodel.GmailLive{Sealed: []byte("sealed"), KeyID: "k1"}, nil
}

func (f *securityState) dashboard() *foundrymodel.FoundryDashboard {
	token := "create-" + f.other
	return &foundrymodel.FoundryDashboard{ID: f.other, WorkspaceID: f.ws, Name: "Revenue", Spec: json.RawMessage(`{"v":1,"tiles":[],"layout":{"rows":[]}}`),
		CreatedByUserID: auditTxUser, ClientToken: &token}
}

func (f *securityState) share() *foundrymodel.FoundryDashboardShare {
	return &foundrymodel.FoundryDashboardShare{DashboardID: f.other, WorkspaceID: f.ws, TokenSHA256: hashToken("share-" + f.other),
		TokenSealed: []byte("sealed"), TokenKeyID: "k1", Snapshot: json.RawMessage(`{"v":1,"tiles":[]}`), SpecRevision: 1,
		PublishedByUserID: auditTxUser}
}

const auditTxVerifier = "vvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvv"

func (f *securityState) relayCode() *foundrymodel.RelayCode {
	return &foundrymodel.RelayCode{CodeHash: hashToken("code-" + f.other), WorkspaceID: f.ws, UserID: auditTxUser,
		CodeChallenge: foundrymodel.RelayCodeChallenge(auditTxVerifier), RedirectURI: "http://localhost:3000/settings/slack", Name: "Ada's Mac"}
}

// seeding runs a seed's store calls, which stage nothing: no call's event
// is on their context.
func seeding(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
}

// securityFixtures are the security set's FoundryService methods, each
// change at least once; a method with two paths in the store has a fixture
// per path.
func securityFixtures() []securityFixture {
	ctx := context.Background()
	user := auditTxUser
	connector := func(kind string) func(*testing.T, foundrystore.Store, *securityState) {
		return func(t *testing.T, st foundrystore.Store, f *securityState) {
			if kind == foundrymodel.ConnectorKindEvents {
				seeding(t, st.CreateEventSource(ctx, f.connectorRow(kind, "Orders"), 20))
				return
			}
			seeding(t, st.CreateConnector(ctx, f.connectorRow(kind, "Shop")))
		}
	}
	token := func(t *testing.T, st foundrystore.Store, f *securityState) {
		connector(foundrymodel.ConnectorKindEvents)(t, st, f)
		seeding(t, st.CreateFoundryEventSourceToken(ctx, &foundrymodel.FoundryEventSourceToken{ID: f.other, WorkspaceID: f.ws, ConnectorID: f.connector,
			Hash: hashToken("token-" + f.other), Prefix: "hx_ev_0123456", CreatedBy: user}, 10))
	}
	installed := func(t *testing.T, st foundrystore.Store, f *securityState) {
		_, _, err := st.InstallFoundrySlack(ctx, f.slackInstall(), func(string) (foundrymodel.SlackSealedToken, error) {
			return foundrymodel.SlackSealedToken{Sealed: []byte("xoxb"), KeyID: "k1"}, nil
		})
		seeding(t, err)
	}
	linkToken := func(t *testing.T, st foundrystore.Store, f *securityState) {
		installed(t, st, f)
		seeding(t, st.CreateFoundrySlackLinkToken(ctx, f.install, f.slackUser, hashToken("link-"+f.other), time.Hour))
	}
	asked := func(t *testing.T, st foundrystore.Store, f *securityState) {
		installed(t, st, f)
		_, err := st.RequestFoundrySlackAccess(ctx, &foundrymodel.SlackAccessRequest{InstallID: f.install, SlackUserID: f.slackUser, SlackName: "Grace"})
		seeding(t, err)
	}
	team := func(t *testing.T, st foundrystore.Store, f *securityState) {
		seeding(t, st.CreateFoundryTeam(ctx, &foundrymodel.FoundryTeam{ID: f.other, WorkspaceID: f.ws, Name: "Ops", CreatedByUserID: &user}))
	}
	exists := func(query string, arg func(*securityState) string) func(*testing.T, *sql.DB, *securityState) bool {
		return func(t *testing.T, db *sql.DB, f *securityState) bool { return auditTxTrue(t, db, query, arg(f)) }
	}
	byWorkspace := func(f *securityState) string { return f.ws }
	byConnector := func(f *securityState) string { return f.connector }
	byOther := func(f *securityState) string { return f.other }
	byInstall := func(f *securityState) string { return f.install }
	resource := func(kind audit.ResourceType, id func(*securityState) string, name string) func(*securityState) audit.Resource {
		return func(f *securityState) audit.Resource { return audit.Resource{Type: kind, ID: id(f), Name: name} }
	}
	return []securityFixture{
		{name: "a connector", method: foundryv1.FoundryService_CreateConnector_FullMethodName,
			req: func(f *securityState) proto.Message {
				return &foundryv1.CreateConnectorRequest{WorkspaceId: f.ws, Name: "Shop"}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.CreateConnector(ctx, f.connectorRow("postgres", "Shop"))
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM connectors WHERE id=?`, byConnector),
			want:    resource(audit.ResourceTypeConnector, byConnector, "Shop")},
		{name: "an API source", method: foundryv1.FoundryService_CreateConnector_FullMethodName,
			req: func(f *securityState) proto.Message {
				return &foundryv1.CreateConnectorRequest{WorkspaceId: f.ws, Name: "Orders"}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.CreateEventSource(ctx, f.connectorRow(foundrymodel.ConnectorKindEvents, "Orders"), 20)
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM connectors WHERE id=?`, byConnector),
			want:    resource(audit.ResourceTypeConnector, byConnector, "Orders")},
		{name: "a Slack connection through Helix's app", method: foundryv1.FoundryService_CreateConnector_FullMethodName,
			seed: func(t *testing.T, st foundrystore.Store, f *securityState) {
				installed(t, st, f)
				seeding(t, st.UpdateFoundrySlackInstallBot(ctx, f.install, foundrymodel.SlackInstallBotUpdate{BotID: proto.String("B1"),
					InstallerAdmin: proto.Bool(true)}))
			},
			req: func(f *securityState) proto.Message {
				return &foundryv1.CreateConnectorRequest{WorkspaceId: f.ws, Name: "Slack"}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.CreateSlackAppConnector(ctx, &foundrymodel.Connector{ID: f.connector, WorkspaceID: f.ws, Kind: foundrymodel.ConnectorKindSlack,
					Name: "Slack", Config: json.RawMessage(`{"credential":"helix_app"}`)},
					foundrymodel.SlackFeedBind{InstallID: f.install, NoticeVersion: 1, BoundBy: user, HistoryDays: 30})
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM connectors WHERE id=?`, byConnector),
			want:    resource(audit.ResourceTypeConnector, byConnector, "Slack")},
		{name: "a connector's settings", method: foundryv1.FoundryService_UpdateConnector_FullMethodName, seed: connector("postgres"),
			req: func(f *securityState) proto.Message {
				return &foundryv1.UpdateConnectorRequest{WorkspaceId: f.ws, Id: f.connector, Name: proto.String("Shop 2")}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				name := "Shop 2"
				return st.UpdateConnector(ctx, f.ws, f.connector, foundrymodel.ConnectorUpdate{Name: &name})
			},
			changed: exists(`SELECT name = 'Shop 2' FROM connectors WHERE id=?`, byConnector),
			want:    resource(audit.ResourceTypeConnector, byConnector, "Shop 2")},
		{name: "an API source's settings", method: foundryv1.FoundryService_UpdateConnector_FullMethodName,
			seed: connector(foundrymodel.ConnectorKindEvents),
			req: func(f *securityState) proto.Message {
				return &foundryv1.UpdateConnectorRequest{WorkspaceId: f.ws, Id: f.connector, Name: proto.String("Orders 2")}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				name := "Orders 2"
				return st.UpdateEventSource(ctx, f.ws, f.connector, foundrymodel.EventSourceUpdate{Name: &name})
			},
			changed: exists(`SELECT name = 'Orders 2' FROM connectors WHERE id=?`, byConnector),
			want:    resource(audit.ResourceTypeConnector, byConnector, "Orders 2")},
		{name: "a connector's delete", method: foundryv1.FoundryService_DeleteConnector_FullMethodName, seed: connector("postgres"),
			req: func(f *securityState) proto.Message {
				return &foundryv1.DeleteConnectorRequest{WorkspaceId: f.ws, Id: f.connector}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.DeleteConnector(ctx, f.ws, f.connector)
			},
			changed: exists(`SELECT deleted_at IS NOT NULL FROM connectors WHERE id=?`, byConnector),
			want:    resource(audit.ResourceTypeConnector, byConnector, "Shop")},
		{name: "a sign-in's connector", method: foundryv1.FoundryService_FinishConnectorSignIn_FullMethodName,
			seed: func(t *testing.T, st foundrystore.Store, f *securityState) {
				_, err := st.StartConnectorSignIn(ctx, foundrymodel.ConnectorSignInStart{SignIn: &foundrymodel.ConnectorSignIn{ID: f.other,
					WorkspaceID: f.ws, Kind: "github", Name: "GitHub", Config: json.RawMessage(`{}`), CreatedByUserID: user},
					TTL: 15 * time.Minute, MaxLive: 2, MaxPerHour: 3})
				seeding(t, err)
				seeding(t, st.AuthorizeConnectorSignIn(ctx, f.ws, f.other, 15*time.Minute, 5*time.Minute))
				seeding(t, st.ClaimConnectorSignIn(ctx, f.ws, f.other))
			},
			req: func(f *securityState) proto.Message {
				return &foundryv1.FinishConnectorSignInRequest{WorkspaceId: f.ws, Id: f.other}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				c := f.connectorRow("github", "GitHub")
				c.Account = &foundrymodel.ConnectorAccount{ID: "acct-" + f.other, UserID: user, Label: "ada"}
				return st.ConnectConnectorSignIn(ctx, foundrymodel.ConnectorSignInConnect{WorkspaceID: f.ws, SignInID: f.other, New: c})
			},
			changed: exists(`SELECT status = 'connected' FROM foundry_connector_sign_ins WHERE id=?`, byOther),
			want:    resource(audit.ResourceTypeConnectorSignIn, byOther, "")},
		{name: "an API source's token", method: foundryv1.FoundryService_CreateFoundryEventSourceToken_FullMethodName,
			seed: connector(foundrymodel.ConnectorKindEvents),
			req: func(f *securityState) proto.Message {
				return &foundryv1.CreateFoundryEventSourceTokenRequest{WorkspaceId: f.ws, ConnectorId: f.connector}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.CreateFoundryEventSourceToken(ctx, &foundrymodel.FoundryEventSourceToken{ID: f.other, WorkspaceID: f.ws,
					ConnectorID: f.connector, Hash: hashToken("token-" + f.other), Prefix: "hx_ev_0123456", CreatedBy: user}, 10)
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_event_source_tokens WHERE id=?`, byOther),
			want:    resource(audit.ResourceTypeEventSourceToken, byOther, "")},
		{name: "an API source token's revoke", method: foundryv1.FoundryService_RevokeFoundryEventSourceToken_FullMethodName, seed: token,
			req: func(f *securityState) proto.Message {
				return &foundryv1.RevokeFoundryEventSourceTokenRequest{WorkspaceId: f.ws, ConnectorId: f.connector, Id: f.other}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				_, err := st.RevokeFoundryEventSourceToken(ctx, f.ws, f.connector, f.other)
				return err
			},
			changed: exists(`SELECT revoked_at IS NOT NULL FROM foundry_event_source_tokens WHERE id=?`, byOther),
			want:    resource(audit.ResourceTypeEventSourceToken, byOther, "")},
		{name: "a dashboard's publish", method: foundryv1.FoundryService_PublishFoundryDashboard_FullMethodName,
			seed: func(t *testing.T, st foundrystore.Store, f *securityState) {
				seeding(t, st.CreateFoundryDashboard(ctx, f.dashboard(), 10))
			},
			req: func(f *securityState) proto.Message {
				return &foundryv1.PublishFoundryDashboardRequest{WorkspaceId: f.ws, Id: f.other}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				_, err := st.PublishFoundryDashboard(ctx, f.share(), foundrymodel.FoundryDashboardLinkExpiry{Keep: true})
				return err
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_dashboard_shares WHERE dashboard_id=?`, byOther),
			want:    resource(audit.ResourceTypeDashboard, byOther, "Revenue")},
		{name: "a dashboard's unpublish", method: foundryv1.FoundryService_UnpublishFoundryDashboard_FullMethodName,
			seed: func(t *testing.T, st foundrystore.Store, f *securityState) {
				seeding(t, st.CreateFoundryDashboard(ctx, f.dashboard(), 10))
				_, err := st.PublishFoundryDashboard(ctx, f.share(), foundrymodel.FoundryDashboardLinkExpiry{Keep: true})
				seeding(t, err)
			},
			req: func(f *securityState) proto.Message {
				return &foundryv1.UnpublishFoundryDashboardRequest{WorkspaceId: f.ws, Id: f.other}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.UnpublishFoundryDashboard(ctx, f.ws, f.other)
			},
			changed: exists(`SELECT COUNT(*) = 0 FROM foundry_dashboard_shares WHERE dashboard_id=?`, byOther),
			want:    resource(audit.ResourceTypeDashboard, byOther, "Revenue")},
		{name: "public links", method: foundryv1.FoundryService_UpdateFoundryDashboardSettings_FullMethodName,
			req: func(f *securityState) proto.Message {
				return &foundryv1.UpdateFoundryDashboardSettingsRequest{WorkspaceId: f.ws, PublicLinks: true}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.SetFoundryDashboardSettings(ctx, f.ws, user, true)
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_dashboard_settings WHERE workspace_id=? AND public_links`, byWorkspace),
			want:    resource(audit.ResourceTypeWorkspace, byWorkspace, "")},
		{name: "People enrichment on", method: foundryv1.FoundryService_UpdateFoundryEnrichment_FullMethodName,
			req: func(f *securityState) proto.Message {
				return &foundryv1.UpdateFoundryEnrichmentRequest{WorkspaceId: f.ws, Enabled: true, MonthlyCreditCap: 100, NoticeVersion: "v1"}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.SetFoundryEnrichmentConsent(ctx, &foundrymodel.FoundryEnrichmentConsent{ID: f.other, WorkspaceID: f.ws, Enabled: true,
					MonthlyCreditCap: 100, NoticeVersion: "v1", UserID: user})
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_enrichment_consents WHERE id=?`, byOther),
			want:    resource(audit.ResourceTypeWorkspace, byWorkspace, "")},
		{name: "People enrichment off", method: foundryv1.FoundryService_UpdateFoundryEnrichment_FullMethodName,
			req: func(f *securityState) proto.Message {
				return &foundryv1.UpdateFoundryEnrichmentRequest{WorkspaceId: f.ws, NoticeVersion: "v1"}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.SetFoundryEnrichmentConsent(ctx, &foundrymodel.FoundryEnrichmentConsent{ID: f.other, WorkspaceID: f.ws,
					NoticeVersion: "v1", UserID: user})
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_enrichment_consents WHERE id=?`, byOther),
			want:    resource(audit.ResourceTypeWorkspace, byWorkspace, "")},
		{name: "a model provider", method: foundryv1.FoundryService_UpdateFoundryAI_FullMethodName,
			req: func(f *securityState) proto.Message {
				return &foundryv1.UpdateFoundryAIRequest{WorkspaceId: f.ws, ApiKey: "sk-secret"}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.CreateFoundryAIConfig(ctx, &foundrymodel.FoundryAIConfig{ID: f.other, WorkspaceID: f.ws, Kind: "anthropic",
					Settings: json.RawMessage(`{"v":1}`), Secret: &foundrymodel.FoundryAISecret{Ciphertext: []byte("sealed"), KeyID: "k1"},
					CreatedBy: user}, 10)
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_ai_configs WHERE id=?`, byOther),
			want:    resource(audit.ResourceTypeWorkspace, byWorkspace, "")},
		{name: "the default model provider", method: foundryv1.FoundryService_UpdateFoundryAI_FullMethodName,
			req: func(f *securityState) proto.Message { return &foundryv1.UpdateFoundryAIRequest{WorkspaceId: f.ws} },
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.ActivateFoundryAIDefault(ctx, f.ws, user)
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_ai_activations WHERE workspace_id=?`, byWorkspace),
			want:    resource(audit.ResourceTypeWorkspace, byWorkspace, "")},
		{name: "a member's sources", method: foundryv1.FoundryService_SetFoundryAccessGrants_FullMethodName,
			req: func(f *securityState) proto.Message {
				return &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: f.ws, Principal: &foundryv1.FoundryPrincipal{Kind: foundryv1.FoundryPrincipal_KIND_USER, Id: "user-grace"}}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				// As the handler does: its writes in one transaction of its own.
				return st.WithTx(ctx, func(tx foundrystore.Store) error {
					return tx.SetFoundryAccessGrants(ctx, f.ws, access.Principal{Kind: access.PrincipalUser, ID: "user-grace"},
						[]access.Target{access.WorkspaceTarget()}, &user)
				})
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_access_grants WHERE workspace_id=?`, byWorkspace),
			want: func(*securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypePrincipal, ID: "user-grace"}
			}},
		{name: "a member restricted", method: foundryv1.FoundryService_SetFoundryMemberRestricted_FullMethodName,
			req: func(f *securityState) proto.Message {
				return &foundryv1.SetFoundryMemberRestrictedRequest{WorkspaceId: f.ws, UserId: "user-grace", Restricted: true}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.SetFoundryMemberRestricted(ctx, f.ws, "user-grace", true, &user)
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_restricted_members WHERE workspace_id=?`, byWorkspace),
			want: func(*securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeMember, ID: "user-grace"}
			}},
		{name: "a member's restriction lifted", method: foundryv1.FoundryService_SetFoundryMemberRestricted_FullMethodName,
			seed: func(t *testing.T, st foundrystore.Store, f *securityState) {
				seeding(t, st.SetFoundryMemberRestricted(ctx, f.ws, "user-grace", true, &user))
			},
			req: func(f *securityState) proto.Message {
				return &foundryv1.SetFoundryMemberRestrictedRequest{WorkspaceId: f.ws, UserId: "user-grace"}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.SetFoundryMemberRestricted(ctx, f.ws, "user-grace", false, &user)
			},
			changed: exists(`SELECT COUNT(*) = 0 FROM foundry_restricted_members WHERE workspace_id=?`, byWorkspace),
			want: func(*securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeMember, ID: "user-grace"}
			}},
		{name: "a team", method: foundryv1.FoundryService_CreateFoundryTeam_FullMethodName,
			req: func(f *securityState) proto.Message {
				return &foundryv1.CreateFoundryTeamRequest{WorkspaceId: f.ws, Name: "Ops", MemberUserIds: []string{"user-grace"}}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.CreateFoundryTeam(ctx, &foundrymodel.FoundryTeam{ID: f.other, WorkspaceID: f.ws, Name: "Ops",
					MemberUserIDs: []string{"user-grace"}, CreatedByUserID: &user})
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_teams WHERE id=?`, byOther),
			want:    resource(audit.ResourceTypeTeam, byOther, "Ops")},
		{name: "a team's change", method: foundryv1.FoundryService_UpdateFoundryTeam_FullMethodName, seed: team,
			req: func(f *securityState) proto.Message {
				return &foundryv1.UpdateFoundryTeamRequest{WorkspaceId: f.ws, TeamId: f.other, Name: "Ops 2"}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.UpdateFoundryTeam(ctx, f.ws, f.other, "Ops 2", []string{"user-grace"})
			},
			changed: exists(`SELECT name = 'Ops 2' FROM foundry_teams WHERE id=?`, byOther),
			want:    resource(audit.ResourceTypeTeam, byOther, "Ops 2")},
		{name: "a team's delete", method: foundryv1.FoundryService_DeleteFoundryTeam_FullMethodName, seed: team,
			req: func(f *securityState) proto.Message {
				return &foundryv1.DeleteFoundryTeamRequest{WorkspaceId: f.ws, TeamId: f.other}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.DeleteFoundryTeam(ctx, f.ws, f.other)
			},
			changed: exists(`SELECT COUNT(*) = 0 FROM foundry_teams WHERE id=?`, byOther),
			want:    resource(audit.ResourceTypeTeam, byOther, "Ops")},
		{name: "Slack's install", method: foundryv1.FoundryService_FinishFoundrySlackInstall_FullMethodName,
			req: func(*securityState) proto.Message { return &foundryv1.FinishFoundrySlackInstallRequest{State: "state"} },
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				_, _, err := st.InstallFoundrySlack(ctx, f.slackInstall(), func(string) (foundrymodel.SlackSealedToken, error) {
					return foundrymodel.SlackSealedToken{Sealed: []byte("xoxb"), KeyID: "k1"}, nil
				})
				return err
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_slack_installs WHERE id=?`, byInstall),
			want:    resource(audit.ResourceTypeSlackInstall, byWorkspace, "")},
		{name: "Slack's disconnect", method: foundryv1.FoundryService_DisconnectFoundrySlack_FullMethodName, seed: installed,
			req: func(f *securityState) proto.Message {
				return &foundryv1.DisconnectFoundrySlackRequest{WorkspaceId: f.ws}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.RevokeFoundrySlackInstall(ctx, f.ws, f.install, true)
			},
			changed: exists(`SELECT revoked_at IS NOT NULL FROM foundry_slack_installs WHERE id=?`, byInstall),
			want:    resource(audit.ResourceTypeSlackInstall, byWorkspace, "")},
		{name: "Slack's bot mode", method: foundryv1.FoundryService_UpdateFoundrySlack_FullMethodName, seed: installed,
			req: func(f *securityState) proto.Message { return &foundryv1.UpdateFoundrySlackRequest{WorkspaceId: f.ws} },
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				_, err := st.SetFoundrySlackMode(ctx, f.ws, f.install, foundrymodel.SlackSharedBot{CredentialID: "cred-bot",
					Scope: foundrymodel.SlackBotWorkspace{}})
				return err
			},
			changed: exists(`SELECT bot_credential_id <=> 'cred-bot' FROM foundry_slack_installs WHERE id=?`, byInstall),
			want:    resource(audit.ResourceTypeSlackInstall, byWorkspace, "")},
		{name: "a Slack link", method: foundryv1.FoundryService_CreateFoundrySlackLink_FullMethodName, seed: linkToken,
			req: func(f *securityState) proto.Message {
				return &foundryv1.CreateFoundrySlackLinkRequest{WorkspaceId: f.ws, Token: "link-secret"}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				_, err := st.LinkFoundrySlackUser(ctx, f.ws, hashToken("link-"+f.other), user)
				return err
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_slack_links WHERE install_id=?`, byInstall),
			want: func(f *securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeSlackLink, ID: f.slackUser}
			}},
		{name: "a Slack link's delete", method: foundryv1.FoundryService_DeleteFoundrySlackLink_FullMethodName,
			seed: func(t *testing.T, st foundrystore.Store, f *securityState) {
				linkToken(t, st, f)
				_, err := st.LinkFoundrySlackUser(ctx, f.ws, hashToken("link-"+f.other), user)
				seeding(t, err)
			},
			req: func(f *securityState) proto.Message {
				return &foundryv1.DeleteFoundrySlackLinkRequest{WorkspaceId: f.ws, SlackUserId: f.slackUser}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.DeleteFoundrySlackLink(ctx, f.install, f.slackUser)
			},
			changed: exists(`SELECT COUNT(*) = 0 FROM foundry_slack_links WHERE install_id=?`, byInstall),
			want: func(f *securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeSlackLink, ID: f.slackUser}
			}},
		{name: "a person's Slack search", method: foundryv1.FoundryService_FinishFoundrySlackUserSearch_FullMethodName, seed: installed,
			req: func(f *securityState) proto.Message {
				return &foundryv1.FinishFoundrySlackUserSearchRequest{WorkspaceId: f.ws, State: "state",
					Answer: &foundryv1.FinishFoundrySlackUserSearchRequest_Code{Code: "code"}}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				_, err := st.ConnectFoundrySlackUser(ctx, f.ws, f.userToken())
				return err
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_slack_user_tokens WHERE install_id=?`, byInstall),
			want: func(f *securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeSlackLink, ID: f.slackUser}
			}},
		{name: "a person's Slack search's delete", method: foundryv1.FoundryService_DeleteFoundrySlackUserSearch_FullMethodName,
			seed: func(t *testing.T, st foundrystore.Store, f *securityState) {
				installed(t, st, f)
				_, err := st.ConnectFoundrySlackUser(ctx, f.ws, f.userToken())
				seeding(t, err)
			},
			req: func(f *securityState) proto.Message {
				return &foundryv1.DeleteFoundrySlackUserSearchRequest{WorkspaceId: f.ws}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				tok, err := st.GetFoundrySlackUserToken(ctx, f.install, user)
				if err != nil {
					return err
				}
				return st.DeleteFoundrySlackUserToken(ctx, tok)
			},
			changed: exists(`SELECT COUNT(*) = 0 FROM foundry_slack_user_tokens WHERE install_id=?`, byInstall),
			want: func(f *securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeSlackLink, ID: f.slackUser}
			}},
		{name: "a person's Gmail", method: foundryv1.FoundryService_FinishFoundryGmail_FullMethodName,
			req: func(f *securityState) proto.Message {
				return &foundryv1.FinishFoundryGmailRequest{WorkspaceId: f.ws, State: "state", Answer: &foundryv1.FinishFoundryGmailRequest_Code{Code: "code"}}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				_, _, err := st.ConnectFoundryGmail(ctx, f.gmail(), sealGmail)
				return err
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_gmail_accounts WHERE workspace_id=?`, byWorkspace),
			want: func(f *securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeGmailAccount, ID: f.gmail().NewID}
			}},
		{name: "a person's Gmail's delete", method: foundryv1.FoundryService_DeleteFoundryGmail_FullMethodName,
			seed: func(t *testing.T, st foundrystore.Store, f *securityState) {
				_, _, err := st.ConnectFoundryGmail(ctx, f.gmail(), sealGmail)
				seeding(t, err)
			},
			req: func(f *securityState) proto.Message { return &foundryv1.DeleteFoundryGmailRequest{WorkspaceId: f.ws} },
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				_, err := st.RemoveFoundryGmailAccount(ctx, f.ws, user)
				return err
			},
			changed: exists(`SELECT COUNT(*) = 0 FROM foundry_gmail_accounts WHERE workspace_id=?`, byWorkspace),
			want: func(f *securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeGmailAccount, ID: f.gmail().NewID}
			}},
		{name: "a person's Send", method: foundryv1.FoundryService_SendFoundryGmailDraft_FullMethodName,
			seed: func(t *testing.T, st foundrystore.Store, f *securityState) {
				_, _, err := st.ConnectFoundryGmail(ctx, f.gmail(), sealGmail)
				seeding(t, err)
				seedGmailDraft(t, auditTxDB.db, st, gmailDraftSeed{id: f.connector, ws: f.ws, user: user, account: f.gmail().NewID, says: "canary-email",
					email: func(*foundrymodel.GmailDraft) (foundrymodel.GmailSealed, error) {
						return foundrymodel.GmailSealed{Sealed: []byte("sealed"), KeyID: "k1"}, nil
					}})
			},
			req: func(f *securityState) proto.Message {
				return &foundryv1.SendFoundryGmailDraftRequest{WorkspaceId: f.ws, Id: f.connector, Revision: 1, Press: &foundryv1.SendFoundryGmailDraftRequest_Email{
					Email: &foundryv1.FoundryGmailEmail{To: []string{"canary-to@example.com"}, Subject: "canary-subject", Body: "canary-body"}}}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				_, _, err := st.StartFoundryGmailSend(ctx, f.ws, user, f.connector, func(held *foundrymodel.GmailDraft) (foundrymodel.GmailSealed, bool, error) {
					return held.Email, false, nil
				})
				return err
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_gmail_drafts WHERE id=? AND status='sending'`, byConnector),
			want: func(f *securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeGmailAccount, ID: f.gmail().NewID}
			}},
		{name: "Slack access", method: foundryv1.FoundryService_SetFoundrySlackAccess_FullMethodName, seed: installed,
			req: func(f *securityState) proto.Message {
				return &foundryv1.SetFoundrySlackAccessRequest{WorkspaceId: f.ws, SlackUserId: f.slackUser}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				_, err := st.AllowFoundrySlackUser(ctx, f.install, f.slackUser, user)
				return err
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_slack_links WHERE install_id=? AND access='read'`, byInstall),
			want: func(f *securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeSlackLink, ID: f.slackUser}
			}},
		{name: "Slack access declined", method: foundryv1.FoundryService_SetFoundrySlackAccess_FullMethodName, seed: asked,
			req: func(f *securityState) proto.Message {
				return &foundryv1.SetFoundrySlackAccessRequest{WorkspaceId: f.ws, SlackUserId: f.slackUser,
					Access: foundryv1.FoundrySlackLinkAccess_FOUNDRY_SLACK_LINK_ACCESS_NONE}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				// As the handler does for a request with no link.
				return st.DeleteFoundrySlackAccessRequest(ctx, f.install, f.slackUser)
			},
			changed: exists(`SELECT COUNT(*) = 0 FROM foundry_slack_access_requests WHERE install_id=?`, byInstall),
			want: func(f *securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeSlackLink, ID: f.slackUser}
			}},
		{name: "Slack access removed", method: foundryv1.FoundryService_SetFoundrySlackAccess_FullMethodName,
			seed: func(t *testing.T, st foundrystore.Store, f *securityState) {
				asked(t, st, f)
				_, err := st.AllowFoundrySlackUser(ctx, f.install, f.slackUser, user)
				seeding(t, err)
			},
			req: func(f *securityState) proto.Message {
				return &foundryv1.SetFoundrySlackAccessRequest{WorkspaceId: f.ws, SlackUserId: f.slackUser,
					Access: foundryv1.FoundrySlackLinkAccess_FOUNDRY_SLACK_LINK_ACCESS_NONE}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				// As the handler does for a read link: the link, then any
				// request (none here, since allowing dropped it).
				if err := st.DeleteFoundrySlackLink(ctx, f.install, f.slackUser); err != nil {
					return err
				}
				if err := st.DeleteFoundrySlackAccessRequest(ctx, f.install, f.slackUser); !errors.Is(err, foundrystore.ErrNotFound) {
					return fmt.Errorf("the request allowing dropped: %v", err)
				}
				return nil
			},
			changed: exists(`SELECT COUNT(*) = 0 FROM foundry_slack_links WHERE install_id=?`, byInstall),
			want: func(f *securityState) audit.Resource {
				return audit.Resource{Type: audit.ResourceTypeSlackLink, ID: f.slackUser}
			}},
		{name: "a relay link's code", method: foundryv1.FoundryService_AuthorizeFoundryRelayLink_FullMethodName,
			req: func(f *securityState) proto.Message {
				return &foundryv1.AuthorizeFoundryRelayLinkRequest{WorkspaceId: f.ws, Name: "Ada's Mac"}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.CreateFoundryRelayCode(ctx, f.relayCode(), 10*time.Minute)
			},
			changed: exists(`SELECT COUNT(*) = 1 FROM foundry_relay_codes WHERE workspace_id=?`, byWorkspace),
			want:    resource(audit.ResourceTypeRelayLink, byWorkspace, "Ada's Mac")},
		{name: "a relay link's revoke", method: foundryv1.FoundryService_RevokeFoundryRelayLink_FullMethodName,
			seed: func(t *testing.T, st foundrystore.Store, f *securityState) {
				seeding(t, st.CreateFoundryRelayCode(ctx, f.relayCode(), 10*time.Minute))
				_, err := st.RedeemFoundryRelayCode(ctx, f.relayCode().CodeHash, auditTxVerifier, f.other, hashToken("relay-"+f.other))
				seeding(t, err)
			},
			req: func(f *securityState) proto.Message {
				return &foundryv1.RevokeFoundryRelayLinkRequest{WorkspaceId: f.ws, LinkId: f.other}
			},
			change: func(ctx context.Context, st foundrystore.Store, f *securityState) error {
				return st.RevokeFoundryRelayLink(ctx, f.ws, f.other)
			},
			changed: exists(`SELECT revoked_at IS NOT NULL FROM foundry_relay_links WHERE id=?`, byOther),
			want:    resource(audit.ResourceTypeRelayLink, byOther, "")},
	}
}

// auditTxElsewhere are the security set's methods whose changes a local
// install's directory makes, in its own transactions: package local's
// tests run them.
var auditTxElsewhere = []string{
	foundryv1.FoundryService_CreateFoundryAgentHostPairing_FullMethodName,
	foundryv1.FoundryService_RevokeFoundryAgentHost_FullMethodName,
	foundryv1.FoundryService_StartFoundryRelayLink_FullMethodName,
	foundryv1.FoundryService_CompleteFoundryRelayLink_FullMethodName,
	foundryv1.FoundryService_UpdateFoundryRelay_FullMethodName,
	foundryv1.FoundryService_UnlinkFoundryRelay_FullMethodName,
	directoryv1.DirectoryService_CreateServiceCredential_FullMethodName,
	directoryv1.DirectoryService_RevokeServiceCredential_FullMethodName,
	directoryv1.DirectoryService_InviteWorkspaceMember_FullMethodName,
	directoryv1.DirectoryService_RevokeWorkspaceInvitation_FullMethodName,
	directoryv1.DirectoryService_RemoveWorkspaceMember_FullMethodName,
	directoryv1.DirectoryService_UpdateMemberRole_FullMethodName,
}

// auditTxCall runs fixture's change through the hook as method's call by
// the test's person, with handler's answer an empty response of the
// method's type.
func auditTxCall(t *testing.T, s *Service, fx securityFixture, f *securityState, handler func(ctx context.Context) error) error {
	t.Helper()
	md, err := methodDescriptor(fx.method)
	if err != nil {
		t.Fatal(err)
	}
	ctx := ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: auditTxUser})
	_, err = s.audit(ctx, fx.req(f), &grpc.UnaryServerInfo{FullMethod: fx.method}, func(ctx context.Context, _ any) (any, error) {
		if err := handler(ctx); err != nil {
			return nil, err
		}
		return dynamicpb.NewMessage(md.Output()), nil
	})
	return err
}

func newSecurityState(t *testing.T, db *sql.DB) *securityState {
	t.Helper()
	f := &securityState{ws: id.New(), connector: id.New(), other: id.New(), install: id.New(), slackUser: "U" + id.New()}
	if _, err := db.Exec(`INSERT INTO workspaces (id) VALUES (?)`, f.ws); err != nil {
		t.Fatal(err)
	}
	return f
}

// Every change of the security set commits with its event: refused, the
// event takes the change with it; made, the event is in the log before the
// call returns, staged in the change's transaction, as its catalog entry
// says, by its person on the site.
func TestSecurityActionsWriteInTx(t *testing.T) {
	db, st := auditTxStore(t)
	s := &Service{deps: &runtimeDeps{DB: st}}
	fixtures := securityFixtures()

	covered := slices.Clone(auditTxElsewhere)
	for _, fx := range fixtures {
		covered = append(covered, fx.method)
	}
	covered = slices.Compact(slices.Sorted(slices.Values(covered)))
	want := slices.Sorted(slices.Values(auditSecuritySet))
	if !slices.Equal(covered, want) {
		t.Fatalf("the fixtures cover\n%s\nnot the security set\n%s", strings.Join(covered, "\n"), strings.Join(want, "\n"))
	}

	for _, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			e, ok := auditCatalog[fx.method].(auditEntry)
			if !ok || e.durability != inTx {
				t.Fatalf("%s isn't an in-transaction entry", fx.method)
			}
			f := newSecurityState(t, db)
			if fx.seed != nil {
				fx.seed(t, st, f)
			}

			// Refused: the change rolls back with its event, and the call
			// fails with nothing recorded.
			restore := auditTxRefusal(t, db)
			err := auditTxCall(t, s, fx, f, func(ctx context.Context) error { return fx.change(ctx, st, f) })
			restore()
			if err == nil || !strings.Contains(err.Error(), "audit event refused") {
				t.Fatalf("a refused event didn't fail the change: %v", err)
			}
			if fx.changed(t, db, f) {
				t.Fatal("the change committed without its event")
			}
			if got := auditTxEvents(t, st, f.ws); len(got) != 0 {
				t.Fatalf("a failed call recorded %+v", got)
			}

			// Made: the event is in the log once the store returns, before
			// the call's own write after success.
			tx := testutil.ToFloat64(auditWrites.WithLabelValues(auditPathTx, auditOutcomeOK))
			unstaged := testutil.ToFloat64(auditTxUnstaged.WithLabelValues(fx.method))
			var staged []audit.Event
			if err := auditTxCall(t, s, fx, f, func(ctx context.Context) error {
				if err := fx.change(ctx, st, f); err != nil {
					return err
				}
				staged = auditTxEvents(t, st, f.ws)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if !fx.changed(t, db, f) {
				t.Fatal("the change isn't in the database")
			}
			if len(staged) != 1 {
				t.Fatalf("the store committed %d events with the change", len(staged))
			}
			if testutil.ToFloat64(auditWrites.WithLabelValues(auditPathTx, auditOutcomeOK)) != tx+1 ||
				testutil.ToFloat64(auditTxUnstaged.WithLabelValues(fx.method)) != unstaged {
				t.Fatal("the call isn't counted as staged")
			}
			got := auditTxEvents(t, st, f.ws)
			if len(got) != 1 || got[0].ID != staged[0].ID {
				t.Fatalf("the write after success didn't keep the staged row: %+v", got)
			}
			ev := got[0]
			if ev.Action != e.action || ev.Resource.Type != e.resource || ev.Actor != (audit.User{ID: auditTxUser, Source: audit.UserApp}) {
				t.Fatalf("%+v", ev)
			}
			if want := fx.want(f); ev.Resource != want {
				t.Fatalf("resource %+v, want %+v", ev.Resource, want)
			}
		})
	}
}

// A store's transaction that fails after staging the event and runs again
// (InstallFoundrySlack's retry of a deadlock, UpdateEventSource's) stages
// it again under the same id: one row, and the write after success keeps
// it.
func TestSecurityActionRetryIsOneRow(t *testing.T) {
	db, st := auditTxStore(t)
	s := &Service{deps: &runtimeDeps{DB: st}}
	i := slices.IndexFunc(securityFixtures(), func(fx securityFixture) bool { return fx.name == "Slack's install" })
	fx := securityFixtures()[i]
	f := newSecurityState(t, db)
	var first error
	if err := auditTxCall(t, s, fx, f, func(ctx context.Context) error {
		restore := auditTxRefusal(t, db)
		first = fx.change(ctx, st, f)
		restore()
		return fx.change(ctx, st, f)
	}); err != nil {
		t.Fatal(err)
	}
	if first == nil {
		t.Fatal("the first attempt didn't fail")
	}
	if got := auditTxEvents(t, st, f.ws); len(got) != 1 || got[0].Resource.ID != f.ws {
		t.Fatalf("%+v", got)
	}
}

// Without a call's event on its context (a worker, a seed), a security
// method writes no event, in a transaction of its own or a host's.
func TestSecurityActionsWithoutACall(t *testing.T) {
	db, st := auditTxStore(t)
	f := newSecurityState(t, db)
	ctx := context.Background()
	user := auditTxUser
	if err := st.CreateFoundryTeam(ctx, &foundrymodel.FoundryTeam{ID: f.other, WorkspaceID: f.ws, Name: "Ops", CreatedByUserID: &user}); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := foundrystore.InTx(tx, auditTxWorkspaces{}).DeleteFoundryTeam(ctx, f.ws, f.other); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := auditTxEvents(t, st, f.ws); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}
