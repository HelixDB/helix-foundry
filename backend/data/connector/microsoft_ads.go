package connector

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	microsoftAdsScope    = "https://ads.microsoft.com/msads.manage"
	microsoftAdsPath     = "/Reporting/v13/GenerateReport/"
	microsoftAdsZipLimit = 64 << 20
	microsoftAdsCSVLimit = 256 << 20
	// microsoftAdsMinInterval is the least time between two scheduled syncs.
	microsoftAdsMinInterval = 24 * time.Hour
	// microsoftAdsTestTime bounds a test, inside the 60s the site waits for one.
	microsoftAdsTestTime = 40 * time.Second
	// microsoftAdsSubmits are the times a sync asks for one report.
	microsoftAdsSubmits = 3
)

// Microsoft Ads reads one account in monthly chunks without report segments.
// A year at 100 campaigns/day is about 36,500 rows and 60 requests per sync
// (assuming three polls per report); the default 90 days takes up to 20.
// The full in-scope window is reread for late corrections. Rows the service
// no longer reports inside it disappear on the next successful snapshot.
type microsoftAdsKind struct {
	base, login string
	http, files *http.Client
	pollEvery   time.Duration
}

type MicrosoftAdsSettings struct {
	ClientID     string `json:"client_id"`
	CustomerID   string `json:"customer_id"`
	AccountID    string `json:"account_id"`
	HistoryStart string `json:"history_start,omitempty"`
}

type microsoftAdsSecret struct {
	ClientSecret   string `json:"client_secret"`
	RefreshToken   string `json:"refresh_token"`
	DeveloperToken string `json:"developer_token"`
}

func (*microsoftAdsKind) Name() string        { return "microsoft_ads" }
func (*microsoftAdsKind) DisplayName() string { return "Microsoft Ads" }
func (*microsoftAdsKind) Hint(string) string  { return "Microsoft Ads OAuth" }

// MinInterval keeps every Microsoft Ads connector to one scheduled sync a
// day: a day's figures are read once it has settled, so a day adds one day,
// and every sync asks for each month of the history again.
func (*microsoftAdsKind) MinInterval(Source) time.Duration { return microsoftAdsMinInterval }

func microsoftAdsID(value string) bool {
	id, err := strconv.ParseInt(value, 10, 64)
	return err == nil && id > 0 && strconv.FormatInt(id, 10) == value
}

func microsoftAdsSettingsOf(raw json.RawMessage) (s MicrosoftAdsSettings, err error) {
	if json.Unmarshal(raw, &s) != nil {
		return s, invalid("enter Microsoft Ads settings")
	}
	s.ClientID = strings.ToLower(strings.TrimSpace(s.ClientID))
	s.CustomerID, s.AccountID, s.HistoryStart = strings.TrimSpace(s.CustomerID), strings.TrimSpace(s.AccountID), strings.TrimSpace(s.HistoryStart)
	if !entraGUIDRE.MatchString(s.ClientID) || !microsoftAdsID(s.CustomerID) || !microsoftAdsID(s.AccountID) {
		return s, invalid("enter the Entra application ID and numeric Microsoft Advertising customer and account IDs")
	}
	return s, nil
}

func microsoftAdsCredentials(value string) (microsoftAdsSecret, error) {
	var secret microsoftAdsSecret
	if json.Unmarshal([]byte(value), &secret) != nil {
		return secret, invalid("enter the Microsoft Ads client secret, refresh token and developer token")
	}
	for _, v := range []*string{&secret.ClientSecret, &secret.RefreshToken, &secret.DeveloperToken} {
		*v = strings.TrimSpace(*v)
		if *v == "" || strings.ContainsFunc(*v, func(r rune) bool { return r <= ' ' || r > '~' }) {
			return secret, invalid("enter the Microsoft Ads client secret, refresh token and developer token")
		}
	}
	return secret, nil
}

