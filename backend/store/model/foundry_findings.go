package model

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// The closed sets of findings (backend/findings, foundry_findings*): each a
// sealed interface or an enum whose names are the column values the CHECKs
// list. Dates are UTC midnights; findings.Day converts.

// FindingKind is what a finding is.
type FindingKind string

const (
	FindingInsight  FindingKind = "insight"
	FindingChange   FindingKind = "change"
	FindingDecision FindingKind = "decision"
	FindingLead     FindingKind = "lead"
	FindingEmerging FindingKind = "emerging"
)

// FindingKinds are every kind, in column order.
var FindingKinds = []FindingKind{FindingInsight, FindingChange, FindingDecision, FindingLead, FindingEmerging}

// FindingFamily is the measure a finding rests on (17 values); an emerging
// finding has its measure's, a hunt's miss pattern and leads FamilyHunt.
type FindingFamily string

const (
	FamilyVolume        FindingFamily = "volume"
	FamilyBreaks        FindingFamily = "breaks"
	FamilyMix           FindingFamily = "mix"
	FamilyTrend         FindingFamily = "trend"
	FamilyFreshness     FindingFamily = "freshness"
	FamilyCoverage      FindingFamily = "coverage"
	FamilyFlags         FindingFamily = "flags"
	FamilyConcentration FindingFamily = "concentration"
	FamilyOutlier       FindingFamily = "outlier"
	FamilyCycleTime     FindingFamily = "cycle_time"
	FamilySegmentTrend  FindingFamily = "segment_trend"
	FamilyHub           FindingFamily = "hub"
	FamilySourceGap     FindingFamily = "source_gap"
	FamilyGoalProgress  FindingFamily = "goal_progress"
	FamilyLongTrend     FindingFamily = "long_trend"
	FamilyCohort        FindingFamily = "cohort"
	FamilyHunt          FindingFamily = "hunt"
)

// FindingFamilies are every family, in column order.
var FindingFamilies = []FindingFamily{
	FamilyVolume, FamilyBreaks, FamilyMix, FamilyTrend, FamilyFreshness, FamilyCoverage, FamilyFlags,
	FamilyConcentration, FamilyOutlier, FamilyCycleTime, FamilySegmentTrend, FamilyHub, FamilySourceGap,
	FamilyGoalProgress, FamilyLongTrend, FamilyCohort, FamilyHunt,
}

// Valid reports whether f is a family.
func (f FindingFamily) Valid() bool { return slices.Contains(FindingFamilies, f) }

// FindingTab is where a finding is listed.
type FindingTab string

const (
	TabDecisions FindingTab = "decisions"
	TabHealth    FindingTab = "health"
	TabLeads     FindingTab = "leads"
)

// FindingOrigin is who raised a finding: a detector, an agent, or the
// criteria pass (seeded).
type FindingOrigin string

const (
	OriginDetector FindingOrigin = "detector"
	OriginAgent    FindingOrigin = "agent"
	OriginSeeded   FindingOrigin = "seeded"
)

// FindingChallenge is how a refuter treated a finding.
type FindingChallenge string

const (
	ChallengeNone         FindingChallenge = "none"
	ChallengeSurvived     FindingChallenge = "survived"
	ChallengeUnchallenged FindingChallenge = "unchallenged"
	ChallengeChallenged   FindingChallenge = "challenged"
)

// FindingDir is the direction of a change.
type FindingDir string

const (
	DirUp   FindingDir = "up"
	DirDown FindingDir = "down"
)

// FindingDismissReason is why a person dismissed a lead.
type FindingDismissReason string

const (
	DismissNotAFit        FindingDismissReason = "not_a_fit"
	DismissAlreadyHandled FindingDismissReason = "already_handled"
	DismissWrongMatch     FindingDismissReason = "wrong_match"
)

// FindingDismissReasons are every reason, in column order.
var FindingDismissReasons = []FindingDismissReason{DismissNotAFit, DismissAlreadyHandled, DismissWrongMatch}

