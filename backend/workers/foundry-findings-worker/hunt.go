package foundryfindingsworker

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Bounds of phase H.
const (
	// maxHuntsPerRun is how many hunt goals a run works, one at a time.
	maxHuntsPerRun = 3
	// proofRound is how many survivors a round proves; maxProofRounds how many rounds a pass makes while
	// fewer than a run's cap of new leads verified (dismissed and excluded survivors fill a round).
	proofRound     = findings.MaxSurvivorProofs
	maxProofRounds = 2
	// hunterViewedWithin is how recently a person must have looked at the ontology for the weekly hunter to run.
	hunterViewedWithin = 14 * 24 * time.Hour
	// maxOpenLeadRows bounds the open leads one list reads: 100 for each of the 3 hunts.
	maxOpenLeadRows = findings.MaxOpenLeads * findings.MaxHuntsPerWorkspace
)

// huntEnd is a hunt pass to record once the findings it made are published.
type huntEnd struct {
	finish model.FoundryHuntFinish
	// series are the hunt's history points (miss share, success coverage), recorded with it.
	series []store.FoundryFindingSeriesSample
}

// huntCursor is where a goal's criteria pass stands: the keyset cursor of each anchor query, and how far
// the cycle through the anchor rows has got.
type huntCursor struct {
	Rev     uint32                         `json:"rev"`
	Seeds   map[string]findings.SeedCursor `json:"seeds"`
	Reached uint32                         `json:"reached"`
	Of      uint32                         `json:"of"`
}

// huntMarkJSON is findings.HuntMark as the goal row keeps it.
type huntMarkJSON struct {
	LoadID      string `json:"load_id"`
	LoadRev     uint64 `json:"load_rev"`
	CriteriaRev uint32 `json:"criteria_rev"`
	DismissSeq  uint64 `json:"dismiss_seq"`
}

func markOf(m findings.HuntMark) huntMarkJSON {
	return huntMarkJSON{LoadID: m.Load.LoadID, LoadRev: m.Load.Rev, CriteriaRev: m.CriteriaRev, DismissSeq: m.DismissSeq}
}

func (j huntMarkJSON) mark() findings.HuntMark {
	return findings.HuntMark{Load: findings.LoadState{LoadID: j.LoadID, Rev: j.LoadRev}, CriteriaRev: j.CriteriaRev, DismissSeq: j.DismissSeq}
}

// huntLast is a hunt's last pass as the goal row keeps it (what `FoundryGoal.last` shows).
type huntLast struct {
	Outcome         string         `json:"outcome"`
	Reason          string         `json:"reason,omitempty"`
	Reached         uint32         `json:"reached"`
	Of              uint32         `json:"of"`
	SuccessCoverage float64        `json:"success_coverage"`
	MissTests       uint32         `json:"miss_tests,omitempty"`
	Verified        uint32         `json:"verified"`
	Published       uint32         `json:"published"`
	Rejected        map[string]int `json:"rejected,omitempty"`
	Variants        uint32         `json:"variants,omitempty"`
	Hunter          *HunterEnd     `json:"hunter,omitempty"`
	At              string         `json:"at"`
}

// storedVariants is the goal's variants_json, as the API keeps it: a list of variants, each {fingerprint, base, why,
// words, new, samples, criteria, state{k: pending|confirmed|dismissed}}, whose fields the worker keeps as they are.
type storedVariants []json.RawMessage

// variantFields are what the worker reads of a stored variant.
type variantFields struct {
	Fingerprint string          `json:"fingerprint"`
	Why         string          `json:"why"`
	New         uint32          `json:"new"`
	Words       json.RawMessage `json:"words"`
	State       struct {
		K string `json:"k"`
	} `json:"state"`
}

func (f variantFields) pending() bool { return f.State.K == "" || f.State.K == "pending" }

func (v storedVariants) fields() []variantFields {
	var out []variantFields
	for _, raw := range v {
		var f variantFields
		if json.Unmarshal(raw, &f) == nil && f.Fingerprint != "" {
			out = append(out, f)
		}
	}
	return out
}

// maxPendingVariants is how many variants a goal holds pending.
const maxPendingVariants = 3

// fingerprints are those of every variant the goal holds, in whatever state: none is proposed twice.
func (v storedVariants) fingerprints() map[string]bool {
	out := map[string]bool{}
	for _, f := range v.fields() {
		out[f.Fingerprint] = true
	}
	return out
}

// makeRoomForNarrowing frees a place for a variant that narrows the criteria from what people dismissed: when the pending
// ones are at their most, the widening that finds the fewest new subjects goes, the newest of equals (a narrowing finds none, so a person would
// never see it beside three widenings). It says whether there is room now.
func (v *storedVariants) makeRoomForNarrowing() bool {
	if v.pendingCount() < maxPendingVariants {
		return true
	}
	weakest, fewest := -1, uint32(0)
	for i, raw := range *v {
		var f variantFields
		if json.Unmarshal(raw, &f) != nil || !f.pending() || f.Why == "narrow" {
			continue
		}
		if weakest < 0 || f.New <= fewest { // among equals the newest goes: the older was kept by earlier passes
			weakest, fewest = i, f.New
		}
	}
	if weakest < 0 {
		return false
	}
	*v = slices.Delete(slices.Clone(*v), weakest, weakest+1)
	return true
}

// pendingCount is how many variants wait for a person.
func (v storedVariants) pendingCount() int {
	n := 0
	for _, f := range v.fields() {
		if f.pending() {
			n++
		}
	}
	return n
}

