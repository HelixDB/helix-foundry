package store

import "github.com/helixdb/helix-foundry/backend/store/model"

// FoundryDocumentSetSelect is what every read of sets selects, for the tests
// that explain its plan.
const FoundryDocumentSetSelect = "SELECT " + foundryDocumentSetColumns + foundryDocumentSets

// FoundryLiveDocumentSetIDs reads the ids of the live sets, for the test that
// explains its plan.
const FoundryLiveDocumentSetIDs = foundryLiveDocumentSetIDs

// SetAfterHealPublishBatch runs fn after each batch a heal publish
// commits, until the test ends.
func SetAfterHealPublishBatch(t interface{ Cleanup(func()) }, fn func()) {
	afterHealPublishBatch = fn
	t.Cleanup(func() { afterHealPublishBatch = func() {} })
}

// FoundrySlackRevokedThreads and FoundrySlackIdleThreads are the Slack
// thread purge's candidate reads, for the test that explains their plans.
const (
	FoundrySlackRevokedThreads = foundrySlackRevokedThreads
	FoundrySlackIdleThreads    = foundrySlackIdleThreads
)

// FoundryRefreshAging is how long a refresh's job waits behind users' jobs,
// for the tests that age one.
const FoundryRefreshAging = foundryRefreshAging

// FoundryRefreshOverdue is how long after that it goes by age alone.
const FoundryRefreshOverdue = foundryRefreshOverdue

// FoundryGraphJobTurn and OntologyGenerationTurn are the claims' reads of
// whose turn it is, for the tests that explain their plans.
func FoundryGraphJobTurn(workspaces Workspaces) string {
	return foundryGraphJobTurns(workspaces).workspace(0)
}

func OntologyGenerationTurn(workspaces Workspaces) string {
	return ontologyGenerationTurns(workspaces, model.OntologyDraftLane).workspace(0)
}

// FoundryAISpent is the ledger's sum, for the test that explains its plan.
const FoundryAISpent = foundryAISpent
