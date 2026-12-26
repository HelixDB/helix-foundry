package foundrygraphworker

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var jobs = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_jobs_total",
	Help: "Graph job attempts by outcome: succeeded, budget_exhausted, failed, retried, merged, or parked (waiting for its People enrichment lookups).",
}, []string{"outcome"})

var refreshLag = promauto.NewHistogram(prometheus.HistogramOpts{
	Name:    "helix_foundry_refresh_lag_seconds",
	Help:    "How long a refresh load waited between being queued and its first claim; growth means the deployment needs more graph workers.",
	Buckets: []float64{1, 10, 30, 60, 300, 900, 1800, 3600, 4 * 3600},
})

var startingRetries = promauto.NewCounter(prometheus.CounterOpts{
	Name: "helix_foundry_graph_starting_retries_total",
	Help: "Graph job attempts tried again soon, uncounted, because the gateway had not taken their new database on yet " +
		"(tenant_not_provisioned or rate_limit_unavailable) and none of their queries reached it.",
})

var unreachableRetries = promauto.NewCounter(prometheus.CounterOpts{
	Name: "helix_foundry_graph_unreachable_retries_total",
	Help: "Graph job attempts tried again soon, uncounted, because no connection to their database could be made " +
		"(refused, or its name didn't resolve: a HelixDB opening its store or restarting; or this host had no local port or file free for it) " +
		"and none of their queries reached it.",
})

var busyRetries = promauto.NewCounter(prometheus.CounterOpts{
	Name: "helix_foundry_graph_busy_retries_total",
	Help: "Graph job attempts tried again soon, uncounted, because the ontology agent turned their call away before any event: " +
		"every one of its calls was taken (RESOURCE_EXHAUSTED), or another job was writing the database (ABORTED).",
})

var loadDeletes = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_load_deletes_total",
	Help: "Delete job attempts by outcome: done, retried, or failed (the load is left delete_failed; alert on it).",
}, []string{"outcome"})

// durationBuckets span a small extract (seconds) to a load that uses its whole attempt (2h).
var durationBuckets = []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800, 3600, 7200}

var jobSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "helix_foundry_graph_job_seconds",
	Help:    "How long a graph job attempt took, by kind (load, extract, apply, resend, delete), the origin of the load it works on (user or refresh) and outcome.",
	Buckets: durationBuckets,
}, []string{"kind", "origin", "outcome"})

var stepSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name: "helix_foundry_graph_step_seconds",
	Help: "How long a step of a graph job attempt took: boost (lifting the database's rate limit and waiting for the gateway to have it), " +
		"tables (pinning and downloading snapshots), ingest, extract, resend, compare or delete.",
	Buckets: durationBuckets,
}, []string{"step"})

var chunkRows = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_rows_total",
	Help: "Table rows the ontology agent handled in its chunks, by job kind.",
}, []string{"kind"})

var chunks = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_chunks_total",
	Help: "Chunks the ontology agent handled, by job kind and outcome: loaded, already_loaded (a retry found it stored), empty, or unknown.",
}, []string{"kind", "outcome"})

var sampleDocuments = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_sample_documents_total",
	Help: "Sample documents a job sent with the extraction shipped with the sample (sample.Extraction), by whether every model call " +
		"replayed from it (replayed true) or some were asked of the model (false: the shipped extraction is stale for the engine's " +
		"prompts or the models; record it again).",
}, []string{"replayed"})

var documentsHeld = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_documents_held_total",
	Help: "Documents a job no person started held back unsent, by reason: set_allowance (the month's allowance of their set, or of its " +
		"workspace's sets of its kind, is spent: config.FoundryConfig.SetAllowances). They wait for next month or a load a person starts.",
}, []string{"reason"})

var applies = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_applies_total",
	Help: "Apply jobs that ended, by outcome: done (the tables are up to date), unsupported (a full refresh load replaces it) or failed.",
}, []string{"outcome"})

var applyRows = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_apply_rows_total",
	Help: "Table rows an apply wrote, by change: added, changed or removed. Rows it found unchanged are not counted.",
}, []string{"change"})

var changeFileRows = promauto.NewCounter(prometheus.CounterOpts{
	Name: "helix_foundry_graph_change_file_rows_total",
	Help: "Changes an apply sent as change files in place of whole snapshots, one per changed key.",
})

var documentsRemoved = promauto.NewCounter(prometheus.CounterOpts{
	Name: "helix_foundry_graph_documents_removed_total",
	Help: "Deleted documents a job took out of its load's graph: their sections, mentions and quotes, and what they alone held up.",
})

var rebuilds = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_rebuilds_total",
	Help: "Refresh loads that replaced a load applies had brought up to date, by what comparing the two found: equal, drifted (alert on it), held (only the claims documents held back differ) or failed, or skipped (not compared: the replaced load was moved in place between versions, so the two record different version labels).",
}, []string{"outcome"})

var applyDrift = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_apply_drift_total",
	Help: "Labels that differ between an applied load and the rebuild that replaced it, by kind: entity, fact, evidence, violation or held.",
}, []string{"kind"})

var releases = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_releases_total",
	Help: "Release decisions (a person's approvals of held claims) the ontology agent reported on, by outcome (written, refused, missed, " +
		"not_held: sent again and already written, or never held by the load) and, for a refusal, the agent's reason.",
}, []string{"outcome", "reason"})

var nameOutcomes = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_names_total",
	Help: "Name decisions the ontology agent reported on in a document, by decision (resolve: the document's own; alias: a name another " +
		"document's resolve linked to an entity, carried to every document), outcome (written, not_asked, not_named or refused) and, for a " +
		"refusal, the agent's reason.",
}, []string{"decision", "outcome", "reason"})

var resendsRefused = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_graph_resends_refused_total",
	Help: "Documents a resend job could not send again or the agent could not replay, whose waiting approvals were refused, by reason: " +
		"not_replayed (the saved extraction didn't replay at no cost), document_gone, document_unread, document_failed or " +
		"too_large (the document with its decisions is more than one Extract takes).",
}, []string{"reason"})

// documentsUnread counts the documents load jobs ended with unread because
// the model failed them, by the class most failed with (ai.UnreadFailure).
var documentsUnread = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_documents_unread_total",
	Help: "Documents a load job ended with unread because the model failed, by model failure class.",
}, []string{"model_failure"})

var fillOutcomes = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_fill_documents_total",
	Help: "Documents a fill sent ended, by outcome (written, nothing, native, refused) and a refusal's reason.",
}, []string{"outcome", "reason"})

var reloads = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_reloads_total",
	Help: "Subgraph reload jobs that ended, by outcome: done (the selection's tables are up to date), untouched (refused before anything " +
		"was written: the load is as it was) or touched (stopped after an Ingest was sent: a full refresh load replaces it).",
}, []string{"outcome"})

var reloadUnsettled = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_reload_unsettled_rows_total",
	Help: "Rows an apply's or a subgraph reload's Ingest left waiting for what changed around them when settling ran out of rounds " +
		"(contract 4.50.0 settled.unsettled), by job kind: the next apply or a new load states them.",
}, []string{"kind"})

var reloadRows = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_reload_rows_total",
	Help: "Table rows a subgraph reload's Ingest added, changed or removed, by where the stream's mapping sits: inside (a mapping of a " +
		"subgraph reloaded), cascade (one that reads a table the reload read afresh, or looks up into a stream that changed) or other " +
		"(neither: alert on it).",
}, []string{"where"})
