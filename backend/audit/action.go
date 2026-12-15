package audit

// Action is what an audit event records: one value per kind of change. Its
// key is stored and pins its proto value (FOUNDRY_AUDIT_ACTION_ and the key
// in capitals), so values are only ever appended, in the order of the API
// they come from: FoundryService's changes, then a local install's
// directory, then the changes workers make on their own (System).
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

	// FoundryService again: actions added since, appended.
	ActionRolePermissionsSet

	actionCount
)

type actionSpec struct {
	key    string
	area   Area
	system bool
	// label is the action in English, which free-text search matches.
	label string
}

var actionSpecs = [...]actionSpec{
	ActionUnspecified:                 {},
	ActionPlanCheckoutStarted:         {"plan_checkout_started", AreaBilling, false, "Started a plan checkout"},
	ActionPlanCancelled:               {"plan_cancelled", AreaBilling, false, "Cancelled the plan"},
	ActionPlanResumed:                 {"plan_resumed", AreaBilling, false, "Resumed the plan"},
	ActionConnectorCreated:            {"connector_created", AreaConnectors, false, "Created a connection"},
	ActionConnectorUpdated:            {"connector_updated", AreaConnectors, false, "Updated a connection"},
	ActionConnectorDeleted:            {"connector_deleted", AreaConnectors, false, "Deleted a connection"},
	ActionConnectorSyncStarted:        {"connector_sync_started", AreaConnectors, false, "Started a sync"},
	ActionConnectorSignInStarted:      {"connector_sign_in_started", AreaConnectors, false, "Started a connection sign-in"},
	ActionConnectorSignInAuthorized:   {"connector_sign_in_authorized", AreaConnectors, false, "Authorized a connection sign-in"},
	ActionConnectorSignInFinished:     {"connector_sign_in_finished", AreaConnectors, false, "Finished a connection sign-in"},
	ActionEventSourceTokenCreated:     {"event_source_token_created", AreaConnectors, false, "Created an API source send token"},
	ActionEventSourceTokenRevoked:     {"event_source_token_revoked", AreaConnectors, false, "Revoked an API source send token"},
	ActionDocumentUploadStarted:       {"document_upload_started", AreaDocuments, false, "Started a document upload"},
	ActionDocumentRenamed:             {"document_renamed", AreaDocuments, false, "Renamed a document"},
	ActionDocumentDeleted:             {"document_deleted", AreaDocuments, false, "Deleted a document"},
	ActionDocumentUploaded:            {"document_uploaded", AreaDocuments, false, "Uploaded a document"},
	ActionDocumentMoved:               {"document_moved", AreaDocuments, false, "Moved a document"},
	ActionDocumentSetCreated:          {"document_set_created", AreaDocuments, false, "Created a document set"},
	ActionDocumentSetUpdated:          {"document_set_updated", AreaDocuments, false, "Updated a document set"},
	ActionDocumentSetDeleted:          {"document_set_deleted", AreaDocuments, false, "Deleted a document set"},
	ActionDataLayoutUpdated:           {"data_layout_updated", AreaConnectors, false, "Rearranged the Data explorer"},
	ActionOntologyCreated:             {"ontology_created", AreaOntology, false, "Created an ontology"},
	ActionOntologyDeleted:             {"ontology_deleted", AreaOntology, false, "Deleted an ontology"},
	ActionOntologyUpdated:             {"ontology_updated", AreaOntology, false, "Updated an ontology"},
	ActionOntologyVersionCreated:      {"ontology_version_created", AreaOntology, false, "Created an ontology version"},
	ActionOntologyVersionMadeCurrent:  {"ontology_version_made_current", AreaOntology, false, "Made an ontology version current"},
	ActionOntologyRevisionStarted:     {"ontology_revision_started", AreaOntology, false, "Started a revision"},
	ActionOntologyGenerationStarted:   {"ontology_generation_started", AreaOntology, false, "Started a generation"},
	ActionOntologyGenerationAnswered:  {"ontology_generation_answered", AreaOntology, false, "Answered a generation’s questions"},
	ActionOntologyGenerationCancelled: {"ontology_generation_cancelled", AreaOntology, false, "Cancelled a generation"},
	ActionReviewSettled:               {"review_settled", AreaReviews, false, "Settled a review"},
	ActionReviewsSettled:              {"reviews_settled", AreaReviews, false, "Settled reviews"},
	ActionReviewDecisionDeleted:       {"review_decision_deleted", AreaReviews, false, "Removed a review decision"},
	ActionReviewLabelSaved:            {"review_label_saved", AreaReviews, false, "Labelled a review"},
	ActionReviewSpotChecksDrawn:       {"review_spot_checks_drawn", AreaReviews, false, "Drew spot checks"},
	ActionHealFindingDismissed:        {"heal_finding_dismissed", AreaReviews, false, "Dismissed a finding"},
	ActionWorkflowCreated:             {"workflow_created", AreaWorkflows, false, "Created a workflow"},
	ActionWorkflowDeleted:             {"workflow_deleted", AreaWorkflows, false, "Deleted a workflow"},
	ActionWorkflowRunStarted:          {"workflow_run_started", AreaWorkflows, false, "Started a workflow run"},
	ActionWorkflowRunFinished:         {"workflow_run_finished", AreaWorkflows, false, "Finished a workflow run"},
	ActionWorkflowRunAssessed:         {"workflow_run_assessed", AreaWorkflows, false, "Assessed a workflow run"},
	ActionLoadStarted:                 {"load_started", AreaOntology, false, "Started a load"},
	ActionLoadMadeCurrent:             {"load_made_current", AreaOntology, false, "Made a load current"},
	ActionLoadDeleted:                 {"load_deleted", AreaOntology, false, "Deleted a load"},
	ActionLoadCancelled:               {"load_cancelled", AreaOntology, false, "Cancelled a load"},
	ActionLoadEnrichmentStopped:       {"load_enrichment_stopped", AreaOntology, false, "Stopped a load’s People enrichment"},
	ActionQuestionAsked:               {"question_asked", AreaAnalyst, false, "Asked a question"},
	ActionQuestionCancelled:           {"question_cancelled", AreaAnalyst, false, "Cancelled a question"},
	ActionQuestionRated:               {"question_rated", AreaAnalyst, false, "Rated an answer"},
	ActionFounderMessageSent:          {"founder_message_sent", AreaFounder, false, "Sent Founder a message"},
	ActionFounderThreadDeleted:        {"founder_thread_deleted", AreaFounder, false, "Deleted a Founder thread"},
	ActionFounderTurnCancelled:        {"founder_turn_cancelled", AreaFounder, false, "Cancelled a Founder turn"},
	ActionFounderTurnEdited:           {"founder_turn_edited", AreaFounder, false, "Edited a Founder turn"},
	ActionFounderActionExecuted:       {"founder_action_executed", AreaFounder, false, "Ran a Founder action"},
	ActionFounderActionRefreshed:      {"founder_action_refreshed", AreaFounder, false, "Refreshed a Founder action"},
	ActionFounderActionDismissed:      {"founder_action_dismissed", AreaFounder, false, "Dismissed a Founder action"},
	ActionFounderRuntimeUpdated:       {"founder_runtime_updated", AreaFounder, false, "Changed where Founder runs"},
	ActionAgentHostPairingCreated:     {"agent_host_pairing_created", AreaFounder, false, "Started pairing a Founder helper"},
	ActionAgentHostRevoked:            {"agent_host_revoked", AreaFounder, false, "Revoked a Founder helper"},
	ActionDashboardCreated:            {"dashboard_created", AreaDashboards, false, "Created a dashboard"},
	ActionDashboardUpdated:            {"dashboard_updated", AreaDashboards, false, "Updated a dashboard"},
	ActionDashboardDeleted:            {"dashboard_deleted", AreaDashboards, false, "Deleted a dashboard"},
	ActionDashboardPinned:             {"dashboard_pinned", AreaDashboards, false, "Pinned or unpinned a dashboard"},
	ActionDashboardVisualAdded:        {"dashboard_visual_added", AreaDashboards, false, "Added an answer’s visual to a dashboard"},
	ActionDashboardPublished:          {"dashboard_published", AreaDashboards, false, "Published a dashboard link"},
	ActionDashboardUnpublished:        {"dashboard_unpublished", AreaDashboards, false, "Unpublished a dashboard link"},
	ActionPublicLinksUpdated:          {"public_links_updated", AreaSettings, false, "Changed public dashboard links"},
	ActionAutomationCreated:           {"automation_created", AreaAutomations, false, "Created an automation"},
	ActionAutomationUpdated:           {"automation_updated", AreaAutomations, false, "Updated an automation"},
	ActionAutomationDeleted:           {"automation_deleted", AreaAutomations, false, "Deleted an automation"},
	ActionAutomationApproved:          {"automation_approved", AreaAutomations, false, "Approved an automation"},
	ActionAutomationPaused:            {"automation_paused", AreaAutomations, false, "Paused an automation"},
	ActionAutomationResumed:           {"automation_resumed", AreaAutomations, false, "Resumed an automation"},
	ActionAutomationRunStarted:        {"automation_run_started", AreaAutomations, false, "Ran an automation"},
	ActionAutomationRunCancelled:      {"automation_run_cancelled", AreaAutomations, false, "Cancelled an automation run"},
	ActionEnrichmentUpdated:           {"enrichment_updated", AreaSettings, false, "Changed People enrichment"},
	ActionAISettingsUpdated:           {"ai_settings_updated", AreaSettings, false, "Changed AI models"},
	ActionAnswerSettingsUpdated:       {"answer_settings_updated", AreaSettings, false, "Changed how answers read"},
	ActionAccessGrantsSet:             {"access_grants_set", AreaAccess, false, "Changed source grants"},
	ActionMemberRestrictionSet:        {"member_restriction_set", AreaAccess, false, "Changed a member’s restriction"},
	ActionTeamCreated:                 {"team_created", AreaAccess, false, "Created a team"},
	ActionTeamUpdated:                 {"team_updated", AreaAccess, false, "Updated a team"},
	ActionTeamDeleted:                 {"team_deleted", AreaAccess, false, "Deleted a team"},
	ActionSlackInstallStarted:         {"slack_install_started", AreaSlack, false, "Started adding Slack"},
	ActionSlackInstalled:              {"slack_installed", AreaSlack, false, "Added Slack"},
	ActionSlackDisconnected:           {"slack_disconnected", AreaSlack, false, "Disconnected Slack"},
	ActionSlackSettingsUpdated:        {"slack_settings_updated", AreaSlack, false, "Changed Slack settings"},
	ActionSlackLinkCreated:            {"slack_link_created", AreaSlack, false, "Linked a Slack account"},
	ActionSlackLinkDeleted:            {"slack_link_deleted", AreaSlack, false, "Unlinked a Slack account"},
	ActionSlackAccessSet:              {"slack_access_set", AreaSlack, false, "Changed a Slack account’s access"},
	ActionSlackUserSearchStarted:      {"slack_user_search_started", AreaSlack, false, "Started connecting Slack search"},
	ActionSlackUserSearchConnected:    {"slack_user_search_connected", AreaSlack, false, "Connected Slack search"},
	ActionSlackUserSearchDisconnected: {"slack_user_search_disconnected", AreaSlack, false, "Disconnected Slack search"},
	ActionRelayLinkStarted:            {"relay_link_started", AreaSlack, false, "Started linking Slack through Helix"},
	ActionRelayLinked:                 {"relay_linked", AreaSlack, false, "Linked Slack through Helix"},
	ActionRelayUpdated:                {"relay_updated", AreaSlack, false, "Changed the Slack relay"},
	ActionRelayUnlinked:               {"relay_unlinked", AreaSlack, false, "Unlinked the Slack relay"},
	ActionRelayLinkAuthorized:         {"relay_link_authorized", AreaSlack, false, "Authorized a local install’s Slack link"},
	ActionRelayLinkRevoked:            {"relay_link_revoked", AreaSlack, false, "Revoked a local install’s Slack link"},
	ActionAuditLogExported:            {"audit_log_exported", AreaAudit, false, "Exported the audit log"},
	ActionWorkspaceCreated:            {"workspace_created", AreaWorkspace, false, "Created a workspace"},
	ActionProjectCreated:              {"project_created", AreaWorkspace, false, "Created a project"},
	ActionDatabaseCreated:             {"database_created", AreaWorkspace, false, "Created a database"},
	ActionAgentKeyCreated:             {"agent_key_created", AreaAccess, false, "Created an agent key"},
	ActionAgentKeyRevoked:             {"agent_key_revoked", AreaAccess, false, "Revoked an agent key"},
	ActionMemberInvited:               {"member_invited", AreaAccess, false, "Invited a member"},
	ActionInvitationRevoked:           {"invitation_revoked", AreaAccess, false, "Revoked an invitation"},
	ActionMemberRemoved:               {"member_removed", AreaAccess, false, "Removed a member"},
	ActionMemberRoleChanged:           {"member_role_changed", AreaAccess, false, "Changed a member’s role"},
	ActionConnectorSyncsScheduled:     {"connector_syncs_scheduled", AreaConnectors, true, "Scheduled syncs"},
	ActionConnectorAccountBroken:      {"connector_account_broken", AreaConnectors, true, "Lost a connection’s sign-in"},
	ActionOntologyRefreshQueued:       {"ontology_refresh_queued", AreaOntology, true, "Queued a refresh"},
	ActionLoadEnded:                   {"load_ended", AreaOntology, true, "A load ended"},
	ActionGenerationEnded:             {"generation_ended", AreaOntology, true, "A generation ended"},
	ActionLoadRetentionDeleted:        {"load_retention_deleted", AreaOntology, true, "Let an old load go"},
	ActionAutomationRunTriggered:      {"automation_run_triggered", AreaAutomations, true, "Triggered an automation run"},
	ActionAutomationsPausedOwnerLeft:  {"automations_paused_owner_left", AreaAutomations, true, "Paused automations whose owner left"},
	ActionSlackUninstalled:            {"slack_uninstalled", AreaSlack, true, "Slack was uninstalled"},
	ActionAgentHostPaired:             {"agent_host_paired", AreaFounder, true, "Paired a Founder helper"},
	ActionRolePermissionsSet:          {"role_permissions_set", AreaAccess, false, "Changed what roles can do"},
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
func (a Action) System() bool { return a.spec().system }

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
