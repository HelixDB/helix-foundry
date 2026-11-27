package findings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// MaxActiveGoals is how many goals an ontology may have active.
const MaxActiveGoals = 10

// MaxHuntsPerWorkspace is how many hunts a workspace may run.
const MaxHuntsPerWorkspace = 3

// GoalStatus is whether a goal is in play.
type GoalStatus string

const (
	GoalActive   GoalStatus = "active"
	GoalArchived GoalStatus = "archived"
)

// Goal is what an ontology's people want to understand or find. Prefilled,
// never auto-created.
type Goal struct {
	ID         GoalID
	OntologyID string
	// Text is at most 1,000 characters and reaches models only as quoted data.
	Text   string
	Kind   GoalKind
	Status GoalStatus
}

// MaxGoalText is the most characters a goal's text holds.
const MaxGoalText = 1000

// GoalKind is what a goal measures. Closed: Unmeasured, Metric, Hunt.
type GoalKind interface{ goalKind() }

type (
	// Unmeasured is a goal with its text only.
	Unmeasured struct{}
	// Metric is one typed query returning a count or an ungrouped aggregate, read at
	// Pointer (relative to the query's result: /count or /value).
	Metric struct {
		Query   json.RawMessage
		Pointer string
		Target  *GoalTarget
	}
	// Hunt is a standing search for subjects its criteria describe.
	Hunt struct {
		Criteria Criteria
		Rev      uint32
		Variants []Variant
	}
)

func (Unmeasured) goalKind() {}
func (Metric) goalKind()     {}
func (Hunt) goalKind()       {}

// GoalDirection is where a metric's number should go.
type GoalDirection = model.GoalDirection

// GoalTarget is where a metric should be, and by when (By nil: no date).
type GoalTarget struct {
	Value     decimal.Decimal
	Direction GoalDirection
	By        *Day
}

// ParseGoal reads a goal from what the store keeps, parsing criteria without
// trust.
func ParseGoal(id GoalID, ontologyID, text string, kind model.FindingGoalKind, status GoalStatus) (Goal, error) {
	g := Goal{ID: id, OntologyID: ontologyID, Text: text, Status: status}
	if len([]rune(text)) > MaxGoalText {
		return Goal{}, fmt.Errorf("goal text is over %d characters", MaxGoalText)
	}
	switch status {
	case GoalActive, GoalArchived:
	default:
		return Goal{}, fmt.Errorf("goal status %q", status)
	}
	switch k := kind.(type) {
	case model.GoalUnmeasured:
		g.Kind = Unmeasured{}
	case model.GoalMetric:
		m, err := ParseMetric(k)
		if err != nil {
			return Goal{}, err
		}
		g.Kind = m
	case model.GoalHunt:
		c, err := ParseCriteria(k.CriteriaJSON)
		if err != nil {
			return Goal{}, fmt.Errorf("goal %s: %w", id, err)
		}
		g.Kind = Hunt{Criteria: c, Rev: k.Rev}
	default:
		return Goal{}, fmt.Errorf("goal kind %T", kind)
	}
	return g, nil
}

// ParseMetric checks a stored metric: an object query, a pointer that names a
// count or a value, a target whose value is a decimal.
func ParseMetric(k model.GoalMetric) (Metric, error) {
	var q map[string]json.RawMessage
	if err := json.Unmarshal(k.Query, &q); err != nil || len(q) == 0 {
		return Metric{}, errors.New("a metric's query is a typed query object")
	}
	if k.Pointer != "/count" && k.Pointer != "/value" {
		return Metric{}, fmt.Errorf("a metric reads /count or /value, not %q", k.Pointer)
	}
	m := Metric{Query: bytes.Clone(k.Query), Pointer: k.Pointer}
	if k.Target != nil {
		v, err := decimal.NewFromString(k.Target.Value)
		if err != nil {
			return Metric{}, fmt.Errorf("target value %q: %w", k.Target.Value, err)
		}
		switch k.Target.Direction {
		case model.GoalIncrease, model.GoalDecrease, model.GoalHold:
		default:
			return Metric{}, fmt.Errorf("target direction %q", k.Target.Direction)
		}
		t := GoalTarget{Value: v, Direction: k.Target.Direction}
		if k.Target.By != nil {
			by := DayOf(*k.Target.By)
			t.By = &by
		}
		m.Target = &t
	}
	return m, nil
}

// goalKey is a metric goal's measure key; the id is a ULID, so it holds no `|`.
func goalKey(id GoalID) string { return "goal|" + string(id) }

// Planned is the measure of a metric goal: its own query, read like any other
// (a goal's query reads today, so it is time-dependent).
func (g Goal) Planned() (Planned, bool) {
	m, ok := g.Kind.(Metric)
	if !ok || g.Status != GoalActive {
		return Planned{}, false
	}
	key := goalKey(g.ID)
	return Planned{Key: key, Identity: key, Family: model.FamilyGoalProgress, Query: m.Query, Terminal: TerminalStore, TimeDep: true}, true
}

// Value reads a metric's number from its answer.
func (m Metric) Value(a Answered) (decimal.Decimal, error) {
	v, err := valueAt(a.Answer, ResultPointer(m.Pointer))
	if err != nil {
		return decimal.Zero, fmt.Errorf("metric: %w", err)
	}
	n, ok := v.(Num)
	if !ok {
		return decimal.Zero, errors.New("metric: the pointer holds a date, not a number")
	}
	return n.D, nil
}

// Touches reports whether a measure's types include one of the goal's metric
// query's start types (for relevance: evidence touching an active goal's types).
func (g Goal) touches(types ...string) bool {
	m, ok := g.Kind.(Metric)
	if !ok || g.Status != GoalActive {
		return false
	}
	var q struct {
		Start struct {
			Type string `json:"type"`
		} `json:"start"`
	}
	if json.Unmarshal(m.Query, &q) != nil {
		return false
	}
	for _, t := range types {
		if t == q.Start.Type {
			return true
		}
	}
	return false
}
