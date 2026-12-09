package connector

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"
	"golang.org/x/sync/errgroup"
)

// The bigquery kind reads tables of one Google Cloud project's BigQuery
// datasets through BigQuery's REST API, as a service account whose JSON key
// is the secret: it exchanges the key for a token of the read-only BigQuery
// scope, and reads every table with a query job of its own (jobs.query, its
// result paged by jobs.getQueryResults), so each read is one snapshot of the
// table. Its requests and token exchanges go through the guard.
//
// Every query runs in the settings' project and is billed to it by the
// bytes of the columns it reads. A query names the table's columns, never
// SELECT *; a connector that reads any table in full syncs at most every
// bigqueryMinInterval (MinInterval); a table with a cursor column is followed
// by change reads (bigquery_changes.go), which BigQuery prunes to the recent
// partitions when the table is partitioned by that column. A test dry-runs
// the full reads and says what they would scan.
var (
	_ IntervalFloor = (*bigqueryKind)(nil)
	_ ChangeReader  = (*bigqueryKind)(nil)
)

// bigqueryMinInterval is the least time between two scheduled syncs of a
// connector that reads any table in full: each scans the table's columns.
const bigqueryMinInterval = 6 * time.Hour

// bigqueryScope reads BigQuery and runs query jobs, and nothing more: no
// job of the kind can write, and none needs cancelling (bigqueryJobTimeout).
const bigqueryScope = "https://www.googleapis.com/auth/bigquery.readonly"

// bigqueryPageRows is the most rows one page of a result carries; BigQuery
// also caps a page at 10 MB, so a read holds at most one page.
const bigqueryPageRows = 10000

// bigqueryWait is how long one request waits for its query to finish before
// it answers that the job runs on: under the HTTP client's timeout.
const bigqueryWait = 20 * time.Second

// bigqueryJobTimeout bounds one query job, which BigQuery cancels past it;
// the read-only scope can't cancel a job, so one left by a read that stopped
// ends by then. A full read's query writes its result in minutes; the paging
// after it spends nothing.
const bigqueryJobTimeout = time.Hour

// bigqueryDryRuns caps the full reads a test dry-runs, the largest first.
const bigqueryDryRuns = 50

// bigqueryDatasetReads is how many datasets a discovery reads at once.
const bigqueryDatasetReads = 4

// BigQuerySettings are a BigQuery connector's settings; the service
// account's JSON key is its secret.
type BigQuerySettings struct {
	// Project is the project ID that holds the datasets and runs (and pays
	// for) the queries; Prepare takes the key's project_id when it is empty.
	Project string `json:"project"`
	// Datasets are read; empty reads every dataset the service account can list.
	Datasets []string `json:"datasets,omitempty"`
	// Tables limits the sync to these, as DATASET.TABLE; empty means every table.
	Tables []string `json:"tables,omitempty"`
	// CursorColumns maps a DATASET.TABLE to the column its application sets on
	// every write; a change read reads only rows past its last value.
	CursorColumns map[string]string `json:"cursor_columns,omitempty"`
}

var (
	// bigqueryProjectRE is a project ID, with a domain-scoped project's
	// domain (example.com:my-project).
	bigqueryProjectRE = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]*[a-z0-9]:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	// bigqueryDatasetRE is a dataset ID: letters, digits and underscores,
	// at most 1,024 (Prepare checks the length).
	bigqueryDatasetRE = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
)

type bigqueryKind struct {
	// base is BigQuery's API root; tokenURL is Google's token endpoint.
	base, tokenURL string
	http           *http.Client
}

func (k *bigqueryKind) Name() string        { return "bigquery" }
func (k *bigqueryKind) DisplayName() string { return "BigQuery" }

// bigqueryKey is a service account's JSON key, as Google makes it; ok is
// false unless the token exchange can sign with it.
func bigqueryKey(secret string) (key googleKey, project string, ok bool) {
	key, ok = parseGoogleKey(secret)
	var p struct {
		ProjectID string `json:"project_id"`
	}
	_ = json.Unmarshal([]byte(strings.TrimSpace(secret)), &p) // parseGoogleKey read it
	return key, p.ProjectID, ok
}

