package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// A hunt's criteria are written by a person with the builder, or drafted by a
// model from their words; either way they are the same closed, bounded JSON
// (findings.ParseCriteria), checked against the ontology (Criteria.Check) and
// read once per criterion before they are saved, so a person sees what they
// would find before they confirm. A draft's model writes criteria only: it
// publishes nothing, and what it writes is checked as a person's is.

const (
	// draftCalls is the most model calls one draft makes: one, and one more
	// for an answer that doesn't read or fails the check, or else for the
	// lookup of the spellings of a category (plan §3, §12: at most 2).
	draftCalls = 2
	// draftRetryWait is the wait before the second call.
	draftRetryWait = time.Second
	// draftDeadline bounds a draft, the reads and the model's calls included,
	// under the site's upstream timeout (60 s).
	draftDeadline = 55 * time.Second
	// draftCapMicros is what one draft may cost: $0.10.
	draftCapMicros = 100_000
	// draftCharsPerToken estimates a prompt's tokens from its bytes, on the
	// generous side, for a call's worst case against the cap.
	draftCharsPerToken = 3
	// finishDraftTimeout bounds recording a draft's spend once it ended,
	// however its caller's context ended.
	finishDraftTimeout = 5 * time.Second
)

// huntCount is one criterion's dry run: the rows its queries count, whether a
// rule they depend on reads a property that is mostly empty, and up to five
// named samples. A criterion with a query the interactive read ran out of budget
// on is unread: its count and samples hold only the queries that answered.
type huntCount struct {
	name     string
	count    int64
	unfilled bool
	unread   bool
	// ranks are the numbers of the rank column in the rows read, when the hunt ranks by this criterion
	ranks   []float64
	samples []huntSample
}

// criterionQueries are the typed queries of each of criteria's criteria, by
// name, in the order of its words: match, then per alternative its anchor, its
// absences and its success.
func criterionQueries(c findings.Criteria) []struct {
	name    string
	queries []json.RawMessage
} {
	type named = struct {
		name    string
		queries []json.RawMessage
	}
	var out []named
	add := func(cr findings.Criterion) { out = append(out, named{cr.Name, cr.Any}) }
	for _, m := range c.Match {
		add(m)
	}
	for _, a := range c.Alts {
		switch an := a.Anchor.(type) {
		case findings.Decided:
			add(an.Criterion)
		case findings.Known:
			add(an.Criterion)
		}
		for _, ab := range a.Absent {
			add(ab)
		}
		if a.Success != nil {
			add(a.Success.Criterion)
		}
	}
	return out
}

// checkedHunt reads a hunt's criteria as a person or a model wrote them and
// refuses what doesn't fit: the JSON must be closed and in bounds
// (INVALID_ARGUMENT in the words of ParseCriteria), fit the ontology's version
// (Check, in its words), and every criterion must read (dry run). It returns
// the criteria, what Check warns of, and each criterion's count and samples.
// A rank's scale is the dry run's median, whatever the criteria said (withRankScale), so what a person confirms, a
// hunt a person wrote and a draft alike, holds the scale of the rows the dry run just read.
func (s *Service) checkedHunt(ctx context.Context, o *foundrymodel.FoundryOntology, raw string) (findings.Criteria, []string, []huntCount, error) {
	if raw == "" || len(raw) > maxGoalCriteriaBytes {
		return findings.Criteria{}, nil, nil, status.Errorf(codes.InvalidArgument, "criteria_json is 1 to %d bytes", maxGoalCriteriaBytes)
	}
	c, err := findings.ParseCriteria([]byte(raw))
	if err != nil {
		return c, nil, nil, status.Errorf(codes.InvalidArgument, "the criteria don't read: %v", err)
	}
	load, err := s.currentLoad(ctx, o)
	if err != nil {
		return c, nil, nil, err
	}
	schema, err := s.huntSchema(ctx, o, load)
	if err != nil {
		return c, nil, nil, err
	}
	warnings, err := c.Check(schema)
	if err != nil {
		return c, nil, nil, status.Errorf(codes.InvalidArgument, "the criteria don't fit the ontology: %v", err)
	}
	counts, err := s.dryRun(ctx, o, load, c)
	if err != nil {
		return c, nil, nil, err
	}
	c, rankWarnings := withRankScale(c, counts)
	out := make([]string, len(warnings), len(warnings)+len(rankWarnings))
	for i, w := range warnings {
		out[i] = w.Message
	}
	return c, append(out, rankWarnings...), counts, nil
}

