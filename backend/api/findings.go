package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/findings"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/sample"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// Findings (decision discovery, package findings): the API reads what the
// foundry-findings-worker published of an ontology's current load, shows each
// viewer the findings they would get the same answer to (findings_access.go),
// and lets owners and admins decide them. It makes no measurement of its own but
// a finding's re-check (:check) and a hunt's dry runs (goals.go), which are the
// caller's reads on the interactive lane.

const (
	// findingsScanPages is how many store pages a list of a partial grantee
	// reads to fill a page with findings they may see.
	findingsScanPages = 6
	// findingPageSize is a page's size when the request names none.
	findingPageSize = 20
)

// ListFoundryFindings is a page of the ontology's findings the caller may see,
// in the store's order (status, then score), with its latest run and whether
// findings run at all. A partial grantee's page is the store's pages filtered by
// `admit` until it is full, so it is short, even empty with a next page token,
// only once findingsScanPages of them hold too little they may see.
func (s *Service) ListFoundryFindings(ctx context.Context, req *foundryv1.ListFoundryFindingsRequest) (*foundryv1.ListFoundryFindingsResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	v, err := s.viewerOf(ctx, o.WorkspaceID)
	if err != nil {
		return nil, err
	}
	filter := foundrymodel.FoundryFindingsFilter{
		OntologyID: o.ID, Kind: foundrymodel.FindingKind(nameOf(req.GetKind(), kindPrefix)), Tab: foundrymodel.FindingTab(nameOf(req.GetTab(), tabPrefix)),
		GoalID: req.GetGoalId(), PageSize: int(req.GetPageSize()), PageToken: req.GetPageToken(),
	}
	if filter.PageSize < 0 {
		return nil, status.Error(codes.InvalidArgument, "page_size is not negative")
	}
	if filter.PageSize == 0 {
		filter.PageSize = findingPageSize
	}
	for _, st := range req.GetStatus() {
		name := nameOf(st, statusPrefix)
		if name == "" {
			return nil, status.Error(codes.InvalidArgument, "status names a status")
		}
		filter.Statuses = append(filter.Statuses, name)
	}
	if subject := req.GetSubject(); subject != "" {
		var ok bool
		if filter.SubjectType, filter.SubjectID, ok = strings.Cut(subject, ":"); !ok || filter.SubjectType == "" || filter.SubjectID == "" {
			return nil, status.Error(codes.InvalidArgument, "subject is type:id")
		}
	}
	var scope *admitScope
	if v.partial {
		if scope, err = s.admitScopeOf(ctx, *v.grantee, o, v.load); err != nil {
			return nil, err
		}
	}
	out := &foundryv1.ListFoundryFindingsResponse{}
	want := filter.PageSize
	for pages := 0; pages < findingsScanPages; pages++ {
		// A partial grantee's page is filled from as many store pages as it takes (up to findingsScanPages),
		// each asked for only what is still missing, so the next token follows the last finding shown.
		filter.PageSize = want - len(out.Findings)
		stored, next, err := s.deps.DB.ListFoundryFindings(ctx, filter)
		switch {
		case errors.Is(err, foundrystore.ErrInvalidPageToken):
			return nil, status.Error(codes.InvalidArgument, "page_token is not one this list returned")
		case err != nil:
			return nil, status.Errorf(codes.Internal, "list findings: %v", err)
		}
		shown := make([]shownFinding, 0, len(stored))
		if scope == nil {
			for _, f := range stored {
				shown = append(shown, shownFinding{f: f})
			}
		} else if shown, err = s.visibleFindings(ctx, scope, o, stored); err != nil {
			return nil, err
		}
		for _, sf := range shown {
			p, err := findingProto(sf.f, sf.view)
			if err != nil {
				return nil, status.Errorf(codes.Internal, "%v", err)
			}
			out.Findings = append(out.Findings, p)
		}
		out.NextPageToken, filter.PageToken = next, next
		if len(out.Findings) >= want || next == "" {
			break
		}
	}
	if run, err := s.deps.DB.GetLatestFoundryFindingRun(ctx, o.ID); err == nil {
		out.LatestRun = runProto(run, v.whole())
	} else if !errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Errorf(codes.Internal, "read the latest run: %v", err)
	}
	if _, out.Enabled, err = s.findingsOn(ctx, o.WorkspaceID); err != nil {
		return nil, err
	}
	s.viewed(ctx, o)
	return out, nil
}

// viewed records that a person looked at the ontology's findings, which keeps
// its runs going; the store counts at most one a while, and a failure to record
// it never fails a read.
func (s *Service) viewed(ctx context.Context, o *foundrymodel.FoundryOntology) {
	if _, ok := access.CallerFrom(ctx).(access.Reader); ok {
		return
	}
	if err := s.deps.DB.ViewFoundryFindings(ctx, o.WorkspaceID, o.ID); err != nil && !errors.Is(err, foundrystore.ErrNotFound) {
		log.From(ctx).Warn("record a look at findings", "ontology", o.ID, "err", err)
	}
}

// GetFoundryFinding is one finding with its proof, NOT_FOUND for one the
// caller may not see. A decision's verified flips whose impact read is not
// whole for a partial grantee are left out, with their evidence.
func (s *Service) GetFoundryFinding(ctx context.Context, req *foundryv1.GetFoundryFindingRequest) (*foundryv1.FoundryFindingResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	sf, _, err := s.findingOf(ctx, o, req.GetFingerprint())
	if err != nil {
		return nil, err
	}
	sf.view.proof = true
	p, err := findingProto(sf.f, sf.view)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	s.viewed(ctx, o)
	return &foundryv1.FoundryFindingResponse{Finding: p}, nil
}

