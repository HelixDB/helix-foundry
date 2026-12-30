package local

import (
	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
)

// permission is what a team member's role lets them do: hosted Helix's
// workspace permissions (its internal/permissions), by the same names, and
// the database query scopes.
type permission string

const (
	permRead        permission = "workspace.read"
	permOwnership   permission = "workspace.ownership.manage"
	permMembers     permission = "workspace.members.manage"
	permBilling     permission = "workspace.billing.manage"
	permSettings    permission = "workspace.settings.manage"
	permConnectors  permission = "workspace.connectors.manage"
	permOntology    permission = "workspace.ontology.manage"
	permEnrichment  permission = "workspace.enrichment.manage"
	permAI          permission = "workspace.ai.manage"
	permCredentials permission = "service_credentials.manage"
	permQueryRead   permission = "database.query.read"
	permQueryWrite  permission = "database.query.write"
)

// rolePermissions are hosted's built-in role permissions (BuiltInPermissionSet),
// with one difference: a team member may query every project's databases (hosted's
// member reads them only through source grants, which a team install doesn't offer
// yet), so they can ask and explore every ontology.
var rolePermissions = map[directory.Role]map[permission]bool{
	directory.RoleOwner: set(permRead, permOwnership, permMembers, permBilling, permSettings, permConnectors, permOntology, permEnrichment,
		permAI, permCredentials, permQueryRead, permQueryWrite),
	directory.RoleAdmin: set(permRead, permMembers, permBilling, permSettings, permConnectors, permOntology, permCredentials,
		permQueryRead, permQueryWrite),
	directory.RoleMember: set(permRead, permQueryRead),
}

func set(ps ...permission) map[permission]bool {
	m := make(map[permission]bool, len(ps))
	for _, p := range ps {
		m[p] = true
	}
	return m
}

// mayAll reports whether role holds every permission of ps; a method with no
// entry (ps nil, ok false) is the owner's alone.
func mayAll(role directory.Role, ps []permission, ok bool) bool {
	if !ok {
		return role == directory.RoleOwner
	}
	for _, p := range ps {
		if !rolePermissions[role][p] {
			return false
		}
	}
	return true
}

// actorFor is a team member as the front end makes them: every project's
// databases to read, and to write for owners and admins.
func actorFor(u directory.User) ports.Actor {
	write := ports.NoProjects()
	if rolePermissions[u.Role][permQueryWrite] {
		write = ports.AllProjects()
	}
	return ports.Actor{Source: ports.SourceUser, UserID: u.ID, QueryRead: ports.AllProjects(), QueryWrite: write}
}

// teamRefused are the methods a team install serves to nobody: Helix's
// Slack relay and its Slack app's install (a team install talks to no
// Helix), the Assistant's helpers on someone's own machine, agent keys
// (Phase 2: a key will record the member who made it, and go when they are
// removed; until then none is made, so a removed member keeps none) and
// deleting its one workspace.
var teamRefused = map[string]bool{
	directoryv1.DirectoryService_CreateServiceCredential_FullMethodName: true,
	directoryv1.DirectoryService_ListServiceCredentials_FullMethodName:  true,
	directoryv1.DirectoryService_RevokeServiceCredential_FullMethodName: true,
	foundry("GetFoundrySlack"):               true,
	foundry("StartFoundrySlackInstall"):      true,
	foundry("UpdateFoundrySlack"):            true,
	foundry("ListFoundrySlackLinks"):         true,
	foundry("PreviewFoundrySlackLink"):       true,
	foundry("CreateFoundrySlackLink"):        true,
	foundry("DeleteFoundrySlackLink"):        true,
	foundry("SetFoundrySlackAccess"):         true,
	foundry("GetFoundryRelay"):               true,
	foundry("StartFoundryRelayLink"):         true,
	foundry("CompleteFoundryRelayLink"):      true,
	foundry("UpdateFoundryRelay"):            true,
	foundry("UnlinkFoundryRelay"):            true,
	foundry("UpdateFoundryAgentRuntime"):     true,
	foundry("CreateFoundryAgentHostPairing"): true,
	foundry("RevokeFoundryAgentHost"):        true,

	directoryv1.DirectoryService_DeleteWorkspace_FullMethodName: true,
}

