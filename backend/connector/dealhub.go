package connector

import (
	"bytes"
	"cmp"
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/time/rate"

	"github.com/helixdb/helix-foundry/backend/config"
)

// dealhubKind reads a DealHub CPQ instance through its Open APIs (the Quote
// API v2, and v1 for users, versions, products and quote documents) with an
// API token a CPQ administrator makes in Control Panel › System Settings ›
// API Settings: a client ID and a client secret, sent as
// "Bearer <client ID>.<client secret>", or, for a token that is one secret,
// the secret alone. Each instance answers on its own DealHub host
// (service-us2.dealhub.io in the US, service-eu2.dealhub.io in the EU,
// api.dealhub.io, or a sandbox's), which the settings name and the requests
// reach through the Guard.
//
// DealHub lists no changes: no modified-since filter, no update time on a
// quote and no deletes, so every sync reads everything, at most once a day
// (MinInterval). Quotes are listed by offset 50 at a time, which DealHub
// caps at an offset of 10,000: an instance with more quotes than it lists
// that way fails the read rather than publish part of them. DealHub gives
// no count and documents no order, so each page starts at the last quote
// of the one before: a page that doesn't hold it means quotes moved while
// the list was read (one left it, and the next ones moved back past the
// page read), and the list is read again from the start.
//
// DealHub's own advice for a whole read is to list ids and then read each
// quote (the list's details time out in bulk), so a sync makes one request
// per quote, and one per quote document it doesn't hold. DealHub publishes
// no rate limit, so a token's requests are paced to three a second, a rate
// limit is waited out as it asks and a server error retried a few times.
// A read waits on up to dealhubInFlight requests at once within that pace,
// so a slow answer doesn't hold back the next: DealHub's most quotes
// (about 10,050, with 1,000 PDFs) take about an hour at the pace, within
// an attempt, as long as DealHub answers within about a second. A quote's
// PDF is optional: one DealHub fails to give (a server error, a timeout,
// words the read doesn't know) is left as the stream holds it, and after
// dealhubDocFailures in a row the read asks for no more PDFs this sync.
//
// Dates come as "yyyy-mm-dd hh:mm:ss" with no zone. DealHub's schema calls
// creation and submission dates GMT, and every date of a quote shares the
// one format, so each is stored as that instant in UTC (RFC 3339, with Z):
// a time Helix types as an instant, rather than a wall-clock text no zone
// places. A date that is a day alone stays that day.
type dealhubKind struct {
	// base is a host's API root, "{host}" where the host goes; tests give
	// one without it, which every host's requests reach.
	base string
	http *http.Client

	mu sync.Mutex
	// paces holds the limiter of each token in use, by the token's hash.
	paces map[[sha256.Size]byte]*rate.Limiter
}

var (
	_ PassKind      = (*dealhubKind)(nil)
	_ IntervalFloor = (*dealhubKind)(nil)
	_ Targeted      = (*dealhubKind)(nil)
)

// dealhubMinInterval is the least time between two scheduled syncs: each
// reads every quote, one request each, against an instance its people use.
const dealhubMinInterval = 24 * time.Hour

// dealhubEvery paces one token's requests (three a second, one at a time),
// and dealhubServerRetries is how often a server error is asked again.
// Tests replace them.
var (
	dealhubEvery         = time.Second / 3
	dealhubServerRetries = 3
)

// dealhubInFlight is how many of a read's requests wait on DealHub at once,
// still sent at dealhubEvery's pace; dealhubDocFailures is how many quote
// PDFs in a row DealHub may fail to give before a read asks for no more,
// and dealhubListTries how often a read lists the quotes before it gives
// up on a list that keeps moving. Tests replace them.
var (
	dealhubInFlight    = 4
	dealhubDocFailures = 10
	dealhubListTries   = 3
)

// DealHub's paging: a quote list page holds at most 50 quotes and a product
// page 1,000, and neither list takes an offset past 10,000. Tests shrink
// them.
var (
	dealhubQuotePage   = 50
	dealhubProductPage = 1000
	dealhubMaxOffset   = 10_000
)

var (
	// dealhubHostRE is a DealHub host: one name under dealhub.io.
	dealhubHostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.dealhub\.io$`)
	// dealhubNameRE is a field name a row keeps; a name of any other shape
	// is not one DealHub documents and is left out.
	dealhubNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	// dealhubTimeRE is a date and time as DealHub writes them.
	dealhubTimeRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$`)
	// dealhubTagRE is a markup tag in a playbook question's text.
	dealhubTagRE = regexp.MustCompile(`<[^>]*>`)
	// dealhubExternalIDRE is an id a document can take as its external id.
	dealhubExternalIDRE = regexp.MustCompile(`^[!-~]{1,255}$`)
)

// The 400s DealHub answers that a read tells apart by their words (its
// error references, v1 and v2).
var (
	// dealhubNotFoundRE: the quote, version or user named is gone.
	dealhubNotFoundRE = regexp.MustCompile(`(?i)^entity \(.*\) not found`)
	// dealhubNoVersionRE: the instance has no active version.
	dealhubNoVersionRE = regexp.MustCompile(`(?i)no active version|could not find the 'active' version`)
	// dealhubDraftRE: a draft quote, which has no document (and, the Quote
	// API's reference says, may have no details).
	dealhubDraftRE = regexp.MustCompile(`(?i)\bdraft\b`)
	// dealhubNoPDFRE: a submitted quote that has no PDF to give: generated
	// as Word or Excel, with no template, or by a playbook without PDFs.
	dealhubNoPDFRE = regexp.MustCompile(`(?i)does not have a template|is not supported by the quote playbook|^cannot generate .* for the submitted quote`)
	// dealhubUnauthenticatedRE: DealHub's word for a token it rejects.
	dealhubUnauthenticatedRE = regexp.MustCompile(`(?i)^unauthenticated\.?$`)
)

