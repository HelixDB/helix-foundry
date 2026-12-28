package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

const maxConnectorNameLength = 120

// ListConnectorKinds lists the kinds a workspace can connect, each with the
// lowest plan that includes it (a kind no plan of this deployment includes
// is left out: no upgrade would unlock it), whether the caller can connect it by
// signing in (ProviderAccounts.Kinds; never where there is no broker), and
// what a customer sets up for it: an S3 role's trust, or, where signed-in
// GitHub connectors read through Helix Foundry's GitHub App, its install
// link.
func (s *Service) ListConnectorKinds(ctx context.Context, req *foundryv1.ListConnectorKindsRequest) (*foundryv1.ListConnectorKindsResponse, error) {
	catalog, _, err := s.connectors(req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	plan, err := s.workspacePlan(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	plans := s.foundryCatalog()
	signIn := s.signInKinds(ctx, req.GetWorkspaceId(), actor(ctx).UserID)
	install := s.connectorsConfig().GitHubAppInstallURL
	resp := &foundryv1.ListConnectorKindsResponse{}
	for _, k := range catalog.Kinds() {
		lowest := plans.LowestWith(k.Name())
		if lowest == nil {
			continue
		}
		kind := &foundryv1.ConnectorKind{Kind: k.Name(), DisplayName: k.DisplayName(), Available: plan.Includes(k.Name()),
			SignIn: slices.Contains(signIn, k.Name()), PlanCode: lowest.Code, RequiresPro: lowest != plans.Free()}
		if rs, ok := k.(connector.RoleSetup); ok {
			if principal, externalID, on := rs.Setup(req.GetWorkspaceId()); on {
				kind.Setup = &foundryv1.ConnectorKind_S3{S3: &foundryv1.S3ConnectorSetup{PrincipalArn: principal, ExternalId: externalID}}
			}
		}
		if k.Name() == "github" && install != "" && s.deps.Accounts != nil {
			kind.Setup = &foundryv1.ConnectorKind_Github{Github: &foundryv1.GitHubConnectorSetup{InstallUrl: install}}
		}
		if k.Name() == foundrymodel.ConnectorKindSlack {
			setup, err := s.slackSetup(ctx, req.GetWorkspaceId())
			if err != nil {
				return nil, err
			}
			if setup != nil {
				kind.Setup = &foundryv1.ConnectorKind_Slack{Slack: setup}
			}
		}
		resp.Kinds = append(resp.Kinds, kind)
	}
	return resp, nil
}

func (s *Service) TestConnector(ctx context.Context, req *foundryv1.TestConnectorRequest) (*foundryv1.TestConnectorResponse, error) {
	catalog, _, err := s.connectors(req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	kind, src, _, err := sourceFromProto(catalog, req.GetConfig())
	if err != nil {
		return nil, err
	}
	if err := exclusionAllowed(kind, req.GetConfig()); err != nil {
		return nil, err
	}
	// Through Helix's Slack app, the workspace's install is tested.
	if req.GetConfig().GetSlack().GetHelixApp() != nil {
		install, app, err := s.slackAppInstall(ctx, req.GetWorkspaceId())
		if err != nil {
			return nil, err
		}
		settings := connector.SlackSettings{HistoryDays: int(req.GetConfig().GetSlack().GetHistoryDays()), Credential: connector.SlackCredentialApp,
			TeamID: install.TeamID}
		src.Settings, _ = json.Marshal(settings) // plain fields
		src.SlackApp = app
	}
	settings, discovery, err := s.testSource(ctx, req.GetWorkspaceId(), kind, src)
	if err != nil {
		return nil, err
	}
	cfg, err := configToProto(kind.Name(), settings)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read connector settings: %v", err)
	}
	// A test only shows what is left out: a save checks the names.
	excluded := sortedNames(req.GetConfig().GetExcludedTables().GetTables())
	withExcluded(cfg, excluded)
	out := discoveryToProto(discovery, s.maxRowsPerTable())
	markExcluded(out, excluded)
	return &foundryv1.TestConnectorResponse{Discovery: out, Config: cfg}, nil
}

// CreateConnector tests the credential, seals it under the connector's id and
// stores it. An event source has no credential, and an empty one is sealed
// in its place; its workspace's lock keeps its name unique among the
// workspace's live event sources, and their count within the cap
// (createEventSource). sync_every_seconds is stored with the connector, so
// one created manual only is never due: nothing reads its source until
// someone syncs it.
func (s *Service) CreateConnector(ctx context.Context, req *foundryv1.CreateConnectorRequest) (*foundryv1.ConnectorResponse, error) {
	catalog, keyring, err := s.connectors(req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	name, err := connectorName(req.GetName())
	if err != nil {
		return nil, err
	}
	kind, src, _, err := sourceFromProto(catalog, req.GetConfig())
	if err != nil {
		return nil, err
	}
	if err := exclusionAllowed(kind, req.GetConfig()); err != nil {
		return nil, err
	}
	app := req.GetConfig().GetSlack().GetHelixApp()
	_, pushed := kind.(connector.Pushed)
	var schedule *foundrymodel.ConnectorScheduleUpdate
	if req.SyncEverySeconds != nil {
		if pushed || app != nil {
			return nil, status.Error(codes.InvalidArgument, "this connection syncs as its source sends data: it has no sync interval to set")
		}
		if schedule, err = s.scheduleUpdate(ctx, req.GetWorkspaceId(), req.GetSyncEverySeconds()); err != nil {
			return nil, err
		}
	}
	if app != nil {
		return s.createSlackAppConnector(ctx, catalog, req.GetWorkspaceId(), name, int(req.GetConfig().GetSlack().GetHistoryDays()),
			int(app.GetNoticeVersion()))
	}
	settings, discovery, err := s.testSource(ctx, req.GetWorkspaceId(), kind, src)
	if err != nil {
		return nil, err
	}
	excluded, err := excludedTables(kind, req.GetConfig(), discovery, nil)
	if err != nil {
		return nil, err
	}
	c := &foundrymodel.Connector{
		ID: id.New(), WorkspaceID: req.GetWorkspaceId(), Kind: kind.Name(), Name: name,
		Config: settings, SecretHint: kind.Hint(src.Secret), ExcludedTables: excluded,
	}
	if schedule != nil {
		c.SyncEverySeconds = schedule.SyncEverySeconds
	}
	// A new connector syncs at the scheduler's next tick, then on its
	// interval, unless it is manual only; a pushed one (an event source, a
	// SharePoint Server connection) once its first pieces or documents
	// arrive.
	switch manual := c.SyncEverySeconds != nil && *c.SyncEverySeconds == 0; {
	case pushed:
		c.Pushed = true
	case !manual:
		now := time.Now()
		c.NextSyncAt = &now
	}
	if userID := actor(ctx).UserID; userID != "" {
		c.CreatedByUserID = &userID
	}
	c.SecretCiphertext, c.SecretKeyID, err = keyring.Seal([]byte(src.Secret), connector.SecretContext(c.ID))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "seal connector credential: %v", err)
	}
	if foundrymodel.TakesPieces(c.Kind) {
		err = s.createEventSource(ctx, c)
	} else if err = s.deps.DB.CreateConnector(ctx, c); err != nil {
		err = status.Errorf(codes.Internal, "create connector: %v", err)
	}
	if err != nil {
		return nil, err
	}
	stored, err := s.deps.DB.GetConnector(ctx, c.WorkspaceID, c.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read created connector: %v", err)
	}
	return s.connectorResponse(ctx, stored, &discovery)
}

// ListConnectors lists the workspace's connectors. needs_sign_in lists only
// those whose account needs signing in again, without their schedules,
// tables or syncs: the site's banner reads it on every page.
func (s *Service) ListConnectors(ctx context.Context, req *foundryv1.ListConnectorsRequest) (*foundryv1.ListConnectorsResponse, error) {
	if req.GetWorkspaceId() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	list, err := s.deps.DB.ListConnectors(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list connectors: %v", err)
	}
	// A grantee (a partner app's install, access.Sources) lists only the API sources it may send to.
	if g, ok := access.GranteeFrom(ctx); ok {
		sources, err := s.sendableSources(ctx, g)
		if err != nil {
			return nil, err
		}
		list = slices.DeleteFunc(list, func(c *foundrymodel.Connector) bool { return !sources[c.ID] })
	}
	resp := &foundryv1.ListConnectorsResponse{}
	for _, c := range list {
		if req.GetNeedsSignIn() {
			if c.Account != nil && c.Account.Broken != nil {
				pc, err := s.connectorBase(ctx, c)
				if err != nil {
					return nil, err
				}
				resp.Connectors = append(resp.Connectors, pc)
			}
			continue
		}
		pc, err := s.connectorToProto(ctx, c)
		if err != nil {
			return nil, err
		}
		resp.Connectors = append(resp.Connectors, pc)
	}
	return resp, nil
}

func (s *Service) GetConnector(ctx context.Context, req *foundryv1.GetConnectorRequest) (*foundryv1.ConnectorResponse, error) {
	c, err := s.loadConnector(ctx, req.GetWorkspaceId(), req.GetId())
	if err != nil {
		return nil, err
	}
	return s.connectorResponse(ctx, c, nil)
}

// UpdateConnector renames a connector or replaces its settings. New settings
// are tested before saving; a blank credential keeps the stored one. Settings
// that point elsewhere queue a sync, which replaces the old source's tables,
// and so do tables left out or synced again (excludedTables): the sync drops
// a left-out table's rows first.
// An event source takes a path of its own (updateEventSource).
//
// A signed-in connector takes no credential: it is signed in again instead.
// Its settings are tested with a token its broker vends, and it still seals
// nothing, so the token is never stored. Only the member whose access it
// reads with widens what it reads (ACCOUNT_OWNER_ONLY, widening); others
// may narrow it.
func (s *Service) UpdateConnector(ctx context.Context, req *foundryv1.UpdateConnectorRequest) (*foundryv1.ConnectorResponse, error) {
	catalog, keyring, err := s.connectors(req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	current, err := s.loadConnector(ctx, req.GetWorkspaceId(), req.GetId())
	if err != nil {
		return nil, err
	}
	// An API source and Slack through Helix's app update apart: refuse a
	// left-out table they would drop silently.
	if len(req.GetConfig().GetExcludedTables().GetTables()) > 0 {
		kind, _, _, err := sourceFromProto(catalog, req.GetConfig())
		if err != nil {
			return nil, err
		}
		if err := exclusionAllowed(kind, req.GetConfig()); err != nil {
			return nil, err
		}
	}
	if foundrymodel.TakesPieces(current.Kind) {
		return s.updateEventSource(ctx, catalog, current, req)
	}
	// A Slack connection that reads, or is to read, through Helix's Slack
	// app switches as updateSlackConnector says.
	if current.Kind == foundrymodel.ConnectorKindSlack && req.GetConfig() != nil {
		was, err := slackSettingsOf(current.Config)
		if err != nil {
			return nil, err
		}
		if was.Credential == connector.SlackCredentialApp || req.GetConfig().GetSlack().GetHelixApp() != nil {
			return s.updateSlackConnector(ctx, catalog, keyring, current, req)
		}
	}
	var update foundrymodel.ConnectorUpdate
	if req.Name != nil {
		name, err := connectorName(req.GetName())
		if err != nil {
			return nil, err
		}
		update.Name = &name
	}
	var discovery *connector.Discovery
	settingsChanged := false
	if req.GetConfig() != nil {
		config, err := keepNotionPages(current, req.GetConfig())
		if err != nil {
			return nil, err
		}
		kind, src, secretless, err := sourceFromProto(catalog, config)
		if err != nil {
			return nil, err
		}
		if kind.Name() != current.Kind {
			return nil, status.Error(codes.InvalidArgument, "a connector's kind cannot change; create a new connector")
		}
		kept := false
		switch {
		case current.Account != nil:
			if err := s.signedInSettings(ctx, kind, current, src); err != nil {
				return nil, err
			}
			signed, err := s.credentials().Source(ctx, current)
			if err != nil {
				return nil, accountError(current, kind, err)
			}
			src.Secret, src.SignIn = signed.Secret, true
		// A blank credential keeps the stored one, unless the access needs
		// none: then the old one is sealed over with nothing.
		case !secretless && src.Secret == "":
			kept = true
			secret, err := keyring.Open(current.SecretCiphertext, current.SecretKeyID, connector.SecretContext(current.ID))
			if err != nil {
				return nil, status.Errorf(codes.Internal, "open connector %s credential: %v", current.ID, err)
			}
			src.Secret = string(secret)
		}
		// Settings that send the credential to another server move it: the
		// stored credential never goes there, so moving needs it entered again.
		moved := false
		if targeted, ok := kind.(connector.Targeted); ok {
			prepared, err := kind.Prepare(src)
			if err != nil {
				return nil, connectorError(ctx, err)
			}
			// A rolling snapshot retains old rows; don't combine them with
			// rows read under a different report definition or origin.
			if kind.Name() == "rest" && connector.RESTWindowChanged(current.Config, prepared) {
				return nil, status.Error(codes.InvalidArgument,
					"a REST definition with a window can change only its request_limit, its allow_empty and the window's days; create a new REST connection for anything else")
			}
			was, errWas := targeted.Target(current.Config)
			now, errNow := targeted.Target(prepared)
			moved = errWas != nil || errNow != nil || was != now
		}
		// Microsoft Ads retains rows beyond Reporting's history window. They
		// must never carry over from a different advertiser account.
		if moved && kind.Name() == "microsoft_ads" {
			return nil, status.Error(codes.InvalidArgument, "create a new connection to change the Microsoft Ads account")
		}
		if kept && moved {
			return nil, status.Error(codes.InvalidArgument, "these settings connect to a different server; enter the credential again")
		}
		settings, d, err := s.testSource(ctx, req.GetWorkspaceId(), kind, src)
		if err != nil {
			return nil, err
		}
		if kind.Name() == "ebay" && connector.EbaySellerChanged(current.Config, settings) {
			return nil, status.Error(codes.InvalidArgument,
				"this refresh token reads another eBay seller; create a new connection for that seller")
		}
		discovery = &d
		excluded, err := excludedTables(kind, config, d, current.ExcludedTables)
		if err != nil {
			return nil, err
		}
		if err := s.syncsAgain(ctx, kind, current, excluded); err != nil {
			return nil, err
		}
		update.ExcludedTables = &excluded
		if settingsChanged = !sameJSON(current.Config, settings) || !slices.Equal(current.ExcludedTables, excluded); settingsChanged {
			if _, err := s.deps.DB.GetActiveConnectorSync(ctx, req.GetWorkspaceId(), current.ID); err == nil {
				return nil, status.Error(codes.FailedPrecondition, "a sync of this connector is queued or running; change its settings once the sync ends")
			} else if !errors.Is(err, foundrystore.ErrNotFound) {
				return nil, status.Errorf(codes.Internal, "read active sync: %v", err)
			}
			if err := s.releaseOld(ctx, kind, keyring, current, src.Secret, moved); err != nil {
				return nil, err
			}
		}
		// A vended token is never stored, nor hinted at.
		secret, hint := src.Secret, kind.Hint(src.Secret)
		if src.SignIn {
			secret, hint = "", ""
		}
		update.Config, update.SecretHint = settings, hint
		update.SecretCiphertext, update.SecretKeyID, err = keyring.Seal([]byte(secret), connector.SecretContext(current.ID))
		if err != nil {
			return nil, status.Errorf(codes.Internal, "seal connector credential: %v", err)
		}
	}
	if req.SyncEverySeconds != nil {
		schedule, err := s.scheduleUpdate(ctx, req.GetWorkspaceId(), req.GetSyncEverySeconds())
		if err != nil {
			return nil, err
		}
		update.Schedule = schedule
	} else if update.Config != nil {
		// Saving settings clears a pause. Changed settings queue a sync, which
		// schedules the next; a new credential alone keeps the schedule, and
		// resumes a paused connector at once.
		update.Schedule = &foundrymodel.ConnectorScheduleUpdate{SyncEverySeconds: current.SyncEverySeconds}
		manualOnly := current.SyncEverySeconds != nil && *current.SyncEverySeconds == 0
		switch {
		case settingsChanged || manualOnly:
		case current.NextSyncAt != nil:
			update.Schedule.NextSyncAt = current.NextSyncAt
		default:
			now := time.Now()
			update.Schedule.NextSyncAt = &now
		}
	}
	if update.Name == nil && update.Config == nil && update.Schedule == nil {
		return nil, status.Error(codes.InvalidArgument, "set a name, config or sync_every_seconds to update")
	}
	if err := s.deps.DB.UpdateConnector(ctx, req.GetWorkspaceId(), req.GetId(), update); err != nil {
		if errors.Is(err, foundrystore.ErrNotFound) {
			return nil, status.Error(codes.NotFound, "connector not found")
		}
		return nil, status.Errorf(codes.Internal, "update connector: %v", err)
	}
	stored, err := s.loadConnector(ctx, req.GetWorkspaceId(), req.GetId())
	if err != nil {
		return nil, err
	}
	// AlreadyExists is a sync queued since the check above. It may read only a
	// window, so the full read is asked for as a follow-up, which that sync or
	// one behind it answers. A source that takes pieces has no windowed syncs.
	if settingsChanged {
		_, err := s.queueConnectorSync(ctx, stored, foundrymodel.ConnectorSyncSettings, foundrymodel.ConnectorSyncFull)
		if status.Code(err) == codes.AlreadyExists {
			err = nil
			if !foundrymodel.TakesPieces(stored.Kind) {
				sync := &foundrymodel.ConnectorSync{ID: id.New(), ConnectorID: stored.ID, WorkspaceID: stored.WorkspaceID,
					Origin: foundrymodel.ConnectorSyncSettings, Mode: foundrymodel.ConnectorSyncFull}
				if userID := actor(ctx).UserID; userID != "" {
					sync.RequestedByUserID = &userID
				}
				if _, followErr := s.deps.DB.EnqueueConnectorFollowUp(ctx, sync); followErr != nil {
					err = status.Errorf(codes.Internal, "queue connector sync: %v", followErr)
				}
			}
		}
		if err != nil {
			return nil, err
		}
	}
	return s.connectorResponse(ctx, stored, discovery)
}

// keepNotionPages is config with a Notion connection's stored pages choice
// in it when config leaves it unset, so an update from a client that
// doesn't know the choice never widens a connection to every shared page.
// Its tables are config's own, as every kind's are: an update sends the
// whole choice.
func keepNotionPages(current *foundrymodel.Connector, config *foundryv1.ConnectorConfig) (*foundryv1.ConnectorConfig, error) {
	notion := config.GetNotion()
	if notion == nil || notion.Pages != nil || current.Kind != "notion" {
		return config, nil
	}
	stored, err := configToProto(current.Kind, current.Config)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read connector %s settings: %v", current.ID, err)
	}
	config = proto.Clone(config).(*foundryv1.ConnectorConfig)
	config.GetNotion().Pages = stored.GetNotion().Pages
	return config, nil
}

// signedInSettings refuses what a signed-in connector's new settings may not
// do: carry a credential, or, for anyone but the member whose access it
// reads with, widen what it reads (widening). That access may reach what
// other companies let the member see, such as repositories they installed
// Helix Foundry's GitHub App on, so another owner or admin narrows it only.
func (s *Service) signedInSettings(ctx context.Context, kind connector.Kind, current *foundrymodel.Connector, src connector.Source) error {
	if src.Secret != "" {
		return status.Errorf(codes.FailedPrecondition, "%s signs in with %s: sign it in again instead of entering a key",
			current.Name, kind.DisplayName())
	}
	settings, err := kind.Prepare(connector.Source{Settings: src.Settings, SignIn: true})
	if err != nil {
		return connectorError(ctx, err)
	}
	if widens := widening(kind.Name(), current.Config, settings); widens != "" && actor(ctx).UserID != current.Account.UserID {
		msg := fmt.Sprintf("Only %s can %s: %s reads with their %s access", s.connectedBy(ctx, current.Account), widens, current.Name,
			kind.DisplayName())
		if kind.Name() == "github" || kind.Name() == "google" || kind.Name() == "notion" {
			msg += ". You can narrow them"
		}
		return foundryPrecondition(current.WorkspaceID, "ACCOUNT_OWNER_ONLY", msg)
	}
	return nil
}

// widening says, in a refusal's words, how settings would let a signed-in
// connector of kind read more than current does; "" when they don't:
//   - GitHub: a repository current doesn't name, or none named (every one
//     it can reach) where current names some;
//   - PostHog: another project of what the member can see (signed in, it
//     reads one region only);
//   - Google Workspace: a Drive folder current doesn't name, or none named
//     (every file) where current names some;
//   - Notion: a table current doesn't choose, none chosen (every table)
//     where current chooses some, or every shared page where current reads
//     the chosen databases' rows alone.
//
// Every other kind reads all its account can, whatever its settings.
func widening(kind string, current, settings json.RawMessage) string {
	switch kind {
	case "github":
		const widens = "add repositories, or read every one"
		var was, now connector.GitHubSettings
		if json.Unmarshal(current, &was) != nil || json.Unmarshal(settings, &now) != nil {
			return widens
		}
		switch {
		case len(now.Repos) == 0 && len(was.Repos) > 0:
			return widens
		case len(now.Repos) == 0, len(was.Repos) == 0:
			return ""
		}
		for _, repo := range now.Repos {
			if !slices.ContainsFunc(was.Repos, func(w string) bool { return strings.EqualFold(w, repo) }) {
				return widens
			}
		}
	case "google":
		const widens = "add Drive folders, or read every one"
		var was, now connector.GoogleSettings
		if json.Unmarshal(current, &was) != nil || json.Unmarshal(settings, &now) != nil {
			return widens
		}
		switch {
		case now.Folders == nil && was.Folders != nil:
			return widens
		case now.Folders == nil, was.Folders == nil:
			return ""
		}
		for _, id := range now.Folders.IDs {
			if !slices.Contains(was.Folders.IDs, id) {
				return widens
			}
		}
	case "notion":
		const widens = "add tables, sync every table or read every shared page"
		var was, now connector.NotionSettings
		if json.Unmarshal(current, &was) != nil || json.Unmarshal(settings, &now) != nil {
			return widens
		}
		switch {
		case was.Pages == connector.NotionDatabaseRows && now.Pages != connector.NotionDatabaseRows:
			return widens
		case len(now.Tables) == 0 && len(was.Tables) > 0:
			return widens
		case len(now.Tables) == 0, len(was.Tables) == 0:
			return ""
		}
		for _, table := range now.Tables {
			if !slices.Contains(was.Tables, table) {
				return widens
			}
		}
	case "posthog":
		const widens = "change the PostHog project it reads"
		var was, now connector.PostHogSettings
		if json.Unmarshal(current, &was) != nil || json.Unmarshal(settings, &now) != nil || was.ProjectID != now.ProjectID {
			return widens
		}
	}
	return ""
}

// sameJSON compares stored settings by value, since MySQL rewrites JSON on the way in.
func sameJSON(a, b json.RawMessage) bool {
	var av, bv any
	if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

func (s *Service) DeleteConnector(ctx context.Context, req *foundryv1.DeleteConnectorRequest) (*emptypb.Empty, error) {
	if req.GetWorkspaceId() == "" || req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id and id are required")
	}
	// Deleting the connector deletes its tables and documents, which a sync
	// still live would be writing. One that starts after this check writes
	// none past the delete: each write of a table or document locks the
	// connector's row and refuses a deleted connector.
	if _, err := s.deps.DB.GetActiveConnectorSync(ctx, req.GetWorkspaceId(), req.GetId()); err == nil {
		return nil, status.Error(codes.FailedPrecondition, "a sync of this connector is queued or running; delete it once the sync ends")
	} else if !errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Errorf(codes.Internal, "read active sync: %v", err)
	}
	err := s.deps.DB.DeleteConnector(ctx, req.GetWorkspaceId(), req.GetId())
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "connector not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "delete connector: %v", err)
	}
	return &emptypb.Empty{}, nil
}

