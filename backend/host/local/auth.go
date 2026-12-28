package local

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// MinSiteToken is the shortest site token an install accepts.
const MinSiteToken = 32

// Ontologies is what the front end reads of Foundry's store: the ontology
// a call names. store.ReadStore is it.
type Ontologies interface {
	GetFoundryOntology(ctx context.Context, workspaceID, id string) (*model.FoundryOntology, error)
}

// Authenticator authenticates the site token as the owner and service
// credentials as source grantees. Each RPC is checked against the install's
// allowlist and workspace; Foundry checks source grants in its handlers.
//
// On a team install (EnableTeam) the site token is no one: a person calls
// with their session's token (SessionPrefix), each call is checked against
// what their role may do (permissions), and Founder's in-process calls carry
// the install's internal token and the user they act for (ActAsHeader).
type Authenticator struct {
	digest     [sha256.Size]byte
	directory  Directory
	ontologies Ontologies
	logger     *slog.Logger
	team       *teamAuth
}

// SessionPrefix starts a team member's session token: "hxs_" and 32 random
// bytes, base64url without padding.
const SessionPrefix = "hxs_"

// ActAsHeader names the user an in-process call with the internal token acts
// for. It means nothing with any other token.
const ActAsHeader = "x-foundry-act-as"

// ViaHeader says what a call with the site token, or a team install's
// internal token, came through on its caller's behalf: Founder ("founder"),
// Slack ("slack"), the install's MCP or HTTP Ask ("mcp"), or a step of an
// automation's run ("automation:" and the run's id), as viaValue writes it.
// It is for the workspace's audit log only (ports.Actor's Via): it grants
// nothing. Any other token's calls carry none that is read, so an agent's
// key can't relabel its calls; whoever holds the site token relabels only
// their own.
const ViaHeader = "x-foundry-via"

// The values of ViaHeader.
const (
	viaFounder          = "founder"
	viaSlack            = "slack"
	viaMCP              = "mcp"
	viaAutomationPrefix = "automation:"
)

// viaValue is ViaHeader's value for a call made with a's via, "" for none:
// an error for an automation's step that names no run, or a run named
// without one.
func viaValue(a ports.Actor) (string, error) {
	if (a.Via == ports.ViaAutomation) != (a.AutomationRunID != "") {
		return "", errors.New("local: an automation's step names its run, and only a step names one")
	}
	switch a.Via {
	case ports.ViaUnspecified:
		return "", nil
	case ports.ViaFounder:
		return viaFounder, nil
	case ports.ViaSlack:
		return viaSlack, nil
	case ports.ViaMCP:
		return viaMCP, nil
	case ports.ViaAutomation:
		return viaAutomationPrefix + a.AutomationRunID, nil
	}
	return "", fmt.Errorf("local: no via %d", a.Via)
}

// errVia refuses a ViaHeader no install writes.
var errVia = status.Error(codes.InvalidArgument, ViaHeader+" is founder, slack, mcp or automation:<run id>")

// attributed is actor with the via md's ViaHeader names, if any: for a call
// with the site token or the internal token only. Copies of one value (a
// gateway may forward it twice) are one.
func attributed(md metadata.MD, actor ports.Actor) (ports.Actor, error) {
	values := md.Get(ViaHeader)
	if len(values) == 0 {
		return actor, nil
	}
	if slices.ContainsFunc(values[1:], func(v string) bool { return v != values[0] }) {
		return ports.Actor{}, errVia
	}
	switch value := values[0]; {
	case value == viaFounder:
		actor.Via = ports.ViaFounder
	case value == viaSlack:
		actor.Via = ports.ViaSlack
	case value == viaMCP:
		actor.Via = ports.ViaMCP
	case strings.HasPrefix(value, viaAutomationPrefix):
		run, err := ulid.ParseStrict(strings.TrimPrefix(value, viaAutomationPrefix))
		if err != nil {
			return ports.Actor{}, errVia
		}
		actor.Via, actor.AutomationRunID = ports.ViaAutomation, run.String()
	default:
		return ports.Actor{}, errVia
	}
	return actor, nil
}