// FindingStatus is where a finding stands: New, Acknowledged, Accepted,
// Dismissed or Stale. Name is the status column's value.
type FindingStatus interface {
	Name() string
	findingStatus()
}

// FindingOpen is a status a finding that still holds has: New,
// Acknowledged or Accepted. A stale finding remembers one as Was.
type FindingOpen interface {
	FindingStatus
	findingOpen()
}

// FindingNew has not been looked at.
type FindingNew struct{}

// FindingAcknowledged was acknowledged (a lead: "Following up").
type FindingAcknowledged struct{}

// FindingAccepted is a decision whose Option a person accepted, with the
// hash of the proof it was accepted on.
type FindingAccepted struct{ Option, ProofHash string }

// FindingDismissed was dismissed, with what it takes to reopen it.
type FindingDismissed struct{ Why FindingDismissal }

// FindingStale no longer holds (or can't be checked), and was Was.
type FindingStale struct {
	Reason FindingStaleReason
	Was    FindingOpen
}

func (FindingNew) Name() string          { return "new" }
func (FindingAcknowledged) Name() string { return "acknowledged" }
func (FindingAccepted) Name() string     { return "accepted" }
func (FindingDismissed) Name() string    { return "dismissed" }
func (FindingStale) Name() string        { return "stale" }

func (FindingNew) findingStatus()          {}
func (FindingAcknowledged) findingStatus() {}
func (FindingAccepted) findingStatus()     {}
func (FindingDismissed) findingStatus()    {}
func (FindingStale) findingStatus()        {}

func (FindingNew) findingOpen()          {}
func (FindingAcknowledged) findingOpen() {}
func (FindingAccepted) findingOpen()     {}

// FindingDismissal is what a dismissal remembers, by kind: Measured for
// every kind but a lead, LeadDismissal for a lead, so a lead can't be
// dismissed without a reason.
type FindingDismissal interface{ findingDismissal() }

// DismissalMeasured remembers a finding's magnitude and its targets (by
// entity_key; those known only by norm_name aren't kept).
type DismissalMeasured struct {
	MagnitudeAt float64
	TargetsAt   []string
}

// DismissalLead remembers why, and the latest success date at dismissal
// (nil if none).
type DismissalLead struct {
	Reason    FindingDismissReason
	SuccessOn *time.Time
}

func (DismissalMeasured) findingDismissal() {}
func (DismissalLead) findingDismissal()     {}

// FindingStaleReason is why a finding went stale; Code is the column's
// value and Detail the stale_detail JSON (nil if none).
type FindingStaleReason interface {
	Code() string
	Detail() json.RawMessage
	staleReason()
}

type (
	// StaleNotRefound: the detector measured and no longer emits it.
	StaleNotRefound struct{}
	// StaleNotMeasurable: its identity left this version's catalogue, or its series was reset.
	StaleNotMeasurable struct{}
	// StaleNotRechecked: unmeasured since Since.
	StaleNotRechecked struct{ Since time.Time }
	// StaleDataChanged: a claim became false; the numbers are rendered text.
	StaleDataChanged struct{ Claim, Before, After string }
	// StaleTimePassed: it held when the data was read as of its day.
	StaleTimePassed struct{}
	// StaleSchemaGone: a read names a type, prop or link the version lost.
	StaleSchemaGone struct{}
	// StaleUnreadable: three re-checks in a row could not read it.
	StaleUnreadable struct{}
	// StaleFlipped: a decision's premise flipped.
	StaleFlipped struct{ Flip string }
	// StaleCrowdedOut: a cap took the lowest score.
	StaleCrowdedOut struct{}
	// StaleGoalChanged: its goal's criteria moved on.
	StaleGoalChanged struct{}
	// StaleGoalArchived: its goal was archived.
	StaleGoalArchived struct{}
	// StaleSubjectGone: a lead's subject left the load.
	StaleSubjectGone struct{}
	// StaleActed: a lead's gap stopped holding while it still fit and succeeded.
	StaleActed struct{}
)

