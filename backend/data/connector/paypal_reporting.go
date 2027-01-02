package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"
)

const (
	paypalBalances       = "balances"
	paypalDisputes       = "disputes"
	paypalBalanceSummary = "balance_net_summary"
	paypalDailySummary   = "daily_summary"
	paypalDisputePath    = "/v1/customer/disputes"
)

func paypalHeaders(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}, "Paypal-Enforce-Iso8601-Format": {"true"}}
}

func (k *paypalKind) get(ctx context.Context, auth *paypalAuth, path, permission string, q url.Values, dst any) error {
	status, header, body, err := k.fetch(ctx, path, q, auth)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusTooManyRequests:
		return paypalLimited(header)
	case 401:
		return rejectedCredential("PayPal", nil, "PayPal refused the app token")
	case 403:
		return refused(nil, "enable PayPal %s read permission for the app", permission)
	case 200:
		if json.Unmarshal(body, dst) != nil {
			return fmt.Errorf("PayPal returned an invalid %s response", permission)
		}
		return nil
	default:
		return paypalStatus(permission, status)
	}
}

func paypalTables() []Table {
	return []Table{
		paypalTransactionTable(),
		{Name: paypalBalances, PrimaryKey: []string{"as_of_time", "currency_code"}, Columns: []Column{
			{Name: "as_of_time", Type: "timestamp"}, {Name: "last_refresh_time", Type: "timestamp", Nullable: true},
			{Name: "currency_code", Type: "string"}, {Name: "is_primary", Type: "boolean", Nullable: true},
			{Name: "total_balance", Type: "number"}, {Name: "available_balance", Type: "number", Nullable: true},
			{Name: "withheld_balance", Type: "number", Nullable: true},
		}},
		{Name: paypalDisputes, PrimaryKey: []string{"dispute_id"}, Columns: append([]Column{
			{Name: "dispute_id", Type: "string"}, {Name: "create_time", Type: "timestamp"},
			{Name: "update_time", Type: "timestamp"}, {Name: "status", Type: "string"}, {Name: "reason", Type: "string"},
			{Name: "dispute_state", Type: "string", Nullable: true}, {Name: "lifecycle_stage", Type: "string", Nullable: true},
			{Name: "channel", Type: "string", Nullable: true}, {Name: "amount", Type: "number", Nullable: true},
			{Name: "currency_code", Type: "string", Nullable: true}, {Name: "asset_symbol", Type: "string", Nullable: true},
			{Name: "asset_quantity", Type: "number", Nullable: true}, {Name: "seller_transaction_ids", Type: "array"},
			{Name: "outcome_code", Type: "string", Nullable: true}, {Name: "amount_refunded", Type: "number", Nullable: true},
			{Name: "refund_currency_code", Type: "string", Nullable: true},
			{Name: "seller_response_due_date", Type: "timestamp", Nullable: true},
			{Name: "fund_movements", Type: "array", Nullable: true},
		}, paypalDisputeExtraColumns()...)},
		{Name: paypalBalanceSummary, PrimaryKey: []string{"from_date", "to_date"}, Columns: []Column{
			{Name: "from_date", Type: "date"}, {Name: "to_date", Type: "date"}, {Name: "last_refresh_date", Type: "date", Nullable: true},
			{Name: "reconciliation_passed", Type: "boolean", Nullable: true}, {Name: "balance_summary", Type: "object"},
			{Name: "net_activity", Type: "object"},
		}},
		{Name: paypalDailySummary, PrimaryKey: []string{"from_date", "to_date"}, Columns: []Column{
			{Name: "from_date", Type: "date"}, {Name: "to_date", Type: "date"}, {Name: "currencies", Type: "array"},
			{Name: "summaries", Type: "array"},
		}},
	}
}

