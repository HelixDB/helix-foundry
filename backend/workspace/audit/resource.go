package audit

// ResourceType is the kind of thing an event changed. A workspace-wide
// setting's resource is the workspace. Its key is its snake_case name.
type ResourceType uint8

// The resource types. ResourceTypeUnspecified is none: a key this release
// doesn't know.
const (
	ResourceTypeUnspecified ResourceType = iota
	// ResourceTypeWorkspace is the workspace itself, and its workspace-wide settings.
	ResourceTypeWorkspace
	// ResourceTypeProject is a Helix project.
	ResourceTypeProject
	// ResourceTypeDatabase is a Helix database (a tenant).
	ResourceTypeDatabase
	// ResourceTypeConnector is a connection, or an API source.
	ResourceTypeConnector
	// ResourceTypeConnectorSignIn is a connection's sign-in with its provider.
	ResourceTypeConnectorSignIn
	// ResourceTypeEventSourceToken is an API source's send token.
	ResourceTypeEventSourceToken
	// ResourceTypeDocument is a document.
	ResourceTypeDocument
	// ResourceTypeDocumentSet is a document set.
	ResourceTypeDocumentSet
	// ResourceTypeDataLayout is the arrangement of the Data explorer.
	ResourceTypeDataLayout
	// ResourceTypeOntology is an ontology.
	ResourceTypeOntology
	// ResourceTypeOntologyVersion is an ontology's version.
	ResourceTypeOntologyVersion
	// ResourceTypeOntologyGeneration is a generation or revision of an ontology's version.
	ResourceTypeOntologyGeneration
	// ResourceTypeLoad is a load of a version into the ontology's database.
	ResourceTypeLoad
	// ResourceTypeReview is a review of a load.
	ResourceTypeReview
	// ResourceTypeReviewDecision is a saved review decision.
	ResourceTypeReviewDecision
	// ResourceTypeReviewLabel is a review's label.
	ResourceTypeReviewLabel
	// ResourceTypeHealFinding is an ontology's audit finding.
	ResourceTypeHealFinding
	// ResourceTypeWorkflow is a workflow.
	ResourceTypeWorkflow
	// ResourceTypeWorkflowRun is a workflow's run.
	ResourceTypeWorkflowRun
	// ResourceTypeQuestion is an Analyst question.
	ResourceTypeQuestion
	// ResourceTypeAgentThread is a Founder thread.
	ResourceTypeAgentThread
	// ResourceTypeAgentTurn is a Founder turn.
	ResourceTypeAgentTurn
	// ResourceTypeAgentAction is a Founder action card.
	ResourceTypeAgentAction
	// ResourceTypeAgentHost is a paired Founder helper.
	ResourceTypeAgentHost
	// ResourceTypeDashboard is a dashboard.
	ResourceTypeDashboard
	// ResourceTypeAutomation is an automation.
	ResourceTypeAutomation
	// ResourceTypePrincipal is a member, team or agent key that holds source grants.
	ResourceTypePrincipal
	// ResourceTypeMember is a workspace member.
	ResourceTypeMember
	// ResourceTypeTeam is a team.
	ResourceTypeTeam
	// ResourceTypeInvitation is an invitation to the workspace.
	ResourceTypeInvitation
	// ResourceTypeAgentKey is an agent key (a service credential).
	ResourceTypeAgentKey
	// ResourceTypeSlackInstall is the workspace's Slack install.
	ResourceTypeSlackInstall
	// ResourceTypeSlackLink is a Slack account linked to a member.
	ResourceTypeSlackLink
	// ResourceTypeRelay is a local install's link to Helix's Slack relay.
	ResourceTypeRelay
	// ResourceTypeRelayLink is a local install linked to the workspace's Slack relay.
	ResourceTypeRelayLink
	// ResourceTypeOntologyPlan is an ontology's subgraph plan.
	ResourceTypeOntologyPlan
	// ResourceTypeGmailAccount is a person's own Gmail sign-in, never named by its address.
	ResourceTypeGmailAccount
	resourceTypeCount
)

var resourceTypeKeys = [...]string{
	ResourceTypeUnspecified:        "",
	ResourceTypeWorkspace:          "workspace",
	ResourceTypeProject:            "project",
	ResourceTypeDatabase:           "database",
	ResourceTypeConnector:          "connector",
	ResourceTypeConnectorSignIn:    "connector_sign_in",
	ResourceTypeEventSourceToken:   "event_source_token",
	ResourceTypeDocument:           "document",
	ResourceTypeDocumentSet:        "document_set",
	ResourceTypeDataLayout:         "data_layout",
	ResourceTypeOntology:           "ontology",
	ResourceTypeOntologyVersion:    "ontology_version",
	ResourceTypeOntologyGeneration: "ontology_generation",
	ResourceTypeLoad:               "load",
	ResourceTypeReview:             "review",
	ResourceTypeReviewDecision:     "review_decision",
	ResourceTypeReviewLabel:        "review_label",
	ResourceTypeHealFinding:        "heal_finding",
	ResourceTypeWorkflow:           "workflow",
	ResourceTypeWorkflowRun:        "workflow_run",
	ResourceTypeQuestion:           "question",
	ResourceTypeAgentThread:        "agent_thread",
	ResourceTypeAgentTurn:          "agent_turn",
	ResourceTypeAgentAction:        "agent_action",
	ResourceTypeAgentHost:          "agent_host",
	ResourceTypeDashboard:          "dashboard",
	ResourceTypeAutomation:         "automation",
	ResourceTypePrincipal:          "principal",
	ResourceTypeMember:             "member",
	ResourceTypeTeam:               "team",
	ResourceTypeInvitation:         "invitation",
	ResourceTypeAgentKey:           "agent_key",
	ResourceTypeSlackInstall:       "slack_install",
	ResourceTypeSlackLink:          "slack_link",
	ResourceTypeRelay:              "relay",
	ResourceTypeRelayLink:          "relay_link",
	ResourceTypeOntologyPlan:       "ontology_plan",
	ResourceTypeGmailAccount:       "gmail_account",
}

// Every resource type has a key: the table is as long as the set.
var _ = [1]struct{}{}[len(resourceTypeKeys)-int(resourceTypeCount)]

// Key is the resource type's stored key; "" for ResourceTypeUnspecified or
// a value outside the set.
func (r ResourceType) Key() string { return keyOf(resourceTypeKeys[:], r) }

// Valid reports whether r is one of the set's resource types.
func (r ResourceType) Valid() bool { return r > ResourceTypeUnspecified && r < resourceTypeCount }

// ParseResourceType is the resource type key names;
// ResourceTypeUnspecified for a key this release doesn't know.
func ParseResourceType(key string) ResourceType {
	return parseKey[ResourceType](resourceTypeKeys[:], key)
}

// ResourceTypes is every resource type, in order.
func ResourceTypes() []ResourceType { return members[ResourceType](resourceTypeCount) }