// TeamSessions is what a team install's front end reads of its directory;
// *directory.Store is it.
type TeamSessions interface {
	SessionUser(ctx context.Context, tokenHash string, idle time.Duration, now time.Time) (directory.User, error)
}

var _ TeamSessions = (*directory.Store)(nil)

// TeamAuth makes an Authenticator a team install's.
type TeamAuth struct {
	Sessions TeamSessions
	// Idle is how long a session lasts unused.
	Idle time.Duration
	// Internal is the token Founder's sessions call the install's own gRPC
	// with, in this process only: made at start, never written anywhere.
	Internal string
	Now      func() time.Time
}

type teamAuth struct {
	TeamAuth
	internal [sha256.Size]byte
}

// EnableTeam makes a the front end of a team install.
func (a *Authenticator) EnableTeam(t TeamAuth) error {
	if len(t.Internal) < MinSiteToken {
		return errors.New("local: the internal token must be at least 32 bytes")
	}
	if t.Sessions == nil || t.Idle <= 0 {
		return errors.New("local: a team install needs its sessions and their idle time")
	}
	if t.Now == nil {
		t.Now = time.Now
	}
	a.team = &teamAuth{TeamAuth: t, internal: sha256.Sum256([]byte(t.Internal))}
	return nil
}

// Team reports whether a is a team install's.
func (a *Authenticator) Team() bool { return a.team != nil }

// HashSession is a session token as the directory keeps it.
func HashSession(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// roleKey carries a team member's role beside their Actor.
type roleKey struct{}

func withRole(ctx context.Context, role directory.Role) context.Context {
	return context.WithValue(ctx, roleKey{}, role)
}

// roleFrom is the role of the team member ctx is a call of.
func roleFrom(ctx context.Context) (directory.Role, bool) {
	r, ok := ctx.Value(roleKey{}).(directory.Role)
	return r, ok
}

// teamAllows refuses a team member's call to method their role doesn't
// allow, and every call to what a team install serves no one. A source
// grantee's calls are decided by its grants, as on a standalone install.
func (a *Authenticator) teamAllows(ctx context.Context, method string) error {
	if a.team == nil {
		return nil
	}
	if teamRefused[method] {
		return withReason(status.Newf(codes.FailedPrecondition, "%s is not available on this install", method), UnsupportedReason, "foundry.helix-db.com")
	}
	actor, _ := ports.ActorFrom(ctx)
	if actor.Source != ports.SourceUser {
		return nil
	}
	role, ok := roleFrom(ctx)
	ps, listed := permissions[method]
	if !ok || !mayAll(role, ps, listed) {
		return status.Error(codes.PermissionDenied, "your role doesn't allow this")
	}
	return nil
}

// NewAuthenticator accepts token, at least MinSiteToken bytes, as the owner
// of directory's workspaces, and the directory's scoped service credentials.
func NewAuthenticator(token string, directory Directory, ontologies Ontologies, logger *slog.Logger) (*Authenticator, error) {
	if len(token) < MinSiteToken {
		return nil, errors.New("local: the site token must be at least 32 bytes")
	}
	return &Authenticator{digest: sha256.Sum256([]byte(token)), directory: directory, ontologies: ontologies, logger: logger}, nil
}

func (a *Authenticator) Unary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, err := a.gate(ctx, info.FullMethod, req)
		if err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

// Stream gates a stream as a unary call with no request: the install serves
// no streaming method but the health service's Watch.
func (a *Authenticator) Stream() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx, err := a.gate(ss.Context(), info.FullMethod, nil)
		if err != nil {
			return err
		}
		return handler(srv, &stream{ServerStream: ss, ctx: ctx})
	}
}

type stream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *stream) Context() context.Context { return s.ctx }

