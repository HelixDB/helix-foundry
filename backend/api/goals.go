package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shopspring/decimal"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/findings"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// Goals are what an ontology's people want to understand or find: a Metric (a
// number with a target), a Hunt (a standing search whose criteria a code pass
// screens every subject against) or text alone. People make them, owners and
// admins; nothing makes one on its own. A goal's text and a hunt's values are
// untrusted data, stored and returned as they were written and never
// interpreted: they reach a model only quoted.

// Bounds of a goal.
const (
	// maxGoalCriteriaBytes bounds a hunt's criteria JSON as sent.
	maxGoalCriteriaBytes = 256 << 10
	// maxMetricQueryBytes bounds a metric's query.
	maxMetricQueryBytes = 32 << 10
)

// huntLast is what the worker stores of a hunt's last pass (foundry_goals.last_hunt).
type huntLast struct {
	Outcome         string     `json:"outcome"`
	Reached         *uint32    `json:"reached"`
	Of              *uint32    `json:"of"`
	SuccessCoverage *float64   `json:"success_coverage"`
	At              *time.Time `json:"at"`
}

// huntVariant is what the worker stores of a suggested change to a hunt's
// criteria (foundry_goals.variants_json is a list of these): its fingerprint,
// the revision it was proposed on, why, its words, what its dry run found, the
// criteria as confirming it leaves them, and where it stands. Fields the worker
// keeps for its own use are kept as they are when the API rewrites the list.
type huntVariant struct {
	Fingerprint string           `json:"fingerprint"`
	Base        uint32           `json:"base"`
	Why         string           `json:"why"`
	Words       json.RawMessage  `json:"words"`
	New         int64            `json:"new"`
	Samples     []huntSample     `json:"samples"`
	Criteria    json.RawMessage  `json:"criteria"`
	State       huntVariantState `json:"state"`
}

type huntSample struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

type huntVariantState struct {
	Kind string    `json:"k"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at,omitempty"`
	Rev  uint32    `json:"rev,omitempty"`
}

func (v huntVariant) pending() bool { return v.State.Kind == "" || v.State.Kind == "pending" }

// parseVariants reads a goal's variants as stored, each with every field it
// had, so a rewrite loses none.
func parseVariants(raw json.RawMessage) ([]huntVariant, []map[string]json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil, nil
	}
	var all []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, nil, fmt.Errorf("variants: %w", err)
	}
	out := make([]huntVariant, len(all))
	for i, m := range all {
		b, _ := json.Marshal(m)
		if err := json.Unmarshal(b, &out[i]); err != nil {
			return nil, nil, fmt.Errorf("variant %d: %w", i, err)
		}
	}
	return out, all, nil
}

// goalProto is a goal as the viewer is shown it. A partial grantee sees a
// metric only while its query is whole for them, and a hunt's criteria and words
// only while every criterion's query is; counts of the whole load (the last
// pass's numbers, what the notebook watches) go to whole viewers, and variants and
// the next hunt to owners and admins. A viewer whose reads are not whole sees
// the goal's text alone.
type goalView struct {
	viewer viewer
	// whole says, per read key, that a partial grantee's reads are whole.
	whole map[string]bool
	// watching is how many hypotheses the notebook watches, per goal.
	watching map[string]int64
}

func (s *Service) goalProto(g *foundrymodel.FoundryGoal, gv goalView) (*foundryv1.FoundryGoal, bool, error) {
	out := &foundryv1.FoundryGoal{
		Id: g.ID, OntologyId: g.OntologyID, Text: g.Text, Archived: g.Archived, CreatedByUserId: g.CreatedBy,
		CreatedAt: timestamppb.New(g.CreatedAt), UpdatedAt: timestamppb.New(g.UpdatedAt),
	}
	if gv.viewer.whole() {
		n := gv.watching[g.ID]
		out.Watching = &n
	}
	switch k := g.Kind.(type) {
	case foundrymodel.GoalUnmeasured:
	case foundrymodel.GoalMetric:
		if gv.viewer.partial {
			key, err := findings.ReadKey(queryRead(k.Query))
			if err != nil || !gv.whole[key] {
				return nil, false, nil
			}
		}
		m := &foundryv1.FoundryGoalMetric{QueryJson: string(k.Query), Pointer: k.Pointer}
		if t := k.Target; t != nil {
			m.Target = &foundryv1.FoundryGoalTarget{
				Value: t.Value, Direction: enumOf[foundryv1.FoundryGoalDirection](foundryv1.FoundryGoalDirection_value, directionPrefix, string(t.Direction)),
			}
			if t.By != nil {
				by := t.By.UTC().Format(time.DateOnly)
				m.Target.By = &by
			}
		}
		out.Kind = &foundryv1.FoundryGoal_Metric{Metric: m}
	case foundrymodel.GoalHunt:
		hunt, err := s.huntProto(g, k, gv)
		if err != nil {
			return nil, false, err
		}
		out.Kind = &foundryv1.FoundryGoal_Hunt{Hunt: hunt}
	default:
		return nil, false, fmt.Errorf("goal %s's kind %T", g.ID, g.Kind)
	}
	return out, true, nil
}