// Prepare checks the key and the settings without dialing. An empty project
// is the key's own; a dataset or table pasted with its project (my-project.sales
// or my-project:sales) is taken when the project is the settings'. Names are
// kept as typed: BigQuery's dataset and table names are case-sensitive.
func (k *bigqueryKind) Prepare(src Source) (json.RawMessage, error) {
	_, keyProject, ok := bigqueryKey(src.Secret)
	if !ok {
		return nil, invalid("paste the service account's JSON key (IAM & Admin › Service accounts › Keys › Add key › Create new key › JSON)")
	}
	var s BigQuerySettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("BigQuery settings are malformed")
	}
	s.Project = cmp.Or(strings.ToLower(strings.TrimSpace(s.Project)), keyProject)
	if !bigqueryProjectRE.MatchString(s.Project) {
		return nil, invalid("enter the project ID that holds the datasets, such as my-project-123 (the project picker in the Google Cloud console shows it)")
	}
	unprefixed := func(name string) string {
		for _, sep := range []string{".", ":"} {
			if rest, ok := strings.CutPrefix(name, s.Project+sep); ok {
				return rest
			}
		}
		return name
	}
	s.Datasets = trimmedSet(s.Datasets, unprefixed)
	for _, d := range s.Datasets {
		if !bigqueryDatasetRE.MatchString(d) || len(d) > 1024 {
			return nil, invalid("dataset %s: a dataset ID has only letters, digits and underscores, and is in project %s", d, s.Project)
		}
	}
	s.Tables = trimmedSet(s.Tables, unprefixed)
	for _, t := range s.Tables {
		dataset, name, ok := strings.Cut(t, ".")
		switch {
		case !ok || !bigqueryDatasetRE.MatchString(dataset) || len(dataset) > 1024 || !bigqueryName(name):
			return nil, invalid("name table %s as DATASET.TABLE", t)
		case len(s.Datasets) > 0 && !slices.Contains(s.Datasets, dataset):
			return nil, invalid("table %s is in dataset %s, which is not chosen", t, dataset)
		}
	}
	cursors := map[string]string{}
	for table, column := range s.CursorColumns {
		table, column = unprefixed(strings.TrimSpace(table)), strings.TrimSpace(column)
		switch {
		case table == "" || column == "":
		case !bigqueryName(column):
			return nil, invalid("cursor column %q of table %s is not a column name", column, table)
		case len(s.Tables) > 0 && !slices.Contains(s.Tables, table):
			return nil, invalid("cursor column %s names table %s, which is not chosen", column, table)
		default:
			cursors[table] = column
		}
	}
	s.CursorColumns = nil
	if len(cursors) > 0 {
		s.CursorColumns = cursors
	}
	return json.Marshal(s)
}

// bigqueryName is a table or column name a query can quote: at most 1,024
// characters, without a backtick, a backslash or a control character.
func bigqueryName(name string) bool {
	return name != "" && len(name) <= 1024 && !strings.ContainsFunc(name, func(r rune) bool {
		return r == '`' || r == '\\' || unicode.IsControl(r)
	})
}

// bigqueryIdentifier quotes a name for GoogleSQL; bigqueryName vets every
// name the settings give, and BigQuery's own names hold no backtick.
func bigqueryIdentifier(name string) string { return "`" + name + "`" }

// bigqueryTableName is DATASET.TABLE quoted, in project.
func bigqueryTableName(project, table string) string {
	dataset, name, _ := strings.Cut(table, ".")
	return bigqueryIdentifier(project) + "." + bigqueryIdentifier(dataset) + "." + bigqueryIdentifier(name)
}

// Hint is the key's service account and the last four characters of its
// key id, as the Google Workspace kind shows a key.
func (k *bigqueryKind) Hint(secret string) string {
	key, _, ok := bigqueryKey(secret)
	if !ok {
		return "…"
	}
	return key.ClientEmail + "…" + key.PrivateKeyID[max(0, len(key.PrivateKeyID)-4):]
}

// MinInterval holds a connector to one scheduled sync every
// bigqueryMinInterval unless it names its tables and gives each a cursor
// column, so no sync reads a table in full (but a reconcile). Discover
// refuses a cursor column on a table without a primary key.
func (k *bigqueryKind) MinInterval(src Source) time.Duration {
	var s BigQuerySettings
	if err := json.Unmarshal(src.Settings, &s); err != nil || len(s.Tables) == 0 {
		return bigqueryMinInterval
	}
	for _, t := range s.Tables {
		if s.CursorColumns[t] == "" {
			return bigqueryMinInterval
		}
	}
	return 0
}

// bigqueryClient runs queries for one source under one token at a time.
type bigqueryClient struct {
	kind     *bigqueryKind
	settings BigQuerySettings
	config   *jwt.Config
	mu       sync.Mutex
	token    *oauth2.Token
}

func (k *bigqueryKind) client(src Source) (*bigqueryClient, error) {
	var s BigQuerySettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return nil, invalid("BigQuery settings are malformed")
	}
	key, _, ok := bigqueryKey(src.Secret)
	if !ok {
		return nil, invalid("paste the service account's JSON key")
	}
	return &bigqueryClient{kind: k, settings: s, config: &jwt.Config{Email: key.ClientEmail, PrivateKey: []byte(key.PrivateKey),
		PrivateKeyID: key.PrivateKeyID, Scopes: []string{bigqueryScope}, TokenURL: k.tokenURL}}, nil
}

// accessToken is the token the client holds, or a new one in place of
// rejected, the token BigQuery refused. The exchange is retried on no
// answer, a 429 or a 5xx; a key or service account Google no longer has is
// an *AuthError, so the connector pauses rather than publishing nothing.
func (c *bigqueryClient) accessToken(ctx context.Context, rejected string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != nil && c.token.AccessToken != rejected && time.Until(c.token.Expiry) > googleTokenMargin {
		return c.token.AccessToken, nil
	}
	exchange := context.WithValue(ctx, oauth2.HTTPClient, c.kind.http)
	for attempt := 0; ; attempt++ {
		token, err := c.config.TokenSource(exchange).Token()
		if err == nil {
			c.token = token
			return token.AccessToken, nil
		}
		var answer *oauth2.RetrieveError
		answered := errors.As(err, &answer)
		switch {
		case ctx.Err() != nil:
			return "", ctx.Err()
		case errors.Is(err, ErrPrivateAddress):
			return "", invalid("Google's token endpoint is not on the public internet")
		case answered && answer.Response.StatusCode != http.StatusTooManyRequests && answer.Response.StatusCode < 500:
			return "", bigqueryTokenRefusal(answer)
		}
		retryAfter := ""
		if answered {
			retryAfter = answer.Response.Header.Get("Retry-After")
		}
		if attempt == maxRetries || longWait(ctx, retryAfter) {
			return "", refused(err, "could not reach Google; try again")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(retryBackoff(attempt, retryAfter)):
		}
	}
}

