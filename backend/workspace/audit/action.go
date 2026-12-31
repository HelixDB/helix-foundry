package audit

// Action is what an audit event records: one value per kind of change. Its
// key is stored and pins its proto value (FOUNDRY_AUDIT_ACTION_ and the key
// in capitals), so values are only ever appended, in the order of the API
// they come from: FoundryService's changes, then a local install's
// directory, then the changes workers make on their own (System), then the
// changes only a host records (Host).
type Action uint16

// The actions. ActionUnspecified is none: a key this release doesn't know.
const (
	ActionUnspecified Action = iota

	// FoundryService: a change made through Foundry's API.
	ActionPlanCheckoutStarted
	ActionPlanCancelled
	ActionPlanResumed
	ActionConnectorCreated
	ActionConnectorUpdated
	ActionConnectorDeleted
	ActionConnectorSyncStarted
	ActionConnectorSignInStarted
	ActionConnectorSignInAuthorized
	ActionConnectorSignInFinished
	ActionEventSourceTokenCreated
	ActionEventSourceTokenRevoked
	ActionDocumentUploadStarted
	ActionDocumentRenamed
	ActionDocumentDeleted
	ActionDocumentUploaded
	ActionDocumentMoved
	ActionDocumentSetCreated
	ActionDocumentSetUpdated
	ActionDocumentSetDeleted
	ActionDataLayoutUpdated
	ActionOntologyCreated
	ActionOntologyDeleted
	ActionOntologyUpdated
	ActionOntologyVersionCreated
	ActionOntologyVersionMadeCurrent
	ActionOntologyRevisionStarted
	ActionOntologyGenerationStarted
	ActionOntologyGenerationAnswered
	ActionOntologyGenerationCancelled
	ActionReviewSettled
	ActionReviewsSettled
	ActionReviewDecisionDeleted
	ActionReviewLabelSaved
	ActionReviewSpotChecksDrawn
	ActionHealFindingDismissed
	ActionWorkflowCreated
	ActionWorkflowDeleted
	ActionWorkflowRunStarted
	ActionWorkflowRunFinished
	ActionWorkflowRunAssessed
	ActionLoadStarted
	ActionLoadMadeCurrent
	ActionLoadDeleted
	ActionLoadCancelled
	ActionLoadEnrichmentStopped
	ActionQuestionAsked
	ActionQuestionCancelled
	ActionQuestionRated
	ActionFounderMessageSent
	ActionFounderThreadDeleted
	ActionFounderTurnCancelled
	ActionFounderTurnEdited
	ActionFounderActionExecuted
	ActionFounderActionRefreshed
	ActionFounderActionDismissed
	ActionFounderRuntimeUpdated
	ActionAgentHostPairingCreated
	ActionAgentHostRevoked
	ActionDashboardCreated
	ActionDashboardUpdated
	ActionDashboardDeleted
	ActionDashboardPinned
	ActionDashboardVisualAdded
	ActionDashboardPublished
	ActionDashboardUnpublished
	ActionPublicLinksUpdated
	ActionAutomationCreated
	ActionAutomationUpdated
	ActionAutomationDeleted
	ActionAutomationApproved
	ActionAutomationPaused
	ActionAutomationResumed
	ActionAutomationRunStarted
	ActionAutomationRunCancelled
	ActionEnrichmentUpdated
	ActionAISettingsUpdated
	ActionAnswerSettingsUpdated
	ActionAccessGrantsSet
	ActionMemberRestrictionSet
	ActionTeamCreated
	ActionTeamUpdated
	ActionTeamDeleted
	ActionSlackInstallStarted
	ActionSlackInstalled
	ActionSlackDisconnected
	ActionSlackSettingsUpdated
	ActionSlackLinkCreated
	ActionSlackLinkDeleted
	ActionSlackAccessSet
	ActionSlackUserSearchStarted
	ActionSlackUserSearchConnected
	ActionSlackUserSearchDisconnected
	ActionRelayLinkStarted
	ActionRelayLinked
	ActionRelayUpdated
	ActionRelayUnlinked
	ActionRelayLinkAuthorized
	ActionRelayLinkRevoked
	ActionAuditLogExported

	// DirectoryService: a change to a local or team install's directory.
	ActionWorkspaceCreated
	ActionProjectCreated
	ActionDatabaseCreated
	ActionAgentKeyCreated
	ActionAgentKeyRevoked
	ActionMemberInvited
	ActionInvitationRevoked
	ActionMemberRemoved
	ActionMemberRoleChanged

	// System: a change a worker made on its own (Action.System).
	ActionConnectorSyncsScheduled
	ActionConnectorAccountBroken
	ActionOntologyRefreshQueued
	ActionLoadEnded
	ActionGenerationEnded
	ActionLoadRetentionDeleted
	ActionAutomationRunTriggered
	ActionAutomationsPausedOwnerLeft
	ActionSlackUninstalled
	ActionAgentHostPaired

	// Host: a change made through a route of the host's own that Foundry's
	// API doesn't serve, which the host records (api.RecordHostChange).
	ActionAgentKeyUpdated

	// FoundryService again: actions added since, appended.
	ActionRolePermissionsSet
	ActionConnectorSyncCancelled
	ActionDocumentDeepReadStarted
	ActionOntologyPlanCreated
	ActionOntologyPlanUpdated
	ActionOntologyPlanRun
	ActionOntologySubgraphVerified
	ActionLoadReloaded
	ActionLoadRetried
	ActionGmailConnectStarted
	ActionGmailConnected
	ActionGmailDisconnected
	ActionGmailSendPressed

	actionCount
)