// releaseOld gives back what the connector holds under its stored settings,
// such as a replication slot, before new settings replace them. Saving forgets
// the change cursor, so no later sync would release it, and a PostgreSQL slot
// can only be dropped from the database that made it. The update's credential
// is tried first, unless the update moved to another server (the old one may
// not be the customer's), then the stored one. A source neither can reach is
// likely gone and doesn't block the change; one that refuses the drop does.
func (s *Service) releaseOld(ctx context.Context, kind connector.Kind, keyring *secretbox.Keyring, current *foundrymodel.Connector, secret string, moved bool) error {
	releaser, ok := kind.(connector.Releaser)
	if !ok {
		return nil
	}
	var secrets []string
	if !moved {
		secrets = append(secrets, secret)
	}
	if stored, err := keyring.Open(current.SecretCiphertext, current.SecretKeyID, connector.SecretContext(current.ID)); err == nil {
		secrets = append(secrets, string(stored))
	}
	secrets = slices.Compact(secrets)
	var err error
	for _, secret := range secrets {
		src := connector.Source{Settings: current.Config, Secret: secret, WorkspaceID: current.WorkspaceID, ConnectorID: current.ID}
		if err = releaser.Release(ctx, src, current.ChangeCursor); err == nil {
			return nil
		}
		var refused *connector.RefusedError
		var invalid *connector.InvalidError
		if !errors.As(err, &refused) && !errors.As(err, &invalid) {
			return status.Errorf(codes.FailedPrecondition, "the old settings' replication slot could not be dropped: %v; drop it on that database, then save again", err)
		}
	}
	log.From(ctx).Warn("release under old settings failed; saving the new ones", "connector", current.ID, "err", err)
	return nil
}