// dealhubUserLeftOut are the users' contact fields a table doesn't keep: a
// person's phone numbers and street address.
var dealhubUserLeftOut = []string{"phone", "mobile", "fax", "street", "city", "state", "postal_code"}

// dealhubQuoteDocuments is each submitted quote's PDF.
var dealhubQuoteDocuments = Stream{Name: "quote_documents", Table: "quotes", Title: "Quote documents", Format: PDF,
	Description: "The PDF of each quote submitted in DealHub (never a draft), as DealHub generates it from the quote's " +
		"template, one document each: the newest 1,000 by when they were won, else submitted. Its text is read once, " +
		"as an uploaded PDF's is. The quotes table names each one's opportunity, account, contact, totals and status; " +
		"a quote generated as Word or Excel only has none."}

// dealhubQuoteTables are the tables one read of the quotes fills.
var dealhubQuoteTables = []string{"quotes", "quote_line_items", "quote_answers", "quote_approvals"}

// dealhubTables are every table, in the order a discovery lists them.
var dealhubTables = []Table{
	{Name: "quotes", PrimaryKey: []string{"dealhub_quote_id"},
		ForeignKeys: []ForeignKey{foreignKey("version_id", "versions", "version_id")}},
	{Name: "quote_line_items", PrimaryKey: []string{"dealhub_quote_id", "id"},
		ForeignKeys: []ForeignKey{foreignKey("dealhub_quote_id", "quotes", "dealhub_quote_id")}},
	{Name: "quote_answers", PrimaryKey: []string{"dealhub_quote_id", "position"},
		ForeignKeys: []ForeignKey{foreignKey("dealhub_quote_id", "quotes", "dealhub_quote_id")}},
	{Name: "quote_approvals", PrimaryKey: []string{"dealhub_quote_id", "position"},
		ForeignKeys: []ForeignKey{foreignKey("dealhub_quote_id", "quotes", "dealhub_quote_id")}},
	{Name: "users", PrimaryKey: []string{"id"}},
	{Name: "versions", PrimaryKey: []string{"version_id"}},
	{Name: "products", PrimaryKey: []string{"version_id", "sku"},
		ForeignKeys: []ForeignKey{foreignKey("version_id", "versions", "version_id")}},
}

// DealhubSettings are the instance's host and the API token's client ID
// (empty for a token that is one secret); the secret is the credential.
type DealhubSettings struct {
	Host     string `json:"host"`
	ClientID string `json:"client_id,omitempty"`
}

func (k *dealhubKind) Name() string        { return "dealhub" }
func (k *dealhubKind) DisplayName() string { return "DealHub" }

// MinInterval keeps a connector to one scheduled sync a day (dealhubMinInterval).
func (k *dealhubKind) MinInterval(Source) time.Duration { return dealhubMinInterval }

func (k *dealhubKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 0) }

// Streams are the quotes' PDFs, always.
func (k *dealhubKind) Streams(Source) []Stream { return []Stream{dealhubQuoteDocuments} }

// Prepare takes the host (a name under dealhub.io, typed as a host or a URL
// on it, https only), a client ID with no space or dot, and a secret with
// no space.
func (k *dealhubKind) Prepare(src Source) (json.RawMessage, error) {
	secret := strings.TrimSpace(src.Secret)
	if secret == "" || len(secret) > 1024 || strings.ContainsFunc(secret, dealhubSpace) {
		return nil, invalid("enter the client secret of a DealHub API token, made in Control Panel › System Settings › API Settings")
	}
	var s DealhubSettings
	dec := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, invalid("this connector takes a DealHub host and a client ID")
	}
	host, err := dealhubHost(s.Host)
	if err != nil {
		return nil, err
	}
	s.Host = host
	s.ClientID = strings.TrimSpace(s.ClientID)
	if len(s.ClientID) > 256 || strings.ContainsFunc(s.ClientID, func(r rune) bool { return dealhubSpace(r) || r == '.' }) {
		return nil, invalid("a DealHub client ID has no spaces or dots; copy it from Control Panel › System Settings › API Settings")
	}
	return json.Marshal(s)
}

func dealhubSpace(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }

// dealhubHost is the host a person typed: a host or any URL on it, https
// only, under dealhub.io.
func dealhubHost(typed string) (string, error) {
	typed = strings.ToLower(strings.TrimSpace(typed))
	refusal := invalid("choose your DealHub instance's host: service-us2.dealhub.io (US), service-eu2.dealhub.io (EU), " +
		"api.dealhub.io, or another <name>.dealhub.io host, such as a sandbox's")
	if typed == "" {
		return "", refusal
	}
	if !strings.Contains(typed, "://") {
		typed = "https://" + typed
	}
	u, err := url.Parse(typed)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || strings.HasSuffix(u.Host, ":") ||
		!dealhubHostRE.MatchString(u.Hostname()) {
		return "", refusal
	}
	return u.Hostname(), nil
}

func (k *dealhubKind) settings(src Source) (DealhubSettings, error) {
	var s DealhubSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil || !dealhubHostRE.MatchString(s.Host) {
		return s, invalid("these DealHub settings can't be read; choose the host again")
	}
	return s, nil
}

// Target is the host the token is sent to.
func (k *dealhubKind) Target(settings json.RawMessage) (string, error) {
	s, err := k.settings(Source{Settings: settings})
	return s.Host, err
}