// recorder is what records an action's changes.
type recorder uint8

const (
	// byAPI: Foundry's API, as its calls succeed (a local install's
	// directory's too), or a host for its own route of the same change.
	byAPI recorder = iota
	// byWorker: a worker, for a change it made on its own (System).
	byWorker
	// byHost: only a host, for a change made through a route of its own.
	byHost
)

type actionSpec struct {
	key  string
	area Area
	by   recorder
	// label is the action in English, which free-text search matches.
	label string
}

var actionSpecs = [...]actionSpec{
	ActionUnspecified:                 {},
	ActionPlanCheckoutStarted:         {"plan_checkout_started", AreaBilling, byAPI, "Started a plan checkout"},
	ActionPlanCancelled:               {"plan_cancelled", AreaBilling, byAPI, "Cancelled the plan"},
	ActionPlanResumed:                 {"plan_resumed", AreaBilling, byAPI, "Resumed the plan"},
	ActionConnectorCreated:            {"connector_created", AreaConnectors, byAPI, "Created a connection"},
	ActionConnectorUpdated:            {"connector_updated", AreaConnectors, byAPI, "Updated a connection"},
	ActionConnectorDeleted:            {"connector_deleted", AreaConnectors, byAPI, "Deleted a connection"},
	ActionConnectorSyncStarted:        {"connector_sync_started", AreaConnectors, byAPI, "Started a sync"},
	ActionConnectorSignInStarted:      {"connector_sign_in_started", AreaConnectors, byAPI, "Started a connection sign-in"},
	ActionConnectorSignInAuthorized:   {"connector_sign_in_authorized", AreaConnectors, byAPI, "Authorized a connection sign-in"},
	ActionConnectorSignInFinished:     {"connector_sign_in_finished", AreaConnectors, byAPI, "Finished a connection sign-in"},
	ActionEventSourceTokenCreated:     {"event_source_token_created", AreaConnectors, byAPI, "Created an API source send token"},
	ActionEventSourceTokenRevoked:     {"event_source_token_revoked", AreaConnectors, byAPI, "Revoked an API source send token"},
	ActionDocumentUploadStarted:       {"document_upload_started", AreaDocuments, byAPI, "Started a document upload"},
	ActionDocumentRenamed:             {"document_renamed", AreaDocuments, byAPI, "Renamed a document"},
	ActionDocumentDeleted:             {"document_deleted", AreaDocuments, byAPI, "Deleted a document"},
	ActionDocumentUploaded:            {"document_uploaded", AreaDocuments, byAPI, "Uploaded a document"},
	ActionDocumentMoved:               {"document_moved", AreaDocuments, byAPI, "Moved a document"},
	ActionDocumentSetCreated:          {"document_set_created", AreaDocuments, byAPI, "Created a document set"},
	ActionDocumentSetUpdated:          {"document_set_updated", AreaDocuments, byAPI, "Updated a document set"},
	ActionDocumentSetDeleted:          {"document_set_deleted", AreaDocuments, byAPI, "Deleted a document set"},
	ActionDataLayoutUpdated:           {"data_layout_updated", AreaConnectors, byAPI, "Rearranged the Data explorer"},
	ActionOntologyCreated:             {"ontology_created", AreaOntology, byAPI, "Created an ontology"},
	ActionOntologyDeleted:             {"ontology_deleted", AreaOntology, byAPI, "Deleted an ontology"},
	ActionOntologyUpdated:             {"ontology_updated", AreaOntology, byAPI, "Updated an ontology"},
	ActionOntologyVersionCreated:      {"ontology_version_created", AreaOntology, byAPI, "Created an ontology version"},
	ActionOntologyVersionMadeCurrent:  {"ontology_version_made_current", AreaOntology, byAPI, "Made an ontology version current"},
	ActionOntologyRevisionStarted:     {"ontology_revision_started", AreaOntology, byAPI, "Started a revision"},
	ActionOntologyGenerationStarted:   {"ontology_generation_started", AreaOntology, byAPI, "Started a generation"},
	ActionOntologyGenerationAnswered:  {"ontology_generation_answered", AreaOntology, byAPI, "Answered a generation’s questions"},
	ActionOntologyGenerationCancelled: {"ontology_generation_cancelled", AreaOntology, byAPI, "Cancelled a generation"},
	ActionReviewSettled:               {"review_settled", AreaReviews, byAPI, "Settled a review"},
	ActionReviewsSettled:              {"reviews_settled", AreaReviews, byAPI, "Settled reviews"},
	ActionReviewDecisionDeleted:       {"review_decision_deleted", AreaReviews, byAPI, "Removed a review decision"},
	ActionReviewLabelSaved:            {"review_label_saved", AreaReviews, byAPI, "Labelled a review"},
	ActionReviewSpotChecksDrawn:       {"review_spot_checks_drawn", AreaReviews, byAPI, "Drew spot checks"},
	ActionHealFindingDismissed:        {"heal_finding_dismissed", AreaReviews, byAPI, "Dismissed a finding"},
	ActionWorkflowCreated:             {"workflow_created", AreaWorkflows, byAPI, "Created a use case"},
	ActionWorkflowDeleted:             {"workflow_deleted", AreaWorkflows, byAPI, "Deleted a use case"},
	ActionWorkflowRunStarted:          {"workflow_run_started", AreaWorkflows, byAPI, "Started a use case run"},
	ActionWorkflowRunFinished:         {"workflow_run_finished", AreaWorkflows, byAPI, "Finished a use case run"},
	ActionWorkflowRunAssessed:         {"workflow_run_assessed", AreaWorkflows, byAPI, "Assessed a use case run"},
	ActionLoadStarted:                 {"load_started", AreaOntology, byAPI, "Started a load"},
	ActionLoadMadeCurrent:             {"load_made_current", AreaOntology, byAPI, "Made a load current"},
	ActionLoadDeleted:                 {"load_deleted", AreaOntology, byAPI, "Deleted a load"},
	ActionLoadCancelled:               {"load_cancelled", AreaOntology, byAPI, "Cancelled a load"},
	ActionLoadEnrichmentStopped:       {"load_enrichment_stopped", AreaOntology, byAPI, "Stopped a load’s People enrichment"},
	ActionQuestionAsked:               {"question_asked", AreaAnalyst, byAPI, "Asked a question"},
	ActionQuestionCancelled:           {"question_cancelled", AreaAnalyst, byAPI, "Cancelled a question"},
	ActionQuestionRated:               {"question_rated", AreaAnalyst, byAPI, "Rated an answer"},
	ActionFounderMessageSent:          {"founder_message_sent", AreaFounder, byAPI, "Sent Founder a message"},
	ActionFounderThreadDeleted:        {"founder_thread_deleted", AreaFounder, byAPI, "Deleted a Founder thread"},
	ActionFounderTurnCancelled:        {"founder_turn_cancelled", AreaFounder, byAPI, "Cancelled a Founder turn"},
	ActionFounderTurnEdited:           {"founder_turn_edited", AreaFounder, byAPI, "Edited a Founder turn"},
	ActionFounderActionExecuted:       {"founder_action_executed", AreaFounder, byAPI, "Ran a Founder action"},
	ActionFounderActionRefreshed:      {"founder_action_refreshed", AreaFounder, byAPI, "Refreshed a Founder action"},
	ActionFounderActionDismissed:      {"founder_action_dismissed", AreaFounder, byAPI, "Dismissed a Founder action"},
	ActionFounderRuntimeUpdated:       {"founder_runtime_updated", AreaFounder, byAPI, "Changed where Founder runs"},
	ActionAgentHostPairingCreated:     {"agent_host_pairing_created", AreaFounder, byAPI, "Started pairing a Founder helper"},
	ActionAgentHostRevoked:            {"agent_host_revoked", AreaFounder, byAPI, "Revoked a Founder helper"},
	ActionDashboardCreated:            {"dashboard_created", AreaDashboards, byAPI, "Created a dashboard"},
	ActionDashboardUpdated:            {"dashboard_updated", AreaDashboards, byAPI, "Updated a dashboard"},
	ActionDashboardDeleted:            {"dashboard_deleted", AreaDashboards, byAPI, "Deleted a dashboard"},
	ActionDashboardPinned:             {"dashboard_pinned", AreaDashboards, byAPI, "Pinned or unpinned a dashboard"},
	ActionDashboardVisualAdded:        {"dashboard_visual_added", AreaDashboards, byAPI, "Added an answer’s visual to a dashboard"},
	ActionDashboardPublished:          {"dashboard_published", AreaDashboards, byAPI, "Published a dashboard link"},
	ActionDashboardUnpublished:        {"dashboard_unpublished", AreaDashboards, byAPI, "Unpublished a dashboard link"},
	ActionPublicLinksUpdated:          {"public_links_updated", AreaSettings, byAPI, "Changed public dashboard links"},
	ActionAutomationCreated:           {"automation_created", AreaAutomations, byAPI, "Created an agent"},
	ActionAutomationUpdated:           {"automation_updated", AreaAutomations, byAPI, "Updated an agent"},
	ActionAutomationDeleted:           {"automation_deleted", AreaAutomations, byAPI, "Deleted an agent"},
	ActionAutomationApproved:          {"automation_approved", AreaAutomations, byAPI, "Approved an agent"},
	ActionAutomationPaused:            {"automation_paused", AreaAutomations, byAPI, "Paused an agent"},
	ActionAutomationResumed:           {"automation_resumed", AreaAutomations, byAPI, "Resumed an agent"},
	ActionAutomationRunStarted:        {"automation_run_started", AreaAutomations, byAPI, "Ran an agent"},
	ActionAutomationRunCancelled:      {"automation_run_cancelled", AreaAutomations, byAPI, "Cancelled an agent run"},
	ActionEnrichmentUpdated:           {"enrichment_updated", AreaSettings, byAPI, "Changed People enrichment"},
	ActionAISettingsUpdated:           {"ai_settings_updated", AreaSettings, byAPI, "Changed AI models"},
	ActionAnswerSettingsUpdated:       {"answer_settings_updated", AreaSettings, byAPI, "Changed how answers read"},
	ActionAccessGrantsSet:             {"access_grants_set", AreaAccess, byAPI, "Changed source grants"},
	ActionMemberRestrictionSet:        {"member_restriction_set", AreaAccess, byAPI, "Changed a member’s restriction"},
	ActionTeamCreated:                 {"team_created", AreaAccess, byAPI, "Created a team"},
	ActionTeamUpdated:                 {"team_updated", AreaAccess, byAPI, "Updated a team"},
	ActionTeamDeleted:                 {"team_deleted", AreaAccess, byAPI, "Deleted a team"},
	ActionSlackInstallStarted:         {"slack_install_started", AreaSlack, byAPI, "Started adding Slack"},
	ActionSlackInstalled:              {"slack_installed", AreaSlack, byAPI, "Added Slack"},
	ActionSlackDisconnected:           {"slack_disconnected", AreaSlack, byAPI, "Disconnected Slack"},
	ActionSlackSettingsUpdated:        {"slack_settings_updated", AreaSlack, byAPI, "Changed Slack settings"},
	ActionSlackLinkCreated:            {"slack_link_created", AreaSlack, byAPI, "Linked a Slack account"},
	ActionSlackLinkDeleted:            {"slack_link_deleted", AreaSlack, byAPI, "Unlinked a Slack account"},
	ActionSlackAccessSet:              {"slack_access_set", AreaSlack, byAPI, "Changed a Slack account’s access"},
	ActionSlackUserSearchStarted:      {"slack_user_search_started", AreaSlack, byAPI, "Started connecting Slack search"},
	ActionSlackUserSearchConnected:    {"slack_user_search_connected", AreaSlack, byAPI, "Connected Slack search"},
	ActionSlackUserSearchDisconnected: {"slack_user_search_disconnected", AreaSlack, byAPI, "Disconnected Slack search"},
	ActionRelayLinkStarted:            {"relay_link_started", AreaSlack, byAPI, "Started linking Slack through Helix"},
	ActionRelayLinked:                 {"relay_linked", AreaSlack, byAPI, "Linked Slack through Helix"},
	ActionRelayUpdated:                {"relay_updated", AreaSlack, byAPI, "Changed the Slack relay"},
	ActionRelayUnlinked:               {"relay_unlinked", AreaSlack, byAPI, "Unlinked the Slack relay"},
	ActionRelayLinkAuthorized:         {"relay_link_authorized", AreaSlack, byAPI, "Authorized a local install’s Slack link"},
	ActionRelayLinkRevoked:            {"relay_link_revoked", AreaSlack, byAPI, "Revoked a local install’s Slack link"},
	ActionAuditLogExported:            {"audit_log_exported", AreaAudit, byAPI, "Exported the audit log"},
	ActionWorkspaceCreated:            {"workspace_created", AreaWorkspace, byAPI, "Created a workspace"},
	ActionProjectCreated:              {"project_created", AreaWorkspace, byAPI, "Created a project"},
	ActionDatabaseCreated:             {"database_created", AreaWorkspace, byAPI, "Created a database"},
	ActionAgentKeyCreated:             {"agent_key_created", AreaAccess, byAPI, "Created an agent key"},
	ActionAgentKeyRevoked:             {"agent_key_revoked", AreaAccess, byAPI, "Revoked an agent key"},
	ActionMemberInvited:               {"member_invited", AreaAccess, byAPI, "Invited a member"},
	ActionInvitationRevoked:           {"invitation_revoked", AreaAccess, byAPI, "Revoked an invitation"},
	ActionMemberRemoved:               {"member_removed", AreaAccess, byAPI, "Removed a member"},
	ActionMemberRoleChanged:           {"member_role_changed", AreaAccess, byAPI, "Changed a member’s role"},
	ActionConnectorSyncsScheduled:     {"connector_syncs_scheduled", AreaConnectors, byWorker, "Scheduled syncs"},
	ActionConnectorAccountBroken:      {"connector_account_broken", AreaConnectors, byWorker, "Lost a connection’s sign-in"},
	ActionOntologyRefreshQueued:       {"ontology_refresh_queued", AreaOntology, byWorker, "Queued a refresh"},
	ActionLoadEnded:                   {"load_ended", AreaOntology, byWorker, "A load ended"},
	ActionGenerationEnded:             {"generation_ended", AreaOntology, byWorker, "A generation ended"},
	ActionLoadRetentionDeleted:        {"load_retention_deleted", AreaOntology, byWorker, "Let an old load go"},
	ActionAutomationRunTriggered:      {"automation_run_triggered", AreaAutomations, byWorker, "Triggered an agent run"},
	ActionAutomationsPausedOwnerLeft:  {"automations_paused_owner_left", AreaAutomations, byWorker, "Paused agents whose owner left"},
	ActionSlackUninstalled:            {"slack_uninstalled", AreaSlack, byWorker, "Slack was uninstalled"},
	ActionAgentHostPaired:             {"agent_host_paired", AreaFounder, byWorker, "Paired a Founder helper"},
	ActionAgentKeyUpdated:             {"agent_key_updated", AreaAccess, byHost, "Updated an agent key"},
	ActionRolePermissionsSet:          {"role_permissions_set", AreaAccess, byAPI, "Changed what roles can do"},
	ActionConnectorSyncCancelled:      {"connector_sync_cancelled", AreaConnectors, byAPI, "Cancelled a sync"},
	ActionDocumentDeepReadStarted:     {"document_deep_read_started", AreaDocuments, byAPI, "Read a PDF with AI"},
	ActionOntologyPlanCreated:         {"ontology_plan_created", AreaOntology, byAPI, "Created a subgraph plan"},
	ActionOntologyPlanUpdated:         {"ontology_plan_updated", AreaOntology, byAPI, "Edited a subgraph plan"},
	ActionOntologyPlanRun:             {"ontology_plan_run", AreaOntology, byAPI, "Confirmed, continued, paused or cancelled a subgraph plan"},
	ActionOntologySubgraphVerified:    {"ontology_subgraph_verified", AreaOntology, byAPI, "Verified a subgraph"},
	ActionLoadReloaded:                {"load_reloaded", AreaOntology, byAPI, "Reloaded subgraphs of a load"},
	ActionLoadRetried:                 {"load_retried", AreaOntology, byAPI, "Continued a load"},
	ActionGmailConnectStarted:         {"gmail_connect_started", AreaGmail, byAPI, "Started connecting Gmail"},
	ActionGmailConnected:              {"gmail_connected", AreaGmail, byAPI, "Connected Gmail"},
	ActionGmailDisconnected:           {"gmail_disconnected", AreaGmail, byAPI, "Disconnected Gmail"},
	ActionGmailSendPressed:            {"gmail_send_pressed", AreaGmail, byAPI, "Pressed Send on an email Founder drafted"},
}