func (s *Service) huntProto(g *foundrymodel.FoundryGoal, k foundrymodel.GoalHunt, gv goalView) (*foundryv1.FoundryGoalHunt, error) {
	hunt := &foundryv1.FoundryGoalHunt{Rev: k.Rev}
	criteria, err := findings.ParseCriteria(k.CriteriaJSON)
	if err != nil {
		return nil, fmt.Errorf("goal %s's criteria do not read: %w", g.ID, err)
	}
	showCriteria := true
	if gv.viewer.partial {
		reads, err := criteria.SubjectReads("x")
		if err != nil {
			return nil, err
		}
		for _, r := range reads {
			if key, err := findings.ReadKey(r.Read); err != nil || !gv.whole[key] {
				showCriteria = false
			}
		}
	}
	if showCriteria {
		raw := string(k.CriteriaJSON)
		hunt.CriteriaJson = &raw
		hunt.Words = wordsProto(criteria)
	}
	if len(g.LastHunt) > 0 {
		var last huntLast
		if err := json.Unmarshal(g.LastHunt, &last); err != nil {
			return nil, fmt.Errorf("goal %s's last hunt does not read: %w", g.ID, err)
		}
		l := &foundryv1.FoundryHuntLast{Outcome: enumOf[foundryv1.FoundryHuntOutcome](foundryv1.FoundryHuntOutcome_value, outcomePrefix, last.Outcome)}
		if last.At != nil {
			l.At = timestamppb.New(*last.At)
		}
		if gv.viewer.whole() {
			l.Reached, l.Of, l.SuccessCoverage = last.Reached, last.Of, last.SuccessCoverage
		}
		hunt.Last = l
	}
	if gv.viewer.manager {
		if g.HuntDueAt != nil {
			hunt.NextHuntAt = timestamppb.New(*g.HuntDueAt)
		}
		variants, _, err := parseVariants(g.Variants)
		if err != nil {
			return nil, fmt.Errorf("goal %s's %w", g.ID, err)
		}
		for _, v := range variants {
			if !v.pending() {
				continue
			}
			pv := &foundryv1.FoundryHuntVariant{
				Variant: v.Fingerprint, BaseRev: v.Base, NewSubjects: v.New, CriteriaJson: string(v.Criteria),
				Why: enumOf[foundryv1.FoundryHuntVariantWhy](foundryv1.FoundryHuntVariantWhy_value, whyPrefix, v.Why),
			}
			if pv.Words, err = segmentsProto(v.Words); err != nil {
				return nil, fmt.Errorf("goal %s's variant %s's words: %w", g.ID, v.Fingerprint, err)
			}
			for _, sm := range v.Samples {
				pv.Samples = append(pv.Samples, &foundryv1.FoundryHuntSample{Type: sm.Type, Id: sm.ID, Name: sm.Name})
			}
			hunt.Variants = append(hunt.Variants, pv)
		}
	}
	return hunt, nil
}

// wordsProto is each of criteria's criteria in words.
func wordsProto(c findings.Criteria) []*foundryv1.FoundryHuntWords {
	lines := c.Words(findings.PlainNames{})
	out := make([]*foundryv1.FoundryHuntWords, len(lines))
	for i, l := range lines {
		out[i] = &foundryv1.FoundryHuntWords{Name: l.Name, Role: string(l.Role), Segments: segmentsOf(l.Segments)}
	}
	return out
}

// queryRead is a typed query as a Read item.
func queryRead(query json.RawMessage) json.RawMessage {
	raw, _ := json.Marshal(map[string]json.RawMessage{"query": query})
	return raw
}