// Discover proves the token on the quote list, which any token reads, and
// lists the tables. Versions and users are read whole (both are one
// answer); a token DealHub doesn't let read them (their APIs want an
// administrator's) leaves them, and products, unavailable, and so does an
// instance with no active version for products. A token that reads no
// quote, user or version is refused: DealHub always has the token's
// administrator and a version. A test also reads up to five quotes in full
// for the previews.
func (k *dealhubKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	limit := 1
	if !src.ForSync {
		limit = 5
	}
	listed, _, err := c.quotePage(ctx, 0, limit)
	if err != nil {
		return Discovery{}, err
	}
	unavailable, previews := map[string]string{}, map[string][]json.RawMessage{}
	versions, reason, err := c.versions(ctx)
	switch {
	case err != nil:
		return Discovery{}, err
	case reason != "":
		unavailable["versions"], unavailable["products"] = reason, reason
	}
	active := dealhubActive(versions)
	if reason == "" && len(active) == 0 {
		unavailable["products"] = "DealHub has no active version, so it has no product catalog to read; activate a version in DealHub"
	}
	if _, out := unavailable["products"]; !out {
		products, why, err := c.productPage(ctx, active[0], 0, limit)
		switch {
		case err != nil:
			return Discovery{}, err
		case why != "":
			unavailable["products"] = why
		default:
			previews["products"] = dealhubPreview(products)
		}
	}
	users, why, err := c.users(ctx)
	switch {
	case err != nil:
		return Discovery{}, err
	case why != "":
		unavailable["users"] = why
	}
	if len(listed) == 0 && len(users) == 0 && len(versions) == 0 {
		return Discovery{}, refused(nil, "this DealHub token reads no quotes, users or versions on %s; use a token an administrator "+
			"made on your instance's host", c.host)
	}
	if !src.ForSync {
		previews["users"], previews["versions"] = dealhubPreview(users), dealhubPreview(versions)
		rows := map[string][]map[string]any{}
		for _, q := range listed {
			got, skipped, err := c.quote(ctx, q, dealhubQuoteTables)
			if err != nil {
				return Discovery{}, err
			}
			if skipped {
				continue
			}
			for name, written := range got.rows() {
				rows[name] = append(rows[name], written...)
			}
		}
		for _, name := range dealhubQuoteTables {
			previews[name] = dealhubPreview(rows[name])
		}
	}
	var d Discovery
	for _, t := range dealhubTables {
		if why, out := unavailable[t.Name]; out {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t.Name, Reason: why})
			continue
		}
		t.ForeignKeys = slices.DeleteFunc(slices.Clone(t.ForeignKeys), func(fk ForeignKey) bool {
			_, out := unavailable[fk.ReferencedTable]
			return out
		})
		if !src.ForSync {
			t.Preview = previews[t.Name]
		}
		d.Tables = append(d.Tables, t)
	}
	return d, nil
}

func dealhubPreview(rows []map[string]any) []json.RawMessage {
	out := make([]json.RawMessage, 0, min(len(rows), 5))
	for _, row := range rows[:min(len(rows), 5)] {
		out = append(out, encodeJSON(row))
	}
	return out
}

// dealhubActive are the ids of the active versions (one, in a live instance).
func dealhubActive(versions []map[string]any) []string {
	var ids []string
	for _, v := range versions {
		if id, _ := v["version_id"].(string); id != "" && strings.EqualFold(fmt.Sprint(v["status"]), "ACTIVE") {
			ids = append(ids, id)
		}
	}
	return ids
}

// Sync and SyncDocuments read one table through SyncPass. The syncer
// reads a PassKind's tables in one pass and calls neither.
func (k *dealhubKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

func (k *dealhubKind) SyncDocuments(ctx context.Context, src Source, table Table, rows RowWriter, docs DocumentWriter) (Table, error) {
	written, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: rows}, docs)
	return written[0], err
}

// SyncPass reads the tables asked for: the quotes' four from one read of
// every quote (offering their documents when quotes is asked for), then
// versions and the active versions' products from one list of versions,
// then users.
func (k *dealhubKind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, docs DocumentWriter) ([]Table, error) {
	written := slices.Clone(tables)
	c, err := k.client(src)
	if err != nil {
		return written, err
	}
	var quoteTables []string
	for _, t := range tables {
		if !slices.ContainsFunc(dealhubTables, func(d Table) bool { return d.Name == t.Name }) {
			return written, invalid("DealHub has no table %q", t.Name)
		}
		if slices.Contains(dealhubQuoteTables, t.Name) {
			quoteTables = append(quoteTables, t.Name)
		}
	}
	if len(quoteTables) > 0 {
		if err := c.readQuotes(ctx, quoteTables, rows, docs); err != nil {
			return written, err
		}
	}
	if rows["versions"] != nil || rows["products"] != nil {
		versions, why, err := c.versions(ctx)
		switch {
		case err != nil:
			return written, err
		case why != "":
			return written, refused(nil, "%s", why)
		}
		if w := rows["versions"]; w != nil {
			if err := writeAll(w, versions); err != nil {
				return written, err
			}
		}
		if w := rows["products"]; w != nil {
			active := dealhubActive(versions)
			if len(active) == 0 {
				return written, refused(nil, "DealHub has no active version, so it has no product catalog to read; activate a version in DealHub")
			}
			for _, id := range active {
				if err := c.products(ctx, id, w); err != nil {
					return written, err
				}
			}
		}
	}
	if w := rows["users"]; w != nil {
		users, why, err := c.users(ctx)
		switch {
		case err != nil:
			return written, err
		case why != "":
			return written, refused(nil, "%s", why)
		}
		if err := writeAll(w, users); err != nil {
			return written, err
		}
	}
	return written, nil
}

// client is a read of src's token on its host, paced with every other
// read of the token.
func (k *dealhubKind) client(src Source) (*dealhubClient, error) {
	s, err := k.settings(src)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(src.Secret)
	if s.ClientID != "" {
		token = s.ClientID + "." + token
	}
	return &dealhubClient{base: strings.ReplaceAll(k.base, "{host}", s.Host), host: s.Host, http: k.http,
		auth: "Bearer " + token, pace: k.pace(token)}, nil
}