// hunts is phase H: the hunt goals due, one at a time, at most three. A run with no hunt permit free leaves
// its hunts due and ends incomplete, so full runs keep two of a replica's four slots.
func (rc *runCtx) hunts(ctx context.Context) error {
	due, err := rc.r.db.DueFoundryHunts(ctx, rc.ont, maxHuntsPerRun)
	if err != nil {
		return fmt.Errorf("find the hunts due: %w", err)
	}
	if len(due) == 0 {
		return nil
	}
	select {
	case rc.r.hunts <- struct{}{}:
		defer func() { <-rc.r.hunts }()
	default:
		rc.incomplete = true
		for _, d := range due {
			huntsTotal.WithLabelValues("paused").Inc()
			rc.cov.Hunts = append(rc.cov.Hunts, huntOut{Goal: d.Goal.ID, Outcome: "paused", Reason: "busy"})
		}
		return nil
	}
	if rc.rd.Spent() {
		if rc.claim.Reason == model.FoundryFindingsHunt {
			return &stopErr{model.FoundryFindingsDeferred, retryPaused, "the workspace's background Helix requests for today are spent"}
		}
		// a run that measured publishes what it found: the passes stay due and coverage says `budget` (plan §12), as
		// does each goal's last outcome, so one watching it sees the budget and not a timeout
		rc.incomplete = true
		for _, d := range due {
			huntsTotal.WithLabelValues("paused").Inc()
			out := huntOut{Goal: d.Goal.ID, Outcome: "paused", Reason: "budget"}
			rc.cov.Hunts = append(rc.cov.Hunts, out)
			last := huntLast{Outcome: out.Outcome, Reason: out.Reason, At: rc.now.UTC().Format(time.RFC3339)}
			rc.huntEnds = append(rc.huntEnds, huntEnd{finish: model.FoundryHuntFinish{GoalID: d.Goal.ID, Last: jsonOf(last), StillDue: true}})
		}
		return nil
	}
	if err := rc.huntBase(ctx); err != nil {
		return err
	}
	for _, d := range due {
		g, ok := rc.goalOf(d.Goal.ID)
		if !ok {
			continue
		}
		if err := rc.hunt(ctx, d, g); err != nil {
			return err
		}
	}
	return nil
}

func (rc *runCtx) goalOf(id string) (findings.Goal, bool) {
	i := slices.IndexFunc(rc.goals, func(g findings.Goal) bool { return string(g.ID) == id })
	if i < 0 {
		return findings.Goal{}, false
	}
	_, hunt := rc.goals[i].Kind.(findings.Hunt)
	return rc.goals[i], hunt
}

// huntBase reads what a hunt-only run lacks of the measure phase: the catalogue (which sources fill
// each type), the version's types and the notebook.
func (rc *runCtx) huntBase(ctx context.Context) error {
	if err := rc.loadPlan(ctx); err != nil {
		return err
	}
	var err error
	if rc.schema.Types == nil {
		if rc.schema, err = schemaOf(rc.load.OntologyTOML, rc.plan.Fills); err != nil {
			return err
		}
	}
	if rc.notebook == nil {
		if rc.notebook, err = rc.loadNotebook(ctx); err != nil {
			return err
		}
	}
	if rc.histories == nil {
		if err := rc.loadHistories(ctx); err != nil {
			return err
		}
	}
	return nil
}

// hunt works one goal: the criteria pass (H1, code, $0, always), then the hunter (H2) when the model half
// may run and its mark moved.
func (rc *runCtx) hunt(ctx context.Context, d model.FoundryHuntDue, g findings.Goal) error {
	h := g.Kind.(findings.Hunt)
	end := huntEnd{finish: model.FoundryHuntFinish{GoalID: d.Goal.ID, Weekly: d.Weekly}}
	out := huntOut{Goal: d.Goal.ID, Outcome: "ran"}
	pass, err := rc.criteriaPass(ctx, g, h, d.Goal, &out)
	var stop *stopErr
	switch {
	case errors.Is(err, ErrStale):
		return err
	case errors.As(err, &stop):
		huntsTotal.WithLabelValues("paused").Inc()
		return err
	case err != nil:
		return fmt.Errorf("hunt %s: %w", d.Goal.ID, err)
	}
	cursor := jsonOf(pass.cursor)
	end.finish.Cursor = &cursor
	end.series = pass.series
	if pass.skip != nil {
		out.Outcome, out.Reason = "paused", pass.skip.Code()
	}
	if d.Weekly && pass.skip == nil {
		if err := rc.hunter(ctx, d, g, h, pass, &out, &end); err != nil {
			return err
		}
	}
	huntsTotal.WithLabelValues(out.Outcome).Inc()
	last := huntLast{Outcome: out.Outcome, Reason: out.Reason, Reached: out.Reached, Of: out.Of, SuccessCoverage: out.SuccessCoverage, MissTests: out.MissTests,
		Verified: out.Verified, Published: out.Published, Rejected: out.Rejected, Variants: out.Variants, Hunter: out.Hunter, At: rc.now.UTC().Format(time.RFC3339)}
	end.finish.Last = jsonOf(last)
	rc.cov.Hunts = append(rc.cov.Hunts, out)
	rc.huntEnds = append(rc.huntEnds, end)
	return nil
}

// finishHunts records each pass once the findings of the run are published: its cursor, its mark and
// variants, and its history points. A pass whose run failed to publish is not recorded, and is due again.
func (rc *runCtx) finishHunts(ctx context.Context) error {
	for _, e := range rc.huntEnds {
		if _, err := rc.r.db.FinishFoundryHunt(ctx, rc.r.workerID, rc.run.ID, e.finish); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue // the goal was archived meanwhile
			}
			return rc.mapStale(err)
		}
		if len(e.series) > 0 {
			if _, err := rc.r.db.AppendFoundryFindingSeries(ctx, rc.r.workerID, rc.run.ID, e.series, rc.asked); err != nil {
				return rc.mapStale(err)
			}
		}
	}
	return nil
}

// ---- the criteria pass (H1) ----

// pass is what a criteria pass leaves for the hunter and the record.
type pass struct {
	cursor  huntCursor
	skip    model.FindingSkip
	series  []store.FoundryFindingSeriesSample
	leads   int
	anchors int
	// published are the new leads of the pass (verified, not yet open), by fingerprint.
	published map[string]findings.Candidate
	// held are the subjects of the open leads the pass's re-check kept.
	held map[string]bool
	// subjects are the subjects the pass screened (seeded, and the open leads').
	subjects []string
	// unproven is how many survivors of the screen the proof did not reach: past the run's cap of new leads, past the
	// rounds, or on a read that failed.
	unproven int
	complete bool
}

// roleQuery is one criterion of a hunt with the role it plays.
type roleQuery struct {
	findings.Criterion
	role findings.Role
	alt  int
	date *uint8
}

// anchorOf is an alternative's anchor criterion and date column.
func anchorOf(a findings.Anchor) (findings.Criterion, uint8) {
	switch a := a.(type) {
	case findings.Decided:
		return a.Criterion, a.Date
	case findings.Known:
		return a.Criterion, a.Date
	}
	return findings.Criterion{}, 0
}