// findingOf reads a finding the caller may see (NOT_FOUND otherwise), and who
// they are.
func (s *Service) findingOf(ctx context.Context, o *foundrymodel.FoundryOntology, fingerprint string) (shownFinding, viewer, error) {
	if fingerprint == "" {
		return shownFinding{}, viewer{}, status.Error(codes.InvalidArgument, "fingerprint is required")
	}
	v, err := s.viewerOf(ctx, o.WorkspaceID)
	if err != nil {
		return shownFinding{}, v, err
	}
	f, err := s.deps.DB.GetFoundryFinding(ctx, o.ID, fingerprint)
	if err != nil {
		return shownFinding{}, v, notFoundOr(err, "finding", "get finding")
	}
	if !v.partial {
		return shownFinding{f: f}, v, nil
	}
	scope, err := s.admitScopeOf(ctx, *v.grantee, o, v.load)
	if err != nil {
		return shownFinding{}, v, err
	}
	shown, err := s.visibleFindings(ctx, scope, o, []*foundrymodel.FoundryFinding{f})
	if err != nil {
		return shownFinding{}, v, err
	}
	if len(shown) == 0 {
		return shownFinding{}, v, status.Error(codes.NotFound, "finding not found")
	}
	return shown[0], v, nil
}

// findingsManager is the owner or admin deciding as themselves.
func (s *Service) findingsManager(ctx context.Context, workspaceID string) (string, error) {
	c, err := s.personCallerOf(ctx, workspaceID)
	switch {
	case err != nil:
		return "", err
	case s.deps.People != nil && !c.manager:
		return "", status.Error(codes.PermissionDenied, "only the workspace's owners and admins decide findings and goals")
	}
	return c.userID, nil
}

// decide applies a person's event to a finding: the owner's or admin's, of a
// finding of the ontology (NOT_FOUND), by the lifecycle findings.Next says
// (FAILED_PRECONDITION for an event the finding's status doesn't take). A lead
// restored is deleted for its pass to find again, so its answer holds no finding.
func (s *Service) decide(ctx context.Context, workspaceID, ontologyID, fingerprint string, event func(*foundrymodel.FoundryFinding) (findings.Event, error)) (*foundryv1.FoundryFindingResponse, error) {
	o, err := s.liveFoundryOntology(ctx, workspaceID, ontologyID)
	if err != nil {
		return nil, err
	}
	userID, err := s.findingsManager(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if fingerprint == "" {
		return nil, status.Error(codes.InvalidArgument, "fingerprint is required")
	}
	f, err := s.deps.DB.GetFoundryFinding(ctx, o.ID, fingerprint)
	if err != nil {
		return nil, notFoundOr(err, "finding", "get finding")
	}
	ev, err := event(f)
	if err != nil {
		return nil, err
	}
	decided, err := s.deps.DB.DecideFoundryFinding(ctx, o.ID, fingerprint, userID, ev)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "finding not found")
	case errors.Is(err, findings.ErrBadTransition):
		return nil, foundryPrecondition(workspaceID, "FOUNDRY_FINDING_TRANSITION", err.Error())
	case errors.Is(err, foundrystore.ErrConflict):
		return nil, status.Error(codes.Aborted, "the finding changed since you read it: read it again")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "decide finding: %v", err)
	case decided == nil:
		return &foundryv1.FoundryFindingResponse{}, nil
	}
	p, err := findingProto(decided, findingView{})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &foundryv1.FoundryFindingResponse{Finding: p}, nil
}

// AcknowledgeFoundryFinding marks a finding seen (a lead: "Following up").
func (s *Service) AcknowledgeFoundryFinding(ctx context.Context, req *foundryv1.AcknowledgeFoundryFindingRequest) (*foundryv1.FoundryFindingResponse, error) {
	return s.decide(ctx, req.GetWorkspaceId(), req.GetOntologyId(), req.GetFingerprint(),
		func(*foundrymodel.FoundryFinding) (findings.Event, error) { return findings.Acknowledge{}, nil })
}

// AcceptFoundryFinding accepts one of a decision's options, on the proof the
// finding has now: its hash is recorded with who and when, and an accept of a
// proof that moved since is refused (ABORTED).
func (s *Service) AcceptFoundryFinding(ctx context.Context, req *foundryv1.AcceptFoundryFindingRequest) (*foundryv1.FoundryFindingResponse, error) {
	return s.decide(ctx, req.GetWorkspaceId(), req.GetOntologyId(), req.GetFingerprint(), func(f *foundrymodel.FoundryFinding) (findings.Event, error) {
		if f.Kind != foundrymodel.FindingDecision {
			return nil, foundryPrecondition(req.GetWorkspaceId(), "FOUNDRY_FINDING_TRANSITION", "only a decision is accepted: acknowledge or dismiss this "+string(f.Kind))
		}
		if req.GetOptionId() == "" {
			return nil, status.Error(codes.InvalidArgument, "option_id is required")
		}
		body, err := findings.ParseBody(f.Body)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "finding's body does not read: %v", err)
		}
		if !slices.ContainsFunc(body.(findings.Decision).Options, func(o findings.Option) bool { return o.ID == req.GetOptionId() }) {
			return nil, status.Errorf(codes.InvalidArgument, "%q is not one of the decision's options", req.GetOptionId())
		}
		full, err := s.deps.DB.GetFoundryFinding(ctx, f.OntologyID, f.Fingerprint)
		if err != nil {
			return nil, notFoundOr(err, "finding", "get finding")
		}
		if full.Proof == nil {
			return nil, foundryPrecondition(req.GetWorkspaceId(), "FOUNDRY_FINDING_TRANSITION", "the finding has no proof to accept")
		}
		return findings.Accept{Option: req.GetOptionId(), ProofHash: full.Proof.Hash}, nil
	})
}

