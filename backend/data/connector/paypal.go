package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	paypalTransactions = "transactions"
	paypalPageSize     = 500
	paypalRowLimit     = 10_000
	// Balances take one request per day of history.
	paypalMinInterval = 24 * time.Hour
)

type paypalKind struct {
	base string
	http *http.Client
}

type PayPalSettings struct {
	ClientID  string `json:"clientId"`
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate"`
}

func paypalSettings(raw json.RawMessage) (PayPalSettings, error) {
	var s PayPalSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, invalid("invalid PayPal settings")
	}
	s.ClientID = strings.TrimSpace(s.ClientID)
	if s.ClientID == "" || strings.ContainsAny(s.ClientID, ":\r\n") {
		return s, invalid("enter a PayPal app client ID")
	}
	_, end, err := s.window()
	if err != nil {
		return s, err
	}
	// Keep the start as entered: window moves it up at each read.
	start, _ := time.Parse(time.RFC3339, s.StartDate)
	s.StartDate = start.UTC().Format(time.RFC3339)
	if s.EndDate != "" {
		s.EndDate = end.Format(time.RFC3339)
	}
	return s, nil
}

func (s PayPalSettings) window() (time.Time, time.Time, error) {
	now := time.Now().UTC()
	end := now.Add(-3 * time.Hour).Truncate(time.Second)
	start, err := time.Parse(time.RFC3339, s.StartDate)
	if err != nil || start.Nanosecond() != 0 {
		return start, end, invalid("enter a PayPal start date in RFC 3339 (whole seconds)")
	}
	// PayPal serves three years; a saved start that has aged out moves up with it.
	oldest := now.AddDate(-3, 0, 0).Add(time.Hour).Truncate(time.Second)
	if start.Before(oldest) {
		start = oldest
	}
	if s.EndDate != "" {
		end, err = time.Parse(time.RFC3339, s.EndDate)
		if err == nil && !end.After(oldest) {
			return start, end, invalid("the PayPal end date is older than the three years PayPal keeps; choose a later one or leave it blank")
		}
	}
	if err != nil || end.Nanosecond() != 0 || !end.After(start) || end.After(now.Add(-3*time.Hour)) {
		return start, end, invalid("the PayPal end date must follow the start and be at least three hours ago")
	}
	return start.UTC(), end.UTC(), nil
}

func (*paypalKind) Name() string        { return "paypal" }
func (*paypalKind) DisplayName() string { return "PayPal" }
func (*paypalKind) Hint(string) string  { return "" }

func (*paypalKind) Prepare(src Source) (json.RawMessage, error) {
	if strings.TrimSpace(src.Secret) == "" {
		return nil, invalid("enter the PayPal app client secret")
	}
	s, err := paypalSettings(src.Settings)
	if err != nil {
		return nil, err
	}
	// Age is checked on save only, so a connection outlives its start date.
	if start, _ := time.Parse(time.RFC3339, s.StartDate); !start.After(time.Now().UTC().AddDate(-3, 0, 0).Add(time.Hour)) {
		return nil, invalid("enter a PayPal start date within the last three years")
	}
	return json.Marshal(s)
}

// MinInterval keeps every PayPal connector to one scheduled sync a day.
func (*paypalKind) MinInterval(Source) time.Duration { return paypalMinInterval }

func (k *paypalKind) token(ctx context.Context, s PayPalSettings, secret string) (string, error) {
	status, header, body, err := fetchWithHeader(ctx, k.http, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, k.base+"/v1/oauth2/token", strings.NewReader("grant_type=client_credentials"))
		if err != nil {
			return nil, err
		}
		req.SetBasicAuth(s.ClientID, secret)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		readOnly(req)
		return req, nil
	})
	if err != nil {
		return "", err
	}
	if status == http.StatusTooManyRequests {
		return "", paypalLimited(header)
	}
	if status == 401 || status == 400 {
		return "", rejectedCredential("PayPal", nil, "check the PayPal app client ID and secret")
	}
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if status != 200 || json.Unmarshal(body, &token) != nil || token.AccessToken == "" {
		return "", fmt.Errorf("PayPal did not issue an access token (HTTP %d)", status)
	}
	return token.AccessToken, nil
}

