package access

import (
	"fmt"
	"maps"
	"slices"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// Role permissions: what a workspace's admins and members may do in each
// area of Foundry, as its owners set it (Settings › Roles). Owners may do
// everything, always. Each configurable role holds one Level per Area:
// Hidden (no reads and no writes there), View (reads only) or Edit (what the
// role does there today). A workspace that sets nothing holds every role at
// its Default, which is today's behaviour, so nothing changes until an owner
// changes it, and a level is never above its Default: these permissions only
// ever narrow what the front end's own checks (hosted Helix's permissions,
// a team install's) and the handlers already allow.
//
// Every method of FoundryService and FoundryEventsService has a Use: none
// (Free: the door's calls, and reads every page needs, such as the plan),
// View of any of some areas (a read several areas' pages share, such as the
// ontology list), or Edit of one area. Package api refuses a call whose Use
// the caller's role doesn't admit, on top of the source-grant rules.

// Area is a part of Foundry whose reads and writes a role's Level governs.
type Area uint8

// The areas. Each holds the methods of its pages: Analyst questions;
// Founder threads; Dashboards; Agents (automations); Ontologies (with their
// versions, generations, loads, reviews and the Explorer); Connectors (with
// documents and Slack); Usage (use cases, spend and observability); and the
// workspace's Settings pages (AI models, answers, enrichment, billing,
// access, the audit log).
const (
	AreaAnalyst Area = iota + 1
	AreaFounder
	AreaDashboards
	AreaAgents
	AreaOntologies
	AreaConnectors
	AreaUsage
	AreaSettings
)

var areaKeys = map[Area]string{
	AreaAnalyst: "analyst", AreaFounder: "founder", AreaDashboards: "dashboards", AreaAgents: "agents",
	AreaOntologies: "ontologies", AreaConnectors: "connectors", AreaUsage: "usage", AreaSettings: "settings",
}

// Areas are every area, in the order the Roles page lists them.
func Areas() []Area {
	return []Area{AreaAnalyst, AreaFounder, AreaDashboards, AreaAgents, AreaOntologies, AreaConnectors, AreaUsage, AreaSettings}
}

// Key is the area as the store keeps it; "" for none.
func (a Area) Key() string { return areaKeys[a] }

// ParseArea reads an area as the store keeps it.
//
//	a, err := access.ParseArea("dashboards") // access.AreaDashboards, nil
func ParseArea(s string) (Area, error) {
	for a, key := range areaKeys {
		if key == s {
			return a, nil
		}
	}
	return 0, fmt.Errorf("access: unknown area %q", s)
}

// Level is what a role may do in an area. The zero value is none: never
// stored or returned.
type Level uint8

const (
	// LevelHidden: the area is gone for the role: its own reads and its
	// writes are refused. A read other areas' pages share (ViewOf several,
	// such as a document's text, which an ontology's pages show) stays
	// while the role has View of one of them.
	LevelHidden Level = iota + 1
	// LevelView: the role reads the area and changes nothing in it.
	LevelView
	// LevelEdit: the role does in the area what it does today.
	LevelEdit
)

var levelKeys = map[Level]string{LevelHidden: "hidden", LevelView: "view", LevelEdit: "edit"}

// Key is the level as the store keeps it; "" for none.
func (l Level) Key() string { return levelKeys[l] }

// ParseLevel reads a level as the store keeps it.
func ParseLevel(s string) (Level, error) {
	for l, key := range levelKeys {
		if key == s {
			return l, nil
		}
	}
	return 0, fmt.Errorf("access: unknown level %q", s)
}

// Role is a workspace role whose levels an owner sets. Owners are not one:
// they may do everything.
type Role uint8

const (
	RoleAdmin Role = iota + 1
	RoleMember
)

var roleKeys = map[Role]string{RoleAdmin: "admin", RoleMember: "member"}

// Roles are the roles an owner sets, in the Roles page's order.
func Roles() []Role { return []Role{RoleAdmin, RoleMember} }

// Key is the role as the store keeps it; "" for none.
func (r Role) Key() string { return roleKeys[r] }

// ParseRole reads a role as the store keeps it.
func ParseRole(s string) (Role, error) {
	for r, key := range roleKeys {
		if key == s {
			return r, nil
		}
	}
	return 0, fmt.Errorf("access: unknown role %q", s)
}

// Default is what role does in area today, before an owner sets anything,
// and the most it may be given. An admin edits every area (hosted's
// workspace.*.manage permissions). A member asks the Analyst and Founder,
// and makes their own dashboards and agents, but only reads ontologies,
// connectors, use cases and settings: each of those areas' writes needs a
// permission a member lacks (host/local/permissions.go's table, which mirrors
// hosted's, and the package's tests hold the two to each other).
//
//	access.Default(access.RoleMember, access.AreaConnectors) // access.LevelView
func Default(role Role, area Area) Level {
	if role == RoleMember {
		switch area {
		case AreaOntologies, AreaConnectors, AreaUsage, AreaSettings:
			return LevelView
		}
	}
	return LevelEdit
}

// RoleArea is one cell of the Roles page: a role in an area.
type RoleArea struct {
	Role Role
	Area Area
}

// RolePermissions are the levels a workspace's owners set: a cell it has no
// entry for is at its Default. The zero value is every Default.
type RolePermissions map[RoleArea]Level

// Level is role's level in area.
func (p RolePermissions) Level(role Role, area Area) Level {
	if l, ok := p[RoleArea{role, area}]; ok {
		return l
	}
	return Default(role, area)
}

// Check refuses permissions naming a role, area or level outside the set,
// or a level above its cell's Default: a role is never given more than it
// does today.
func (p RolePermissions) Check() error {
	for cell, l := range p {
		switch {
		case cell.Role.Key() == "":
			return fmt.Errorf("access: no such role %d", cell.Role)
		case cell.Area.Key() == "":
			return fmt.Errorf("access: no such area %d", cell.Area)
		case l.Key() == "":
			return fmt.Errorf("access: no such level %d", l)
		case l > Default(cell.Role, cell.Area):
			return fmt.Errorf("%ss can be given at most %s in %s", cell.Role.Key(), Default(cell.Role, cell.Area).Key(), cell.Area.Key())
		}
	}
	return nil
}

// Changed are the entries that differ from their Default: what the store
// keeps. Every Default makes it empty.
func (p RolePermissions) Changed() RolePermissions {
	out := RolePermissions{}
	for cell, l := range p {
		if l != Default(cell.Role, cell.Area) {
			out[cell] = l
		}
	}
	return out
}

// Equal reports whether p and q put every cell at the same level.
func (p RolePermissions) Equal(q RolePermissions) bool {
	return maps.Equal(p.Changed(), q.Changed())
}

// need is how much of an area a method needs.
type need uint8

const (
	needFree need = iota
	needView
	needEdit
)

// Use is what a method needs of the caller's role: nothing (Free), View of
// any of some areas (ViewOf), or Edit of any of some areas (EditOf). The
// zero Use is Free.
type Use struct {
	need  need
	areas []Area
}

// Free needs nothing of a role.
func Free() Use { return Use{} }

// ViewOf needs at least View of one of areas: a read their pages share.
func ViewOf(areas ...Area) Use {
	if len(areas) == 0 {
		panic("access: ViewOf needs an area")
	}
	return Use{need: needView, areas: areas}
}

// EditOf needs Edit of one of areas: mostly one, or several for a change
// their pages share (Founder and agents ask the Analyst's questions).
func EditOf(areas ...Area) Use {
	if len(areas) == 0 {
		panic("access: EditOf needs an area")
	}
	return Use{need: needEdit, areas: areas}
}

// Areas are the areas the use needs, none for Free.
func (u Use) Areas() []Area { return slices.Clone(u.areas) }

// Edits reports whether the use needs Edit.
func (u Use) Edits() bool { return u.need == needEdit }

// Admits reports whether role, at p's levels, may make a call of use.
//
//	access.RolePermissions{}.Admits(access.RoleMember, access.EditOf(access.AreaConnectors)) // true: the front end decides
func (p RolePermissions) Admits(role Role, u Use) bool {
	switch u.need {
	case needView:
		return slices.ContainsFunc(u.areas, func(a Area) bool { return p.Level(role, a) >= LevelView })
	case needEdit:
		return slices.ContainsFunc(u.areas, func(a Area) bool { return p.Level(role, a) == LevelEdit })
	default:
		return true
	}
}

// UseOf is what method, a full gRPC method name, needs of a role: Free for
// a method the table doesn't name (none of Foundry's: the package's tests
// hold the table to every method).
func UseOf(method string) Use { return uses[method] }

// Areas some reads serve: ontologies' own pages and every page that picks
// an ontology or a load (Ask, Founder, dashboards, agents, use cases).
var ontologyReaders = []Area{AreaOntologies, AreaAnalyst, AreaFounder, AreaDashboards, AreaAgents, AreaUsage}

// uses names every method of FoundryService and FoundryEventsService, so a
// method added without a use fails the package's tests. The door's calls
// (event sources' sends, Slack's and the relay's requests, reminders, a
// public dashboard), a person's own Slack account and search sign-in, what
// a caller reads of its own access and of the roles, and what every page
// reads (the plan, the review badge, the Slack install) are Free.
var uses = map[string]Use{
	// Founder: a person's own threads.
	foundryv1.FoundryService_SendFoundryAgentMessage_FullMethodName:       EditOf(AreaFounder),
	foundryv1.FoundryService_ListFoundryAgentThreads_FullMethodName:       ViewOf(AreaFounder),
	foundryv1.FoundryService_GetFoundryAgentThread_FullMethodName:         ViewOf(AreaFounder),
	foundryv1.FoundryService_DeleteFoundryAgentThread_FullMethodName:      EditOf(AreaFounder),
	foundryv1.FoundryService_UpdateFoundryAgentThread_FullMethodName:      EditOf(AreaFounder),
	foundryv1.FoundryService_CreateFoundryAgentThreadGroup_FullMethodName: EditOf(AreaFounder),
	foundryv1.FoundryService_UpdateFoundryAgentThreadGroup_FullMethodName: EditOf(AreaFounder),
	foundryv1.FoundryService_DeleteFoundryAgentThreadGroup_FullMethodName: EditOf(AreaFounder),
	foundryv1.FoundryService_SetFoundryAgentThreadSettings_FullMethodName: EditOf(AreaFounder),
	foundryv1.FoundryService_ListFoundryAgentTurnEvents_FullMethodName:    ViewOf(AreaFounder),
	foundryv1.FoundryService_CancelFoundryAgentTurn_FullMethodName:        EditOf(AreaFounder),
	foundryv1.FoundryService_EditFoundryAgentTurn_FullMethodName:          EditOf(AreaFounder),
	foundryv1.FoundryService_ExecuteFoundryAgentAction_FullMethodName:     EditOf(AreaFounder),
	foundryv1.FoundryService_RefreshFoundryAgentAction_FullMethodName:     EditOf(AreaFounder),
	foundryv1.FoundryService_DismissFoundryAgentAction_FullMethodName:     EditOf(AreaFounder),
	foundryv1.FoundryService_GetFoundryGmailDraft_FullMethodName:          ViewOf(AreaFounder),
	foundryv1.FoundryService_SendFoundryGmailDraft_FullMethodName:         EditOf(AreaFounder),
	foundryv1.FoundryService_CloseFoundryGmailDraft_FullMethodName:        EditOf(AreaFounder),
	// Where Founder runs: Settings', read by Founder's page too.
	foundryv1.FoundryService_GetFoundryAgentRuntime_FullMethodName:        ViewOf(AreaSettings, AreaFounder),
	foundryv1.FoundryService_UpdateFoundryAgentRuntime_FullMethodName:     EditOf(AreaSettings),
	foundryv1.FoundryService_CreateFoundryAgentHostPairing_FullMethodName: EditOf(AreaSettings),
	foundryv1.FoundryService_RevokeFoundryAgentHost_FullMethodName:        EditOf(AreaSettings),

	// Settings › Access. A caller's own access is every page's.
	foundryv1.FoundryService_ListFoundryAccess_FullMethodName:          ViewOf(AreaSettings),
	foundryv1.FoundryService_SetFoundryAccessGrants_FullMethodName:     EditOf(AreaSettings),
	foundryv1.FoundryService_PreviewFoundryAccessChange_FullMethodName: ViewOf(AreaOntologies, AreaConnectors),
	foundryv1.FoundryService_GetMyFoundryAccess_FullMethodName:         Free(),
	foundryv1.FoundryService_ListFoundrySourceAudiences_FullMethodName: ViewOf(AreaSettings),
	foundryv1.FoundryService_SetFoundryMemberRestricted_FullMethodName: EditOf(AreaSettings),
	foundryv1.FoundryService_CreateFoundryTeam_FullMethodName:          EditOf(AreaSettings),
	foundryv1.FoundryService_UpdateFoundryTeam_FullMethodName:          EditOf(AreaSettings),
	foundryv1.FoundryService_DeleteFoundryTeam_FullMethodName:          EditOf(AreaSettings),
	// Settings › Roles: every member reads it, so the site hides what is
	// hidden; only owners set it (its handler checks).
	foundryv1.FoundryService_GetFoundryRolePermissions_FullMethodName: Free(),
	foundryv1.FoundryService_SetFoundryRolePermissions_FullMethodName: EditOf(AreaSettings),

	// Ontologies, versions, generations and loads. What picks an ontology
	// or a load reads them wherever it is.
	foundryv1.FoundryService_ListFoundryOntologies_FullMethodName:     ViewOf(ontologyReaders...),
	foundryv1.FoundryService_GetFoundryOntology_FullMethodName:        ViewOf(ontologyReaders...),
	foundryv1.FoundryService_CreateFoundryOntology_FullMethodName:     EditOf(AreaOntologies),
	foundryv1.FoundryService_UpdateFoundryOntology_FullMethodName:     EditOf(AreaOntologies),
	foundryv1.FoundryService_DeleteFoundryOntology_FullMethodName:     EditOf(AreaOntologies),
	foundryv1.FoundryService_GetCurrentOntologyVersion_FullMethodName: ViewOf(ontologyReaders...),
	foundryv1.FoundryService_GetOntologyVersion_FullMethodName:        ViewOf(ontologyReaders...),
	foundryv1.FoundryService_ListOntologyVersions_FullMethodName:      ViewOf(ontologyReaders...),
	foundryv1.FoundryService_CreateOntologyVersion_FullMethodName:     EditOf(AreaOntologies),
	foundryv1.FoundryService_SetCurrentOntologyVersion_FullMethodName: EditOf(AreaOntologies),
	foundryv1.FoundryService_ReviseOntologyVersion_FullMethodName:     EditOf(AreaOntologies),
	foundryv1.FoundryService_GenerateOntology_FullMethodName:          EditOf(AreaOntologies),
	foundryv1.FoundryService_AnswerOntologyGeneration_FullMethodName:  EditOf(AreaOntologies),
	foundryv1.FoundryService_CancelOntologyGeneration_FullMethodName:  EditOf(AreaOntologies),
	foundryv1.FoundryService_GetOntologyGeneration_FullMethodName:     ViewOf(AreaOntologies),
	foundryv1.FoundryService_ListOntologyGenerations_FullMethodName:   ViewOf(AreaOntologies),
	foundryv1.FoundryService_CreateFoundryLoad_FullMethodName:         EditOf(AreaOntologies),
	foundryv1.FoundryService_GetFoundryLoad_FullMethodName:            ViewOf(ontologyReaders...),
	foundryv1.FoundryService_ListFoundryLoads_FullMethodName:          ViewOf(ontologyReaders...),
	foundryv1.FoundryService_SetCurrentFoundryLoad_FullMethodName:     EditOf(AreaOntologies),
	foundryv1.FoundryService_DeleteFoundryLoad_FullMethodName:         EditOf(AreaOntologies),
	foundryv1.FoundryService_CancelFoundryLoad_FullMethodName:         EditOf(AreaOntologies),
	foundryv1.FoundryService_RetryFoundryLoad_FullMethodName:          EditOf(AreaOntologies),
	foundryv1.FoundryService_ReloadFoundryLoad_FullMethodName:         EditOf(AreaOntologies),
	foundryv1.FoundryService_StopFoundryLoadEnrichment_FullMethodName: EditOf(AreaOntologies),
	foundryv1.FoundryService_ResearchFoundryCompany_FullMethodName:    EditOf(AreaOntologies),
	foundryv1.FoundryService_DraftFoundryGoal_FullMethodName:          EditOf(AreaOntologies),
	foundryv1.FoundryService_ListFoundryHealFindings_FullMethodName:   ViewOf(AreaOntologies),
	foundryv1.FoundryService_DismissFoundryHealFinding_FullMethodName: EditOf(AreaOntologies),
	// Subgraph plans: a plan's drafts are the ontology's, as Generate's are.
	foundryv1.FoundryService_ProposeOntologyPlan_FullMethodName:      EditOf(AreaOntologies),
	foundryv1.FoundryService_ProposeOntologySubgraphs_FullMethodName: EditOf(AreaOntologies),
	foundryv1.FoundryService_CreateOntologyPlan_FullMethodName:       EditOf(AreaOntologies),
	foundryv1.FoundryService_GetOntologyPlan_FullMethodName:          ViewOf(AreaOntologies),
	foundryv1.FoundryService_UpdateOntologyPlan_FullMethodName:       EditOf(AreaOntologies),
	foundryv1.FoundryService_RunOntologyPlan_FullMethodName:          EditOf(AreaOntologies),
	foundryv1.FoundryService_VerifyOntologySubgraph_FullMethodName:   EditOf(AreaOntologies),
	foundryv1.FoundryService_AdviseOntologyPlan_FullMethodName:       EditOf(AreaOntologies),

	// Use cases: Usage. Recording a run is using one, as an agent does, not
	// changing the area.
	foundryv1.FoundryService_CreateFoundryWorkflow_FullMethodName:          EditOf(AreaUsage),
	foundryv1.FoundryService_ListFoundryWorkflows_FullMethodName:           ViewOf(AreaUsage),
	foundryv1.FoundryService_GetFoundryWorkflow_FullMethodName:             ViewOf(AreaUsage),
	foundryv1.FoundryService_DeleteFoundryWorkflow_FullMethodName:          EditOf(AreaUsage),
	foundryv1.FoundryService_StartFoundryWorkflowRun_FullMethodName:        ViewOf(AreaUsage),
	foundryv1.FoundryService_ListFoundryWorkflowRuns_FullMethodName:        ViewOf(AreaUsage),
	foundryv1.FoundryService_GetFoundryWorkflowRun_FullMethodName:          ViewOf(AreaUsage),
	foundryv1.FoundryService_FinishFoundryWorkflowRun_FullMethodName:       ViewOf(AreaUsage),
	foundryv1.FoundryService_ListFoundryWorkflowRunAccesses_FullMethodName: ViewOf(AreaUsage),
	foundryv1.FoundryService_GetFoundryWorkflowInsights_FullMethodName:     ViewOf(AreaUsage),
	foundryv1.FoundryService_AssessFoundryWorkflowRun_FullMethodName:       EditOf(AreaUsage),

	// Reading a load: the Explorer's derived facts and rule breaks,
	// dashboards' tiles, and Founder's and the Analyst's citations.
	// Agents' runs read it as Founder does.
	foundryv1.FoundryService_ReadFoundryGraph_FullMethodName: ViewOf(AreaOntologies, AreaAnalyst, AreaFounder, AreaDashboards, AreaAgents),
	// Analyst questions: Founder (helix_foundry_ask) and agents' runs ask
	// and read them too, through the same calls, and Founder's dock rates
	// the answers it shows.
	foundryv1.FoundryService_AskFoundryQuestion_FullMethodName:        EditOf(AreaAnalyst, AreaFounder, AreaAgents),
	foundryv1.FoundryService_GetFoundryQuestion_FullMethodName:        ViewOf(AreaAnalyst, AreaFounder, AreaDashboards, AreaAgents),
	foundryv1.FoundryService_ListFoundryQuestions_FullMethodName:      ViewOf(AreaAnalyst, AreaFounder, AreaAgents),
	foundryv1.FoundryService_ListFoundryQuestionEvents_FullMethodName: ViewOf(AreaAnalyst, AreaFounder, AreaAgents),
	foundryv1.FoundryService_CancelFoundryQuestion_FullMethodName:     EditOf(AreaAnalyst),
	foundryv1.FoundryService_RateFoundryQuestion_FullMethodName:       EditOf(AreaAnalyst, AreaFounder),

	// Reviews: an ontology's. Drawing spot checks picks the same ones for
	// everyone, once, so it reads.
	foundryv1.FoundryService_ListFoundryReviewDecisions_FullMethodName:  ViewOf(AreaOntologies),
	foundryv1.FoundryService_ListFoundryReviews_FullMethodName:          ViewOf(AreaOntologies),
	foundryv1.FoundryService_SettleFoundryReview_FullMethodName:         EditOf(AreaOntologies),
	foundryv1.FoundryService_BatchSettleFoundryReviews_FullMethodName:   EditOf(AreaOntologies),
	foundryv1.FoundryService_DeleteFoundryReviewDecision_FullMethodName: EditOf(AreaOntologies),
	foundryv1.FoundryService_SettleFoundryReviewLabel_FullMethodName:    EditOf(AreaOntologies),
	foundryv1.FoundryService_ListFoundryReviewLabels_FullMethodName:     ViewOf(AreaOntologies),
	foundryv1.FoundryService_ListFoundryReviewCards_FullMethodName:      ViewOf(AreaOntologies),
	foundryv1.FoundryService_ListFoundryReviewSpotChecks_FullMethodName: ViewOf(AreaOntologies),
	foundryv1.FoundryService_DrawFoundryReviewSpotChecks_FullMethodName: ViewOf(AreaOntologies),
	// The sidebar's review badge, on every page.
	foundryv1.FoundryService_GetFoundryReviewSummary_FullMethodName: Free(),

	// Documents and their sets: Connectors', read by ontologies' pages too.
	foundryv1.FoundryService_ListFoundryDocuments_FullMethodName:                  ViewOf(AreaConnectors, AreaOntologies),
	foundryv1.FoundryService_GetFoundryDocument_FullMethodName:                    ViewOf(AreaConnectors, AreaOntologies),
	foundryv1.FoundryService_GetFoundryDocumentContent_FullMethodName:             ViewOf(AreaConnectors, AreaOntologies),
	foundryv1.FoundryService_GetFoundryDocumentBytes_FullMethodName:               ViewOf(AreaConnectors, AreaOntologies),
	foundryv1.FoundryService_CreateFoundryDocument_FullMethodName:                 EditOf(AreaConnectors),
	foundryv1.FoundryService_CompleteFoundryDocumentUpload_FullMethodName:         EditOf(AreaConnectors),
	foundryv1.FoundryService_UpdateFoundryDocument_FullMethodName:                 EditOf(AreaConnectors),
	foundryv1.FoundryService_MoveFoundryDocument_FullMethodName:                   EditOf(AreaConnectors),
	foundryv1.FoundryService_GetFoundryDeepReadQuote_FullMethodName:               ViewOf(AreaConnectors),
	foundryv1.FoundryService_StartFoundryDeepRead_FullMethodName:                  EditOf(AreaConnectors),
	foundryv1.FoundryService_DeleteFoundryDocument_FullMethodName:                 EditOf(AreaConnectors),
	foundryv1.FoundryService_ListFoundryDocumentSets_FullMethodName:               ViewOf(AreaConnectors, AreaOntologies),
	foundryv1.FoundryService_CreateFoundryDocumentSet_FullMethodName:              EditOf(AreaConnectors),
	foundryv1.FoundryService_UpdateFoundryDocumentSet_FullMethodName:              EditOf(AreaConnectors),
	foundryv1.FoundryService_DeleteFoundryDocumentSet_FullMethodName:              EditOf(AreaConnectors),
	foundryv1.FoundryService_ListFoundryOntologyDocuments_FullMethodName:          ViewOf(AreaOntologies),
	foundryv1.FoundryService_GetFoundryOntologyDocument_FullMethodName:            ViewOf(AreaOntologies),
	foundryv1.FoundryService_CreateFoundryOntologyDocument_FullMethodName:         EditOf(AreaConnectors),
	foundryv1.FoundryService_CompleteFoundryOntologyDocumentUpload_FullMethodName: EditOf(AreaConnectors),
	foundryv1.FoundryService_MoveFoundryOntologyDocument_FullMethodName:           EditOf(AreaConnectors),
	foundryv1.FoundryService_DeleteFoundryOntologyDocument_FullMethodName:         EditOf(AreaConnectors),
	foundryv1.FoundryService_ListFoundryOntologyDocumentSets_FullMethodName:       ViewOf(AreaConnectors, AreaOntologies),
	foundryv1.FoundryService_CreateFoundryOntologyDocumentSet_FullMethodName:      EditOf(AreaConnectors),
	foundryv1.FoundryService_UpdateFoundryOntologyDocumentSet_FullMethodName:      EditOf(AreaConnectors),
	foundryv1.FoundryService_DeleteFoundryOntologyDocumentSet_FullMethodName:      EditOf(AreaConnectors),
	foundryv1.FoundryService_GetFoundryDataLayout_FullMethodName:                  ViewOf(AreaConnectors),
	foundryv1.FoundryService_PutFoundryDataLayout_FullMethodName:                  EditOf(AreaConnectors),

	// Connectors, their syncs and sign-ins, and API sources. Ontologies'
	// pages name their sources from the connectors.
	foundryv1.FoundryService_ListConnectorKinds_FullMethodName:            ViewOf(AreaConnectors, AreaOntologies),
	foundryv1.FoundryService_ListConnectors_FullMethodName:                ViewOf(AreaConnectors, AreaOntologies),
	foundryv1.FoundryService_GetConnector_FullMethodName:                  ViewOf(AreaConnectors, AreaOntologies),
	foundryv1.FoundryService_TestConnector_FullMethodName:                 EditOf(AreaConnectors),
	foundryv1.FoundryService_CreateConnector_FullMethodName:               EditOf(AreaConnectors),
	foundryv1.FoundryService_UpdateConnector_FullMethodName:               EditOf(AreaConnectors),
	foundryv1.FoundryService_DeleteConnector_FullMethodName:               EditOf(AreaConnectors),
	foundryv1.FoundryService_SyncConnector_FullMethodName:                 EditOf(AreaConnectors),
	foundryv1.FoundryService_GetConnectorSync_FullMethodName:              ViewOf(AreaConnectors),
	foundryv1.FoundryService_CancelConnectorSync_FullMethodName:           EditOf(AreaConnectors),
	foundryv1.FoundryService_ListConnectorSyncs_FullMethodName:            ViewOf(AreaConnectors),
	foundryv1.FoundryService_StartConnectorSignIn_FullMethodName:          EditOf(AreaConnectors),
	foundryv1.FoundryService_GetConnectorSignIn_FullMethodName:            ViewOf(AreaConnectors),
	foundryv1.FoundryService_AuthorizeConnectorSignIn_FullMethodName:      EditOf(AreaConnectors),
	foundryv1.FoundryService_FinishConnectorSignIn_FullMethodName:         EditOf(AreaConnectors),
	foundryv1.FoundryService_CreateFoundryEventSourceToken_FullMethodName: EditOf(AreaConnectors),
	foundryv1.FoundryService_RevokeFoundryEventSourceToken_FullMethodName: EditOf(AreaConnectors),
	foundryv1.FoundryService_ListFoundryEventSourceTokens_FullMethodName:  ViewOf(AreaConnectors),
	foundryv1.FoundryService_ListFoundryEventBatches_FullMethodName:       ViewOf(AreaConnectors),
	foundryv1.FoundryService_ListFoundryEventPieces_FullMethodName:        ViewOf(AreaConnectors),
	// The door's: senders, tokens and the gateway, of no member.
	foundryv1.FoundryEventsService_SendFoundryEvents_FullMethodName:               Free(),
	foundryv1.FoundryEventsService_ValidateFoundryEventSourceToken_FullMethodName: Free(),
	foundryv1.FoundryEventsService_CallFoundryGateway_FullMethodName:              Free(),
	foundryv1.FoundryEventsService_CreateFoundryReminder_FullMethodName:           Free(),
	foundryv1.FoundryEventsService_StopFoundryReminders_FullMethodName:            Free(),

	// Dashboards. A preview reads a tile before it is added.
	foundryv1.FoundryService_ListFoundryDashboards_FullMethodName:             ViewOf(AreaDashboards),
	foundryv1.FoundryService_GetFoundryDashboard_FullMethodName:               ViewOf(AreaDashboards),
	foundryv1.FoundryService_CreateFoundryDashboard_FullMethodName:            EditOf(AreaDashboards),
	foundryv1.FoundryService_UpdateFoundryDashboard_FullMethodName:            EditOf(AreaDashboards),
	foundryv1.FoundryService_DeleteFoundryDashboard_FullMethodName:            EditOf(AreaDashboards),
	foundryv1.FoundryService_PinFoundryDashboard_FullMethodName:               EditOf(AreaDashboards),
	foundryv1.FoundryService_AddFoundryDashboardQuestionVisual_FullMethodName: EditOf(AreaDashboards),
	foundryv1.FoundryService_PreviewFoundryDashboardTile_FullMethodName:       ViewOf(AreaDashboards),
	foundryv1.FoundryService_PublishFoundryDashboard_FullMethodName:           EditOf(AreaDashboards),
	foundryv1.FoundryService_UnpublishFoundryDashboard_FullMethodName:         EditOf(AreaDashboards),
	foundryv1.FoundryEventsService_GetSharedFoundryDashboard_FullMethodName:   Free(),
	foundryv1.FoundryService_GetFoundryDashboardSettings_FullMethodName:       ViewOf(AreaSettings, AreaDashboards),
	foundryv1.FoundryService_UpdateFoundryDashboardSettings_FullMethodName:    EditOf(AreaSettings),

	// How answers read: Settings', and every answer's.
	foundryv1.FoundryService_GetFoundryAnswerSettings_FullMethodName:    ViewOf(AreaSettings, AreaAnalyst, AreaFounder),
	foundryv1.FoundryService_UpdateFoundryAnswerSettings_FullMethodName: EditOf(AreaSettings),

	// Agents (automations).
	foundryv1.FoundryService_ListFoundryAutomations_FullMethodName:           ViewOf(AreaAgents),
	foundryv1.FoundryService_GetFoundryAutomation_FullMethodName:             ViewOf(AreaAgents),
	foundryv1.FoundryService_CreateFoundryAutomation_FullMethodName:          EditOf(AreaAgents),
	foundryv1.FoundryService_UpdateFoundryAutomation_FullMethodName:          EditOf(AreaAgents),
	foundryv1.FoundryService_DeleteFoundryAutomation_FullMethodName:          EditOf(AreaAgents),
	foundryv1.FoundryService_ApproveFoundryAutomation_FullMethodName:         EditOf(AreaAgents),
	foundryv1.FoundryService_PauseFoundryAutomation_FullMethodName:           EditOf(AreaAgents),
	foundryv1.FoundryService_ResumeFoundryAutomation_FullMethodName:          EditOf(AreaAgents),
	foundryv1.FoundryService_RunFoundryAutomation_FullMethodName:             EditOf(AreaAgents),
	foundryv1.FoundryService_ListFoundryAutomationRuns_FullMethodName:        ViewOf(AreaAgents),
	foundryv1.FoundryService_GetFoundryAutomationRun_FullMethodName:          ViewOf(AreaAgents),
	foundryv1.FoundryService_CancelFoundryAutomationRun_FullMethodName:       EditOf(AreaAgents),
	foundryv1.FoundryService_ListFoundryAutomationSuggestions_FullMethodName: ViewOf(AreaAgents),

	// The workspace's settings, plan and spend. Whether a model is set up
	// gates every page that runs one; the plan is every page's.
	foundryv1.FoundryService_GetFoundryAI_FullMethodName:             ViewOf(AreaSettings),
	foundryv1.FoundryService_UpdateFoundryAI_FullMethodName:          EditOf(AreaSettings),
	foundryv1.FoundryService_DetectFoundryAIDefault_FullMethodName:   EditOf(AreaSettings),
	foundryv1.FoundryService_ListFoundryOllamaModels_FullMethodName:  ViewOf(AreaSettings),
	foundryv1.FoundryService_GetFoundryEnrichment_FullMethodName:     ViewOf(AreaSettings, AreaOntologies),
	foundryv1.FoundryService_UpdateFoundryEnrichment_FullMethodName:  EditOf(AreaSettings),
	foundryv1.FoundryService_GetFoundryPlan_FullMethodName:           Free(),
	foundryv1.FoundryService_ListFoundryPlans_FullMethodName:         Free(),
	foundryv1.FoundryService_CreateFoundryProCheckout_FullMethodName: EditOf(AreaSettings),
	foundryv1.FoundryService_CancelFoundryPro_FullMethodName:         EditOf(AreaSettings),
	foundryv1.FoundryService_ResumeFoundryPro_FullMethodName:         EditOf(AreaSettings),
	foundryv1.FoundryService_GetFoundryUsage_FullMethodName:          ViewOf(AreaUsage),
	foundryv1.FoundryService_ListFoundryAuditEvents_FullMethodName:   ViewOf(AreaSettings),
	foundryv1.FoundryService_ExportFoundryAuditEvents_FullMethodName: ViewOf(AreaSettings),

	// Founder in Slack (the Connectors section's Slack page): the install
	// is the workspace's; a person's own link and search sign-in are theirs.
	foundryv1.FoundryService_GetFoundrySlack_FullMethodName:                  Free(),
	foundryv1.FoundryService_StartFoundrySlackInstall_FullMethodName:         EditOf(AreaConnectors),
	foundryv1.FoundryService_FinishFoundrySlackInstall_FullMethodName:        EditOf(AreaConnectors),
	foundryv1.FoundryService_DisconnectFoundrySlack_FullMethodName:           EditOf(AreaConnectors),
	foundryv1.FoundryService_UpdateFoundrySlack_FullMethodName:               EditOf(AreaConnectors),
	foundryv1.FoundryService_ListFoundrySlackLinks_FullMethodName:            ViewOf(AreaConnectors),
	foundryv1.FoundryService_PreviewFoundrySlackLink_FullMethodName:          Free(),
	foundryv1.FoundryService_CreateFoundrySlackLink_FullMethodName:           Free(),
	foundryv1.FoundryService_DeleteFoundrySlackLink_FullMethodName:           Free(),
	foundryv1.FoundryService_GetFoundrySlackUserSearch_FullMethodName:        Free(),
	foundryv1.FoundryService_StartFoundrySlackUserSearch_FullMethodName:      Free(),
	foundryv1.FoundryService_FinishFoundrySlackUserSearch_FullMethodName:     Free(),
	foundryv1.FoundryService_DeleteFoundrySlackUserSearch_FullMethodName:     Free(),
	foundryv1.FoundryService_GetFoundryGmail_FullMethodName:                  Free(),
	foundryv1.FoundryService_StartFoundryGmail_FullMethodName:                Free(),
	foundryv1.FoundryService_FinishFoundryGmail_FullMethodName:               Free(),
	foundryv1.FoundryService_DeleteFoundryGmail_FullMethodName:               Free(),
	foundryv1.FoundryEventsService_ReceiveSlackRequest_FullMethodName:        Free(),
	foundryv1.FoundryEventsService_RecordFoundrySlackFeedGaps_FullMethodName: Free(),
	foundryv1.FoundryService_SetFoundrySlackAccess_FullMethodName:            EditOf(AreaConnectors),
	// Slack through Helix's relay: the Slack page's too; its door's calls
	// are of no member.
	foundryv1.FoundryService_GetFoundryRelay_FullMethodName:                     ViewOf(AreaConnectors),
	foundryv1.FoundryService_StartFoundryRelayLink_FullMethodName:               EditOf(AreaConnectors),
	foundryv1.FoundryService_CompleteFoundryRelayLink_FullMethodName:            EditOf(AreaConnectors),
	foundryv1.FoundryService_UpdateFoundryRelay_FullMethodName:                  EditOf(AreaConnectors),
	foundryv1.FoundryService_UnlinkFoundryRelay_FullMethodName:                  EditOf(AreaConnectors),
	foundryv1.FoundryService_AuthorizeFoundryRelayLink_FullMethodName:           EditOf(AreaConnectors),
	foundryv1.FoundryService_ListFoundryRelayLinks_FullMethodName:               ViewOf(AreaConnectors),
	foundryv1.FoundryService_RevokeFoundryRelayLink_FullMethodName:              EditOf(AreaConnectors),
	foundryv1.FoundryEventsService_ValidateFoundryRelayToken_FullMethodName:     Free(),
	foundryv1.FoundryEventsService_RedeemFoundryRelayCode_FullMethodName:        Free(),
	foundryv1.FoundryEventsService_ClaimFoundryRelayDeliveries_FullMethodName:   Free(),
	foundryv1.FoundryEventsService_CallSlackForRelay_FullMethodName:             Free(),
	foundryv1.FoundryEventsService_StartFoundryRelaySlackInstall_FullMethodName: Free(),
	foundryv1.FoundryEventsService_RevokeFoundryRelayToken_FullMethodName:       Free(),
}
