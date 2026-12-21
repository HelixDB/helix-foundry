package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// klaviyoWhole are the tables read in full on every sync: small, and
// Klaviyo filters them by a change only after a point it doesn't keep for
// deletes either, or (coupons and their codes) by no change at all.
var klaviyoWhole = []string{"account", "lists", "segments", "metrics", "coupons", "coupon_codes"}

// klaviyoReportTables are the Reporting API's tables, which a change read
// reads again at most every klaviyoReportEvery: an account has 225 of
// those reports a day, shared with its other integrations.
var klaviyoReportTables = []string{"campaign_message_stats", "flow_message_daily", "segment_daily"}

// klaviyoCursor is where each followed table's next change read begins
// (a report table's: when it was last read), the account it was taken in,
// and the settings it was taken with: another history start, or other
// event or conversion metrics, change what every table holds, and other
// segments what their two tables hold.
type klaviyoCursor struct {
	Account      string               `json:"account"`
	HistoryStart string               `json:"history_start"`
	EventMetrics []string             `json:"event_metrics"`
	Conversion   string               `json:"conversion"`
	Segments     []string             `json:"segments"`
	Tables       map[string]time.Time `json:"tables"`
}

func klaviyoCursorOf(account string, s KlaviyoSettings) klaviyoCursor {
	return klaviyoCursor{Account: account, HistoryStart: s.HistoryStart, EventMetrics: s.EventMetricIDs,
		Conversion: s.ConversionMetricID, Segments: s.SegmentIDs, Tables: map[string]time.Time{}}
}

// Capture follows every table but klaviyoWhole's.
func (k *klaviyoKind) Capture(_ Source, table string) Capture {
	if slices.Contains(klaviyoWhole, table) {
		return CaptureFull
	}
	return CaptureCursor
}

// Start takes the cursor before the full read lists anything, in the
// account the key reads now.
func (k *klaviyoKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	since := timeCursor(klaviyoNow())
	s, err := klaviyoSettingsOf(src.Settings)
	if err != nil {
		return Start{}, err
	}
	acct, err := k.client(src).account(ctx)
	if err != nil {
		return Start{}, err
	}
	cursor := klaviyoCursorOf(acct.ID, s)
	for _, t := range tables {
		cursor.Tables[t.Name] = since
	}
	return Start{Cursor: encodeJSON(cursor)}, nil
}