// DismissFoundryFinding dismisses a finding: its proof is deleted, and it
// remembers what reopens it. A lead is dismissed with a reason, which says
// whether a later success reopens it (already_handled), and any other kind
// takes none.
func (s *Service) DismissFoundryFinding(ctx context.Context, req *foundryv1.DismissFoundryFindingRequest) (*foundryv1.FoundryFindingResponse, error) {
	return s.decide(ctx, req.GetWorkspaceId(), req.GetOntologyId(), req.GetFingerprint(), func(f *foundrymodel.FoundryFinding) (findings.Event, error) {
		d := findings.Dismiss{Magnitude: f.Magnitude}
		targets, err := targetsOf(f.Targets)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "finding's targets do not read: %v", err)
		}
		d.Targets = targets
		if f.Kind != foundrymodel.FindingLead {
			return d, nil
		}
		reason := foundrymodel.FindingDismissReason(nameOf(req.GetReason(), dismissPrefix))
		if !slices.Contains(foundrymodel.FindingDismissReasons, reason) {
			return nil, status.Error(codes.InvalidArgument, "a lead is dismissed with a reason: not_a_fit, already_handled or wrong_match")
		}
		d.Reason = &reason
		full, err := s.deps.DB.GetFoundryFinding(ctx, f.OntologyID, f.Fingerprint)
		if err != nil {
			return nil, notFoundOr(err, "finding", "get finding")
		}
		d.SuccessOn = successOn(full)
		return d, nil
	})
}

// successOn is the latest success date a lead's proof shows, nil for none or a
// proof that does not read.
func successOn(f *foundrymodel.FoundryFinding) *findings.Day {
	if f.Proof == nil {
		return nil
	}
	body, err := findings.ParseBody(f.Body)
	lead, ok := body.(findings.Lead)
	if err != nil || !ok || lead.Success == nil {
		return nil
	}
	proof, err := findings.ParseProof(f.Proof.JSON)
	if err != nil {
		return nil
	}
	claim, ok := proof.ClaimByID(*lead.Success)
	cmp, isCompare := claim.(findings.Compare)
	if !ok || !isCompare {
		return nil
	}
	v, err := findings.Resolve(cmp.L, proof.Evidence)
	if err != nil {
		return nil
	}
	if p, ok := v.(findings.Period); ok {
		return &p.End
	}
	return nil
}

// RestoreFoundryFinding reopens a dismissed finding as new. A dismissed lead
// holds no subject, so it is deleted and its hunt's pass finds it again: the
// answer then holds no finding.
func (s *Service) RestoreFoundryFinding(ctx context.Context, req *foundryv1.RestoreFoundryFindingRequest) (*foundryv1.FoundryFindingResponse, error) {
	return s.decide(ctx, req.GetWorkspaceId(), req.GetOntologyId(), req.GetFingerprint(),
		func(*foundrymodel.FoundryFinding) (findings.Event, error) { return findings.Restore{}, nil })
}

