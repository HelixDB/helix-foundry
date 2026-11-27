package foundryfindingsworker

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var runsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_findings_runs_total",
	Help: "Findings runs by outcome: published, incomplete, paused, deferred, failed, stale (the load changed under it or its lease was taken), " +
		"lost (the lease lapsed before its end was recorded) or held (another worker's).",
}, []string{"outcome"})

var measuresTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "helix_foundry_findings_measures_total",
	Help: "Measures read and answered.",
})

var skippedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_findings_skipped_total",
	Help: "Measures not read or not answered, by reason: too_broad, budget, throttled, contended, busy, overlapped, not_planned, failed, idle, unchanged.",
}, []string{"reason"})

var findingsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_findings_findings_total",
	Help: "Findings a run published, by what happened: opened, seen, lost or refused (a new lead past the run's cap).",
}, []string{"event"})

var helixRequests = promauto.NewHistogram(prometheus.HistogramOpts{
	Name:    "helix_foundry_findings_helix_requests",
	Help:    "Helix requests a run made, background lane.",
	Buckets: []float64{0, 10, 50, 100, 200, 400, 800, 1600, 3200, 6400},
})

var usdMicros = promauto.NewHistogram(prometheus.HistogramOpts{
	Name:    "helix_foundry_findings_usd_micros",
	Help:    "Millionths of a US dollar of model spend a run settled.",
	Buckets: []float64{0, 1e4, 5e4, 1e5, 3e5, 1e6, 2e6},
})

var lagSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
	Name:    "helix_foundry_findings_lag_seconds",
	Help:    "How long a run waited between its owed due time and its claim: the alert is p95 over six hours.",
	Buckets: []float64{1, 30, 60, 300, 900, 3600, 6 * 3600, 24 * 3600},
})

var huntsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_findings_hunts_total",
	Help: "Hunt goals worked, by outcome: ran, unchanged, no_ai, budget, paused.",
}, []string{"outcome"})

var leadsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_findings_leads_total",
	Help: "Leads the criteria pass proved, by the gate's verdict: verified or the reason it rejected.",
}, []string{"verdict"})

var hypothesesTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_findings_hypotheses_total",
	Help: "Notebook events: registered, promoted, dropped, refused.",
}, []string{"event"})

var slotsBusy = promauto.NewGauge(prometheus.GaugeOpts{
	Name: "helix_foundry_findings_slots_busy",
	Help: "Run slots in use on this replica (of four); the alert is saturation.",
})