// pace is token's limiter, shared by every read of the token in this
// process, as sevdeskKind's: a limiter back at its full burst remembers
// nothing, so the next new token drops it and only tokens in use stay.
func (k *dealhubKind) pace(token string) *rate.Limiter {
	id := sha256.Sum256([]byte(token))
	k.mu.Lock()
	defer k.mu.Unlock()
	if l, ok := k.paces[id]; ok {
		return l
	}
	for other, l := range k.paces {
		if l.Tokens() >= float64(l.Burst()) {
			delete(k.paces, other)
		}
	}
	if k.paces == nil {
		k.paces = map[[sha256.Size]byte]*rate.Limiter{}
	}
	l := rate.NewLimiter(rate.Every(dealhubEvery), 1)
	k.paces[id] = l
	return l
}

// dealhubClient sends one token's requests to one host.
type dealhubClient struct {
	base, host, auth string
	http             *http.Client
	pace             *rate.Limiter
}

// get sends one paced GET and returns DealHub's answer, its body cut at
// limit bytes: a rate limit is waited out (all of its Retry-After, else
// retryBackoff's doubling) up to maxRetries times unless longWait says it
// asks too long, and then refused with when it lifts; a server error or a
// dropped connection (resend) is asked again, dealhubServerRetries times
// between them. Any other answer comes back as it is, for the caller to
// read.
func (c *dealhubClient) get(ctx context.Context, path string, query url.Values, limit int64) (int, []byte, error) {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	failed := 0
	for attempt := 0; ; attempt++ {
		if err := c.pace.Wait(ctx); err != nil {
			return 0, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header = http.Header{"Authorization": {c.auth}, "Accept": {"application/json"}, "User-Agent": {"Helix Foundry"}}
		res, err := c.http.Do(req)
		if err != nil {
			if failed++; failed <= dealhubServerRetries {
				if err = resend(ctx, req, attempt, err); err == nil {
					continue
				}
			}
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			if errors.Is(err, ErrPrivateAddress) {
				return 0, nil, refused(err, "%s resolves to a private address, which Helix doesn't reach", c.host)
			}
			return 0, nil, refused(err, "could not reach DealHub at %s; try again", c.host)
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, limit))
		res.Body.Close()
		if err != nil {
			if failed++; failed <= dealhubServerRetries {
				if err = resend(ctx, req, attempt, err); err == nil {
					continue
				}
			}
			return 0, nil, refused(err, "could not read DealHub's answer; try again")
		}
		status, retryAfter := res.StatusCode, res.Header.Get("Retry-After")
		switch {
		case status == http.StatusTooManyRequests:
			if attempt >= maxRetries || longWait(ctx, retryAfter) {
				return 0, nil, refused(rateLimitOf(res.Header), "DealHub is limiting requests; Helix will try again when it allows more")
			}
		case status >= 500:
			if failed++; failed > dealhubServerRetries {
				return 0, nil, refused(fmt.Errorf("HTTP %d for %s", status, path), "DealHub failed to answer; Helix will retry")
			}
			if longWait(ctx, retryAfter) {
				retryAfter = ""
			}
		default:
			return status, body, nil
		}
		select {
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		case <-time.After(retryBackoff(attempt, retryAfter)):
		}
	}
}

// getJSON is get of a JSON answer, at most maxPageBytes.
func (c *dealhubClient) getJSON(ctx context.Context, path string, query url.Values) (int, []byte, error) {
	return c.get(ctx, path, query, maxPageBytes)
}

// dealhubMessage is the words of DealHub's error answer: its "error" (v2)
// or "message", a JSON string, else the text itself, at most 300 bytes.
func dealhubMessage(body []byte) string {
	var answer struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
	}
	msg := ""
	if err := json.Unmarshal(body, &answer); err == nil {
		if s, ok := answer.Error.(string); ok {
			msg = s
		}
		msg = cmp.Or(msg, answer.Message)
	} else if err := json.Unmarshal(body, &msg); err != nil {
		msg = string(body)
	}
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	return msg
}

// rejected says a 403's answer is DealHub refusing the token itself
// (Unauthenticated, or nothing said), which pauses the connector until
// someone enters another; nil for any other 403.
func (c *dealhubClient) rejected(status int, body []byte) error {
	if msg := dealhubMessage(body); status == http.StatusForbidden && (msg == "" || dealhubUnauthenticatedRE.MatchString(msg)) {
		return rejectedCredential("DealHub", nil, "DealHub rejected the API token on %s; check the host is your instance's and "+
			"that the client ID and secret are current (Control Panel › System Settings › API Settings)", c.host)
	}
	return nil
}

// refusal is the error of an answer a read can't take: the token rejected,
// a 400 in DealHub's words (never a credential's, never for good: what a
// 400 means is told apart by its words alone), or any other status.
func (c *dealhubClient) refusal(status int, body []byte, what string) error {
	if err := c.rejected(status, body); err != nil {
		return err
	}
	msg := dealhubMessage(body)
	switch {
	case status == http.StatusBadRequest && dealhubNoVersionRE.MatchString(msg):
		return refused(errors.New(msg), "DealHub refused to read %s because no version is active; activate a version in DealHub", what)
	case status == http.StatusBadRequest || status == http.StatusForbidden:
		return refused(fmt.Errorf("HTTP %d: %s", status, msg), "DealHub refused to read %s: %s", what, msg)
	}
	return refused(fmt.Errorf("HTTP %d: %s", status, msg), "DealHub answered HTTP %d for %s; try again", status, what)
}

// decodeNumbers decodes body into out, keeping numbers as they are written.
func decodeNumbers(body []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	return dec.Decode(out)
}

// dealhubListed is a quote as the list gives it.
type dealhubListed struct {
	ID              string `json:"dealhub_quote_id"`
	Status          string `json:"status"`
	UpgradeRequired bool   `json:"quote_upgrade_required"`
}