func (*microsoftAdsKind) Prepare(src Source) (json.RawMessage, error) {
	s, err := microsoftAdsSettingsOf(src.Settings)
	if err != nil {
		return nil, err
	}
	if _, _, err := s.window(time.Now()); err != nil {
		return nil, err
	}
	if _, err := microsoftAdsCredentials(src.Secret); err != nil {
		return nil, err
	}
	return json.Marshal(s)
}

func (*microsoftAdsKind) Target(raw json.RawMessage) (string, error) {
	s, err := microsoftAdsSettingsOf(raw)
	return s.CustomerID + "/" + s.AccountID, err
}

func (s MicrosoftAdsSettings) window(now time.Time) (time.Time, time.Time, error) {
	today := now.UTC().Truncate(24 * time.Hour)
	end := today.AddDate(0, 0, -2)
	if s.HistoryStart == "" {
		return end.AddDate(0, 0, -89), end, nil
	}
	start, err := time.Parse(time.DateOnly, s.HistoryStart)
	if err != nil || start.After(end) {
		return time.Time{}, time.Time{}, invalid("history start must be YYYY-MM-DD and at least two days ago")
	}
	return start, end, nil // already-stored rows before the retention floor stay
}

type microsoftAdsColumn struct {
	field, column, kind string
	nullable            bool
}

var microsoftAdsColumns = []microsoftAdsColumn{
	{"AccountId", "account_id", "string", false},
	{"CampaignId", "campaign_id", "string", false},
	{"CampaignName", "campaign_name", "string", false},
	{"TimePeriod", "date", "string", false},
	{"CurrencyCode", "currency_code", "string", false},
	{"Spend", "spend", "string", true},
	{"Impressions", "impressions", "number", false},
	{"Clicks", "clicks", "number", false},
	{"ConversionsQualified", "conversions", "string", true},
	{"AllConversionsQualified", "all_conversions_qualified", "string", true},
}

func microsoftAdsTable() Table {
	t := Table{Name: "campaign_daily", PrimaryKey: []string{"account_id", "campaign_id", "date"}}
	for _, c := range microsoftAdsColumns {
		t.Columns = append(t.Columns, Column{Name: c.column, Type: c.kind, Nullable: c.nullable})
	}
	return t
}