// rolesOf lists a hunt's criteria with their roles, as its reads are made.
func rolesOf(c findings.Criteria) []roleQuery {
	var out []roleQuery
	for _, m := range c.Match {
		out = append(out, roleQuery{Criterion: m, role: findings.RoleMatch, alt: -1})
	}
	for i, a := range c.Alts {
		cr, d := anchorOf(a.Anchor)
		out = append(out, roleQuery{Criterion: cr, role: findings.RoleAnchor, alt: i, date: &d})
		for _, ab := range a.Absent {
			out = append(out, roleQuery{Criterion: ab, role: findings.RoleAbsent, alt: i})
		}
		if a.Success != nil {
			sd := a.Success.Date
			out = append(out, roleQuery{Criterion: a.Success.Criterion, role: findings.RoleSuccess, alt: i, date: &sd})
		}
	}
	return out
}

// readAll reads items on the background lane in calls of at most ten (the Store terminal's batch), recording
// each answer. A load that moved or a call that failed is an error; the outcomes are one per item.
func (rc *runCtx) readAll(ctx context.Context, items []json.RawMessage) ([]findings.Outcome, error) {
	out := make([]findings.Outcome, 0, len(items))
	for batch := range slices.Chunk(items, findings.MaxStoreBatch) {
		reply, err := rc.rd.Read(ctx, batch)
		if err != nil {
			return nil, err
		}
		if reply.Overlapped {
			return nil, ErrStale
		}
		for i, o := range reply.Outcomes {
			if a, ok := o.(findings.Answered); ok {
				rc.remember(batch[i], a.Answer)
				rc.names.learn(a.Answer)
			}
		}
		out = append(out, reply.Outcomes...)
	}
	return out, nil
}

// huntErr reads a failed call of a hunt: a stale load, a pause or a boost end the run; a refusal
// that may pass (throttled, contended) leaves the pass for a later run; anything else is a skip the
// pass records and ends on.
func (rc *runCtx) huntErr(err error, p *pass) (stop error) {
	var re *ReadError
	switch {
	case errors.Is(err, ErrStale):
		return ErrStale
	case !errors.As(err, &re):
		return err
	}
	switch re.Why {
	case ReadPaused, ReadBusy:
		return rc.stopFor(err)
	case ReadThrottled, ReadContended:
		rc.incomplete = true
		p.skip = skipOf(re.Why)
		return nil
	case ReadBudget:
		p.skip = model.SkipBudget{}
		return nil
	}
	p.skip = skipOf(re.Why)
	return nil
}

// criteriaPass is H1. It seeds subjects from the anchor queries by keyset pages (at most 5,000 anchor
// rows a pass, resuming where the last pass stopped), screens them and every open lead of the goal in pages
// of 100, re-checks the open leads, proves the survivors that are not open or excluded, gates them,
// and, when the pass reached every anchor row, puts the miss share and success coverage in history and
// tests the miss pattern. The queries are the confirmed criteria's, byte for byte; no model is asked.
func (rc *runCtx) criteriaPass(ctx context.Context, g findings.Goal, h findings.Hunt, row model.FoundryGoal, out *huntOut) (pass, error) {
	crit := h.Criteria
	p := pass{published: map[string]findings.Candidate{}, held: map[string]bool{}}
	out.Requests, out.Items = map[string]uint32{}, map[string]uint32{}
	spent, spentItems := rc.rd.Requests(), rc.rd.Items()
	stage := func(name string) {
		now, items := rc.rd.Requests(), rc.rd.Items()
		out.Requests[name] += now - spent
		out.Items[name] += items - spentItems
		spent, spentItems = now, items
	}
	var cursor huntCursor
	if len(row.HuntCursor) > 0 {
		_ = json.Unmarshal(row.HuntCursor, &cursor)
	}
	fresh := cursor.Rev != h.Rev || cursor.Seeds == nil || allDone(cursor.Seeds, crit)
	if fresh {
		cursor = huntCursor{Rev: h.Rev, Seeds: map[string]findings.SeedCursor{}}
	}
	p.cursor = cursor
	exclusions, err := rc.r.db.ListFoundryLeadExclusions(ctx, rc.ont, string(g.ID))
	if err != nil {
		return p, fmt.Errorf("list the dismissed leads: %w", err)
	}
	excluded := map[string]model.FoundryLeadExclusion{}
	for _, e := range exclusions {
		excluded[hex.EncodeToString(e.SubjectHash)] = e
	}
	open, err := rc.openLeads(ctx, g.ID)
	if err != nil {
		return p, err
	}

	// the import days come first: a pass that cannot read them proves no lead and keeps its cursor
	bulk, skip, err := rc.bulkDays(ctx, crit)
	stage("bulk")
	if err != nil {
		if stop := rc.huntErr(err, &p); stop != nil {
			return p, stop
		}
		skip = p.skip
	}
	if skip != nil {
		p.skip, p.cursor = skip, cursor
		return p, nil
	}

	// seed
	seeded, seedAlt, err := rc.seed(ctx, crit, &p)
	stage("seed")
	if err != nil {
		if stop := rc.huntErr(err, &p); stop != nil {
			return p, stop
		}
		if p.skip != nil {
			p.cursor = cursor
			return p, nil
		}
	}
	p.complete = fresh && allDone(p.cursor.Seeds, crit) && p.skip == nil
	subjects := slices.Clone(seeded)
	for _, l := range open {
		if !slices.Contains(subjects, l.subject) {
			subjects = append(subjects, l.subject)
		}
	}
	p.subjects = subjects
	if p.skip == nil && allDone(p.cursor.Seeds, crit) {
		// the rows a branch's last page leaves are the undated ones, which are no anchor: the cycle has reached all
		p.cursor.Reached = p.cursor.Of
	}
	out.Reached, out.Of = p.cursor.Reached, p.cursor.Of

	// screen
	screened := map[string]findings.Screened{}
	// the entities each read named, over every page: a page's read is the same id on the next
	named := map[string]map[string]bool{}
	for page := range slices.Chunk(subjects, findings.ScreenPage) {
		reads, err := crit.ScreenReads(page)
		if err != nil {
			return p, err
		}
		items := make([]json.RawMessage, len(reads))
		for i, r := range reads {
			items[i] = r.Read
		}
		res, err := rc.readAll(ctx, items)
		if err != nil {
			if stop := rc.huntErr(err, &p); stop != nil {
				return p, stop
			}
			return p, nil
		}
		pageOutcomes := map[string]findings.Outcome{}
		for i, r := range reads {
			pageOutcomes[r.ID] = res[i]
			if named[r.ID] == nil {
				named[r.ID] = map[string]bool{}
			}
			maps.Copy(named[r.ID], entitiesOf(res[i]))
		}
		verdicts, err := crit.Screen(page, pageOutcomes)
		if err != nil {
			return p, err
		}
		for _, v := range verdicts {
			screened[v.ID] = v
		}
	}
	stage("screen")
	anchored := rc.anchored(crit, subjects, named)
	p.anchors = len(anchored)
	for _, id := range anchored {
		if screened[id].Verdict == findings.ScreenPass {
			p.leads++
		}
	}

	// open leads
	for _, l := range open {
		if err := rc.recheckLead(ctx, g, h, l, screened[l.subject], p.held, out); err != nil {
			return p, err
		}
	}

	stage("recheck")
	// survivors: new leads
	openSubjects := map[string]bool{}
	for _, l := range open {
		openSubjects[l.subject] = true
	}
	var ordered []findings.Screened
	for _, id := range seeded {
		if s, ok := screened[id]; ok {
			ordered = append(ordered, s)
		}
	}
	survivors := findings.Survivors(ordered, len(ordered))
	survivors = slices.DeleteFunc(survivors, func(s findings.Screened) bool {
		if openSubjects[s.ID] {
			return true
		}
		// with no identity column the lead's identity is the subject id, which an exclusion names by hash
		if crit.Identity == nil {
			e, ok := excluded[hex.EncodeToString(store.FoundrySubjectHash(crit.Subject, s.ID))]
			return ok && !(e.Reason == model.DismissAlreadyHandled)
		}
		return false
	})
	survivors = slices.DeleteFunc(survivors, func(s findings.Screened) bool {
		if !crit.OnImportDay(s, bulk) {
			return false
		}
		rc.cnt.Rejected++
		rc.cov.reject(findings.BulkDate)
		leadsTotal.WithLabelValues(string(findings.BulkDate)).Inc()
		rc.audit("hunt:"+string(g.ID), rejectionVerdict(findings.BulkDate), string(findings.BulkDate), "the screen's latest anchor or success day is a day many rows share", nil)
		return true
	})
	err = rc.proveLeads(ctx, g, h, survivors, excluded, bulk, &p, out)
	stage("proof")
	if err != nil {
		return p, err
	}
	if err := rc.refuteLeads(ctx, g, &p); err != nil {
		return p, err
	}
	spent, spentItems = rc.rd.Requests(), rc.rd.Items()
	if p.complete {
		err := rc.aggregates(ctx, g, h, anchored, screened, named, seedAlt, &p, out)
		stage("miss")
		if err != nil {
			return p, err
		}
	}
	return p, nil
}

