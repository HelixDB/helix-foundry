package connector

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

// m365TeamsFollowed are the Teams tables a change read follows: a
// channel's threads, which Graph lists by their last post, newest first. The
// teams, channels and members are listed with no "changed since" filter,
// so every sync reads them in full.
var m365TeamsFollowed = []string{"messages", "channel_days"}

// m365TeamsCascades is the most DeleteWheres a Teams change read writes, a
// channel day's messages or a channel's rows each, since the merge checks
// every stored row against each; past it, the read resets the tables,
// which the syncer reads in full in the same sync. Tests lower it.
var m365TeamsCascades = 64

// m365TeamsCursor is where the next change read of the Teams tables
// begins, as the read before it left them.
type m365TeamsCursor struct {
	// Since is when that read began, ChangeOverlap ago: a thread changed
	// from it on (a message or reply sent, edited or deleted) is read again,
	// when the listing reaches it (teamsChanges).
	Since time.Time `json:"since"`
	// Today is the UTC day it ran on: the days from it on had no document,
	// so the next read reads them again to write the ones now over.
	Today string `json:"today"`
	// Channels are those whose messages it read, sorted.
	Channels []string `json:"channels"`
}

// startTeams is the cursor a full read of the Teams tables begins from:
// now, and the channels whose messages the app may read (covered).
func (c *m365Client) startTeams(ctx context.Context) (*m365TeamsCursor, error) {
	l, err := c.teamsListing(ctx)
	switch {
	case err != nil:
		return nil, err
	case l.why != "":
		return nil, refused(nil, "the app can't list the teams: %s; grant it with admin consent", l.why)
	}
	p := c.teamsPass(nil, noDocuments{})
	channels, err := c.covered(ctx, l.channels)
	if err != nil {
		return nil, err
	}
	return &m365TeamsCursor{Since: p.started, Today: p.today, Channels: channels}, nil
}

// m365Upserts is a change read's RowWriter of one table: each row upserted.
type m365Upserts struct {
	w     ChangeWriter
	table string
}

func (u m365Upserts) Write(row map[string]any) error { return u.w.Upsert(u.table, row) }
func (u m365Upserts) WriteJSON(row []byte) error     { return u.w.UpsertJSON(u.table, row) }

// teamsChanges reads each channel's threads again, by their last post,
// newest first, back to the cursor's day, and further back to the day of the
// oldest thread changed since the cursor (a reply to an old thread moves
// it up), so every thread started on a day it rewrites is read: a quiet
// channel costs one page. Each day a changed thread was started on loses
// its message rows, one DeleteWhere, and is written again as the channel
// lists it now; a day left with no message loses its row, and the syncer
// its document. The days from the cursor's day on that are now over get
// their documents, as a full read writes them, with no cap. A channel the
// app no longer reads, or gone, loses its rows.
//
// The read resets both tables, which the syncer reads in full in the same
// sync, for a channel the cursor doesn't list (the app added to it, or a
// new channel: a full read offers its days under the stream's cap), and
// past m365TeamsCascades DeleteWheres.
//
// Invisible here, until the daily reconcile reads in full: a thread Graph
// stops listing rather than marking deleted; an edit or a deletion in a
// thread listed past the page where the read stops, since neither moves a
// thread up as a reply does (threads); and the days that leave the window,
// whose rows stay until then.
func (c *m365Client) teamsChanges(ctx context.Context, prev m365TeamsCursor, tables []Table, w ChangeWriter) (*m365TeamsCursor, error) {
	prevDay, err := time.Parse(time.DateOnly, prev.Today)
	if err != nil || prev.Since.IsZero() {
		return nil, fmt.Errorf("decode the microsoft365 teams cursor's day %q: %w", prev.Today, ErrCursorExpired)
	}
	rows := map[string]RowWriter{}
	for _, t := range tables {
		if slices.Contains(m365TeamsFollowed, t.Name) {
			rows[t.Name] = m365Upserts{w: w, table: t.Name}
		}
	}
	l, err := c.teamsListing(ctx)
	switch {
	case err != nil:
		return nil, err
	case l.why != "":
		return nil, refused(nil, "the app can't list the teams: %s; grant it with admin consent", l.why)
	}
	p := c.teamsPass(rows, w)
	next := &m365TeamsCursor{Since: p.started, Today: p.today, Channels: []string{}}
	from := prevDay
	if prev.Since.Before(from) {
		from = prev.Since
	}
	if from.Before(p.window) {
		from = p.window
	}
	type channelRead struct {
		days               map[string]*m365TeamsDay
		changed, documents map[string]bool
	}
	reads := map[string]channelRead{}
	reset := ""
	for i, ch := range l.channels {
		if !slices.Contains(prev.Channels, ch.ID) {
			ok := ch.standard()
			if !ok {
				if ok, err = c.readable(ctx, ch); err != nil {
					return nil, err
				}
			}
			if !ok {
				continue
			}
			reset = "the app reads the messages of a channel it did not"
			covered, err := c.covered(ctx, l.channels[i:])
			if err != nil {
				return nil, err
			}
			next.Channels = append(next.Channels, covered...)
			break
		}
		need := from
		changed := map[string]bool{}
		days, err := p.read(ctx, ch, func() time.Time { return need }, func(t m365Thread) {
			if t.changed.Before(prev.Since) || t.at.Before(p.window) {
				return
			}
			changed[t.day()] = true
			if midnight := t.at.UTC().Truncate(24 * time.Hour); midnight.Before(need) {
				need = midnight
			}
		})
		switch {
		case errors.Is(err, errM365Denied), errors.Is(err, errM365Gone):
			continue
		case err != nil:
			return nil, err
		}
		next.Channels = append(next.Channels, ch.ID)
		documents := map[string]bool{}
		for day := range days {
			if day >= prev.Today && day < p.today {
				documents[day] = true
			}
		}
		reads[ch.ID] = channelRead{days: days, changed: changed, documents: documents}
	}
	slices.Sort(next.Channels)
	gone := slices.DeleteFunc(slices.Clone(prev.Channels), func(id string) bool { return slices.Contains(next.Channels, id) })
	cascades := len(gone) * len(rows)
	if rows["messages"] != nil {
		for _, r := range reads {
			cascades += len(r.changed)
		}
	}
	if reset == "" && cascades > m365TeamsCascades {
		reset = fmt.Sprintf("%d channels or days changed", cascades)
	}
	if reset != "" {
		for _, t := range slices.Sorted(maps.Keys(rows)) {
			w.Reset(t, reset)
		}
		return next, nil
	}
	for _, id := range gone {
		for _, t := range slices.Sorted(maps.Keys(rows)) {
			if err := w.DeleteWhere(t, "channel_id", id); err != nil {
				return nil, err
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(reads)) {
		r := reads[id]
		for _, day := range slices.Sorted(maps.Keys(r.changed)) {
			if rows["messages"] != nil {
				if err := w.DeleteWhere("messages", "channel_day_id", m365DayID(id, day)); err != nil {
					return nil, err
				}
			}
			d := r.days[day]
			if d == nil || d.row() == nil {
				if rows["channel_days"] != nil {
					if err := w.Delete("channel_days", map[string]any{"channel_day_id": m365DayID(id, day)}); err != nil {
						return nil, err
					}
				}
				continue
			}
			if err := p.day(d); err != nil {
				return nil, err
			}
		}
		for _, day := range slices.Sorted(maps.Keys(r.documents)) {
			if !r.changed[day] {
				p.note(r.days[day])
			}
		}
	}
	return next, p.offer(ctx)
}