// dryRun reads each query of each criterion once, as the caller on the
// interactive lane (metered, since a person asked): per criterion the rows its
// queries count, whether any answer was unfilled and up to five named rows.
// Each criterion is a read call of its own: a call's wall budget is for the
// whole call, so a hunt's criteria read together would spend one budget on all
// of them and the last would answer budget however cheap it is. A query that
// still ends the budget is not an error: its criterion's count is unknown
// (unread), which the hunt's own pass reads on the background lane. Any other
// failure refuses the dry run.
func (s *Service) dryRun(ctx context.Context, o *foundrymodel.FoundryOntology, load *foundrymodel.FoundryLoad, c findings.Criteria) ([]huntCount, error) {
	var out []huntCount
	for _, cr := range criterionQueries(c) {
		items := make([]json.RawMessage, len(cr.queries))
		for i, q := range cr.queries {
			items[i] = queryRead(q)
		}
		outcomes, err := s.readItems(ctx, o, load, items)
		if err != nil {
			return nil, err
		}
		hc := huntCount{name: cr.name}
		for _, outcome := range outcomes {
			switch a := outcome.(type) {
			case findings.Answered:
				rows, total, err := a.Rows()
				if err != nil {
					return nil, status.Errorf(codes.InvalidArgument, "criterion %q doesn't return rows: %v", cr.name, err)
				}
				hc.count += int64(max(total, uint64(len(rows))))
				hc.unfilled = hc.unfilled || a.Unfilled
				hc.ranks = append(hc.ranks, rankValues(c, cr.name, rows)...)
				for _, row := range rows {
					if len(hc.samples) < findings.MaxVariantSamples && len(row) > 0 {
						hc.samples = append(hc.samples, sampleOf(row[0]))
					}
				}
			case findings.Failed:
				if a.Code != "budget" {
					return nil, status.Errorf(codes.FailedPrecondition, "criterion %q can't be read now: the engine answered %q", cr.name, a.Code)
				}
				hc.unread = true
			}
		}
		out = append(out, hc)
	}
	return out, nil
}

// sampleOf is the entity a row's first cell names.
func sampleOf(cell json.RawMessage) huntSample {
	var e huntSample
	if json.Unmarshal(cell, &e) != nil {
		return huntSample{}
	}
	return e
}

func countsProtoOf(counts []huntCount) []*foundryv1.FoundryHuntCriterionCount {
	out := make([]*foundryv1.FoundryHuntCriterionCount, len(counts))
	for i, c := range counts {
		out[i] = &foundryv1.FoundryHuntCriterionCount{Name: c.name, Count: c.count, Unfilled: c.unfilled, Unread: c.unread}
		for _, sm := range c.samples {
			out[i].Samples = append(out[i].Samples, &foundryv1.FoundryHuntSample{Type: sm.Type, Id: sm.ID, Name: sm.Name})
		}
	}
	return out
}

// DryRunFoundryHunt checks criteria a person wrote with the builder against
// the ontology and reads each criterion once: its words, per criterion a count,
// whether it was unfilled and named samples, and what Check warns of. An owner's
// or admin's; the reads are metered (they run on the interactive lane).
func (s *Service) DryRunFoundryHunt(ctx context.Context, req *foundryv1.DryRunFoundryHuntRequest) (*foundryv1.DryRunFoundryHuntResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	if _, err := s.findingsManager(ctx, o.WorkspaceID); err != nil {
		return nil, err
	}
	c, warnings, counts, err := s.checkedHunt(ctx, o, req.GetCriteriaJson())
	if err != nil {
		return nil, err
	}
	return &foundryv1.DryRunFoundryHuntResponse{Words: wordsProto(c), Counts: countsProtoOf(counts), Warnings: warnings}, nil
}

