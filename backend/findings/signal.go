package findings

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// GoalID names a goal.
type GoalID string

// DetectorID names a detector: the family it detects, as the model spells it.
type DetectorID string

// SignalID names what a signal is about: a sorted join of its identities.
type SignalID string

// Strength says whether a signal opens a finding or only keeps one open
// (hysteresis: a lower bar to stay than to start).
type Strength interface{ strength() }

type (
	// Opens clears the opening bar.
	Opens struct{}
	// Keeps clears the lower bar that keeps an open finding.
	Keeps struct{}
)

func (Opens) strength() {}
func (Keeps) strength() {}

// TargetKey says how a target is identified.
type TargetKey string

const (
	// ByEntityKey is a keyed entity's `entity_key`, stable across loads.
	ByEntityKey TargetKey = "entity_key"
	// ByNormName is a document-only entity's `norm_name`, which resolution can rename:
	// it never counts as a new target.
	ByNormName TargetKey = "norm_name"
)

// Target is an entity a finding is about, as an evidence row names it.
type Target struct {
	Type  string
	ID    string
	Key   TargetKey
	Label string
}

// Signal is what a detector found in a measure: an insight, or a change from
// a recorded baseline, with the evidence and claims that prove it. Detectors
// never publish; a Signal becomes a Candidate (Candidate) and goes through
// the gate.
type Signal struct {
	Detector   DetectorID
	Family     model.FindingFamily
	Identities []string
	Kind       model.FindingKind // insight or change
	// Dir is a change's direction.
	Dir model.FindingDir
	// Goal is the hunt goal a miss-pattern insight belongs to.
	Goal     GoalID
	Strength Strength
	Targets  []Target
	Evidence []Evidence
	Claims   []Named[Claim]
	Text     Rendered
	// Before and After are a change's two evidence reads: the recorded baseline and the live read.
	Before, After EvidenceID
	Magnitude     float64
	Tab           model.FindingTab
	// TimeDep says a read it rests on depends on today's date.
	TimeDep bool
	// Sources are the sources that fill the types it reads, with the day each last synced.
	Sources    []SourceSync
	Unseasoned bool
	Challenge  model.FindingChallenge
}

// SourceSync is a source filling a type, and when it last synced.
type SourceSync struct {
	ID     string
	Synced Day
}

// ID is what the signal is about.
func (s Signal) ID() SignalID {
	ids := slices.Clone(s.Identities)
	slices.Sort(ids)
	return SignalID(joinKey(ids...))
}

// Origin says who raised a candidate. Closed: FromDetector, FromAgent, FromCriteria.
type Origin interface {
	Name() model.FindingOrigin
	origin()
}

type (
	// FromDetector is a miner of detect.go.
	FromDetector struct{ ID DetectorID }
	// FromAgent is a swarm lens' proposal.
	FromAgent struct {
		Lens          string
		PromptVersion string
	}
	// FromCriteria is a hunt's criteria pass (code, no AI).
	FromCriteria struct {
		GoalID GoalID
		Rev    uint32
	}
)

func (FromDetector) Name() model.FindingOrigin { return model.OriginDetector }
func (FromAgent) Name() model.FindingOrigin    { return model.OriginAgent }
func (FromCriteria) Name() model.FindingOrigin { return model.OriginSeeded }
func (FromDetector) origin()                   {}
func (FromAgent) origin()                      {}
func (FromCriteria) origin()                   {}

// Body is what a candidate says, by kind. Closed: Insight, Change, Decision,
// Lead, Emerging.
type Body interface {
	Kind() model.FindingKind
	body()
}

type (
	// Insight says what is true.
	Insight struct{ Claims []ClaimID }
	// Change says what moved: its Before (a recorded baseline) and After (a live
	// read), the direction, and the claims about both.
	Change struct {
		Before, After EvidenceID
		Dir           model.FindingDir
		Claims        []ClaimID
	}
	// Decision says what to do: an Action among Options, resting on claims, with flips
	// that say what would change it.
	Decision struct {
		Action   Action
		Options  []Option
		Goal     GoalID
		RestsOn  []ClaimID
		Flips    []Flip
		Tradeoff string
	}
	// Lead is one subject a hunt goal's criteria find; every claim is derived by
	// code from the confirmed criteria.
	Lead struct {
		Goal        GoalID
		Subject     EntityRef
		Identity    string
		CriteriaRev uint32
		Alt         uint8
		Match, Gap  []ClaimID
		// Success is nil when the alternative has none: "Not pursued", never "Missed".
		Success *ClaimID
	}
	// Emerging says a pattern held out of sample: since Since, over Loads loads, moving in
	// Dir (none for a Watch, whose claims are the model's and have no single direction).
	Emerging struct {
		Claims []ClaimID
		Since  Day
		Loads  uint16
		Dir    model.FindingDir
	}
)

func (Insight) Kind() model.FindingKind  { return model.FindingInsight }
func (Change) Kind() model.FindingKind   { return model.FindingChange }
func (Decision) Kind() model.FindingKind { return model.FindingDecision }
func (Lead) Kind() model.FindingKind     { return model.FindingLead }
func (Emerging) Kind() model.FindingKind { return model.FindingEmerging }
func (Insight) body()                    {}
func (Change) body()                     {}
func (Decision) body()                   {}
func (Lead) body()                       {}
func (Emerging) body()                   {}

// ActionKind is what a decision proposes, a closed set.
type ActionKind string

