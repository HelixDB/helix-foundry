package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"
)

// metaAdsDailyTable is the report without a breakdown, the one whose days
// without delivery aren't stored (metaAdsNothing).
const metaAdsDailyTable = "ad_insights_daily"

// metaAdsSink is where report's rows go.
type metaAdsSink struct {
	write func(map[string]any) error
	// nothing takes the row of an ad's day with nothing in it
	// (metaAdsNothing) in place of write; nil writes it.
	nothing func(map[string]any) error
	// whole is told each span of days once all its rows are written; nil isn't.
	whole func(from, to time.Time) error
}

// metaAdsNothing says an ad's day of ad_insights_daily holds nothing: no
// number but zero, and no action or action value of any type in Meta's row
// raw, by any window. Meta returns such days or leaves them out as it likes,
// so none is stored.
func metaAdsNothing(row, raw map[string]any) bool {
	for _, v := range row {
		if metaAdsNonZero(v) {
			return false
		}
	}
	for _, list := range []string{"actions", "action_values"} {
		entries, _ := raw[list].([]any)
		for _, e := range entries {
			for name, v := range metaAdsMap(e) {
				if name != "action_type" && metaAdsNonZero(metaAdsNumber(v)) {
					return false
				}
			}
		}
	}
	return true
}

// metaAdsNonZero says v is a number other than zero.
func metaAdsNonZero(v any) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	f, err := n.Float64()
	return err != nil || f != 0
}

// metaAdsUndelivered are the stored rows of an ad's day without delivery
// that held something all the same, conversions that came after the ad
// stopped, by ad and day. Meta leaves such a day out of one report of its
// days and not of another, so a full read keeps one that is left out as it
// was; a report that has the day says what is left of it.
type metaAdsUndelivered map[string]metaAdsStoredRow

type metaAdsStoredRow struct {
	account, date string
	row           []byte
}

func metaAdsAdDay(ad, date string) string { return ad + " " + date }

// metaAdsUndeliveredOf are the undelivered rows w's table stores of days
// from from on, of the accounts takes says.
func metaAdsUndeliveredOf(w RowWriter, from string, takes func(account, date string) bool) (metaAdsUndelivered, error) {
	out := metaAdsUndelivered{}
	stored, ok := w.(StoredReader)
	if !ok {
		return out, nil
	}
	err := stored.EachStored(func(line []byte) error {
		var ids struct {
			Account     string      `json:"account_id"`
			Ad          string      `json:"ad_id"`
			Date        string      `json:"date"`
			Spend       json.Number `json:"spend"`
			Impressions json.Number `json:"impressions"`
			Clicks      json.Number `json:"clicks"`
			Reach       json.Number `json:"reach"`
		}
		if err := json.Unmarshal(line, &ids); err != nil {
			return fmt.Errorf("decode a stored row of %s: %w", metaAdsDailyTable, err)
		}
		if ids.Date < from || !takes(ids.Account, ids.Date) ||
			slices.ContainsFunc([]json.Number{ids.Spend, ids.Impressions, ids.Clicks, ids.Reach}, func(n json.Number) bool { return n != "" && metaAdsNonZero(n) }) {
			return nil
		}
		var row map[string]any
		d := json.NewDecoder(bytes.NewReader(line))
		d.UseNumber()
		if err := d.Decode(&row); err != nil {
			return fmt.Errorf("decode a stored row of %s: %w", metaAdsDailyTable, err)
		}
		for _, v := range row {
			if metaAdsNonZero(v) {
				out[metaAdsAdDay(ids.Ad, ids.Date)] = metaAdsStoredRow{account: ids.Account, date: ids.Date, row: bytes.Clone(line)}
				break
			}
		}
		return nil
	})
	return out, err
}

// metaAdsPart is how far a full read of a report is, noted with the rows it
// wrote (PartKeeper) so a retry of the sync reads only the rest: the days of
// each account read whole, by finished reports, and how many rows they hold.
// Days Meta may still change (metaAdsReread) are never noted: every attempt
// reads them again, so they are of one moment and the cursor the read
// started with covers what changes after.
type metaAdsPart struct {
	// Read is what was asked for (metaAdsReadOf): only the same read goes on.
	Read string `json:"read"`
	Rows int64  `json:"rows"`
	// Days are the spans read whole, by account, in order and apart.
	Days map[string][]metaAdsSpan `json:"days"`
}

// metaAdsSpan is a span of days, both ends included, YYYY-MM-DD.
type metaAdsSpan struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// metaAdsReadOf fingerprints a full read of r from from on: its form, its
// columns and its first day.
func metaAdsReadOf(r metaAdsReport, from time.Time) string {
	sum := sha256.Sum256(encodeJSON([]any{r.name, r.form(), r.columns(), from.Format(time.DateOnly)}))
	return hex.EncodeToString(sum[:])
}

// holds says an account's day is one read whole.
func (p *metaAdsPart) holds(account, date string) bool {
	return slices.ContainsFunc(p.Days[account], func(s metaAdsSpan) bool { return s.From <= date && date <= s.To })
}

// add notes that the days from from to to of an account are read whole.
func (p *metaAdsPart) add(account string, from, to time.Time) {
	spans := append(p.Days[account], metaAdsSpan{From: from.Format(time.DateOnly), To: to.Format(time.DateOnly)})
	slices.SortFunc(spans, func(a, b metaAdsSpan) int { return strings.Compare(a.From, b.From) })
	joined := spans[:1]
	for _, s := range spans[1:] {
		last := &joined[len(joined)-1]
		if end, err := time.Parse(time.DateOnly, last.To); err == nil && end.AddDate(0, 0, 1).Format(time.DateOnly) == s.From {
			last.To = s.To
			continue
		}
		joined = append(joined, s)
	}
	p.Days[account] = joined
}