// ListFoundryGoals are the ontology's goals the caller may see, oldest first:
// a partial grantee sees a metric only if its query would answer them the same,
// and a hunt's criteria only if every query of them would.
func (s *Service) ListFoundryGoals(ctx context.Context, req *foundryv1.ListFoundryGoalsRequest) (*foundryv1.ListFoundryGoalsResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	v, err := s.viewerOf(ctx, o.WorkspaceID)
	if err != nil {
		return nil, err
	}
	goals, err := s.deps.DB.ListFoundryGoals(ctx, o.ID, req.GetArchived())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list goals: %v", err)
	}
	gv := goalView{viewer: v}
	if v.partial {
		if gv.whole, err = s.goalReads(ctx, v, o, goals); err != nil {
			return nil, err
		}
	}
	if v.whole() {
		hyps, err := s.deps.DB.ListFoundryFindingHypotheses(ctx, o.ID, "watching")
		if err != nil {
			return nil, status.Errorf(codes.Internal, "read the notebook: %v", err)
		}
		gv.watching = map[string]int64{}
		for _, h := range hyps {
			if h.GoalID != nil {
				gv.watching[*h.GoalID]++
			}
		}
	}
	out := &foundryv1.ListFoundryGoalsResponse{}
	for _, g := range goals {
		if g.Archived != req.GetArchived() {
			continue
		}
		p, shown, err := s.goalProto(g, gv)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "%v", err)
		}
		if shown {
			out.Goals = append(out.Goals, p)
		}
	}
	return out, nil
}

// goalReads asks `admit` of every read the goals of a partial grantee show: a
// metric's query and each query of a hunt's criteria.
func (s *Service) goalReads(ctx context.Context, v viewer, o *foundrymodel.FoundryOntology, goals []*foundrymodel.FoundryGoal) (map[string]bool, error) {
	reads := map[string]json.RawMessage{}
	for _, g := range goals {
		switch k := g.Kind.(type) {
		case foundrymodel.GoalMetric:
			read := queryRead(k.Query)
			key, err := findings.ReadKey(read)
			if err != nil {
				return nil, status.Errorf(codes.Internal, "goal %s's query does not read: %v", g.ID, err)
			}
			reads[key] = read
		case foundrymodel.GoalHunt:
			criteria, err := findings.ParseCriteria(k.CriteriaJSON)
			if err != nil {
				return nil, status.Errorf(codes.Internal, "goal %s's criteria do not read: %v", g.ID, err)
			}
			subject, err := criteria.SubjectReads("x")
			if err != nil {
				return nil, status.Errorf(codes.Internal, "goal %s's reads: %v", g.ID, err)
			}
			for _, r := range subject {
				key, err := findings.ReadKey(r.Read)
				if err != nil {
					return nil, status.Errorf(codes.Internal, "goal %s's reads: %v", g.ID, err)
				}
				reads[key] = r.Read
			}
		}
	}
	if len(reads) == 0 {
		return nil, nil
	}
	scope, err := s.admitScopeOf(ctx, *v.grantee, o, v.load)
	if err != nil {
		return nil, err
	}
	return s.wholeReads(ctx, scope, reads)
}

// goalText is a goal's text, trimmed: 1 to 1,000 characters.
func goalText(text string) (string, error) {
	text = strings.TrimSpace(text)
	switch n := utf8.RuneCountInString(text); {
	case n == 0:
		return "", status.Error(codes.InvalidArgument, "text is required")
	case n > findings.MaxGoalText:
		return "", status.Errorf(codes.InvalidArgument, "text is longer than %d characters", findings.MaxGoalText)
	}
	return text, nil
}