func (a *Authenticator) gate(ctx context.Context, method string, req any) (context.Context, error) {
	if healthMethods[method] {
		return ctx, nil
	}
	ctx, err := a.authenticate(ctx)
	if err != nil {
		return nil, err
	}
	check, served := methods[method]
	if !served {
		return nil, unsupported(method)
	}
	actor, _ := ports.ActorFrom(ctx)
	if actor.Source == ports.SourceGrantee {
		r, ok := req.(interface{ GetWorkspaceId() string })
		if !access.GranteeAdmits(method) || !ok || r.GetWorkspaceId() != actor.WorkspaceID {
			return nil, status.Error(codes.PermissionDenied, "source grants don't allow this call")
		}
	}
	if err := a.teamAllows(ctx, method); err != nil {
		return nil, err
	}
	workspaceID, err := a.authorize(ctx, check, req)
	if err != nil {
		return nil, err
	}
	actor.WorkspaceID = workspaceID
	return ports.WithActor(ctx, actor), nil
}

// authenticate discards any supplied actor and resolves only the bearer.
func (a *Authenticator) authenticate(ctx context.Context) (context.Context, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	values := md.Get("authorization")
	const prefix = "bearer "
	if len(values) == 0 || len(values[0]) < len(prefix) || !strings.EqualFold(values[0][:len(prefix)], prefix) {
		return nil, rejected("invalid token")
	}
	// grpc-gateway forwards Authorization twice; differing bearers are ambiguous.
	for _, value := range values[1:] {
		if value != values[0] {
			return nil, rejected("invalid token")
		}
	}
	token := strings.TrimSpace(values[0][len(prefix):])
	got := sha256.Sum256([]byte(token))
	if a.team != nil {
		return a.authenticateTeam(ctx, md, token, got)
	}
	if subtle.ConstantTimeCompare(got[:], a.digest[:]) != 1 {
		return a.serviceCredential(ctx, token)
	}
	owner, err := a.directory.Owner(ctx)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, rejected("identity no longer exists")
	case err != nil:
		a.logger.Error("local: read the owner", "err", err)
		return nil, status.Error(codes.Internal, "auth hydrate failed")
	}
	actor, err := attributed(md, ports.Actor{Source: ports.SourceUser, UserID: owner.ID,
		QueryRead: ports.AllProjects(), QueryWrite: ports.AllProjects()})
	if err != nil {
		return nil, err
	}
	return ports.WithActor(ctx, actor), nil
}

// serviceCredential is token as an agent's key: a source grantee of its
// workspace.
func (a *Authenticator) serviceCredential(ctx context.Context, token string) (context.Context, error) {
	credential, err := a.directory.AuthenticateServiceCredential(ctx, token)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, rejected("invalid token")
	case err != nil:
		a.logger.Error("local: authenticate service credential", "err", err)
		return nil, status.Error(codes.Internal, "auth hydrate failed")
	}
	return ports.WithActor(ctx, ports.Actor{Source: ports.SourceGrantee,
		ServiceCredentialID: credential.ID, WorkspaceID: credential.WorkspaceID}), nil
}

// authenticateTeam resolves a team install's bearer (token, digest its
// SHA-256): the internal token with the user it acts for, a session, or an
// agent's key. The site token is no one's.
func (a *Authenticator) authenticateTeam(ctx context.Context, md metadata.MD, token string, digest [sha256.Size]byte) (context.Context, error) {
	switch {
	case subtle.ConstantTimeCompare(digest[:], a.digest[:]) == 1:
		return nil, rejected("the site token signs people in; it calls nothing as anyone")
	case subtle.ConstantTimeCompare(digest[:], a.team.internal[:]) == 1:
		ids := md.Get(ActAsHeader)
		if len(ids) != 1 || ids[0] == "" {
			return nil, rejected("invalid token")
		}
		u, err := a.directory.User(ctx, ids[0])
		switch {
		case errors.Is(err, store.ErrNotFound) || err == nil && (u.Issuer == "" || u.RemovedAt != nil):
			return nil, rejected("identity no longer exists")
		case err != nil:
			a.logger.Error("local: read the user acted for", "err", err)
			return nil, status.Error(codes.Internal, "auth hydrate failed")
		}
		actor, err := attributed(md, actorFor(u))
		if err != nil {
			return nil, err
		}
		return withRole(ports.WithActor(ctx, actor), u.Role), nil
	case strings.HasPrefix(token, SessionPrefix):
		u, err := a.team.Sessions.SessionUser(ctx, HashSession(token), a.team.Idle, a.team.Now())
		switch {
		case errors.Is(err, store.ErrNotFound) || err == nil && (u.Issuer == "" || u.RemovedAt != nil):
			return nil, rejected("session expired")
		case err != nil:
			a.logger.Error("local: read session", "err", err)
			return nil, status.Error(codes.Internal, "auth hydrate failed")
		}
		return withRole(ports.WithActor(ctx, actorFor(u)), u.Role), nil
	}
	return a.serviceCredential(ctx, token)
}

