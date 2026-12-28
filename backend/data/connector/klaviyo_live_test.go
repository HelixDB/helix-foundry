package connector

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// klaviyoLiveAccount is FOUNDRY_LIVE_KLAVIYO's JSON: a Read-Only private
// key of a test account, the least rows each seeded table holds, and the
// seeded segments and event metrics to choose. write_key, a key with
// Profiles write access, lets the syncer's TestKlaviyoLiveSyncs edit a
// profile.
type klaviyoLiveAccount struct {
	Key     string         `json:"key"`
	Seeded  map[string]int `json:"seeded"`
	Details struct {
		SegmentIDs     []string `json:"segment_ids"`
		EventMetricIDs []string `json:"event_metric_ids"`
		HistoryStart   string   `json:"history_start"`
	} `json:"seeded_details"`
}

// TestKlaviyoLive tests, discovers, reads every table of and follows the
// real account of FOUNDRY_LIVE_KLAVIYO, paging a few rows at a time, so
// the filters, includes, reports and links Klaviyo serves are the ones
// the fakes assume.
func TestKlaviyoLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_KLAVIYO")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_KLAVIYO is not set")
	}
	var account klaviyoLiveAccount
	if err := json.Unmarshal([]byte(raw), &account); err != nil || account.Key == "" {
		t.Fatalf("FOUNDRY_LIVE_KLAVIYO: %v (a key is needed)", err)
	}
	saved := klaviyoPageCap
	klaviyoPageCap = 5
	t.Cleanup(func() { klaviyoPageCap = saved })
	ctx := context.Background()
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "klaviyo").(*klaviyoKind)
	history := account.Details.HistoryStart
	if history == "" {
		history = time.Now().UTC().AddDate(0, 0, -90).Format(time.DateOnly)
	}
	settings, err := k.Prepare(Source{Secret: account.Key, Settings: encodeJSON(map[string]any{"history_start": history,
		"segment_ids": account.Details.SegmentIDs, "event_metric_ids": account.Details.EventMetricIDs})})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	d, err := k.Discover(ctx, Source{Secret: account.Key, Settings: settings})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	t.Logf("%d tables, unavailable %v, settings %s", len(d.Tables), d.Unavailable, d.Settings)
	if len(d.Unavailable) > 0 && (len(account.Details.SegmentIDs) > 0 || len(d.Unavailable) > 1 || d.Unavailable[0].Name != "segment_members") {
		t.Errorf("unavailable = %v, want none with a Read-Only key", d.Unavailable)
	}
	for _, table := range d.Tables {
		if least := account.Seeded[table.Name]; table.Preview != nil && len(table.Preview) < min(least, klaviyoPreviewRows) {
			t.Errorf("%s: %d preview rows, want %d", table.Name, len(table.Preview), min(least, klaviyoPreviewRows))
		}
	}
	if d.Settings != nil {
		settings = d.Settings
	}
	src := Source{Secret: account.Key, Settings: settings}
	for _, table := range d.Tables {
		t.Run("reads "+table.Name, func(t *testing.T) {
			sink := &rowSink{}
			if _, err := k.Sync(ctx, src, Table{Name: table.Name}, sink); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: %d rows", table.Name, len(sink.rows))
			if least := account.Seeded[table.Name]; len(sink.rows) < least {
				t.Errorf("%s: %d rows, want at least %d", table.Name, len(sink.rows), least)
			}
		})
	}
	// A month's count of the conversion metric, across every message and
	// none, is the count of its days: count adds up, as uniques don't.
	t.Run("the monthly conversions by message add up to the metric's days", func(t *testing.T) {
		var s KlaviyoSettings
		if err := json.Unmarshal(settings, &s); err != nil || s.ConversionMetricID == "" {
			t.Skipf("no conversion metric: %s", settings)
		}
		read := func(table string) []map[string]any {
			sink := &rowSink{}
			if _, err := k.Sync(ctx, src, Table{Name: table}, sink); err != nil {
				t.Fatal(err)
			}
			return sink.rows
		}
		days, months := map[string]float64{}, map[string]float64{}
		for _, row := range read("metric_daily") {
			if row["metric_id"] == s.ConversionMetricID {
				days[klaviyoText(row["date"])[:7]] += row["count"].(float64)
			}
		}
		monthly := read("metric_message_monthly")
		for _, row := range monthly {
			if row["metric_id"] == s.ConversionMetricID {
				if row["grouping"] != "$attributed_message" {
					t.Fatalf("conversion row = %v", row)
				}
				months[klaviyoText(row["month"])] += row["count"].(float64)
			}
		}
		first := max(klaviyoFirstMonth(s.start()).Format("2006-01"), time.Now().UTC().AddDate(0, 1-klaviyoMessageMonths, 0).Format("2006-01"))
		for month, n := range days {
			if month >= first && months[month] != n {
				t.Errorf("%s: %v conversions by message, %v by day", month, months[month], n)
			}
		}
		if len(months) == 0 && len(days) > 0 {
			t.Errorf("no monthly rows of %s, %d days", s.ConversionMetricID, len(days))
		}
		for _, row := range read("metric_channel_daily") {
			if klaviyoText(row["channel"]) == "" {
				t.Errorf("a channel row of no channel: %v", row)
			}
		}
	})
	t.Run("follows changes", func(t *testing.T) {
		var followed []Table
		for _, table := range d.Tables {
			if k.Capture(src, table.Name) == CaptureCursor {
				followed = append(followed, Table{Name: table.Name})
			}
		}
		start, err := k.Start(ctx, src, followed)
		if err != nil {
			t.Fatal(err)
		}
		var cursor klaviyoCursor
		if err := json.Unmarshal(start.Cursor, &cursor); err != nil {
			t.Fatal(err)
		}
		// From a day back, so the read has something to bring.
		for name := range cursor.Tables {
			cursor.Tables[name] = cursor.Tables[name].Add(-24 * time.Hour)
		}
		w := &klaviyoChanges{}
		if _, err := k.Changes(ctx, src, followed, encodeJSON(cursor), w); err != nil {
			t.Fatal(err)
		}
		t.Logf("%d calls", len(w.calls))
	})
}