// DraftFoundryHunt has the workspace's model write a hunt's criteria from a
// person's words, then checks and reads them as a person's are, at once. An
// owner's or admin's, checked in this order: the caller; the text; findings
// and their model (the switches, a provider, a plan, a server that takes
// calls enough: FAILED_PRECONDITION, a reason each); the ontology's load; the
// caller's hour and the workspace's day (RESOURCE_EXHAUSTED); the findings
// month (FAILED_PRECONDITION, FOUNDRY_FINDINGS_BUDGET); then the model's
// calls, whose spend is settled whatever came of them. The text reaches the
// model as quoted data, in a fixed frame, and its answer is a closed tool call
// that ParseCriteria and Check read: a model told what it likes by text it
// was given can write criteria a person then reads and confirms, nothing else.
func (s *Service) DraftFoundryHunt(ctx context.Context, req *foundryv1.DraftFoundryHuntRequest) (*foundryv1.DraftFoundryHuntResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, draftDeadline)
	defer cancel()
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
	set, on, err := s.findingsOn(ctx, o.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, foundryPrecondition(o.WorkspaceID, "FOUNDRY_FINDINGS_OFF", "findings are switched off for this workspace")
	}
	resolved, err := s.findingsAI(ctx, set)
	if err != nil {
		return nil, err
	}
	models := s.deps.ResearchModels
	if models == nil {
		models = llm.NewFor
	}
	binding, err := models(resolved, s.deps.AI.Catalog, ai.RoleExtract)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "open the workspace's model: %v", err)
	}
	load, err := s.currentLoad(ctx, o)
	if err != nil {
		return nil, err
	}
	schema, plan, err := s.huntPlan(ctx, o, load)
	if err != nil {
		return nil, err
	}
	version, err := s.loadOntologyVersion(ctx, o.ID, load.VersionID)
	if err != nil {
		return nil, err
	}
	var def ontologyagent.Definition
	if err := json.Unmarshal(version.Definition, &def); err != nil {
		return nil, status.Errorf(codes.Internal, "the load's version %s does not read", version.ID)
	}
	notes, err := draftNotesOf(def.OntologyTOML, def.MappingsTOML)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "the load's version %s does not read: %v", version.ID, err)
	}
	values := s.topValues(ctx, o, load, schema, plan)
	ask := draftPrompt(text, schema, notes, values)
	maxOut, fits := draftOutput(binding.Pricer, ask)
	worst := draftWorst(binding.Pricer, draftTokens(ask), maxOut) + draftCloseMicros
	if !fits {
		return nil, foundryPrecondition(o.WorkspaceID, "FOUNDRY_FINDINGS_DRAFT_TOO_LARGE",
			"this ontology is too large for the model to draft from: write the hunt with the builder")
	}
	if err := s.deps.DB.ReserveFoundryFindingCall(ctx, foundrymodel.FoundryFindingsCall{
		Kind: foundrymodel.FoundryFindingsCallDraft, WorkspaceID: o.WorkspaceID, OntologyID: o.ID, UserID: userID}); err != nil {
		if l := limited(err); l != nil {
			return nil, l
		}
		return nil, status.Errorf(codes.Internal, "count the draft: %v", err)
	}
	month := time.Now().UTC()
	switch stop, err := s.deps.DB.ReserveFoundryFindingSpend(ctx, foundrymodel.FoundryFindingsSpendRequest{
		WorkspaceID: o.WorkspaceID, OntologyID: o.ID, Component: foundrymodel.FoundryFindingsDraft, Month: month,
		Micros: worst, Cap: s.deps.Cfg.Foundry.Findings.Agent.MonthlyMicros()}); {
	case err != nil:
		return nil, status.Errorf(codes.Internal, "reserve the draft's spend: %v", err)
	case stop != foundrymodel.FoundryFindingsSpendFits:
		return nil, foundryPrecondition(o.WorkspaceID, "FOUNDRY_FINDINGS_BUDGET", budgetWords(stop))
	}
	draft, cost, failure, _ := draftCriteria(ctx, binding, ask, maxOut, draftRetryWait)
	settle, cancelSettle := context.WithTimeout(context.WithoutCancel(ctx), finishDraftTimeout)
	defer cancelSettle()
	if err := s.deps.DB.SettleFoundryFindingSpend(settle, o.WorkspaceID, o.ID, month, foundrymodel.FoundryFindingsDraft, worst, min(cost, worst)); err != nil {
		log.From(ctx).Error("settle a hunt draft's spend: the budget keeps its reservation", "err", err, "usd_micros", cost)
	}
	if failure != "" {
		return nil, researchFailed(o.WorkspaceID, resolved, "Foundry couldn’t draft a hunt", failure)
	}
	if draft.cannot != foundryv1.FoundryHuntCannot_FOUNDRY_HUNT_CANNOT_UNSPECIFIED {
		return &foundryv1.DraftFoundryHuntResponse{Result: &foundryv1.DraftFoundryHuntResponse_Cannot{Cannot: draft.cannot}}, nil
	}
	counts, err := s.dryRun(ctx, o, load, draft.criteria)
	if err != nil {
		return nil, err
	}
	criteria, rankWarnings := withRankScale(draft.criteria, counts)
	draft.warnings = append(draft.warnings, rankWarnings...)
	raw, err := criteria.JSON()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encode criteria: %v", err)
	}
	return &foundryv1.DraftFoundryHuntResponse{Result: &foundryv1.DraftFoundryHuntResponse_Draft{Draft: &foundryv1.FoundryHuntDraft{
		CriteriaJson: string(raw), Words: wordsProto(criteria), Counts: countsProtoOf(counts), Warnings: append(draft.warnings, emptyWarnings(draft.criteria, counts)...), UsdMicros: cost,
	}}}, nil
}