// bigqueryTokenRefusal says why Google's token endpoint refused the key: a
// deleted or disabled service account (invalid_client, or invalid_grant's
// "account not found") or a deleted key ("Invalid JWT Signature") is the
// credential rejected; anything else, such as a clock out of step, a
// refusal a sync retries.
func bigqueryTokenRefusal(answer *oauth2.RetrieveError) error {
	var reply struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(answer.Body, &reply) // an answer without them is judged by its status
	description := strings.ToLower(reply.Description)
	if reply.Error == "invalid_client" || reply.Error == "invalid_grant" &&
		(strings.Contains(description, "invalid jwt signature") || strings.Contains(description, "account not found")) {
		return rejectedCredential("BigQuery", nil,
			"Google rejected this service account key: the key, or its service account, was deleted or disabled; create a new JSON key and paste it")
	}
	return refused(nil, "Google refused the service account a token (%s); check the key and try again", cmp.Or(reply.Error, answer.Response.Status))
}

// bigqueryLimits are the reasons BigQuery gives a 403 or 429 it wants
// retried later.
var bigqueryLimits = []string{"rateLimitExceeded", "quotaExceeded", "backendError", "internalError"}

// call sends one request to BigQuery's v2 API with the client's token and
// returns its status and body. It retries a 429 or a 5xx (fetchWithHeader),
// a 403 for a rate limit or quota (bigqueryLimits), and a 401 once under a
// new token; a POST carries its requestId, so a retried query runs once.
func (c *bigqueryClient) call(ctx context.Context, method, path string, query url.Values, body any) (int, []byte, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return 0, nil, err
		}
	}
	target := c.kind.base + "/bigquery/v2" + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	rejected := ""
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx, rejected)
		if err != nil {
			return 0, nil, err
		}
		status, header, out, err := fetchWithHeader(ctx, c.kind.http, func() (*http.Request, error) {
			req, err := http.NewRequest(method, target, bytes.NewReader(payload))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Accept", "application/json")
			req.Header.Set("User-Agent", "helix-foundry")
			if payload != nil {
				req.Header.Set("Content-Type", "application/json")
				readOnly(req) // its requestId runs a resent query once
			}
			return req, nil
		})
		switch {
		case ctx.Err() != nil:
			return 0, nil, ctx.Err()
		case errors.Is(err, ErrPrivateAddress):
			return 0, nil, invalid("that BigQuery endpoint is not on the public internet; Helix can only reach public hosts")
		case err != nil:
			return 0, nil, refused(err, "could not reach BigQuery; try again")
		case status == http.StatusUnauthorized && rejected == "":
			rejected = token
			continue
		}
		answer := bigqueryErrorOf(status, out)
		if limited := status == http.StatusForbidden && slices.Contains(bigqueryLimits, answer.Reason); limited && attempt < maxRetries && !longWait(ctx, header.Get("Retry-After")) {
			select {
			case <-ctx.Done():
				return 0, nil, ctx.Err()
			case <-time.After(retryBackoff(attempt, header.Get("Retry-After"))):
			}
			continue
		}
		return status, out, nil
	}
}

// BigQueryError is an answer BigQuery refused a request with: its HTTP
// status, its first error's reason (accessDenied, notFound, invalidQuery…)
// and message. It rides in the RefusedError that words it for the customer.
type BigQueryError struct {
	Status          int
	Reason, Message string
}

func (e *BigQueryError) Error() string {
	return fmt.Sprintf("BigQuery %d %s: %s", e.Status, e.Reason, e.Message)
}