func allDone(seeds map[string]findings.SeedCursor, crit findings.Criteria) bool {
	for ai, alt := range crit.Alts {
		cr, _ := anchorOf(alt.Anchor)
		for bi := range cr.Any {
			if !seeds[fmt.Sprintf("%d.%d", ai, bi)].Done {
				return false
			}
		}
	}
	return true
}

// seed reads the anchor pages of each alternative and branch past their cursors, up to the pass's row bound: the
// subjects they name in the order seen, and for each the alternative that seeded it.
func (rc *runCtx) seed(ctx context.Context, crit findings.Criteria, p *pass) (subjects []string, alt map[string]int, err error) {
	alt = map[string]int{}
	seen := map[string]bool{}
	rows := 0
	for ai, a := range crit.Alts {
		cr, date := anchorOf(a.Anchor)
		for bi := range cr.Any {
			key := fmt.Sprintf("%d.%d", ai, bi)
			cur := p.cursor.Seeds[key]
			for !cur.Done && rows < findings.MaxAnchorRowsPerPass {
				read, rerr := crit.SeedRead(ai, bi, cur)
				if rerr != nil {
					return subjects, alt, rerr
				}
				res, rerr := rc.readAll(ctx, []json.RawMessage{read})
				if rerr != nil {
					return subjects, alt, rerr
				}
				a, ok := res[0].(findings.Answered)
				if !ok {
					f := res[0].(findings.Failed)
					p.skip = f.Skip()
					return subjects, alt, nil
				}
				page, total, rerr := a.Rows()
				if rerr != nil {
					return subjects, alt, rerr
				}
				next, subs, rerr := findings.ApplySeedPage(cur, a, date)
				if rerr != nil {
					return subjects, alt, rerr
				}
				if cur.Date == nil && cur.Offset == 0 && !p.cursorCounted(key) {
					p.cursor.Of += uint32(total)
				}
				// The keyset repeats the rows of the cursor's own date: those are not reached again.
				fresh := 0
				for _, r := range page {
					var ref findings.EntityRef
					if len(r) == 0 || json.Unmarshal(r[0], &ref) != nil || !slices.Contains(cur.Seen, ref.ID) {
						fresh++
					}
				}
				rows += len(page)
				p.cursor.Reached += uint32(fresh)
				for _, s := range subs {
					if !seen[s] {
						seen[s] = true
						subjects = append(subjects, s)
						alt[s] = ai
					}
				}
				cur = next
				p.cursor.Seeds[key] = cur
			}
		}
	}
	return subjects, alt, nil
}

// cursorCounted says a branch's total was counted into Of already this cycle: a first page has no date and no offset,
// so it is counted once, when the branch has no cursor yet.
func (p *pass) cursorCounted(key string) bool {
	_, started := p.cursor.Seeds[key]
	return started
}

// lead is an open lead of a goal.
type openLead struct {
	subject string
	f       *model.FoundryFinding
	stored  findings.Stored
	whole   bool
}

// openLeads are the goal's open leads, with what their re-check needs.
func (rc *runCtx) openLeads(ctx context.Context, goal findings.GoalID) ([]openLead, error) {
	rows, err := rc.r.db.ListFoundryFindingsToCheck(ctx, rc.ont, []model.FindingKind{model.FindingLead}, maxOpenLeadRows)
	if err != nil {
		return nil, fmt.Errorf("list the open leads: %w", err)
	}
	var out []openLead
	for _, f := range rows {
		if f.GoalID == nil || *f.GoalID != string(goal) {
			continue
		}
		st, whole, err := storedOf(f)
		if err != nil {
			continue
		}
		lead, ok := st.Body.(findings.Lead)
		if !ok {
			continue
		}
		out = append(out, openLead{subject: lead.Subject.ID, f: f, stored: st, whole: whole})
	}
	return out, nil
}

