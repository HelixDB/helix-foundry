// Package store is Foundry's MySQL store: its connectors and syncs,
// documents and document sets, ontologies, loads and graph jobs, questions,
// People enrichment, event sources, model providers and the emails it sends.
//
// Its host owns the workspaces Foundry's rows belong to. The store reads
// and locks them through Workspaces, inside its own statements and
// transactions, and the host runs the store in a transaction of its own
// (InTx) for a write Foundry's must commit with, such as a workspace's
// deletion (CancelWorkspaceFoundryWork).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/events"
	"github.com/helixdb/helix-foundry/backend/data/gateway"
	"github.com/helixdb/helix-foundry/backend/ontology/reviewcards"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// ErrNotFound means the row is absent, or a guarded write's guard did not hold.
var ErrNotFound = errors.New("store: not found")

// ErrLimitExceeded means a write would pass a cap, such as a workspace's
// number of event sources.
var ErrLimitExceeded = errors.New("store: limit exceeded")

// ErrNotScanned is a deep read asked of a document whose standard read did
// not find it a scan (model.FoundryFileRead.Scanned): one that read, is
// still being read, or failed for another reason.
var ErrNotScanned = errors.New("store: not a scanned PDF")

// ErrConflict means a uniqueness constraint rejected the write. For an
// idempotency key that is the expected answer, not a failure.
var ErrConflict = errors.New("store: conflict")

// ErrInvalidPageToken is a page token no list handed out: the caller's
// mistake, unlike every other error a list returns.
var ErrInvalidPageToken = errors.New("store: invalid page token")

// ErrInvalidOutcome is what a write refuses before it stores anything
// because of what it was given (an outcome that doesn't hold together, a
// version of no known format), not of the database's state: the same write
// is refused the same whenever it is sent, so its caller records a failure
// rather than try it again. errors.Is finds it; the error says which rule.
var ErrInvalidOutcome = errors.New("store: invalid outcome")

// invalidOutcome is an ErrInvalidOutcome whose text is only the rule broken.
func invalidOutcome(format string, args ...any) error {
	return &invalidOutcomeError{msg: fmt.Sprintf(format, args...)}
}

type invalidOutcomeError struct{ msg string }

func (e *invalidOutcomeError) Error() string { return e.msg }

func (e *invalidOutcomeError) Is(target error) bool { return target == ErrInvalidOutcome }

// Executor is the query surface shared by *sql.DB and *sql.Tx, so the same
// statements run directly or inside a transaction.
type Executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Workspaces is the host's table of workspaces, which the store locks and
// joins but does not own. Lock and Deleting run on the executor they are
// given, so inside a transaction they are part of it.
type Workspaces interface {
	// Table names the table in the store's statements. They read three of
	// its columns: id, deleted_at (set once a workspace is deleted) and
	// status ('deleting' while it is being deleted, 'deleted' after).
	Table() string
	// Lock locks a live workspace's row until q's transaction ends:
	// ErrNotFound when it is deleted or absent.
	Lock(ctx context.Context, q Executor, id string) error
	// Deleting reports whether a workspace is deleted or being deleted:
	// ErrNotFound when it is absent.
	Deleting(ctx context.Context, q Executor, id string) (bool, error)
	// Stopped is SQL that is true while the workspace in column may start no
	// work, as its plan ended (plan.Ended), and false otherwise, never null:
	// a workspace the host has no plan row of isn't stopped. The statements
	// that claim or queue work join it to theirs, so it takes no arguments,
	// reads by the workspace's key, locks nothing and is the same for every
	// call with one column, which is a column of theirs and never input.
	Stopped(column string) string
}