// permissions is what each method the install serves needs of a team
// member: hosted Helix's FoundryService entries (internal/auth/authz's
// registry), and for the directory's own the permission hosted's matching
// routes need. TestPermissions holds every method of methods to an entry.
var permissions = map[string][]permission{
	directoryv1.DirectoryService_Whoami_FullMethodName:                    nil,
	directoryv1.DirectoryService_ListWorkspaces_FullMethodName:            nil,
	directoryv1.DirectoryService_GetWorkspace_FullMethodName:              nil,
	directoryv1.DirectoryService_DeleteWorkspace_FullMethodName:           {permOwnership},
	directoryv1.DirectoryService_CreateWorkspace_FullMethodName:           {permRead},
	directoryv1.DirectoryService_ListProjects_FullMethodName:              {permRead},
	directoryv1.DirectoryService_CreateProject_FullMethodName:             {permOntology},
	directoryv1.DirectoryService_ListTenants_FullMethodName:               {permRead},
	directoryv1.DirectoryService_CreateTenant_FullMethodName:              {permOntology},
	directoryv1.DirectoryService_ExecuteDatabaseReadQuery_FullMethodName:  {permQueryRead},
	directoryv1.DirectoryService_CreateServiceCredential_FullMethodName:   {permCredentials},
	directoryv1.DirectoryService_ListServiceCredentials_FullMethodName:    {permCredentials},
	directoryv1.DirectoryService_RevokeServiceCredential_FullMethodName:   {permCredentials},
	directoryv1.DirectoryService_ListWorkspaceMembers_FullMethodName:      {permRead},
	directoryv1.DirectoryService_InviteWorkspaceMember_FullMethodName:     {permMembers},
	directoryv1.DirectoryService_ListWorkspaceInvitations_FullMethodName:  {permMembers},
	directoryv1.DirectoryService_RevokeWorkspaceInvitation_FullMethodName: {permMembers},
	directoryv1.DirectoryService_RemoveWorkspaceMember_FullMethodName:     {permMembers},
	directoryv1.DirectoryService_UpdateMemberRole_FullMethodName:          {permMembers},

	foundry("ListConnectorKinds"):                    {permRead},
	foundry("TestConnector"):                         {permConnectors},
	foundry("ListConnectors"):                        {permRead},
	foundry("CreateConnector"):                       {permConnectors},
	foundry("GetConnector"):                          {permRead},
	foundry("UpdateConnector"):                       {permConnectors},
	foundry("DeleteConnector"):                       {permConnectors},
	foundry("SyncConnector"):                         {permConnectors},
	foundry("ListConnectorSyncs"):                    {permRead},
	foundry("GetConnectorSync"):                      {permRead},
	foundry("CancelConnectorSync"):                   {permConnectors},
	foundry("StartConnectorSignIn"):                  {permConnectors},
	foundry("GetConnectorSignIn"):                    {permConnectors},
	foundry("AuthorizeConnectorSignIn"):              {permConnectors},
	foundry("FinishConnectorSignIn"):                 {permConnectors},
	foundry("ListFoundryOntologies"):                 {permRead},
	foundry("CreateFoundryOntology"):                 {permOntology, permQueryWrite},
	foundry("GetFoundryOntology"):                    {permRead},
	foundry("DeleteFoundryOntology"):                 {permOntology, permQueryWrite},
	foundry("UpdateFoundryOntology"):                 {permOntology, permQueryWrite},
	foundry("ListOntologyVersions"):                  {permRead},
	foundry("GetCurrentOntologyVersion"):             {permRead},
	foundry("CreateFoundryOntologyDocument"):         {permConnectors},
	foundry("CompleteFoundryOntologyDocumentUpload"): {permConnectors},
	foundry("CreateFoundryOntologyDocumentSet"):      {permConnectors},
	foundry("UpdateFoundryOntologyDocumentSet"):      {permConnectors},
	foundry("MoveFoundryOntologyDocument"):           {permConnectors},
	foundry("GetOntologyVersion"):                    {permRead},
	foundry("SetCurrentOntologyVersion"):             {permOntology},
	foundry("ReviseOntologyVersion"):                 {permOntology},
	foundry("GenerateOntology"):                      {permOntology},
	foundry("ListOntologyGenerations"):               {permRead},
	foundry("GetOntologyGeneration"):                 {permRead},
	foundry("AnswerOntologyGeneration"):              {permOntology},
	foundry("CancelOntologyGeneration"):              {permOntology},
	foundry("ProposeOntologyPlan"):                   {permOntology},
	foundry("ProposeOntologySubgraphs"):              {permOntology},
	foundry("CreateOntologyPlan"):                    {permOntology},
	foundry("GetOntologyPlan"):                       {permRead},
	foundry("UpdateOntologyPlan"):                    {permOntology},
	foundry("RunOntologyPlan"):                       {permOntology},
	foundry("VerifyOntologySubgraph"):                {permOntology},
	foundry("AdviseOntologyPlan"):                    {permOntology},
	foundry("ResearchFoundryCompany"):                {permOntology},
	foundry("DraftFoundryGoal"):                      {permOntology},
	foundry("ListFoundryDocuments"):                  {permRead},
	foundry("CreateFoundryDocument"):                 {permConnectors},
	foundry("CompleteFoundryDocumentUpload"):         {permConnectors},
	foundry("GetFoundryDocument"):                    {permRead},
	foundry("GetFoundryDeepReadQuote"):               {permRead},
	foundry("StartFoundryDeepRead"):                  {permConnectors},
	foundry("DeleteFoundryDocument"):                 {permConnectors},
	foundry("MoveFoundryDocument"):                   {permConnectors},
	foundry("ListFoundryDocumentSets"):               {permRead},
	foundry("CreateFoundryDocumentSet"):              {permConnectors},
	foundry("UpdateFoundryDocumentSet"):              {permConnectors},
	foundry("DeleteFoundryDocumentSet"):              {permConnectors},
	foundry("UpdateFoundryDocument"):                 {permConnectors},
	foundry("GetFoundryDocumentContent"):             {permRead},
	foundry("GetFoundryDocumentBytes"):               {permRead},
	foundry("ListFoundryOntologyDocuments"):          {permRead},
	foundry("GetFoundryOntologyDocument"):            {permRead},
	foundry("GetFoundryDataLayout"):                  {permRead},
	foundry("PutFoundryDataLayout"):                  {permConnectors},
	foundry("GetFoundryEnrichment"):                  {permRead},
	foundry("GetFoundryAnswerSettings"):              {permRead},
	foundry("UpdateFoundryAnswerSettings"):           {permSettings},
	foundry("GetFoundryAI"):                          {permRead},
	foundry("UpdateFoundryAI"):                       {permAI},
	foundry("DetectFoundryAIDefault"):                {permAI},
	foundry("ListFoundryOllamaModels"):               {permRead},
	foundry("CreateFoundryLoad"):                     {permOntology, permQueryWrite},
	foundry("ListFoundryLoads"):                      {permRead},
	foundry("GetFoundryLoad"):                        {permRead},
	foundry("SetCurrentFoundryLoad"):                 {permOntology, permQueryWrite},
	foundry("ReadFoundryGraph"):                      {permRead, permQueryRead},
	foundry("DeleteFoundryLoad"):                     {permOntology, permQueryWrite},
	// As creating or deleting a load: it stops a load a job is writing.
	foundry("CancelFoundryLoad"): {permOntology, permQueryWrite},
	// As creating a load: it writes one on.
	foundry("RetryFoundryLoad"): {permOntology, permQueryWrite},
	// As creating a load: it writes the current load in place.
	foundry("ReloadFoundryLoad"):         {permOntology, permQueryWrite},
	foundry("AskFoundryQuestion"):        {permRead, permQueryRead},
	foundry("ListFoundryQuestions"):      {permRead, permQueryRead},
	foundry("GetFoundryQuestion"):        {permRead, permQueryRead},
	foundry("ListFoundryQuestionEvents"): {permRead, permQueryRead},
	foundry("CancelFoundryQuestion"):     {permRead, permQueryRead},
	// As asking: any reader grades an answer they can read.
	foundry("RateFoundryQuestion"):               {permRead, permQueryRead},
	foundry("SettleFoundryReview"):               {permConnectors},
	foundry("BatchSettleFoundryReviews"):         {permConnectors},
	foundry("ListFoundryReviewDecisions"):        {permRead, permQueryRead},
	foundry("ListFoundryReviews"):                {permRead, permQueryRead},
	foundry("DeleteFoundryReviewDecision"):       {permConnectors},
	foundry("SettleFoundryReviewLabel"):          {permConnectors},
	foundry("ListFoundryReviewLabels"):           {permRead, permQueryRead},
	foundry("GetFoundryReviewSummary"):           {permRead},
	foundry("ListFoundryReviewCards"):            {permRead, permQueryRead},
	foundry("ListFoundryReviewSpotChecks"):       {permRead, permQueryRead},
	foundry("DrawFoundryReviewSpotChecks"):       {permRead, permQueryRead},
	foundry("ListFoundryHealFindings"):           {permRead, permQueryRead},
	foundry("DismissFoundryHealFinding"):         {permConnectors},
	foundry("SendFoundryAgentMessage"):           {permRead},
	foundry("ListFoundryAgentThreads"):           {permRead},
	foundry("GetFoundryAgentThread"):             {permRead},
	foundry("DeleteFoundryAgentThread"):          {permRead},
	foundry("UpdateFoundryAgentThread"):          {permRead},
	foundry("CreateFoundryAgentThreadGroup"):     {permRead},
	foundry("UpdateFoundryAgentThreadGroup"):     {permRead},
	foundry("DeleteFoundryAgentThreadGroup"):     {permRead},
	foundry("SetFoundryAgentThreadSettings"):     {permRead},
	foundry("ListFoundryAgentTurnEvents"):        {permRead},
	foundry("CancelFoundryAgentTurn"):            {permRead},
	foundry("EditFoundryAgentTurn"):              {permRead},
	foundry("ExecuteFoundryAgentAction"):         {permRead},
	foundry("RefreshFoundryAgentAction"):         {permRead},
	foundry("DismissFoundryAgentAction"):         {permRead},
	foundry("GetFoundryAgentRuntime"):            {permRead},
	foundry("UpdateFoundryAgentRuntime"):         {permAI},
	foundry("CreateFoundryAgentHostPairing"):     {permAI},
	foundry("RevokeFoundryAgentHost"):            {permAI},
	foundry("GetMyFoundryAccess"):                {permRead},
	foundry("ListFoundryAccess"):                 {permMembers},
	foundry("ListFoundryAuditEvents"):            {permMembers},
	foundry("ExportFoundryAuditEvents"):          {permMembers},
	foundry("SetFoundryAccessGrants"):            {permMembers},
	foundry("PreviewFoundryAccessChange"):        {permOntology},
	foundry("ListFoundrySourceAudiences"):        {permMembers},
	foundry("GetFoundryRolePermissions"):         {permRead},
	foundry("SetFoundryRolePermissions"):         {permOwnership},
	foundry("ListFoundryDashboards"):             {permRead},
	foundry("GetFoundryDashboard"):               {permRead},
	foundry("CreateFoundryDashboard"):            {permRead},
	foundry("UpdateFoundryDashboard"):            {permRead},
	foundry("DeleteFoundryDashboard"):            {permRead},
	foundry("PinFoundryDashboard"):               {permRead},
	foundry("AddFoundryDashboardQuestionVisual"): {permRead},
	foundry("PreviewFoundryDashboardTile"):       {permRead},
	foundry("ListFoundryAutomations"):            {permRead},
	foundry("GetFoundryAutomation"):              {permRead},
	foundry("CreateFoundryAutomation"):           {permRead},
	foundry("UpdateFoundryAutomation"):           {permRead},
	foundry("DeleteFoundryAutomation"):           {permRead},
	foundry("ApproveFoundryAutomation"):          {permRead},
	foundry("PauseFoundryAutomation"):            {permRead},
	foundry("ResumeFoundryAutomation"):           {permRead},
	foundry("RunFoundryAutomation"):              {permRead},
	foundry("ListFoundryAutomationRuns"):         {permRead},
	foundry("GetFoundryAutomationRun"):           {permRead},
	foundry("CancelFoundryAutomationRun"):        {permRead},
	foundry("ListFoundryAutomationSuggestions"):  {permRead},
	foundry("GetFoundrySlack"):                   {permRead},
	foundry("StartFoundrySlackInstall"):          {permMembers},
	foundry("UpdateFoundrySlack"):                {permMembers},
	foundry("ListFoundrySlackLinks"):             {permMembers},
	foundry("PreviewFoundrySlackLink"):           {permRead},
	foundry("CreateFoundrySlackLink"):            {permRead},
	foundry("DeleteFoundrySlackLink"):            {permRead},
	foundry("SetFoundrySlackAccess"):             {permMembers},
	foundry("GetFoundryRelay"):                   {permRead},
	foundry("StartFoundryRelayLink"):             {permMembers},
	foundry("CompleteFoundryRelayLink"):          {permMembers},
	foundry("UpdateFoundryRelay"):                {permMembers},
	foundry("UnlinkFoundryRelay"):                {permMembers},
	foundry("CreateFoundryWorkflow"):             {permOntology},
	foundry("ListFoundryWorkflows"):              {permRead, permQueryRead},
	foundry("GetFoundryWorkflow"):                {permRead, permQueryRead},
	foundry("DeleteFoundryWorkflow"):             {permOntology},
	foundry("StartFoundryWorkflowRun"):           {permRead, permQueryRead},
	foundry("ListFoundryWorkflowRuns"):           {permRead, permQueryRead},
	foundry("GetFoundryWorkflowRun"):             {permRead, permQueryRead},
	foundry("FinishFoundryWorkflowRun"):          {permRead, permQueryRead},
	foundry("ListFoundryWorkflowRunAccesses"):    {permRead, permQueryRead},
	foundry("GetFoundryWorkflowInsights"):        {permRead, permQueryRead},
	foundry("AssessFoundryWorkflowRun"):          {permOntology},
}