// metricOf checks a metric as a person wrote it and reads it once, as the
// caller: its query must be a typed query that answers a number at its pointer.
func (s *Service) metricOf(ctx context.Context, o *foundrymodel.FoundryOntology, m *foundryv1.FoundryGoalMetric) (foundrymodel.GoalMetric, error) {
	if len(m.GetQueryJson()) > maxMetricQueryBytes {
		return foundrymodel.GoalMetric{}, status.Errorf(codes.InvalidArgument, "query_json is over %d bytes", maxMetricQueryBytes)
	}
	k := foundrymodel.GoalMetric{Query: json.RawMessage(m.GetQueryJson()), Pointer: m.GetPointer()}
	if t := m.GetTarget(); t != nil {
		dir := foundrymodel.GoalDirection(nameOf(t.GetDirection(), directionPrefix))
		if _, err := decimal.NewFromString(t.GetValue()); err != nil || dir == "" {
			return k, status.Error(codes.InvalidArgument, "a target has a decimal value and a direction")
		}
		k.Target = &foundrymodel.GoalTarget{Value: t.GetValue(), Direction: dir}
		if t.By != nil {
			by, err := time.Parse(time.DateOnly, t.GetBy())
			if err != nil {
				return k, status.Error(codes.InvalidArgument, "a target's by is a date, YYYY-MM-DD")
			}
			k.Target.By = &by
		}
	}
	metric, err := findings.ParseMetric(k)
	if err != nil {
		return k, status.Error(codes.InvalidArgument, err.Error())
	}
	load, err := s.currentLoad(ctx, o)
	if err != nil {
		return k, err
	}
	out, err := s.readItems(ctx, o, load, []json.RawMessage{queryRead(k.Query)})
	if err != nil {
		return k, err
	}
	answer, ok := out[0].(findings.Answered)
	if !ok {
		return k, status.Errorf(codes.InvalidArgument, "the query can't be measured: the engine answered %q", out[0].(findings.Failed).Code)
	}
	if _, err := metric.Value(answer); err != nil {
		return k, status.Errorf(codes.InvalidArgument, "the query answers no number at %s: %v", k.Pointer, err)
	}
	return k, nil
}

// CreateFoundryGoal makes a goal, an owner's or admin's. A metric is read once
// to see it answers a number; a hunt's criteria are checked against the
// ontology and read once per criterion, as the builder's dry run does. At most
// 10 goals are active per ontology and 3 hunts per workspace
// (FAILED_PRECONDITION, FOUNDRY_GOAL_LIMIT).
func (s *Service) CreateFoundryGoal(ctx context.Context, req *foundryv1.CreateFoundryGoalRequest) (*foundryv1.FoundryGoalResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	userID, err := s.findingsManager(ctx, o.WorkspaceID)
	if err != nil {
		return nil, err
	}
	text, err := goalText(req.GetText())
	if err != nil {
		return nil, err
	}
	g := &foundrymodel.FoundryGoal{ID: id.New(), WorkspaceID: o.WorkspaceID, OntologyID: o.ID, Text: text, CreatedBy: userID, Kind: foundrymodel.GoalUnmeasured{}}
	switch k := req.GetKind().(type) {
	case *foundryv1.CreateFoundryGoalRequest_Metric:
		if g.Kind, err = s.metricOf(ctx, o, k.Metric); err != nil {
			return nil, err
		}
	case *foundryv1.CreateFoundryGoalRequest_Hunt:
		criteria, _, _, err := s.checkedHunt(ctx, o, k.Hunt.GetCriteriaJson())
		if err != nil {
			return nil, err
		}
		raw, err := criteria.JSON()
		if err != nil {
			return nil, status.Errorf(codes.Internal, "encode criteria: %v", err)
		}
		g.Kind = foundrymodel.GoalHunt{CriteriaJSON: raw, Rev: 1}
	}
	if err := s.deps.DB.CreateFoundryGoal(ctx, g); err != nil {
		return nil, goalRefusal(o.WorkspaceID, err, "create the goal")
	}
	return s.goalResponse(ctx, o, g.ID)
}

// goalRefusal is the API's answer to a refusal of the store's on a goal.
func goalRefusal(workspaceID string, err error, doing string) error {
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return status.Error(codes.NotFound, "goal not found")
	case errors.Is(err, foundrystore.ErrLimitExceeded):
		return foundryPrecondition(workspaceID, "FOUNDRY_GOAL_LIMIT",
			fmt.Sprintf("an ontology has at most %d active goals and a workspace %d hunts: archive one first", foundrystore.FoundryGoalsActive, foundrystore.FoundryHuntsActive))
	case errors.Is(err, foundrystore.ErrConflict):
		return status.Error(codes.Aborted, "the goal changed since you read it: read it again")
	}
	return status.Errorf(codes.Internal, "%s: %v", doing, err)
}

// goalResponse is the stored goal as an owner or admin sees it.
func (s *Service) goalResponse(ctx context.Context, o *foundrymodel.FoundryOntology, goalID string) (*foundryv1.FoundryGoalResponse, error) {
	g, err := s.deps.DB.GetFoundryGoal(ctx, o.ID, goalID)
	if err != nil {
		return nil, goalRefusal(o.WorkspaceID, err, "get the goal")
	}
	p, _, err := s.goalProto(g, goalView{viewer: viewer{manager: true}})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &foundryv1.FoundryGoalResponse{Goal: p}, nil
}