// ReadStore is the read-only surface.
type ReadStore interface {
	// Workspaces, as the host keeps them
	WorkspaceDeleting(ctx context.Context, id string) (bool, error)

	// Foundry connectors
	GetConnector(ctx context.Context, workspaceID, id string) (*model.Connector, error)
	GetConnectorName(ctx context.Context, workspaceID, id string) (string, error)
	ListConnectors(ctx context.Context, workspaceID string) ([]*model.Connector, error)
	// ListConnectorAccounts is every provider account the workspace holds:
	// its live signed-in connectors', those waiting to be purged (deleted
	// connectors'), and those its sign-ins hold without having connected.
	// It is what a host deletes from its broker before
	// DeleteWorkspaceConnectors, which queues the connectors' for the purge
	// too.
	ListConnectorAccounts(ctx context.Context, workspaceID string) ([]model.ConnectorAccountRef, error)
	ListConnectorAccountChecks(ctx context.Context, before time.Time, limit int) ([]*model.Connector, error)
	ListConnectorAccountPurges(ctx context.Context, limit int) ([]*model.ConnectorAccountPurge, error)
	ConnectorAccountPurgeBacklog(ctx context.Context) (int, *time.Time, error)
	GetConnectorSignIn(ctx context.Context, workspaceID, id string) (*model.ConnectorSignIn, error)
	GetActiveConnectorSync(ctx context.Context, workspaceID, connectorID string) (*model.ConnectorSync, error)
	GetConnectorSync(ctx context.Context, workspaceID, id string) (*model.ConnectorSync, error)
	ListConnectorSyncs(ctx context.Context, workspaceID, connectorID string, limit int) ([]*model.ConnectorSync, error)
	ListLatestConnectorSyncs(ctx context.Context, workspaceID string, connectorIDs []string) (map[string]*model.ConnectorSync, error)
	ListConnectorTables(ctx context.Context, workspaceID, connectorID string) ([]*model.ConnectorTable, error)
	ListTablesOfConnectors(ctx context.Context, workspaceID string, connectorIDs []string) (map[string][]*model.ConnectorTable, error)
	ListConnectorChangeBatches(ctx context.Context, workspaceID, syncID string) ([]*model.ConnectorChangeBatch, error)
	ListChangeBatchesOfSyncs(ctx context.Context, workspaceID string, syncIDs []string) (map[string][]*model.ConnectorChangeBatch, error)
	ListConnectorChangeBatchesAfter(ctx context.Context, workspaceID, connectorID, table string, afterSeq, toSeq int64) ([]*model.ConnectorChangeBatch, error)
	ListExpiredChangeBatches(ctx context.Context, before time.Time, limit int) ([]*model.ConnectorChangeBatch, error)
	ListReplacedSnapshots(ctx context.Context, before time.Time, after model.ReplacedSnapshotCursor, limit int) (
		[]*model.ReplacedSnapshot, model.ReplacedSnapshotCursor, error)
	ListPinnedSnapshotKeys(ctx context.Context) ([]string, error)
	ListConnectorDocuments(ctx context.Context, workspaceID, setID, after string, limit int) ([]model.ConnectorDocument, error)
	ListFoundryDocumentPurges(ctx context.Context, before time.Time, limit int) ([]*model.FoundryDocumentPurge, error)
	FoundryDocumentSetSpend(ctx context.Context, workspaceID string, setIDs []string, month time.Time) (map[string]model.FoundryDocumentSetSpend, error)
	SumFoundryDocumentSetSpend(ctx context.Context, workspaceID, connectorKind string, month time.Time) (int64, error)

	// Foundry event sources (connector kind events): their state, batches,
	// tokens and purge (foundry_event_sources.go)
	EventSendState(ctx context.Context, workspaceID, connectorID string) (model.FoundryEventSourceState, error)
	EventBatchByToken(ctx context.Context, workspaceID, connectorID, clientToken string) (*model.FoundryEventBatch, error)
	ListFoundryEventBatches(ctx context.Context, workspaceID, connectorID string, limit int) (model.FoundryEventBatchList, error)
	SumFoundryEventBatches(ctx context.Context, workspaceID string, since time.Time) (model.FoundryEventTotals, error)
	EventBatchesAfter(ctx context.Context, connectorID string, after int64, budget events.ReadBudget) (events.Schema, []events.Batch, error)
	EventTable(ctx context.Context, connectorID string) (events.Schema, int64, string, error)
	EventBacklog(ctx context.Context, connectorID string, after int64, budget events.ReadBudget) (events.Backlog, error)
	ListFoundryEventSourceTokens(ctx context.Context, workspaceID, connectorID string, limit int) ([]*model.FoundryEventSourceToken, error)
	GetLiveFoundryEventSourceToken(ctx context.Context, workspaceID, connectorID, id string) (*model.FoundryEventSourceToken, error)
	ListFoundryEventBatchPurges(ctx context.Context, deletedBefore time.Time, limit int) ([]*model.FoundryEventBatch, error)
	ListFoundryEventSourcePurges(ctx context.Context, deletedBefore time.Time, after model.FoundryEventSourcePurge, limit int) ([]model.FoundryEventSourcePurge, error)
	// What a Helix Gateway pushed to a SharePoint Server connection (foundry_gateway.go).
	GatewayHandshake(ctx context.Context, workspaceID, connectorID string) (gateway.HandshakeAnswer, error)
	GatewaySeq(ctx context.Context, connectorID string) (int64, error)
	GatewayRows(ctx context.Context, connectorID string, after int64, limit int) ([]gateway.Row, error)
	GatewaySnapshot(ctx context.Context, connectorID string) (gateway.Snapshot, time.Time, bool, error)
	GatewaySnapshotAt(ctx context.Context, connectorID string) (time.Time, bool, error)
	ListGatewayDocumentItems(ctx context.Context, connectorIDs []string) (map[string]map[string]string, error)

	// Foundry ontologies, each bound to one tenant database
	GetFoundryOntology(ctx context.Context, workspaceID, id string) (*model.FoundryOntology, error)
	GetFoundryOntologyByClientToken(ctx context.Context, workspaceID, clientToken string) (*model.FoundryOntology, error)
	GetFoundryOntologyByTenant(ctx context.Context, tenantID string) (*model.FoundryOntology, error)
	ListFoundryOntologies(ctx context.Context, workspaceID, pageToken string, limit int) ([]*model.FoundryOntology, string, error)
	GetOntologyVersion(ctx context.Context, ontologyID, id string) (*model.OntologyVersion, error)
	GetCurrentOntologyVersion(ctx context.Context, ontologyID string) (*model.OntologyVersion, error)
	ListOntologyVersions(ctx context.Context, ontologyID string, limit int) ([]*model.OntologyVersion, error)
	NewestFinishedOntologyVersion(ctx context.Context, ontologyID string) (string, error)
	GetActiveOntologyGeneration(ctx context.Context, ontologyID string) (*model.OntologyGeneration, error)
	ListDueFoundryRefreshes(ctx context.Context, afterDue time.Time, afterID string, limit int) ([]*model.FoundryOntology, error)
	ListFoundryRereads(ctx context.Context, classes []string, afterID string, limit int) ([]*model.FoundryOntology, error)
	ListFoundryAllowanceWaits(ctx context.Context, afterID string, limit int) ([]*model.FoundryOntology, error)
	GetOntologyGeneration(ctx context.Context, ontologyID, id string) (*model.OntologyGeneration, error)
	CountOntologyGenerationsAhead(ctx context.Context, gen *model.OntologyGeneration, lane model.OntologyGenerationLane) (int, error)
	ListOntologyGenerations(ctx context.Context, ontologyID string, limit int) ([]*model.OntologyGeneration, error)
	// Subgraph plans and their steps, and subgraph reviews (ontology_plans.go, subgraph_reviews.go).
	GetOntologyPlan(ctx context.Context, ontologyID, id string) (*model.OntologyPlan, error)
	LiveOntologyPlan(ctx context.Context, ontologyID string) (*model.OntologyPlan, error)
	ListLiveOntologyPlans(ctx context.Context, ontologyIDs []string) (map[string]*model.OntologyPlan, error)
	ListPlanSteps(ctx context.Context, planID string) ([]*model.OntologyGeneration, error)
	ListPlanStepEntries(ctx context.Context, planIDs []string) (map[string]int, error)
	ListPlanStepResults(ctx context.Context, planID string) ([]model.PlanStepResult, error)
	ListOntologyRateSamples(ctx context.Context, workspaceID string, limit int) ([]model.OntologyRateSample, error)
	ListOntologyStepRateSamples(ctx context.Context, workspaceID string, limit int) ([]model.OntologyRateSample, error)
	ListRunningPlans(ctx context.Context, limit int) ([]*model.OntologyPlan, error)
	ListAllowanceHeldPlans(ctx context.Context, afterID string, limit int) ([]*model.OntologyPlan, error)
	ListSubgraphReviews(ctx context.Context, ontologyID string) ([]model.OntologySubgraphReview, error)

	ListFoundryLoadDecisions(ctx context.Context, loadID, afterID string, documentIDs []string, limit int) ([]*model.FoundryReviewDecision, error)
	ListFoundryLoadAliasesNamed(ctx context.Context, loadID string, keys []int64) ([]*model.FoundryReviewDecision, error)
	FillFoundryLoadNameKeys(ctx context.Context, loadID string) (int, error)
	FoundryLoadHasAliases(ctx context.Context, loadID string) (bool, error)
	ListFoundryReviewDecisions(ctx context.Context, ontologyID, afterID string, documentIDs []string, limit int) ([]*model.FoundryReviewDecision, error)
	ListFoundryShownDecisions(ctx context.Context, ontologyID, afterID string, limit int) ([]*model.FoundryReviewDecision, error)
	GetFoundryReviewDecision(ctx context.Context, ontologyID, id string) (*model.FoundryReviewDecision, error)
	GetFoundryReviewLabel(ctx context.Context, ontologyID, id string) (*model.FoundryReviewLabel, error)
	ListFoundryReviewLabels(ctx context.Context, ontologyID, afterID string, limit int) ([]*model.FoundryReviewLabel, error)
	FoundryReviewLabelsOf(ctx context.Context, ontologyID, docID string, span model.FoundryClaimSpan, claimKey, factKey *string) ([]*model.FoundryReviewLabel, error)

	// The review cards index (foundry_review_cards.go)
	ListFoundryClaimDecisions(ctx context.Context, ontologyID string, docIDs []string) ([]*model.FoundryReviewDecision, error)
	ListFoundryReviewSummaries(ctx context.Context, workspaceID string) (model.FoundryReviewSummaries, error)
	FoundryReviewIndexing(ctx context.Context, loadID string) (bool, error)
	ListFoundryReviewCards(ctx context.Context, ontologyID, loadID string, filter model.FoundryReviewCardFilter,
		after *model.FoundryReviewCardCursor, limit int) ([]*model.FoundryReviewListedCard, error)
	ListFoundryReviewNameDecisions(ctx context.Context, ontologyID string, names [][2]string) ([]*model.FoundryReviewNameDecisions, error)
	FoundryReviewPrecision(ctx context.Context, ontologyID string) (model.FoundryReviewPrecision, error)
	ListFoundryReviewRechecks(ctx context.Context, ontologyID, userID string, limit int) ([]*model.FoundryReviewDecision, []*model.FoundryReviewLabel, error)
	ListFoundryReviewLabelsAt(ctx context.Context, ontologyID string, draws []model.FoundryReviewDraw) ([]*model.FoundryReviewLabel, error)
	ListFoundryReviewDraws(ctx context.Context, ontologyID, loadID string) ([]model.FoundryReviewDraw, error)
	FoundryReviewDrawPools(ctx context.Context, loadID string) ([6]reviewcards.Pool, error)
	FoundryReviewQuoteDocuments(ctx context.Context, loadID string, band, target, limit int) ([]string, error)
	FoundryReviewPlacesTaken(ctx context.Context, ontologyID, loadID, docID string) (map[string]bool, error)
	ListFoundryReviewDecisionsByID(ctx context.Context, ontologyID string, ids []string, withdraws bool) ([]*model.FoundryReviewDecision, error)
	GetFoundryReviewCard(ctx context.Context, loadID string, cardID reviewcards.ID) (card *reviewcards.Card, open bool, err error)

	// Foundry document sets, documents and the Data layout, per workspace
	GetFoundryDocumentSet(ctx context.Context, workspaceID, id string) (*model.FoundryDocumentSet, error)
	ListFoundryDocumentSets(ctx context.Context, workspaceID string) ([]*model.FoundryDocumentSet, error)
	ListFoundryLiveDocumentSetIDs(ctx context.Context, workspaceID string) ([]string, error)
	GetFoundryDocument(ctx context.Context, workspaceID, id string) (*model.FoundryDocument, error)
	CountFoundryDocuments(ctx context.Context, workspaceID string, pendingSince time.Time) (int, error)
	CountFoundryDocumentsBySet(ctx context.Context, workspaceID string, setIDs []string) (map[string]int, error)
	ListFoundryDocuments(ctx context.Context, workspaceID, setID, pageToken string, limit int) ([]*model.FoundryDocument, string, error)
	ListUploadedFoundryDocuments(ctx context.Context, workspaceID, setID string, limit int) ([]*model.FoundryDocument, error)
	ListReadFoundryTableDocuments(ctx context.Context, workspaceID string, setIDs []string) ([]*model.FoundryDocument, error)
	CountReadableFoundryTextDocuments(ctx context.Context, workspaceID string, setIDs []string) (int, error)
	ListFoundryDocumentsByID(ctx context.Context, workspaceID string, ids []string) (map[string]*model.FoundryDocument, error)
	GetFoundryDataLayout(ctx context.Context, workspaceID string) (*model.FoundryDataLayout, error)

	// Foundry loads and graph jobs, per ontology
	GetOntologyVersionScope(ctx context.Context, ontologyID, versionID string) ([]string, error)
	GetOntologyVersionSources(ctx context.Context, ontologyID, versionID string) (*model.OntologyVersionSources, error)
	ListOntologyVersionSources(ctx context.Context, versionIDs []string) (map[string]*model.OntologyVersionSources, error)
	GetOntologyVersionMappings(ctx context.Context, ontologyID, versionID string) (string, error)
	GetOntologyVersionSubgraphs(ctx context.Context, ontologyID, versionID string) ([]model.OntologyVersionSubgraph, error)
	ListFoundryOntologyDocuments(ctx context.Context, workspaceID, currentLoadID string, scope []string, held *[]string, filter model.FoundryDocumentFilter,
		pageToken string, limit int) ([]*model.FoundryDocument, string, error)
	FoundryLoadHoldsDocument(ctx context.Context, loadID, documentID string) (bool, error)
	ListPendingFoundryDocuments(ctx context.Context, loadID string) ([]*model.FoundryDocument, error)
	ListRemovedFoundryDocuments(ctx context.Context, loadID string) ([]string, error)
	GetFoundryDocumentExtraction(ctx context.Context, loadID, documentID string) (*model.FoundryDocumentExtraction, error)
	ListFoundryDocumentExtractions(ctx context.Context, loadID string, documentIDs []string) (map[string]*model.FoundryDocumentExtraction, error)
	GetFoundryLoad(ctx context.Context, ontologyID, id string) (*model.FoundryLoad, error)
	ListFoundryLoadsByID(ctx context.Context, ids []string) (map[string]*model.FoundryLoad, error)
	ListFoundryLoads(ctx context.Context, ontologyID string) ([]*model.FoundryLoad, error)
	ListFoundryLoadJobs(ctx context.Context, loadIDs []string, newest int) (map[string]model.FoundryLoadJobs, error)
	ListFoundryLoadUnread(ctx context.Context, loadIDs []string) (map[string]model.FoundryLoadUnread, error)
	GetActiveFoundryGraphJob(ctx context.Context, ontologyID string) (*model.FoundryGraphJob, error)
	ListActiveFoundryGraphJobs(ctx context.Context, ontologyIDs []string) (map[string]*model.FoundryGraphJob, error)
	ListLatestFoundryGraphJobs(ctx context.Context, ontologyIDs []string, kind model.FoundryGraphJobKind) (map[string]*model.FoundryGraphJob, error)
	GetFoundryGraphJob(ctx context.Context, ontologyID, id string) (*model.FoundryGraphJob, error)
	GetFoundryLoadJob(ctx context.Context, ontologyID, loadID string) (*model.FoundryGraphJob, error)
	GetFoundryGraphJobByClientToken(ctx context.Context, ontologyID, clientToken string) (*model.FoundryGraphJob, error)
	SumFoundryGraphJobSpend(ctx context.Context, workspaceID string, since time.Time) (int64, error)
	GetFoundryQuestion(ctx context.Context, ontologyID, id string) (*model.FoundryQuestion, error)
	GetFoundryQuestionByClientToken(ctx context.Context, ontologyID, clientToken string) (*model.FoundryQuestion, error)
	ListFoundryQuestions(ctx context.Context, ontologyID, threadID, pageToken string, limit int, grantee *access.Principal) ([]*model.FoundryQuestion, string, error)
	ListFoundryQuestionHistory(ctx context.Context, q *model.FoundryQuestion, limit int) ([]*model.FoundryQuestion, error)
	ListFoundryQuestionThreadScopes(ctx context.Context, q *model.FoundryQuestion, limit int) ([]model.ThreadScopeRow, error)
	ListFoundryQuestionEvents(ctx context.Context, questionID string, afterSeq, limit int) ([]model.FoundryQuestionEvent, error)
	SumFoundryQuestionSpend(ctx context.Context, workspaceID string, since time.Time) (model.FoundryQuestionSpend, error)
	// What loads and questions spent on each UTC day from since on (Settings › Usage's days).
	ListFoundryUsageDays(ctx context.Context, workspaceID string, since time.Time) ([]model.FoundryUsageDay, error)
	SumFoundryGranteeQuestionSpend(ctx context.Context, workspaceID string, grantee access.Principal, since time.Time) (model.FoundryQuestionSpend, error)
	// The caller's own ratings of answers, by question ID, of those that have one.
	ListFoundryQuestionRatings(ctx context.Context, userID string, questionIDs []string) (map[string]model.FoundryQuestionRating, error)

	// Foundry People enrichment: consent, each load's step, the ledger and the sweep
	GetFoundryEnrichmentConsent(ctx context.Context, workspaceID string) (*model.FoundryEnrichmentConsent, error)
	GetFoundryEnrichmentSettings(ctx context.Context, workspaceID string, since time.Time) (model.FoundryEnrichmentSettings, error)
	GetFoundryLoadEnrichment(ctx context.Context, loadID string) (*model.FoundryLoadEnrichment, error)
	ListFoundryLoadEnrichments(ctx context.Context, loadIDs []string) (map[string]*model.FoundryLoadEnrichment, error)
	ListFoundryLoadSources(ctx context.Context, loadIDs []string) (map[string][]model.FoundryLoadSource, error)
	ListFoundryLoadDocumentSets(ctx context.Context, loadID string) ([]model.FoundryLoadDocumentSet, error)
	GetLatestFoundryEnrichmentResults(ctx context.Context, ontologyID string) (*model.FoundryLoadEnrichment, error)
	GetLatestFoundryEnrichmentApplied(ctx context.Context, ontologyID string) (*model.FoundryLoadEnrichment, error)
	GetFoundryEnrichmentLedger(ctx context.Context, workspaceID string, since time.Time) (model.FoundryEnrichmentLedger, error)
	GetFoundryEnrichmentProvider(ctx context.Context, provider string) (*model.FoundryEnrichmentProvider, error)
	CheckFoundryLoadEnrichment(ctx context.Context, loadID, provider string) (model.FoundryEnrichmentChecks, error)
	ListFoundryEnrichmentSweeps(ctx context.Context, callsBefore, supersededBefore, wholeBefore time.Time, limit int) ([]model.FoundryEnrichmentSweep, error)
	ListFoundryEnrichmentPurges(ctx context.Context, maxAttempts, limit int) ([]*model.FoundryEnrichmentPurge, error)
	FoundryLoadWithdraws(ctx context.Context, ontologyID, loadID string) (bool, error)

	// Foundry source grants and what current loads hold
	ListFoundryAccessGrants(ctx context.Context, workspaceID string, principals []access.Principal) ([]model.FoundryAccessGrant, error)
	ListFoundryAccessWorkflowsOff(ctx context.Context, workspaceID string, principals []access.Principal) ([]access.Principal, error)
	ListFoundryAccessSyncsOn(ctx context.Context, workspaceID string, principals []access.Principal) ([]access.Principal, error)
	ListFoundryAccessSyncStatusOn(ctx context.Context, workspaceID string, principals []access.Principal) ([]access.Principal, error)
	ListFoundryAccessOntologyLimits(ctx context.Context, workspaceID string) ([]model.FoundryAccessOntologyLimit, error)
	// Subgraph grants as stored (not expanded), and the version of each
	// ontology's current load, which their expansion reads them at.
	ListFoundryAccessSubgraphGrants(ctx context.Context, workspaceID string, principals []access.Principal) ([]model.FoundryAccessSubgraphGrant, error)
	ListFoundryCurrentLoadVersions(ctx context.Context, workspaceID string, ontologyIDs []string) (map[string]string, error)
	ListFoundryOntologySplits(ctx context.Context, workspaceID string, ontologyIDs []string) (map[string]model.FoundryOntologySplits, error)
	ListFoundryCurrentLoadInputs(ctx context.Context, workspaceID string, ontologyIDs []string) (map[string]model.FoundryLoadInputs, error)
	ListFoundryLoadInputs(ctx context.Context, workspaceID string, loadIDs []string) (map[string]model.FoundryLoadInputs, error)
	FoundryLoadHoldings(ctx context.Context, workspaceID, loadID string) (access.Holdings, error)
	SetFoundryQuestionSeen(ctx context.Context, questionID string, seen *access.Inputs, items []access.ItemRef) error
	FoundryVersionInputs(ctx context.Context, workspaceID, ontologyID, versionID string) (access.Inputs, error)
	// SourceSharingFor is what a reader (a person by email, nil for an
	// agent's key) reads of each connector whose source's permissions are
	// stored; ListSourceAudiences is those permissions as owners and admins
	// see them, and SourcePeopleByEmail whom of a workspace's people they
	// match.
	SourceSharingFor(ctx context.Context, workspaceID string, reader *connector.Email) ([]model.FoundrySourceSharing, error)
	ListSourceAudiences(ctx context.Context, workspaceID string) ([]model.FoundrySourceAudience, error)
	SourcePeopleByEmail(ctx context.Context, workspaceID string, emails []connector.Email) (map[connector.Email][]model.FoundrySourcePerson, error)
	IsFoundryMemberRestricted(ctx context.Context, workspaceID, userID string) (bool, error)
	ListFoundryRestrictedMembers(ctx context.Context, workspaceID string) ([]string, error)
	ListFoundryTeams(ctx context.Context, workspaceID string) ([]model.FoundryTeam, error)
	FoundryTeamsOf(ctx context.Context, workspaceID, userID string) ([]string, error)
	ListFoundryOntologiesHoldingDocument(ctx context.Context, workspaceID, documentID string) ([]string, error)

	// Foundry model providers: the workspace's setting and its configs
	GetFoundryAIView(ctx context.Context, workspaceID string) (model.FoundryAIView, error)
	GetActiveFoundryAIConfig(ctx context.Context, workspaceID string) (*model.FoundryAIConfig, error)

	// Foundry self-healing: an ontology's findings and the audits that
	// found them (foundry_heal.go)
	ListFoundryHealFindings(ctx context.Context, ontologyID string) ([]*model.FoundryHealFinding, error)
	GetFoundryHealFinding(ctx context.Context, ontologyID, fingerprint string) (*model.FoundryHealFinding, error)
	GetLatestFoundryHealRun(ctx context.Context, ontologyID string) (*model.FoundryHealRun, error)
	GetLatestCompleteFoundryHealRun(ctx context.Context, ontologyID string) (*model.FoundryHealRun, error)
	FoundryHealLoadChanged(ctx context.Context, runID, ontologyID, loadID string) (bool, error)
	ListFoundryHealDocuments(ctx context.Context, loadID, after string, limit int) ([]string, error)

	// Foundry workflows: an ontology's workflows, their runs and what the
	// runs recorded (foundry_workflows.go)
	GetFoundryWorkflow(ctx context.Context, ontologyID, id string) (*model.FoundryWorkflow, error)
	GetFoundryWorkflowByClientToken(ctx context.Context, ontologyID, clientToken string) (*model.FoundryWorkflow, error)
	ListFoundryWorkflows(ctx context.Context, ontologyID string, withAutomations bool, pageToken string, limit int) ([]*model.FoundryWorkflow, string, error)
	GetFoundryWorkflowRun(ctx context.Context, ontologyID, id string) (*model.FoundryWorkflowRun, error)
	GetFoundryWorkflowRunInWorkspace(ctx context.Context, workspaceID, id string) (*model.FoundryWorkflowRun, error)
	GetFoundryWorkflowRunByClientToken(ctx context.Context, workflowID, clientToken string) (*model.FoundryWorkflowRun, error)
	ListFoundryWorkflowRuns(ctx context.Context, workflowID string, startedBy *access.Principal, pageToken string, limit int) ([]*model.FoundryWorkflowRun, string, error)
	TallyFoundryWorkflowRuns(ctx context.Context, workflowIDs []string, by access.Principal) (map[string]model.FoundryWorkflowRunTally, error)
	ListFoundryWorkflowInsightRuns(ctx context.Context, ontologyID, workflowID string, startedBy *access.Principal, withAutomations bool,
		from, to time.Time, limit int) ([]model.FoundryWorkflowInsightRun, error)
	ListFoundryWorkflowRunAccesses(ctx context.Context, runID string, afterSeq int32, limit int) ([]*model.FoundryWorkflowAccess, bool, error)
	GetFoundryWorkflowRunAssessment(ctx context.Context, runID string) (*model.FoundryWorkflowAssessment, error)
	ListFoundryWorkflowRunAssessments(ctx context.Context, runIDs []string) (map[string]*model.FoundryWorkflowAssessment, error)
	CountFoundryWorkflowVerdicts(ctx context.Context, workflowIDs []string) (map[string]map[string]int64, error)
	SumFoundryWorkflowAssessmentSpend(ctx context.Context, workspaceID string, since time.Time) (int64, error)
	SumFoundryReviewAdviceSpend(ctx context.Context, workspaceID string, month time.Time) (int64, error)
	LatestFoundryWorkflowAssessments(ctx context.Context, workflowIDs []string) (map[string]*model.FoundryWorkflowAssessment, error)
	// Automations' workflows (foundry_automation_workflows.go)
	GetFoundryAutomationWorkflowRun(ctx context.Context, automationRunID, ontologyID string) (*model.FoundryWorkflowRun, error)
	ListFoundryAutomationOntologies(ctx context.Context, workspaceID string, automationIDs []string) (map[string][]model.FoundryAutomationOntology, error)
	ListFoundryAutomationRunOntologies(ctx context.Context, automationRunID string) ([]model.FoundryAutomationRunOntology, error)

	// The Assistant (foundry_agent.go)
	GetFoundryAgentThread(ctx context.Context, workspaceID, id string) (*model.FoundryAgentThread, error)
	ListFoundryAgentThreads(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, keep func(*model.FoundryAgentThread) bool,
		pageToken string, limit int) ([]*model.FoundryAgentThread, string, error)
	GetFoundryAgentTurn(ctx context.Context, workspaceID, id string) (*model.FoundryAgentTurn, error)
	GetFoundryAgentTurnByClientToken(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, clientToken string) (*model.FoundryAgentTurn, error)
	ListFoundryAgentTurns(ctx context.Context, threadID string, limit int) ([]*model.FoundryAgentTurn, error)
	// FoundryAgentThreadToTitle is the live chat whose first turn is turnID.
	FoundryAgentThreadToTitle(ctx context.Context, workspaceID, turnID string) (*model.FoundryAgentThread, error)
	ListFoundryAgentEvents(ctx context.Context, turnID string, afterSeq, limit int) ([]model.FoundryAgentEvent, error)
	ListFoundryAgentMessages(ctx context.Context, threadID string) ([]model.FoundryAgentMessage, error)
	GetFoundryAgentAction(ctx context.Context, workspaceID, id string) (*model.FoundryAgentAction, error)
	GetFoundryAgentActionByPayload(ctx context.Context, turnID, payloadHash string) (*model.FoundryAgentAction, error)
	ListFoundryAgentActions(ctx context.Context, threadID string) ([]*model.FoundryAgentAction, error)
	// How a person keeps their threads: groups and auto-settle (foundry_agent_organize.go)
	GetFoundryAgentThreadKeeping(ctx context.Context, workspaceID, userID string) (model.FoundryAgentThreadKeeping, error)

	// Each person's own Gmail sign-in, which Founder reads their mail with (foundry_gmail.go)
	GetFoundryGmailAccount(ctx context.Context, workspaceID, userID string) (*model.GmailAccount, error)
	CountFoundryGmailSub(ctx context.Context, googleSub string) (int, error)
	GetFoundryGmailApproval(ctx context.Context, turnID string) (*model.GmailApproval, error)
	// The emails Founder drafted, and what of their chat they are checked
	// against (foundry_gmail_drafts.go)
	GetFoundryGmailDraft(ctx context.Context, workspaceID, userID, id string) (*model.GmailDraft, error)
	ListFoundryGmailDrafts(ctx context.Context, threadID string) ([]*model.GmailDraft, error)
	ListFoundryAgentPersonWords(ctx context.Context, threadID string) ([]string, error)
	ListFoundryAgentToolCalls(ctx context.Context, threadID string) ([]model.FoundryAgentToolCall, error)

	// Helix Foundry for Slack: installs, links, threads and replies (foundry_slack.go)
	GetFoundrySlackInstall(ctx context.Context, workspaceID string) (*model.SlackInstall, error)
	GetFoundrySlackInstallByTeam(ctx context.Context, teamID string) (*model.SlackInstall, error)
	GetFoundrySlackInstallByEnterprise(ctx context.Context, enterpriseID string) (*model.SlackInstall, error)
	GetFoundrySlackInstallByID(ctx context.Context, id string) (*model.SlackInstall, error)
	GetFoundrySlackInstallToken(ctx context.Context, installID string) (model.SlackSealedToken, error)
	GetFoundrySlackUserToken(ctx context.Context, installID, userID string) (*model.SlackUserToken, error)
	GetFoundrySlackUserTokenBySlackUser(ctx context.Context, installID, slackUserID string) (*model.SlackUserToken, error)
	ListFoundrySlackUninstalls(ctx context.Context, limit int) ([]*model.SlackInstall, error)
	GetFoundrySlackLink(ctx context.Context, installID, slackUserID string) (*model.SlackLink, error)
	ListFoundrySlackLinks(ctx context.Context, installID string) ([]*model.SlackLink, error)
	GetFoundrySlackLinkToken(ctx context.Context, tokenHash string) (*model.SlackLinkToken, error)
	GetFoundrySlackThread(ctx context.Context, installID, channelID, threadTS, slackUserID string) (*model.SlackThread, error)
	GetFoundrySlackReply(ctx context.Context, turnID string) (*model.SlackReply, error)
	ListFoundrySlackFollows(ctx context.Context, installID, channelID, threadTS string) ([]*model.SlackReply, error)
	CountFoundrySlackFollows(ctx context.Context, installID string) (int, error)
	ListFoundrySlackThreadMappings(ctx context.Context, installID, channelID, threadTS string) ([]*model.SlackThread, error)
	// Bot mode (L2): what a credential reads as a workspace's live bot
	// (ErrNotFound when it is none), whether it is any install's; the bots' keys of revoked installs, for the sweep to revoke
	// and forget; and who has spoken to the bot in a thread.
	FoundrySlackBotScope(ctx context.Context, workspaceID, credentialID string) (model.SlackBotScope, error)
	IsFoundrySlackBotCredential(ctx context.Context, credentialID string) (bool, error)
	ListFoundrySlackRetiredBots(ctx context.Context, limit int) ([]*model.SlackInstall, error)
	ForgetFoundrySlackBot(ctx context.Context, installID, credentialID string) error
	IsFoundrySlackThreadPerson(ctx context.Context, threadID, slackUserID string) (bool, error)
	CountFoundrySlackUserMessages(ctx context.Context, installID, slackUserID, intakeID string, window time.Duration) (int, error)

	// Helix Foundry for Slack's relay (L3): links, relayed installs, what
	// waits for a claim, what proxied calls may name and daily counts
	// (foundry_relay.go); a local install's access requests (foundry_slack.go)
	GetFoundryRelayLinkByToken(ctx context.Context, tokenHash string) (*model.RelayLink, error)
	ListFoundryRelayLinks(ctx context.Context, workspaceID string) ([]*model.RelayLink, error)
	ListFoundryRelayInstalls(ctx context.Context, linkID string) ([]*model.SlackInstall, error)
	GetFoundryRelayInstall(ctx context.Context, linkID, localWorkspaceID string) (*model.SlackInstall, error)
	FoundryRelayWaiting(ctx context.Context, linkID string) (bool, error)
	SeenFoundryRelayChannel(ctx context.Context, installID, channelID string) (time.Duration, bool, error)
	KnowsFoundryRelayUsers(ctx context.Context, installID string, userIDs []string) (bool, error)
	GetFoundryRelayUsage(ctx context.Context, linkID string, day time.Time) (model.RelayUsage, error)
	ListFoundrySlackAccessRequests(ctx context.Context, installID string) ([]*model.SlackAccessRequest, error)

	// The Slack data connector on Helix's Slack app: feeds, their buffer,
	// the day mirror's index and the backfill (foundry_slack_feed.go)
	GetFoundrySlackFeed(ctx context.Context, connectorID string) (*model.SlackFeed, error)
	FoundrySlackFeedAfter(ctx context.Context, feedID string, after int64, budget model.SlackFeedBudget) ([]model.SlackFeedRow, error)
	FoundrySlackDaysAfter(ctx context.Context, feedID string, seq int64) ([]model.SlackFeedDay, error)
	ListFoundrySlackFeedChannels(ctx context.Context, feedID string) ([]model.SlackChannelJoin, error)
	DueFoundrySlackBackfill(ctx context.Context, method model.SlackSlotMethod, limit int) ([]model.SlackBackfillWork, error)
	FoundrySlackBackfillProgress(ctx context.Context, feedID string) (model.SlackBackfillProgress, error)
	ListFoundrySlackOrphans(ctx context.Context, retention time.Duration, limit int) ([]*model.SlackFeed, error)
	ListFoundrySlackFeeds(ctx context.Context, after string, limit int) ([]*model.SlackFeed, error)

	// Dashboards and their public snapshots (foundry_dashboards.go)
	GetFoundryDashboard(ctx context.Context, workspaceID, id string) (*model.FoundryDashboard, error)
	GetFoundryDashboardByClientToken(ctx context.Context, workspaceID, userID, clientToken string) (*model.FoundryDashboard, error)
	ListFoundryDashboards(ctx context.Context, workspaceID string, pinnedOnly bool) ([]*model.FoundryDashboard, error)
	GetSharedFoundryDashboard(ctx context.Context, tokenSHA256 string) (*model.FoundryDashboardShare, error)
	GetFoundryDashboardSettings(ctx context.Context, workspaceID string) (model.FoundryDashboardSettings, error)

	// How the workspace's answers read (foundry_answer_settings.go)
	GetFoundryAnswerSettings(ctx context.Context, workspaceID string) (model.FoundryAnswerSettings, error)

	// What the workspace's admins and members may do in each area: every
	// call of theirs reads it (foundry_role_permissions.go)
	GetFoundryRolePermissions(ctx context.Context, workspaceID string) (model.FoundryRolePermissions, error)

	// Automations and their runs (foundry_automations.go)
	GetFoundryAutomation(ctx context.Context, workspaceID, id string) (*model.FoundryAutomation, error)
	GetFoundryAutomationByClientToken(ctx context.Context, workspaceID, ownerUserID, clientToken string) (*model.FoundryAutomation, error)
	ListFoundryAutomations(ctx context.Context, workspaceID string) ([]*model.FoundryAutomation, error)
	FoundryAutomationRunStats(ctx context.Context, workspaceID string, since time.Time) (*model.FoundryAutomationRunStats, error)
	GetFoundryAutomationRun(ctx context.Context, workspaceID, id string) (*model.FoundryAutomationRun, error)
	ListFoundryAutomationRuns(ctx context.Context, automationID, pageToken string, limit int) ([]*model.FoundryAutomationRun, string, error)
	ListFoundryAutomationRunNodes(ctx context.Context, runID string) ([]*model.FoundryAutomationRunNode, error)
	ListFoundryAutomationRunNodeTurns(ctx context.Context, runID string) ([]*model.FoundryAutomationRunNodeTurn, error)
	GetFoundryAutomationNotice(ctx context.Context, n *model.FoundryNotification) (*model.FoundryAutomationNotice, error)
	DueFoundryAutomationSchedules(ctx context.Context, limit int) ([]*model.FoundryAutomation, error)
	WatchedFoundryAutomations(ctx context.Context, every time.Duration, limit int) ([]*model.FoundryAutomation, error)
	FindFoundryAutomationEnded(ctx context.Context, a *model.FoundryAutomation, settle time.Duration, limit int) ([]model.FoundryAutomationEnded, error)

	// Suggestions for a new automation (foundry_automation_suggestions.go)
	GetFoundryAutomationSuggestions(ctx context.Context, ontologyID, versionID string) (*model.FoundryAutomationSuggestions, error)
	SumFoundryAssistantSpend(ctx context.Context, workspaceID string, since time.Time) (int64, error)

	// Company research (foundry_company_research.go)
	GetFoundryCompanyResearch(ctx context.Context, workspaceID, id string) (*model.FoundryCompanyResearch, error)

	// The workspace's audit log (foundry_audit.go)
	ListFoundryAuditEvents(ctx context.Context, q audit.Query) (audit.Page, error)

	// What AI work has cost (foundry_ai_spend.go)
	SumFoundryAISpend(ctx context.Context, workspaceID string, since time.Time) (map[model.AIWork]model.AISpent, error)
}