// paypalAuth is the app's bearer token and what gets another, since one runs
// out (about nine hours) or may be revoked in the middle of a long read.
type paypalAuth struct {
	settings      PayPalSettings
	secret, token string
}

func (k *paypalKind) signIn(ctx context.Context, s PayPalSettings, secret string) (*paypalAuth, error) {
	token, err := k.token(ctx, s, secret)
	if err != nil {
		return nil, err
	}
	return &paypalAuth{settings: s, secret: secret, token: token}, nil
}

// paypalLimited keeps when PayPal said the rate limit lifts.
func paypalLimited(header http.Header) error {
	limit := rateLimitOf(header)
	if limit == nil {
		limit = &RateLimitError{Until: time.Now().Add(time.Minute)}
	}
	return refused(limit, "PayPal rate limited the read")
}

// fetch sends a read, once more under a fresh token when PayPal answers 401:
// the 401 it returns is one to a fresh token.
// paypalOutage is PayPal out of reach or failing (HTTP 5xx). It is the whole
// sync's, which tries again in minutes: a table that fails alone waits for
// the next day's.
type paypalOutage struct{ error }

func (e *paypalOutage) Unwrap() error { return e.error }

// paypalStatus is an answer no read expects: an outage from 500 on.
func paypalStatus(what string, status int) error {
	err := fmt.Errorf("PayPal %s returned HTTP %d", what, status)
	if status >= http.StatusInternalServerError {
		return &paypalOutage{err}
	}
	return err
}

func (k *paypalKind) fetch(ctx context.Context, path string, q url.Values, auth *paypalAuth) (int, http.Header, []byte, error) {
	for renewed := false; ; renewed = true {
		status, header, body, err := fetchWithHeader(ctx, k.http, func() (*http.Request, error) {
			req, err := http.NewRequest(http.MethodGet, k.base+path+"?"+q.Encode(), nil)
			if err == nil {
				req.Header = paypalHeaders(auth.token)
			}
			return req, err
		})
		if err != nil {
			return 0, nil, nil, &paypalOutage{err}
		}
		if status != http.StatusUnauthorized || renewed {
			return status, header, body, nil
		}
		if auth.token, err = k.token(ctx, auth.settings, auth.secret); err != nil {
			return 0, nil, nil, &paypalOutage{err}
		}
	}
}

type paypalPage struct {
	Page         *int `json:"page"`
	TotalItems   *int `json:"total_items"`
	TotalPages   *int `json:"total_pages"`
	Transactions []struct {
		Info struct {
			ID        string       `json:"transaction_id"`
			Initiated string       `json:"transaction_initiation_date"`
			Event     string       `json:"transaction_event_code"`
			Reference string       `json:"paypal_reference_id"`
			RefType   string       `json:"paypal_reference_id_type"`
			Invoice   string       `json:"invoice_id"`
			Updated   string       `json:"transaction_updated_date"`
			Status    string       `json:"transaction_status"`
			Amount    paypalMoney  `json:"transaction_amount"`
			Fee       *paypalMoney `json:"fee_amount"`
		} `json:"transaction_info"`
	} `json:"transaction_details"`
	Raw []map[string]any `json:"-"` // transaction_details once more, for the optional fields.
}

type paypalMoney struct {
	Value    string `json:"value"`
	Currency string `json:"currency_code"`
}

// PayPal sends money as decimal strings, including integer amounts for some
// currencies. Keep the exact lexeme through row encoding, not a float64.
var paypalNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)
var paypalCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

var paypalDecimal = regexp.MustCompile(`^(-?)0*([0-9]*?)(\.[0-9]+)?$`)

// UnmarshalJSON turns PayPal's decimals such as ".25" into JSON numbers.
func (m *paypalMoney) UnmarshalJSON(data []byte) error {
	type plain paypalMoney
	if err := json.Unmarshal(data, (*plain)(m)); err != nil {
		return err
	}
	if p := paypalDecimal.FindStringSubmatch(m.Value); p != nil && strings.ContainsAny(m.Value, "0123456789") {
		if p[2] == "" {
			p[2] = "0"
		}
		m.Value = p[1] + p[2] + p[3]
	}
	return nil
}

