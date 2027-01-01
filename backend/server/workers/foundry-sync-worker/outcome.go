package foundrysyncworker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/syncer"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// outcome decides what an attempt leaves behind: done, retried after a
// backoff that doubles from a minute (or once the rate limit that refused
// it lifts), or failed for good, and with a terminal one the connector's
// next scheduled sync.
//
// A pushed connector (an event source, every sync of which is origin
// events, or a Slack connection through Helix's Slack app, whose syncs are
// the scheduler's or a settings change's) has no interval: it syncs when
// its data arrives, an arrival scheduling a sync when none is. After a
// sync, one whose tables failed alone too, it syncs again by what waits
// beyond its cursor: with nothing, it keeps what a send scheduled; with
// less than one read takes, it syncs after the spacing; with more, at once. The spacing grows
// with its table's rows, since each merge rewrites the table. Giving up on
// an outage tries again after the spacing too, by the rows its table held
// as the sync began or published since, whichever is more (a table only
// grows), so a merge that keeps failing part way runs no more often than
// one that succeeds.
func (t *Task) outcome(ctx context.Context, sync *model.ConnectorSync, result syncer.Result, err error) model.ConnectorSyncOutcome {
	outcome := t.syncOutcome(ctx, sync, result, err)
	if outcome.RetryAt == nil && len(result.Gaps) > 0 {
		// A sync that succeeded says so too: its source gave nothing about them.
		if outcome.Error != "" {
			outcome.Error += "\n"
		}
		outcome.Error += strings.Join(result.Gaps, "\n")
	}
	// A windowed sync is beside the schedule: it neither moves nor pauses
	// it. A connector with no schedule of its own gets none.
	if sync.WindowStart != "" && outcome.RetryAt == nil {
		outcome.Schedule = nil
		if t.next(result) != nil {
			outcome.Schedule = &model.ConnectorScheduleOutcome{Pushed: model.ScheduleRestore{}}
		}
	}
	return outcome
}

func (t *Task) syncOutcome(ctx context.Context, sync *model.ConnectorSync, result syncer.Result, err error) model.ConnectorSyncOutcome {
	rows := result.Rows
	if err == nil {
		outcome := model.ConnectorSyncOutcome{Status: model.ConnectorSyncSucceeded, RowsSynced: &rows, Mode: result.Mode,
			Settled: result.Settled}
		if result.Pushed == nil {
			outcome.Schedule = &model.ConnectorScheduleOutcome{NextSyncAt: t.next(result), Every: result.SyncEverySeconds,
				Generation: result.AccountGeneration}
		} else {
			outcome.Schedule = t.pushedNext(result.Pushed)
		}
		return outcome
	}
	var failure *syncer.Failure
	if !errors.As(err, &failure) {
		failure = &syncer.Failure{Message: "the sync failed; Helix will retry", Err: err}
	}
	log.From(ctx).Warn("connector sync attempt failed", "sync", sync.ID, "connector", sync.ConnectorID,
		"attempt", sync.Attempts, "permanent", failure.Permanent, "err", err)
	// A sync whose tables failed alone published the rest; a retry would
	// fail those tables again.
	if !failure.Permanent && !failure.TablesFailed && sync.Attempts < t.cfg.MaxAttempts {
		retryAt := t.now().Add(time.Minute << (sync.Attempts - 1))
		// A rate limit refuses every attempt until it lifts, so the retry waits for it.
		var limit *connector.RateLimitError
		if errors.As(err, &limit) && limit.Until.After(retryAt) {
			retryAt = limit.Until
			if latest := t.now().Add(maxRateLimitWait); retryAt.After(latest) {
				retryAt = latest
			}
		}
		return model.ConnectorSyncOutcome{RetryAt: &retryAt, Error: failure.Message}
	}
	message := failure.Message
	gaveUp := fmt.Sprintf("%s (gave up after %d attempts)", failure.Message, sync.Attempts)
	if failure.TablesFailed {
		gaveUp = failure.Message
	}
	var schedule *model.ConnectorScheduleOutcome
	switch {
	case failure.NotOffered:
		// The operator offering the kind again is the fix, and nothing tells the schedule; it checks back daily.
		day := t.now().Add(24 * time.Hour)
		schedule = &model.ConnectorScheduleOutcome{NextSyncAt: &day, Paused: message, Every: result.SyncEverySeconds,
			Generation: result.AccountGeneration}
	case failure.Permanent:
		// The same refusal comes back every time until the owner changes something.
		schedule = &model.ConnectorScheduleOutcome{Paused: message, Every: result.SyncEverySeconds, Generation: result.AccountGeneration}
	case failure.TablesFailed && result.Pushed != nil:
		// The rest published and the cursor moved on, so what waits beyond
		// it decides, as after a success: a table that fails alone again
		// waits for arrivals rather than syncing every spacing.
		schedule = t.pushedNext(result.Pushed)
	case sync.Origin == model.ConnectorSyncEvents || result.PushedConnector:
		// Arrivals schedule a sync only when none is due: the plan's
		// interval would hold back what they buffer until then.
		message = gaveUp
		schedule = &model.ConnectorScheduleOutcome{Pushed: model.PushedNotBefore{At: t.now().Add(t.spacing.For(max(result.StoredRows, rows)))}}
	default:
		message = gaveUp
		schedule = &model.ConnectorScheduleOutcome{NextSyncAt: t.next(result), Every: result.SyncEverySeconds,
			Generation: result.AccountGeneration}
	}
	return model.ConnectorSyncOutcome{Status: model.ConnectorSyncFailed, Error: message, RowsSynced: &rows, Mode: result.Mode, Schedule: schedule,
		Settled: result.Settled}
}

// pushedNext schedules a pushed connector by what waits beyond the cursor
// its sync stored: with nothing, it keeps what a send scheduled; with more
// than one read takes, it syncs at once; else after the spacing.
func (t *Task) pushedNext(pushed *syncer.PushedResult) *model.ConnectorScheduleOutcome {
	switch pushed.Backlog {
	case connector.BacklogNone:
		return &model.ConnectorScheduleOutcome{Pushed: model.PushedKeep{}}
	case connector.BacklogMore:
		return &model.ConnectorScheduleOutcome{Pushed: model.PushedAt{At: t.now()}}
	default: // BacklogSome, and any value it may gain: a sync after the spacing strands no piece
		return &model.ConnectorScheduleOutcome{Pushed: model.PushedNotBefore{At: t.now().Add(t.spacing.For(pushed.Rows))}}
	}
}

// next is when the connector syncs again: the plan's interval or the owner's
// longer one, never below the plan's shortest or the kind's own floor,
// stretched by up to 5% so connectors created together spread out. Nil means
// manual only.
func (t *Task) next(result syncer.Result) *time.Time {
	rules, choice := foundryplan.SyncRules{Every: unscheduledRetry}, result.SyncEverySeconds
	if result.Plan != nil {
		rules = result.Plan.Sync
	} else if choice != nil && *choice > 0 {
		// Stopped before reading the plan: an hour, whatever the owner chose.
		choice = nil
	}
	every, ok := rules.Interval(choice, result.MinEvery)
	if !ok {
		return nil
	}
	at := t.now().Add(every + time.Duration(t.jitter()*0.05*float64(every)))
	return &at
}