// left are the spans of an account's days from from to to not read whole.
func (p *metaAdsPart) left(account string, from, to time.Time) []metaAdsJob {
	var out []metaAdsJob
	for _, s := range p.Days[account] {
		first, ferr := time.Parse(time.DateOnly, s.From)
		last, lerr := time.Parse(time.DateOnly, s.To)
		if ferr != nil || lerr != nil {
			continue
		}
		if from.Before(first) {
			out = append(out, metaAdsJob{from: from, to: first.AddDate(0, 0, -1)})
		}
		from = last.AddDate(0, 0, 1)
	}
	if !from.After(to) {
		out = append(out, metaAdsJob{from: from, to: to})
	}
	return out
}

// metaAdsGoOn writes the rows an earlier attempt of the sync read whole, of
// the accounts read now, and returns its part. One of another read, or whose
// rows can't be read or aren't as many as it noted, is dropped, and the read
// starts over. Rows past what the part notes, as of a report half listed,
// are left out.
func metaAdsGoOn(ctx context.Context, w RowWriter, read string, accounts []metaAdsAccount) (*metaAdsPart, error) {
	fresh := &metaAdsPart{Read: read, Days: map[string][]metaAdsSpan{}}
	keeper, ok := w.(PartKeeper)
	if !ok {
		return fresh, nil
	}
	var part metaAdsPart
	if json.Unmarshal(keeper.Part(), &part) != nil || part.Read != read || part.Days == nil {
		return fresh, nil
	}
	each := func(fn func(row []byte) error) error {
		return keeper.EachPartRow(func(line []byte) error {
			var ids struct {
				Account string `json:"account_id"`
				Date    string `json:"date"`
			}
			if err := json.Unmarshal(line, &ids); err != nil {
				return err
			}
			if !part.holds(ids.Account, ids.Date) {
				return nil
			}
			return fn(line)
		})
	}
	// Counted before any is written: a table must never miss rows silently.
	var rows int64
	if err := each(func([]byte) error { rows++; return nil }); err != nil || rows != part.Rows {
		slog.WarnContext(ctx, "meta ads reads a table again from its start: what an earlier attempt read is gone", "rows", rows, "noted", part.Rows, "err", err)
		return fresh, nil
	}
	maps.DeleteFunc(part.Days, func(account string, _ []metaAdsSpan) bool {
		return !slices.ContainsFunc(accounts, func(a metaAdsAccount) bool { return a.id == account })
	})
	part.Rows = 0
	if err := each(func(row []byte) error { part.Rows++; return w.WriteJSON(row) }); err != nil {
		return nil, err
	}
	keeper.NotePart(encodeJSON(part))
	return &part, nil
}

// readReport writes every row of report r of accounts from from to today,
// going on from what an earlier attempt of the sync read (metaAdsPart). Of
// ad_insights_daily it leaves out the days with nothing in them
// (metaAdsNothing) and keeps the stored ones Meta left out that held
// something without delivery (metaAdsUndelivered).
func (c *metaAdsClient) readReport(ctx context.Context, accounts []metaAdsAccount, r metaAdsReport, from, today time.Time, w RowWriter) error {
	part, err := metaAdsGoOn(ctx, w, metaAdsReadOf(r, from), accounts)
	if err != nil {
		return err
	}
	undelivered := metaAdsUndelivered{}
	if r.name == metaAdsDailyTable {
		undelivered, err = metaAdsUndeliveredOf(w, from.Format(time.DateOnly), func(account, date string) bool {
			return !part.holds(account, date) && slices.ContainsFunc(accounts, func(a metaAdsAccount) bool { return a.id == account })
		})
		if err != nil {
			return err
		}
	}
	settled := today.AddDate(0, 0, -metaAdsReread) // no day before it changes
	for _, a := range accounts {
		var rows int64 // of the report being read
		sink := metaAdsSink{
			write: func(row map[string]any) error {
				delete(undelivered, metaAdsAdDay(metaAdsText(row["ad_id"]), metaAdsText(row["date"])))
				rows++
				return w.Write(row)
			},
			nothing: func(row map[string]any) error {
				delete(undelivered, metaAdsAdDay(metaAdsText(row["ad_id"]), metaAdsText(row["date"])))
				return nil
			},
			whole: func(from, to time.Time) error {
				first, last := from.Format(time.DateOnly), to.Format(time.DateOnly)
				for _, key := range slices.Sorted(maps.Keys(undelivered)) {
					if u := undelivered[key]; u.account == a.id && first <= u.date && u.date <= last {
						if err := w.WriteJSON(u.row); err != nil {
							return err
						}
						rows++
						delete(undelivered, key)
					}
				}
				if to.Before(settled) {
					part.add(a.id, from, to)
					part.Rows += rows
					if keeper, ok := w.(PartKeeper); ok {
						keeper.NotePart(encodeJSON(part))
					}
				}
				rows = 0
				return nil
			},
		}
		for _, span := range part.left(a.id, from, today) {
			if err := c.report(ctx, a.id, r, span.from, span.to, sink); err != nil {
				return err
			}
		}
	}
	return nil
}