func (StaleNotRefound) Code() string    { return "not_refound" }
func (StaleNotMeasurable) Code() string { return "not_measurable" }
func (StaleNotRechecked) Code() string  { return "not_rechecked" }
func (StaleDataChanged) Code() string   { return "data_changed" }
func (StaleTimePassed) Code() string    { return "time_passed" }
func (StaleSchemaGone) Code() string    { return "schema_gone" }
func (StaleUnreadable) Code() string    { return "unreadable" }
func (StaleFlipped) Code() string       { return "flipped" }
func (StaleCrowdedOut) Code() string    { return "crowded_out" }
func (StaleGoalChanged) Code() string   { return "goal_changed" }
func (StaleGoalArchived) Code() string  { return "goal_archived" }
func (StaleSubjectGone) Code() string   { return "subject_gone" }
func (StaleActed) Code() string         { return "acted" }

func (StaleNotRefound) Detail() json.RawMessage    { return nil }
func (StaleNotMeasurable) Detail() json.RawMessage { return nil }
func (r StaleNotRechecked) Detail() json.RawMessage {
	return detail(map[string]string{"since": r.Since.UTC().Format(time.DateOnly)})
}
func (r StaleDataChanged) Detail() json.RawMessage {
	return detail(map[string]string{"claim": r.Claim, "before": r.Before, "after": r.After})
}
func (StaleTimePassed) Detail() json.RawMessage   { return nil }
func (StaleSchemaGone) Detail() json.RawMessage   { return nil }
func (StaleUnreadable) Detail() json.RawMessage   { return nil }
func (r StaleFlipped) Detail() json.RawMessage    { return detail(map[string]string{"flip": r.Flip}) }
func (StaleCrowdedOut) Detail() json.RawMessage   { return nil }
func (StaleGoalChanged) Detail() json.RawMessage  { return nil }
func (StaleGoalArchived) Detail() json.RawMessage { return nil }
func (StaleSubjectGone) Detail() json.RawMessage  { return nil }
func (StaleActed) Detail() json.RawMessage        { return nil }

func (StaleNotRefound) staleReason()    {}
func (StaleNotMeasurable) staleReason() {}
func (StaleNotRechecked) staleReason()  {}
func (StaleDataChanged) staleReason()   {}
func (StaleTimePassed) staleReason()    {}
func (StaleSchemaGone) staleReason()    {}
func (StaleUnreadable) staleReason()    {}
func (StaleFlipped) staleReason()       {}
func (StaleCrowdedOut) staleReason()    {}
func (StaleGoalChanged) staleReason()   {}
func (StaleGoalArchived) staleReason()  {}
func (StaleSubjectGone) staleReason()   {}
func (StaleActed) staleReason()         {}

func detail(v any) json.RawMessage {
	out, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("findings: stale detail: %v", err)) // string maps always encode
	}
	return out
}

// ParseFindingStaleReason reads a stale_reason column and its stale_detail
// back, refusing a code or a detail it doesn't know.
func ParseFindingStaleReason(code string, detail json.RawMessage) (FindingStaleReason, error) {
	var d map[string]string
	if len(detail) > 0 {
		if err := json.Unmarshal(detail, &d); err != nil {
			return nil, fmt.Errorf("stale detail: %w", err)
		}
	}
	switch code {
	case "not_refound":
		return StaleNotRefound{}, nil
	case "not_measurable":
		return StaleNotMeasurable{}, nil
	case "not_rechecked":
		since, err := time.Parse(time.DateOnly, d["since"])
		if err != nil {
			return nil, fmt.Errorf("not_rechecked since %q: %w", d["since"], err)
		}
		return StaleNotRechecked{Since: since}, nil
	case "data_changed":
		return StaleDataChanged{Claim: d["claim"], Before: d["before"], After: d["after"]}, nil
	case "time_passed":
		return StaleTimePassed{}, nil
	case "schema_gone":
		return StaleSchemaGone{}, nil
	case "unreadable":
		return StaleUnreadable{}, nil
	case "flipped":
		return StaleFlipped{Flip: d["flip"]}, nil
	case "crowded_out":
		return StaleCrowdedOut{}, nil
	case "goal_changed":
		return StaleGoalChanged{}, nil
	case "goal_archived":
		return StaleGoalArchived{}, nil
	case "subject_gone":
		return StaleSubjectGone{}, nil
	case "acted":
		return StaleActed{}, nil
	}
	return nil, fmt.Errorf("unknown stale reason %q", code)
}