// quotePage is limit quotes of the list from offset, and whether DealHub
// says more follow.
func (c *dealhubClient) quotePage(ctx context.Context, offset, limit int) ([]dealhubListed, bool, error) {
	const path = "/api/v2/quotes"
	query := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(limit)}}
	status, body, err := c.getJSON(ctx, path, query)
	if err != nil {
		return nil, false, err
	}
	if status != http.StatusOK {
		return nil, false, c.refusal(status, body, "its quotes")
	}
	// The reference nests the paging in info; its guide shows it on top.
	var page struct {
		Quotes *[]dealhubListed `json:"quotes"`
		Info   struct {
			More *bool `json:"more_results_matching_the_request"`
		} `json:"info"`
		More *bool `json:"more_results_matching_the_request"`
	}
	if err := json.Unmarshal(body, &page); err != nil || page.Quotes == nil {
		return nil, false, fmt.Errorf("dealhub %s: an answer without its quotes", path)
	}
	more := page.Info.More
	if more == nil {
		more = page.More
	}
	if more == nil {
		return nil, false, fmt.Errorf("dealhub %s: an answer that doesn't say whether more quotes follow", path)
	}
	for _, q := range *page.Quotes {
		if q.ID == "" {
			return nil, false, fmt.Errorf("dealhub %s: a quote without its id", path)
		}
	}
	return *page.Quotes, *more, nil
}

// listQuotes is every quote, each once, in DealHub's order. An instance
// whose list goes on past the last offset DealHub takes fails: what isn't
// listed can't be read, and a quotes table short of them is never
// published. A list that moves while it is read (listOnce) is read again,
// dealhubListTries times in all.
func (c *dealhubClient) listQuotes(ctx context.Context) ([]dealhubListed, error) {
	for try := 1; ; try++ {
		listed, moved, err := c.listOnce(ctx)
		switch {
		case err != nil:
			return nil, err
		case !moved:
			return listed, nil
		case try >= dealhubListTries:
			return nil, refused(fmt.Errorf("the list moved %d times", try),
				"DealHub's list of quotes kept changing while Helix read it; Helix will read it again")
		}
	}
}

// listOnce lists the quotes once. Each page after the first starts at the
// last quote of the page before, so it holds that quote whatever quotes
// were added ahead of it; a page that doesn't (moved) means one left the
// list ahead of the page and the quotes after moved back, one of them
// past the page read, which nothing else would tell.
func (c *dealhubClient) listOnce(ctx context.Context) (_ []dealhubListed, moved bool, _ error) {
	var out []dealhubListed
	seen := map[string]bool{}
	step := max(dealhubQuotePage-1, 1)
	last := ""
	for offset := 0; ; {
		page, more, err := c.quotePage(ctx, offset, dealhubQuotePage)
		if err != nil {
			return nil, false, err
		}
		if last != "" && !slices.ContainsFunc(page, func(q dealhubListed) bool { return q.ID == last }) {
			return nil, true, nil
		}
		for _, q := range page {
			if !seen[q.ID] {
				seen[q.ID] = true
				out = append(out, q)
			}
		}
		next := offset + step
		switch {
		case !more:
			return out, false, nil
		case len(page) == 0:
			return nil, false, refused(fmt.Errorf("an empty page at offset %d says more follow", offset),
				"DealHub's list of quotes ended early; Helix will read it again")
		case offset >= dealhubMaxOffset:
			return nil, false, refused(fmt.Errorf("more quotes past offset %d", offset),
				"this DealHub instance has more quotes than DealHub's API lists (at most %d), so Helix can't read "+
					"every quote and reads none rather than part of them", dealhubMaxOffset+dealhubQuotePage)
		case next > dealhubMaxOffset:
			next = dealhubMaxOffset
		}
		if dealhubQuotePage > 1 {
			last = page[len(page)-1].ID
		}
		offset = next
	}
}

// dealhubEach calls fetch on each of items, up to dealhubInFlight at once
// (each request still waits its turn at the token's pace), and hands each
// answer to use on the caller's goroutine, in items' order. The first error,
// of fetch or use, stops the rest and is returned.
func dealhubEach[T, R any](ctx context.Context, items []T, fetch func(context.Context, T) (R, error), use func(T, R) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		r   R
		err error
	}
	// The producer starts an item's fetch once its place is queued: the
	// queue's places and the one use waits on bound the fetches running.
	queue := make(chan chan answer, max(dealhubInFlight, 1)-1)
	go func() {
		defer close(queue)
		for _, item := range items {
			got := make(chan answer, 1)
			select {
			case queue <- got:
			case <-ctx.Done():
				return
			}
			go func() {
				r, err := fetch(ctx, item)
				got <- answer{r, err}
			}()
		}
	}()
	for _, item := range items {
		got, ok := <-queue
		if !ok {
			return ctx.Err()
		}
		a := <-got
		if a.err != nil {
			return a.err
		}
		if err := use(item, a.r); err != nil {
			return err
		}
	}
	return nil
}

// dealhubQuote is a quote as its details give it, with its rows.
type dealhubQuote struct {
	quote, lineItems, answers, approvals []map[string]any
	// doc is what its document needs; nil for a quote that has none.
	doc *dealhubDoc
}

func (q dealhubQuote) rows() map[string][]map[string]any {
	return map[string][]map[string]any{"quotes": q.quote, "quote_line_items": q.lineItems,
		"quote_answers": q.answers, "quote_approvals": q.approvals}
}

// dealhubDoc is a submitted quote's document, as a read offers it.
type dealhubDoc struct {
	id, version, title, url string
	at                      time.Time
}

