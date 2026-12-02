package foundryfindingsworker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// maxDismissedShown is how many dismissed leads the hunter is shown.
const maxDismissedShown = 200

// hunter is H2: the weekly hunter of a goal, which proposes criteria variants a person confirms and
// registers hypotheses, and publishes no lead. It runs only while the ontology was looked at within 14 days,
// only with a usable provider and room in the month, and is skipped at $0 while its mark (load state, criteria
// revision, dismissals) is the last hunter's. The criteria pass has run either way.
func (rc *runCtx) hunter(ctx context.Context, d model.FoundryHuntDue, g findings.Goal, h findings.Hunt, p pass, out *huntOut, end *huntEnd) error {
	mark := findings.HuntMark{Load: rc.state, CriteriaRev: h.Rev, DismissSeq: d.Goal.DismissSeq}
	if len(d.Goal.HuntMark) > 0 {
		var last huntMarkJSON
		if json.Unmarshal(d.Goal.HuntMark, &last) == nil && mark.Unchanged(last.mark()) {
			out.Outcome, out.Reason = "unchanged", "nothing it reads has changed"
			return nil
		}
	}
	if v := rc.claim.ViewedAt; v == nil || rc.now.Sub(*v) > hunterViewedWithin {
		out.Outcome, out.Reason = "unchanged", "nobody looked at the ontology in 14 days"
		return nil
	}
	if !rc.r.cfg.Agent.Enabled || !rc.settings.AgentEnabled {
		out.Outcome, out.Reason = "no_ai", reasonSwitchedOff
		return nil
	}
	resolved, reason := rc.resolve(ctx)
	if reason != "" {
		out.Outcome, out.Reason = "no_ai", reason
		return nil
	}
	env, err := rc.env(resolved)
	if err != nil {
		return err
	}
	exclusions, err := rc.r.db.ListFoundryLeadExclusions(ctx, rc.ont, string(g.ID))
	if err != nil {
		return fmt.Errorf("list the dismissed leads: %w", err)
	}
	if len(exclusions) > maxDismissedShown {
		exclusions = exclusions[:maxDismissedShown]
	}
	var held storedVariants
	if len(d.Goal.Variants) > 0 {
		_ = json.Unmarshal(d.Goal.Variants, &held)
	}
	in, err := rc.huntIn(ctx, g, h, p, out, held)
	if err != nil {
		return err
	}
	// every Helix request of the hunter, the context's and the model's own reads included, counts against its budget
	dry := &dryRunner{rc: rc}
	env.Dry, env.Reader = dry, countedReader{inner: env.Reader, d: dry}
	if in.Dismissed, err = rc.dismissedLeads(ctx, h, p.subjects, exclusions, dry); err != nil {
		return err
	}
	matched := 0
	for _, d := range in.Dismissed {
		if len(d.Match) > 0 {
			matched++
		}
	}
	log.From(ctx).Info("hunter context", "goal", g.ID, "dismissed", len(in.Dismissed), "with_values", matched, "subjects", len(p.subjects), "categories", len(in.Categories))
	began := time.Now()
	res, err := rc.r.swarm.Hunt(ctx, env, in)
	var re *ReadError
	switch {
	case errors.Is(err, ErrStale):
		return ErrStale
	case errors.As(err, &re) && (re.Why == ReadPaused || re.Why == ReadBusy):
		return rc.stopFor(err)
	case err != nil:
		out.Outcome, out.Reason = "paused", reasonUnavailable
		rc.cov.Notes = append(rc.cov.Notes, noteOut{Family: string(model.FamilyHunt), Identity: string(g.ID), Why: "the hunter failed: " + truncate(err.Error(), 120)})
		return nil
	}
	rc.usd = env.Ledger.(*spendLedger).Spent()
	if e := res.Ended; e != nil {
		e.Seconds = int(time.Since(began).Seconds())
		out.Hunter = e
		log.From(ctx).Info("hunter ended", "goal", g.ID, "stop", e.Stop, "done", e.Done, "calls", e.Calls, "reads", e.Reads, "tried", e.Tried,
			"refused", e.Refused, "kept", len(res.Variants), "last_refusal", e.Refusal, "requests", e.Requests, "seconds", e.Seconds, "dry_budget", e.DryBudget,
			"prompt", e.Prompt, "attempts", attemptLines(e.Attempts))
	}
	switch res.End {
	case "stale":
		return ErrStale
	case "starved":
		out.Outcome, out.Reason = "budget", res.Starved
		return nil
	}
	// The hunter ran: remember what it saw, and keep its best variants pending beside those a person has yet to decide.
	m := jsonOf(markOf(mark))
	end.finish.Mark = &m
	for _, v := range res.Variants {
		if known := held.fingerprints(); known[v.Fingerprint] {
			continue
		}
		if held.pendingCount() >= maxPendingVariants {
			continue // the hunter was told there was no room; a pending variant is never removed to make one
		}
		held = append(held, v.Doc)
		out.Variants++
	}
	if out.Variants > 0 {
		doc := jsonOf(held)
		end.finish.Variants, end.finish.VariantsWas = &doc, d.Goal.Variants
	}
	return nil
}

