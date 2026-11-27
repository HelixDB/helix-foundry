package foundryfindingsworker

import (
	"context"
	"time"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// findingsStore is what the worker asks of the store: the run's lease, the
// load's state, measures and series, findings, goals, hunts, the notebook and
// spend. store.Store satisfies it; tests use a DB or a fake.
type findingsStore interface {
	ClaimFoundryFindingRun(ctx context.Context, workerID, runID string, lease time.Duration) (*model.FoundryFindingsClaim, error)
	RenewFoundryFindingRun(ctx context.Context, workerID, runID string, lease time.Duration, helixRequests uint32) error
	// FoundryFindingHelixRequestsSince is the day's bound's count (a workspace's); the recheck and swarm ones are an ontology's.
	FoundryFindingHelixRequestsSince(ctx context.Context, workspaceID string, since time.Time) (uint64, error)
	FoundryFindingRecheckRequestsSince(ctx context.Context, ontologyID string, since time.Time) (uint64, error)
	FoundryFindingAgentRanSince(ctx context.Context, ontologyID string, since time.Time) (bool, error)
	ListFoundryLoadInputs(ctx context.Context, workspaceID string, loadIDs []string) (map[string]model.FoundryLoadInputs, error)
	FinishFoundryFindingRun(ctx context.Context, workerID, runID string, end model.FoundryFindingsRunEnd) (bool, error)
	FoundryLoadState(ctx context.Context, ontologyID string) (model.FoundryFindingsLoadState, error)
	FoundryDatabaseBoosted(ctx context.Context, ontologyID string) (bool, error)
	FoundryLoadUnchecked(ctx context.Context, loadID string) ([]string, error)
	GetFoundryFindingsSettings(ctx context.Context, workspaceID string) (*model.FoundryFindingsSettings, error)
	PruneFoundryFindings(ctx context.Context, limit int) (stripped, deleted int, err error)

	GetFoundryLoad(ctx context.Context, ontologyID, id string) (*model.FoundryLoad, error)
	GetOntologyVersion(ctx context.Context, ontologyID, id string) (*model.OntologyVersion, error)
	ListFoundryLoadSources(ctx context.Context, loadIDs []string) (map[string][]model.FoundryLoadSource, error)
	ListOntologyGenerations(ctx context.Context, ontologyID string, limit int) ([]*model.OntologyGeneration, error)

	ListFoundryGoals(ctx context.Context, ontologyID string, archived bool) ([]*model.FoundryGoal, error)
	DueFoundryHunts(ctx context.Context, ontologyID string, limit int) ([]model.FoundryHuntDue, error)
	FinishFoundryHunt(ctx context.Context, workerID, runID string, f model.FoundryHuntFinish) (bool, error)
	ListFoundryLeadExclusions(ctx context.Context, ontologyID, goalID string) ([]model.FoundryLeadExclusion, error)

	SaveFoundryFindingMeasures(ctx context.Context, in store.FoundryFindingMeasuresSave) ([]store.FoundryFindingSeriesResult, error)
	ListFoundryFindingMeasures(ctx context.Context, ontologyID string, keys ...string) (map[string]model.FoundryFindingsMeasurePair, error)
	AppendFoundryFindingSeries(ctx context.Context, workerID, runID string, samples []store.FoundryFindingSeriesSample, asOf findings.Day) ([]store.FoundryFindingSeriesResult, error)
	ListFoundryFindingSeries(ctx context.Context, ontologyID string, ids ...string) ([]model.FoundryFindingsSeries, error)

	PublishFoundryFindingRun(ctx context.Context, p store.FoundryFindingPublish) (store.FoundryFindingPublished, error)
	RecordFoundryFindingCheckFailures(ctx context.Context, workerID, runID string, fingerprints []string) (map[string]uint8, error)
	ListFoundryFindingsToCheck(ctx context.Context, ontologyID string, kinds []model.FindingKind, limit int) ([]*model.FoundryFinding, error)
	ListFoundryFindingStates(ctx context.Context, ontologyID string) ([]model.FoundryFindingsState, error)

	ListFoundryFindingHypotheses(ctx context.Context, ontologyID string, states ...string) ([]model.FoundryFindingsHypothesis, error)
	SaveFoundryFindingHypotheses(ctx context.Context, workerID, runID string, hyps []model.FoundryFindingsHypothesis) error
	SaveFoundryFindingCandidates(ctx context.Context, workerID, runID string, cands []model.FoundryFindingsCandidate) error

	ReserveFoundryFindingSpend(ctx context.Context, r model.FoundryFindingsSpendRequest) (model.FoundryFindingsSpendStop, error)
	SettleFoundryFindingSpend(ctx context.Context, workspaceID, ontologyID string, month time.Time, c model.FoundryFindingsComponent, reserved, used int64) error
}