// DiscoverFoundryFindings asks for a run now: of the ontology (at most one an
// hour), or with goal_id of that active hunt's criteria pass and hunter (at most
// one a day per goal). The limits and the due time are the store's.
func (s *Service) DiscoverFoundryFindings(ctx context.Context, req *foundryv1.DiscoverFoundryFindingsRequest) (*foundryv1.DiscoverFoundryFindingsResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	userID, err := s.findingsManager(ctx, o.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if _, on, err := s.findingsOn(ctx, o.WorkspaceID); err != nil {
		return nil, err
	} else if !on {
		return nil, foundryPrecondition(o.WorkspaceID, "FOUNDRY_FINDINGS_OFF", "findings are switched off for this workspace")
	}
	if o.CurrentLoadID == nil {
		return nil, status.Error(codes.FailedPrecondition, "load the ontology before it is measured")
	}
	asked, err := s.deps.DB.RequestFoundryFindingsRun(ctx, o.WorkspaceID, o.ID, userID, req.GetGoalId())
	switch {
	case limited(err) != nil:
		return nil, limited(err)
	case errors.Is(err, foundrystore.ErrNotFound) && req.GetGoalId() != "":
		return nil, status.Error(codes.NotFound, "goal not found: only an active hunt can be hunted")
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "ontology not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "ask for a run: %v", err)
	}
	return &foundryv1.DiscoverFoundryFindingsResponse{DueAt: timestamppb.New(asked.Due)}, nil
}

// CheckFoundryFinding re-reads a finding's claims now, on the interactive lane
// as the caller, and says whether they still hold and what moved. The reads are
// the finding's own: a live evidence is read again at today's day and its claims
// evaluated on the fresh answers, a lead's from its goal's current criteria
// (findings.CheckAgent and LeadCheck, the path a run's re-check takes). A
// finding that no longer holds goes stale at once; a read the
// engine refuses for now (too broad, over budget, throttled) is UNAVAILABLE and
// counts nowhere. At most one an interval per finding and 12 an hour per ontology.
func (s *Service) CheckFoundryFinding(ctx context.Context, req *foundryv1.CheckFoundryFindingRequest) (*foundryv1.CheckFoundryFindingResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	sf, _, err := s.findingOf(ctx, o, req.GetFingerprint())
	if err != nil {
		return nil, err
	}
	f := sf.f
	userID := actor(ctx).UserID
	switch {
	case userID == "":
		return nil, status.Error(codes.PermissionDenied, "a re-check is a person's: sign in to Foundry")
	case f.Proof == nil:
		return nil, foundryPrecondition(o.WorkspaceID, "FOUNDRY_FINDING_NO_PROOF", "a dismissed finding keeps no proof: restore it first")
	case f.Proof.ExpiredAt != nil:
		return nil, foundryPrecondition(o.WorkspaceID, "FOUNDRY_FINDING_PROOF_EXPIRED", "the finding's answers expired: the next run measures it again")
	}
	load, err := s.currentLoad(ctx, o)
	if err != nil {
		return nil, err
	}
	proof, err := findings.ParseProof(f.Proof.JSON)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "the finding's proof does not read: %v", err)
	}
	body, err := findings.ParseBody(f.Body)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "the finding's body does not read: %v", err)
	}
	if err := s.deps.DB.ReserveFoundryFindingCall(ctx, foundrymodel.FoundryFindingsCall{
		Kind: foundrymodel.FoundryFindingsCallCheck, WorkspaceID: o.WorkspaceID, OntologyID: o.ID, UserID: userID, Subject: f.Fingerprint}); err != nil {
		if l := limited(err); l != nil {
			return nil, l
		}
		return nil, status.Errorf(codes.Internal, "count the re-check: %v", err)
	}
	stored := findings.Stored{Fingerprint: f.Fingerprint, Kind: f.Kind, Origin: f.Origin, Status: f.Status, Proof: proof, Body: body}
	var re findings.Recheck
	if lead, ok := body.(findings.Lead); ok {
		if re, err = s.checkLead(ctx, o, load, stored, lead); err != nil {
			return nil, err
		}
	} else if re, err = s.checkProof(ctx, o, load, stored); err != nil {
		return nil, err
	}
	out := &foundryv1.CheckFoundryFindingResponse{Holds: true}
	if lost, ok := re.Event.(findings.Lost); ok {
		out.Holds = false
		out.Changes = lostWords(lost.Reason)
		// It ends at once, through the lifecycle, rather than at the next run. A finding a run decided
		// meanwhile (or that is no longer open) is returned as it is.
		stale, err := s.deps.DB.StaleFoundryFinding(ctx, o.ID, f.Fingerprint, lost.Reason)
		switch {
		case err == nil:
			f = stale
		case !errors.Is(err, foundrystore.ErrNotFound):
			return nil, status.Errorf(codes.Internal, "end the finding: %v", err)
		}
	}
	p, err := findingProto(f, findingView{hide: sf.view.hide, proof: false})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	out.Finding = p
	return out, nil
}

// readOutcomes reads items of load as the caller and keys the outcomes by ids.
func (s *Service) readOutcomes(ctx context.Context, o *foundrymodel.FoundryOntology, load *foundrymodel.FoundryLoad, ids []findings.EvidenceID, items []json.RawMessage) (map[findings.EvidenceID]findings.Outcome, error) {
	asked, err := s.askedDay(ctx, o)
	if err != nil {
		return nil, err
	}
	return s.readOutcomesAt(ctx, o, load, ids, items, asked)
}

// readOutcomesAt is readOutcomes as of a day.
func (s *Service) readOutcomesAt(ctx context.Context, o *foundrymodel.FoundryOntology, load *foundrymodel.FoundryLoad, ids []findings.EvidenceID, items []json.RawMessage, asked findings.Day) (map[findings.EvidenceID]findings.Outcome, error) {
	outcomes, err := s.readItemsAt(ctx, o, load, items, asked)
	if err != nil {
		return nil, err
	}
	out := make(map[findings.EvidenceID]findings.Outcome, len(ids))
	for i, id := range ids {
		out[id] = outcomes[i]
	}
	return out, nil
}

// checkProof re-checks a finding of a detector, the swarm or the notebook by
// replaying its live reads (findings.CheckAgent: a decision's thresholds and
// verified flips too, a read first made on another day read again there). The
// reads of today go in one call; a read of an earlier day, which only a claim
// that failed on a time-dependent read needs, goes on its own.
func (s *Service) checkProof(ctx context.Context, o *foundrymodel.FoundryOntology, load *foundrymodel.FoundryLoad, stored findings.Stored) (findings.Recheck, error) {
	today, err := s.askedDay(ctx, o)
	if err != nil {
		return findings.Recheck{}, err
	}
	var ids []findings.EvidenceID
	var items []json.RawMessage
	for _, ev := range stored.Proof.Evidence {
		if _, live := ev.At.(findings.AtLive); live {
			ids, items = append(ids, ev.ID), append(items, ev.Read)
		}
	}
	outcomes, err := s.readItems(ctx, o, load, items)
	if err != nil {
		return findings.Recheck{}, err
	}
	prefetched := map[string]findings.Outcome{}
	for i := range ids {
		key, err := findings.ReadKey(items[i])
		if err != nil {
			return findings.Recheck{}, status.Errorf(codes.Internal, "the finding's read does not key: %v", err)
		}
		prefetched[key] = outcomes[i]
	}
	re, err := findings.CheckAgent(stored, today, func(read json.RawMessage, asked findings.Day) (findings.Outcome, error) {
		key, err := findings.ReadKey(read)
		if err != nil {
			return nil, err
		}
		if o, ok := prefetched[key]; ok && asked == today {
			return o, nil
		}
		again, err := s.readItemsAt(ctx, o, load, []json.RawMessage{read}, asked)
		if err != nil {
			return nil, err
		}
		return again[0], nil
	})
	if err != nil {
		var st interface{ GRPCStatus() *status.Status }
		if errors.As(err, &st) {
			return re, err
		}
		return re, status.Errorf(codes.Unavailable, "the finding's claims could not be read now: %v", err)
	}
	if re.Event == nil && re.Failures > 0 {
		return re, status.Error(codes.Unavailable, "the finding's claims could not be read now: the engine refused a read for the moment")
	}
	return re, nil
}