// refuteLeads is H3's lead refuter over a pass's new leads: a refutation code verifies marks a lead
// challenged (confidence halved); nothing a model says drops or orders a lead. With no usable provider or no
// room in the month the leads publish unchallenged.
func (rc *runCtx) refuteLeads(ctx context.Context, g findings.Goal, p *pass) error {
	if len(p.published) == 0 || !rc.r.cfg.Agent.Enabled || !rc.settings.AgentEnabled {
		return nil
	}
	resolved, reason := rc.resolve(ctx)
	if reason != "" {
		return nil
	}
	env, err := rc.env(resolved)
	if err != nil {
		return err
	}
	var leads []findings.Verified
	for _, it := range rc.verified {
		if _, ok := p.published[it.v.Fingerprint]; ok {
			leads = append(leads, it.v)
		}
	}
	res, err := rc.r.swarm.RefuteLeads(ctx, env, RefuteIn{Goal: g.ID, Leads: leads})
	var re *ReadError
	switch {
	case errors.Is(err, ErrStale):
		return ErrStale
	case errors.As(err, &re) && (re.Why == ReadPaused || re.Why == ReadBusy):
		return rc.stopFor(err)
	case err != nil:
		return nil
	}
	rc.usd = env.Ledger.(*spendLedger).Spent()
	run := rc.gateRun()
	fps := make([]string, 0, len(res.Challenged))
	for fp := range res.Challenged {
		fps = append(fps, fp)
	}
	slices.Sort(fps)
	for _, fp := range fps {
		c, ok := p.published[fp]
		if !ok {
			continue
		}
		c.Refute = res.Challenged[fp]
		v, ok := findings.Gate(c, run).(findings.Verified)
		if !ok || v.Candidate.Challenge != model.ChallengeChallenged {
			continue // a refutation the gate did not verify is a bluff, ignored
		}
		w, err := rc.writeOf(v, findings.Seen{Strength: findings.Opens{}, Magnitude: c.Magnitude, Targets: c.Targets, SuccessOn: leadSuccessOn(c)})
		if err == nil {
			rc.writes[fp] = w
		}
	}
	return nil
}