// FindingSkip is why a measure or a goal's work was not done in a run (shown
// in coverage). Code is its name.
type FindingSkip interface {
	Code() string
	skip()
}

type (
	// SkipTooBroad: the read would touch Count matches, past the budget's scan.
	SkipTooBroad struct{ Count uint64 }
	// SkipThrottled: the gateway refused.
	SkipThrottled struct{}
	// SkipContended: no background read permit was free in time.
	SkipContended struct{}
	// SkipBusy: the database holds a boost.
	SkipBusy struct{}
	// SkipOverlapped: a load write overlapped the read.
	SkipOverlapped struct{}
	// SkipBudget: the run's or the day's request budget ran out, or a read went over its limits.
	SkipBudget struct{}
	// SkipNotPlanned: the engine's catalogue no longer plans the key.
	SkipNotPlanned struct{}
	// SkipFailed: the read failed with Code (the engine's, never zero).
	SkipFailed struct{ ReadCode string }
	// SkipIdle: the ontology is inactive.
	SkipIdle struct{}
	// SkipUnchanged: same load state, and neither time-dependent nor windowed.
	SkipUnchanged struct{}
)

func (SkipTooBroad) Code() string   { return "too_broad" }
func (SkipThrottled) Code() string  { return "throttled" }
func (SkipContended) Code() string  { return "contended" }
func (SkipBusy) Code() string       { return "busy" }
func (SkipOverlapped) Code() string { return "overlapped" }
func (SkipBudget) Code() string     { return "budget" }
func (SkipNotPlanned) Code() string { return "not_planned" }
func (SkipFailed) Code() string     { return "failed" }
func (SkipIdle) Code() string       { return "idle" }
func (SkipUnchanged) Code() string  { return "unchanged" }

func (SkipTooBroad) skip()   {}
func (SkipThrottled) skip()  {}
func (SkipContended) skip()  {}
func (SkipBusy) skip()       {}
func (SkipOverlapped) skip() {}
func (SkipBudget) skip()     {}
func (SkipNotPlanned) skip() {}
func (SkipFailed) skip()     {}
func (SkipIdle) skip()       {}
func (SkipUnchanged) skip()  {}

// GoalDirection is where a metric goal wants its number to go.
type GoalDirection string

const (
	GoalIncrease GoalDirection = "increase"
	GoalDecrease GoalDirection = "decrease"
	GoalHold     GoalDirection = "hold"
)

// GoalTarget is a metric goal's target; Value is a decimal in text.
type GoalTarget struct {
	Value     string
	Direction GoalDirection
	By        *time.Time
}

// FindingGoalKind is what a goal is, as foundry_goals stores it: the
// columns' JSON, parsed by findings.ParseGoal.
type FindingGoalKind interface{ goalKind() }

// GoalUnmeasured is a goal with no measure: its text only.
type GoalUnmeasured struct{}

// GoalMetric is one typed query returning a count or an ungrouped
// aggregate, read at Pointer (relative to the query's result, /count or /value).
type GoalMetric struct {
	Query   json.RawMessage
	Pointer string
	Target  *GoalTarget
}

// GoalHunt is a standing search: its criteria JSON (parsed without trust by
// findings.ParseCriteria) at revision Rev.
type GoalHunt struct {
	CriteriaJSON json.RawMessage
	Rev          uint32
}

func (GoalUnmeasured) goalKind() {}
func (GoalMetric) goalKind()     {}
func (GoalHunt) goalKind()       {}

// HypDropReason is why a hypothesis was dropped.
type HypDropReason string