// checkLead re-checks a lead with its goal's current criteria, every
// per-subject read of them, as a hunt's pass does.
func (s *Service) checkLead(ctx context.Context, o *foundrymodel.FoundryOntology, load *foundrymodel.FoundryLoad, stored findings.Stored, lead findings.Lead) (findings.Recheck, error) {
	g, err := s.deps.DB.GetFoundryGoal(ctx, o.ID, string(lead.Goal))
	if err != nil || g.Archived {
		return findings.Recheck{}, foundryPrecondition(o.WorkspaceID, "FOUNDRY_FINDING_GOAL_GONE", "the lead's goal is archived or gone: the next run retires it")
	}
	goal, err := findings.ParseGoal(findings.GoalID(g.ID), g.OntologyID, g.Text, g.Kind, findings.GoalActive)
	hunt, isHunt := goal.Kind.(findings.Hunt)
	if err != nil || !isHunt {
		return findings.Recheck{}, status.Errorf(codes.Internal, "the lead's goal does not read: %v", err)
	}
	reads, err := hunt.Criteria.SubjectReads(lead.Subject.ID)
	if err != nil {
		return findings.Recheck{}, status.Errorf(codes.Internal, "the lead's reads: %v", err)
	}
	exists, err := json.Marshal(map[string]any{"query": map[string]any{
		"start":  map[string]any{"type": lead.Subject.Type, "ids": []string{lead.Subject.ID}},
		"return": map[string]any{"count": map[string]any{"distinct_at": 0}},
	}})
	if err != nil {
		return findings.Recheck{}, status.Errorf(codes.Internal, "encode read: %v", err)
	}
	ids := []findings.EvidenceID{"subject"}
	items := []json.RawMessage{exists}
	for _, r := range reads {
		ids, items = append(ids, r.ID), append(items, r.Read)
	}
	outcomes, err := s.readOutcomes(ctx, o, load, ids, items)
	if err != nil {
		return findings.Recheck{}, err
	}
	present := false
	if a, ok := outcomes["subject"].(findings.Answered); ok {
		n, err := a.Count()
		present = err != nil || n > 0
	} else {
		present = true // not read: the subject isn't called gone on a guess
	}
	delete(outcomes, "subject")
	state, err := s.deps.DB.FoundryLoadState(ctx, o.ID)
	if err != nil || state.LoadID != load.ID {
		return findings.Recheck{}, status.Error(codes.Unavailable, "the ontology's load changed under the re-check: try again")
	}
	schema, err := s.huntSchema(ctx, o, load)
	if err != nil {
		return findings.Recheck{}, err
	}
	asked, err := s.askedDay(ctx, o)
	if err != nil {
		return findings.Recheck{}, err
	}
	in := findings.LeadInput{Goal: lead.Goal, Rev: hunt.Rev, Subject: lead.Subject, Outcomes: outcomes, Names: findings.PlainNames{}, Fills: schema.Fills,
		Stamp: findings.Stamp{LoadID: load.ID, VersionID: load.VersionID, State: findings.LoadState{LoadID: load.ID, Rev: state.Rev}, AskedOn: asked}}
	re, err := findings.CheckLead(findings.LeadCheckIn{Criteria: hunt.Criteria, Rev: hunt.Rev, Stored: stored, SubjectExists: present, In: in}, asked,
		func(day findings.Day) (map[findings.EvidenceID]findings.Outcome, error) {
			return s.readOutcomesAt(ctx, o, load, ids[1:], items[1:], day)
		})
	if err != nil {
		return re, status.Errorf(codes.Unavailable, "the lead's claims could not be read now: %v", err)
	}
	return re, nil
}

// lostWords says what a re-check found no longer holds, in words code wrote
// from the engine's numbers.
func lostWords(r foundrymodel.FindingStaleReason) []*foundryv1.FoundryFindingSegment {
	text := func(s string) []*foundryv1.FoundryFindingSegment {
		return []*foundryv1.FoundryFindingSegment{{Part: &foundryv1.FoundryFindingSegment_Text{Text: s}}}
	}
	var detail map[string]string
	_ = json.Unmarshal(r.Detail(), &detail)
	switch r.(type) {
	case foundrymodel.StaleDataChanged:
		return text(fmt.Sprintf("Claim %s no longer holds: it was %s, now %s.", detail["claim"], detail["before"], detail["after"]))
	case foundrymodel.StaleTimePassed:
		return text("It held when it was measured; the day has passed.")
	case foundrymodel.StaleSchemaGone:
		return text("It reads a type, property or link the ontology no longer has.")
	case foundrymodel.StaleFlipped:
		return text("What would flip it has happened: " + detail["flip"] + ".")
	case foundrymodel.StaleGoalChanged:
		return text("Its goal's criteria changed and it no longer fits them.")
	case foundrymodel.StaleSubjectGone:
		return text("The entity is no longer in the load.")
	case foundrymodel.StaleActed:
		return text("It has been acted on: the gap no longer holds.")
	}
	return text("It no longer holds.")
}