// connectorsConfig is foundry.connectors; empty without a configuration.
func (s *Service) connectorsConfig() config.ConnectorsConfig {
	if s.deps.Cfg == nil {
		return config.ConnectorsConfig{}
	}
	return s.deps.Cfg.Foundry.Connectors
}

// maxRowsPerTable is foundry.sync.max_rows_per_table, the most rows one
// table may hold; 0 without a configuration.
func (s *Service) maxRowsPerTable() int64 {
	if s.deps.Cfg == nil {
		return 0
	}
	return s.deps.Cfg.Foundry.Sync.MaxRowsPerTable
}

func (s *Service) connectors(workspaceID string) (*connector.Catalog, *secretbox.Keyring, error) {
	if workspaceID == "" {
		return nil, nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	if s.deps.ConnectorCatalog == nil || s.deps.ConnectorKeys == nil {
		return nil, nil, status.Error(codes.Unavailable, "foundry connectors are not configured")
	}
	return s.deps.ConnectorCatalog, s.deps.ConnectorKeys, nil
}

func (s *Service) loadConnector(ctx context.Context, workspaceID, connectorID string) (*foundrymodel.Connector, error) {
	if workspaceID == "" || connectorID == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id and id are required")
	}
	c, err := s.deps.DB.GetConnector(ctx, workspaceID, connectorID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "connector not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get connector: %v", err)
	}
	return c, nil
}

// testSource gates kinds by plan, checks the settings and proves the credential.
// It returns the settings to store, which discovery may have completed. A
// signed-in connector's token the provider rejects asks for signing in again
// (ACCOUNT_NEEDS_SIGN_IN). A person waits on it, so the provider's rate
// limits are waited out only briefly (connector.Interactive): a longer one
// is refused saying when to try again.
func (s *Service) testSource(ctx context.Context, workspaceID string, kind connector.Kind, src connector.Source) (
	json.RawMessage, connector.Discovery, error) {
	ctx = connector.Interactive(ctx)
	if err := s.requireKind(ctx, workspaceID, kind); err != nil {
		return nil, connector.Discovery{}, err
	}
	settings, err := kind.Prepare(src)
	if err != nil {
		return nil, connector.Discovery{}, connectorError(ctx, err)
	}
	if err := s.requireLogCapture(ctx, workspaceID, settings); err != nil {
		return nil, connector.Discovery{}, err
	}
	discovery, err := kind.Discover(ctx, connector.Source{Settings: settings, Secret: src.Secret, WorkspaceID: workspaceID, SignIn: src.SignIn,
		SlackApp: src.SlackApp})
	var rejected *connector.AuthError
	if src.SignIn && errors.As(err, &rejected) {
		log.From(ctx).Info("a signed-in connector's token was rejected", "err", err)
		return nil, connector.Discovery{}, foundryPrecondition(workspaceID, "ACCOUNT_NEEDS_SIGN_IN",
			fmt.Sprintf("%s rejected the access this connector signed in with: sign it in again", kind.DisplayName()))
	}
	if err != nil {
		return nil, connector.Discovery{}, connectorError(ctx, err)
	}
	if discovery.Settings != nil {
		settings = discovery.Settings
	}
	return settings, discovery, nil
}

// connectorError shows the customer the connector's own message; the driver
// error behind a refusal goes to the log only.
func connectorError(ctx context.Context, err error) error {
	var invalidErr *connector.InvalidError
	var refusedErr *connector.RefusedError
	switch {
	case errors.As(err, &invalidErr):
		return status.Error(codes.InvalidArgument, invalidErr.Message)
	case errors.As(err, &refusedErr):
		log.From(ctx).Info("connector refused", "err", err)
		return status.Error(codes.FailedPrecondition, refusedErr.Message)
	}
	return status.Errorf(codes.Internal, "test connector: %v", err)
}

func connectorName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || len(name) > maxConnectorNameLength {
		return "", status.Errorf(codes.InvalidArgument, "name must be 1 to %d characters", maxConnectorNameLength)
	}
	return name, nil
}