// Changes upserts what changed since each table's cursor: profiles updated
// or newly suppressed, members who joined a list or a chosen segment,
// campaigns, campaign messages and flows updated (each with its audiences,
// variations, or actions and messages, which replace those stored), and,
// read again, the last 30 days of the chosen metrics' events and of every
// metric's daily aggregates (by attributed channel too), and the monthly
// aggregates by message from the first of the month 30 days back. A Reporting API table is read again for its
// last 30 days once klaviyoReportEvery has passed since it was last read,
// and left as it is otherwise.
//
// Klaviyo lists no deletes: a deleted profile, campaign, flow or action,
// and a member who left, stays until the next full read. A table the
// cursor has no time for is reset and read in full, and so are both
// segment tables when the segments chosen changed; a cursor of another
// account, history start or event or conversion metric is expired.
func (k *klaviyoKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	now := klaviyoNow().UTC()
	next := timeCursor(now)
	s, err := klaviyoSettingsOf(src.Settings)
	if err != nil {
		return nil, err
	}
	var prev klaviyoCursor
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("decode klaviyo change cursor: %w", ErrCursorExpired)
	}
	c := k.client(src)
	acct, err := c.account(ctx)
	if err != nil {
		return nil, err
	}
	if prev.Account != acct.ID || prev.HistoryStart != s.HistoryStart || !slices.Equal(prev.EventMetrics, s.EventMetricIDs) ||
		prev.Conversion != s.ConversionMetricID {
		return nil, fmt.Errorf("klaviyo change cursor of another account or settings: %w", ErrCursorExpired)
	}
	out := klaviyoCursorOf(acct.ID, s)
	r := klaviyoRead{c: c, s: s, now: now, write: map[string]func(map[string]any) error{}, changes: w}
	since := map[string]time.Time{}
	for _, t := range tables {
		at, ok := prev.Tables[t.Name]
		segments := t.Name == "segment_members" || t.Name == "segment_daily"
		out.Tables[t.Name] = next
		switch {
		case !ok:
			w.Reset(t.Name, "the table has no change cursor yet")
		case segments && !slices.Equal(prev.Segments, s.SegmentIDs):
			w.Reset(t.Name, "the segments chosen changed")
		case slices.Contains(klaviyoReportTables, t.Name) && now.Sub(at) < klaviyoReportEvery:
			out.Tables[t.Name] = at
		default:
			name := t.Name
			r.write[name] = func(row map[string]any) error { return w.Upsert(name, row) }
			since[name] = at
		}
	}
	// earliest is the earliest cursor of the tables a listing writes.
	earliest := func(tables ...string) string {
		var first time.Time
		for _, t := range tables {
			if at, ok := since[t]; ok && (first.IsZero() || at.Before(first)) {
				first = at
			}
		}
		return klaviyoTime(first)
	}
	// The last 30 days, never before the history start.
	recent := now.AddDate(0, 0, -klaviyoRecent)
	if start := s.start(); start.After(recent) {
		recent = start
	}
	steps := []struct {
		tables []string
		read   func() error
	}{
		{[]string{"profiles"}, func() error { return r.changedProfiles(ctx, since["profiles"]) }},
		{[]string{"list_members"}, func() error { return r.listMembers(ctx, since["list_members"]) }},
		{[]string{"segment_members"}, func() error { return r.segmentMembers(ctx, since["segment_members"]) }},
		{[]string{"campaigns", "campaign_audiences"}, func() error {
			return r.campaigns(ctx, "greater-than(updated_at,"+earliest("campaigns", "campaign_audiences")+")", true)
		}},
		{[]string{"campaign_messages", "campaign_variations"}, func() error {
			return r.campaignMessages(ctx, "greater-than(updated,"+earliest("campaign_messages", "campaign_variations")+")", true)
		}},
		{[]string{"flows", "flow_actions", "flow_messages"}, func() error {
			return r.flows(ctx, "greater-than(updated,"+earliest("flows", "flow_actions", "flow_messages")+")", true)
		}},
		{[]string{"events"}, func() error { return r.events(ctx, recent, false) }},
		{[]string{"metric_daily"}, func() error { return r.metricDaily(ctx, recent) }},
		{[]string{"metric_channel_daily"}, func() error { return r.metricChannelDaily(ctx, recent) }},
		{[]string{"metric_message_monthly"}, func() error {
			month := klaviyoMonthOf(recent)
			if first := klaviyoFirstMonth(s.start()); first.After(month) {
				month = first
			}
			return r.messageMonthly(ctx, month)
		}},
		{[]string{"campaign_message_stats"}, func() error { return r.campaignStats(ctx, recent) }},
		{[]string{"flow_message_daily"}, func() error { return r.flowDaily(ctx, recent) }},
		{[]string{"segment_daily"}, func() error { return r.segmentDaily(ctx, recent) }},
	}
	for _, step := range steps {
		if !slices.ContainsFunc(step.tables, func(t string) bool { return r.write[t] != nil }) {
			continue
		}
		if err := step.read(); err != nil {
			return nil, err
		}
	}
	return encodeJSON(out), nil
}

// changedProfiles writes the profiles updated after since, then those
// whose email was suppressed after it: Klaviyo doesn't say a consent
// change moves a profile's updated time.
func (r klaviyoRead) changedProfiles(ctx context.Context, since time.Time) error {
	write := func(row map[string]any) error { return r.put("profiles", row) }
	for _, field := range []string{"updated", "subscriptions.email.marketing.suppression.timestamp"} {
		if err := r.c.profiles(ctx, r.s, "greater-than("+field+","+klaviyoTime(since)+")", write); err != nil {
			return err
		}
	}
	return nil
}