// DryRun is the hunter's dry run of a criteria variant: H1's screen on the variant's first anchor pages, against
// the confirmed criteria's on the same subjects. New are the subjects the variant finds that the confirmed
// criteria do not; at most five are named.
func (d *dryRunner) DryRun(ctx context.Context, goal findings.GoalID, variant findings.Criteria) (findings.DryRun, error) {
	rc := d.rc
	readItems := func(items []json.RawMessage) ([]findings.Outcome, error) { return d.read(ctx, items) }
	g, ok := rc.goalOf(string(goal))
	if !ok {
		return findings.DryRun{}, fmt.Errorf("goal %s is not an active hunt", goal)
	}
	confirmed := g.Kind.(findings.Hunt).Criteria
	var subjects []string
	seen := map[string]bool{}
	add := func(id string) {
		if !seen[id] && len(subjects) < 2*findings.ScreenPage {
			seen[id] = true
			subjects = append(subjects, id)
		}
	}
	// pages reads a query's rows, up to three pages, and names the entities in their first column; it says whether it
	// read them all (a short page ends the query)
	var named []string // what the query being read names, for the dry run's count by query
	pages := func(query json.RawMessage) (bool, error) {
		for page := range uint(3) {
			read, err := findings.PageRead(query, findings.SeedPage, page*findings.SeedPage)
			if err != nil {
				return false, err
			}
			res, err := readItems([]json.RawMessage{read})
			if err != nil {
				return false, err
			}
			a, ok := res[0].(findings.Answered)
			if !ok {
				return false, nil
			}
			rows, _, err := a.Rows()
			if err != nil {
				return false, nil
			}
			for _, row := range rows {
				var e findings.EntityRef
				if len(row) > 0 && json.Unmarshal(row[0], &e) == nil && e.Type == variant.Subject {
					add(e.ID)
					named = append(named, e.ID)
				}
			}
			if len(rows) < findings.SeedPage {
				return true, nil
			}
			if len(subjects) >= 2*findings.ScreenPage {
				return false, nil
			}
		}
		return false, nil
	}
	// The subjects a variant can change the verdict of are those its changed queries name: a new query of a match or an
	// anchor names the subjects it adds; a narrowing names the rows it leaves out. A changed success, which names every
	// company with such a round, is seen through the anchors' first pages, as is the change of nothing a query names.
	changedSuccess := map[string]bool{}
	type queryNamed struct {
		ids []string
		cut bool // the query's rows were not all read: what it names is a floor
	}
	var namedBy []queryNamed
	narrowing := false
	for _, ch := range variant.ChangesFrom(confirmed) {
		named = nil
		narrowing = narrowing || len(ch.Left) > 0
		whole := false
		switch {
		case len(ch.Left) > 0:
			whole = true
			for _, q := range ch.Left {
				all, err := pages(q)
				if err != nil {
					return findings.DryRun{}, err
				}
				whole = whole && all
			}
		case ch.Role == findings.RoleMatch || ch.Role == findings.RoleAnchor:
			var err error
			if whole, err = pages(ch.Query); err != nil {
				return findings.DryRun{}, err
			}
		case ch.Role == findings.RoleSuccess:
			changedSuccess[ch.Criterion] = true
		}
		namedBy = append(namedBy, queryNamed{named, !whole})
	}
	// a success that changed in an alternative the confirmed criteria hold is seen through that alternative's anchors; one
	// that came with a new alternative is seen through the new anchor's own rows
	for ai, alt := range variant.Alts {
		if alt.Success == nil || !changedSuccess[alt.Success.Name] || !slices.ContainsFunc(confirmed.Alts, func(c findings.Alternative) bool { return c.Name == alt.Name }) {
			continue
		}
		cr, date := anchorOf(alt.Anchor)
		for bi := range cr.Any {
			read, err := variant.SeedRead(ai, bi, findings.SeedCursor{})
			if err != nil {
				return findings.DryRun{}, err
			}
			res, err := readItems([]json.RawMessage{read})
			if err != nil {
				return findings.DryRun{}, err
			}
			a, ok := res[0].(findings.Answered)
			if !ok {
				continue
			}
			_, subs, err := findings.ApplySeedPage(findings.SeedCursor{}, a, date)
			if err != nil {
				return findings.DryRun{}, err
			}
			for _, sub := range subs {
				add(sub)
			}
		}
	}
	// passing screens ids with c; the confirmed criteria's verdicts are kept for the pass, so each later variant
	// screens only the subjects no earlier one reached
	passing := func(c findings.Criteria, ids []string, known map[string]bool) (map[string]bool, error) {
		out := map[string]bool{}
		var todo []string
		for _, id := range ids {
			if v, ok := known[id]; ok {
				out[id] = v
			} else {
				todo = append(todo, id)
			}
		}
		for page := range slices.Chunk(todo, findings.ScreenPage) {
			reads, err := c.ScreenReads(page)
			if err != nil {
				return nil, err
			}
			items := make([]json.RawMessage, len(reads))
			for i, r := range reads {
				items[i] = r.Read
			}
			res, err := readItems(items)
			if err != nil {
				return nil, err
			}
			outcomes := map[string]findings.Outcome{}
			for i, r := range reads {
				outcomes[r.ID] = res[i]
			}
			verdicts, err := c.Screen(page, outcomes)
			if err != nil {
				return nil, err
			}
			for _, v := range verdicts {
				out[v.ID] = v.Verdict == findings.ScreenPass
			}
			if known != nil {
				for _, id := range page {
					known[id] = out[id]
				}
			}
		}
		return out, nil
	}
	if len(subjects) == 0 {
		return findings.DryRun{Counts: map[string]uint32{"variant": 0, "confirmed": 0}}, nil
	}
	withVariant, err := passing(variant, subjects, nil)
	if err != nil {
		return findings.DryRun{}, err
	}
	if d.confirmed == nil {
		d.confirmed = map[string]bool{}
	}
	// a widening is new only where the variant passes, so the confirmed criteria screen those alone; a narrowing leaves out
	// what the confirmed criteria pass, so they screen every subject
	toConfirm := subjects
	if !narrowing {
		toConfirm = nil
		for _, id := range subjects {
			if withVariant[id] {
				toConfirm = append(toConfirm, id)
			}
		}
	}
	withConfirmed, err := passing(confirmed, toConfirm, d.confirmed)
	if err != nil {
		return findings.DryRun{}, err
	}
	count := func(m map[string]bool) (n uint32) {
		for _, pass := range m {
			if pass {
				n++
			}
		}
		return n
	}
	dry := findings.DryRun{Counts: map[string]uint32{"variant": count(withVariant), "confirmed": count(withConfirmed)}}
	for _, id := range subjects {
		if withVariant[id] && !withConfirmed[id] {
			dry.New++
			if len(dry.Samples) < findings.MaxVariantSamples {
				dry.Samples = append(dry.Samples, findings.EntityRef{Type: variant.Subject, ID: id})
			}
		}
	}
	// the new subjects each changed query names: a value of a widening that names none is a query the criteria need not
	// hold, unless some of what it names was not read or not screened, which leaves its count a floor
	for _, q := range namedBy {
		var n uint32
		cut := q.cut
		for _, id := range slices.Compact(slices.Sorted(slices.Values(q.ids))) {
			switch {
			case !seen[id]:
				cut = true
			case withVariant[id] && !withConfirmed[id]:
				n++
			}
		}
		dry.NewBy, dry.Cut = append(dry.NewBy, n), append(dry.Cut, cut)
	}
	return dry, nil
}