// bigqueryErrorOf reads an error answer's reason and message: errors[0],
// else the error's status (an API's own error format).
func bigqueryErrorOf(status int, body []byte) *BigQueryError {
	var answer struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
			Errors  []struct {
				Reason  string `json:"reason"`
				Message string `json:"message"`
			} `json:"errors"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &answer) // an answer that isn't one is said by its status
	e := &BigQueryError{Status: status, Reason: answer.Error.Status, Message: answer.Error.Message}
	if len(answer.Error.Errors) > 0 {
		e.Reason, e.Message = answer.Error.Errors[0].Reason, cmp.Or(answer.Error.Errors[0].Message, e.Message)
	}
	if e.Message == "" {
		e.Message = strings.TrimSpace(string(body[:min(len(body), 200)]))
	}
	return e
}

// refusal words an answer other than a success for the customer, naming
// the role or setting that fixes it. BigQuery's messages name only the
// customer's projects, datasets, tables and columns.
func (c *bigqueryClient) refusal(status int, body []byte) error {
	if status < 300 {
		return nil
	}
	e := bigqueryErrorOf(status, body)
	project, says := c.settings.Project, strings.TrimSuffix(e.Message, ".")
	switch {
	case status == http.StatusUnauthorized:
		return refused(e, "BigQuery refused the service account's access token; try again")
	case e.Reason == "accessNotConfigured" || e.Reason == "SERVICE_DISABLED" || strings.Contains(e.Message, "has not been used in project"):
		return refused(e, "enable the BigQuery API in project %s (APIs & Services › Library › BigQuery API)", project)
	case e.Reason == "billingNotEnabled":
		return refused(e, "BigQuery: %s; enable billing on project %s, or read from a project that has it", says, project)
	// A result over BigQuery's 10 GB answers 403 too.
	case e.Reason == "responseTooLarge":
		return refused(e, "BigQuery: %s; give the table a cursor column, so a sync reads only its changes", says)
	case status == http.StatusForbidden && strings.Contains(e.Message, "bigquery.jobs.create"):
		return refused(e, "the service account may not run queries in project %s: grant it BigQuery Job User (roles/bigquery.jobUser) on the project", project)
	case status == http.StatusForbidden && slices.Contains(bigqueryLimits, e.Reason):
		return refused(e, "BigQuery's quota or rate limit for project %s is used up; Helix will retry", project)
	case status == http.StatusForbidden:
		return refused(e, "BigQuery: %s; grant the service account BigQuery Data Viewer (roles/bigquery.dataViewer) on the dataset", says)
	case status == http.StatusNotFound:
		return refused(e, "BigQuery: %s; check the project ID and the dataset and table names, and that the service account may read them", says)
	case strings.Contains(e.Message, "without a filter over column(s)"):
		return refused(e, "BigQuery: %s; a table that requires a partition filter can't be read in full: give it a cursor column on its partitioning column, or turn off require_partition_filter", says)
	case status == http.StatusBadRequest:
		return refused(e, "BigQuery refused a query: %s", says)
	case status >= 500:
		return refused(e, "BigQuery failed the request; Helix will retry")
	}
	return refused(e, "BigQuery answered HTTP %d: %s", status, says)
}

// bigqueryField is a result column as a query's schema describes it; a
// RECORD has fields of its own, and a REPEATED one is an array.
type bigqueryField struct {
	Name   string          `json:"name"`
	Type   string          `json:"type"`
	Mode   string          `json:"mode"`
	Fields []bigqueryField `json:"fields"`
}

// bigqueryParam is one @name of a query, of a scalar type.
type bigqueryParam struct {
	Name, Type, Value string
}

func (p bigqueryParam) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{"name": p.Name, "parameterType": map[string]string{"type": p.Type},
		"parameterValue": map[string]string{"value": p.Value}})
}

// bigqueryResult is a query's answer, or one page of its result.
type bigqueryResult struct {
	JobReference struct {
		JobID    string `json:"jobId"`
		Location string `json:"location"`
	} `json:"jobReference"`
	JobComplete bool `json:"jobComplete"`
	Schema      struct {
		Fields []bigqueryField `json:"fields"`
	} `json:"schema"`
	Rows []struct {
		F []struct {
			V json.RawMessage `json:"v"`
		} `json:"f"`
	} `json:"rows"`
	TotalRows           string `json:"totalRows"`
	PageToken           string `json:"pageToken"`
	TotalBytesProcessed string `json:"totalBytesProcessed"`
}

// dryRun is the bytes a query would scan, as BigQuery bills it; it runs
// nothing and spends nothing.
func (c *bigqueryClient) dryRun(ctx context.Context, statement string) (int64, error) {
	result, err := c.post(ctx, statement, nil, true)
	if err != nil {
		return 0, err
	}
	n, _ := strconv.ParseInt(result.TotalBytesProcessed, 10, 64) // an emulator leaves it out
	return n, nil
}

// post runs jobs.query: GoogleSQL with named parameters, timestamps as
// microseconds, labelled so the customer finds Helix's jobs and their cost
// in INFORMATION_SCHEMA.JOBS.
func (c *bigqueryClient) post(ctx context.Context, statement string, params []bigqueryParam, dry bool) (bigqueryResult, error) {
	request := map[string]any{
		"query": statement, "useLegacySql": false, "dryRun": dry, "requestId": uuid.NewString(),
		"maxResults": bigqueryPageRows, "timeoutMs": bigqueryWait.Milliseconds(),
		"jobTimeoutMs":  strconv.FormatInt(bigqueryJobTimeout.Milliseconds(), 10),
		"formatOptions": map[string]bool{"useInt64Timestamp": true}, "labels": map[string]string{"source": "helix-foundry"},
	}
	if len(params) > 0 {
		request["parameterMode"], request["queryParameters"] = "NAMED", params
	}
	status, out, err := c.call(ctx, http.MethodPost, "/projects/"+url.PathEscape(c.settings.Project)+"/queries", nil, request)
	if err != nil {
		return bigqueryResult{}, err
	}
	return c.decode(status, out)
}

func (c *bigqueryClient) decode(status int, out []byte) (bigqueryResult, error) {
	var result bigqueryResult
	if err := c.refusal(status, out); err != nil {
		return result, err
	}
	if err := json.Unmarshal(out, &result); err != nil {
		return result, fmt.Errorf("decode BigQuery's answer: %w", err)
	}
	return result, nil
}

// query runs statement and calls each for every row of its result, a page
// at a time, in order: a job still running is waited for, then every page
// read by its token. A page that gives back the token it was asked with, a
// row that doesn't fit the schema, or a result whose rows don't add up to
// its totalRows fails the read: ending early would publish a partial table.
func (c *bigqueryClient) query(ctx context.Context, statement string, params []bigqueryParam, each func([]bigqueryField, []json.RawMessage) error) error {
	result, err := c.post(ctx, statement, params, false)
	if err != nil {
		return err
	}
	job := result.JobReference
	page := func(token string) (bigqueryResult, error) {
		q := url.Values{"maxResults": {strconv.Itoa(bigqueryPageRows)}, "timeoutMs": {strconv.FormatInt(bigqueryWait.Milliseconds(), 10)},
			"formatOptions.useInt64Timestamp": {"true"}}
		if job.Location != "" {
			q.Set("location", job.Location)
		}
		if token != "" {
			q.Set("pageToken", token)
		}
		status, out, err := c.call(ctx, http.MethodGet, "/projects/"+url.PathEscape(c.settings.Project)+"/queries/"+url.PathEscape(job.JobID), q, nil)
		if err != nil {
			return bigqueryResult{}, err
		}
		return c.decode(status, out)
	}
	for !result.JobComplete {
		if job.JobID == "" {
			return fmt.Errorf("bigquery ran the query on but named no job")
		}
		if result, err = page(""); err != nil {
			return err
		}
	}
	fields := result.Schema.Fields
	var read int64
	for {
		for _, row := range result.Rows {
			if len(row.F) != len(fields) {
				return fmt.Errorf("bigquery: a row of %d values for %d columns", len(row.F), len(fields))
			}
			values := make([]json.RawMessage, len(row.F))
			for i, cell := range row.F {
				values[i] = cell.V
			}
			if err := each(fields, values); err != nil {
				return err
			}
			read++
		}
		if result.PageToken == "" {
			break
		}
		token := result.PageToken
		if result, err = page(token); err != nil {
			return err
		}
		if result.PageToken == token {
			return fmt.Errorf("bigquery: a page gives back the token it was asked with")
		}
	}
	if total, err := strconv.ParseInt(cmp.Or(result.TotalRows, "0"), 10, 64); err != nil || total != read {
		return fmt.Errorf("bigquery: read %d rows of a result of %s", read, result.TotalRows)
	}
	return nil
}

// rows runs a SELECT and writes each row as one JSON object, its columns in
// order, as bigqueryValue maps them: full and change reads both encode here,
// so a row's bytes match.
func (c *bigqueryClient) rows(ctx context.Context, statement string, params []bigqueryParam, write func([]byte) error) error {
	return c.query(ctx, statement, params, func(fields []bigqueryField, row []json.RawMessage) error {
		encoded, err := bigqueryRecord(fields, row)
		if err != nil {
			return err
		}
		return write(encoded)
	})
}

// texts is a query's rows as text: what Discover's INFORMATION_SCHEMA
// queries read, every column a STRING or INT64 that arrives as text; a
// NULL is "".
func (c *bigqueryClient) texts(ctx context.Context, statement string, params []bigqueryParam, each func(row []string) error) error {
	return c.query(ctx, statement, params, func(_ []bigqueryField, row []json.RawMessage) error {
		values := make([]string, len(row))
		for i, v := range row {
			if string(v) != "null" && json.Unmarshal(v, &values[i]) != nil {
				return fmt.Errorf("bigquery: value %s is not text", v)
			}
		}
		return each(values)
	})
}

// bigqueryRecord is a row or STRUCT as one JSON object of its fields, in order.
func bigqueryRecord(fields []bigqueryField, values []json.RawMessage) (json.RawMessage, error) {
	names, out := make([]string, len(fields)), make([]any, len(fields))
	for i, f := range fields {
		var err error
		names[i] = f.Name
		if out[i], err = bigqueryValue(f, values[i]); err != nil {
			return nil, fmt.Errorf("column %s: %w", f.Name, err)
		}
	}
	return jsonObject(names, out)
}

// bigqueryValue is the JSON value of one result value, which the REST API
// sends as text in its f/v encoding: INT64 as a JSON number of its exact
// digits; FLOAT64 as a number (NaN and infinities as strings); NUMERIC and
// BIGNUMERIC as their exact digits in a string (never a float); BOOL as a
// boolean; TIMESTAMP, which arrives as microseconds since the epoch, in ISO
// 8601 UTC; DATETIME in ISO 8601 without a zone; DATE, TIME, GEOGRAPHY (its
// WKT), INTERVAL, RANGE and STRING as their text; BYTES as the base64 it
// arrives in; JSON as the JSON it holds; a STRUCT as an object of its fields
// and a REPEATED field as an array, each value mapped the same way.
func bigqueryValue(f bigqueryField, raw json.RawMessage) (any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if f.Mode == "REPEATED" {
		var items []struct {
			V json.RawMessage `json:"v"`
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, fmt.Errorf("array %s", raw)
		}
		scalar := f
		scalar.Mode = "NULLABLE"
		out := make([]any, len(items))
		for i, item := range items {
			var err error
			if out[i], err = bigqueryValue(scalar, item.V); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	typ := strings.ToUpper(f.Type)
	if typ == "RECORD" || typ == "STRUCT" {
		var record struct {
			F []struct {
				V json.RawMessage `json:"v"`
			} `json:"f"`
		}
		if err := json.Unmarshal(raw, &record); err != nil || len(record.F) != len(f.Fields) {
			return nil, fmt.Errorf("struct %s", raw)
		}
		values := make([]json.RawMessage, len(record.F))
		for i, v := range record.F {
			values[i] = v.V
		}
		return bigqueryRecord(f.Fields, values)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("value %s is not text", raw)
	}
	switch typ {
	case "INTEGER", "INT64":
		if _, err := strconv.ParseInt(s, 10, 64); err != nil {
			return nil, fmt.Errorf("integer %q", s)
		}
		return json.Number(s), nil
	case "FLOAT", "FLOAT64":
		v, err := strconv.ParseFloat(s, 64)
		switch {
		case err != nil && !strings.EqualFold(s, "NaN") && !strings.Contains(strings.ToLower(s), "inf"):
			return nil, fmt.Errorf("float %q", s)
		case err != nil || math.IsNaN(v) || math.IsInf(v, 0):
			return s, nil
		}
		return json.Number(strconv.FormatFloat(v, 'g', -1, 64)), nil
	case "NUMERIC", "BIGNUMERIC", "DECIMAL", "BIGDECIMAL":
		if _, ok := new(big.Rat).SetString(s); !ok {
			return nil, fmt.Errorf("numeric %q", s)
		}
		return s, nil
	case "BOOLEAN", "BOOL":
		return strconv.ParseBool(s)
	case "TIMESTAMP":
		at, err := bigqueryTimestamp(s)
		if err != nil {
			return nil, err
		}
		return at.Format(time.RFC3339Nano), nil
	case "DATETIME":
		return strings.Replace(s, " ", "T", 1), nil
	case "BYTES":
		if _, err := base64.StdEncoding.DecodeString(s); err != nil {
			return nil, fmt.Errorf("bytes %q", s)
		}
		return s, nil
	case "JSON":
		if !json.Valid([]byte(s)) {
			return nil, fmt.Errorf("json %q", s)
		}
		return json.RawMessage(s), nil
	}
	return s, nil
}

// bigqueryTimestamp reads a TIMESTAMP as the REST API sends it: microseconds
// since the epoch (useInt64Timestamp), or the seconds it sends without that
// option, in decimal or E notation (1.7E9), read exactly, as a UTC time.
func bigqueryTimestamp(s string) (time.Time, error) {
	if micros, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.UnixMicro(micros).UTC(), nil
	}
	seconds, ok := new(big.Rat).SetString(s)
	if !ok {
		return time.Time{}, fmt.Errorf("timestamp %q", s)
	}
	micros := seconds.Mul(seconds, big.NewRat(1_000_000, 1))
	if !micros.IsInt() || !micros.Num().IsInt64() {
		return time.Time{}, fmt.Errorf("timestamp %q", s)
	}
	return time.UnixMicro(micros.Num().Int64()).UTC(), nil
}

// bigqueryDataset is one dataset discovery reads, and why it can't when it
// can't: its INFORMATION_SCHEMA refused or not found.
type bigqueryDataset struct {
	name, unavailable string
}

// bigqueryTable is what discovery learns of a table beyond Table: the
// column it is partitioned by and its logical bytes, which order the dry runs.
type bigqueryTable struct {
	partition string
	bytes     int64
}

func (k *bigqueryKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	s := c.settings
	datasets := s.Datasets
	if len(datasets) == 0 {
		if datasets, err = c.datasets(ctx); err != nil {
			return Discovery{}, err
		}
	}
	tables, extra := newTableSet(), map[string]*bigqueryTable{}
	read := make([]bigqueryDataset, len(datasets))
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(bigqueryDatasetReads)
	for i, dataset := range datasets {
		g.Go(func() error {
			read[i].name = dataset
			found, info, err := c.dataset(gctx, dataset)
			var (
				refusal *BigQueryError
				worded  *RefusedError
			)
			switch {
			// A dataset the service account may not read, or that isn't
			// there, is unavailable; a project it may not query in is not
			// one dataset's, and fails the test.
			case errors.As(err, &refusal) && errors.As(err, &worded) && (refusal.Status == http.StatusNotFound ||
				refusal.Status == http.StatusForbidden && refusal.Reason == "accessDenied" && !strings.Contains(refusal.Message, "bigquery.jobs.create")):
				read[i].unavailable = worded.Message
				return nil
			case err != nil:
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			for _, t := range found {
				*tables.table(t.Name) = t
			}
			maps.Copy(extra, info)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return Discovery{}, err
	}
	for _, table := range slices.Sorted(maps.Keys(s.CursorColumns)) {
		column := s.CursorColumns[table]
		t, ok := tables.byName[table]
		if !ok {
			return Discovery{}, invalid("cursor column %s names table %s, which is not in the datasets read", column, table)
		}
		switch typ := bigqueryColumnType(*t, column); {
		case typ == "":
			return Discovery{}, invalid("table %s has no column %s to use as its cursor", table, column)
		case bigqueryCursorKind(typ) == "":
			return Discovery{}, invalid("cursor column %s of table %s is %s; choose a TIMESTAMP, DATETIME, DATE or INT64 column", column, table, typ)
		case len(t.PrimaryKey) == 0:
			// Changes merge by key, so a keyless table is read in full on
			// every sync whatever its cursor; MinInterval lifts the floor on
			// cursor columns alone, so a keyless one is refused here.
			return Discovery{}, invalid("table %s has no primary key, so its changes can't be followed: declare one "+
				"(ALTER TABLE … ADD PRIMARY KEY (…) NOT ENFORCED) or remove its cursor column", table)
		}
	}
	d, err := tables.discovery(s.Tables)
	if err != nil {
		return Discovery{}, err
	}
	for _, ds := range read {
		if ds.unavailable != "" {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: ds.name, Reason: ds.unavailable})
		}
	}
	// No table at all is access lost, or nothing yet to read: a sync that
	// took it would publish every table empty, so it fails instead.
	if len(d.Tables) == 0 {
		why := "the datasets hold no table"
		if len(datasets) == 0 {
			why = "it can see no dataset: grant it BigQuery Data Viewer (roles/bigquery.dataViewer) on the datasets to read"
		} else if len(d.Unavailable) > 0 {
			why = d.Unavailable[0].Name + ": " + d.Unavailable[0].Reason
		}
		return Discovery{}, refused(nil, "the service account can read no table in project %s; %s", s.Project, why)
	}
	if !src.ForSync {
		if d.Warnings, err = c.warnings(ctx, &d, extra); err != nil {
			return Discovery{}, err
		}
	}
	return d, nil
}

// datasets lists the project's datasets the service account can see
// (BigQuery Data Viewer grants it the datasets.get each needs).
func (c *bigqueryClient) datasets(ctx context.Context) ([]string, error) {
	var names []string
	q := url.Values{"maxResults": {"1000"}}
	for page := 0; ; page++ {
		if page == maxGooglePages {
			return nil, fmt.Errorf("bigquery: more than %d pages of datasets", maxGooglePages)
		}
		status, out, err := c.call(ctx, http.MethodGet, "/projects/"+url.PathEscape(c.settings.Project)+"/datasets", q, nil)
		if err != nil {
			return nil, err
		}
		if err := c.refusal(status, out); err != nil {
			return nil, err
		}
		var list struct {
			Datasets []struct {
				Reference struct {
					DatasetID string `json:"datasetId"`
				} `json:"datasetReference"`
			} `json:"datasets"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(out, &list); err != nil {
			return nil, fmt.Errorf("decode BigQuery's datasets: %w", err)
		}
		for _, d := range list.Datasets {
			names = append(names, d.Reference.DatasetID)
		}
		if list.NextPageToken == "" {
			slices.Sort(names)
			return names, nil
		}
		if list.NextPageToken == q.Get("pageToken") {
			return nil, fmt.Errorf("bigquery: a page of datasets gives back the token it was asked with")
		}
		q.Set("pageToken", list.NextPageToken)
	}
}