// askedDay is the day findings read on: the sample company's anchor day, else today.
func (s *Service) askedDay(ctx context.Context, o *foundrymodel.FoundryOntology) (findings.Day, error) {
	t, err := sample.AskedAt(ctx, s.deps.DB, o.ID, time.Now())
	if err != nil {
		return 0, status.Errorf(codes.Internal, "read the day to ask on: %v", err)
	}
	return findings.DayOf(t), nil
}

// GetFoundryFindingsSummary counts the open findings of the ontologies the
// caller may see, by kind and tab. A partial grantee's counts are of what
// `admit` lets them see, cached per (ontology, visibility) while the
// ontology's last run is the one they were made on, so a poll costs one read
// of MySQL, not every finding's context.
func (s *Service) GetFoundryFindingsSummary(ctx context.Context, req *foundryv1.GetFoundryFindingsSummaryRequest) (*foundryv1.GetFoundryFindingsSummaryResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	var held map[string]foundrymodel.FoundryLoadInputs
	g, grantee := access.GranteeFrom(ctx)
	if grantee {
		var err error
		if held, err = s.granteeLoads(ctx, g, nil); err != nil {
			return nil, err
		}
	}
	var ontologies []*foundrymodel.FoundryOntology
	for token := ""; ; {
		page, next, err := s.deps.DB.ListFoundryOntologies(ctx, ws, token, foundryPageSize)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "list ontologies: %v", err)
		}
		for _, o := range page {
			if _, ok := held[o.ID]; o.DeletedAt == nil && o.CurrentLoadID != nil && (!grantee || ok) {
				ontologies = append(ontologies, o)
			}
		}
		if next == "" {
			break
		}
		token = next
	}
	var whole []string
	for _, o := range ontologies {
		if !held[o.ID].Partial {
			whole = append(whole, o.ID)
		}
	}
	counted, err := s.deps.DB.SummarizeFoundryFindings(ctx, whole)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "summarize findings: %v", err)
	}
	out := &foundryv1.GetFoundryFindingsSummaryResponse{}
	for _, o := range ontologies {
		sum := &foundryv1.FoundryFindingsSummary{OntologyId: o.ID}
		if owed, err := s.deps.DB.FoundryFindingsOwed(ctx, o.ID); err == nil {
			sum.Running = owed.Leased
		}
		if held[o.ID].Partial {
			counts, err := s.partialCounts(ctx, g, o, held[o.ID])
			if err != nil {
				return nil, err
			}
			sum.Counts = counts
		}
		for _, c := range counted {
			if c.OntologyID == o.ID {
				sum.Counts = append(sum.Counts, countProto(c))
			}
		}
		out.Ontologies = append(out.Ontologies, sum)
	}
	return out, nil
}

func countProto(c foundrymodel.FoundryFindingsOpenCount) *foundryv1.FoundryFindingsCount {
	return &foundryv1.FoundryFindingsCount{Kind: kindEnum(c.Kind), Tab: tabEnum(c.Tab), Open: c.Open, New: c.New}
}

// partialCounts are the open findings a partial grantee may see, by kind and
// tab: the cache's while it is of the ontology's last published run, else
// counted over every open finding (the visible ones) and cached.
func (s *Service) partialCounts(ctx context.Context, g access.Grantee, o *foundrymodel.FoundryOntology, load foundrymodel.FoundryLoadInputs) ([]*foundryv1.FoundryFindingsCount, error) {
	scope, err := s.admitScopeOf(ctx, g, o, load)
	if err != nil {
		return nil, err
	}
	cached, err := s.deps.DB.GetFoundryFindingVisibility(ctx, o.ID, scope.hash)
	if err == nil {
		var counts []foundrymodel.FoundryFindingsOpenCount
		if err := json.Unmarshal(cached.Counts, &counts); err != nil {
			return nil, status.Errorf(codes.Internal, "the cached counts do not read: %v", err)
		}
		return countsProto(counts), nil
	} else if !errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Errorf(codes.Internal, "read the cached counts: %v", err)
	}
	// The counts are cached against the last run that published, whatever a run in flight is doing: a poll
	// during a long run reads the cache rather than every finding's context again.
	run, runErr := s.deps.DB.GetLastPublishedFoundryFindingRun(ctx, o.ID)
	if runErr != nil && !errors.Is(runErr, foundrystore.ErrNotFound) {
		return nil, status.Errorf(codes.Internal, "read the last published run: %v", runErr)
	}
	type key struct {
		kind foundrymodel.FindingKind
		tab  foundrymodel.FindingTab
	}
	byKey := map[key]*foundrymodel.FoundryFindingsOpenCount{}
	for token := ""; ; {
		stored, next, err := s.deps.DB.ListFoundryFindings(ctx, foundrymodel.FoundryFindingsFilter{
			OntologyID: o.ID, Statuses: []string{"new", "acknowledged", "accepted"}, PageSize: foundrystore.FoundryFindingMaxPage, PageToken: token})
		if err != nil {
			return nil, status.Errorf(codes.Internal, "list findings: %v", err)
		}
		shown, err := s.visibleFindings(ctx, scope, o, stored)
		if err != nil {
			return nil, err
		}
		for _, sf := range shown {
			k := key{sf.f.Kind, sf.f.Tab}
			if byKey[k] == nil {
				byKey[k] = &foundrymodel.FoundryFindingsOpenCount{OntologyID: o.ID, Kind: k.kind, Tab: k.tab}
			}
			byKey[k].Open++
			if _, isNew := sf.f.Status.(foundrymodel.FindingNew); isNew {
				byKey[k].New++
			}
		}
		if next == "" {
			break
		}
		token = next
	}
	counts := make([]foundrymodel.FoundryFindingsOpenCount, 0, len(byKey))
	for _, c := range byKey {
		counts = append(counts, *c)
	}
	slices.SortFunc(counts, func(a, b foundrymodel.FoundryFindingsOpenCount) int {
		return strings.Compare(string(a.Kind)+string(a.Tab), string(b.Kind)+string(b.Tab))
	})
	// A finding a person decides meanwhile shows in them once the next run publishes.
	if runErr == nil {
		if raw, err := json.Marshal(counts); err == nil {
			err = s.deps.DB.PutFoundryFindingVisibility(ctx, foundrymodel.FoundryFindingsVisibility{
				OntologyID: o.ID, VisibilityHash: scope.hash, WorkspaceID: o.WorkspaceID, RunID: run.ID, Counts: raw})
			if err != nil && !errors.Is(err, foundrystore.ErrStale) {
				log.From(ctx).Warn("cache a grantee's finding counts", "ontology", o.ID, "err", err)
			}
		}
	}
	return countsProto(counts), nil
}