// Store is ReadStore plus every write.
type Store interface {
	ReadStore

	// WithTx runs fn in a single transaction; the Store passed to fn is tx-scoped.
	WithTx(ctx context.Context, fn func(Store) error) error

	CreateConnector(ctx context.Context, c *model.Connector) error
	UpdateConnector(ctx context.Context, workspaceID, id string, update model.ConnectorUpdate) error
	DeleteConnector(ctx context.Context, workspaceID, id string) error
	DeleteWorkspaceConnectors(ctx context.Context, workspaceID string) error
	// BreakConnectorAccounts marks every connector of the workspace whose
	// account acts as userID as needing signing in again, for reason (a
	// ports.Account* reason), and stops it syncing. Its host calls it in the
	// transaction that removes the member.
	BreakConnectorAccounts(ctx context.Context, workspaceID, userID, reason string) error
	BreakConnectorAccount(ctx context.Context, workspaceID, connectorID string, generation int, reason string) (bool, error)
	MarkConnectorAccountChecked(ctx context.Context, workspaceID, connectorID string) error
	RenewConnectorSecret(ctx context.Context, workspaceID, connectorID string, was, sealed []byte, keyID string) (bool, error)
	DeferConnectorAccountCheck(ctx context.Context, workspaceID, connectorID string, checkedAt time.Time) error
	DeleteConnectorAccountPurge(ctx context.Context, id string) error
	RetryConnectorAccountPurge(ctx context.Context, id, lastError string, after time.Duration) error
	// Connector sign-ins (connector_sign_ins.go): started, authorized, then
	// claimed by the one finish that ends them.
	StartConnectorSignIn(ctx context.Context, start model.ConnectorSignInStart) (*model.ConnectorSignIn, error)
	SetConnectorSignInVerifier(ctx context.Context, workspaceID, id string, ciphertext []byte, keyID string) error
	AuthorizeConnectorSignIn(ctx context.Context, workspaceID, id string, ttl, stale time.Duration) error
	ClaimConnectorSignIn(ctx context.Context, workspaceID, id string) error
	SetConnectorSignInAccount(ctx context.Context, workspaceID, id, accountID string) error
	FailConnectorSignIn(ctx context.Context, workspaceID, id string, end model.ConnectorSignInEnd) error
	ConnectConnectorSignIn(ctx context.Context, c model.ConnectorSignInConnect) error
	DeleteEndedConnectorSignIns(ctx context.Context, after time.Duration, limit int) (int, error)
	EnqueueConnectorSync(ctx context.Context, sync *model.ConnectorSync) error
	EnqueueConnectorFollowUp(ctx context.Context, sync *model.ConnectorSync) (*model.ConnectorSync, error)
	ClaimConnectorSync(ctx context.Context, workerID string, lease time.Duration, maxRunning int) (*model.ConnectorSync, error)
	RenewConnectorSyncLease(ctx context.Context, id, workerID string, lease time.Duration) error
	MarkConnectorSyncProgress(ctx context.Context, id, workerID string, state model.ConnectorSyncState, read bool) error
	FinishConnectorSync(ctx context.Context, id, workerID string, outcome model.ConnectorSyncOutcome) error
	CancelConnectorSync(ctx context.Context, workspaceID, id string, next *time.Time, refreshEvery time.Duration) (*model.ConnectorSync, error)
	RequeueConnectorSync(ctx context.Context, id, workerID string) error
	ConnectorTableTwins(ctx context.Context, names []string) (map[string]string, error)
	UpsertConnectorTable(ctx context.Context, t *model.ConnectorTable, batch *model.ConnectorChangeBatch, workerID string) error
	TouchConnectorTable(ctx context.Context, connectorID, table, syncID string, reconciled bool, workerID string) error
	SetConnectorTablesReconciled(ctx context.Context, connectorID string, tables []string, syncID string, at *time.Time, workerID string) error
	SetConnectorTableCoverage(ctx context.Context, t *model.ConnectorTable, syncID, workerID string) error
	PruneConnectorTables(ctx context.Context, workspaceID, connectorID string, keep []string, syncID, workerID string) ([]string, error)
	DropExcludedConnectorTables(ctx context.Context, workspaceID, connectorID string, excluded []string, syncID, workerID string) ([]string, error)
	QueueDueConnectorSyncs(ctx context.Context, limit int, eventsAfter time.Duration) (int, error)
	UpdateConnectorCursor(ctx context.Context, connectorID string, generation int, cursor json.RawMessage, syncID, workerID string) error
	KeepConnectorReadPart(ctx context.Context, workspaceID, connectorID string, generation int, cursor json.RawMessage, s3Key, syncID, workerID string) error
	ListStrandedConnectorCursors(ctx context.Context, kinds []string, limit int) ([]*model.Connector, error)
	ListCancelledFirstReads(ctx context.Context, kinds []string, within time.Duration, limit int) ([]*model.Connector, error)
	ClearConnectorCursor(ctx context.Context, connectorID string, cursor json.RawMessage) error
	DeleteReplacedSnapshot(ctx context.Context, id string) error
	DeleteConnectorChangeBatch(ctx context.Context, id string) error
	SetConnectorDocumentsOverCap(ctx context.Context, workspaceID, setID string, count int64, syncID, workerID string) error
	EnsureConnectorDocumentSet(ctx context.Context, set *model.FoundryDocumentSet, syncID, workerID string) (string, error)
	ReserveConnectorDocuments(ctx context.Context, workspaceID string, ids []string, syncID, workerID string) error
	PublishConnectorDocuments(ctx context.Context, p model.ConnectorDocumentsPublish, syncID, workerID string) ([]model.FoundryDocumentRead, error)
	DeleteFoundryDocumentPurge(ctx context.Context, documentID string) error
	MarkFoundryDocumentSetSkipped(ctx context.Context, workspaceID, setID string, month time.Time) error
	ClearFoundryDocumentSetSkipped(ctx context.Context, workspaceID, setID, syncID, workerID string) error
	CreateEventSource(ctx context.Context, c *model.Connector, max int) error
	UpdateEventSource(ctx context.Context, workspaceID, id string, update model.EventSourceUpdate) error
	SendFoundryEvents(ctx context.Context, send model.FoundryEventSend) (model.FoundryEventsSent, error)
	CreateFoundryEventSourceToken(ctx context.Context, t *model.FoundryEventSourceToken, maxLive int) error
	RevokeFoundryEventSourceToken(ctx context.Context, workspaceID, connectorID, id string) (*model.FoundryEventSourceToken, error)
	ValidateFoundryEventSourceToken(ctx context.Context, hash string) (*model.FoundryEventSourceToken, error)
	DeleteFoundryEventBatch(ctx context.Context, id string, deletedBefore time.Time) error
	FinishFoundryEventSourcePurge(ctx context.Context, p model.FoundryEventSourcePurge, deletedBefore time.Time) error
	DeleteExpiredEventSyncs(ctx context.Context, finishedBefore time.Time, limit int) (int, error)
	UpsertGatewayDocuments(ctx context.Context, w model.FoundryGatewayWrite, docs []gateway.Document, maxDocuments int) (gateway.DocumentsAnswer, error)
	DeleteGatewayDocuments(ctx context.Context, w model.FoundryGatewayWrite, ids []string) (gateway.DeleteAnswer, error)
	PutGatewayAudiencePart(ctx context.Context, w model.FoundryGatewayWrite, part gateway.AudiencePart, body []byte) (gateway.AudiencesAnswer, error)
	SweepGateway(ctx context.Context, now time.Time, limit int) (int, error)
	CreateFoundryOntology(ctx context.Context, o *model.FoundryOntology) error
	DeleteFoundryOntology(ctx context.Context, workspaceID, id, deleteJobID string) error
	ResumeFoundryOntologyDrain(ctx context.Context, workspaceID, id, deleteJobID string) error
	CreateOntologyVersion(ctx context.Context, v *model.OntologyVersion) error
	SetCurrentOntologyVersion(ctx context.Context, workspaceID, ontologyID, versionID string, expected, by *string) (*model.FoundryLoadMove, error)
	SameFoundrySplitRoot(ctx context.Context, ontologyID, a, b string) (bool, error)
	EnqueueOntologyGeneration(ctx context.Context, gen *model.OntologyGeneration, perHour model.Cap) error
	CreateOntologyPlan(ctx context.Context, p *model.OntologyPlan) error
	UpdateOntologyPlan(ctx context.Context, edit model.OntologyPlanEdit) (*model.OntologyPlan, error)
	AdvanceOntologyPlan(ctx context.Context, args model.AdvanceArgs) (*model.OntologyPlan, error)
	ExpireOntologyPlans(ctx context.Context, now time.Time) (int, error)
	VerifySubgraph(ctx context.Context, r *model.OntologySubgraphReview) error
	SetOntologyGenerationTitle(ctx context.Context, id, title string) error
	ClaimOntologyGeneration(ctx context.Context, workerID string, lease time.Duration, lane model.OntologyGenerationLane, maxRunning int) (*model.OntologyGeneration, error)
	SetOntologyGenerationProgress(ctx context.Context, id, workerID string, progress model.OntologyGenerationProgress) error
	RenewOntologyGenerationLease(ctx context.Context, id, workerID string, lease time.Duration) error
	FinishOntologyGeneration(ctx context.Context, id, workerID string, outcome model.OntologyGenerationOutcome) error
	AnswerOntologyGeneration(ctx context.Context, ontologyID, id string, draftRev uint64, answers []agentquestion.Answer) error
	CancelOntologyGeneration(ctx context.Context, ontologyID, id string) error
	ListOntologyGenerationsAskedBefore(ctx context.Context, asked time.Time, limit int) ([]*model.OntologyGeneration, error)
	SettleFoundryReviewDecision(ctx context.Context, workspaceID string, decision *model.FoundryReviewDecision) error
	SettleFoundryReviews(ctx context.Context, workspaceID, ontologyID, loadID string, items []*model.FoundrySettle, expectOpen bool,
		resend *model.FoundryGraphJob) (refusals []*model.FoundrySettleRefusal, queued bool, err error)
	ListFoundryDecisionsApplied(ctx context.Context, ontologyID string, ids []string) (map[string]model.FoundryDecisionApplied, error)
	ListFoundryLoadResends(ctx context.Context, loadID string) ([]*model.FoundryLoadResend, error)
	ListFoundryCarriedAliases(ctx context.Context, loadID string, limit int) ([]*model.FoundryReviewDecision, error)
	OweFoundryAskingResends(ctx context.Context, job *model.FoundryGraphJob, workerID string, aliasIDs, documentIDs []string) (bool, error)
	FoundryLoadDecisionsOwed(ctx context.Context, loadID string) (*model.FoundryLoadResend, error)
	EndFoundryLoadResend(ctx context.Context, jobID, workerID string, end model.FoundryResendEnd) error
	RecordFoundryReleaseOutcomes(ctx context.Context, jobID, workerID, docID string, outcomes []model.FoundryReleaseOutcome, names []model.FoundryDocumentName) error
	ReconcileFoundryLoadMarker(ctx context.Context, loadID, storedVersion string) (bool, error)
	FoundryLoadRemapLabel(ctx context.Context, loadID string) (string, error)
	SetCurrentOntologyVersionFilling(ctx context.Context, workspaceID, ontologyID, versionID string, expected *string, fingerprint string,
		resend *model.FoundryGraphJob) (*model.FoundryHealFill, error)
	FoundryLoadMoveOwed(ctx context.Context, loadID string) (*model.FoundryHealFill, error)
	RecordFoundryLoadMove(ctx context.Context, jobID, workerID string, fill *model.FoundryHealFill, outcome model.FoundryFoldOutcome) error
	FoundryAskedApart(ctx context.Context, loadID string) ([]string, error)
	ListFoundryHealFills(ctx context.Context, loadID string) (map[string]*model.FoundryHealFill, error)
	FoundryFillApplying(ctx context.Context, loadID string) (*model.FoundryHealFill, error)
	ListFoundryLinkResends(ctx context.Context, loadID string, limit int) ([]*model.FoundryLoadResend, error)
	RecordFoundryFillDocument(ctx context.Context, jobID, workerID string, d model.FoundryFillDocument) error
	SpendFoundryFillDocument(ctx context.Context, jobID, workerID string, d model.FoundryFillDocument) error
	EndFoundryFillDocument(ctx context.Context, jobID, workerID, fillID, docID string, requests int, reason string) error
	StopFoundryFill(ctx context.Context, jobID, workerID, loadID, fillID, reason string) error
	PauseFoundryFill(ctx context.Context, jobID, workerID, loadID, fillID string, until time.Time) error
	SumFoundryFillSpend(ctx context.Context, ontologyID string, since time.Time) (int64, error)
	DueFoundryHealFills(ctx context.Context, limit int) ([]model.FoundryFillDue, error)
	ClaimFoundryFillCollect(ctx context.Context, fill *model.FoundryHealFill, lease time.Duration) (bool, error)
	ReleaseFoundryFillCollect(ctx context.Context, fill *model.FoundryHealFill) error
	RestartFoundryFillCollect(ctx context.Context, fill *model.FoundryHealFill, workspaceID, versionID string) (bool, error)
	OweFoundryFillDocuments(ctx context.Context, fill *model.FoundryHealFill, workspaceID string, documentIDs []string, at model.FoundryFillCursor) (bool, error)
	FailFoundryFillCollect(ctx context.Context, fill *model.FoundryHealFill, why string, restart bool) error
	StartFoundryFill(ctx context.Context, fill *model.FoundryHealFill, workspaceID, versionID string, owed, left int64, resend *model.FoundryGraphJob) error
	ResumeFoundryFill(ctx context.Context, fill *model.FoundryHealFill, workspaceID string, resend *model.FoundryGraphJob) (bool, error)
	DeleteFoundryReviewDecision(ctx context.Context, workspaceID, ontologyID, id string, resend *model.FoundryGraphJob) error
	SaveFoundryReviewLabel(ctx context.Context, workspaceID string, label *model.FoundryReviewLabel) error
	RequestFoundryReviewPasses(ctx context.Context) (int, error)
	AdvanceFoundryReviewPasses(ctx context.Context) (int, error)
	RecountFoundryReviewLoads(ctx context.Context, limit int) (int, error)
	ClearFoundryReviewLoads(ctx context.Context, limit int) (int, error)
	ParkFoundryReviewLoad(ctx context.Context, loadID string) error
	ReserveFoundryReviewRead(ctx context.Context, tenantID string, gap time.Duration) (time.Duration, error)
	ClaimFoundryReviewDocuments(ctx context.Context, workerID string, lease time.Duration) ([]model.FoundryReviewClaim, error)
	StoreFoundryReviewDocuments(ctx context.Context, workerID string, claim model.FoundryReviewClaim, indexed []model.FoundryReviewIndexed) (bool, error)
	BackOffFoundryReviewDocument(ctx context.Context, workerID, loadID, docID string) (bool, error)
	BackOffFoundryReviewLoad(ctx context.Context, loadID string) error
	ClaimFoundryReviewAdvice(ctx context.Context, workerID string, lease time.Duration) (*model.FoundryReviewAdviceClaim, error)
	RenewFoundryReviewAdvice(ctx context.Context, workerID string, claim model.FoundryReviewAdviceClaim, lease time.Duration) (bool, error)
	FinishFoundryReviewAdvice(ctx context.Context, workerID string, claim model.FoundryReviewAdviceClaim, why model.FoundryReviewAdviceStop,
		recheck time.Duration) (bool, error)
	BackOffFoundryReviewAdvice(ctx context.Context, workerID string, claim model.FoundryReviewAdviceClaim,
		failure model.FoundryReviewAdviceFailure) (held, failed bool, err error)
	StoreFoundryReviewAdvice(ctx context.Context, workerID string, claim model.FoundryReviewAdviceClaim, rows []model.FoundryReviewAdviceRow) (bool, error)
	ChargeFoundryReviewAdvice(ctx context.Context, workspaceID string, usdMicros int64) error
	DrawFoundryHeldClaim(ctx context.Context, loadID string, seq, band int) (bool, error)
	InsertFoundryReviewQuoteDraw(ctx context.Context, d model.FoundryReviewDraw) error
	CreateFoundryDocumentSet(ctx context.Context, set *model.FoundryDocumentSet, max model.Cap) error
	UpdateFoundryDocumentSet(ctx context.Context, workspaceID, id string, update model.FoundryDocumentSetUpdate) error
	DeleteFoundryDocumentSet(ctx context.Context, workspaceID, id string) error
	CreateFoundryDocument(ctx context.Context, d *model.FoundryDocument, limit model.FoundryDocumentCap) (*model.FoundryDocument, bool, error)
	RenameFoundryDocument(ctx context.Context, workspaceID, id, name string) error
	MoveFoundryDocument(ctx context.Context, workspaceID, id, setID string, fan model.FoundryDocumentFanOut) (*model.FoundryDocument, []model.FoundryDocumentRead, error)
	CompleteFoundryDocumentUpload(ctx context.Context, workspaceID, id string, fan model.FoundryDocumentFanOut) (*model.FoundryDocument, []model.FoundryDocumentRead, error)
	DeleteFoundryDocument(ctx context.Context, workspaceID, id string) error
	ClaimFoundryFileRead(ctx context.Context, mediaTypes []model.FoundryMediaType, token string, lease time.Duration, wake model.FoundryFileReadWake) (*model.FoundryFileReadClaim, error)
	RenewFoundryFileReadLease(ctx context.Context, documentID string, mode model.FoundryFileReadMode, token string, lease time.Duration) error
	FinishFoundryFileRead(ctx context.Context, documentID string, mode model.FoundryFileReadMode, token string, outcome model.FoundryFileReadOutcome, wake model.FoundryFileReadWake) error
	RequestFoundryDeepRead(ctx context.Context, workspaceID, documentID, userID string, budget model.FoundryDeepReadBudget) (*model.FoundryDocument, error)
	SumFoundryDeepReadSpend(ctx context.Context, workspaceID string, budget model.FoundryDeepReadBudget) (model.FoundryDeepReadSpend, error)
	PutFoundryDataLayout(ctx context.Context, l *model.FoundryDataLayout, expectedRevision int64) error
	CreateFoundryLoad(ctx context.Context, job *model.FoundryGraphJob) error
	QueueFoundryRefresh(ctx context.Context, workspaceID, ontologyID string, job *model.FoundryGraphJob) (bool, error)
	QueueFoundryRebuild(ctx context.Context, workspaceID, ontologyID string, before time.Time, job *model.FoundryGraphJob) (FoundryRebuild, error)
	ListFoundryRebuilds(ctx context.Context, before time.Time, afterID string, limit int) ([]*model.FoundryOntology, error)
	QueueFoundryReread(ctx context.Context, workspaceID, ontologyID string, classes []string, job *model.FoundryGraphJob,
		budget model.FoundryGraphBudget, now time.Time) (bool, error)
	QueueFoundryAllowanceWake(ctx context.Context, workspaceID, ontologyID, jobID string, budget model.FoundryGraphBudget) (bool, error)
	OweFoundryRefreshes(ctx context.Context, workspaceID, connectorID, syncID string, tables []string, refreshEvery time.Duration) error
	SetFoundryOntologyAutoRefresh(ctx context.Context, workspaceID, id string, on bool) error
	SetFoundryGraphJobSources(ctx context.Context, id, workerID string, sources []model.FoundryLoadSource) error
	MarkFoundryGraphJobTouched(ctx context.Context, id, workerID string) error
	DropFoundryLoadMove(ctx context.Context, jobID, workerID, loadID string) error
	RecordFoundryReloadRemap(ctx context.Context, jobID, workerID, toVersionID string, reread model.FoundryRemapReread) error
	ListFoundryRemapResends(ctx context.Context, jobID, workerID string) ([]*model.FoundryLoadResend, error)
	QueueFoundryReload(ctx context.Context, workspaceID, ontologyID, loadID string, plan *model.FoundryReloadPlan,
		job *model.FoundryGraphJob) (*model.FoundryGraphJob, error)
	ListFoundryLoadSubgraphs(ctx context.Context, o *model.FoundryOntology, load *model.FoundryLoad,
		reads model.FoundryReloadReads) ([]model.FoundryLoadSubgraph, error)
	SetCurrentFoundryLoad(ctx context.Context, workspaceID, ontologyID, loadID string, extract, resend *model.FoundryGraphJob,
		budget model.FoundryGraphBudget) (bool, error)
	RetryFoundryLoad(ctx context.Context, job *model.FoundryGraphJob) error
	DeleteFoundryLoad(ctx context.Context, workspaceID, ontologyID, loadID, deleteJobID string) error
	CancelFoundryLoad(ctx context.Context, workspaceID, ontologyID, loadID, deleteJobID string) error
	ClaimFoundryGraphJob(ctx context.Context, workerID string, lease time.Duration, maxRunning int) (*model.FoundryGraphJob, error)
	FoundryGraphJobWaiting(ctx context.Context, waited time.Duration, maxRunning int) (bool, error)
	RenewFoundryGraphJobLease(ctx context.Context, id, workerID string, lease time.Duration) error
	UpdateFoundryGraphJob(ctx context.Context, id, workerID string, update model.FoundryGraphJobUpdate) error
	RecordFoundryDocumentExtraction(ctx context.Context, jobID, workerID string, e *model.FoundryDocumentExtraction, keepExisting bool) error
	RecordFoundryDocumentRemoval(ctx context.Context, jobID, workerID, documentID string) error
	FinishFoundryGraphJob(ctx context.Context, jobID, workerID string, outcome model.FoundryGraphJobOutcome) (model.FoundryGraphJobFinish, error)
	SetFoundryAccessGrants(ctx context.Context, workspaceID string, principal access.Principal, targets []access.Target, byUserID *string) error
	SetFoundryAccessSubgraphGrants(ctx context.Context, workspaceID string, principal access.Principal, refs []model.SubgraphRef, byUserID *string) error
	DeleteFoundryAccessPrincipal(ctx context.Context, workspaceID string, principal access.Principal) error
	SetFoundryAccessWorkflows(ctx context.Context, workspaceID string, principal access.Principal, on bool, byUserID *string) error
	SetFoundryAccessSyncs(ctx context.Context, workspaceID string, principal access.Principal, on bool, byUserID *string) error
	SetFoundryAccessSyncStatus(ctx context.Context, workspaceID string, principal access.Principal, on bool, byUserID *string) error
	LimitFoundryAccessOntologies(ctx context.Context, workspaceID string, principal access.Principal, ontologyIDs []string, byUserID *string) error
	UnlimitFoundryAccessOntologies(ctx context.Context, workspaceID string, principal access.Principal) error
	SetFoundryMemberRestricted(ctx context.Context, workspaceID, userID string, restricted bool, byUserID *string) error
	CreateFoundryTeam(ctx context.Context, team *model.FoundryTeam) error
	UpdateFoundryTeam(ctx context.Context, workspaceID, teamID, name string, memberUserIDs []string) error
	DeleteFoundryTeam(ctx context.Context, workspaceID, teamID string) error
	RemoveFoundryAccessMember(ctx context.Context, workspaceID, userID string) error
	// A sync's read of its source's permissions (connector.Audienced).
	SourceAudienceRead(ctx context.Context, workspaceID, connectorID string) (model.FoundrySourceAudienceRead, error)
	ReplaceSourceAudiences(ctx context.Context, workspaceID, connectorID string, readAt time.Time, a connector.Audiences) error
	RecordSourceAudienceProblem(ctx context.Context, workspaceID, connectorID string, at time.Time, problem string) error
	// The host's directory sync: teams that follow a directory's groups.
	SyncFoundryDirectoryTeams(ctx context.Context, workspaceID, directoryID, provider string, groups []model.FoundryDirectoryTeam) (model.FoundryDirectorySync, error)
	ReleaseFoundryDirectoryTeams(ctx context.Context, workspaceID, directoryID string) error
	LeaveOutFoundryTeamMembers(ctx context.Context, workspaceID, teamID string, userIDs []string) error
	CreateFoundryQuestion(ctx context.Context, q *model.FoundryQuestion, limits model.FoundryQuestionLimits) error
	SetFoundryQuestionOrigin(ctx context.Context, workspaceID, ontologyID, id string, origin model.FoundryQuestionOrigin) error
	ClaimFoundryQuestion(ctx context.Context, workerID string, claim model.FoundryQuestionClaim) (*model.FoundryQuestion, error)
	RenewFoundryQuestionLease(ctx context.Context, id, workerID string, lease time.Duration) error
	ReleaseFoundryQuestionReservation(ctx context.Context, id, workerID string) error
	AppendFoundryQuestionEvents(ctx context.Context, id, workerID string, events []json.RawMessage) error
	SettleFoundryQuestion(ctx context.Context, id, workerID string, outcome model.FoundryQuestionOutcome) error
	CancelFoundryQuestion(ctx context.Context, ontologyID, id string) (*model.FoundryQuestion, error)
	RateFoundryQuestion(ctx context.Context, r model.FoundryQuestionRating) (model.FoundryQuestionRating, error)
	ParkFoundryGraphJob(ctx context.Context, jobID, workerID string, until time.Time) (bool, error)
	SetFoundryEnrichmentConsent(ctx context.Context, c *model.FoundryEnrichmentConsent) error
	StartFoundryLoadEnrichment(ctx context.Context, jobWorker string, job *model.FoundryGraphJob) (*model.FoundryLoadEnrichment, error)
	QueueFoundryLoadEnrichment(ctx context.Context, loadID, jobWorker string, q model.FoundryEnrichmentQueue) (*model.FoundryLoadEnrichment, error)
	EndPreparedFoundryLoadEnrichment(ctx context.Context, loadID, jobWorker string, p model.FoundryEnrichmentPrepared) error
	ApplyFoundryLoadEnrichment(ctx context.Context, loadID, jobWorker string, applied model.FoundryEnrichmentApplied) (model.FoundryEnrichmentApplied, error)
	EndBusyFoundryLoadEnrichment(ctx context.Context, loadID, jobWorker string) error
	RecordFoundryLoadEnrichmentIngest(ctx context.Context, loadID, jobWorker string, applied, unmatched int64) error
	CancelWorkspaceFoundryWork(ctx context.Context, workspaceID string) error
	ClaimFoundryLoadEnrichment(ctx context.Context, workerID, provider string, lease, loadWait, grace time.Duration, maxRunning int) (step *model.FoundryLoadEnrichment, first bool, err error)
	RenewFoundryLoadEnrichmentLease(ctx context.Context, loadID, workerID, provider string, lease time.Duration) (model.FoundryEnrichmentSignals, error)
	ReleaseFoundryLoadEnrichment(ctx context.Context, loadID, workerID string) error
	ReserveFoundryEnrichmentCredits(ctx context.Context, loadID, workerID, provider string, want int64, caps model.FoundryEnrichmentCaps) (int64, error)
	BeginFoundryEnrichmentBatch(ctx context.Context, loadID, workerID, provider string, batch, want int, caps model.FoundryEnrichmentCaps) (model.FoundryEnrichmentBegun, error)
	ChargeFoundryEnrichmentBatch(ctx context.Context, loadID, workerID string, charge model.FoundryEnrichmentCharge, counts model.FoundryEnrichmentCounts) error
	EndFoundryLoadEnrichment(ctx context.Context, loadID, workerID string, end model.FoundryEnrichmentEnd, published *model.FoundryEnrichmentPublished, counts model.FoundryEnrichmentCounts) error
	StopFoundryLoadEnrichment(ctx context.Context, workspaceID, ontologyID, loadID, userID string) error
	HaltFoundryEnrichmentProvider(ctx context.Context, provider string, until time.Time, code string) error
	ClearFoundryEnrichmentFiles(ctx context.Context, sweep model.FoundryEnrichmentSweep) error
	AdvanceFoundryEnrichmentPurge(ctx context.Context, ontologyID string, load *model.FoundryGraphJob, nextJobID string, retryAfter time.Duration, maxAttempts int) (model.FoundryEnrichmentPurgeStep, error)
	CreateFoundryAIConfig(ctx context.Context, c *model.FoundryAIConfig, perHour model.Cap) error
	ClaimFoundryAIProbe(ctx context.Context, owner string, lease time.Duration, maxAttempts int) (*model.FoundryAIConfig, error)
	ReleaseFoundryAIProbe(ctx context.Context, configID, owner string, maxAttempts int) error
	ReturnFoundryAIProbe(ctx context.Context, configID, owner string) error
	FinishFoundryAIProbe(ctx context.Context, configID, owner string, outcome model.FoundryAIProbeOutcome) (model.FoundryAIProbeState, error)
	ActivateFoundryAIDefault(ctx context.Context, workspaceID, userID string) error

	// Foundry notifications: the emails the foundry-notify-worker finds,
	// claims and sends (foundry_notifications.go)
	DiscoverFoundryOntologyReady(ctx context.Context, since time.Time, limit int, newID func() string) (int, error)
	DiscoverFoundryOntologyQuestions(ctx context.Context, since time.Time, limit int, newID func() string) (int, error)
	DiscoverFoundrySampleFollowUps(ctx context.Context, from, to time.Time, limit int, newID func() string) (int, error)
	QueueFoundryPlanEmail(ctx context.Context, id string, e model.FoundryPlanEmail) (bool, error)
	ClaimFoundryNotification(ctx context.Context, token string, lease time.Duration) (*model.FoundryNotification, error)
	FinishFoundryNotification(ctx context.Context, id, token string, outcome model.FoundryNotificationOutcome) error

	// Foundry reminders: the reminders people ask for on the landing page,
	// which the API takes from the foundry-events door and the
	// foundry-notify-worker claims and sends (foundry_reminders.go)
	RequestFoundryReminder(ctx context.Context, req model.FoundryReminderRequest) (model.FoundryReminderAnswer, error)
	StopFoundryReminder(ctx context.Context, email, reason string) (bool, error)
	ClaimFoundryReminder(ctx context.Context, token string, lease time.Duration) (*model.FoundryReminder, error)
	FinishFoundryReminder(ctx context.Context, id, token string, outcome model.FoundryReminderOutcome) error

	// Foundry self-healing: a person's dismissals, and the
	// foundry-heal-worker's runs (foundry_heal.go)
	DismissFoundryHealFinding(ctx context.Context, ontologyID, fingerprint, userID string) error
	DueFoundryHealOntologies(ctx context.Context, every, retryAfter time.Duration, limit int) ([]model.FoundryHealDue, error)
	StartFoundryHealRun(ctx context.Context, run *model.FoundryHealRun, lease time.Duration) error
	RenewFoundryHealRun(ctx context.Context, id string, lease time.Duration) error
	FinishFoundryHealRun(ctx context.Context, id string, status model.FoundryHealRunStatus, pages, cuts int) error
	PublishFoundryHealRun(ctx context.Context, p model.FoundryHealPublish) error

	// Foundry workflows (foundry_workflows.go)
	CreateFoundryWorkflow(ctx context.Context, w *model.FoundryWorkflow, max model.Cap) error
	DeleteFoundryWorkflow(ctx context.Context, ontologyID, id string) error
	StartFoundryWorkflowRun(ctx context.Context, r *model.FoundryWorkflowRun) error
	FinishFoundryWorkflowRun(ctx context.Context, id string, input *string, output string, assess bool) error
	RecordFoundryWorkflowAccess(ctx context.Context, runID string, call model.FoundryWorkflowCall) (*model.FoundryWorkflowAccess, error)
	QueueFoundryWorkflowRunAssessment(ctx context.Context, runID string) error
	ClaimFoundryWorkflowRunAssessment(ctx context.Context, owner string, lease time.Duration) (*model.FoundryWorkflowAssessment, error)
	RenewFoundryWorkflowRunAssessment(ctx context.Context, runID, owner string, lease time.Duration) error
	FinishFoundryWorkflowRunAssessment(ctx context.Context, runID, owner string, o model.FoundryWorkflowAssessmentOutcome) error
	// Automations' workflows: Foundry's own, made and run as automations use
	// ontologies (foundry_automation_workflows.go)
	EnsureFoundryAutomationWorkflow(ctx context.Context, workspaceID, automationID, ontologyID string, max model.Cap) (*model.FoundryWorkflow, error)
	StartFoundryAutomationWorkflowRun(ctx context.Context, start model.FoundryAutomationWorkflowStart) (*model.FoundryWorkflowRun, error)

	// The Assistant: a person's sends and clicks, and the
	// foundry-agent-worker's turns (foundry_agent.go)
	CreateFoundryAgentTurn(ctx context.Context, t *model.FoundryAgentTurn, thread *model.FoundryAgentThread, limits model.FoundryAgentLimits, first json.RawMessage) error
	AskFoundryAgentQuestions(ctx context.Context, turnID, workerID string, asked *model.FoundryAgentAsked, event json.RawMessage) error
	DeleteFoundryAgentThread(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, id string) error
	RecordFoundryAgentThreadGrants(ctx context.Context, workspaceID, id string, granted *model.FoundryAgentThreadGrants) error
	MarkFoundryAgentThreadSlackSearched(ctx context.Context, workspaceID, id string) error
	MarkFoundryAgentThreadMailRead(ctx context.Context, workspaceID, id, accountID string) error
	// How a person keeps their threads: pins, groups, settle marks and
	// auto-settle (foundry_agent_organize.go)
	UpdateFoundryAgentThread(ctx context.Context, workspaceID, userID, id string, change model.FoundryAgentThreadChange) (*model.FoundryAgentThread, error)
	CreateFoundryAgentThreadGroup(ctx context.Context, g *model.FoundryAgentThreadGroup, limit model.Cap) (*model.FoundryAgentThreadGroup, error)
	RenameFoundryAgentThreadGroup(ctx context.Context, workspaceID, userID, id, name string) (*model.FoundryAgentThreadGroup, error)
	DeleteFoundryAgentThreadGroup(ctx context.Context, workspaceID, userID, id string) error
	SetFoundryAgentThreadAutoSettle(ctx context.Context, workspaceID, userID string, setting model.FoundryThreadAutoSettle) error
	CancelFoundryAgentTurn(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, id string) (*model.FoundryAgentTurn, error)
	EditFoundryAgentTurn(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, id, text string) (*model.FoundryAgentTurn, error)
	// TitleFoundryAgentThread retitles a thread whose title is still from.
	TitleFoundryAgentThread(ctx context.Context, workspaceID, id, from, to string) (bool, error)
	ClaimFoundryAgentTurn(ctx context.Context, workerID string, claim model.FoundryAgentClaim) (*model.FoundryAgentTurn, error)
	RenewFoundryAgentTurnLease(ctx context.Context, id, workerID string, lease time.Duration) error
	AppendFoundryAgentEvents(ctx context.Context, id, workerID string, events []json.RawMessage) error
	// FinishFoundryAgentText stores a model call's final text events and
	// drops the call's text_delta events they supersede, under the lease.
	FinishFoundryAgentText(ctx context.Context, id, workerID string, step int, events []json.RawMessage) error
	AppendFoundryAgentMessages(ctx context.Context, turnID, workerID string, messages []model.FoundryAgentMessage, keep int) error
	SettleFoundryAgentTurn(ctx context.Context, id, workerID string, outcome model.FoundryAgentTurnOutcome) error
	// SetFoundryAgentThreadSession keeps the helper's CLI session that the
	// turn's thread's next turn resumes, under the turn's lease.
	SetFoundryAgentThreadSession(ctx context.Context, turnID, workerID, sessionID string) error
	// EndUnclaimedFoundryAgentTurns fails a helper runtime's turns that have
	// waited for a claim since before: how many.
	EndUnclaimedFoundryAgentTurns(ctx context.Context, runtime model.FoundryAgentRuntime, before time.Time, why string) (int64, error)
	// WakeHeldFoundryAgentThreads queues the oldest held turn of each thread
	// whose messages wait held since before with no live turn: a click that
	// never finished kept it busy. How many it queued.
	WakeHeldFoundryAgentThreads(ctx context.Context, before time.Time) (int64, error)
	RecordFoundryAgentAction(ctx context.Context, workerID string, a *model.FoundryAgentAction, maxPending int,
		card func(*model.FoundryAgentAction) (json.RawMessage, error)) (*model.FoundryAgentAction, error)
	ClaimFoundryAgentAction(ctx context.Context, workspaceID, userID, id, payloadHash string) (*model.FoundryAgentAction, error)
	FinishFoundryAgentAction(ctx context.Context, id string, end model.FoundryAgentActionEnd, continuation *model.FoundryAgentTurn, firstEvent json.RawMessage) error
	DismissFoundryAgentAction(ctx context.Context, workspaceID, userID, id string) (*model.FoundryAgentAction, error)
	// A bot's proposals, run or dismissed by an owner or admin of the
	// workspace (Helix Foundry for Slack's bot mode).
	ClaimFoundryAgentProposal(ctx context.Context, workspaceID, id, payloadHash, approverID string) (*model.FoundryAgentAction, error)
	DismissFoundryAgentProposal(ctx context.Context, workspaceID, id, deciderID string) (*model.FoundryAgentAction, error)
	RefreshFoundryAgentAction(ctx context.Context, workspaceID, userID, id, payloadHash string, display json.RawMessage, confirmationID string,
		sealed []byte, keyID string, expiresAt time.Time) (*model.FoundryAgentAction, error)

	// Each person's own Gmail sign-in: its OAuth states, its end, and the
	// erasing of the Founder threads that read mail (foundry_gmail.go)
	CreateFoundryGmailState(ctx context.Context, st *model.GmailState, ttl time.Duration) error
	SpendFoundryGmailState(ctx context.Context, workspaceID, userID, stateHash string) (*model.GmailState, error)
	ConnectFoundryGmail(ctx context.Context, c model.GmailConnection, seal func(id string) (model.GmailLive, error)) (stored, replaced *model.GmailAccount, err error)
	EndFoundryGmailAccount(ctx context.Context, a *model.GmailAccount) error
	EndFoundryGmailSending(ctx context.Context, a *model.GmailAccount) error
	RemoveFoundryGmailAccount(ctx context.Context, workspaceID, userID string) (*model.GmailAccount, error)
	SweepFoundryGmail(ctx context.Context, limit int) (int, error)
	// What Google asks a person before a read: a turn asks it, and the
	// answers turn takes it (CreateFoundryAgentTurn keeps the answers).
	AskFoundryGmail(ctx context.Context, workerID string, approval model.GmailApproval, messages []model.FoundryAgentMessage, keep int) error
	TakeFoundryGmailApproval(ctx context.Context, turnID, workerID string) (*model.GmailApproval, error)
	// The emails Founder drafts: its turn writes them, and a Send of their
	// person's holds one until it ends (foundry_gmail_drafts.go).
	CreateFoundryGmailDraft(ctx context.Context, workerID string, w model.GmailDraftWrite) (*model.GmailDraft, error)
	RedraftFoundryGmailDraft(ctx context.Context, workerID string, w model.GmailDraftWrite) (*model.GmailDraft, error)
	StartFoundryGmailSend(ctx context.Context, workspaceID, userID, id string,
		email func(held *model.GmailDraft) (sealed model.GmailSealed, changed bool, err error)) (held, sending *model.GmailDraft, err error)
	KeepFoundryGmailDraftID(ctx context.Context, id string, started time.Time, googleID string) error
	EndFoundryGmailSend(ctx context.Context, id string, started time.Time, end model.GmailSendEnd) error
	CloseFoundryGmailDraft(ctx context.Context, workspaceID, userID, id string,
		email func(held *model.GmailDraft) (model.GmailSealed, error)) (*model.GmailDraft, error)
	// PurgeFoundryGmail deletes a deleted workspace's Gmail sign-ins; its
	// host calls it when it deletes the workspace.
	PurgeFoundryGmail(ctx context.Context, workspaceID string) error

	// Helix Foundry for Slack: installs and their OAuth states, links, the
	// Founder threads Slack threads continue, intake and replies under
	// fenced leases, and Slack's retention (foundry_slack.go)
	InstallFoundrySlack(ctx context.Context, in *model.SlackInstall, seal func(installID string) (model.SlackSealedToken, error)) (
		*model.SlackInstall, bool, error)
	RevokeFoundrySlackInstall(ctx context.Context, workspaceID, installID string, uninstalled bool) error
	MarkFoundrySlackUninstalled(ctx context.Context, installID string) error
	UninstallFoundrySlackTeam(ctx context.Context, teamID, intakeID, dedupeKey string, eventTime time.Time) (model.SlackUninstallOutcome, error)
	// PurgeFoundrySlack ends a deleted workspace's Slack; its host calls it
	// when it deletes the workspace.
	PurgeFoundrySlack(ctx context.Context, workspaceID string) error
	CreateFoundrySlackInstallState(ctx context.Context, workspaceID, userID, stateHash, returnPath string, ttl time.Duration) error
	CreateFoundrySlackConnectState(ctx context.Context, workspaceID, userID, stateHash string, ttl time.Duration) error
	SpendFoundrySlackInstallState(ctx context.Context, stateHash, userID string, purpose model.SlackStatePurpose) (*model.SlackInstallState, error)
	ConnectFoundrySlackUser(ctx context.Context, workspaceID string, t *model.SlackUserToken) (*model.SlackUserToken, error)
	DeleteFoundrySlackUserToken(ctx context.Context, t *model.SlackUserToken) error
	DeleteFoundrySlackUserTokens(ctx context.Context, installID string, slackUserIDs []string, revokedAt time.Time) (int64, error)
	CreateFoundrySlackLinkToken(ctx context.Context, installID, slackUserID, tokenHash string, ttl time.Duration) error
	LinkFoundrySlackUser(ctx context.Context, workspaceID, tokenHash, userID string) (*model.SlackLink, error)
	DeleteFoundrySlackLink(ctx context.Context, installID, slackUserID string) error
	CreateFoundrySlackThread(ctx context.Context, m *model.SlackThread) error
	TouchFoundrySlackThread(ctx context.Context, id string) error
	PurgeFoundrySlackThreads(ctx context.Context, idle time.Duration, limit int) (int, error)
	QueueFoundrySlackIntake(ctx context.Context, in *model.SlackIntake) error
	ClaimFoundrySlackIntake(ctx context.Context, lease time.Duration) (*model.SlackIntake, error)
	SetFoundrySlackIntakeInput(ctx context.Context, id, owner, input string) error
	EndFoundrySlackIntake(ctx context.Context, id, owner string, outcome model.SlackIntakeOutcome) error
	WakeFoundrySlackIntake(ctx context.Context, turnID string) (int64, error)
	HoldFoundrySlackReply(ctx context.Context, r *model.SlackReply) (*model.SlackReply, error)
	MoveFoundrySlackHold(ctx context.Context, turnID, channelID, threadTS, intakeID, intakeOwner string) error
	ReleaseFoundrySlackHold(ctx context.Context, turnID string) error
	StartFoundrySlackReply(ctx context.Context, turnID, messageTS, intakeID, intakeOwner string) error
	ClaimFoundrySlackReply(ctx context.Context, lease time.Duration) (*model.SlackReply, error)
	UpdateFoundrySlackReply(ctx context.Context, turnID, owner string, u model.SlackReplyUpdate) error
	ReleaseFoundrySlackReply(ctx context.Context, turnID, owner string, after time.Duration) error
	FinishFoundrySlackReply(ctx context.Context, turnID, owner string) error
	PruneFoundrySlack(ctx context.Context, intake, replies time.Duration, limit int) (int64, error)
	UpdateFoundrySlackInstallBot(ctx context.Context, installID string, u model.SlackInstallBotUpdate) error
	MarkFoundrySlackThreadBot(ctx context.Context, installID, channelID, threadTS string, at time.Time) error
	MarkFoundrySlackThreadOthers(ctx context.Context, installID, channelID, threadTS string, at time.Time) error
	SetFoundrySlackMode(ctx context.Context, workspaceID, installID string, mode model.SlackIdentityMode) (model.SlackIdentityMode, error)
	AddFoundrySlackThreadPerson(ctx context.Context, threadID, slackUserID string) error

	// Helix Foundry for Slack's relay (L3): codes and links, relayed
	// installs' states and feeds, deliveries and the relay feed under
	// leases, what proxied calls may name, counts (foundry_relay.go); a local
	// install's mirror of its installs, and the Slack users its owner allows
	// (foundry_relay.go, foundry_slack.go)
	CreateFoundryRelayCode(ctx context.Context, c *model.RelayCode, ttl time.Duration) error
	RedeemFoundryRelayCode(ctx context.Context, codeHash, verifier, linkID, tokenHash string) (*model.RelayLink, error)
	SeeFoundryRelayLink(ctx context.Context, linkID, addr string) error
	RevokeFoundryRelayLink(ctx context.Context, workspaceID, linkID string) error
	CreateFoundrySlackRelayInstallState(ctx context.Context, linkID, localWorkspaceID, stateHash string, ttl time.Duration) error
	SetFoundryRelayFeeds(ctx context.Context, linkID string, feeds []model.RelayFeedOn) error
	QueueFoundryRelayDelivery(ctx context.Context, d *model.RelayDelivery, ttl time.Duration, seen model.RelaySeen) error
	LeaseFoundryRelay(ctx context.Context, linkID string, lease time.Duration, budget model.RelayBudget) (model.RelayClaim, error)
	AckFoundryRelay(ctx context.Context, linkID string, ids []string) (int, error)
	ExpireFoundryRelayDeliveries(ctx context.Context, grace time.Duration, limit int) ([]*model.RelayDelivery, error)
	NoticeFoundryRelayOffline(ctx context.Context, offline, every time.Duration, limit int) ([]*model.RelayDelivery, error)
	AppendFoundryRelayFeed(ctx context.Context, installID string, a model.RelayFeedAppend, limits model.RelayFeedLimits) (model.RelayFeedAppended, error)
	ExpireFoundryRelayFeed(ctx context.Context, ttl time.Duration, limit int) (int, error)
	RecordFoundryRelayChannels(ctx context.Context, installID string, channelIDs []string) error
	ForgetFoundryRelayChannel(ctx context.Context, installID, channelID string) error
	CountFoundryRelayUsage(ctx context.Context, linkID string, u model.RelayUsage) error
	MirrorFoundrySlackInstalls(ctx context.Context, installs []*model.SlackInstall) error
	AllowFoundrySlackUser(ctx context.Context, installID, slackUserID, userID string) (*model.SlackLink, error)
	RequestFoundrySlackAccess(ctx context.Context, r *model.SlackAccessRequest) (bool, error)
	DeleteFoundrySlackAccessRequest(ctx context.Context, installID, slackUserID string) error

	// The Slack data connector on Helix's Slack app: binding, appends, folds,
	// channels, Tier-1 slots and the backfill (foundry_slack_feed.go)
	CreateSlackAppConnector(ctx context.Context, c *model.Connector, bind model.SlackFeedBind) error
	UpdateSlackAppConnector(ctx context.Context, workspaceID, id string, update model.ConnectorUpdate, sw model.SlackAppSwitch) error
	AppendFoundrySlackFeed(ctx context.Context, installID string, batch model.SlackFeedBatch, limits model.SlackFeedLimits) (model.SlackFeedAppended, error)
	AppendFoundrySlackFeedGaps(ctx context.Context, installID string, gaps []model.SlackFeedGap, spacing time.Duration) (model.SlackFeedAppended, error)
	RecordFoundrySlackEventsLimited(ctx context.Context, installID string, minute time.Time, spacing time.Duration) (model.SlackFeedAppended, error)
	CommitFoundrySlackFold(ctx context.Context, fold model.SlackFold) error
	ForgetFoundrySlackObjects(ctx context.Context, feedID string, keys []string) error
	MarkFoundrySlackDaysDocumented(ctx context.Context, feedID string, days []model.SlackDayKey) error
	PruneFoundrySlackFeed(ctx context.Context, limit int) (int64, error)
	JoinFoundrySlackChannels(ctx context.Context, feedID string, joins []model.SlackChannelJoin) (int, error)
	PurgeFoundrySlackChannel(ctx context.Context, feedID, channelID string) error
	ReserveFoundrySlackSlot(ctx context.Context, installID string, method model.SlackSlotMethod, every time.Duration) (bool, error)
	DeferFoundrySlackSlot(ctx context.Context, installID string, method model.SlackSlotMethod, after time.Duration) error
	AdvanceFoundrySlackBackfill(ctx context.Context, step model.SlackBackfillStep, spacing time.Duration) error
	QueueFoundrySlackThreads(ctx context.Context, threads []model.SlackBackfillThread) (int, error)
	FailFoundrySlackBackfill(ctx context.Context, w model.SlackBackfillWindow, message string, maxAttempts int) (model.SlackBackfillStatus, error)
	EndFoundrySlackBackfill(ctx context.Context, w model.SlackBackfillWindow, status model.SlackBackfillStatus, message string) error
	SpendFoundrySlackGap(ctx context.Context, feedID string, max int) (bool, error)
	// The foundry-slack-worker's closes and flips (foundry_slack_feed_sweep.go)
	CloseFoundrySlackDays(ctx context.Context, feedID string, before time.Time, spacing time.Duration) (int, error)
	FlipSlackAppConnector(ctx context.Context, workspaceID, connectorID string, staged, flipped json.RawMessage, sealed []byte, keyID string) error

	// Dashboards and their public snapshots (foundry_dashboards.go)
	CreateFoundryDashboard(ctx context.Context, d *model.FoundryDashboard, max model.Cap) error
	UpdateFoundryDashboard(ctx context.Context, workspaceID, id string, editor model.FoundryDashboardEditor, expected int64,
		u model.FoundryDashboardUpdate) error
	SetFoundryDashboardPinned(ctx context.Context, workspaceID, id, userID string, expected int64, pinned bool, maxPinned model.Cap) error
	DeleteFoundryDashboard(ctx context.Context, workspaceID, id string, editor model.FoundryDashboardEditor) error
	PublishFoundryDashboard(ctx context.Context, share *model.FoundryDashboardShare, expiry model.FoundryDashboardLinkExpiry) (
		*model.FoundryDashboardShare, error)
	UnpublishFoundryDashboard(ctx context.Context, workspaceID, id string) error
	SetFoundryDashboardSettings(ctx context.Context, workspaceID, userID string, publicLinks bool) error

	// How the workspace's answers read: an owner's or admin's change
	// (foundry_answer_settings.go)
	SetFoundryAnswerSettings(ctx context.Context, settings model.FoundryAnswerSettings) error

	// What the workspace's admins and members may do in each area: an
	// owner's change (foundry_role_permissions.go)
	SetFoundryRolePermissions(ctx context.Context, workspaceID string, levels access.RolePermissions, byUserID string) error

	// Automations: people's edits, approvals and runs by hand, and the
	// foundry-automation-worker's fires and runs (foundry_automations.go)
	CreateFoundryAutomation(ctx context.Context, a *model.FoundryAutomation, max model.Cap) error
	UpdateFoundryAutomation(ctx context.Context, workspaceID, id, ownerUserID string, expected int64, u model.FoundryAutomationUpdate) (*model.FoundryAutomation, error)
	ApproveFoundryAutomation(ctx context.Context, workspaceID, id, ownerUserID string, expected int64, next *time.Time) (*model.FoundryAutomation, error)
	PauseFoundryAutomation(ctx context.Context, workspaceID, id string, by model.FoundryAutomationActor) (*model.FoundryAutomation, error)
	ResumeFoundryAutomation(ctx context.Context, workspaceID, id, ownerUserID string, next *time.Time) (*model.FoundryAutomation, error)
	DeleteFoundryAutomation(ctx context.Context, workspaceID, id string, by model.FoundryAutomationActor) error
	RunFoundryAutomationNow(ctx context.Context, run *model.FoundryAutomationRun, triggerNodeID string, triggerOutput json.RawMessage,
		limits model.FoundryAutomationLimits) (*model.FoundryAutomationRun, error)
	CancelFoundryAutomationRun(ctx context.Context, workspaceID, id string, by model.FoundryAutomationActor) (*model.FoundryAutomationRun, error)
	// PauseFoundryAutomationsOf pauses the member's automations as their
	// owner's who lost access; its host calls it in the transaction that
	// removes the member.
	PauseFoundryAutomationsOf(ctx context.Context, workspaceID, userID string) error
	TouchFoundryAutomation(ctx context.Context, id string) error
	FireFoundryAutomation(ctx context.Context, f model.FoundryAutomationFire, limits model.FoundryAutomationLimits) (model.FoundryAutomationFired, error)
	ClaimFoundryAutomationRun(ctx context.Context, workerID string, lease time.Duration) (*model.FoundryAutomationRun, error)
	RenewFoundryAutomationRunLease(ctx context.Context, id, workerID string, lease time.Duration) error
	StartFoundryAutomationNode(ctx context.Context, runID, workerID, nodeID string, status model.FoundryAutomationNodeStatus) error
	PutBackFoundryAutomationNode(ctx context.Context, runID, workerID, nodeID string) error
	StartFoundryAutomationAssistant(ctx context.Context, runID, workerID, nodeID string, thread *model.FoundryAgentThread, turn *model.FoundryAgentTurn) error
	EndFoundryAutomationNode(ctx context.Context, runID, workerID, nodeID string, end model.FoundryAutomationNodeEnd) error
	AwaitFoundryAutomationJob(ctx context.Context, runID, workerID, nodeID string, job model.FoundryAutomationJob, output json.RawMessage) error
	MarkFoundryAutomationCause(ctx context.Context, runID string, job model.FoundryAutomationJob) error
	YieldFoundryAutomationRun(ctx context.Context, id, workerID string, at time.Time, why string) error
	RetryFoundryAutomationRun(ctx context.Context, id, workerID string, at time.Time, why string) error
	FinishFoundryAutomationRun(ctx context.Context, id, workerID string, end model.FoundryAutomationRunEnd) error
	PruneFoundryAutomationRuns(ctx context.Context, before time.Time) (int, error)

	// Suggestions for a new automation: queued by reads, written by the
	// Assistant's worker under a lease.
	QueueFoundryAutomationSuggestions(ctx context.Context, workspaceID, ontologyID, versionID string, questions []string, perHour model.Cap,
		retryAfter time.Duration) (*model.FoundryAutomationSuggestions, error)
	ClaimFoundryAutomationSuggestions(ctx context.Context, workerID string, lease time.Duration) (*model.FoundryAutomationSuggestions, error)
	RenewFoundryAutomationSuggestionsLease(ctx context.Context, ontologyID, versionID, workerID string, lease time.Duration) error
	FinishFoundryAutomationSuggestions(ctx context.Context, ontologyID, versionID, workerID string, end model.FoundryAutomationSuggestionsEnd) error
	ChargeFoundryAutomationSuggestions(ctx context.Context, workspaceID string, usdMicros int64) error

	// Company research for a new ontology's goal (foundry_company_research.go):
	// each model call started under its limits, then finished with its spend.
	CheckFoundryCompanyResearchHour(ctx context.Context, userID string, perUserPerHour model.Cap) error
	StartFoundryCompanyResearch(ctx context.Context, r *model.FoundryCompanyResearch, limits model.FoundryCompanyResearchLimits) error
	FinishFoundryCompanyResearch(ctx context.Context, workspaceID, id string, result json.RawMessage, spend model.FoundryCompanyResearchSpend) error

	// The workspace's audit log (foundry_audit.go): an event written once
	// by its id, the retention sweep, and the purge of deleted workspaces'.
	AppendFoundryAuditEvent(ctx context.Context, ev audit.Event) error
	SweepFoundryAuditEvents(ctx context.Context, before time.Time, perWorkspace int) (int, error)
	PurgeDeletedWorkspacesAudit(ctx context.Context, batch int) (int, error)

	// The ledger of what AI work costs (foundry_ai_spend.go): an attempt
	// opened under its workspace's limit, then reported on by its id.
	OpenFoundryAISpend(ctx context.Context, a model.AISpend, limit *model.AILimit) (grantMicros int64, err error)
	RecordFoundryAISpend(ctx context.Context, id string, usdMicros int64) error
	CloseFoundryAISpend(ctx context.Context, id string, usdMicros int64) error
}