// quote reads listed's details for tables. A quote gone since it was
// listed is skipped; a draft whose details DealHub refuses (the reference
// says it may) keeps its row as the list gave it, with nothing more. Any
// other refusal fails the read.
func (c *dealhubClient) quote(ctx context.Context, listed dealhubListed, tables []string) (dealhubQuote, bool, error) {
	path := "/api/v2/quote/" + url.PathEscape(listed.ID)
	features := []string{"info", "summary", "deal_room_info"}
	for table, feature := range map[string]string{"quote_line_items": "line_items", "quote_answers": "answers", "quote_approvals": "approvals"} {
		if slices.Contains(tables, table) {
			features = append(features, feature)
		}
	}
	slices.Sort(features)
	status, body, err := c.getJSON(ctx, path, url.Values{"feature": features})
	if err != nil {
		return dealhubQuote{}, false, err
	}
	if status == http.StatusBadRequest {
		msg := dealhubMessage(body)
		switch {
		case dealhubNotFoundRE.MatchString(msg):
			return dealhubQuote{}, true, nil
		case strings.EqualFold(listed.Status, "Draft") && !dealhubNoVersionRE.MatchString(msg):
			return dealhubQuote{quote: []map[string]any{{"dealhub_quote_id": listed.ID, "status": listed.Status,
				"quote_upgrade_required": listed.UpgradeRequired}}}, false, nil
		}
	}
	if status != http.StatusOK {
		return dealhubQuote{}, false, c.refusal(status, body, "quote "+listed.ID)
	}
	var raw struct {
		ID              string           `json:"dealhub_quote_id"`
		Status          string           `json:"status"`
		UpgradeRequired *bool            `json:"quote_upgrade_required"`
		Info            map[string]any   `json:"info"`
		Summary         map[string]any   `json:"summary"`
		DealRoom        map[string]any   `json:"deal_room_info"`
		LineItems       []map[string]any `json:"line_items"`
		Answers         []map[string]any `json:"answers"`
		Approvals       []map[string]any `json:"approvals"`
	}
	if err := decodeNumbers(body, &raw); err != nil {
		return dealhubQuote{}, false, fmt.Errorf("decode dealhub %s: %w", path, err)
	}
	id := cmp.Or(raw.ID, listed.ID)
	if id != listed.ID {
		return dealhubQuote{}, false, fmt.Errorf("dealhub %s: answered quote %q", path, raw.ID)
	}
	upgrade := listed.UpgradeRequired
	if raw.UpgradeRequired != nil {
		upgrade = *raw.UpgradeRequired
	}
	row := map[string]any{"dealhub_quote_id": id, "status": cmp.Or(raw.Status, listed.Status), "quote_upgrade_required": upgrade}
	dealhubFlatten(row, raw.Info)
	for field, v := range raw.Summary {
		if field == "currency" {
			if row["currency"] == nil {
				row["currency"] = dealhubValue(field, v)
			}
			continue
		}
		dealhubFlatten(row, map[string]any{field: v})
	}
	if u, _ := raw.DealRoom["url"].(string); u != "" {
		row["deal_room_url"] = u
	}
	q := dealhubQuote{quote: []map[string]any{row}}
	for _, item := range raw.LineItems {
		line := map[string]any{"dealhub_quote_id": id}
		dealhubFlatten(line, item)
		if s, _ := line["id"].(string); s == "" {
			return dealhubQuote{}, false, fmt.Errorf("dealhub %s: a line item without its id", path)
		}
		q.lineItems = append(q.lineItems, line)
	}
	for i, answer := range raw.Answers {
		a := map[string]any{"dealhub_quote_id": id, "position": i + 1}
		dealhubFlatten(a, answer)
		if s, ok := a["question"].(string); ok {
			a["question"] = strings.TrimSpace(html.UnescapeString(dealhubTagRE.ReplaceAllString(s, "")))
		}
		q.answers = append(q.answers, a)
	}
	for i, approval := range raw.Approvals {
		a := map[string]any{"dealhub_quote_id": id, "position": i + 1}
		dealhubFlatten(a, approval)
		q.approvals = append(q.approvals, a)
	}
	q.doc = dealhubDocOf(row)
	return q, false, nil
}

// dealhubFlatten copies fields into row under their names, each value as a
// table holds it (dealhubValue), leaving out names of no field DealHub
// documents.
func dealhubFlatten(row, fields map[string]any) {
	for field, v := range fields {
		if dealhubNameRE.MatchString(field) {
			row[field] = dealhubValue(field, v)
		}
	}
}

// dealhubValue is a value as a table holds it: an empty string is none, a
// date and time ("yyyy-mm-dd hh:mm:ss", GMT) is its instant in RFC 3339,
// and anything else is as DealHub wrote it.
func dealhubValue(_ string, v any) any {
	s, ok := v.(string)
	switch {
	case !ok:
		return v
	case s == "":
		return nil
	case dealhubTimeRE.MatchString(s):
		if at, err := time.Parse(time.DateTime, s); err == nil {
			return at.UTC().Format(time.RFC3339)
		}
	}
	return s
}

// dealhubDocOf is what a quote's document needs, for a quote past draft
// that was submitted or won; nil for any other.
func dealhubDocOf(row map[string]any) *dealhubDoc {
	id, _ := row["dealhub_quote_id"].(string)
	status := fmt.Sprint(row["status"])
	if strings.EqualFold(status, "Draft") || strings.EqualFold(status, "Archived") || !dealhubExternalIDRE.MatchString(id) {
		return nil
	}
	submitted, _ := row["submission_date"].(string)
	won, _ := row["won_date"].(string)
	at, err := time.Parse(time.RFC3339, cmp.Or(won, submitted))
	if err != nil {
		return nil
	}
	sum := sha256.Sum256([]byte(status + "\x00" + submitted + "\x00" + won))
	name, _ := row["dealhub_quote_name"].(string)
	number, _ := row["dealhub_quote_number"].(string)
	title := strings.Join(strings.Fields(name), " ")
	if number != "" {
		title = strings.TrimSpace(title + " (" + number + ")")
	}
	link, _ := row["quote_url"].(string)
	if !strings.HasPrefix(link, "https://") {
		link = ""
	}
	return &dealhubDoc{id: id, version: "1|" + hex.EncodeToString(sum[:])[:32], title: cmp.Or(title, id), url: link, at: at}
}

