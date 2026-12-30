package syncer

import (
	"fmt"
	"hash/fnv"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// readMode decides between reading changes and reading in full. A sync reads
// in full when asked to, when the connector has no cursor or no table can be
// followed under the plan, when a followed table is new to a kind that can't
// take it into its cursor (connector.NewTableFollower) or predates digests
// (the cursor may not cover it: Start does), when a followed table's primary
// key changed (a merge matches rows by the stored key), and when a pushed
// kind's followed table was never read in full (its full read needs the
// Source its Start returns). A followed table whose reconcile is due keeps
// the sync a change read, which reads that table in full (reconcileDue),
// as it reads every new table and every one it doesn't follow.
func (s *Syncer) readMode(sync *model.ConnectorSync, c *model.Connector, plan *foundryplan.Plan, tables []connector.Table,
	previous map[string]*model.ConnectorTable, followed map[string]bool, takesNew, pushed bool) model.ConnectorSyncMode {
	// Helix's own fields alone say nothing of where a change read starts.
	bare := connector.KeepFullReadPart(connector.KeepFullReadTries(connector.KeepFullReadResume(c.ChangeCursor, nil), nil), nil)
	bare = connector.KeepOpenGaps(connector.KeepFullReadFloors(connector.KeepMissedDocuments(bare, nil), nil), nil)
	if sync.Mode == model.ConnectorSyncFull || bare == nil || plan.Sync.ReconcileEvery <= 0 && !pushed {
		return model.ConnectorSyncFull
	}
	anyFollowed := false
	for _, t := range tables {
		if !followed[t.Name] {
			continue
		}
		anyFollowed = true
		p := previous[t.Name]
		if p == nil && takesNew && !pushed {
			continue // its reconcile is due
		}
		if p == nil || p.ContentDigest == nil || pushed && p.ReconciledAt == nil {
			return model.ConnectorSyncFull
		}
		if len(t.PrimaryKey) > 0 && !slices.Equal(t.PrimaryKey, prevKey(p)) {
			return model.ConnectorSyncFull
		}
	}
	if !anyFollowed {
		return model.ConnectorSyncFull
	}
	return model.ConnectorSyncChanges
}

// logReconcileFactor stretches the reconcile of a table its database's log
// follows: the log carries its deletes and truncates, so its full read is a
// safety net for what the log can't say, not how deletes arrive.
const logReconcileFactor = 7

// reconcileDue reports a followed table that a change read reads in full,
// after the change read and with the tables it Resets: one never read in
// full or owed a reconcile (ReconciledAt nil: failTable, shortTable), or
// whose last full read was reconcileAfter ago, every apart
// (logReconcileFactor times that for log capture). The full read is what
// catches deletes and edits a change read can't see. Each table is due on
// its own, so a reconcile that outlasts an attempt finishes across attempts
// and syncs: a table one published is no longer due. A pushed kind's rows
// change nowhere a change read misses, so its tables never are: one never
// read in full makes the sync read in full (readMode), since only Start
// gives its full read the Source it needs.
func (s *Syncer) reconcileDue(connectorID string, p *model.ConnectorTable, capture connector.Capture, every time.Duration, pushed bool) bool {
	if pushed {
		return false
	}
	if p == nil || p.ReconciledAt == nil {
		return true
	}
	if every <= 0 {
		return false
	}
	if capture == connector.CaptureLog {
		every *= logReconcileFactor
	}
	return !s.now().Before(p.ReconciledAt.Add(reconcileAfter(every, connectorID, p.TableName)))
}

// reconcileAfter is how long after its last full read a table is due
// again: every, less up to a quarter of it picked by the connector and
// table, so the tables one full read reconciled together come due at
// different syncs, and none waits longer than every.
func reconcileAfter(every time.Duration, connectorID, table string) time.Duration {
	h := fnv.New64a()
	_, _ = h.Write([]byte(connectorID + "\x00" + table)) // a hash.Hash never fails to write
	// FNV's high bits barely move with a name's last byte; a prime modulus
	// spreads every bit.
	const steps = 1_000_003
	return every - time.Duration(float64(every/4)*float64(h.Sum64()%steps)/steps)
}

// spaced reports a table whose full reads are apart: the kind spaces them,
// or none got any part of it yet.
func (r *run) spaced(table string) bool {
	_, tried := r.tried[table]
	return r.spacer != nil && (r.spacer.FullReadEvery(table) > 0 || tried && r.previous[table] == nil)
}

// waits reports a table whose next full read, which the kind spaces
// (connector.FullReadSpacer), isn't due, and leaves it as it is: with its
// snapshot, or without one if it never synced. A read that failed
// (failTable) counts as one that worked, except that the first of a run of
// failures is tried again soonAgain when it may pass. None waits in a sync
// asked to read in full, as after the connection's settings change. A table
// with a coverage floor (connector.FullReadFloor) that waits after a failure
// still misses the periods it was to read, so the sync reports it as a gap.
func (r *run) waits(table string) bool {
	if r.spacer == nil || r.sync.Mode == model.ConnectorSyncFull || r.owes(table) {
		return false
	}
	every, p := r.spacer.FullReadEvery(table), r.previous[table]
	try, tried := r.tried[table]
	last := try.At
	if every == 0 && r.spaced(table) {
		every = unpublishedEvery
	}
	switch {
	case tried && try.Soon:
		every = min(every, soonAgain)
	case !tried && (p == nil || p.ReconciledAt == nil):
		return false
	case !tried:
		last = *p.ReconciledAt
	}
	if r.s.now().Sub(last) >= every {
		return false
	}
	if tried {
		r.tries[table] = try
		if !r.floors[table].IsZero() {
			r.gaps = append(r.gaps, fmt.Sprintf("table %s: its last full read failed; it is read again after %s",
				table, last.Add(every).UTC().Format(time.RFC3339)))
		}
	}
	if p != nil {
		r.keep(p)
	}
	return true
}