func (k *paypalKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	s, err := paypalSettings(src.Settings)
	if err != nil {
		return Discovery{}, err
	}
	start, end, err := s.window()
	if err != nil {
		return Discovery{}, err
	}
	auth, err := k.signIn(ctx, s, src.Secret)
	if err != nil {
		return Discovery{}, err
	}
	d := Discovery{}
	var summaryErr error
	for _, t := range paypalTables() {
		switch t.Name {
		case paypalTransactions:
			probe := s
			probe.StartDate = start.Format(time.RFC3339)
			probe.EndDate = start.Add(min(end.Sub(start), 31*24*time.Hour)).Format(time.RFC3339)
			_, err = k.page(ctx, probe, auth, 1, 1)
			var limit *TableLimitError
			if errors.As(err, &limit) {
				err = nil
			} // The table is readable but too large for this window.
		case paypalBalances:
			_, err = k.balanceRows(ctx, auth, end)
		case paypalDisputes:
			_, err = k.disputePage(ctx, auth, paypalDisputeQuery(start, end, "1"))
		default:
			day := end.Truncate(24*time.Hour).AddDate(0, 0, -1).Format(time.DateOnly)
			_, err = k.report(ctx, auth, t.Name, day, day)
		}
		if err != nil {
			var refusal *RefusedError
			var rejected *AuthError
			var limit *RateLimitError
			summary := t.Name == paypalBalanceSummary || t.Name == paypalDailySummary
			refusedRead := errors.As(err, &refusal)
			if ctx.Err() != nil || errors.As(err, &rejected) || errors.As(err, &limit) || !refusedRead && !summary {
				return Discovery{}, err
			}
			reason := err.Error()
			if refusedRead {
				reason = refusal.Message
			} else {
				// An optional summary fails alone, and is tried again.
				summaryErr, d.Passing = err, append(d.Passing, t.Name)
			}
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t.Name, Reason: reason})
			continue
		}
		d.Tables = append(d.Tables, t)
	}
	if len(d.Tables) == 0 {
		if summaryErr != nil {
			return Discovery{}, summaryErr
		}
		return Discovery{}, refused(nil, "the PayPal app has no reporting or seller disputes read permissions")
	}
	return d, nil
}

func (k *paypalKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	s, err := paypalSettings(src.Settings)
	if err != nil {
		return table, err
	}
	start, end, err := s.window()
	if err != nil {
		return table, err
	}
	auth, err := k.signIn(ctx, s, src.Secret)
	if err != nil {
		return table, err
	}
	switch table.Name {
	case paypalTransactions:
		err = k.transactions(ctx, start, end, auth, w)
	case paypalBalances:
		err = k.balances(ctx, auth, start, end, w)
	case paypalDisputes:
		err = k.disputes(ctx, auth, start, end, w)
	case paypalBalanceSummary, paypalDailySummary:
		from := start.Truncate(24 * time.Hour)
		if from.Before(start) {
			from = from.AddDate(0, 0, 1)
		}
		last := end.Truncate(24*time.Hour).AddDate(0, 0, -1)
		for ; !from.After(last); from = from.AddDate(0, 0, 31) {
			to := from.AddDate(0, 0, 30)
			if to.After(last) {
				to = last
			}
			row, e := k.report(ctx, auth, table.Name, from.Format(time.DateOnly), to.Format(time.DateOnly))
			if e != nil {
				return table, paypalFailure(ctx, table.Name, e)
			}
			if e = w.Write(row); e != nil {
				return table, e
			}
		}
	default:
		err = invalid("unknown PayPal table")
	}
	return table, err
}

