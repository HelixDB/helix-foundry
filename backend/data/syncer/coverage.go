package syncer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// askedDays are the days a read asked its source for every row of
// (connector.CoverageWriter, connector.CoverageChangeWriter). kept is the
// first earlier day whose stored rows a full read left in place, zero for
// all of them.
type askedDays struct{ from, through, kept time.Time }

// whole is the whole calendar days of a, YYYY-MM-DD, asked at now: a
// day asked for only in part, at its start, is none of them, and a day still
// to come never is. Nil when no day is left.
func (a *askedDays) whole(now time.Time) *model.CoveredDays {
	if a == nil {
		return nil
	}
	from, through := a.from, a.through
	if today := now.In(through.Location()); through.After(today) {
		through = today
	}
	first := dayOf(from)
	if from.Hour()+from.Minute()+from.Second()+from.Nanosecond() > 0 {
		first = dayAfter(first)
	}
	if last := dayOf(through); first <= last {
		return &model.CoveredDays{From: first, Through: last}
	}
	return nil
}

func dayOf(at time.Time) string { return at.Format(time.DateOnly) }

// dayAfter is the day after day; "" of a day that doesn't parse, which no
// stored one touches.
func dayAfter(day string) string {
	at, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return ""
	}
	return dayOf(at.AddDate(0, 0, 1))
}

// fullCoverage is what a full read just made says of its snapshot: the days
// it asked for, longer by the earlier ones prev covered where the read left
// their stored rows in place under the same settings, and the periods its
// source counts more rows of. A read whose source couldn't be counted that
// gave prev's rows again (same) leaves prev's.
func (r *run) fullCoverage(prev *model.ConnectorTable, pw *passWriter, same bool) model.TableCoverage {
	c := model.TableCoverage{Days: pw.asked.whole(r.s.now()), Short: pw.missing}
	if same && pw.uncounted && len(c.Short) == 0 {
		c.Short = prev.Coverage.Short
	}
	if c.Days == nil {
		return c
	}
	settings := sha256.Sum256(r.src.Settings)
	c.Days.Settings = hex.EncodeToString(settings[:8])
	if !pw.keptStored || prev.Coverage.Days == nil {
		return c
	}
	was := prev.Coverage.Days
	kept := ""
	if !pw.asked.kept.IsZero() {
		kept = dayOf(pw.asked.kept)
	}
	if was.Settings == c.Days.Settings && c.Days.From <= dayAfter(was.Through) {
		c.Days.From = min(c.Days.From, max(was.From, kept))
	}
	return c
}

// extend is what is known of a snapshot covering c once a read of changes
// asked for more days: longer only where those touch the days it covers, so
// no day between is claimed. A snapshot of unknown days stays unknown.
func extend(c model.TableCoverage, asked *askedDays, now time.Time) model.TableCoverage {
	days := asked.whole(now)
	if days == nil || c.Days == nil || days.From > dayAfter(c.Days.Through) || c.Days.From > dayAfter(days.Through) {
		return c
	}
	longer := *c.Days
	longer.From, longer.Through = min(longer.From, days.From), max(longer.Through, days.Through)
	c.Days = &longer
	return c
}

// cover records coverage of a stored table whose snapshot stays.
func (r *run) cover(ctx context.Context, t *model.ConnectorTable, coverage model.TableCoverage) error {
	if reflect.DeepEqual(t.Coverage, coverage) {
		return nil
	}
	t.Coverage = coverage
	if err := r.s.DB.SetConnectorTableCoverage(ctx, t, r.sync.ID, leaseOwner(r.sync)); err != nil {
		return published(err, "record the days of table "+t.TableName)
	}
	return nil
}