// anchored are the subjects that pass Match and have an anchor, whose count and whose leads (those that pass
// the screen whole) are the miss share's numbers. A subject is anchored when every Match criterion reads it;
// the seed made sure it has an anchor.
func (rc *runCtx) anchored(crit findings.Criteria, subjects []string, named map[string]map[string]bool) []string {
	present := map[string]map[string]bool{}
	for _, rq := range rolesOf(crit) {
		if rq.role != findings.RoleMatch {
			continue
		}
		present[rq.Name] = map[string]bool{}
		for bi := range rq.Any {
			for id := range named[fmt.Sprintf("%s.%d.count", rq.Name, bi)] {
				present[rq.Name][id] = true
			}
		}
	}
	var out []string
	for _, id := range subjects {
		all := true
		for _, set := range present {
			all = all && set[id]
		}
		if all {
			out = append(out, id)
		}
	}
	return out
}

// entitiesOf are the entities an entity-grouped answer names.
func entitiesOf(o findings.Outcome) map[string]bool {
	out := map[string]bool{}
	a, ok := o.(findings.Answered)
	if !ok {
		return out
	}
	if g, err := a.Groups(); err == nil {
		for _, grp := range g.Groups {
			if grp.Entity != nil {
				out[grp.Entity.ID] = true
			}
		}
	}
	return out
}

// leadInput is what Derive works from for a subject: the reads' outcomes, recorded by id.
func (rc *runCtx) leadInput(g findings.Goal, h findings.Hunt, subject string, outcomes map[findings.EvidenceID]findings.Outcome) findings.LeadInput {
	return findings.LeadInput{
		Goal: g.ID, Rev: h.Rev, Subject: findings.EntityRef{Type: h.Criteria.Subject, ID: subject}, Stamp: rc.rd.stampAt(rc.asked),
		Outcomes: outcomes, Names: rc.names, Fills: rc.plan.Fills, Stated: rc.stated(),
	}
}

// derive is Criteria.Derive with the lead's cites: the derivation names the reads that cite its success date and the
// properties its match rests on, which are made and given back. A lead whose cite could not be read, or was not answered, is
// undecided until a later run reads it: it is not scored as if tables alone state its facts (a stale load or a pause ends the run).
func (rc *runCtx) derive(ctx context.Context, crit findings.Criteria, in findings.LeadInput) (findings.Derivation, error) {
	d, err := crit.Derive(in)
	if err != nil || d.Candidate == nil {
		return d, err
	}
	var ids []findings.EvidenceID
	var reads []json.RawMessage
	if d.Cite != nil {
		ids, reads = append(ids, findings.CiteID), append(reads, d.Cite)
	}
	for _, mc := range d.MatchCites {
		ids, reads = append(ids, mc.ID), append(reads, mc.Read)
	}
	if len(reads) == 0 {
		return d, nil
	}
	res, err := rc.readAll(ctx, reads)
	if err != nil {
		if e := rc.leadReadErr(err); e != nil {
			return d, e
		}
		d.Candidate, d.Undecided = nil, ids
		return d, nil
	}
	for i, id := range ids {
		in.Outcomes[id] = res[i]
	}
	return crit.Derive(in)
}

// stated is what the version's extractions may state, read from its mappings once a run.
func (rc *runCtx) stated() findings.Stated {
	if !rc.statedKnown {
		rc.statedKnown, rc.statedProps = true, statedOf(rc.load.MappingsTOML)
	}
	return rc.statedProps
}

// deriveLead reads a subject's criteria a stage at a time and derives after each: the match and the first alternative,
// then each next one only while none holds yet, so the reads of an alternative past the one that holds are never made.
// have are the outcomes already read. A subject no alternative holds has every read made, as the re-check needs. read is
// false when a read failed in a way that leaves the subject for a later run (leadReadErr); a stale load or a pause is err.
func (rc *runCtx) deriveLead(ctx context.Context, g findings.Goal, h findings.Hunt, subject string, have map[findings.EvidenceID]findings.Outcome) (in findings.LeadInput, d findings.Derivation, read bool, err error) {
	crit := h.Criteria
	outcomes := maps.Clone(have)
	if outcomes == nil {
		outcomes = map[findings.EvidenceID]findings.Outcome{}
	}
	for n := 1; ; n++ {
		reads, err := crit.SubjectReadsFor(subject, n)
		if err != nil {
			return in, d, false, err
		}
		var need []findings.SubjectRead
		var items []json.RawMessage
		for _, r := range reads {
			if _, ok := outcomes[r.ID]; !ok {
				need, items = append(need, r), append(items, r.Read)
			}
		}
		if len(need) > 0 {
			res, err := rc.readAll(ctx, items)
			if err != nil {
				return in, d, false, rc.leadReadErr(err)
			}
			for i, r := range need {
				outcomes[r.ID] = res[i]
			}
		}
		in = rc.leadInput(g, h, subject, outcomes)
		in.Alts = n
		if n >= len(crit.Alts) {
			in.Alts = 0
		}
		if d, err = rc.derive(ctx, crit, in); err != nil || d.Candidate != nil || len(d.Undecided) > 0 || n >= len(crit.Alts) {
			return in, d, true, err
		}
	}
}

// subjectReads reads every criterion query of a subject (at most 16) at a day, by evidence id, but those the caller
// has the outcomes of already (have: the reads that name its identity).
func (rc *runCtx) subjectReads(ctx context.Context, crit findings.Criteria, subject string, asked findings.Day, have map[findings.EvidenceID]findings.Outcome) (map[findings.EvidenceID]findings.Outcome, error) {
	all, err := crit.SubjectReads(subject)
	if err != nil {
		return nil, err
	}
	out := map[findings.EvidenceID]findings.Outcome{}
	var reads []findings.SubjectRead
	for _, r := range all {
		if o, ok := have[r.ID]; ok {
			out[r.ID] = o
			continue
		}
		reads = append(reads, r)
	}
	items := make([]json.RawMessage, len(reads))
	for i, r := range reads {
		items[i] = r.Read
	}
	if asked == rc.asked {
		res, err := rc.readAll(ctx, items)
		if err != nil {
			return nil, err
		}
		for i, r := range reads {
			out[r.ID] = res[i]
		}
		return out, nil
	}
	for i, r := range reads {
		o, err := rc.replayOutcome(ctx, items[i], asked)
		if err != nil {
			return nil, err
		}
		out[r.ID] = o
	}
	return out, nil
}

