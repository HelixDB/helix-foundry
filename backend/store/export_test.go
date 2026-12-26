package store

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

// FoundryGraphJobClaim and FoundryRefreshAging are the graph job claim's
// read and how long a refresh's job waits behind users' jobs, for the tests
// that age a refresh and explain the claim's plan.
const (
	FoundryGraphJobClaim = foundryGraphJobClaim
	FoundryRefreshAging  = foundryRefreshAging
)