func countsProto(counts []foundrymodel.FoundryFindingsOpenCount) []*foundryv1.FoundryFindingsCount {
	out := make([]*foundryv1.FoundryFindingsCount, len(counts))
	for i, c := range counts {
		out[i] = countProto(c)
	}
	return out
}

// runProto is a run as a viewer sees it: the numbers of the whole load only
// when they hold the whole load, and the codes of what was skipped always.
func runProto(r *foundrymodel.FoundryFindingsRun, whole bool) *foundryv1.FoundryFindingRun {
	out := &foundryv1.FoundryFindingRun{
		Id: r.ID, LoadId: r.LoadID, VersionId: r.VersionID, AskedOn: r.AskedOn.UTC().Format(time.DateOnly),
		Reason:      enumOf[foundryv1.FoundryFindingRunReason](foundryv1.FoundryFindingRunReason_value, runReasonPrefix, string(r.Reason)),
		Status:      enumOf[foundryv1.FoundryFindingRunStatus](foundryv1.FoundryFindingRunStatus_value, runStatePrefix, string(r.Status)),
		AgentReason: r.AgentReason, StartedAt: timestamppb.New(r.StartedAt),
	}
	if r.Agent != nil {
		out.Agent = enumOf[foundryv1.FoundryFindingAgentState](foundryv1.FoundryFindingAgentState_value, agentPrefix, string(*r.Agent))
	}
	if r.FinishedAt != nil {
		out.FinishedAt = timestamppb.New(*r.FinishedAt)
	}
	// the worker's coverage counts what it skipped by code
	var cov struct {
		SkipCounts map[string]int `json:"skip_counts"`
	}
	if json.Unmarshal(r.Coverage, &cov) == nil {
		for code, n := range cov.SkipCounts {
			if n > 0 {
				out.Skipped = append(out.Skipped, code)
			}
		}
		slices.Sort(out.Skipped)
	}
	if whole {
		counts, coverage, requests, usd := string(r.Counts), string(r.Coverage), r.HelixRequests, r.USDMicros
		out.CountsJson, out.CoverageJson, out.HelixRequests, out.UsdMicros = &counts, &coverage, &requests, &usd
	}
	return out
}

// GetFoundryFindingsSettings is the workspace's switches, its month's cap and
// spend, and whether the swarm can run here (and if not, why).
func (s *Service) GetFoundryFindingsSettings(ctx context.Context, req *foundryv1.GetFoundryFindingsSettingsRequest) (*foundryv1.FoundryFindingsSettingsResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	set, err := s.deps.DB.GetFoundryFindingsSettings(ctx, ws)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the findings settings: %v", err)
	}
	return s.settingsResponse(ctx, set)
}

func (s *Service) settingsResponse(ctx context.Context, set *foundrymodel.FoundryFindingsSettings) (*foundryv1.FoundryFindingsSettingsResponse, error) {
	spend, err := s.deps.DB.FoundryFindingMonthSpend(ctx, set.WorkspaceID, time.Now().UTC())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the findings spend: %v", err)
	}
	var spent int64
	for _, sp := range spend {
		spent += sp.Settled + sp.Reserved
	}
	out := &foundryv1.FoundryFindingsSettings{
		Enabled: set.Enabled, AgentEnabled: set.AgentEnabled, MonthlyUsdMicros: set.MonthlyUSDMicros,
		EffectiveMonthlyUsdMicros: s.deps.Cfg.Foundry.Findings.Agent.MonthlyMicros(), SpentUsdMicros: spent,
	}
	if set.MonthlyUSDMicros != nil {
		out.EffectiveMonthlyUsdMicros = *set.MonthlyUSDMicros
	}
	for _, f := range set.MutedFamilies {
		out.MutedFamilies = append(out.MutedFamilies, enumOf[foundryv1.FoundryFindingFamily](foundryv1.FoundryFindingFamily_value, familyPrefix, string(f)))
	}
	if _, err := s.findingsAI(ctx, set); err != nil {
		out.AgentUnavailableReason = status.Convert(err).Message()
	} else {
		out.AgentAvailable = true
	}
	return &foundryv1.FoundryFindingsSettingsResponse{Settings: out}, nil
}

