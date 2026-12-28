package syncer

import (
	"context"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
)

// The open gaps are the periods a source gave nothing for that no read has
// filled since. This file alone changes them. A gap closes in two ways only:
// a read whose rows are stored covers its period (closeRead), or the owner
// leaves the table out (closeLeftOut). Nothing else says the period was read:
// not a read that got nothing or starts later, nor a table the source doesn't
// list or refuses for now.

// closeLeftOut closes the gaps of the tables the owner leaves out: excluded,
// not chosen, or left out by the kind's own settings.
func (r *run) closeLeftOut(excluded, choice, leftOut []string) {
	for table := range r.open {
		if slices.Contains(excluded, table) || slices.Contains(leftOut, table) || len(choice) > 0 && !slices.Contains(choice, table) {
			delete(r.open, table)
		}
	}
}

// closeRead closes table's open gaps from from on, all when it is zero, after
// a read from there is stored. A gap from before it stays, even one the read
// covers in part.
func (r *run) closeRead(table string, from time.Time) {
	r.setOpen(table, slices.DeleteFunc(slices.Clone(r.open[table]), func(g connector.ReadGap) bool {
		return !g.Start.IsZero() && !g.Start.Before(from)
	}))
}

// fullGaps updates table's open gaps by its full read, once published. A gap
// that names no period closes too: only a full read can say it was filled.
func (r *run) fullGaps(table string, w *passWriter) {
	r.closeRead(table, w.unreadFrom)
	r.setOpen(table, slices.DeleteFunc(slices.Clone(r.open[table]), func(g connector.ReadGap) bool { return g.Start.IsZero() }))
	r.addOpen(table, w.gaps)
}

// changeGaps updates table's open gaps by its change read. Changes that
// weren't merged fill none. A full read of the table later in the sync has
// the last word once it publishes (fullGaps).
func (r *run) changeGaps(table string, w *changeSets, merged bool) {
	if from, ok := w.read[table]; ok && merged {
		r.closeRead(table, from)
	}
	r.addOpen(table, slices.DeleteFunc(slices.Clone(w.gaps[table]), func(g connector.ReadGap) bool { return g.Start.IsZero() }))
}

// addOpen adds gaps to table's open ones, listing no period twice: gaps
// replace the open ones they cover, and one an open one covers adds nothing.
func (r *run) addOpen(table string, gaps []connector.ReadGap) {
	open := slices.DeleteFunc(slices.Clone(r.open[table]), func(g connector.ReadGap) bool { return gapCovered(g, gaps) })
	added := slices.DeleteFunc(slices.Clone(gaps), func(g connector.ReadGap) bool { return gapCovered(g, open) })
	r.setOpen(table, append(open, added...))
}

// gapCovered reports whether gaps together span gap's period, or, when it
// names none, whether one of them names none either.
func gapCovered(gap connector.ReadGap, gaps []connector.ReadGap) bool {
	if gap.Start.IsZero() {
		return slices.ContainsFunc(gaps, func(g connector.ReadGap) bool { return g.Start.IsZero() })
	}
	to := gap.Start
	for _, g := range slices.SortedFunc(slices.Values(gaps), func(a, b connector.ReadGap) int { return a.Start.Compare(b.Start) }) {
		if !g.Start.IsZero() && !g.Start.After(to) && g.End.After(to) {
			to = g.End
		}
	}
	return !to.Before(gap.End)
}

func (r *run) setOpen(table string, gaps []connector.ReadGap) {
	if len(gaps) == 0 {
		delete(r.open, table)
		return
	}
	r.open[table] = gaps
}

// checkpointOpen stores the open gaps before the sync's cursor is, so a
// retry that keeps a table this attempt wrote still knows them.
func (r *run) checkpointOpen(ctx context.Context) error {
	next := connector.KeepOpenGaps(r.prior, r.open)
	if err := r.s.DB.UpdateConnectorCursor(ctx, r.sync.ConnectorID, r.generation, next, r.sync.ID, leaseOwner(r.sync)); err != nil {
		return published(err, "checkpoint the open gaps")
	}
	r.prior = next
	return nil
}