func (m paypalMoney) valid() bool {
	return paypalNumber.MatchString(m.Value) && paypalCurrency.MatchString(m.Currency)
}

func (k *paypalKind) page(ctx context.Context, s PayPalSettings, auth *paypalAuth, page, size int) (paypalPage, error) {
	var result paypalPage
	q := url.Values{
		"start_date": {s.StartDate}, "end_date": {s.EndDate}, "fields": {"transaction_info,cart_info,incentive_info"},
		"balance_affecting_records_only": {"Y"}, "page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(size)},
	}
	status, header, body, err := k.fetch(ctx, "/v1/reporting/transactions", q, auth)
	if err != nil {
		return result, err
	}
	switch status {
	case http.StatusTooManyRequests:
		return result, paypalLimited(header)
	case 401:
		return result, rejectedCredential("PayPal", nil, "PayPal refused the reporting token")
	case 403:
		return result, refused(nil, "enable Transaction Search read permission for the PayPal app")
	case 200:
	default:
		var failure struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(body, &failure) == nil && failure.Name == "RESULTSET_TOO_LARGE" {
			return result, tableLimit(nil, "PayPal transactions exceed 10000 rows; choose a shorter window")
		}
		return result, paypalStatus(fmt.Sprintf("transactions page %d", page), status)
	}
	var raw struct {
		Details []map[string]any `json:"transaction_details"`
	}
	if json.Unmarshal(body, &result) != nil || paypalDecode(body, &raw) != nil || result.TotalPages == nil || result.TotalItems == nil || *result.TotalItems < 0 {
		return result, fmt.Errorf("PayPal transactions page %d has invalid pagination metadata", page)
	}
	total := *result.TotalItems
	if total > paypalRowLimit {
		return result, tableLimit(nil, "PayPal transactions exceed 10000 rows; choose a shorter window")
	}
	expectedPages := (total + size - 1) / size
	expectedRows := min(size, max(0, total-(page-1)*size))
	wrongPage := result.Page != nil && *result.Page != page && !(total == 0 && *result.Page == 0)
	wrongPages := *result.TotalPages != expectedPages && !(total == 0 && *result.TotalPages == 1)
	if wrongPage || wrongPages || len(result.Transactions) != expectedRows {
		return result, fmt.Errorf("PayPal transactions page %d does not match the reported result size", page)
	}
	result.Raw = raw.Details
	return result, nil
}

func paypalTransactionTable() Table {
	return Table{Name: paypalTransactions, PrimaryKey: []string{"transaction_id", "transaction_event_code"}, Columns: append([]Column{
		{Name: "transaction_id", Type: "string"},
		{Name: "transaction_event_code", Type: "string"},
		{Name: "transaction_initiation_date", Type: "timestamp", Nullable: true},
		{Name: "transaction_updated_date", Type: "timestamp"},
		{Name: "transaction_status", Type: "string", Nullable: true},
		{Name: "amount", Type: "number"},
		{Name: "currency_code", Type: "string"},
		{Name: "fee", Type: "number", Nullable: true},
		{Name: "fee_currency_code", Type: "string", Nullable: true},
		{Name: "paypal_reference_id", Type: "string", Nullable: true},
		{Name: "paypal_reference_id_type", Type: "string", Nullable: true},
		{Name: "invoice_id", Type: "string", Nullable: true},
	}, paypalTransactionExtraColumns()...)}
}

// paypalMoved is a window whose transactions changed between two of its
// pages, as when one is posted late: read again from its first, it is whole.
type paypalMoved struct{ error }

func (e *paypalMoved) Unwrap() error { return e.error }

// paypalReads is how many times a window whose transactions move is read.
const paypalReads = 4