// dataset reads one dataset's base tables from its INFORMATION_SCHEMA: their
// columns (a STRUCT's and ARRAY's full type, as COLUMNS writes it), which
// one the table is partitioned by, its declared primary and foreign keys
// (unenforced in BigQuery, as Snowflake's are), and its rows and logical
// bytes from __TABLES__. Each query bills BigQuery's minimum of 10 MB.
func (c *bigqueryClient) dataset(ctx context.Context, dataset string) ([]Table, map[string]*bigqueryTable, error) {
	schema := bigqueryIdentifier(c.settings.Project) + "." + bigqueryIdentifier(dataset)
	byName, order, extra := map[string]*Table{}, []string{}, map[string]*bigqueryTable{}
	if err := c.texts(ctx, `SELECT c.table_name, c.column_name, c.data_type, c.is_nullable, c.is_partitioning_column
FROM `+schema+`.INFORMATION_SCHEMA.COLUMNS AS c JOIN `+schema+`.INFORMATION_SCHEMA.TABLES AS t ON t.table_name = c.table_name
WHERE t.table_type = 'BASE TABLE' AND c.is_hidden = 'NO'
ORDER BY c.table_name, c.ordinal_position`, nil, func(row []string) error {
		name := dataset + "." + row[0]
		t, ok := byName[name]
		if !ok {
			t = &Table{Name: name}
			byName[name], extra[name] = t, &bigqueryTable{}
			order = append(order, name)
		}
		t.Columns = append(t.Columns, Column{Name: row[1], Type: row[2], Nullable: row[3] == "YES"})
		if row[4] == "YES" {
			extra[name].partition = row[1]
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	// A foreign key names its referenced columns in CONSTRAINT_COLUMN_USAGE,
	// by the constraint's name: one of one column, whose referenced table is
	// one table, becomes a ForeignKey; a composite one names no single column.
	type constraint struct {
		table, kind      string
		columns, targets []string
	}
	constraints := map[string]*constraint{}
	if err := c.texts(ctx, `SELECT k.table_name, k.constraint_name, t.constraint_type, k.column_name, u.table_schema, u.table_name, u.column_name
FROM `+schema+`.INFORMATION_SCHEMA.KEY_COLUMN_USAGE AS k
JOIN `+schema+`.INFORMATION_SCHEMA.TABLE_CONSTRAINTS AS t ON t.constraint_name = k.constraint_name AND t.table_name = k.table_name
LEFT JOIN `+schema+`.INFORMATION_SCHEMA.CONSTRAINT_COLUMN_USAGE AS u ON t.constraint_type = 'FOREIGN KEY' AND u.constraint_name = k.constraint_name
ORDER BY k.table_name, k.constraint_name, k.ordinal_position`, nil, func(row []string) error {
		id := row[0] + "\x00" + row[1]
		k, ok := constraints[id]
		if !ok {
			k = &constraint{table: dataset + "." + row[0], kind: row[2]}
			constraints[id] = k
		}
		if !slices.Contains(k.columns, row[3]) {
			k.columns = append(k.columns, row[3])
		}
		if target := row[4] + "." + row[5] + "\x00" + row[6]; row[6] != "" && !slices.Contains(k.targets, target) {
			k.targets = append(k.targets, target)
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	for _, id := range slices.Sorted(maps.Keys(constraints)) {
		k := constraints[id]
		t, ok := byName[k.table]
		switch {
		case !ok:
		case k.kind == "PRIMARY KEY":
			t.PrimaryKey = k.columns
		case k.kind == "FOREIGN KEY" && len(k.columns) == 1 && len(k.targets) == 1:
			table, column, _ := strings.Cut(k.targets[0], "\x00")
			t.ForeignKeys = append(t.ForeignKeys, ForeignKey{Column: k.columns[0], ReferencedTable: table, ReferencedColumn: column})
		}
	}
	if err := c.texts(ctx, "SELECT table_id, CAST(row_count AS STRING), CAST(size_bytes AS STRING) FROM "+schema+".`__TABLES__`", nil,
		func(row []string) error {
			if t, ok := byName[dataset+"."+row[0]]; ok {
				if n, err := strconv.ParseInt(row[1], 10, 64); err == nil {
					t.EstimatedRows = &n
				}
				extra[t.Name].bytes, _ = strconv.ParseInt(row[2], 10, 64) // unknown sizes sort last
			}
			return nil
		}); err != nil {
		return nil, nil, err
	}
	tables := make([]Table, len(order))
	for i, name := range order {
		tables[i] = *byName[name]
	}
	return tables, extra, nil
}

// warnings are what a test says the settings cost: the tables read in full
// on every sync, with the bytes a dry run of their reads would scan (the 50
// largest), and the cursor columns a change read can't prune by, as the
// table isn't partitioned by them. A dry run BigQuery refuses (a table that
// requires a partition filter) is that table's Problem, which a sync would
// meet too.
func (c *bigqueryClient) warnings(ctx context.Context, d *Discovery, extra map[string]*bigqueryTable) ([]string, error) {
	s := c.settings
	var full, unpruned []*Table
	for i := range d.Tables {
		t := &d.Tables[i]
		column := s.CursorColumns[t.Name]
		switch {
		case len(s.Tables) > 0 && !slices.Contains(s.Tables, t.Name):
		case column == "":
			full = append(full, t)
		case !strings.EqualFold(extra[t.Name].partition, column):
			unpruned = append(unpruned, t)
		}
	}
	runs := slices.SortedFunc(slices.Values(slices.Concat(full, unpruned)), func(a, b *Table) int {
		return cmp.Or(cmp.Compare(extra[b.Name].bytes, extra[a.Name].bytes), cmp.Compare(a.Name, b.Name))
	})
	runs = runs[:min(len(runs), bigqueryDryRuns)]
	scanned := map[string]int64{}
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(8)
	for _, t := range runs {
		g.Go(func() error {
			n, err := c.dryRun(gctx, bigquerySelect(s.Project, *t))
			var refusal *RefusedError
			switch {
			case errors.As(err, &refusal):
				mu.Lock()
				t.Problem = refusal.Message
				mu.Unlock()
			case err != nil:
				return err
			}
			mu.Lock()
			scanned[t.Name] = n
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	var warnings []string
	if len(full) > 0 {
		var total int64
		for _, t := range full {
			total += scanned[t.Name]
		}
		w := fmt.Sprintf("%d tables have no cursor column, so every sync reads them in full, at most every %s", len(full), bigqueryMinInterval)
		if len(full) == 1 {
			w = fmt.Sprintf("1 table has no cursor column, so every sync reads it in full, at most every %s", bigqueryMinInterval)
		}
		if total > 0 {
			w += fmt.Sprintf(", and each full read scans about %s in project %s (on-demand: $6.25 per TiB)", FormatBytes(total), s.Project)
		}
		warnings = append(warnings, w+": give the large ones a cursor column (a timestamp the application sets on every write) to read only their changes")
	}
	for _, t := range unpruned {
		w := fmt.Sprintf("table %s isn't partitioned by its cursor column %s, so each change read scans the whole table's columns", t.Name, s.CursorColumns[t.Name])
		if n := scanned[t.Name]; n > 0 {
			w += fmt.Sprintf(" (about %s)", FormatBytes(n))
		}
		warnings = append(warnings, w+": partition it by that column, so a change read scans only its recent partitions")
	}
	return warnings, nil
}

// bigquerySelect reads a table's discovered columns, named: never SELECT *,
// since BigQuery bills every column a query names.
func bigquerySelect(project string, t Table) string {
	columns := make([]string, len(t.Columns))
	for i, col := range t.Columns {
		columns[i] = bigqueryIdentifier(col.Name)
	}
	return "SELECT " + strings.Join(columns, ", ") + " FROM " + bigqueryTableName(project, t.Name)
}

// Sync reads every row of one table in one query job, its result's pages in order.
func (k *bigqueryKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	c, err := k.client(src)
	if err != nil {
		return table, err
	}
	if len(table.Columns) == 0 {
		return table, fmt.Errorf("bigquery table %s has no columns to read", table.Name)
	}
	return table, c.rows(ctx, bigquerySelect(c.settings.Project, table), nil, w.WriteJSON)
}