// dryRunner is the Env's DryRunner: one per hunter run, which keeps the Helix requests its dry runs have made and the
// confirmed criteria's verdicts on the subjects they screened.
type dryRunner struct {
	rc        *runCtx
	used      int
	limit     int // swarm.MaxHunterRequests when zero
	confirmed map[string]bool
}

// Requests is how many Helix requests the hunter made: its dry runs', its context's and its own reads' (swarm.RequestCounter).
func (d *dryRunner) Requests() int { return d.used }

// read is rc.readAll within the hunter's request budget: a read that would pass it reads nothing more.
func (d *dryRunner) read(ctx context.Context, items []json.RawMessage) ([]findings.Outcome, error) {
	if d.used+len(items) > cmp.Or(d.limit, swarm.MaxHunterRequests) {
		return nil, swarm.ErrDryBudget
	}
	d.used += len(items)
	return d.rc.readAll(ctx, items)
}

// countedReader is the hunter's Reader: the requests of its own reads count in its budget, and a read that does not
// fit in what is left is refused whole as the engine refuses a read past its budget, so the model goes on without it.
type countedReader struct {
	inner Reader
	d     *dryRunner
}

func (r countedReader) Read(ctx context.Context, items []json.RawMessage) (Reply, error) {
	if r.d.used+len(items) > cmp.Or(r.d.limit, swarm.MaxHunterRequests) {
		refused := Reply{Stamp: r.d.rc.rd.stampAt(r.d.rc.asked), Requests: make([]uint32, len(items))}
		for range items {
			refused.Outcomes = append(refused.Outcomes, findings.Failed{Code: string(ontologyagent.ReadBudgetExceeded)})
		}
		return refused, nil
	}
	r.d.used += len(items)
	return r.inner.Read(ctx, items)
}

// attemptLines are the hunter's variant calls for the log, with what the model was told of each.
func attemptLines(as []HunterAttempt) []string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = fmt.Sprintf("%s: %s", a.Kind, a.Outcome)
		if a.Outcome == "kept" {
			out[i] += fmt.Sprintf(" (%d new)", a.New)
		} else if a.Detail != "" {
			out[i] += ": " + truncate(a.Detail, 200)
		}
	}
	return out
}