// Discover takes an accepted report request as proof of access. Microsoft
// may take minutes to build the report, longer than a person's test waits,
// so a test has no preview.
func (k *microsoftAdsKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	tables := Discovery{Tables: []Table{microsoftAdsTable()}}
	if src.ForSync {
		return tables, nil
	}
	c, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	_, end, err := c.settings.window(time.Now())
	if err != nil {
		return Discovery{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, microsoftAdsTestTime)
	defer cancel()
	if _, err := c.submit(ctx, end, end); errors.Is(err, context.DeadlineExceeded) {
		return Discovery{}, refused(err, "Microsoft Ads took too long to answer; try again")
	} else if err != nil {
		return Discovery{}, err
	}
	return tables, nil
}

func (k *microsoftAdsKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	if table.Name != "campaign_daily" {
		return table, invalid("Microsoft Ads has no such report")
	}
	c, err := k.client(src)
	if err != nil {
		return table, err
	}
	now := time.Now()
	start, end, err := c.settings.window(now)
	if err != nil {
		return table, err
	}
	// Days before the default window, or before Microsoft's 36 months, stand
	// as they were last read. A first day of history Microsoft still serves is
	// all the person asked for, so none before it is kept.
	kept := start
	if floor := now.UTC().Truncate(24*time.Hour).AddDate(-3, 0, 1); c.settings.HistoryStart == "" || start.Before(floor) {
		start = maxTime(start, floor)
		if err := keepUnwrittenBefore(w, start, "date"); err != nil {
			return table, err
		}
		kept = time.Time{}
	}
	coversKeeping(w, start, end, kept)
	for from := start; !from.After(end); {
		nextMonth := time.Date(from.Year(), from.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		to := nextMonth.AddDate(0, 0, -1)
		if to.After(end) {
			to = end
		}
		if err := c.read(ctx, from, to, w.Write); err != nil {
			return table, err
		}
		from = to.AddDate(0, 0, 1)
	}
	return table, nil
}

type microsoftAdsClient struct {
	kind     *microsoftAdsKind
	settings MicrosoftAdsSettings
	secret   microsoftAdsSecret
	token    string
	expires  time.Time
	// keep is the source's KeepSecret; nil at a test.
	keep func(ctx context.Context, secret string)
}

func (k *microsoftAdsKind) client(src Source) (*microsoftAdsClient, error) {
	s, err := microsoftAdsSettingsOf(src.Settings)
	if err != nil {
		return nil, err
	}
	secret, err := microsoftAdsCredentials(src.Secret)
	if err != nil {
		return nil, err
	}
	return &microsoftAdsClient{kind: k, settings: s, secret: secret, keep: src.KeepSecret}, nil
}

// access holds an access token with time left. Microsoft answers each
// refresh with a new refresh token, good for about 90 days from then, and
// leaves the old one valid until its own 90 days end. A sync stores each new
// one, so a connector that syncs never runs out of them.
func (c *microsoftAdsClient) access(ctx context.Context) error {
	if c.token != "" && time.Until(c.expires) > entraTokenMargin {
		return nil
	}
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {c.settings.ClientID}, "client_secret": {c.secret.ClientSecret},
		"refresh_token": {c.secret.RefreshToken}, "scope": {microsoftAdsScope}}
	status, header, body, err := fetchLimited(ctx, c.kind.http, time.Minute, nil, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, c.kind.login+"/common/oauth2/v2.0/token", strings.NewReader(form.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		readOnly(req)
		return req, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return refused(nil, "Microsoft's sign-in could not be reached")
	}
	var reply struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Error        string `json:"error"`
	}
	_ = json.Unmarshal(body, &reply) // an answer without them is judged by its status
	switch {
	case status == http.StatusOK && reply.AccessToken != "":
		c.token, c.expires = reply.AccessToken, time.Now().Add(time.Duration(reply.ExpiresIn)*time.Second)
		if reply.RefreshToken == "" || reply.RefreshToken == c.secret.RefreshToken {
			return nil
		}
		c.secret.RefreshToken = reply.RefreshToken
		if c.keep != nil {
			secret, err := json.Marshal(c.secret)
			if err != nil {
				return fmt.Errorf("encode the Microsoft Ads credentials: %w", err)
			}
			c.keep(ctx, string(secret))
		}
		return nil
	case status == http.StatusTooManyRequests:
		return microsoftAdsLimited(header)
	case reply.Error == "invalid_grant":
		return rejectedCredential(c.kind.DisplayName(), nil, "Microsoft no longer accepts the refresh token: it was revoked, "+
			"or no sync has used it for about 90 days; get a new refresh token and enter it with the client secret and developer token")
	case reply.Error == "invalid_client" || reply.Error == "unauthorized_client":
		return rejectedCredential(c.kind.DisplayName(), nil, "Microsoft doesn't accept this application ID and client secret, or the secret expired; check them and enter them again")
	}
	return refused(nil, "Microsoft did not issue an access token (%s)", cmp.Or(reply.Error, fmt.Sprint("HTTP ", status)))
}

// microsoftAdsLimited keeps when Microsoft said the rate limit lifts; it
// counts calls over a minute when it says nothing.
func microsoftAdsLimited(header http.Header) error {
	limit := rateLimitOf(header)
	if limit == nil {
		limit = &RateLimitError{Until: time.Now().Add(time.Minute)}
	}
	return refused(limit, "Microsoft Ads is limiting this user's calls; Helix will retry once it lifts")
}

// microsoftAdsError is an error of a fault Microsoft Advertising answers
// with: Code is its number, ErrorCode its name, and Details (Detail in some
// faults) what Message leaves out.
type microsoftAdsError struct {
	Code                                int
	ErrorCode, Message, Details, Detail string
}

// microsoftAdsErrors are the errors of a fault's body, those of the request,
// of what it names, and of sign-in; none of a body that is no fault.
func microsoftAdsErrors(body []byte) []microsoftAdsError {
	var fault struct{ OperationErrors, BatchErrors, Errors []microsoftAdsError }
	_ = json.Unmarshal(body, &fault) // a body that is no fault is judged by its status
	return slices.Concat(fault.OperationErrors, fault.BatchErrors, fault.Errors)
}

// refusal words an answer to action that isn't a report's, by the errors in
// its body, else by its status. Only a refusal of the sign-in or the
// developer token is the credential's, which pauses the connector.
func (c *microsoftAdsClient) refusal(action string, status int, header http.Header, errs []microsoftAdsError) error {
	has := func(codes ...int) bool {
		return slices.ContainsFunc(errs, func(e microsoftAdsError) bool { return slices.Contains(codes, e.Code) })
	}
	switch {
	case status == http.StatusTooManyRequests, has(117, 207): // calls a minute, reports at once
		return microsoftAdsLimited(header)
	case has(105):
		return rejectedCredential(c.kind.DisplayName(), nil, "Microsoft Ads doesn't accept this sign-in or developer token (error 105); "+
			"check that the developer token is approved for production and that the user is still active in Microsoft Advertising, then enter all three secrets again")
	case has(109, 120, 122, 123, 124): // a token it says expired though just issued, and sign-ins of a kind it doesn't take
		return rejectedCredential(c.kind.DisplayName(), nil, "Microsoft Ads doesn't accept this user's sign-in: %s", errs[0].words())
	case has(106):
		return refused(nil, "the user who signed in can't read Microsoft Ads account %s of customer %s (error 106); check that the two IDs "+
			"aren't swapped, and give the user access to the account in Microsoft Advertising", c.settings.AccountID, c.settings.CustomerID)
	case has(2004):
		return refused(nil, "Microsoft Ads hasn't finished counting the days asked for yet (error 2004); Helix will retry")
	case len(errs) > 0:
		return refused(nil, "Microsoft Ads refused report %s: %s", action, errs[0].words())
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return rejectedCredential(c.kind.DisplayName(), nil, "Microsoft Ads refused report %s (HTTP %d); check account access and developer token", action, status)
	}
	return refused(nil, "Microsoft Ads report %s failed (HTTP %d)", action, status)
}

// words are what Microsoft says of e, cut to a line, with its code.
func (e microsoftAdsError) words() string {
	said := []rune(strings.Join(strings.Fields(e.Message+" "+cmp.Or(e.Details, e.Detail)), " "))
	if len(said) > 300 {
		said = append(said[:300], '…')
	}
	return fmt.Sprintf("%s (error %s)", string(said), strings.TrimSpace(fmt.Sprint(e.Code, " ", e.ErrorCode)))
}

func (c *microsoftAdsClient) call(ctx context.Context, action string, payload, out any) error {
	poll := action == "Poll"
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		if err := c.access(ctx); err != nil {
			return err
		}
		status, header, data, err := fetchLimited(ctx, c.kind.http, time.Minute, nil, func() (*http.Request, error) {
			req, err := http.NewRequest(http.MethodPost, c.kind.base+microsoftAdsPath+action, bytes.NewReader(body))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+c.token)
			req.Header.Set("CustomerId", c.settings.CustomerID)
			req.Header.Set("CustomerAccountId", c.settings.AccountID)
			req.Header.Set("DeveloperToken", c.secret.DeveloperToken)
			// An interrupted Submit is not replayed: the service can already
			// have allocated a job and does not deduplicate it.
			if poll {
				readOnly(req)
			}
			return req, nil
		})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return refused(nil, "Microsoft Ads report %s could not be reached", action)
		}
		if status == http.StatusOK {
			if json.Unmarshal(data, out) != nil {
				return refused(nil, "Microsoft Ads returned invalid report %s JSON", action)
			}
			return nil
		}
		errs := microsoftAdsErrors(data)
		// A refused call started nothing, so one refused for a token Microsoft
		// says ran out is sent again, once, whatever it asked for.
		expired := slices.ContainsFunc(errs, func(e microsoftAdsError) bool { return e.Code == 109 })
		if attempt == 0 && (expired || poll && status == http.StatusUnauthorized) {
			c.token = ""
			continue
		}
		return c.refusal(action, status, header, errs)
	}
}