// UpdateFoundryFindingsSettings changes the switches given, the owner's (who
// may manage the workspace's AI): findings on or off, the swarm on or off, the
// month's cap, the muted families.
func (s *Service) UpdateFoundryFindingsSettings(ctx context.Context, req *foundryv1.UpdateFoundryFindingsSettingsRequest) (*foundryv1.FoundryFindingsSettingsResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	c, err := s.personCallerOf(ctx, ws)
	if err != nil {
		return nil, err
	}
	if s.deps.People != nil && !s.deps.People.MayManageAI(ctx, ws, c.userID) {
		return nil, status.Error(codes.PermissionDenied, "only the workspace's owner changes its findings settings")
	}
	set, err := s.deps.DB.GetFoundryFindingsSettings(ctx, ws)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read the findings settings: %v", err)
	}
	if req.Enabled != nil {
		set.Enabled = *req.Enabled
	}
	if req.AgentEnabled != nil {
		set.AgentEnabled = *req.AgentEnabled
	}
	if req.MonthlyUsdMicros != nil {
		if *req.MonthlyUsdMicros < 0 {
			return nil, status.Error(codes.InvalidArgument, "monthly_usd_micros is not negative")
		}
		set.MonthlyUSDMicros = req.MonthlyUsdMicros
	}
	if req.GetSetMutedFamilies() {
		set.MutedFamilies = nil
		for _, f := range req.GetMutedFamilies() {
			name := foundrymodel.FindingFamily(nameOf(f, familyPrefix))
			if !name.Valid() {
				return nil, status.Error(codes.InvalidArgument, "muted_families names a family")
			}
			if !slices.Contains(set.MutedFamilies, name) {
				set.MutedFamilies = append(set.MutedFamilies, name)
			}
		}
	}
	set.UpdatedBy = c.userID
	if err := s.deps.DB.SetFoundryFindingsSettings(ctx, set); err != nil {
		return nil, status.Errorf(codes.Internal, "save the findings settings: %v", err)
	}
	return s.settingsResponse(ctx, set)
}

// findingsAI is the model findings' swarm, hunters and hunt drafts run on, or
// the FAILED_PRECONDITION saying why none: the deployment's switch or the
// workspace's is off, no provider, the owner's own key off a plan that allows
// one, a hosted workspace without a sold plan (Helix's Claude is for plans),
// or a server that takes too few calls at once to share with people's questions
// (Ollama, or an OpenAI-compatible server taking 2 or fewer): those installs
// get insights, changes and leads, and no decisions.
func (s *Service) findingsAI(ctx context.Context, set *foundrymodel.FoundryFindingsSettings) (ai.Resolved, error) {
	ws := set.WorkspaceID
	switch {
	case !s.deps.Cfg.Foundry.Findings.Enabled || !s.deps.Cfg.Foundry.Findings.Agent.Enabled:
		return ai.Resolved{}, foundryPrecondition(ws, "FOUNDRY_FINDINGS_AI_OFF", "finding decisions with AI is off in this deployment")
	case !set.Enabled || !set.AgentEnabled:
		return ai.Resolved{}, foundryPrecondition(ws, "FOUNDRY_FINDINGS_AI_OFF", "finding decisions with AI is off: the workspace's owner turns it on in Settings")
	}
	resolver := &ai.Resolver{DB: s.deps.DB, Keyring: s.deps.ConnectorKeys, Deployment: s.deps.AI, Plans: s.deps.AIPlans}
	resolved, err := resolver.Resolve(ctx, ws)
	switch {
	case errors.Is(err, ai.ErrNotConfigured):
		return ai.Resolved{}, foundryPrecondition(ws, "FOUNDRY_AI_NOT_CONFIGURED", ai.ResolveFailure(err).Message)
	case errors.Is(err, ai.ErrProRequired):
		return ai.Resolved{}, billingPrecondition(ws, "FOUNDRY_PRO_REQUIRED", "Bringing your own model key needs Foundry Pro")
	case err != nil:
		return ai.Resolved{}, status.Errorf(codes.Unavailable, "open the workspace's model: %v", err)
	}
	if !s.deps.AI.Local && resolved.Source == ai.SourceDefault && s.deps.AIPlans != nil {
		switch sold, err := s.deps.AIPlans.Sold(ctx, ws); {
		case err != nil:
			return ai.Resolved{}, status.Errorf(codes.Unavailable, "read the workspace's Foundry plan: %v", err)
		case !sold:
			return ai.Resolved{}, billingPrecondition(ws, "FOUNDRY_PRO_REQUIRED", "Finding decisions with AI is for workspaces on a Foundry plan: insights, changes and leads still work")
		}
	}
	if excludedServer(resolved.Settings.Provider) {
		return ai.Resolved{}, foundryPrecondition(ws, "FOUNDRY_FINDINGS_AI_EXCLUDED", "Decisions need an AI provider that takes several calls at once; insights, changes and leads still appear")
	}
	return resolved, nil
}

// excludedServer says a provider takes too few calls at once for findings' model
// work to share with people's questions: Ollama, or an OpenAI-compatible
// server taking 2 or fewer. Their calls are the engine sidecar's own, outside
// this process's call gate, so no priority here can keep a person's question
// ahead of a swarm call that takes minutes.
func excludedServer(p ai.Provider) bool {
	switch p := p.(type) {
	case ai.Ollama:
		return true
	case ai.Compatible:
		return p.MaxCallsInFlight <= 2
	}
	return false
}