// sourceFromProto splits a config into the kind its settings read with
// (Catalog.KindFor), its stored settings and the credential. API keys are
// trimmed; a database password is kept byte for byte. secretless is access
// that needs no credential: an S3 role, an event source, whose fields are
// its sends' and never a request's, or a Slack connection through Helix's
// Slack app, whose install the caller opens.
func sourceFromProto(catalog *connector.Catalog, cfg *foundryv1.ConnectorConfig) (_ connector.Kind, _ connector.Source, secretless bool, _ error) {
	var (
		name     string
		settings any
		secret   string
	)
	switch k := cfg.GetKind().(type) {
	case *foundryv1.ConnectorConfig_Mollie:
		name, settings, secret = "mollie", struct{}{}, strings.TrimSpace(k.Mollie.GetApiKey())
	case *foundryv1.ConnectorConfig_Stripe:
		name, settings, secret = "stripe", connector.StripeSettings{}, strings.TrimSpace(k.Stripe.GetApiKey())
	case *foundryv1.ConnectorConfig_Workos:
		name, settings, secret = "workos", struct{}{}, strings.TrimSpace(k.Workos.GetApiKey())
	case *foundryv1.ConnectorConfig_Posthog:
		p := k.Posthog
		name, secret = "posthog", strings.TrimSpace(p.GetApiKey())
		ph := connector.PostHogSettings{Region: p.GetRegion(), Host: p.GetHost(), ProjectID: p.GetProjectId(), EventDays: int(p.GetEventDays()),
			Mode: p.GetMode()}
		if b := p.GetExportBucket(); b != nil {
			ph.ExportBucket = &connector.S3Settings{Bucket: b.GetBucket(), Prefix: b.GetPrefix(), Region: b.GetRegion()}
			if role := b.GetRole(); role != nil {
				ph.ExportBucket.Role = &connector.S3Role{ARN: role.GetRoleArn()}
			}
		}
		settings = ph
	case *foundryv1.ConnectorConfig_Github:
		g := k.Github
		name, secret = "github", strings.TrimSpace(g.GetToken())
		settings = connector.GitHubSettings{Repos: g.GetRepos(), ReviewDays: int(g.GetReviewDays())}
	case *foundryv1.ConnectorConfig_Linear:
		name, settings, secret = "linear", struct{}{}, strings.TrimSpace(k.Linear.GetApiKey())
	case *foundryv1.ConnectorConfig_Calcom:
		name, settings, secret = "calcom", struct{}{}, strings.TrimSpace(k.Calcom.GetApiKey())
	case *foundryv1.ConnectorConfig_Granola:
		g := k.Granola
		name, settings, secret = "granola", connector.GranolaSettings{Transcripts: g.GetTranscripts()}, strings.TrimSpace(g.GetApiKey())
	case *foundryv1.ConnectorConfig_Slack:
		sl := k.Slack
		slack := connector.SlackSettings{HistoryDays: int(sl.GetHistoryDays())}
		if sl.GetHelixApp() != nil {
			slack.Credential, secretless = connector.SlackCredentialApp, true
		}
		name, settings, secret = foundrymodel.ConnectorKindSlack, slack, strings.TrimSpace(sl.GetBotToken())
	case *foundryv1.ConnectorConfig_Notion:
		n := k.Notion
		notion := connector.NotionSettings{Tables: n.GetTables()}
		if n.GetPages() == foundryv1.NotionPages_NOTION_PAGES_DATABASE_ROWS {
			notion.Pages = connector.NotionDatabaseRows
		}
		name, settings, secret = "notion", notion, strings.TrimSpace(n.GetToken())
	case *foundryv1.ConnectorConfig_Google:
		g := k.Google
		name, secret = "google", strings.TrimSpace(g.GetServiceAccountKey())
		google := connector.GoogleSettings{Subject: g.GetSubject(), EventDays: int(g.GetEventDays())}
		// Unset reads every file; set, even empty, is a scope, which Prepare checks.
		if folders := g.GetDriveFolders(); folders != nil {
			google.Folders = &connector.GoogleFolders{IDs: folders.GetFolderIds()}
		}
		settings = google
	case *foundryv1.ConnectorConfig_Databuddy:
		d := k.Databuddy
		name, secret = "databuddy", strings.TrimSpace(d.GetApiKey())
		settings = connector.DatabuddySettings{WebsiteIDs: d.GetWebsiteIds(), HistoryDays: int(d.GetHistoryDays())}
	case *foundryv1.ConnectorConfig_Attio:
		name, settings, secret = "attio", struct{}{}, strings.TrimSpace(k.Attio.GetApiKey())
	case *foundryv1.ConnectorConfig_Hubspot:
		name, settings, secret = "hubspot", struct{}{}, strings.TrimSpace(k.Hubspot.GetApiKey())
	case *foundryv1.ConnectorConfig_Postgres:
		name, settings, secret = "postgres", databaseSettings(k.Postgres), k.Postgres.GetPassword()
	case *foundryv1.ConnectorConfig_Mysql:
		name, settings, secret = "mysql", databaseSettings(k.Mysql), k.Mysql.GetPassword()
	case *foundryv1.ConnectorConfig_Sqlserver:
		name, settings, secret = "sqlserver", databaseSettings(k.Sqlserver), k.Sqlserver.GetPassword()
	case *foundryv1.ConnectorConfig_Snowflake:
		sf := k.Snowflake
		name, secret = "snowflake", strings.TrimSpace(sf.GetPrivateKey())
		settings = connector.SnowflakeSettings{Account: sf.GetAccount(), User: sf.GetUser(), Role: sf.GetRole(), Warehouse: sf.GetWarehouse(),
			Database: sf.GetDatabase(), Schemas: sf.GetSchemas(), Tables: sf.GetTables(), CursorColumns: sf.GetCursorColumns()}
	case *foundryv1.ConnectorConfig_Oracle:
		o := k.Oracle
		name, secret = "oracle", o.GetPassword()
		settings = connector.OracleSettings{Host: o.GetHost(), Port: int(o.GetPort()), ServiceName: o.GetServiceName(), User: o.GetUser(),
			Schemas: o.GetSchemas(), Tables: o.GetTables(), DisableTLS: o.GetDisableTls(), CA: o.GetCa(), ServerCertDN: o.GetServerCertDn(),
			CursorColumns: o.GetCursorColumns()}
	case *foundryv1.ConnectorConfig_SapHana:
		h := k.SapHana
		name, secret = "sap_hana", h.GetPassword()
		settings = connector.SAPHanaSettings{Host: h.GetHost(), Port: int(h.GetPort()), User: h.GetUser(), Schemas: h.GetSchemas(),
			Tables: h.GetTables(), DisableTLS: h.GetDisableTls(), CA: h.GetCa(), CursorColumns: h.GetCursorColumns()}
	case *foundryv1.ConnectorConfig_Bigquery:
		bq := k.Bigquery
		name, secret = "bigquery", strings.TrimSpace(bq.GetServiceAccountKey())
		settings = connector.BigQuerySettings{Project: bq.GetProject(), Datasets: bq.GetDatasets(), Tables: bq.GetTables(),
			CursorColumns: bq.GetCursorColumns()}
	case *foundryv1.ConnectorConfig_Clickhouse:
		ch := k.Clickhouse
		keys := map[string][]string{}
		for table, key := range ch.GetKeyColumns() {
			keys[table] = key.GetColumns()
		}
		// A password is kept byte for byte, as a database's.
		name, secret = "clickhouse", ch.GetPassword()
		settings = connector.ClickHouseSettings{Host: ch.GetHost(), Port: int(ch.GetPort()), User: ch.GetUser(), Databases: ch.GetDatabases(),
			Tables: ch.GetTables(), DisableTLS: ch.GetDisableTls(), CA: ch.GetCa(), CursorColumns: ch.GetCursorColumns(), KeyColumns: keys}
	case *foundryv1.ConnectorConfig_Mongodb:
		m := k.Mongodb
		uri, password, err := connector.MongoDBPassword(m.GetConnectionString())
		if err != nil {
			return nil, connector.Source{}, false, connectorError(context.Background(), err)
		}
		// A password is kept byte for byte, as a database's.
		name, secret = "mongodb", m.GetPassword()
		if secret == "" {
			secret = password
		}
		settings = connector.MongoDBSettings{URI: uri, Databases: m.GetDatabases(), Tables: m.GetTables(), CursorFields: m.GetCursorFields(),
			SampleSize: int(m.GetSampleSize()), CA: m.GetCa()}
	case *foundryv1.ConnectorConfig_S3:
		c := k.S3
		s3 := connector.S3Settings{Bucket: c.GetBucket(), Prefix: c.GetPrefix(), Region: c.GetRegion(), Tables: c.GetTables()}
		switch auth := c.GetAuth().(type) {
		case *foundryv1.S3ConnectorConfig_Role:
			s3.Role, secretless = &connector.S3Role{ARN: auth.Role.GetRoleArn()}, true
		case *foundryv1.S3ConnectorConfig_Keys:
			s3.Keys = &connector.S3Keys{AccessKeyID: auth.Keys.GetAccessKeyId(), Endpoint: auth.Keys.GetEndpoint()}
			secret = strings.TrimSpace(auth.Keys.GetSecretAccessKey())
		}
		name, settings = "s3", s3
	case *foundryv1.ConnectorConfig_Events:
		// Each field only when the request carries it: an update that leaves one out keeps it.
		e := k.Events
		// events-only: an API source's config; a Clay source's is the case below.
		name, settings, secretless = foundrymodel.ConnectorKindEvents, connector.EventsSettings{Description: e.Description, TextField: e.TextField}, true
	case *foundryv1.ConnectorConfig_Clay:
		// As an API source's, with the Clay column its rows' ids come from.
		c := k.Clay
		name, secretless = foundrymodel.ConnectorKindClay, true
		settings = connector.EventsSettings{Description: c.Description, TextField: c.TextField, KeyColumn: c.KeyColumn}
	case *foundryv1.ConnectorConfig_Salesforce:
		sf := k.Salesforce
		name, secret = "salesforce", strings.TrimSpace(sf.GetConsumerSecret())
		settings = connector.SalesforceSettings{MyDomain: sf.GetMyDomain(), ConsumerKey: sf.GetConsumerKey()}
	case *foundryv1.ConnectorConfig_Atlassian:
		a := k.Atlassian
		s := connector.AtlassianSettings{Site: a.GetSiteUrl(), Email: a.GetEmail()}
		switch {
		case a.GetJira():
			s.Jira = &connector.AtlassianJira{Projects: a.GetProjectKeys()}
		case len(a.GetProjectKeys()) > 0:
			return nil, connector.Source{}, false, status.Error(codes.InvalidArgument, "project keys need Jira on")
		}
		switch {
		case a.GetConfluence():
			s.Confluence = &connector.AtlassianConfluence{Spaces: a.GetSpaceKeys()}
		case len(a.GetSpaceKeys()) > 0:
			return nil, connector.Source{}, false, status.Error(codes.InvalidArgument, "space keys need Confluence on")
		}
		name, settings, secret = "atlassian", s, strings.TrimSpace(a.GetApiToken())
	case *foundryv1.ConnectorConfig_Microsoft365:
		m := k.Microsoft365
		name, secret = "microsoft365", strings.TrimSpace(m.GetClientSecret())
		settings = connector.Microsoft365Settings{TenantID: m.GetTenantId(), ClientID: m.GetClientId(), Sites: m.GetSites(), OneDrive: m.GetOneDrive(),
			Teams: m.GetTeams()}
	case *foundryv1.ConnectorConfig_Redshift:
		r := k.Redshift
		rs := connector.RedshiftSettings{Host: r.GetHost(), Port: int(r.GetPort()), Database: r.GetDatabase(), Schema: r.GetSchema(),
			Tables: r.GetTables(), CursorColumns: r.GetCursorColumns()}
		switch auth := r.GetAuth().(type) {
		case *foundryv1.RedshiftConnectorConfig_Password:
			// Kept byte for byte, as every database password.
			rs.Password, secret = &connector.RedshiftPassword{User: auth.Password.GetUser()}, auth.Password.GetPassword()
		case *foundryv1.RedshiftConnectorConfig_Role:
			rs.Role, secretless = &connector.RedshiftRole{ARN: auth.Role.GetRoleArn()}, true
		}
		name, settings = "redshift", rs
	case *foundryv1.ConnectorConfig_Databricks:
		d := k.Databricks
		db := connector.DatabricksSettings{Host: d.GetWorkspaceUrl(), WarehouseID: d.GetWarehouseId(), Catalogs: d.GetCatalogs(),
			Schemas: d.GetSchemas(), Tables: d.GetTables(), CursorColumns: d.GetCursorColumns()}
		switch auth := d.GetAuth().(type) {
		case *foundryv1.DatabricksConnectorConfig_Oauth:
			db.ClientID, secret = auth.Oauth.GetClientId(), strings.TrimSpace(auth.Oauth.GetClientSecret())
		case *foundryv1.DatabricksConnectorConfig_Token:
			secret = strings.TrimSpace(auth.Token.GetToken())
		default:
			return nil, connector.Source{}, false, status.Error(codes.InvalidArgument, "choose how Helix signs in to Databricks: oauth or token")
		}
		name, settings = "databricks", db
	case *foundryv1.ConnectorConfig_Powerbi:
		p := k.Powerbi
		name, secret = "powerbi", strings.TrimSpace(p.GetClientSecret())
		settings = connector.PowerBISettings{TenantID: p.GetTenantId(), ClientID: p.GetClientId(), Workspaces: p.GetWorkspaces(), Tables: p.GetTables()}
	case *foundryv1.ConnectorConfig_Convex:
		c := k.Convex
		name, secret = "convex", strings.TrimSpace(c.GetApiKey())
		settings = connector.ConvexSettings{URL: c.GetDeploymentUrl(), Tables: c.GetTables()}
	case *foundryv1.ConnectorConfig_Shopify:
		s := k.Shopify
		name, secret = "shopify", strings.TrimSpace(s.GetApiKey())
		settings = connector.ShopifySettings{Shop: s.GetShop(), ClientID: s.GetClientId(), HistoryStart: s.GetHistoryStart(), Sales: s.GetSales()}
	case *foundryv1.ConnectorConfig_Klaviyo:
		c := k.Klaviyo
		name, secret = "klaviyo", strings.TrimSpace(c.GetApiKey())
		settings = connector.KlaviyoSettings{HistoryStart: c.GetHistoryStart(), EventMetricIDs: c.GetEventMetricIds(), SegmentIDs: c.GetSegmentIds(),
			ConversionMetricID: c.GetConversionMetricId(), PredictiveAnalytics: c.GetPredictiveAnalytics()}
	case *foundryv1.ConnectorConfig_MetaAds:
		m := k.MetaAds
		name, secret = "meta_ads", strings.TrimSpace(m.GetApiKey())
		settings = connector.MetaAdsSettings{AdAccountIDs: m.GetAdAccountIds(), HistoryStart: m.GetHistoryStart(), ProductInsights: m.GetProductInsights(),
			ProductMonths: int(m.GetProductMonths()), Breakdowns: m.GetBreakdowns(), CatalogIDs: m.GetCatalogIds(), MonthlyInvoices: m.GetMonthlyInvoices()}
	case *foundryv1.ConnectorConfig_GoogleAds:
		g := k.GoogleAds
		name, secret = "google_ads", strings.TrimSpace(g.GetCredentialsJson())
		settings = connector.GoogleAdsSettings{LoginCustomerID: g.GetLoginCustomerId(), CustomerIDs: g.GetCustomerIds(), HistoryStart: g.GetHistoryStart(),
			RecentDays: int(g.GetRecentDays())}
	case *foundryv1.ConnectorConfig_MicrosoftAds:
		m := k.MicrosoftAds
		name, secret = "microsoft_ads", strings.TrimSpace(m.GetCredentialsJson())
		settings = connector.MicrosoftAdsSettings{ClientID: m.GetClientId(), CustomerID: m.GetCustomerId(),
			AccountID: m.GetAccountId(), HistoryStart: m.GetHistoryStart()}
	case *foundryv1.ConnectorConfig_AmazonSeller:
		a := k.AmazonSeller
		// Both secrets are one credential: both blank keep the stored one, and one alone is refused by Prepare.
		name, secret = "amazon_seller", connector.AmazonSellerSecret(a.GetClientSecret(), a.GetRefreshToken())
		settings = connector.AmazonSellerSettings{Region: a.GetRegion(), MarketplaceIDs: a.GetMarketplaceIds(), ClientID: a.GetClientId(),
			HistoryStart: a.GetHistoryStart(), ExtraTables: a.GetExtraTables(), ReportMonths: int(a.GetReportMonths())}
	case *foundryv1.ConnectorConfig_TripleWhale:
		tw := k.TripleWhale
		name, secret = "triple_whale", strings.TrimSpace(tw.GetApiKey())
		settings = connector.TripleWhaleSettings{ShopID: strings.TrimSpace(tw.GetShopId()), Currency: strings.TrimSpace(tw.GetCurrency()), Timezone: strings.TrimSpace(tw.GetTimezone()), HistoryStart: strings.TrimSpace(tw.GetHistoryStart()), Campaigns: tw.GetCampaigns(), OrderCosts: tw.GetOrderCosts(), AdBids: tw.GetAdBids()}
	case *foundryv1.ConnectorConfig_Paypal:
		p := k.Paypal
		name, secret = "paypal", strings.TrimSpace(p.GetClientSecret())
		settings = connector.PayPalSettings{ClientID: p.GetClientId(), StartDate: p.GetStartDate(), EndDate: p.GetEndDate()}
	case *foundryv1.ConnectorConfig_Sevdesk:
		name, secret = "sevdesk", strings.TrimSpace(k.Sevdesk.GetApiKey())
		settings = connector.SevdeskSettings{Tables: k.Sevdesk.GetTables()}
	case *foundryv1.ConnectorConfig_Dealhub:
		d := k.Dealhub
		name, secret = "dealhub", strings.TrimSpace(d.GetClientSecret())
		settings = connector.DealhubSettings{Host: d.GetHost(), ClientID: d.GetClientId()}
	case *foundryv1.ConnectorConfig_Rest:
		name, secret = "rest", k.Rest.GetCredential()
		definition := []byte(k.Rest.GetDefinitionJson())
		var syntax *json.SyntaxError
		if errors.As(json.Unmarshal(definition, new(json.RawMessage)), &syntax) {
			return nil, connector.Source{}, false, status.Errorf(codes.InvalidArgument,
				"the REST definition is not valid JSON; check line %d", 1+bytes.Count(definition[:min(syntax.Offset, int64(len(definition)))], []byte("\n")))
		}
		settings = json.RawMessage(definition)
	case *foundryv1.ConnectorConfig_Apollo:
		name, settings, secret = "apollo", struct{}{}, strings.TrimSpace(k.Apollo.GetApiKey())
	case *foundryv1.ConnectorConfig_Ebay:
		e := k.Ebay
		// The secrets are one credential: all blank keep the stored one, and a part alone is refused by Prepare.
		name, secret = "ebay", connector.EbaySecret(e.GetClientSecret(), e.GetRefreshToken(), e.GetSigningPrivateKey(), e.GetSigningJwe())
		settings = connector.EbaySettings{ClientID: e.GetClientId(), HistoryStart: e.GetHistoryStart()}
	case *foundryv1.ConnectorConfig_SharepointServer:
		name, settings, secretless = foundrymodel.ConnectorKindSharePointServer,
			connector.SharePointServerSettings{Description: k.SharepointServer.GetDescription()}, true
	default:
		return nil, connector.Source{}, false, status.Error(codes.InvalidArgument, "config is required")
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return nil, connector.Source{}, false, status.Errorf(codes.Internal, "encode connector settings: %v", err)
	}
	kind, err := catalog.KindFor(name, raw)
	if err != nil {
		return nil, connector.Source{}, false, status.Errorf(codes.InvalidArgument, "connector kind %q is not available", name)
	}
	return kind, connector.Source{Settings: raw, Secret: secret}, secretless, nil
}