// UpdateFoundryGoal changes a goal's text or its measure. A goal that has one
// keeps its kind (a metric stays a metric, a hunt a hunt); an unmeasured goal may
// gain either. A hunt's changed criteria take the next revision, are checked and
// read again, and make its pass due; with expected_rev the update is refused
// (ABORTED) if the revision moved since the person read it.
func (s *Service) UpdateFoundryGoal(ctx context.Context, req *foundryv1.UpdateFoundryGoalRequest) (*foundryv1.FoundryGoalResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if _, err := s.findingsManager(ctx, o.WorkspaceID); err != nil {
		return nil, err
	}
	g, err := s.deps.DB.GetFoundryGoal(ctx, o.ID, req.GetGoalId())
	if err != nil || g.Archived {
		return nil, goalRefusal(o.WorkspaceID, foundrystore.ErrNotFound, "get the goal")
	}
	u := foundrymodel.FoundryGoalUpdate{ExpectRev: req.ExpectedRev}
	if req.Text != nil {
		text, err := goalText(req.GetText())
		if err != nil {
			return nil, err
		}
		u.Text = &text
	}
	_, isMetric := g.Kind.(foundrymodel.GoalMetric)
	_, isHunt := g.Kind.(foundrymodel.GoalHunt)
	switch k := req.GetKind().(type) {
	case *foundryv1.UpdateFoundryGoalRequest_Metric:
		if isHunt {
			return nil, foundryPrecondition(o.WorkspaceID, "FOUNDRY_GOAL_KIND", "a hunt can't become a metric: archive it and make a goal")
		}
		if u.Kind, err = s.metricOf(ctx, o, k.Metric); err != nil {
			return nil, err
		}
	case *foundryv1.UpdateFoundryGoalRequest_Hunt:
		if isMetric {
			return nil, foundryPrecondition(o.WorkspaceID, "FOUNDRY_GOAL_KIND", "a metric can't become a hunt: archive it and make a goal")
		}
		criteria, _, _, err := s.checkedHunt(ctx, o, k.Hunt.GetCriteriaJson())
		if err != nil {
			return nil, err
		}
		raw, err := criteria.JSON()
		if err != nil {
			return nil, status.Errorf(codes.Internal, "encode criteria: %v", err)
		}
		u.Kind = foundrymodel.GoalHunt{CriteriaJSON: raw}
	}
	if u.Text == nil && u.Kind == nil {
		return nil, status.Error(codes.InvalidArgument, "nothing to change: give a text or a measure")
	}
	if _, err := s.deps.DB.UpdateFoundryGoal(ctx, o.WorkspaceID, o.ID, g.ID, u); err != nil {
		return nil, goalRefusal(o.WorkspaceID, err, "update the goal")
	}
	return s.goalResponse(ctx, o, g.ID)
}

// ArchiveFoundryGoal archives a goal: its open findings go stale, a hunt's
// dismissed leads and variants are deleted and its hypotheses dropped.
func (s *Service) ArchiveFoundryGoal(ctx context.Context, req *foundryv1.ArchiveFoundryGoalRequest) (*foundryv1.FoundryGoalResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if _, err := s.findingsManager(ctx, o.WorkspaceID); err != nil {
		return nil, err
	}
	if err := s.deps.DB.ArchiveFoundryGoal(ctx, o.WorkspaceID, o.ID, req.GetGoalId()); err != nil {
		return nil, goalRefusal(o.WorkspaceID, err, "archive the goal")
	}
	return s.goalResponse(ctx, o, req.GetGoalId())
}

