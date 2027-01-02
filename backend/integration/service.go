// Package integration exposes Foundry's operations to agent tools and HTTP clients.
// Authentication, authorization and hosting-specific resources are supplied by the host.
package integration

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Grant string

const (
	UserOnly    Grant = "user"
	QueryRead   Grant = "database.query.read"
	QueryWrite  Grant = "database.query.write"
	ProjectRead Grant = "project.read"
	// SourceSend lists the API sources a caller may send to, and sends to one. A host grants it
	// only to a partner app's install whose token holds HTTPScopeWrite, which calls as a grantee:
	// Foundry then admits it only to the API sources its grants cover (access.Sources).
	SourceSend Grant = "foundry.source.send"
)

type Permission string

const (
	PermissionWorkspaceRead             Permission = "workspace.read"
	PermissionDatabaseQueryRead         Permission = "database.query.read"
	PermissionDatabaseQueryWrite        Permission = "database.query.write"
	PermissionWorkspaceConnectorsManage Permission = "workspace.connectors.manage"
	PermissionWorkspaceOntologyManage   Permission = "workspace.ontology.manage"
)

// Identity contains only trusted, host-derived identity and authorization decisions.
// None of its callbacks may trust actor fields from a client's request.
type Identity struct {
	User, Agent, ServiceKey bool
	// WorkspaceID is a service key's own Workspace, which an empty workspace_id names.
	WorkspaceID string
	// OnlyWorkspace is, for a user, the Workspace an empty workspace_id names: the one they
	// belong to, read when a call leaves workspace_id empty, so a Workspace made since the
	// host last read their memberships counts; empty for a user of several. Nil names none.
	OnlyWorkspace func(context.Context) string
	// Workspaces lists, for a user of several, the Workspaces they belong to, whose answer
	// settings the MCP's instructions name (instructions.go: at most MaxStyledWorkspaces are
	// read). Nil names none: an agent is then told only the settings of the Workspace an empty
	// workspace_id names.
	Workspaces    func(context.Context) []string
	EventSource   *EventSourceIdentity
	HasPermission func(Permission) bool
	Allows        func(workspaceID, projectID string, grant Grant) bool
	Authorize     func(context.Context, any, Grant, ...string) error
	WithScope     func(context.Context, string, bool) context.Context
	// FoundryGrants says Foundry gives it something, though it reads no database (source grants,
	// or the whole workspace for a Slack bot whose scope is the workspace): it discovers the read
	// tools, and each call is decided as it is made.
	FoundryGrants bool
	// AsGrantee is ctx for a call made as a grantee of source grants, and IsGrantee whether Authorize
	// admitted ctx as one. Nil on a host without grants.
	AsGrantee func(context.Context) context.Context
	IsGrantee func(context.Context) bool
	// Confirm is who confirms the actions it prepares (agent.go); nil is the
	// caller, as the MCP's clients do.
	Confirm ConfirmMode
}

type EventSourceIdentity struct{ WorkspaceID, ConnectorID string }

type Directory interface {
	// AuthorizeCreate refuses a create_ontology on a new database, at prepare, unless the caller
	// ctx carries may make every call the website's wizard makes: CreateProject when projectID
	// is empty, CreateTenant and CreateFoundryOntology. ValidateFoundryOperation has already
	// refused every caller but a user. A host that would make this Workspace no database refuses
	// here too (NoNewDatabase), before a confirmation is spent, and so does one whose
	// CreateFoundryOntology would refuse a Workspace its plan, with that refusal: the project and
	// database are made before the ontology is.
	AuthorizeCreate(ctx context.Context, workspaceID, projectID string) error
	// TenantWorkspace reports a database that doesn't exist with codes.NotFound; any other error
	// is a lookup that failed, which says nothing of the database.
	TenantWorkspace(ctx context.Context, tenantID string) (string, error)
	CreateProject(ctx context.Context, workspaceID, slug, name string) (string, error)
	CreateDatabase(ctx context.Context, projectID, name, slug string) (string, error)
}

type ConfirmationBinding struct {
	ID, Token, Operation, Target, Audience, PayloadHash string
}

type Confirmation struct {
	ID, Token string
	ExpiresAt time.Time
}

// Confirmations must bind the authenticated principal in addition to Binding.
// Consume must atomically spend the token before returning success.
type Confirmations interface {
	Prepare(context.Context, ConfirmationBinding) (Confirmation, error)
	Consume(context.Context, ConfirmationBinding) error
}

// Call is what a tool tells its host's audit of itself. QuestionID is set as soon as a question is
// known to exist, so it survives the call failing afterwards.
type Call struct{ ResourceKind, ResourceID, QuestionID string }
type Invocation func(context.Context, *Call) (any, int, error)
type Runner func(context.Context, string, Invocation) (*mcp.CallToolResult, any, error)

// MaxQuestionWait is the longest one attempt of a question can run (config.AskConfig's
// AttemptTimeout at the most foundry.ask.max_wall_secs allows): a wait this long ends with the
// question, unless it waits queued or is retried.
const MaxQuestionWait = config.AskReadyWait + config.AskWallSecsLimit*time.Second + config.AskAttemptMargin