func databaseSettings(c *foundryv1.DatabaseConnectorConfig) connector.DatabaseSettings {
	d := connector.DatabaseSettings{
		Host: c.GetHost(), Port: int(c.GetPort()), Database: c.GetDatabase(), User: c.GetUser(),
		Schema: c.GetSchema(), Tables: c.GetTables(), DisableTLS: c.GetDisableTls(), CA: c.GetCa(),
		CursorColumns: c.GetCursorColumns(),
	}
	if cdc := c.GetCdc(); cdc != nil {
		d.CDC = &connector.DatabaseCDC{Enabled: cdc.GetEnabled(), Publication: cdc.GetPublication(), ServerID: cdc.GetServerId()}
	}
	return d
}

// configToProto rebuilds a config from stored settings alone, so a response
// can never carry a credential.
func configToProto(kind string, settings json.RawMessage) (*foundryv1.ConnectorConfig, error) {
	switch kind {
	case "mollie":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Mollie{Mollie: &foundryv1.MollieConnectorConfig{}}}, nil
	case "stripe":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Stripe{Stripe: &foundryv1.StripeConnectorConfig{}}}, nil
	case "workos":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Workos{Workos: &foundryv1.WorkOSConnectorConfig{}}}, nil
	case "posthog":
		var p connector.PostHogSettings
		if err := json.Unmarshal(settings, &p); err != nil {
			return nil, err
		}
		out := &foundryv1.PostHogConnectorConfig{Region: p.Region, Host: p.Host, ProjectId: p.ProjectID, EventDays: int32(p.EventDays), Mode: p.Mode}
		if b := p.ExportBucket; b != nil {
			out.ExportBucket = &foundryv1.S3ConnectorConfig{Bucket: b.Bucket, Prefix: b.Prefix, Region: b.Region}
			if b.Role != nil {
				out.ExportBucket.Auth = &foundryv1.S3ConnectorConfig_Role{Role: &foundryv1.S3RoleAuth{RoleArn: b.Role.ARN}}
			}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Posthog{Posthog: out}}, nil
	case "github":
		var g connector.GitHubSettings
		if err := json.Unmarshal(settings, &g); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Github{Github: &foundryv1.GitHubConnectorConfig{
			Repos: g.Repos, ReviewDays: int32(g.ReviewDays),
		}}}, nil
	case "linear":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Linear{Linear: &foundryv1.LinearConnectorConfig{}}}, nil
	case "calcom":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Calcom{Calcom: &foundryv1.CalcomConnectorConfig{}}}, nil
	case "granola":
		var g connector.GranolaSettings
		if err := json.Unmarshal(settings, &g); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Granola{Granola: &foundryv1.GranolaConnectorConfig{
			Transcripts: g.Transcripts,
		}}}, nil
	case "slack":
		var sl connector.SlackSettings
		if err := json.Unmarshal(settings, &sl); err != nil {
			return nil, err
		}
		out := &foundryv1.SlackConnectorConfig{HistoryDays: int32(sl.HistoryDays), Credential: &foundryv1.SlackConnectorConfig_BotToken{}}
		if sl.Credential == connector.SlackCredentialApp {
			out.Credential = &foundryv1.SlackConnectorConfig_HelixApp{HelixApp: &foundryv1.SlackAppCredential{}}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Slack{Slack: out}}, nil
	case "notion":
		var n connector.NotionSettings
		if err := json.Unmarshal(settings, &n); err != nil {
			return nil, err
		}
		pages := foundryv1.NotionPages_NOTION_PAGES_UNSPECIFIED
		if n.Pages == connector.NotionDatabaseRows {
			pages = foundryv1.NotionPages_NOTION_PAGES_DATABASE_ROWS
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Notion{Notion: &foundryv1.NotionConnectorConfig{
			Tables: n.Tables, Pages: &pages,
		}}}, nil
	case "google":
		var g connector.GoogleSettings
		if err := json.Unmarshal(settings, &g); err != nil {
			return nil, err
		}
		out := &foundryv1.GoogleWorkspaceConnectorConfig{Subject: g.Subject, EventDays: int32(g.EventDays)}
		if g.Folders != nil {
			out.DriveFolders = &foundryv1.GoogleDriveFolders{FolderIds: g.Folders.IDs}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Google{Google: out}}, nil
	case "databuddy":
		var d connector.DatabuddySettings
		if err := json.Unmarshal(settings, &d); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Databuddy{Databuddy: &foundryv1.DatabuddyConnectorConfig{
			WebsiteIds: d.WebsiteIDs, HistoryDays: int32(d.HistoryDays),
		}}}, nil
	case "attio":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Attio{Attio: &foundryv1.AttioConnectorConfig{}}}, nil
	case "hubspot":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Hubspot{Hubspot: &foundryv1.HubSpotConnectorConfig{}}}, nil
	case "postgres", "mysql", "sqlserver":
		var d connector.DatabaseSettings
		if err := json.Unmarshal(settings, &d); err != nil {
			return nil, err
		}
		db := &foundryv1.DatabaseConnectorConfig{
			Host: d.Host, Port: int32(d.Port), Database: d.Database, User: d.User, Schema: d.Schema,
			Tables: d.Tables, DisableTls: d.DisableTLS, Ca: d.CA, CursorColumns: d.CursorColumns,
		}
		if d.CDC != nil {
			db.Cdc = &foundryv1.DatabaseCDCConfig{Enabled: d.CDC.Enabled, Publication: d.CDC.Publication, ServerId: d.CDC.ServerID}
		}
		switch kind {
		case "postgres":
			return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Postgres{Postgres: db}}, nil
		case "sqlserver":
			return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Sqlserver{Sqlserver: db}}, nil
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Mysql{Mysql: db}}, nil
	case "snowflake":
		var s connector.SnowflakeSettings
		if err := json.Unmarshal(settings, &s); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Snowflake{Snowflake: &foundryv1.SnowflakeConnectorConfig{
			Account: s.Account, User: s.User, Role: s.Role, Warehouse: s.Warehouse, Database: s.Database,
			Schemas: s.Schemas, Tables: s.Tables, CursorColumns: s.CursorColumns,
		}}}, nil
	case "oracle":
		var o connector.OracleSettings
		if err := json.Unmarshal(settings, &o); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Oracle{Oracle: &foundryv1.OracleConnectorConfig{
			Host: o.Host, Port: int32(o.Port), ServiceName: o.ServiceName, User: o.User, Schemas: o.Schemas, Tables: o.Tables,
			DisableTls: o.DisableTLS, Ca: o.CA, ServerCertDn: o.ServerCertDN, CursorColumns: o.CursorColumns,
		}}}, nil
	case "databricks":
		var d connector.DatabricksSettings
		if err := json.Unmarshal(settings, &d); err != nil {
			return nil, err
		}
		c := &foundryv1.DatabricksConnectorConfig{WorkspaceUrl: "https://" + d.Host, WarehouseId: d.WarehouseID, Catalogs: d.Catalogs,
			Schemas: d.Schemas, Tables: d.Tables, CursorColumns: d.CursorColumns}
		if d.ClientID != "" {
			c.Auth = &foundryv1.DatabricksConnectorConfig_Oauth{Oauth: &foundryv1.DatabricksOAuth{ClientId: d.ClientID}}
		} else {
			c.Auth = &foundryv1.DatabricksConnectorConfig_Token{Token: &foundryv1.DatabricksTokenAuth{}}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Databricks{Databricks: c}}, nil
	case "sap_hana":
		var h connector.SAPHanaSettings
		if err := json.Unmarshal(settings, &h); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_SapHana{SapHana: &foundryv1.SapHanaConnectorConfig{
			Host: h.Host, Port: int32(h.Port), User: h.User, Schemas: h.Schemas, Tables: h.Tables, DisableTls: h.DisableTLS, Ca: h.CA,
			CursorColumns: h.CursorColumns,
		}}}, nil
	case "bigquery":
		var s connector.BigQuerySettings
		if err := json.Unmarshal(settings, &s); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Bigquery{Bigquery: &foundryv1.BigQueryConnectorConfig{
			Project: s.Project, Datasets: s.Datasets, Tables: s.Tables, CursorColumns: s.CursorColumns,
		}}}, nil
	case "clickhouse":
		var s connector.ClickHouseSettings
		if err := json.Unmarshal(settings, &s); err != nil {
			return nil, err
		}
		var keys map[string]*foundryv1.ClickHouseKeyColumns
		for table, columns := range s.KeyColumns {
			if keys == nil {
				keys = map[string]*foundryv1.ClickHouseKeyColumns{}
			}
			keys[table] = &foundryv1.ClickHouseKeyColumns{Columns: columns}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Clickhouse{Clickhouse: &foundryv1.ClickHouseConnectorConfig{
			Host: s.Host, Port: int32(s.Port), User: s.User, Databases: s.Databases, Tables: s.Tables,
			DisableTls: s.DisableTLS, Ca: s.CA, CursorColumns: s.CursorColumns, KeyColumns: keys,
		}}}, nil
	case "mongodb":
		var m connector.MongoDBSettings
		if err := json.Unmarshal(settings, &m); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Mongodb{Mongodb: &foundryv1.MongoDBConnectorConfig{
			ConnectionString: m.URI, Databases: m.Databases, Tables: m.Tables, CursorFields: m.CursorFields,
			SampleSize: int32(m.SampleSize), Ca: m.CA, ChangeStreams: m.ChangeStreams,
		}}}, nil
	case "s3":
		var s connector.S3Settings
		if err := json.Unmarshal(settings, &s); err != nil {
			return nil, err
		}
		c := &foundryv1.S3ConnectorConfig{Bucket: s.Bucket, Prefix: s.Prefix, Region: s.Region, Tables: s.Tables}
		switch {
		case s.Role != nil:
			c.Auth = &foundryv1.S3ConnectorConfig_Role{Role: &foundryv1.S3RoleAuth{RoleArn: s.Role.ARN}}
		case s.Keys != nil:
			c.Auth = &foundryv1.S3ConnectorConfig_Keys{Keys: &foundryv1.S3KeyAuth{AccessKeyId: s.Keys.AccessKeyID, Endpoint: s.Keys.Endpoint}}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_S3{S3: c}}, nil
	case foundrymodel.ConnectorKindEvents, foundrymodel.ConnectorKindClay:
		return eventsConfigToProto(kind, settings)
	case "salesforce":
		var sf connector.SalesforceSettings
		if err := json.Unmarshal(settings, &sf); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Salesforce{Salesforce: &foundryv1.SalesforceConnectorConfig{
			MyDomain: sf.MyDomain, ConsumerKey: sf.ConsumerKey,
		}}}, nil
	case "atlassian":
		var a connector.AtlassianSettings
		if err := json.Unmarshal(settings, &a); err != nil {
			return nil, err
		}
		c := &foundryv1.AtlassianConnectorConfig{SiteUrl: a.Site, Email: a.Email, Jira: a.Jira != nil, Confluence: a.Confluence != nil}
		if a.Jira != nil {
			c.ProjectKeys = a.Jira.Projects
		}
		if a.Confluence != nil {
			c.SpaceKeys = a.Confluence.Spaces
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Atlassian{Atlassian: c}}, nil
	case "microsoft365":
		var m connector.Microsoft365Settings
		if err := json.Unmarshal(settings, &m); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Microsoft365{Microsoft365: &foundryv1.Microsoft365ConnectorConfig{
			TenantId: m.TenantID, ClientId: m.ClientID, Sites: m.Sites, OneDrive: m.OneDrive, Teams: m.Teams,
		}}}, nil
	case "redshift":
		var r connector.RedshiftSettings
		if err := json.Unmarshal(settings, &r); err != nil {
			return nil, err
		}
		c := &foundryv1.RedshiftConnectorConfig{Host: r.Host, Port: int32(r.Port), Database: r.Database, Schema: r.Schema,
			Tables: r.Tables, CursorColumns: r.CursorColumns}
		switch {
		case r.Password != nil:
			c.Auth = &foundryv1.RedshiftConnectorConfig_Password{Password: &foundryv1.RedshiftPasswordAuth{User: r.Password.User}}
		case r.Role != nil:
			c.Auth = &foundryv1.RedshiftConnectorConfig_Role{Role: &foundryv1.RedshiftRoleAuth{RoleArn: r.Role.ARN}}
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Redshift{Redshift: c}}, nil
	case "powerbi":
		var p connector.PowerBISettings
		if err := json.Unmarshal(settings, &p); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Powerbi{Powerbi: &foundryv1.PowerBIConnectorConfig{
			TenantId: p.TenantID, ClientId: p.ClientID, Workspaces: p.Workspaces, Tables: p.Tables,
		}}}, nil
	case "convex":
		var c connector.ConvexSettings
		if err := json.Unmarshal(settings, &c); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Convex{Convex: &foundryv1.ConvexConnectorConfig{
			DeploymentUrl: c.URL, Tables: c.Tables,
		}}}, nil
	case "shopify":
		var s connector.ShopifySettings
		if err := json.Unmarshal(settings, &s); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Shopify{Shopify: &foundryv1.ShopifyConnectorConfig{
			Shop: s.Shop, ClientId: s.ClientID, HistoryStart: s.HistoryStart, Sales: s.Sales,
		}}}, nil
	case "klaviyo":
		var c connector.KlaviyoSettings
		if err := json.Unmarshal(settings, &c); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Klaviyo{Klaviyo: &foundryv1.KlaviyoConnectorConfig{
			HistoryStart: c.HistoryStart, EventMetricIds: c.EventMetricIDs, SegmentIds: c.SegmentIDs,
			ConversionMetricId: c.ConversionMetricID, PredictiveAnalytics: c.PredictiveAnalytics,
		}}}, nil
	case "meta_ads":
		var m connector.MetaAdsSettings
		if err := json.Unmarshal(settings, &m); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_MetaAds{MetaAds: &foundryv1.MetaAdsConnectorConfig{
			AdAccountIds: m.AdAccountIDs, HistoryStart: m.HistoryStart, ProductInsights: m.ProductInsights,
			ProductMonths: int32(m.ProductMonths), Breakdowns: m.Breakdowns, CatalogIds: m.CatalogIDs, MonthlyInvoices: m.MonthlyInvoices,
		}}}, nil
	case "google_ads":
		var g connector.GoogleAdsSettings
		if err := json.Unmarshal(settings, &g); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_GoogleAds{GoogleAds: &foundryv1.GoogleAdsConnectorConfig{
			LoginCustomerId: g.LoginCustomerID, CustomerIds: g.CustomerIDs, HistoryStart: g.HistoryStart, RecentDays: int32(g.RecentDays),
		}}}, nil
	case "microsoft_ads":
		var m connector.MicrosoftAdsSettings
		if err := json.Unmarshal(settings, &m); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_MicrosoftAds{MicrosoftAds: &foundryv1.MicrosoftAdsConnectorConfig{
			ClientId: m.ClientID, CustomerId: m.CustomerID, AccountId: m.AccountID, HistoryStart: m.HistoryStart,
		}}}, nil
	case "amazon_seller":
		var a connector.AmazonSellerSettings
		if err := json.Unmarshal(settings, &a); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_AmazonSeller{AmazonSeller: &foundryv1.AmazonSellerConnectorConfig{
			Region: a.Region, MarketplaceIds: a.MarketplaceIDs, ClientId: a.ClientID, HistoryStart: a.HistoryStart,
			ExtraTables: a.ExtraTables, ReportMonths: int32(a.ReportMonths),
		}}}, nil
	case "triple_whale":
		var tw connector.TripleWhaleSettings
		if err := json.Unmarshal(settings, &tw); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_TripleWhale{TripleWhale: &foundryv1.TripleWhaleConnectorConfig{ShopId: tw.ShopID, Currency: tw.Currency, Timezone: tw.Timezone, HistoryStart: tw.HistoryStart, Campaigns: tw.Campaigns, OrderCosts: tw.OrderCosts, AdBids: tw.AdBids}}}, nil
	case "paypal":
		var p connector.PayPalSettings
		if err := json.Unmarshal(settings, &p); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Paypal{Paypal: &foundryv1.PayPalConnectorConfig{
			ClientId: p.ClientID, StartDate: p.StartDate, EndDate: p.EndDate,
		}}}, nil
	case "sevdesk":
		var sv connector.SevdeskSettings
		if err := json.Unmarshal(settings, &sv); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Sevdesk{Sevdesk: &foundryv1.SevdeskConnectorConfig{
			Tables: sv.Tables,
		}}}, nil
	case "dealhub":
		var d connector.DealhubSettings
		if err := json.Unmarshal(settings, &d); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Dealhub{Dealhub: &foundryv1.DealhubConnectorConfig{
			Host: d.Host, ClientId: d.ClientID}}}, nil
	case "rest":
		definition, err := connector.RESTDefinition(settings)
		if err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Rest{
			Rest: &foundryv1.RESTConnectorConfig{DefinitionJson: definition},
		}}, nil
	case "apollo":
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Apollo{Apollo: &foundryv1.ApolloConnectorConfig{}}}, nil
	case "ebay":
		var e connector.EbaySettings
		if err := json.Unmarshal(settings, &e); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_Ebay{Ebay: &foundryv1.EbayConnectorConfig{
			ClientId: e.ClientID, HistoryStart: e.HistoryStart}}}, nil
	case foundrymodel.ConnectorKindSharePointServer:
		var sp connector.SharePointServerSettings
		if err := json.Unmarshal(settings, &sp); err != nil {
			return nil, err
		}
		return &foundryv1.ConnectorConfig{Kind: &foundryv1.ConnectorConfig_SharepointServer{SharepointServer: &foundryv1.SharePointServerConnectorConfig{
			Description: sp.Description,
		}}}, nil
	}
	return nil, fmt.Errorf("unknown connector kind %q", kind)
}