// recheckLead is the re-check of one open lead (§7): passing the screen on the state and revision its proof was made
// on, it is seen again with its proof kept; otherwise the current criteria's reads for it are made again, and
// the lead is seen again with a new proof, or stale for the reason code finds.
func (rc *runCtx) recheckLead(ctx context.Context, g findings.Goal, h findings.Hunt, l openLead, s findings.Screened, held map[string]bool, out *huntOut) error {
	if l.whole && s.Verdict == findings.ScreenPass && rc.sameState(l.stored.Proof) && leadRev(l.stored) == h.Rev {
		if w, err := rc.touch(l.f, l.stored.Proof, findings.Seen{Strength: findings.Opens{}, SuccessOn: successOnOf(l.stored)}); err == nil {
			rc.put(w)
		}
		held[l.subject] = true
		return nil
	}
	in, d, read, err := rc.deriveLead(ctx, g, h, l.subject, nil)
	if err != nil {
		return fmt.Errorf("lead %s: %w", l.f.Fingerprint, err)
	}
	if !read {
		return nil
	}
	switch {
	case len(d.Undecided) > 0:
		held[l.subject] = true
		return nil
	case d.Candidate != nil:
		c := *d.Candidate
		c.Sources = rc.sourcesFor(c)
		_, held[l.subject] = rc.gated(c, findings.Opens{}, rc.gateRun(), "hunt:"+string(g.ID))
		return nil
	}
	exists, err := rc.subjectExists(ctx, h.Criteria, l.subject)
	if err != nil {
		return rc.leadReadErr(err)
	}
	rec, err := findings.CheckLead(findings.LeadCheckIn{Criteria: h.Criteria, Rev: h.Rev, Stored: l.stored, In: in, SubjectExists: exists}, rc.asked,
		func(day findings.Day) (map[findings.EvidenceID]findings.Outcome, error) {
			return rc.subjectReads(ctx, h.Criteria, l.subject, day, nil)
		})
	if err != nil {
		return rc.leadReadErr(err)
	}
	if lost, ok := rec.Event.(findings.Lost); ok {
		rc.lose(l.f.Fingerprint, lost.Reason)
	} else {
		held[l.subject] = true
	}
	return nil
}

// leadReadErr is a lead's failed read: a stale load or a pause ends the run, anything else leaves the lead as it is
// (its criteria pass runs again).
func (rc *runCtx) leadReadErr(err error) error {
	var re *ReadError
	switch {
	case errors.Is(err, ErrStale), isStop(err):
		return err
	case errors.As(err, &re) && (re.Why == ReadPaused || re.Why == ReadBusy):
		return rc.stopFor(err)
	case errors.As(err, &re):
		rc.incomplete = rc.incomplete || re.Why == ReadThrottled || re.Why == ReadContended
		return nil
	}
	return err
}

// subjectExists asks whether the subject's id is still in the load: the first Match read of a lead that
// returned nothing may be an entity that went.
func (rc *runCtx) subjectExists(ctx context.Context, crit findings.Criteria, subject string) (bool, error) {
	read := jsonOf(map[string]any{"query": map[string]any{
		"start": map[string]any{"type": crit.Subject, "ids": []string{subject}}, "return": map[string]any{"count": map[string]any{"distinct_at": 0}},
	}})
	res, err := rc.readAll(ctx, []json.RawMessage{read})
	if err != nil {
		return false, err
	}
	a, ok := res[0].(findings.Answered)
	if !ok {
		return true, nil // not told: the lead is not called gone
	}
	n, err := a.Count()
	return err != nil || n > 0, nil
}

func (rc *runCtx) sameState(p findings.Proof) bool {
	for _, ev := range p.Evidence {
		if at, ok := ev.At.(findings.AtLive); ok {
			return at.State == rc.state
		}
	}
	return false
}

func leadRev(st findings.Stored) uint32 {
	if l, ok := st.Body.(findings.Lead); ok {
		return l.CriteriaRev
	}
	return 0
}

func successOnOf(st findings.Stored) *findings.Day {
	return leadSuccessOn(findings.Candidate{Body: st.Body, Proof: st.Proof})
}

// proveLeads makes the per-subject reads of the survivors in rounds, derives each lead's claims from the criteria,
// and gates them. A pass verifies at most a run's cap of new leads; more wait for the next run's slots.
func (rc *runCtx) proveLeads(ctx context.Context, g findings.Goal, h findings.Hunt, survivors []findings.Screened, excluded map[string]model.FoundryLeadExclusion, bulk map[string][]findings.Day, p *pass, out *huntOut) error {
	run := rc.gateRun()
	run.Bulk = bulk
	verified, proven := 0, 0
	total := len(survivors)
	for round := 0; round < maxProofRounds && verified < findings.NewLeadsPerRun && len(survivors) > 0; round++ {
		n := min(proofRound, len(survivors))
		batch := survivors[:n]
		survivors = survivors[n:]
		for _, s := range batch {
			if verified >= findings.NewLeadsPerRun {
				break
			}
			// a subject whose identity is a dismissed lead's is set aside after the reads that name it
			named, dismissed, err := rc.dismissedIdentity(ctx, h.Criteria, s.ID, excluded)
			if err != nil {
				if e := rc.leadReadErr(err); e != nil {
					return e
				}
				continue
			}
			if dismissed {
				rc.cnt.Rejected++
				rc.cov.reject(findings.Excluded)
				leadsTotal.WithLabelValues(string(findings.Excluded)).Inc()
				rc.audit("hunt:"+string(g.ID), rejectionVerdict(findings.Excluded), string(findings.Excluded), "the subject's identity is a dismissed lead's, and nothing reopens it", nil)
				proven++
				continue
			}
			_, d, read, err := rc.deriveLead(ctx, g, h, s.ID, named)
			if err != nil {
				return fmt.Errorf("subject %s: %w", s.ID, err)
			}
			if !read {
				continue
			}
			proven++
			if d.Candidate == nil {
				if len(d.Undecided) > 0 {
					proven-- // a read of the subject or a cite went unanswered: the next run proves it
				}
				continue
			}
			c := *d.Candidate
			c.Sources = rc.sourcesFor(c)
			v, ok := rc.gatedLead(c, run, g)
			out.Verified++
			if ok {
				verified++
				p.published[v.Fingerprint] = c
				out.Published++
			}
		}
	}
	p.unproven = total - proven
	return nil
}