func microsoftAdsDate(t time.Time) map[string]int {
	return map[string]int{"Year": t.Year(), "Month": int(t.Month()), "Day": t.Day()}
}

// submit asks for the campaign report of start to end and returns its
// request's ID.
func (c *microsoftAdsClient) submit(ctx context.Context, start, end time.Time) (string, error) {
	cols := make([]string, 0, len(microsoftAdsColumns))
	for _, col := range microsoftAdsColumns {
		cols = append(cols, col.field)
	}
	payload := map[string]any{
		"Type": "CampaignPerformanceReportRequest", "Aggregation": "Daily",
		"Format": "Csv", "FormatVersion": "2.0", "ExcludeColumnHeaders": false,
		"ExcludeReportFooter": true, "ExcludeReportHeader": true, "ReturnOnlyCompleteData": true,
		"Columns": cols, "Scope": map[string]any{"AccountIds": []string{c.settings.AccountID}},
		"Time": map[string]any{
			"CustomDateRangeStart": microsoftAdsDate(start), "CustomDateRangeEnd": microsoftAdsDate(end),
			"ReportTimeZone": "PacificTimeUSCanadaTijuana",
		},
	}
	var job struct{ ReportRequestId string }
	if err := c.call(ctx, "Submit", map[string]any{"ReportRequest": payload}, &job); err != nil {
		return "", err
	}
	if job.ReportRequestId == "" || len(job.ReportRequestId) > 40 {
		return "", refused(nil, "Microsoft Ads returned no valid report request ID")
	}
	return job.ReportRequestId, nil
}