// dealhubDocOrder offers the newest documents first, then the lower id.
func dealhubDocOrder(a, b *dealhubDoc) int {
	return cmp.Or(b.at.Compare(a.at), strings.Compare(a.id, b.id))
}

// dealhubDocHeap holds the newest documents, the oldest on top.
type dealhubDocHeap []*dealhubDoc

func (h dealhubDocHeap) Len() int           { return len(h) }
func (h dealhubDocHeap) Less(i, j int) bool { return dealhubDocOrder(h[i], h[j]) > 0 }
func (h dealhubDocHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *dealhubDocHeap) Push(d any)        { *h = append(*h, d.(*dealhubDoc)) }
func (h *dealhubDocHeap) Pop() any {
	d := (*h)[len(*h)-1]
	*h = (*h)[:len(*h)-1]
	return d
}

// dealhubRead is one quote's details, or that it is gone.
type dealhubRead struct {
	q       dealhubQuote
	skipped bool
}

// readQuotes lists every quote, reads each one's details and writes its
// rows to the tables asked for, then, when quotes is one, offers the
// newest config.MaxDocumentsPerStream submitted quotes' documents, newest
// first.
func (c *dealhubClient) readQuotes(ctx context.Context, tables []string, rows map[string]RowWriter, docs DocumentWriter) error {
	listed, err := c.listQuotes(ctx)
	if err != nil {
		return err
	}
	offers := slices.Contains(tables, "quotes") && !docs.Paused(dealhubQuoteDocuments.Name)
	var newest dealhubDocHeap
	err = dealhubEach(ctx, listed, func(ctx context.Context, l dealhubListed) (dealhubRead, error) {
		q, skipped, err := c.quote(ctx, l, tables)
		return dealhubRead{q, skipped}, err
	}, func(_ dealhubListed, read dealhubRead) error {
		if read.skipped {
			return nil
		}
		for name, written := range read.q.rows() {
			if w := rows[name]; w != nil {
				if err := writeAll(w, written); err != nil {
					return err
				}
			}
		}
		if offers && read.q.doc != nil {
			heap.Push(&newest, read.q.doc)
			if len(newest) > config.MaxDocumentsPerStream {
				heap.Pop(&newest)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.offer(ctx, slices.SortedFunc(slices.Values(newest), dealhubDocOrder), docs)
}

// dealhubPDF is DealHub's answer for one quote's document, or why there
// is none.
type dealhubPDF struct {
	status int
	body   []byte
	err    error
}

// errDealhubDocsFailing stops a read's documents once DealHub failed to
// give dealhubDocFailures in a row.
var errDealhubDocsFailing = errors.New("dealhub: quote documents keep failing")

// offer offers each document, newest first, and fetches and Puts the PDF
// of each the stream wants. A quote DealHub has no PDF of (a draft after
// all, gone, or generated as Word or Excel only), or whose answer is no
// PDF within config.MaxDocumentBytes, has none: the stream drops the one it
// holds. A PDF DealHub fails to give for any other reason (a server error
// past its retries, a timeout while it generates one, a refusal in words
// the read doesn't know) is optional: it is left out, so the stream keeps
// the version it holds, and after dealhubDocFailures in a row no more are
// asked for this sync. Only a rejected token, or the read ending, fails
// the read.
func (c *dealhubClient) offer(ctx context.Context, newest []*dealhubDoc, docs DocumentWriter) error {
	stream := dealhubQuoteDocuments.Name
	var wanted []*dealhubDoc
	for _, d := range newest {
		if docs.Want(stream, d.id, d.version) {
			wanted = append(wanted, d)
		}
	}
	failing := 0
	err := dealhubEach(ctx, wanted, func(ctx context.Context, d *dealhubDoc) (dealhubPDF, error) {
		path := "/api/v1/quote/" + url.PathEscape(d.id) + "/document"
		status, body, err := c.get(ctx, path, url.Values{"document_type": {"PDF"}}, config.MaxDocumentBytes+1)
		return dealhubPDF{status, body, err}, nil
	}, func(d *dealhubDoc, a dealhubPDF) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if a.err == nil && a.status == http.StatusBadRequest {
			if msg := dealhubMessage(a.body); dealhubNotFoundRE.MatchString(msg) || dealhubDraftRE.MatchString(msg) || dealhubNoPDFRE.MatchString(msg) {
				failing = 0
				return docs.Drop(stream, d.id)
			}
		}
		if a.err == nil && a.status != http.StatusOK {
			if err := c.rejected(a.status, a.body); err != nil {
				return err
			}
			a.err = c.refusal(a.status, a.body, "the document of quote "+d.id)
		}
		if a.err != nil {
			if failing++; failing >= dealhubDocFailures {
				return errDealhubDocsFailing
			}
			return nil
		}
		failing = 0
		if len(a.body) > config.MaxDocumentBytes || !bytes.HasPrefix(a.body, []byte("%PDF-")) {
			return docs.Drop(stream, d.id)
		}
		return docs.Put(ctx, stream, Document{ExternalID: d.id, Version: d.version, At: d.at, Title: d.title, URL: d.url, Text: a.body})
	})
	if errors.Is(err, errDealhubDocsFailing) {
		return nil
	}
	return err
}

// versions are the instance's versions as their table holds them, or why
// the token may not read them.
func (c *dealhubClient) versions(ctx context.Context) ([]map[string]any, string, error) {
	rows, why, err := c.array(ctx, "/api/v1/versions", "versions")
	for _, row := range rows {
		if id, _ := row["version_id"].(string); id == "" && err == nil {
			err = fmt.Errorf("dealhub /api/v1/versions: a version without its id")
		}
	}
	return rows, why, err
}

// users are the instance's users as their table holds them, without their
// phone numbers and street address, or why the token may not read them.
func (c *dealhubClient) users(ctx context.Context) ([]map[string]any, string, error) {
	rows, why, err := c.array(ctx, "/api/v1/users", "users")
	for _, row := range rows {
		for _, field := range dealhubUserLeftOut {
			delete(row, field)
		}
		if id, _ := row["id"].(string); id == "" && err == nil {
			err = fmt.Errorf("dealhub /api/v1/users: a user without its id")
		}
	}
	return rows, why, err
}

// array reads a list DealHub answers whole, as one JSON array. A 403 that
// isn't the token rejected is why the token may not read it.
func (c *dealhubClient) array(ctx context.Context, path, what string) ([]map[string]any, string, error) {
	status, body, err := c.getJSON(ctx, path, nil)
	if err != nil {
		return nil, "", err
	}
	if status == http.StatusForbidden {
		if err := c.rejected(status, body); err != nil {
			return nil, "", err
		}
		return nil, fmt.Sprintf("DealHub doesn't let this token read %s (%s); use a token an administrator made", what, dealhubMessage(body)), nil
	}
	if status != http.StatusOK {
		return nil, "", c.refusal(status, body, "its "+what)
	}
	var raw []map[string]any
	if err := decodeNumbers(body, &raw); err != nil {
		return nil, "", fmt.Errorf("decode dealhub %s: %w", path, err)
	}
	rows := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		row := map[string]any{}
		dealhubFlatten(row, r)
		rows = append(rows, row)
	}
	return rows, "", nil
}

// productPage is limit products of version from offset as their table
// holds them, or why the token may not read them, and whether more follow.
// An answer DealHub says is short of its data (info.error) fails.
func (c *dealhubClient) productPage(ctx context.Context, version string, offset, limit int) ([]map[string]any, string, error) {
	rows, _, why, err := c.productAnswer(ctx, version, offset, limit)
	return rows, why, err
}

func (c *dealhubClient) productAnswer(ctx context.Context, version string, offset, limit int) ([]map[string]any, bool, string, error) {
	path := "/api/v1/version/" + url.PathEscape(version) + "/products"
	query := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(limit)}, "product_option": {"ALL"}}
	status, body, err := c.getJSON(ctx, path, query)
	if err != nil {
		return nil, false, "", err
	}
	if status == http.StatusForbidden {
		if err := c.rejected(status, body); err != nil {
			return nil, false, "", err
		}
		return nil, false, fmt.Sprintf("DealHub doesn't let this token read products (%s); use a token an administrator made",
			dealhubMessage(body)), nil
	}
	if status != http.StatusOK {
		return nil, false, "", c.refusal(status, body, "the products of version "+version)
	}
	var answer struct {
		Info struct {
			More  *bool  `json:"more_results_matching_the_request"`
			Error string `json:"error"`
		} `json:"info"`
		Products *[]map[string]any `json:"products"`
	}
	if err := decodeNumbers(body, &answer); err != nil || answer.Products == nil {
		return nil, false, "", fmt.Errorf("dealhub %s: an answer without its products", path)
	}
	if answer.Info.Error != "" {
		return nil, false, "", refused(errors.New(answer.Info.Error),
			"DealHub returned the products of version %s incompletely; Helix will read them again", version)
	}
	if answer.Info.More == nil {
		return nil, false, "", fmt.Errorf("dealhub %s: an answer that doesn't say whether more products follow", path)
	}
	rows := make([]map[string]any, 0, len(*answer.Products))
	for _, p := range *answer.Products {
		row := map[string]any{"version_id": version}
		attributes, _ := p["attributes"].([]any)
		delete(p, "attributes")
		dealhubFlatten(row, p)
		if sku, _ := row["sku"].(string); sku == "" {
			return nil, false, "", fmt.Errorf("dealhub %s: a product without its sku", path)
		}
		// Each attribute is an object of one name and its value.
		if attributes != nil {
			merged := map[string]any{}
			for _, a := range attributes {
				if pair, ok := a.(map[string]any); ok {
					for name, v := range pair {
						merged[name] = v
					}
				}
			}
			row["attributes"] = merged
		}
		rows = append(rows, row)
	}
	return rows, *answer.Info.More, "", nil
}

// products writes every product of version, each once. A version whose
// list goes on past the last offset DealHub takes fails.
func (c *dealhubClient) products(ctx context.Context, version string, w RowWriter) error {
	seen := map[string]bool{}
	for offset := 0; ; offset += dealhubProductPage {
		rows, more, why, err := c.productAnswer(ctx, version, offset, dealhubProductPage)
		switch {
		case err != nil:
			return err
		case why != "":
			return refused(nil, "%s", why)
		}
		for _, row := range rows {
			if sku := row["sku"].(string); !seen[sku] {
				seen[sku] = true
				if err := w.Write(row); err != nil {
					return err
				}
			}
		}
		switch {
		case !more:
			return nil
		case len(rows) == 0:
			return refused(fmt.Errorf("an empty page at offset %d says more follow", offset),
				"DealHub's list of products ended early; Helix will read it again")
		case offset+dealhubProductPage > dealhubMaxOffset:
			return refused(fmt.Errorf("more products past offset %d", offset),
				"version %s has more products than DealHub's API lists (at most %d), so Helix reads none rather "+
					"than part of them", version, dealhubMaxOffset+dealhubProductPage)
		}
	}
}