// dismissedIdentity reads what names a survivor's identity (the first Match criterion's reads) when the goal has
// dismissed leads and an identity column, and says whether it is the identity of a dismissed lead that nothing reopens
// (only an already-handled one reopens, on a later success, which the proof's reads decide). The answers are given
// back for the proof not to read them again.
func (rc *runCtx) dismissedIdentity(ctx context.Context, crit findings.Criteria, subject string, excluded map[string]model.FoundryLeadExclusion) (map[findings.EvidenceID]findings.Outcome, bool, error) {
	if crit.Identity == nil || len(excluded) == 0 {
		return nil, false, nil
	}
	reads, err := crit.IdentityReads(subject)
	if err != nil || len(reads) == 0 {
		return nil, false, err
	}
	items := make([]json.RawMessage, len(reads))
	for i, r := range reads {
		items[i] = r.Read
	}
	res, err := rc.readAll(ctx, items)
	if err != nil {
		return nil, false, err
	}
	have := map[findings.EvidenceID]findings.Outcome{}
	for i, r := range reads {
		have[r.ID] = res[i]
	}
	identity, ok := crit.IdentityOf(reads, have)
	if !ok {
		return have, false, nil
	}
	e, found := excluded[hex.EncodeToString(store.FoundrySubjectHash(crit.Subject, identity))]
	return have, found && e.Reason != model.DismissAlreadyHandled, nil
}

// gatedLead gates a lead's candidate on the run (with the goal's bulk dates) and records it, counting the verdict.
func (rc *runCtx) gatedLead(c findings.Candidate, run findings.Run, g findings.Goal) (findings.Verified, bool) {
	v, ok := rc.gated(c, findings.Opens{}, run, "hunt:"+string(g.ID))
	if ok {
		leadsTotal.WithLabelValues("verified").Inc()
		return v, true
	}
	leadsTotal.WithLabelValues(rc.lastReason).Inc()
	return v, false
}

// topBulkDays is how many days a date column's read keeps: the engine's TOP_VALUES.
const topBulkDays = 20

// dayCountsQuery counts a type's rows by a date column, the top days: the read of a column's import days.
func dayCountsQuery(ty, prop string) map[string]any {
	return map[string]any{
		"start": map[string]any{"type": ty, "where": []any{}},
		"return": map[string]any{"aggregate": map[string]any{
			"fns": []string{"count"}, "at": 0, "prop": "name",
			"group_by": map[string]any{"at": 0, "prop": prop}, "limit": topBulkDays,
		}},
	}
}

// bulkDays are the import days of each date column of the criteria, by criterion name: a day that ≥ 5% (and ≥ 20)
// of its column's rows hold, which no lead date claim rests on. The engine plans a `values` measure of text props
// only, so the day counts are the same read made on the date prop itself (a count grouped by it, the top days),
// once a column a run. A column that could not be read is a skip, never a column with no import day.
func (rc *runCtx) bulkDays(ctx context.Context, crit findings.Criteria) (map[string][]findings.Day, model.FindingSkip, error) {
	type column struct{ ty, prop string }
	byName := map[string][]column{}
	var need []column
	for _, rq := range rolesOf(crit) {
		if rq.date == nil {
			continue
		}
		for _, q := range rq.Any {
			ty, prop, ok := dateColumnOf(q, *rq.date)
			if !ok || rc.schema.Types[ty].Props[prop] != findings.PropDate {
				continue
			}
			c := column{ty, prop}
			byName[rq.Name] = append(byName[rq.Name], c)
			if _, have := rc.bulk[c.ty+"|"+c.prop]; !have && !slices.Contains(need, c) {
				need = append(need, c)
			}
		}
	}
	if len(need) > 0 {
		items := make([]json.RawMessage, len(need))
		for i, c := range need {
			items[i] = jsonOf(map[string]any{"query": dayCountsQuery(c.ty, c.prop)})
		}
		outcomes, err := rc.readAll(ctx, items)
		if err != nil {
			return nil, nil, err
		}
		if rc.bulk == nil {
			rc.bulk = map[string][]findings.Day{}
		}
		for i, o := range outcomes {
			a, ok := o.(findings.Answered)
			if !ok {
				if f, failed := o.(findings.Failed); failed {
					return nil, f.Skip(), nil
				}
				return nil, model.SkipFailed{ReadCode: "invalid"}, nil
			}
			g, err := a.Groups()
			if err != nil {
				return nil, nil, fmt.Errorf("the days of %s.%s: %w", need[i].ty, need[i].prop, err)
			}
			var total uint64
			for _, grp := range g.Groups {
				total += grp.Count
			}
			if g.Total != nil && g.Total.Values > total {
				total = g.Total.Values
			}
			days := []findings.Day{}
			for _, grp := range g.Groups {
				if grp.Null || grp.Count < 20 || float64(grp.Count) < 0.05*float64(total) {
					continue
				}
				if d, err := findings.ParseDay(grp.Key); err == nil {
					days = append(days, d)
				}
			}
			rc.bulk[need[i].ty+"|"+need[i].prop] = days
		}
	}
	out := map[string][]findings.Day{}
	for name, cols := range byName {
		for _, c := range cols {
			out[name] = append(out[name], rc.bulk[c.ty+"|"+c.prop]...)
		}
		slices.Sort(out[name])
		out[name] = slices.Compact(out[name])
	}
	return out, nil, nil
}

// dateColumnOf is the type and prop at a criterion query's date column.
func dateColumnOf(query json.RawMessage, date uint8) (ty, prop string, ok bool) {
	var q struct {
		Start struct {
			Type string `json:"type"`
		} `json:"start"`
		Steps []struct {
			To string `json:"to"`
		} `json:"steps"`
		Return struct {
			Rows struct {
				Columns []struct {
					At   uint    `json:"at"`
					Prop *string `json:"prop"`
				} `json:"columns"`
			} `json:"rows"`
		} `json:"return"`
	}
	if json.Unmarshal(query, &q) != nil || int(date) >= len(q.Return.Rows.Columns) {
		return "", "", false
	}
	col := q.Return.Rows.Columns[date]
	if col.Prop == nil || int(col.At) > len(q.Steps) {
		return "", "", false
	}
	if col.At == 0 {
		return q.Start.Type, *col.Prop, true
	}
	return q.Steps[col.At-1].To, *col.Prop, true
}