// read gives write each row of the report of start to end. One Microsoft
// fails to build is asked for again, microsoftAdsSubmits times in all, as it
// says to: its rows are written only once a report succeeds.
func (c *microsoftAdsClient) read(ctx context.Context, start, end time.Time, write func(map[string]any) error) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	id, err := c.submit(ctx, start, end)
	if err != nil {
		return err
	}
	waited := reportWait(ctx)
	defer waited()
	for submits := 1; ; {
		var out struct {
			ReportRequestStatus struct {
				Status            string
				ReportDownloadUrl string
			}
		}
		if err := c.call(ctx, "Poll", map[string]string{"ReportRequestId": id}, &out); err != nil {
			return err
		}
		status := out.ReportRequestStatus
		switch status.Status {
		case "Success":
			if status.ReportDownloadUrl == "" {
				return nil
			} // documented no data
			waited()
			return c.download(ctx, status.ReportDownloadUrl, start, end, write)
		case "Pending":
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(c.kind.pollEvery):
			}
		case "Error":
			if submits == microsoftAdsSubmits {
				return refused(nil, "Microsoft Ads could not build the campaign report of %s to %s, asked for %d times; Helix will retry",
					start.Format(time.DateOnly), end.Format(time.DateOnly), submits)
			}
			submits++
			if id, err = c.submit(ctx, start, end); err != nil {
				return err
			}
		default:
			return refused(nil, "Microsoft Ads answered a report status Helix doesn't know (%q)", status.Status)
		}
	}
}