// Every action has a spec: the table is as long as the set.
var _ = [1]struct{}{}[len(actionSpecs)-int(actionCount)]

// Key is the action's stored key; "" for ActionUnspecified or a value
// outside the set.
func (a Action) Key() string { return a.spec().key }

// Area is the area the action belongs to; AreaUnspecified for
// ActionUnspecified or a value outside the set.
func (a Action) Area() Area { return a.spec().area }

// System reports whether a worker makes the change on its own: only a
// System actor records a system action, and only system actions are
// recorded with one.
func (a Action) System() bool { return a.Valid() && a.spec().by == byWorker }

// Host reports whether only a host records the action, for a change made
// through a route of its own that Foundry's API doesn't serve (hosted's
// UpdateServiceCredential): no catalog entry records it.
func (a Action) Host() bool { return a.Valid() && a.spec().by == byHost }

// Label is the action in English ("Created a connection"); "" for
// ActionUnspecified or a value outside the set.
func (a Action) Label() string { return a.spec().label }

// Valid reports whether a is one of the set's actions.
func (a Action) Valid() bool { return a > ActionUnspecified && a < actionCount }

func (a Action) spec() actionSpec {
	if a >= actionCount {
		return actionSpec{}
	}
	return actionSpecs[a]
}

// ParseAction is the action key names; ActionUnspecified for a key this
// release doesn't know.
func ParseAction(key string) Action {
	if key == "" {
		return ActionUnspecified
	}
	for a, s := range actionSpecs {
		if s.key == key {
			return Action(a)
		}
	}
	return ActionUnspecified
}

// Actions is every action, in order.
func Actions() []Action { return members[Action](actionCount) }

// MatchActions is every action whose key, with spaces for its underscores,
// or English label contains text, ignoring case and which apostrophe is
// typed (labels use ’, keyboards often ' or ‘): what free-text search
// matches the actions by. None for blank text.
func MatchActions(text string) []Action {
	return matchLabels(Actions(), Action.Key, Action.Label, text)
}