// authorize checks what req names for check, and returns its workspace.
func (a *Authenticator) authorize(ctx context.Context, check check, req any) (string, error) {
	if check == checkHandler {
		return "", nil
	}
	r, ok := req.(interface{ GetWorkspaceId() string })
	if !ok {
		return "", status.Errorf(codes.Internal, "authz: %T has no workspace", req)
	}
	ws := r.GetWorkspaceId()
	switch check {
	case checkWorkspace:
		if ws == "" {
			return "", status.Error(codes.InvalidArgument, "workspace_id is required")
		}
	case checkTenant:
		t, ok := req.(interface{ GetTenantId() string })
		if !ok {
			return "", status.Errorf(codes.Internal, "authz: %T has no database", req)
		}
		if ws == "" || t.GetTenantId() == "" {
			return "", status.Error(codes.InvalidArgument, "workspace_id and tenant_id are required")
		}
		tenant, err := a.directory.Tenant(ctx, t.GetTenantId())
		if errors.Is(err, store.ErrNotFound) || err == nil && (tenant.Deleted() || tenant.WorkspaceID != ws) {
			return "", status.Error(codes.NotFound, "resource not found")
		}
		if err != nil {
			return "", status.Errorf(codes.Internal, "authz: get tenant: %v", err)
		}
	case checkOntology:
		o, ok := req.(interface{ GetOntologyId() string })
		if !ok {
			return "", status.Errorf(codes.Internal, "authz: %T has no ontology", req)
		}
		if ws == "" || o.GetOntologyId() == "" {
			return "", status.Error(codes.InvalidArgument, "workspace_id and ontology_id are required")
		}
		ontology, err := a.ontologies.GetFoundryOntology(ctx, ws, o.GetOntologyId())
		if errors.Is(err, store.ErrNotFound) || err == nil && ontology.DeletedAt != nil {
			return "", status.Error(codes.NotFound, "resource not found")
		}
		if err != nil {
			return "", status.Errorf(codes.Internal, "authz: get ontology: %v", err)
		}
	}
	// A workspace being deleted is gone already: nothing may be made in it
	// that its delete would leave behind.
	w, err := a.directory.Workspace(ctx, ws)
	if errors.Is(err, store.ErrNotFound) || err == nil && !w.Live() {
		return "", status.Error(codes.PermissionDenied, "workspace access required")
	}
	if err != nil {
		return "", status.Errorf(codes.Internal, "authz: get workspace: %v", err)
	}
	return ws, nil
}

// PreDispatchAuthenticationReason tags an Unauthenticated call refused
// before its handler ran, so a client can tell a rejected token from a
// handler's error.
const PreDispatchAuthenticationReason = "SESSION_REJECTED_PRE_DISPATCH"

func rejected(message string) error {
	return withReason(status.New(codes.Unauthenticated, message), PreDispatchAuthenticationReason, "auth.helix-db.com")
}

// UnsupportedReason is the reason of a call to a method a standalone
// install does not serve.
const UnsupportedReason = "LOCAL_MODE_UNSUPPORTED"

func unsupported(method string) error {
	return withReason(status.Newf(codes.FailedPrecondition, "%s is not available in local mode", method), UnsupportedReason, "foundry.helix-db.com")
}

func withReason(st *status.Status, reason, domain string) error {
	detailed, err := st.WithDetails(&errdetails.ErrorInfo{Reason: reason, Domain: domain})
	if err != nil {
		return st.Err()
	}
	return detailed.Err()
}
