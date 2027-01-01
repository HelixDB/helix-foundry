package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

// ListConnectorKinds lists the kinds this deployment offers
// (foundry.connectors.kinds), the same whatever plan the workspace is on, each
// with whether the caller can connect it by
// signing in (ProviderAccounts.Kinds; never where there is no broker), and
// what a customer sets up for it: an S3 role's trust, or, where signed-in
// GitHub connectors read through Helix Foundry's GitHub App, its install
// link.
func (s *Service) ListConnectorKinds(ctx context.Context, req *foundryv1.ListConnectorKindsRequest) (*foundryv1.ListConnectorKindsResponse, error) {
	catalog, _, err := s.connectors(req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	signIn := s.signInKinds(ctx, req.GetWorkspaceId(), actor(ctx).UserID)
	install := s.connectorsConfig().GitHubAppInstallURL
	resp := &foundryv1.ListConnectorKindsResponse{}
	for _, k := range catalog.Kinds() {
		if !catalog.Offers(k.Name()) {
			continue
		}
		kind := &foundryv1.ConnectorKind{Kind: k.Name(), DisplayName: k.DisplayName(), Available: true,
			SignIn: slices.Contains(signIn, k.Name())}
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
		// events-only: a Clay source declares no fields, its rows bring them.
		err = s.createEventSource(ctx, c, req.GetConfig().GetEvents().GetFields())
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
	resp := &foundryv1.ListConnectorsResponse{}
	// A grantee (access.Connectors) lists only the API sources it may send to and, with Sync status,
	// how the connectors it holds in full last synced; never which need signing in again.
	if g, ok := access.GranteeFrom(ctx); ok {
		sources, held, err := s.granteeConnectors(ctx, g, list)
		if err != nil {
			return nil, err
		}
		if list = sources; !req.GetNeedsSignIn() {
			for _, c := range held {
				pc, err := s.connectorStatus(ctx, c)
				if err != nil {
					return nil, err
				}
				resp.Connectors = append(resp.Connectors, pc)
			}
		}
	}
	if !req.GetNeedsSignIn() {
		connectors, err := s.connectorsToProto(ctx, req.GetWorkspaceId(), list, true)
		if err != nil {
			return nil, err
		}
		resp.Connectors = append(resp.Connectors, connectors...)
		return resp, nil
	}
	for _, c := range list {
		if c.Account == nil || c.Account.Broken == nil {
			continue
		}
		pc, err := s.connectorBase(ctx, c, true)
		if err != nil {
			return nil, err
		}
		resp.Connectors = append(resp.Connectors, pc)
	}
	return resp, nil
}

// connectorStatus is c as a key with the Sync status permission lists it: which it is and its newest
// sync, never its settings, credential, account or tables.
func (s *Service) connectorStatus(ctx context.Context, c *foundrymodel.Connector) (*foundryv1.Connector, error) {
	out := &foundryv1.Connector{Id: c.ID, WorkspaceId: c.WorkspaceID, Kind: c.Kind, Name: c.Name,
		CreatedAt: timestamppb.New(c.CreatedAt), UpdatedAt: timestamppb.New(c.UpdatedAt)}
	syncs, err := s.deps.DB.ListConnectorSyncs(ctx, c.WorkspaceID, c.ID, 1)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list connector %s syncs: %v", c.ID, err)
	}
	if len(syncs) > 0 {
		if out.LastSync, err = s.syncWithChanges(context.WithValue(ctx, unattributedKey{}, true), syncs[0]); err != nil {
			return nil, err
		}
	}
	return out, nil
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
// a left-out table's rows first. That sync reads every table in full, unless
// the save only added tables (onlyAddsTables) to a kind that takes them
// into its cursor (connector.NewTableFollower).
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
	settingsChanged, mode := false, foundrymodel.ConnectorSyncFull
	if req.GetConfig() != nil {
		config, err := keepUnset(current, req.GetConfig())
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
		// Nor from another Amazon seller: a connection keeps the settlements,
		// transactions and days Amazon no longer serves, and no row says
		// whose it is. A refresh token alone names no seller, so one of the
		// same app goes through.
		if moved && kind.Name() == "amazon_seller" {
			return nil, status.Error(codes.InvalidArgument, "create a new connection to change the Amazon region or app")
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
			// Added tables alone keep where the change reads start, for a kind
			// whose sync then reads those tables in full and the others'
			// changes. A new credential may read another account, so it must
			// be the stored one.
			_, takesNew := kind.(connector.NewTableFollower)
			if takesNew && (kept || secretless || current.Account != nil) &&
				onlyAddsTables(current.Config, settings, current.ExcludedTables, excluded) {
				mode = foundrymodel.ConnectorSyncChanges
				update.AddsTablesTo = &foundrymodel.ConnectorSelection{Config: current.Config, ExcludedTables: current.ExcludedTables}
			} else if err := s.releaseOld(ctx, kind, keyring, current, src.Secret, moved); err != nil {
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
	// window, so the read is asked for as a follow-up, which that sync or
	// one behind it answers. A source that takes pieces has no windowed syncs.
	if settingsChanged {
		_, err := s.queueConnectorSync(ctx, stored, foundrymodel.ConnectorSyncSettings, mode)
		if status.Code(err) == codes.AlreadyExists {
			err = nil
			if !foundrymodel.TakesPieces(stored.Kind) {
				sync := &foundrymodel.ConnectorSync{ID: id.New(), ConnectorID: stored.ID, WorkspaceID: stored.WorkspaceID,
					Origin: foundrymodel.ConnectorSyncSettings, Mode: mode}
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

// keepUnset is config with the connection's stored choice in it where config
// leaves it unset, so an update from a client that doesn't know the choice
// never changes it: a Notion connection's pages, which would widen it to
// every shared page, a Google Workspace connection's PDF set per folder,
// which would take its PDFs out of the sets its ontologies read, and how an
// Amazon S3 connection reads a JSON file that is one object. The rest is
// config's own, as every kind's is: an update sends the whole choice.
func keepUnset(current *foundrymodel.Connector, config *foundryv1.ConnectorConfig) (*foundryv1.ConnectorConfig, error) {
	notion, folders := config.GetNotion(), config.GetGoogle().GetDriveFolders()
	unsetPages := current.Kind == "notion" && notion != nil && notion.Pages == nil
	unsetPDFSets := current.Kind == "google" && folders != nil && folders.PdfSetPerFolder == nil
	unsetRecords := current.Kind == "s3" && config.GetS3() != nil && config.GetS3().WholeRecords == nil
	if !unsetPages && !unsetPDFSets && !unsetRecords {
		return config, nil
	}
	stored, err := configToProto(current.Kind, current.Config)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read connector %s settings: %v", current.ID, err)
	}
	config = proto.Clone(config).(*foundryv1.ConnectorConfig)
	switch {
	case unsetPages:
		config.GetNotion().Pages = stored.GetNotion().Pages
	case unsetRecords:
		config.GetS3().WholeRecords = stored.GetS3().WholeRecords
	default:
		config.GetGoogle().GetDriveFolders().PdfSetPerFolder = stored.GetGoogle().GetDriveFolders().PdfSetPerFolder
	}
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

// onlyAddsTables reports new settings and left-out tables under which a
// connector syncs every table it did, as it did, and more: its own list
// (none is every table) grew, or fewer are left out, and nothing else
// changed but the cursor columns of tables that list didn't hold. Settings
// it can't compare so are another change.
func onlyAddsTables(was, now json.RawMessage, wasExcluded, nowExcluded []string) bool {
	type choice struct {
		Tables        []string          `json:"tables"`
		CursorColumns map[string]string `json:"cursor_columns"`
		CursorFields  map[string]string `json:"cursor_fields"`
	}
	var old, next choice
	var oldRest, nextRest map[string]any
	if json.Unmarshal(was, &old) != nil || json.Unmarshal(now, &next) != nil ||
		json.Unmarshal(was, &oldRest) != nil || json.Unmarshal(now, &nextRest) != nil {
		return false
	}
	for _, field := range []string{"tables", "cursor_columns", "cursor_fields"} {
		delete(oldRest, field)
		delete(nextRest, field)
	}
	every := len(old.Tables) == 0
	for _, columns := range []map[string]string{old.CursorColumns, next.CursorColumns, old.CursorFields, next.CursorFields} {
		maps.DeleteFunc(columns, func(table, _ string) bool { return !every && !slices.Contains(old.Tables, table) })
	}
	if !maps.Equal(old.CursorColumns, next.CursorColumns) || !maps.Equal(old.CursorFields, next.CursorFields) || !reflect.DeepEqual(oldRest, nextRest) {
		return false
	}
	lacks := func(tables, of []string) bool {
		return slices.ContainsFunc(of, func(t string) bool { return !slices.Contains(tables, t) })
	}
	fewer := len(next.Tables) > 0 && (every || lacks(next.Tables, old.Tables)) || lacks(wasExcluded, nowExcluded)
	more := !every && (len(next.Tables) == 0 || lacks(old.Tables, next.Tables)) || lacks(nowExcluded, wasExcluded)
	return more && !fewer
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

// requireOffered refuses to test, make or sync a connector of a kind this
// deployment has switched off (foundry.connectors.kinds).
func requireOffered(catalog *connector.Catalog, kind connector.Kind) error {
	if catalog.Offers(kind.Name()) {
		return nil
	}
	return status.Errorf(codes.FailedPrecondition, "%s connections are switched off here", kind.DisplayName())
}

// testSource refuses a kind switched off, checks the settings and proves the credential.
// It returns the settings to store, which discovery may have completed. A
// signed-in connector's token the provider rejects asks for signing in again
// (ACCOUNT_NEEDS_SIGN_IN). A person waits on it, so the provider's rate
// limits are waited out only briefly (connector.Interactive): a longer one
// is refused saying when to try again.
func (s *Service) testSource(ctx context.Context, workspaceID string, kind connector.Kind, src connector.Source) (
	json.RawMessage, connector.Discovery, error) {
	ctx = connector.Interactive(ctx)
	if err := requireOffered(s.deps.ConnectorCatalog, kind); err != nil {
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

// connectorBase is a connector as stored, with its account: no schedule,
// tables or syncs, so it reads no plan. Listings may omit the config
// for stored kinds this server does not recognize.
func (s *Service) connectorBase(ctx context.Context, c *foundrymodel.Connector, allowUnknownKind bool) (*foundryv1.Connector, error) {
	cfg, err := configToProto(c.Kind, c.Config)
	if err != nil && (!allowUnknownKind || !errors.Is(err, errUnknownConnectorKind)) {
		return nil, status.Errorf(codes.Internal, "read connector %s settings: %v", c.ID, err)
	}
	if cfg != nil {
		withExcluded(cfg, c.ExcludedTables)
	}
	return &foundryv1.Connector{
		Id: c.ID, WorkspaceId: c.WorkspaceID, Kind: c.Kind, Name: c.Name, Config: cfg, SecretHint: c.SecretHint,
		CreatedAt: timestamppb.New(c.CreatedAt), UpdatedAt: timestamppb.New(c.UpdatedAt), Account: s.accountToProto(ctx, c),
	}, nil
}

// connectorsToProto is the workspace's connectors given, in order, each with
// its schedule, synced tables and newest sync. The plan, the tables, the
// syncs and what they changed are each read once, however many they are.
func (s *Service) connectorsToProto(ctx context.Context, workspaceID string, list []*foundrymodel.Connector, allowUnknownKind bool) (
	[]*foundryv1.Connector, error) {
	if len(list) == 0 {
		return nil, nil
	}
	ids := make([]string, len(list))
	for i, c := range list {
		ids[i] = c.ID
	}
	plan := s.planOrFree(ctx, workspaceID)
	tables, err := s.deps.DB.ListTablesOfConnectors(ctx, workspaceID, ids)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list the connectors' tables: %v", err)
	}
	latest, err := s.deps.DB.ListLatestConnectorSyncs(ctx, workspaceID, ids)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list the connectors' newest syncs: %v", err)
	}
	syncs, err := s.syncsWithChanges(ctx, workspaceID, slices.Collect(maps.Values(latest)))
	if err != nil {
		return nil, err
	}
	lastSync := make(map[string]*foundryv1.ConnectorSync, len(syncs))
	for _, sync := range syncs {
		lastSync[sync.GetConnectorId()] = sync
	}
	out := make([]*foundryv1.Connector, len(list))
	for i, c := range list {
		if out[i], err = s.connectorToProto(ctx, c, allowUnknownKind, plan, tables[c.ID]); err != nil {
			return nil, err
		}
		out[i].LastSync = lastSync[c.ID]
	}
	return out, nil
}

// connectorToProto adds the connector's schedule on the workspace's plan and
// its synced tables. A pushed kind's table (an event source's) is followed on
// every plan, and it syncs when rows arrive rather than on an interval.
func (s *Service) connectorToProto(ctx context.Context, c *foundrymodel.Connector, allowUnknownKind bool, plan *foundryplan.Plan,
	tables []*foundrymodel.ConnectorTable) (*foundryv1.Connector, error) {
	out, err := s.connectorBase(ctx, c, allowUnknownKind)
	if err != nil {
		return nil, err
	}
	src := connector.Source{Settings: c.Config, WorkspaceID: c.WorkspaceID, ConnectorID: c.ID}
	var reader connector.ChangeReader
	source := c.Kind
	if catalog := s.deps.ConnectorCatalog; catalog != nil {
		if kind, err := catalog.KindFor(c.Kind, c.Config); err == nil {
			reader, _ = kind.(connector.ChangeReader)
			source = kind.DisplayName()
		}
	}
	var pushed bool
	out.Schedule, pushed = s.connectorSchedule(c, plan)
	out.CdcStatus = cdcStatusToProto(c.ChangeCursor)
	out.MissedDocuments = missedDocumentsToProto(c.ChangeCursor, source)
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

// missedDocumentsToProto counts, by stream and reason, the documents the
// syncer keeps in a cursor as missed, without their ids. source is the
// kind's name for people.
func missedDocumentsToProto(cursor json.RawMessage, source string) []*foundryv1.ConnectorMissedDocuments {
	missed := connector.MissedDocumentsOf(cursor)
	var out []*foundryv1.ConnectorMissedDocuments
	for _, stream := range slices.Sorted(maps.Keys(missed)) {
		counts := map[string]int32{}
		for _, why := range missed[stream] {
			counts[why.Text(source)]++
		}
		for _, reason := range slices.Sorted(maps.Keys(counts)) {
			out = append(out, &foundryv1.ConnectorMissedDocuments{Stream: stream, Count: counts[reason], Reason: reason})
		}
	}
	return out
}

func (s *Service) connectorResponse(ctx context.Context, c *foundrymodel.Connector, d *connector.Discovery) (*foundryv1.ConnectorResponse, error) {
	connectors, err := s.connectorsToProto(ctx, c.WorkspaceID, []*foundrymodel.Connector{c}, false)
	if err != nil {
		return nil, err
	}
	resp := &foundryv1.ConnectorResponse{Connector: connectors[0]}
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