func (c *microsoftAdsClient) download(ctx context.Context, target string, start, end time.Time, write func(map[string]any) error) error {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return refused(nil, "Microsoft Ads returned an invalid report download URL")
	}
	var data []byte
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return refused(nil, "Microsoft Ads returned an invalid report download URL")
		}
		res, err := c.kind.files.Do(req)
		if err != nil {
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return refused(nil, "Microsoft Ads report download could not be reached")
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			return refused(nil, "Microsoft Ads report download failed (HTTP %d)", res.StatusCode)
		}
		data, err = io.ReadAll(io.LimitReader(res.Body, microsoftAdsZipLimit+1))
		res.Body.Close()
		if err != nil {
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return refused(nil, "Microsoft Ads report download was interrupted")
		}
		break
	}
	if len(data) > microsoftAdsZipLimit {
		return tableLimit(nil, "Microsoft Ads campaign_daily ZIP exceeds 64 MiB")
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) != 1 || z.File[0].FileInfo().IsDir() {
		return refused(nil, "Microsoft Ads campaign report is not a single-file ZIP")
	}
	if z.File[0].UncompressedSize64 > microsoftAdsCSVLimit {
		return tableLimit(nil, "Microsoft Ads campaign_daily CSV exceeds 256 MiB")
	}
	file, err := z.File[0].Open()
	if err != nil {
		return refused(nil, "Microsoft Ads campaign report cannot be unzipped")
	}
	defer file.Close()
	return c.csv(ctx, file, start, end, write)
}

var microsoftAdsDecimal = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
var microsoftAdsCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

func (c *microsoftAdsClient) csv(ctx context.Context, file io.Reader, start, end time.Time, write func(map[string]any) error) error {
	buffer := bufio.NewReader(file)
	if bom, _ := buffer.Peek(3); string(bom) == "\uFEFF" {
		_, _ = buffer.Discard(3) // cannot fail after Peek(3)
	}
	reader := csv.NewReader(buffer)
	reader.ReuseRecord = true
	header, err := reader.Read()
	if err != nil || len(header) != len(microsoftAdsColumns) {
		return refused(nil, "Microsoft Ads report is missing the requested CSV columns")
	}
	order := make([]microsoftAdsColumn, len(header))
	for _, col := range microsoftAdsColumns {
		i := -1
		for j, h := range header {
			if h == col.field {
				i = j
				break
			}
		}
		if i == -1 {
			return refused(nil, "Microsoft Ads report is missing CSV column %s", col.field)
		}
		order[i] = col
	}
	keys := map[[2]string]struct{}{}
	for line := 2; ; line++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		record, err := reader.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return refused(nil, "Microsoft Ads report CSV is invalid at row %d", line)
		}
		row := make(map[string]any, len(record))
		for i, col := range order {
			v := record[i]
			valid := utf8.ValidString(v) && !strings.ContainsRune(v, 0)
			var value any = v
			switch {
			case col.nullable && (v == "" || v == "--"):
				value = nil
			case col.field == "AccountId":
				valid = v == c.settings.AccountID
			case col.field == "CampaignId":
				valid = microsoftAdsID(v)
			case col.field == "TimePeriod":
				date, err := time.Parse(time.DateOnly, v)
				valid = err == nil && !date.Before(start) && !date.After(end)
			case col.field == "CurrencyCode":
				valid = microsoftAdsCurrency.MatchString(v)
			case col.kind == "number":
				n, err := strconv.ParseInt(v, 10, 64)
				valid, value = err == nil && n >= 0, n
			case col.nullable:
				valid = microsoftAdsDecimal.MatchString(v)
			}
			if !valid {
				return refused(nil, "Microsoft Ads report has invalid %s at row %d", col.field, line)
			}
			row[col.column] = value
		}
		key := [2]string{row["campaign_id"].(string), row["date"].(string)}
		if _, exists := keys[key]; exists {
			return refused(nil, "Microsoft Ads report repeats a campaign/day at row %d", line)
		}
		keys[key] = struct{}{}
		if err := write(row); err != nil {
			return err
		}
	}
}