// mysqlDB is the MySQL Store. db is the pool, or the transaction inside
// WithTx; root opens transactions and is nil on a transaction's copy.
type mysqlDB struct {
	db         Executor
	root       *sql.DB
	workspaces Workspaces
}

// NewMySQL is the store on db, whose host's workspaces are workspaces.
func NewMySQL(db *sql.DB, workspaces Workspaces) Store {
	return &mysqlDB{db: db, root: db, workspaces: workspaces}
}

// InTx is the store inside tx, a transaction its host began on the same
// database, for a write of the host that Foundry's must commit with. Its
// WithTx is refused, as a nested transaction.
func InTx(tx Executor, workspaces Workspaces) Store {
	return &mysqlDB{db: tx, workspaces: workspaces}
}

var _ Store = (*mysqlDB)(nil)

// planEnded is why a question or a turn that waited ended without running:
// its workspace may start no work (Workspaces.Stopped).
const planEnded = "the workspace's Foundry plan ended before this ran"

// workStopped reports whether workspaceID may start no work
// (Workspaces.Stopped).
func (s *mysqlDB) workStopped(ctx context.Context, workspaceID string) (stopped bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT `+s.workspaces.Stopped("w.id")+` FROM `+s.workspaces.Table()+` w WHERE w.id=?`, workspaceID).Scan(&stopped)
	return stopped, err
}

// withTx is WithTx for the store's own methods: fn gets the transaction's
// *mysqlDB, so it reaches the unexported helpers. Like WithTx, it is refused
// inside a host's transaction; inTx joins one.
func (s *mysqlDB) withTx(ctx context.Context, fn func(tx *mysqlDB) error) error {
	return s.WithTx(ctx, func(txDB Store) error { return fn(txDB.(*mysqlDB)) })
}

// WithTx runs fn against a tx-scoped Store, committing on success and rolling
// back on error or panic. Nested transactions are not supported.
func (s *mysqlDB) WithTx(ctx context.Context, fn func(Store) error) (err error) {
	if s.root == nil {
		return fmt.Errorf("store: nested WithTx is not supported")
	}
	tx, err := s.root.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if err = fn(&mysqlDB{db: tx, workspaces: s.workspaces}); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// claimLease leases one due row of table to workerID, in a transaction of
// its own on root. pick selects the row FOR UPDATE SKIP LOCKED and returns it
// with its id; ErrNotFound (none due) makes claimLease return T's zero and no
// error. The row is then set running, with one more attempt, leased to
// workerID until now+lease; claimed sets the same on the returned value, and
// may read more in the transaction, before it commits. what names the row in
// errors.
//
// A row taken from the queue loses its error: a retry wrote why the attempt
// before failed and that the row waited, and neither is true while the next
// attempt runs. A running row whose lease ran out keeps what it has. claimed
// does the same on the value it returns (retryErrorCleared), checking the
// status pick read before it sets the new one. Every table claimed here has
// an error column.
//
// Claims at once (a worker's slots, replicas) lock the due rows they scan,
// so InnoDB may roll one back as a deadlock's victim: nothing of it was
// written, so it is tried again, three times in all, as a claim that only
// waited would have gone on.
func claimLease[T any](ctx context.Context, root *sql.DB, what, table, workerID string, lease time.Duration,
	pick func(*sql.Tx) (T, string, error), claimed func(tx *sql.Tx, row T, now, leaseUntil time.Time) error) (T, error) {
	row, err := claimLeaseOnce(ctx, root, what, table, workerID, lease, pick, claimed)
	for tries := 1; isDeadlock(err) && tries < 3; tries++ {
		row, err = claimLeaseOnce(ctx, root, what, table, workerID, lease, pick, claimed)
	}
	return row, err
}

// claimLeaseOnce is one transaction of claimLease.
func claimLeaseOnce[T any](ctx context.Context, root *sql.DB, what, table, workerID string, lease time.Duration,
	pick func(*sql.Tx) (T, string, error), claimed func(tx *sql.Tx, row T, now, leaseUntil time.Time) error) (_ T, err error) {
	var none T
	if root == nil {
		return none, fmt.Errorf("%s claim requires a root database connection", what)
	}
	tx, err := root.BeginTx(ctx, nil)
	if err != nil {
		return none, fmt.Errorf("begin %s claim: %w", what, err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	row, id, err := pick(tx)
	if err == ErrNotFound {
		_ = tx.Rollback()
		return none, nil
	}
	if err != nil {
		return none, fmt.Errorf("select %s claim: %w", what, err)
	}
	now := time.Now().UTC()
	leaseUntil := now.Add(lease)
	if _, err = tx.ExecContext(ctx, `
UPDATE `+table+`
SET error=IF(status='queued', NULL, error), status='running', attempts=attempts+1, lease_owner=?, lease_until=?,
    started_at=COALESCE(started_at, NOW(6))
WHERE id=?`, workerID, leaseUntil, id); err != nil {
		return none, fmt.Errorf("claim %s: %w", what, err)
	}
	if err = claimed(tx, row, now, leaseUntil); err != nil {
		return none, err
	}
	if err = tx.Commit(); err != nil {
		return none, fmt.Errorf("commit %s claim: %w", what, err)
	}
	return row, nil
}

// retryErrorCleared is the error of a row a claim took, as claimLease's
// statement left it: none when the row was picked from the queue, the stored
// one when it was running under a lease that ran out.
func retryErrorCleared(queued bool, stored *string) *string {
	if queued {
		return nil
	}
	return stored
}

// WorkspaceDeleting reports whether a workspace is deleted or being deleted:
// ErrNotFound when it is absent.
func (s *mysqlDB) WorkspaceDeleting(ctx context.Context, id string) (bool, error) {
	return s.workspaces.Deleting(ctx, s.db, id)
}