func paypalTime(raw string) string {
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func paypalOptional(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// paypalBalancesPart is how far a read of the balances is, noted with the
// rows it wrote (PartKeeper) so a retry of the sync asks only for the rest: a
// long history is over a thousand requests, which PayPal may limit part way.
type paypalBalancesPart struct {
	// ClientID and From say which read it is: only the same one goes on.
	ClientID string    `json:"client_id"`
	From     time.Time `json:"from"`
	Next     time.Time `json:"next"`
	Rows     int       `json:"rows"`
}

// balances writes stable UTC observations: one sample at the first midnight
// in range and each midnight after it, or at the end of a sub-day window. It
// goes on from the day an earlier attempt of the sync stopped at.
func (k *paypalKind) balances(ctx context.Context, auth *paypalAuth, start, end time.Time, w RowWriter) error {
	at := start.Truncate(24 * time.Hour)
	if at.Before(start) {
		at = at.AddDate(0, 0, 1)
	}
	if at.After(end) {
		at = end
	}
	part := paypalBalancesPart{ClientID: auth.settings.ClientID, From: at, Next: at}
	written := map[any]bool{}
	keeper, keeps := w.(PartKeeper)
	var left paypalBalancesPart
	if keeps && json.Unmarshal(keeper.Part(), &left) == nil && left.ClientID == part.ClientID && left.From.Equal(part.From) {
		// Rows past those noted are of a day half written.
		var rows [][]byte
		err := keeper.EachPartRow(func(row []byte) error {
			if len(rows) < left.Rows {
				rows = append(rows, bytes.Clone(row))
			}
			return nil
		})
		if err == nil && len(rows) == left.Rows {
			if err := stagingOf(ctx).Replay(func() error {
				for _, row := range rows {
					var stored struct {
						AsOf string `json:"as_of_time"`
					}
					if err := json.Unmarshal(row, &stored); err != nil {
						return fmt.Errorf("decode a balance an earlier attempt read: %w", err)
					}
					written[stored.AsOf] = true
					if err := w.WriteJSON(row); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return err
			}
			part = left
			keeper.NotePart(encodeJSON(part))
		}
	}
	for at := part.Next; !at.After(end); at = part.Next {
		rows, err := k.balanceRows(ctx, auth, at)
		if err != nil {
			return paypalFailure(ctx, paypalBalances, err)
		}
		// Lagging days answer with one and the same observation.
		if len(rows) > 0 && !written[rows[0]["as_of_time"]] {
			for _, row := range rows {
				if err := w.Write(row); err != nil {
					return err
				}
			}
			written[rows[0]["as_of_time"]] = true
			part.Rows += len(rows)
		}
		part.Next = at.AddDate(0, 0, 1)
		if keeps {
			keeper.NotePart(encodeJSON(part))
		}
	}
	return nil
}

func (k *paypalKind) balanceRows(ctx context.Context, auth *paypalAuth, at time.Time) ([]map[string]any, error) {
	var out struct {
		AsOf     string `json:"as_of_time"`
		Refresh  string `json:"last_refresh_time"`
		Balances *[]struct {
			Currency  string       `json:"currency"`
			Primary   *bool        `json:"primary"`
			Total     paypalMoney  `json:"total_balance"`
			Available *paypalMoney `json:"available_balance"`
			Withheld  *paypalMoney `json:"withheld_balance"`
		} `json:"balances"`
	}
	if err := k.get(ctx, auth, "/v1/reporting/balances", "balances", url.Values{"as_of_time": {at.Format(time.RFC3339)}}, &out); err != nil {
		return nil, err
	}
	asOf, refresh := paypalTime(out.AsOf), paypalTime(out.Refresh)
	// Reporting that lags answers with the latest time it has, not the one asked.
	observed, err := time.Parse(time.RFC3339Nano, asOf)
	if err != nil || observed.After(at) || out.Balances == nil || (out.Refresh != "" && refresh == "") {
		return nil, fmt.Errorf("PayPal did not provide balances for %s", at.Format(time.RFC3339))
	}
	var rows []map[string]any
	seen := map[string]bool{}
	for _, b := range *out.Balances {
		if !b.Total.valid() || b.Total.Currency != b.Currency || seen[b.Currency] {
			return nil, fmt.Errorf("PayPal returned an invalid or repeated balance currency")
		}
		seen[b.Currency] = true
		row := map[string]any{"as_of_time": asOf, "last_refresh_time": paypalOptional(refresh), "currency_code": b.Currency, "is_primary": b.Primary, "total_balance": json.Number(b.Total.Value), "available_balance": nil, "withheld_balance": nil}
		for col, m := range map[string]*paypalMoney{"available_balance": b.Available, "withheld_balance": b.Withheld} {
			if m == nil {
				continue
			}
			if !m.valid() || m.Currency != b.Currency {
				return nil, fmt.Errorf("PayPal returned an invalid %s", col)
			}
			row[col] = json.Number(m.Value)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

type paypalDisputePage struct {
	Items []struct {
		ID string `json:"dispute_id"`
	} `json:"items"`
	Links []struct{ Rel, Href, Method string } `json:"links"`
}

// PayPal refuses a dispute filter older than 180 days. The day's margin is for
// the time between this clock and PayPal's own cut.
func paypalDisputeSince() time.Time { return time.Now().UTC().AddDate(0, 0, -179) }

func paypalDisputeQuery(start, end time.Time, size string) url.Values {
	if since := paypalDisputeSince(); start.Before(since) {
		start = since
		if !end.After(start) {
			end = time.Now().UTC() // The probe of an aged window still asks.
		}
	}
	return url.Values{"create_time_after": {start.Format(time.RFC3339)}, "create_time_before": {end.Format(time.RFC3339)}, "page": {"1"}, "page_size": {size}}
}

func (k *paypalKind) disputePage(ctx context.Context, auth *paypalAuth, q url.Values) (paypalDisputePage, error) {
	var out paypalDisputePage
	err := k.get(ctx, auth, paypalDisputePath, "seller disputes", q, &out)
	if err == nil && out.Items == nil && out.Links == nil {
		return out, fmt.Errorf("PayPal returned an invalid seller disputes listing")
	}
	return out, err
}

var paypalDisputeID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// paypalFailure keeps a read PayPal refuses, or answers with what can't be
// read, to its own table, saying why. A spent rate limit, an outage and an
// ended attempt are the whole sync's.
func paypalFailure(ctx context.Context, table string, err error) error {
	var (
		limit   *RateLimitError
		outage  *paypalOutage
		alone   *TableLimitError
		refusal *RefusedError
	)
	switch {
	case ctx.Err() != nil || errors.As(err, &limit) || errors.As(err, &outage) || errors.As(err, &alone):
		return err
	case !errors.As(err, &refusal):
		err = refused(err, "%s", err)
	}
	return tableAlone(ctx, table, err)
}

func (k *paypalKind) disputes(ctx context.Context, auth *paypalAuth, start, end time.Time, w RowWriter) error {
	// A dispute created before the cut is not asked for, so its stored row
	// stands. A history start inside those days asks for no older one.
	if since := paypalDisputeSince(); start.Before(since) {
		if err := keepUnwrittenBefore(w, since, "create_time"); err != nil {
			return err
		}
		if !end.After(since) {
			return nil
		}
	}
	q := paypalDisputeQuery(start, end, "50")
	pages, seen := map[string]bool{}, map[string]bool{}
	for page := 1; ; page++ {
		out, err := k.disputePage(ctx, auth, q)
		if err != nil {
			return paypalFailure(ctx, paypalDisputes, err)
		}
		for _, item := range out.Items {
			if !paypalDisputeID.MatchString(item.ID) || seen[item.ID] {
				return paypalFailure(ctx, paypalDisputes, fmt.Errorf("PayPal returned a missing, invalid or repeated dispute id"))
			}
			seen[item.ID] = true
			row, err := k.dispute(ctx, auth, item.ID)
			if err != nil {
				return paypalFailure(ctx, paypalDisputes, err)
			}
			if err = w.Write(row); err != nil {
				return err
			}
		}
		next := ""
		for _, link := range out.Links {
			if link.Rel != "next" {
				continue
			}
			if next != "" || link.Href == "" || (link.Method != "" && link.Method != http.MethodGet) {
				return paypalFailure(ctx, paypalDisputes, fmt.Errorf("PayPal returned an invalid next dispute page"))
			}
			next = link.Href
		}
		if next == "" {
			// PayPal serves at most 50 pages of 50.
			if page >= 50 && len(out.Items) == 50 {
				return tableLimit(nil, "PayPal seller disputes exceed 2500; choose a shorter window")
			}
			return nil
		}
		u, err := url.Parse(next)
		base, _ := url.Parse(k.base)
		if err != nil || len(out.Items) == 0 || u.Path != paypalDisputePath || u.User != nil ||
			(u.IsAbs() && (u.Host != base.Host || u.Scheme != base.Scheme)) || (!u.IsAbs() && u.Host != "") || pages[next] {
			return paypalFailure(ctx, paypalDisputes, fmt.Errorf("PayPal returned an invalid next dispute page"))
		}
		pages[next] = true
		// Only pagination is taken from the link. Never send the bearer or the
		// merchant's date query to a URL chosen by the response.
		params := u.Query()
		if p := params.Get("page"); p == strconv.Itoa(page+1) {
			q.Set("page", p)
			q.Del("next_page_token")
		} else if cursor := params.Get("next_page_token"); p == "" && cursor != "" && cursor != q.Get("next_page_token") {
			q.Set("next_page_token", cursor)
			q.Del("page")
		} else {
			return paypalFailure(ctx, paypalDisputes, fmt.Errorf("PayPal returned an invalid next dispute page"))
		}
	}
}

func (k *paypalKind) dispute(ctx context.Context, auth *paypalAuth, id string) (map[string]any, error) {
	var out struct {
		ID      string       `json:"dispute_id"`
		Created string       `json:"create_time"`
		Updated string       `json:"update_time"`
		Status  string       `json:"status"`
		Reason  string       `json:"reason"`
		State   string       `json:"dispute_state"`
		Stage   string       `json:"dispute_life_cycle_stage"`
		Channel string       `json:"dispute_channel"`
		Amount  *paypalMoney `json:"dispute_amount"`
		Asset   *struct {
			Symbol   string `json:"asset_symbol"`
			Quantity string `json:"quantity"`
		} `json:"dispute_asset"`
		Transactions []struct {
			ID string `json:"seller_transaction_id"`
		} `json:"disputed_transactions"`
		SellerDue string `json:"seller_response_due_date"`
		Movements []struct {
			Party  string       `json:"party"`
			Amount *paypalMoney `json:"amount"`
			Time   string       `json:"initiated_time"`
			Type   string       `json:"type"`
			Reason string       `json:"reason"`
		} `json:"fund_movements"`
		Outcome struct {
			Code   string       `json:"outcome_code"`
			Refund *paypalMoney `json:"amount_refunded"`
		} `json:"dispute_outcome"`
	}
	var body json.RawMessage
	if err := k.get(ctx, auth, paypalDisputePath+"/"+id, "seller disputes", nil, &body); err != nil {
		return nil, err
	}
	var detail map[string]any
	if json.Unmarshal(body, &out) != nil || paypalDecode(body, &detail) != nil {
		return nil, fmt.Errorf("PayPal returned an invalid seller disputes response")
	}
	created, updated := paypalTime(out.Created), paypalTime(out.Updated)
	if out.ID != id || created == "" || updated == "" || out.Status == "" || out.Reason == "" {
		return nil, fmt.Errorf("PayPal returned an invalid dispute detail")
	}
	ids := make([]string, 0, len(out.Transactions))
	for _, tx := range out.Transactions {
		if tx.ID != "" {
			ids = append(ids, tx.ID)
		}
	}
	row := map[string]any{"dispute_id": id, "create_time": created, "update_time": updated, "status": out.Status, "reason": out.Reason,
		"dispute_state": paypalOptional(out.State), "lifecycle_stage": paypalOptional(out.Stage), "channel": paypalOptional(out.Channel),
		"seller_transaction_ids": ids, "outcome_code": paypalOptional(out.Outcome.Code), "amount": nil, "currency_code": nil,
		"asset_symbol": nil, "asset_quantity": nil, "amount_refunded": nil, "refund_currency_code": nil}
	if out.Amount != nil {
		if !out.Amount.valid() {
			return nil, fmt.Errorf("PayPal returned an invalid dispute amount")
		}
		row["amount"], row["currency_code"] = json.Number(out.Amount.Value), out.Amount.Currency
	}
	if out.Outcome.Refund != nil {
		if !out.Outcome.Refund.valid() {
			return nil, fmt.Errorf("PayPal returned an invalid dispute refund")
		}
		row["amount_refunded"], row["refund_currency_code"] = json.Number(out.Outcome.Refund.Value), out.Outcome.Refund.Currency
	}
	paypalDisputeExtra(detail, row)
	row["seller_response_due_date"] = paypalOptional(paypalTime(out.SellerDue))
	row["fund_movements"] = nil
	if out.Movements != nil {
		movements := make([]map[string]any, 0, len(out.Movements))
		for _, movement := range out.Movements {
			fields := map[string]string{
				"party": movement.Party, "initiated_time": paypalTime(movement.Time),
				"type": movement.Type, "reason": movement.Reason,
			}
			entry := make(map[string]any)
			for key, value := range fields {
				if value != "" {
					entry[key] = value
				}
			}
			if movement.Amount != nil && movement.Amount.valid() {
				entry["amount"], entry["currency_code"] = json.Number(movement.Amount.Value), movement.Amount.Currency
			}
			movements = append(movements, entry)
		}
		row["fund_movements"] = movements
	}
	if out.Asset != nil {
		if out.Asset.Symbol == "" || !paypalNumber.MatchString(out.Asset.Quantity) {
			return nil, fmt.Errorf("PayPal returned an invalid dispute asset")
		}
		row["asset_symbol"], row["asset_quantity"] = out.Asset.Symbol, json.Number(out.Asset.Quantity)
	}
	return row, nil
}

func (k *paypalKind) report(ctx context.Context, auth *paypalAuth, name, from, to string) (map[string]any, error) {
	path := "/v1/reporting/get-balance-net-summary"
	if name == paypalDailySummary {
		path = "/v1/reporting/get-daily-summary"
	}
	var out struct {
		Refresh    string                                     `json:"last_refresh_date"`
		Reconciled *bool                                      `json:"reconciliation_passed"`
		Balance    map[string]json.RawMessage                 `json:"balance_summary"`
		Activity   map[string]json.RawMessage                 `json:"net_activity"`
		Currencies []string                                   `json:"currencies"`
		Summaries  []struct{ Activity, Data json.RawMessage } `json:"summaries"`
	}
	if err := k.get(ctx, auth, path, name, url.Values{"from_date": {from}, "to_date": {to}, "locale": {"en_US"}}, &out); err != nil {
		return nil, err
	}
	row := map[string]any{"from_date": from, "to_date": to}
	switch name {
	case paypalBalanceSummary:
		if out.Balance == nil || out.Activity == nil {
			return nil, fmt.Errorf("PayPal returned an invalid balance and net activity summary")
		}
		if out.Refresh != "" {
			if _, err := time.Parse(time.DateOnly, out.Refresh); err != nil {
				return nil, fmt.Errorf("PayPal returned an invalid summary refresh date")
			}
		}
		row["last_refresh_date"], row["reconciliation_passed"] = paypalOptional(out.Refresh), out.Reconciled
		row["balance_summary"] = map[string]json.RawMessage{"columns": out.Balance["columns"], "data": out.Balance["data"]}
		row["net_activity"] = map[string]json.RawMessage{"currencies": out.Activity["currencies"], "columns": out.Activity["columns"], "activities": out.Activity["activities"]}
	case paypalDailySummary:
		if out.Currencies == nil || out.Summaries == nil {
			return nil, fmt.Errorf("PayPal returned an invalid daily summary")
		}
		row["currencies"] = out.Currencies
		summaries := make([]map[string]json.RawMessage, 0, len(out.Summaries))
		for _, s := range out.Summaries {
			summaries = append(summaries, map[string]json.RawMessage{"activity": s.Activity, "data": s.Data})
		}
		row["summaries"] = summaries
	}
	return row, nil
}
