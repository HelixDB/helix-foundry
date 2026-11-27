package foundryfindingsworker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// publish is phase E: the findings of the run in batches, and with them what the run learned that
// is only true once they are in: the notebook's changes and each hunt's pass. Nothing is published
// if the load is no longer the current one or changed in place since the run began (ErrStale): the
// measures it saved stay, since each was read whole on a state of its own.
func (rc *runCtx) publish(ctx context.Context) error {
	r := rc.r
	st, err := r.db.FoundryLoadState(ctx, rc.ont)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ErrStale
	case err != nil:
		return err
	case st.LoadID != rc.state.LoadID || st.Rev != rc.state.Rev || st.Writing:
		return ErrStale
	}
	if len(rc.candidates) > 0 {
		if err := r.db.SaveFoundryFindingCandidates(ctx, r.workerID, rc.run.ID, rc.candidates); err != nil {
			if errors.Is(err, store.ErrStale) {
				return ErrStale
			}
			return fmt.Errorf("save the candidates: %w", err)
		}
	}
	writes := make([]store.FoundryFindingWrite, 0, len(rc.writes))
	for _, w := range rc.writes {
		writes = append(writes, w)
	}
	slices.SortFunc(writes, func(a, b store.FoundryFindingWrite) int { return compareStrings(a.Fingerprint, b.Fingerprint) })
	for _, w := range writes {
		if _, lost := w.Event.(findings.Lost); lost {
			rc.cnt.Lost++
		}
	}
	// Each batch is a transaction of up to 200 findings: a publish may outlast the worker's stop by that.
	batches := (len(writes) + store.FoundryFindingPublishBatch - 1) / store.FoundryFindingPublishBatch
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishWait+publishBatchWait*timeBatches(batches))
	defer cancel()
	out, err := r.db.PublishFoundryFindingRun(pubCtx, store.FoundryFindingPublish{WorkerID: r.workerID, RunID: rc.run.ID, Findings: writes})
	if err != nil {
		return rc.mapStale(err)
	}
	rc.cnt.Written, rc.cnt.Opened, rc.cnt.Refused, rc.cnt.Crowded = out.Written, len(out.Opened), len(out.Refused), len(out.CrowdedOut)
	findingsTotal.WithLabelValues("written").Add(float64(out.Written))
	findingsTotal.WithLabelValues("opened").Add(float64(len(out.Opened)))
	findingsTotal.WithLabelValues("lost").Add(float64(rc.cnt.Lost))
	findingsTotal.WithLabelValues("refused").Add(float64(len(out.Refused)))
	for _, o := range out.Opened {
		switch o.Kind {
		case model.FindingLead:
			rc.cnt.Leads++
		case model.FindingDecision:
			rc.cnt.Decisions++
		}
	}
	if err := rc.saveNotebook(ctx); err != nil {
		return err
	}
	return rc.finishHunts(ctx)
}

func timeBatches(n int) time.Duration { return time.Duration(max(n, 1)) }

// saveNotebook writes the hypotheses the run registered, stepped, promoted or dropped. A notebook over its
// limit refuses all of them (the store's ErrLimitExceeded): the registrations are left out and the
// rest saved, so a full notebook never costs a promotion.
func (rc *runCtx) saveNotebook(ctx context.Context) error {
	n := rc.notebook
	if n == nil || len(n.changed) == 0 {
		return nil
	}
	rows := make([]model.FoundryFindingsHypothesis, 0, len(n.changed))
	for fp, h := range n.changed {
		var prior *model.FoundryFindingsHypothesis
		if p, ok := n.prior[fp]; ok {
			prior = &p
		}
		rows = append(rows, rowFromHyp(h, prior, rc.now))
	}
	slices.SortFunc(rows, func(a, b model.FoundryFindingsHypothesis) int { return compareStrings(a.Fingerprint, b.Fingerprint) })
	err := rc.r.db.SaveFoundryFindingHypotheses(ctx, rc.r.workerID, rc.run.ID, rows)
	if errors.Is(err, store.ErrLimitExceeded) {
		kept := slices.DeleteFunc(slices.Clone(rows), func(r model.FoundryFindingsHypothesis) bool {
			_, isNew := rc.newHyps[r.Fingerprint]
			return isNew
		})
		rc.cov.nb("refused")
		err = rc.r.db.SaveFoundryFindingHypotheses(ctx, rc.r.workerID, rc.run.ID, kept)
	}
	if err != nil {
		return rc.mapStale(err)
	}
	return nil
}
