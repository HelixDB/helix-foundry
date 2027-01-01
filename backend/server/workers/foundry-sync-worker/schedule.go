package foundrysyncworker

import (
	"context"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// goOnMicros is the AI a workspace needs left before a load its allowance
// stopped goes on: an Extract's first grant (the graph worker's
// extractGrantMicros). On less, a load would stop at its first document and
// be queued again at every poll. An allowance under twice that needs half.
const goOnMicros = 2_000_000

// schedule queues a sync for every connector whose time has come.
func (t *Task) schedule(ctx context.Context) {
	for ctx.Err() == nil {
		n, err := t.queue.QueueDueConnectorSyncs(ctx, t.cfg.ScheduleBatch, t.spacing.After)
		if err != nil {
			log.From(ctx).Error("queue scheduled connector syncs failed", "err", err)
			return
		}
		syncScheduled.Add(float64(n))
		if n < t.cfg.ScheduleBatch {
			return
		}
	}
}

// refresh queues a refresh load for every ontology whose refresh is due and
// can run now; one with a live job stays owed. A spent month holds none
// back: a refresh with nothing to spend replays its documents at $0.
func (t *Task) refresh(ctx context.Context) {
	// A refresh held back by a live job stays due; paging past it keeps a
	// page of those from starving every one after them.
	var afterDue time.Time
	var afterID string
	for ctx.Err() == nil {
		due, err := t.queue.ListDueFoundryRefreshes(ctx, afterDue, afterID, t.cfg.ScheduleBatch)
		if err != nil {
			log.From(ctx).Error("list due foundry refreshes failed", "err", err)
			return
		}
		for _, o := range due {
			job := &model.FoundryGraphJob{ID: id.New()}
			if t.deps.Cfg.Foundry.Graph.Apply {
				job.Kind = model.FoundryGraphJobApply
			}
			queued, err := t.queue.QueueFoundryRefresh(ctx, o.WorkspaceID, o.ID, job)
			if err != nil {
				log.From(ctx).Warn("queue foundry refresh failed", "ontology", o.ID, "err", err)
				continue
			}
			if queued {
				refreshesQueued.Inc()
			}
		}
		if len(due) < t.cfg.ScheduleBatch {
			return
		}
		last := due[len(due)-1]
		afterDue, afterID = *last.RefreshDueAt, last.ID
	}
}

// reread queues a re-read of each current load's documents the model left
// unread for a reason that passes on its own (ai.RereadFailures: the
// provider's quota or account, or a busy provider) once it is due:
// 15 minutes after the job that left them, then twice as long after each
// re-read that left some still unread, up to 6 hours, for about a week
// (model.FoundryLoadUnread.RereadAt). An ontology with a live job waits for
// its end; a month whose budget for work no one started is spent waits for
// the next, and a workspace whose AI is used up until there is more. Choosing this over a "read again" action a person takes: the
// failure is the provider's, which no owner fixes on Helix's key, a
// re-read the model refuses again costs nothing, and a person may never
// notice (the loads of 2026-11-14 sat unread for days).
func (t *Task) reread(ctx context.Context) {
	classes := ai.RereadFailures()
	afterID := ""
	for ctx.Err() == nil {
		owed, err := t.queue.ListFoundryRereads(ctx, classes, afterID, t.cfg.ScheduleBatch)
		if err != nil {
			log.From(ctx).Error("list foundry re-reads failed", "err", err)
			return
		}
		for _, o := range owed {
			if standing, err := t.meter.NewWork(ctx, t.models, o.WorkspaceID); err != nil || standing != nil && standing.UsedUp != nil {
				if err != nil {
					log.From(ctx).Warn("read the workspace's ai allowance failed", "workspace", o.WorkspaceID, "err", err)
				}
				continue
			}
			queued, err := t.queue.QueueFoundryReread(ctx, o.WorkspaceID, o.ID, classes, &model.FoundryGraphJob{ID: id.New()},
				t.deps.Cfg.FoundryAt(t.now()).Graph.MonthBudget(t.now()), t.now())
			if err != nil {
				log.From(ctx).Warn("queue foundry re-read failed", "ontology", o.ID, "err", err)
				continue
			}
			if queued {
				rereadsQueued.Inc()
				log.From(ctx).Info("queued a re-read of documents the model left unread", "ontology", o.ID, "load", *o.CurrentLoadID)
			}
		}
		if len(owed) < t.cfg.ScheduleBatch {
			return
		}
		afterID = owed[len(owed)-1].ID
	}
}

// goOn goes on with each load the workspace's AI allowance stopped once there
// is AI to spend again: the allowance started over, the plan now includes
// more, or new work runs on a key of the workspace's own. Nobody presses
// anything for it. An ontology with a live job waits for its end.
func (t *Task) goOn(ctx context.Context) {
	afterID := ""
	for ctx.Err() == nil {
		waiting, err := t.queue.ListFoundryAllowanceWaits(ctx, afterID, t.cfg.ScheduleBatch)
		if err != nil {
			log.From(ctx).Error("list foundry loads waiting for the ai allowance failed", "err", err)
			return
		}
		for _, o := range waiting {
			standing, err := t.meter.NewWork(ctx, t.models, o.WorkspaceID)
			if err != nil {
				log.From(ctx).Warn("read the workspace's ai allowance failed", "workspace", o.WorkspaceID, "err", err)
				continue
			}
			if standing != nil && standing.Allowance.Micros-standing.SpentMicros < min(goOnMicros, standing.Allowance.Micros/2) {
				continue
			}
			queued, err := t.queue.QueueFoundryAllowanceWake(ctx, o.WorkspaceID, o.ID, id.New(), t.deps.Cfg.FoundryAt(t.now()).Graph.MonthBudget(t.now()))
			if err != nil {
				log.From(ctx).Warn("go on with a foundry load failed", "ontology", o.ID, "err", err)
				continue
			}
			if queued {
				allowanceWakes.Inc()
				log.From(ctx).Info("went on with a load the workspace's ai allowance had stopped", "ontology", o.ID)
			}
		}
		if len(waiting) < t.cfg.ScheduleBatch {
			return
		}
		afterID = waiting[len(waiting)-1].ID
	}
}