// connectorBase is a connector as stored, with its account: no schedule,
// tables or syncs, so it reads no plan.
func (s *Service) connectorBase(ctx context.Context, c *foundrymodel.Connector) (*foundryv1.Connector, error) {
	cfg, err := configToProto(c.Kind, c.Config)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read connector %s settings: %v", c.ID, err)
	}
	withExcluded(cfg, c.ExcludedTables)
	return &foundryv1.Connector{
		Id: c.ID, WorkspaceId: c.WorkspaceID, Kind: c.Kind, Name: c.Name, Config: cfg, SecretHint: c.SecretHint,
		CreatedAt: timestamppb.New(c.CreatedAt), UpdatedAt: timestamppb.New(c.UpdatedAt), Account: s.accountToProto(ctx, c),
	}, nil
}

// connectorToProto adds the connector's schedule, synced tables and newest
// sync. A pushed kind's table (an event source's) is followed on every plan,
// and it syncs when rows arrive rather than on an interval.
func (s *Service) connectorToProto(ctx context.Context, c *foundrymodel.Connector) (*foundryv1.Connector, error) {
	out, err := s.connectorBase(ctx, c)
	if err != nil {
		return nil, err
	}
	plan := s.planOrFree(ctx, c.WorkspaceID)
	src := connector.Source{Settings: c.Config, WorkspaceID: c.WorkspaceID, ConnectorID: c.ID}
	var reader connector.ChangeReader
	if catalog := s.deps.ConnectorCatalog; catalog != nil {
		if kind, err := catalog.KindFor(c.Kind, c.Config); err == nil {
			reader, _ = kind.(connector.ChangeReader)
		}
	}
	var pushed bool
	out.Schedule, pushed = s.connectorSchedule(c, plan)
	out.CdcStatus = cdcStatusToProto(c.ChangeCursor)
	if c.Kind == foundrymodel.ConnectorKindSlack {
		settings, err := slackSettingsOf(c.Config)
		if err != nil {
			return nil, err
		}
		if settings.Credential == connector.SlackCredentialApp {
			if out.SlackStatus, err = s.slackStatus(ctx, c, settings, out.GetConfig().GetSlack()); err != nil {
				return nil, err
			}
		}
	}
	tables, err := s.deps.DB.ListConnectorTables(ctx, c.WorkspaceID, c.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list connector %s tables: %v", c.ID, err)
	}
	for _, capture := range plan.Sync.Capture {
		src.Captures = append(src.Captures, connector.Capture(capture))
	}
	for _, t := range tables {
		pt, err := syncedTableToProto(t)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "read connector %s table %s: %v", c.ID, t.TableName, err)
		}
		pt.Capture = string(connector.CaptureFull)
		// As in the syncer: a keyless table can't be merged by key, so it is always read in full.
		if reader != nil && len(pt.GetPrimaryKey()) > 0 {
			if capture := reader.Capture(src, t.TableName); pushed || plan.Sync.Allows(foundryplan.Capture(capture)) {
				pt.Capture = string(capture)
			}
		}
		out.Tables = append(out.Tables, pt)
	}
	syncs, err := s.deps.DB.ListConnectorSyncs(ctx, c.WorkspaceID, c.ID, 1)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list connector %s syncs: %v", c.ID, err)
	}
	if len(syncs) > 0 {
		if out.LastSync, err = s.syncWithChanges(ctx, syncs[0]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// planOrFree is the workspace's plan, Free when it can't be read: a
// connector's display never fails on the billing system.
func (s *Service) planOrFree(ctx context.Context, workspaceID string) *foundryplan.Plan {
	plan, err := s.workspacePlan(ctx, workspaceID)
	if err != nil {
		return s.foundryCatalog().Free()
	}
	return plan
}

// maxSyncEvery bounds an owner's interval: past a month, a schedule is no schedule.
const maxSyncEvery = 30 * 24 * time.Hour

// scheduleUpdate turns an owner's sync_every_seconds into the stored schedule:
// 0 is the plan's interval, -1 manual only, and a positive value at least
// the plan's shortest. The next sync is one interval from now.
func (s *Service) scheduleUpdate(ctx context.Context, workspaceID string, every int64) (*foundrymodel.ConnectorScheduleUpdate, error) {
	plan, err := s.workspacePlan(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	next := time.Now().Add(plan.Sync.Every)
	switch {
	case every == 0:
		return &foundrymodel.ConnectorScheduleUpdate{NextSyncAt: &next}, nil
	case every == -1:
		manual := 0
		return &foundrymodel.ConnectorScheduleUpdate{SyncEverySeconds: &manual}, nil
	case every < 0 || time.Duration(every)*time.Second > maxSyncEvery:
		return nil, status.Errorf(codes.InvalidArgument, "sync_every_seconds must be -1, 0 or between %d and %d",
			int64(plan.Sync.Shortest/time.Second), int64(maxSyncEvery/time.Second))
	case time.Duration(every)*time.Second < plan.Sync.Shortest:
		return nil, status.Errorf(codes.InvalidArgument, "Foundry %s syncs at most every %s", plan.DisplayName, plan.Sync.Shortest)
	}
	seconds := int(every)
	next = time.Now().Add(time.Duration(every) * time.Second)
	return &foundrymodel.ConnectorScheduleUpdate{SyncEverySeconds: &seconds, NextSyncAt: &next}, nil
}

// connectorSchedule is c's schedule on plan, after its kind's floor, and
// whether its kind is pushed: it syncs as its source sends, with no interval.
func (s *Service) connectorSchedule(c *foundrymodel.Connector, plan *foundryplan.Plan) (*foundryv1.ConnectorSchedule, bool) {
	var floor time.Duration
	var pushed bool
	if catalog := s.deps.ConnectorCatalog; catalog != nil {
		if kind, err := catalog.KindFor(c.Kind, c.Config); err == nil {
			_, pushed = kind.(connector.Pushed)
			if f, ok := kind.(connector.IntervalFloor); ok {
				floor = f.MinInterval(connector.Source{Settings: c.Config, WorkspaceID: c.WorkspaceID, ConnectorID: c.ID})
			}
		}
	}
	out := scheduleToProto(c, plan, floor)
	if pushed {
		out.EverySeconds, out.EffectiveEverySeconds = 0, 0
	}
	return out, pushed
}

// scheduleToProto shows the owner's choice as the API encodes it (0 the
// plan's interval, -1 manual only) and the interval in force under plan and
// the kind's floor, as the sync worker schedules it.
func scheduleToProto(c *foundrymodel.Connector, plan *foundryplan.Plan, floor time.Duration) *foundryv1.ConnectorSchedule {
	out := &foundryv1.ConnectorSchedule{EffectiveEverySeconds: int64(max(plan.Sync.Every, floor) / time.Second)}
	switch choice := c.SyncEverySeconds; {
	case choice == nil:
	case *choice == 0:
		out.EverySeconds, out.EffectiveEverySeconds = -1, 0
	default:
		out.EverySeconds = int64(*choice)
		out.EffectiveEverySeconds = int64(max(time.Duration(*choice)*time.Second, plan.Sync.Shortest, floor) / time.Second)
	}
	if c.NextSyncAt != nil {
		out.NextSyncAt = timestamppb.New(*c.NextSyncAt)
	}
	if c.SchedulePaused != nil {
		out.PausedReason = *c.SchedulePaused
	}
	return out
}

// cdcStatusToProto reads the cdc object a log-reading kind keeps in its
// cursor; nil for every other connector.
func cdcStatusToProto(cursor json.RawMessage) *foundryv1.ConnectorCDCStatus {
	var c struct {
		CDC *struct {
			Position      string     `json:"position"`
			RetainedBytes int64      `json:"retained_bytes"`
			LastResetAt   *time.Time `json:"last_reset_at"`
			LastReset     string     `json:"last_reset"`
		} `json:"cdc"`
	}
	if len(cursor) == 0 || json.Unmarshal(cursor, &c) != nil || c.CDC == nil {
		return nil
	}
	out := &foundryv1.ConnectorCDCStatus{Position: c.CDC.Position, RetainedBytes: c.CDC.RetainedBytes, LastReset: c.CDC.LastReset}
	if c.CDC.LastResetAt != nil {
		out.LastResetAt = timestamppb.New(*c.CDC.LastResetAt)
	}
	return out
}

func (s *Service) connectorResponse(ctx context.Context, c *foundrymodel.Connector, d *connector.Discovery) (*foundryv1.ConnectorResponse, error) {
	pc, err := s.connectorToProto(ctx, c)
	if err != nil {
		return nil, err
	}
	resp := &foundryv1.ConnectorResponse{Connector: pc}
	if d != nil {
		resp.Discovery = discoveryToProto(*d, s.maxRowsPerTable())
		markExcluded(resp.Discovery, c.ExcludedTables)
	}
	return resp, nil
}

// slackAppReadsEveryTable refuses tables left out of a Slack connection
// through Helix's Slack app.
const slackAppReadsEveryTable = "a Slack connection through Helix's Slack app reads every table; to leave tables out, connect with your own app's token"

// exclusionAllowed refuses a config that leaves tables out
// (ConnectorConfig.excluded_tables) for a kind that can't: one whose
// settings choose its tables (its config has `tables`), one Helix is sent
// rather than reads (connector.Pushed: an API source, a SharePoint Server
// connection), and Slack through Helix's Slack app.
func exclusionAllowed(kind connector.Kind, cfg *foundryv1.ConnectorConfig) error {
	if len(cfg.GetExcludedTables().GetTables()) == 0 {
		return nil
	}
	if cfg.GetSlack().GetHelixApp() != nil {
		return status.Error(codes.InvalidArgument, slackAppReadsEveryTable)
	}
	if kind.Name() == "rest" {
		return status.Error(codes.InvalidArgument, "REST chooses its related tables in its definition")
	}
	if _, pushed := kind.(connector.Pushed); pushed {
		return status.Errorf(codes.InvalidArgument, "%s connections have no tables to leave out", kind.DisplayName())
	}
	m := cfg.ProtoReflect()
	if field := m.WhichOneof(m.Descriptor().Oneofs().ByName("kind")); field != nil && field.Message() != nil &&
		field.Message().Fields().ByName("tables") != nil {
		return status.Errorf(codes.InvalidArgument, "%s chooses the tables it syncs: choose fewer instead of leaving some out",
			kind.DisplayName())
	}
	return nil
}

// excludedTables is the tables a connector leaves out under cfg, sorted and
// distinct, checked against d, what its test discovered: unset keeps stored
// (none for a new connector), set replaces it. Each name is a table d lists,
// readable or not, or one stored leaves out already (the source may no
// longer list it); at least one of d's readable tables stays. Call
// exclusionAllowed first.
func excludedTables(kind connector.Kind, cfg *foundryv1.ConnectorConfig, d connector.Discovery, stored []string) ([]string, error) {
	if cfg.GetExcludedTables() == nil {
		return stored, nil
	}
	names := sortedNames(cfg.GetExcludedTables().GetTables())
	if len(names) == 0 {
		return nil, nil
	}
	for _, name := range names {
		if !slices.ContainsFunc(d.Tables, func(t connector.Table) bool { return t.Name == name }) &&
			!slices.ContainsFunc(d.Unavailable, func(u connector.Unavailable) bool { return u.Name == name }) &&
			!slices.Contains(stored, name) {
			return nil, status.Errorf(codes.InvalidArgument, "%s has no table %q to leave out: test the connection to see its tables",
				kind.DisplayName(), name)
		}
	}
	if len(d.Tables) > 0 && !slices.ContainsFunc(d.Tables, func(t connector.Table) bool { return !slices.Contains(names, t.Name) }) {
		return nil, status.Error(codes.InvalidArgument, "leave at least one table to sync")
	}
	return names, nil
}

// syncsAgain refuses leaving out only excluded where current leaves out
// more, unless the caller is the member a signed-in current reads with:
// reading a table left out again reads more with their access.
func (s *Service) syncsAgain(ctx context.Context, kind connector.Kind, current *foundrymodel.Connector, excluded []string) error {
	if current.Account == nil || actor(ctx).UserID == current.Account.UserID ||
		!slices.ContainsFunc(current.ExcludedTables, func(t string) bool { return !slices.Contains(excluded, t) }) {
		return nil
	}
	return foundryPrecondition(current.WorkspaceID, "ACCOUNT_OWNER_ONLY",
		fmt.Sprintf("Only %s can sync a table %s leaves out: it reads with their %s access. You can leave more out",
			s.connectedBy(ctx, current.Account), current.Name, kind.DisplayName()))
}

// sortedNames is names sorted and distinct; nil for none.
func sortedNames(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	out := slices.Clone(names)
	slices.Sort(out)
	return slices.Compact(out)
}

// withExcluded puts the tables a connector leaves out into its config, when
// there are any.
func withExcluded(cfg *foundryv1.ConnectorConfig, excluded []string) {
	if len(excluded) > 0 {
		cfg.ExcludedTables = &foundryv1.ConnectorExcludedTables{Tables: excluded}
	}
}

// markExcluded marks the discovered tables the connector leaves out.
func markExcluded(d *foundryv1.ConnectorDiscovery, excluded []string) {
	for _, t := range d.GetTables() {
		t.Excluded = slices.Contains(excluded, t.GetName())
	}
}

// discoveryToProto is d as the API answers it, with maxRows, the most rows
// one table may hold (foundry.sync.max_rows_per_table).
func discoveryToProto(d connector.Discovery, maxRows int64) *foundryv1.ConnectorDiscovery {
	out := &foundryv1.ConnectorDiscovery{MaxBytes: d.MaxBytes, Warnings: d.Warnings, MaxRows: maxRows}
	for _, u := range d.Unavailable {
		if u.Reason == "" {
			out.Unavailable = append(out.Unavailable, u.Name)
			continue
		}
		out.Unavailable = append(out.Unavailable, u.Name+": "+u.Reason)
	}
	for _, t := range d.Tables {
		pt := &foundryv1.ConnectorTable{Name: t.Name, PrimaryKey: t.PrimaryKey, FileCount: int32(len(t.Files)), Problem: t.Problem,
			EstimatedRows: t.EstimatedRows}
		for _, f := range t.Files {
			pt.Format, pt.Bytes = f.Format.String(), pt.Bytes+f.Size
		}
		for _, row := range t.Preview {
			pt.Preview = append(pt.Preview, string(row))
		}
		for _, c := range t.Columns {
			pt.Columns = append(pt.Columns, &foundryv1.ConnectorColumn{Name: c.Name, Type: c.Type, Nullable: c.Nullable})
		}
		for _, fk := range t.ForeignKeys {
			referenced := fk.ReferencedTable // a table of another schema is named with it, never as one of the connection's
			if fk.ReferencedSchema != "" {
				referenced = fk.ReferencedSchema + "." + referenced
			}
			pt.ForeignKeys = append(pt.ForeignKeys, &foundryv1.ConnectorForeignKey{
				Column: fk.Column, ReferencedTable: referenced, ReferencedColumn: fk.ReferencedColumn,
			})
		}
		out.Tables = append(out.Tables, pt)
	}
	return out
}