const (
	DropFailed       HypDropReason = "failed"
	DropFutile       HypDropReason = "futile"
	DropExpired      HypDropReason = "expired"
	DropFaded        HypDropReason = "faded"
	DropSeriesReset  HypDropReason = "series_reset"
	DropSchemaGone   HypDropReason = "schema_gone"
	DropSourceGone   HypDropReason = "source_gone"
	DropUnreadable   HypDropReason = "unreadable"
	DropGoalArchived HypDropReason = "goal_archived"
	DropCrowdedOut   HypDropReason = "crowded_out"
	DropRejected     HypDropReason = "rejected"
)

// HypDropReasons are every reason, in column order.
var HypDropReasons = []HypDropReason{
	DropFailed, DropFutile, DropExpired, DropFaded, DropSeriesReset, DropSchemaGone, DropSourceGone,
	DropUnreadable, DropGoalArchived, DropCrowdedOut, DropRejected,
}

// HypState is where a hypothesis stands.
type HypState interface {
	Name() string
	hypState()
}

type (
	// HypWatching is being tested out of sample.
	HypWatching struct{}
	// HypEmerging was promoted to the finding with fingerprint Finding at At.
	HypEmerging struct {
		Finding string
		At      time.Time
	}
	// HypDropped was dropped at At.
	HypDropped struct {
		Reason HypDropReason
		At     time.Time
	}
	// HypDismissed: its finding was dismissed at magnitude MagnitudeAt.
	HypDismissed struct {
		At          time.Time
		MagnitudeAt float64
	}
)

func (HypWatching) Name() string  { return "watching" }
func (HypEmerging) Name() string  { return "emerging" }
func (HypDropped) Name() string   { return "dropped" }
func (HypDismissed) Name() string { return "dismissed" }

func (HypWatching) hypState()  {}
func (HypEmerging) hypState()  {}
func (HypDropped) hypState()   {}
func (HypDismissed) hypState() {}

// HypLevel is what a series stood at before a shift: its median over N points.
type HypLevel struct {
	Median float64 `json:"median"`
	N      uint16  `json:"n"`
}

// HypTest is what a hypothesis predicts, as test_json stores it; Kind is
// the test_kind column.
type HypTest interface {
	Kind() string
	hypTest()
}

type (
	// SeriesTrend predicts the series keeps moving in Dir.
	SeriesTrend struct {
		Series string     `json:"series"`
		Dir    FindingDir `json:"dir"`
	}
	// SeriesShift predicts the series sits Dir of Before; with Buckets its
	// out-of-sample points are newly completed buckets.
	SeriesShift struct {
		Series  string     `json:"series"`
		Dir     FindingDir `json:"dir"`
		Before  HypLevel   `json:"before"`
		Buckets bool       `json:"buckets"`
	}
	// WatchTest is an agent's hypothesis: Spec is findings.WatchSpec's JSON (reads, the
	// dated prop, claims, template and slots), parsed by findings.ParseWatch.
	WatchTest struct {
		Spec json.RawMessage `json:"spec"`
	}
)

func (SeriesTrend) Kind() string { return "series_trend" }
func (SeriesShift) Kind() string { return "series_shift" }
func (WatchTest) Kind() string   { return "watch" }

func (SeriesTrend) hypTest() {}
func (SeriesShift) hypTest() {}
func (WatchTest) hypTest()   {}

// HypTestJSON is a test's test_json.
func HypTestJSON(t HypTest) (json.RawMessage, error) { return json.Marshal(t) }

// ParseHypTest reads test_json back by its test_kind.
func ParseHypTest(kind string, data json.RawMessage) (HypTest, error) {
	var out HypTest
	switch kind {
	case "series_trend":
		var t SeriesTrend
		if err := json.Unmarshal(data, &t); err != nil {
			return nil, fmt.Errorf("series_trend test: %w", err)
		}
		out = t
	case "series_shift":
		var t SeriesShift
		if err := json.Unmarshal(data, &t); err != nil {
			return nil, fmt.Errorf("series_shift test: %w", err)
		}
		out = t
	case "watch":
		var t WatchTest
		if err := json.Unmarshal(data, &t); err != nil {
			return nil, fmt.Errorf("watch test: %w", err)
		}
		out = t
	default:
		return nil, fmt.Errorf("unknown test kind %q", kind)
	}
	return out, nil
}