// aggregates are the lead-set numbers of a pass that reached every anchor row: the miss share and success
// coverage go to history, and the miss pattern is tested over the first categorical columns of the anchor.
func (rc *runCtx) aggregates(ctx context.Context, g findings.Goal, h findings.Hunt, anchored []string, screened map[string]findings.Screened,
	named map[string]map[string]bool, seedAlt map[string]int, p *pass, out *huntOut) error {
	crit := h.Criteria
	successPresent := map[string]bool{}
	for _, rq := range rolesOf(crit) {
		if rq.role != findings.RoleSuccess {
			continue
		}
		for bi := range rq.Any {
			for id := range named[fmt.Sprintf("%s.%d.count", rq.Name, bi)] {
				successPresent[id] = true
			}
		}
	}
	// the miss pattern's leads are verified ones: the open leads this pass kept and the new ones it published, not the
	// subjects that pass the screen (which hold the bulk-imported candidates the proof drops)
	leadSubjects := maps.Clone(p.held)
	for _, c := range p.published {
		if l, ok := c.Body.(findings.Lead); ok {
			leadSubjects[l.Subject.ID] = true
		}
	}
	byAlt := map[int][]string{}
	leadsByAlt := map[int][]string{}
	withSuccess := 0
	for _, id := range anchored {
		if successPresent[id] {
			withSuccess++
		}
		a, seeded := seedAlt[id]
		if !seeded {
			continue
		}
		byAlt[a] = append(byAlt[a], id)
		if leadSubjects[id] {
			leadsByAlt[a] = append(leadsByAlt[a], id)
		}
	}
	miss, coverage, ok := findings.HuntShares(uint32(p.leads), uint32(p.anchors), uint32(withSuccess))
	if ok {
		basis := fmt.Sprintf("criteria-rev-%d", h.Rev)
		id := "hunt|" + string(g.ID)
		for _, pt := range []struct {
			point string
			v     float64
		}{{"miss_share", miss}, {"success_coverage", coverage}} {
			p.series = append(p.series, store.FoundryFindingSeriesSample{
				Identity: id, Point: pt.point, Family: model.FamilyHunt, Unit: unitPercent, KeepRank: rankHunt,
				Sample: findings.Sample{Day: rc.asked, Value: pt.v, Load: rc.state, Basis: basis},
			})
		}
		out.SuccessCoverage = coverage
	}
	// the test reads the pass's leads as all the subjects that would be leads: a pass with survivors left unproven holds
	// the first by score only, and keeps any pattern an earlier complete pass found
	if p.unproven > 0 {
		out.MissSkipped, out.Unproven = "unproven_survivors", uint32(p.unproven)
		return nil
	}
	return rc.missPattern(ctx, g, h, byAlt, leadsByAlt, out)
}

// missPattern tests, per alternative with at least five leads and at most 1,000 subjects passing Match, each
// categorical column of the anchor: a group's lead rate against the rest by a two-proportion test, from two
// recorded reads. Every read is made before any test, because the level is over all the groups the pass tests.
func (rc *runCtx) missPattern(ctx context.Context, g findings.Goal, h findings.Hunt, byAlt, leadsByAlt map[int][]string, out *huntOut) error {
	crit := h.Criteria
	cols := crit.MissColumns(rc.schema)
	alts := make([]int, 0, len(byAlt))
	for a := range byAlt {
		alts = append(alts, a)
	}
	sort.Ints(alts)
	var reads []findings.MissIn
	for _, a := range alts {
		matched, leads := byAlt[a], leadsByAlt[a]
		if len(leads) < 5 || len(matched) > findings.MaxMissIDs || len(matched) == 0 {
			continue
		}
		for _, prop := range cols {
			counted, ok := crit.MissType(a, prop)
			mr, err1 := crit.MissRead(a, prop, matched)
			lr, err2 := crit.MissRead(a, prop, leads)
			if !ok || err1 != nil || err2 != nil {
				continue
			}
			res, err := rc.readAll(ctx, []json.RawMessage{mr, lr})
			if err != nil {
				return rc.leadReadErr(err)
			}
			// the two reads are two measures: a proof holds one evidence for each key
			measure := func(role string, read json.RawMessage, o findings.Outcome) findings.Measure {
				id := "miss|" + string(g.ID) + "|" + prop
				p := findings.Planned{Key: id + "|" + role, Identity: id, Family: model.FamilyHunt,
					Types: []string{counted}, Query: queryOf(read), Terminal: findings.TerminalStore}
				return findings.NewMeasure(p, o, rc.rd.stampAt(rc.asked), 0)
			}
			reads = append(reads, findings.MissIn{Goal: g.ID, Prop: prop, Matched: measure("matched", mr, res[0]), Leads: measure("leads", lr, res[1]), Names: rc.names})
		}
	}
	matched := make([]findings.Measure, len(reads))
	for i, in := range reads {
		matched[i] = in.Matched
	}
	run := rc.gateRun()
	run.MissTests = findings.MissTests(matched...)
	out.MissTests = uint32(run.MissTests)
	for _, in := range reads {
		in.Run = run
		for _, sig := range findings.MissPattern(in) {
			c := sig.Candidate()
			c.Sources = rc.sourcesFor(c)
			rc.gated(c, sig.Strength, run, "hunt:"+string(g.ID)+":miss")
		}
	}
	// a pattern this complete pass did not find again is gone
	open, err := rc.r.db.ListFoundryFindingsToCheck(ctx, rc.ont, []model.FindingKind{model.FindingInsight}, maxOpenLeadRows)
	if err != nil {
		return fmt.Errorf("list the open miss patterns: %w", err)
	}
	for _, f := range open {
		if f.Family == model.FamilyHunt && f.GoalID != nil && *f.GoalID == string(g.ID) && !rc.emitted[f.Fingerprint] {
			rc.lose(f.Fingerprint, model.StaleNotRefound{})
		}
	}
	return nil
}

// queryOf is the query of a {"query": …} read.
func queryOf(read json.RawMessage) json.RawMessage {
	var r struct {
		Query json.RawMessage `json:"query"`
	}
	_ = json.Unmarshal(read, &r)
	return r.Query
}