// budgetWords says what kept a findings call from reserving its spend.
func budgetWords(stop foundrymodel.FoundryFindingsSpendStop) string {
	switch stop {
	case foundrymodel.FoundryFindingsSpendHuntShare:
		return "this month's share of the findings budget for hunts is spent: write the criteria with the builder, or try again next month"
	case foundrymodel.FoundryFindingsSpendHuntsDue:
		return "what is left of this month's findings budget is held for the hunts' weekly runs: write the criteria with the builder, or try again next month"
	}
	return "this workspace has used this month's findings budget: write the criteria with the builder, or try again next month"
}

// draftResult is what a draft's model said: criteria, checked and read, or why it can't.
type draftResult struct {
	criteria findings.Criteria
	warnings []string
	cannot   foundryv1.FoundryHuntCannot
}

// readDraft reads a draft's one tool call: the hunt's fields, or alone
// {"cannot": "no_subject_type" | "no_decision_data" | "no_success_data"}, and
// nothing else. The hunt is compiled to criteria (draftAnswer.criteriaJSON), which
// are parsed (closed, bounded) and checked against the version as a person's are,
// and their text conditions against the values the data holds.
func readDraft(w draftWorld, raw json.RawMessage) (draftResult, error) {
	h, err := decodeDraft(raw)
	if err != nil {
		return draftResult{}, err
	}
	if h.written() == (h.Cannot != "") {
		return draftResult{}, errors.New("the answer is exactly one of a hunt (subject, match and alternatives) and cannot")
	}
	if h.Cannot != "" {
		cannot := enumOf[foundryv1.FoundryHuntCannot](foundryv1.FoundryHuntCannot_value, "FOUNDRY_HUNT_CANNOT_", h.Cannot)
		if cannot == foundryv1.FoundryHuntCannot_FOUNDRY_HUNT_CANNOT_UNSPECIFIED {
			return draftResult{}, fmt.Errorf("cannot is no_subject_type, no_decision_data or no_success_data, not %q", h.Cannot)
		}
		return draftResult{cannot: cannot}, nil
	}
	if err := h.derive(w); err != nil {
		return draftResult{}, fmt.Errorf("the hunt doesn't say what the goal says: %w", err)
	}
	compiled, err := h.criteriaJSON(w.schema)
	if err != nil {
		return draftResult{}, fmt.Errorf("the hunt doesn't compile: %w", err)
	}
	c, err := findings.ParseCriteria(compiled)
	if err != nil {
		return draftResult{}, fmt.Errorf("the criteria don't read: %w", err)
	}
	warnings, err := c.Check(w.schema)
	if err != nil {
		return draftResult{}, fmt.Errorf("the criteria don't fit the ontology: %w", err)
	}
	if err := groundCriteria(c, w.schema, w.values); err != nil {
		return draftResult{}, fmt.Errorf("the criteria use a value the data doesn't hold: %w", err)
	}
	if h.Rank != nil {
		h.notes = append(h.notes, fmt.Sprintf("the leads are ordered by the greatest %s of %q", h.Rank.Prop, h.Rank.Criterion))
	}
	out := draftResult{criteria: c, warnings: h.notes}
	for _, w := range warnings {
		out.warnings = append(out.warnings, w.Message)
	}
	return out, nil
}