const (
	ActionInvestigate ActionKind = "investigate"
	ActionContact     ActionKind = "contact"
	ActionPrioritize  ActionKind = "prioritize"
	ActionFix         ActionKind = "fix"
	ActionStop        ActionKind = "stop"
)

// ActionKinds are every kind.
var ActionKinds = []ActionKind{ActionInvestigate, ActionContact, ActionPrioritize, ActionFix, ActionStop}

// Action is a decision's proposal and who it is about.
type Action struct {
	Kind    ActionKind
	Targets []EntityRef
}

// Option is one of a decision's choices. Label and Cost are the model's
// bounded free text, shown as "Model's judgement, not proven"; exactly one option
// is DoNothing, which code words.
type Option struct {
	ID        string
	Label     string
	Serves    *GoalID
	Cost      string
	DoNothing bool
}

// Flip is what would change a decision. Closed: ThresholdFlip and RemovalFlip.
type Flip interface{ flip() }

type (
	// ThresholdFlip is a margin: Diff(L, R) of a RestsOn Compare, so the decision flips
	// when the margin changes sign.
	ThresholdFlip struct {
		Claim  ClaimID
		Margin Operand
	}
	// RemovalFlip is a premise removal the engine's `impact` read verified: with Change
	// applied, Pred is in `lost` (or the constraint in `resolved`).
	RemovalFlip struct {
		Change Removal
		Impact EvidenceID
		Pred   string
	}
)

func (ThresholdFlip) flip() {}
func (RemovalFlip) flip()   {}

// Removal is a change an impact read applies. Closed: RemoveFact and UnsetProp.
type Removal interface{ removal() }

type (
	// RemoveFact removes one stated fact: link between Subject and Object.
	RemoveFact struct {
		Link            string
		Subject, Object EntityRef
	}
	// UnsetProp unsets one entity's property.
	UnsetProp struct {
		Entity EntityRef
		Prop   string
	}
)

func (RemoveFact) removal() {}
func (UnsetProp) removal()  {}

// Candidate is a claimed finding on its way to the gate.
type Candidate struct {
	Origin  Origin
	Family  model.FindingFamily
	Tab     model.FindingTab
	Signals []SignalID
	Body    Body
	Proof   Proof
	Targets []Target
	// Refute is what the refuter did with it.
	Refute RefuteOutcome
	// Context is every read that shaped it: measures, evidence, an agent's and a
	// refuter's reads, routed signals' reads. `admit` checks all of it for a viewer.
	Context []json.RawMessage
	// Magnitude is how big the thing is, by its family's rule (score.go).
	Magnitude float64
	// Relevance is a lens' raise of relevance: 0 for none, else 0.8 or 1 (never lowers).
	Relevance float64
	// Subject is what an agent candidate without signals rests on (normalized, lossy).
	Subject string
	// Goal is the goal a candidate is about ("" for none) and Dir the direction of a change
	// or an emerging pattern: both go into its fingerprint.
	Goal GoalID
	Dir  model.FindingDir
	// TimeDep says a read depends on today's date.
	TimeDep bool
	// Challenge is how a refuter treated it.
	Challenge model.FindingChallenge
	// Restrict says the candidate rests on a `Watch` hypothesis: every read must be limited to
	// records dated after registration.
	Restrict *Restriction
	// Facts are what a lead's confidence needs that its answers don't show.
	Facts *LeadFacts
	// Unseasoned says a monthly Mann–Kendall ran without seasonal adjustment (confidence ×0.5).
	Unseasoned bool
	// NewPoints is an emerging finding's out-of-sample points (its confidence is points/20).
	NewPoints int
	// Sources are the sources filling the types it reads, with their last sync.
	Sources []SourceSync
}

// Candidate makes the signal a candidate of its detector.
func (s Signal) Candidate() Candidate {
	ids := make([]ClaimID, len(s.Claims))
	for i, c := range s.Claims {
		ids[i] = c.ID
	}
	var body Body = Insight{Claims: ids}
	if s.Kind == model.FindingChange {
		body = Change{Before: s.Before, After: s.After, Dir: s.Dir, Claims: ids}
	}
	idents := slices.Clone(s.Identities)
	slices.Sort(idents)
	sigs := make([]SignalID, len(idents))
	for i, id := range idents {
		sigs[i] = SignalID(id)
	}
	return Candidate{
		Origin: FromDetector{s.Detector}, Family: s.Family, Tab: s.Tab, Signals: sigs, Body: body,
		Proof: Proof{Evidence: s.Evidence, Claims: s.Claims, Text: s.Text},
		Dir:   s.Dir, Goal: s.Goal, Unseasoned: s.Unseasoned, Targets: s.Targets, Magnitude: s.Magnitude, TimeDep: s.TimeDep, Challenge: s.Challenge, Sources: s.Sources,
	}
}

// joinKey joins fields so no two sets encode alike (each after its length).
func joinKey(fields ...string) string {
	var out []byte
	for _, f := range fields {
		out = fmt.Appendf(out, "%d:%s", len(f), f)
	}
	return string(out)
}

// FamilyTab is the tab a family's findings are listed in: Health for the data's own state (breaks, freshness,
// coverage, source gaps), Leads for a hunt, else Decisions.
func FamilyTab(f model.FindingFamily) model.FindingTab {
	switch f {
	case model.FamilyBreaks, model.FamilyFreshness, model.FamilyCoverage, model.FamilySourceGap:
		return model.TabHealth
	case model.FamilyHunt:
		return model.TabLeads
	}
	return model.TabDecisions
}