type Service struct {
	Foundry FoundryBackendAPI
	Actions FoundryActionAPI
	// Workflows is the backend's workflow RPCs, behind the use case tools; nil leaves them out.
	Workflows               FoundryWorkflowBackendAPI
	Directory               Directory
	Confirmations           Confirmations
	Documents               config.DocumentsConfig
	FoundryURL, ResourceURI string
	EventsURL               *url.URL
	Events                  bool
	// Wait bounds a call's wait for a question or a sign-in (0 is defaultFoundryWait), and JobWait
	// one for a generation, load or sync (0 is Wait): a local install's MCP waits on jobs longer,
	// since an agent there has nothing else to do while a draft runs.
	Wait, JobWait time.Duration
	Polls         []time.Duration
	// QuestionWait is how long ask and get_question wait for a question to end; zero is Wait.
	// A host whose clients wait as long as a question runs sets MaxQuestionWait: the install's
	// MCP and HTTP Ask, and Founder's tools (ForAgent), so an agent asks once rather than
	// polling get_question.
	QuestionWait time.Duration
	// WaitDeadline, when set, ends every wait waitDeadlineMargin before it, as a deadline on the
	// call's context does: the in-process Assistant sets its turn's wall time here, since a
	// client's deadline doesn't cross the MCP transport to its server's handlers.
	WaitDeadline time.Time
	// OnAsked, when set, is called once an ask has stored its question, before it waits for the
	// answer: Founder marks the questions its turns ask as its own here (nil elsewhere).
	OnAsked func(ctx context.Context, ontologyID, questionID string)
	RunTool Runner
	Logger  *slog.Logger
	// SampleDatabase is where the host serves the sample company's tables, for add_sample_data;
	// nil where it serves none.
	SampleDatabase *SampleDatabase
	// AgentHosts is whether the host has helpers that run the Assistant on its owner's Claude or
	// ChatGPT subscription (a standalone install): only then is toolFoundryGetAssistantRuntime
	// registered and its operations offered.
	AgentHosts bool
	// SignIn is whether the host offers connecting a connector by signing in at its provider
	// (hosted: pipes.enabled). Only then are the sign-in tools registered; a local install
	// has no provider accounts and leaves it false.
	SignIn bool
	// PublicDashboards is whether the host offers dashboards' public links
	// (config.PublicDashboards: hosted, with foundry.dashboards.public_enabled).
	// Only then are publish_dashboard and unpublish_dashboard offered.
	PublicDashboards bool
	// AutomationsOff is whether the host has workflows turned off (foundry.automations.enabled
	// false), where the backend refuses every workflow route: its workflow tools are then not
	// registered and their operations not offered. The zero value offers them.
	AutomationsOff bool
	// ShowsCosts is whether results and descriptions say what work cost: an install's, whose own
	// money it is. Hosted leaves it false, since its plan includes the AI and a run's cost would
	// say how much of it: no schema then lists a cost, and no result holds one (cost).
	ShowsCosts bool
}

// cost is what a result says of micros spent: nil, and so absent, unless the host shows costs.
func (s *Service) cost(micros int64) *int64 {
	if !s.ShowsCosts {
		return nil
	}
	return &micros
}

func (s *Service) AddTools(server *mcp.Server, identity *Identity) {
	s.AddFoundryTools(server, identity)
}
func (s *Service) AddSendTool(server *mcp.Server, identity *Identity) {
	s.AddFoundrySendTool(server, identity)
}

// AddReadTool registers a host's own read-only tool, run as Foundry's tools are: under Run, so it
// logs its call, and its content starts with the notice that what it returns is untrusted.
func AddReadTool[In, Out any](
	s *Service, server *mcp.Server, identity *Identity, name, title, description string,
	handle func(context.Context, *Identity, *Call, In) (Out, int, error),
) {
	t := tool(name, description)
	t.Title = title
	addFoundryTool(s, server, identity, t, handle)
}

func (s *Service) Run(ctx context.Context, name string, invoke Invocation) (*mcp.CallToolResult, any, error) {
	if s.RunTool != nil {
		return s.RunTool(ctx, name, invoke)
	}
	started := time.Now()
	call := &Call{}
	out, count, err := invoke(ctx, call)
	if s.Logger != nil {
		code := ""
		if err != nil {
			code = string(stableErrorCode(err))
		}
		s.Logger.Info("Foundry tool call", "tool", name, "resource_kind", call.ResourceKind, "resource_id", call.ResourceID,
			"duration_ms", time.Since(started).Milliseconds(), "result_count", count, "error_code", code)
	}
	if err != nil {
		return nil, nil, ToolError(err)
	}
	// The SDK sets structuredContent from out, but adds its JSON to content only when content is
	// empty. A client that reads only content needs it after the notice, as the spec suggests.
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, nil, ToolError(errCodeInternal)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: untrustedContentNotice},
		&mcp.TextContent{Text: string(encoded)},
	}}, out, nil
}

type ConfirmationOutput = confirmationOutput