func (k *paypalKind) transactions(ctx context.Context, start, end time.Time, auth *paypalAuth, w RowWriter) error {
	// Inclusive windows overlap at their exact boundary. Only identical rows
	// from successive windows may be collapsed.
	var previous map[[2]string]string
	width, read := 31*24*time.Hour, 1
	for start.Before(end) {
		stop := start.Add(width)
		if end.Before(stop) {
			stop = end
		}
		seen := make(map[[2]string]string)
		var rows []map[string]any // Written once the window is whole.
		write := func(row map[string]any) error {
			rows = append(rows, row)
			return nil
		}
		if err := k.transactionWindow(ctx, PayPalSettings{StartDate: start.Format(time.RFC3339), EndDate: stop.Format(time.RFC3339)}, auth, write, previous, seen); err != nil {
			var (
				limit *TableLimitError
				moved *paypalMoved
			)
			switch {
			case errors.As(err, &moved) && read < paypalReads:
				read++
			case errors.As(err, &limit) && stop.Sub(start) >= 2*time.Minute:
				// Too many rows: read half the window instead.
				width = (stop.Sub(start) / 2).Truncate(time.Second)
			default:
				return paypalFailure(ctx, paypalTransactions, err)
			}
			continue
		}
		for _, row := range rows {
			if err := w.Write(row); err != nil {
				return err
			}
		}
		read = 1
		previous, start, width = seen, stop, 31*24*time.Hour
	}
	return nil
}

func (k *paypalKind) transactionWindow(ctx context.Context, s PayPalSettings, auth *paypalAuth, write func(map[string]any) error, previous, seen map[[2]string]string) error {
	total := 0
	for n := 1; n <= paypalRowLimit/paypalPageSize; n++ {
		page, err := k.page(ctx, s, auth, n, paypalPageSize)
		if err != nil {
			return err
		}
		if n == 1 {
			total = *page.TotalItems
		}
		if *page.TotalItems != total {
			return &paypalMoved{fmt.Errorf("PayPal transactions page %d changed the reported result size", n)}
		}
		onPage := make(map[[2]string]bool)
		for i, detail := range page.Transactions {
			tx := detail.Info
			updated, err := time.Parse(time.RFC3339, tx.Updated)
			if tx.ID == "" || tx.Event == "" || err != nil || !tx.Amount.valid() || (tx.Fee != nil && !tx.Fee.valid()) {
				return fmt.Errorf("PayPal transactions page %d has an invalid transaction", n)
			}
			key := [2]string{tx.ID, tx.Event}
			row := map[string]any{
				"transaction_id": tx.ID, "transaction_event_code": tx.Event,
				"transaction_updated_date": updated.UTC().Format(time.RFC3339Nano),
				"transaction_status":       nil, "transaction_initiation_date": paypalOptional(paypalTime(tx.Initiated)), "amount": json.Number(tx.Amount.Value), "currency_code": tx.Amount.Currency,
				"fee": nil, "fee_currency_code": nil,
				// A refund names its payment, and a payment its order, by these.
				"paypal_reference_id": paypalOptional(tx.Reference), "paypal_reference_id_type": paypalOptional(tx.RefType),
				"invoice_id": paypalOptional(tx.Invoice),
			}
			if tx.Status != "" {
				row["transaction_status"] = tx.Status
			}
			if tx.Fee != nil {
				row["fee"], row["fee_currency_code"] = json.Number(tx.Fee.Value), tx.Fee.Currency
			}
			paypalTransactionExtra(page.Raw[i], row)
			encoded, err := json.Marshal(row)
			if err != nil {
				return err
			}
			// PayPal can list one entry twice; only an identical one is collapsed.
			if first, ok := seen[key]; ok {
				// From an earlier page it may be a shifted row hiding a missing one.
				if !onPage[key] {
					return &paypalMoved{fmt.Errorf("PayPal transactions page %d repeated a transaction key", n)}
				}
				if first != string(encoded) {
					return fmt.Errorf("PayPal transactions page %d repeated a transaction key", n)
				}
				continue
			}
			seen[key], onPage[key] = string(encoded), true
			if prior, ok := previous[key]; ok {
				if prior != string(encoded) {
					return fmt.Errorf("PayPal transaction changed between reporting windows")
				}
				continue
			}
			if err := write(row); err != nil {
				return err
			}
		}
		if n >= *page.TotalPages {
			return nil
		}
	}
	return tableLimit(nil, "PayPal transactions exceed 10000 rows; choose a shorter window")
}