// ConfirmFoundryHuntVariant makes a suggested change the hunt's criteria: the
// owner's or admin's, of a pending variant proposed on the revision the hunt
// has and the person saw (ABORTED when either moved). The criteria it leaves
// are checked and read again as any edit's are; the revision rises, the hunt's
// pass is due, and the other suggestions, proposed on the old revision, go.
func (s *Service) ConfirmFoundryHuntVariant(ctx context.Context, req *foundryv1.ConfirmFoundryHuntVariantRequest) (*foundryv1.FoundryGoalResponse, error) {
	o, g, variants, all, err := s.variantsOf(ctx, req.GetWorkspaceId(), req.GetOntologyId(), req.GetGoalId())
	if err != nil {
		return nil, err
	}
	hunt := g.Kind.(foundrymodel.GoalHunt)
	i := slices.IndexFunc(variants, func(v huntVariant) bool { return v.Fingerprint == req.GetVariant() })
	switch {
	case i < 0:
		return nil, status.Error(codes.NotFound, "variant not found")
	case !variants[i].pending():
		return nil, foundryPrecondition(o.WorkspaceID, "FOUNDRY_VARIANT_DECIDED", "the variant was decided already")
	case req.GetRev() != hunt.Rev || variants[i].Base != hunt.Rev:
		return nil, status.Error(codes.Aborted, "the hunt's criteria changed since this was suggested: read the goal again")
	}
	criteria, _, _, err := s.checkedHunt(ctx, o, string(variants[i].Criteria))
	if err != nil {
		return nil, err
	}
	raw, err := criteria.JSON()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encode criteria: %v", err)
	}
	// What the hunter remembers of what was dismissed stays; the rest was proposed on the old revision.
	kept := []map[string]json.RawMessage{}
	for j, v := range variants {
		if v.State.Kind == "dismissed" {
			kept = append(kept, all[j])
		}
	}
	rest, err := json.Marshal(kept)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encode variants: %v", err)
	}
	vars := json.RawMessage(rest)
	if _, err := s.deps.DB.UpdateFoundryGoal(ctx, o.WorkspaceID, o.ID, g.ID, foundrymodel.FoundryGoalUpdate{
		Kind: foundrymodel.GoalHunt{CriteriaJSON: raw}, ExpectRev: &hunt.Rev, Variants: &vars}); err != nil {
		return nil, goalRefusal(o.WorkspaceID, err, "confirm the variant")
	}
	return s.goalResponse(ctx, o, g.ID)
}

// DismissFoundryHuntVariant rejects a suggested change: it stays, as dismissed,
// so the hunter doesn't suggest it again.
func (s *Service) DismissFoundryHuntVariant(ctx context.Context, req *foundryv1.DismissFoundryHuntVariantRequest) (*foundryv1.FoundryGoalResponse, error) {
	o, g, variants, all, err := s.variantsOf(ctx, req.GetWorkspaceId(), req.GetOntologyId(), req.GetGoalId())
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(variants, func(v huntVariant) bool { return v.Fingerprint == req.GetVariant() })
	switch {
	case i < 0:
		return nil, status.Error(codes.NotFound, "variant not found")
	case !variants[i].pending():
		return nil, foundryPrecondition(o.WorkspaceID, "FOUNDRY_VARIANT_DECIDED", "the variant was decided already")
	}
	state, err := json.Marshal(huntVariantState{Kind: "dismissed", By: actor(ctx).UserID, At: time.Now().UTC()})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encode variant: %v", err)
	}
	all[i]["state"] = state
	rest, err := json.Marshal(all)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encode variants: %v", err)
	}
	vars := json.RawMessage(rest)
	if _, err := s.deps.DB.UpdateFoundryGoal(ctx, o.WorkspaceID, o.ID, g.ID, foundrymodel.FoundryGoalUpdate{Variants: &vars}); err != nil {
		return nil, goalRefusal(o.WorkspaceID, err, "dismiss the variant")
	}
	return s.goalResponse(ctx, o, g.ID)
}

// variantsOf is the owner's or admin's active hunt and its variants, parsed
// and as stored.
func (s *Service) variantsOf(ctx context.Context, workspaceID, ontologyID, goalID string) (*foundrymodel.FoundryOntology, *foundrymodel.FoundryGoal, []huntVariant, []map[string]json.RawMessage, error) {
	o, err := s.liveFoundryOntology(ctx, workspaceID, ontologyID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if _, err := s.findingsManager(ctx, o.WorkspaceID); err != nil {
		return nil, nil, nil, nil, err
	}
	g, err := s.deps.DB.GetFoundryGoal(ctx, o.ID, goalID)
	if err != nil || g.Archived {
		return nil, nil, nil, nil, goalRefusal(o.WorkspaceID, foundrystore.ErrNotFound, "get the goal")
	}
	if _, ok := g.Kind.(foundrymodel.GoalHunt); !ok {
		return nil, nil, nil, nil, foundryPrecondition(o.WorkspaceID, "FOUNDRY_GOAL_KIND", "only a hunt has suggested changes")
	}
	variants, all, err := parseVariants(g.Variants)
	if err != nil {
		return nil, nil, nil, nil, status.Errorf(codes.Internal, "goal %s's %v", g.ID, err)
	}
	return o, g, variants, all, nil
}
