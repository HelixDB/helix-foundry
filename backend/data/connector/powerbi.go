package connector

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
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
	"sync"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"golang.org/x/time/rate"
)

// The powerbi kind reads Power BI semantic models (datasets, in the REST
// API's words) as the customer's own Entra app registration: an app-only
// token from the client-credentials grant (entraApp), which Power BI lets a
// service principal use once a Fabric administrator allows it, and the app
// reads the workspaces it was added to. It lists those workspaces and their
// models, reads each model's tables, columns, relationships and measures
// with the INFO.VIEW DAX functions, and each table's rows with DAX queries
// through the Execute Queries API, a page of rows at a time under its caps.
// Measures are listed with their DAX, never evaluated: a measure has no
// value without the filters a report puts on it.
//
// Power BI has no change feed for a model's rows (a model changes only when
// it refreshes), so every sync reads every table in full, at most every
// powerbiMinInterval.
var (
	_ Targeted      = (*powerbiKind)(nil)
	_ IntervalFloor = (*powerbiKind)(nil)
)

const (
	// powerbiScope asks for the Power BI API as the app; what it may read is
	// the workspaces it is in, not API permissions. powerbiFabricScope asks
	// for the Fabric API the same way.
	powerbiScope       = "https://analysis.windows.net/powerbi/api/.default"
	powerbiFabricScope = "https://api.fabric.microsoft.com/.default"
	// powerbiMinInterval is the least time between two scheduled syncs: each
	// reads every table in full on the customer's capacity, under Power BI's
	// 120 queries a minute per user, which the app shares with the
	// customer's own use of it, and a model changes only when it refreshes
	// (at most 8 times a day on Pro, 48 on Premium).
	powerbiMinInterval = time.Hour
	// powerbiMaxWorkspaces is the most workspaces the settings may name.
	powerbiMaxWorkspaces = 100
	// powerbiWorkspacePage is the most workspaces one listing asks for.
	powerbiWorkspacePage = 5000
)

// powerbiQueryInterval spaces one read's DAX queries: 100 a minute, under
// Power BI's 120 per user. powerbiInterval spaces its other requests. Tests
// set them to 0.
var (
	powerbiQueryInterval = 600 * time.Millisecond
	powerbiInterval      = 100 * time.Millisecond
	// powerbiOperationPolls is how many times a model definition's
	// operation is polled, each after the Retry-After Fabric gives, at most
	// powerbiOperationWait, else powerbiOperationPoll.
	powerbiOperationPolls = 60
	powerbiOperationPoll  = time.Second
	powerbiOperationWait  = 10 * time.Second
)

// Tests lower these.
var (
	// powerbiMaxRows and powerbiMaxValues are half of one query's caps
	// (100,000 rows, 1,000,000 values): TOPN returns every row tied with its
	// last, so a page may hold more than it asks for.
	powerbiMaxRows   = 50_000
	powerbiMaxValues = 500_000
	// powerbiMinPage is the fewest rows a page is cut to when Power BI cuts
	// an answer short (its 15 MB cap); a page that still won't fit fails.
	powerbiMinPage = 100
	// powerbiMaxTables is the most model tables one connection reads; the
	// rest are unavailable, saying so.
	powerbiMaxTables = 500
)

// The metadata tables every connection has beside its models' tables.
const (
	powerbiModelsTable   = "semantic_models"
	powerbiMeasuresTable = "measures"
)

var (
	// errPowerBIDenied is a 401 or 403 that a new token didn't cure: Power BI
	// doesn't let the app do this.
	errPowerBIDenied = errors.New("powerbi: denied")
	// errPowerBIGone is a 404: the workspace or model is gone, or the app is
	// no longer in it.
	errPowerBIGone = errors.New("powerbi: not found")
	// errPowerBIQuery is a DAX query Power BI refused (400), worded by Power BI.
	errPowerBIQuery = errors.New("powerbi: query refused")
)

type powerbiKind struct {
	// api is the Power BI REST API's root for the caller's organization
	// (https://api.powerbi.com/v1.0/myorg); fabric is the Fabric REST API's
	// (https://api.fabric.microsoft.com/v1), which alone gives a model's
	// measures' DAX; login is Entra's.
	api, fabric, login string
	http               *http.Client

	// runs are the syncs under way, by their connector, settings and
	// secret: a sync's Discover lists the models, and each table's Sync
	// reads with its client and models instead of signing in and listing
	// every workspace again. Each is dropped runTTL (powerbiRunTTL when
	// zero) after it was listed, whether or not anything reads it again.
	mu     sync.Mutex
	runs   map[[sha256.Size]byte]*powerbiRun
	runTTL time.Duration
}

// powerbiRunTTL is how long a read's client and models serve its tables'
// Syncs; past it a Sync lists them again.
const powerbiRunTTL = 15 * time.Minute

// powerbiRun is one read's client, signed in, and the models it listed.
type powerbiRun struct {
	client  *powerbiClient
	models  []powerbiModel
	expires time.Time
}

// run is src's client and models: listed now when fresh, else those its
// sync listed within the TTL, or listed now when there are none. Only a
// sync's listing is kept: a test's Discover (not ForSync) serves no Sync,
// so its client, and the secret in it, go with it.
func (k *powerbiKind) run(ctx context.Context, src Source, fresh bool) (*powerbiClient, []powerbiModel, error) {
	key := sha256.Sum256([]byte(src.ConnectorID + "\x00" + string(src.Settings) + "\x00" + src.Secret))
	now := time.Now()
	k.mu.Lock()
	r := k.runs[key]
	k.mu.Unlock()
	if r != nil && !fresh && now.Before(r.expires) {
		return r.client, r.models, nil
	}
	c, err := k.client(src)
	if err != nil {
		return nil, nil, err
	}
	if fresh {
		// Discover proves the secret with a token before it lists.
		if _, err := c.app.tokenFor(ctx, ""); err != nil {
			return nil, nil, err
		}
	}
	models, err := c.models(ctx)
	if err != nil {
		return nil, nil, err
	}
	if fresh && !src.ForSync {
		return c, models, nil
	}
	ttl := cmp.Or(k.runTTL, powerbiRunTTL)
	r = &powerbiRun{client: c, models: models, expires: now.Add(ttl)}
	k.mu.Lock()
	if k.runs == nil {
		k.runs = map[[sha256.Size]byte]*powerbiRun{}
	}
	k.runs[key] = r
	k.mu.Unlock()
	time.AfterFunc(ttl, func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.runs[key] == r {
			delete(k.runs, key)
		}
	})
	return c, models, nil
}

func (k *powerbiKind) Name() string        { return "powerbi" }
func (k *powerbiKind) DisplayName() string { return "Power BI" }

// PowerBISettings are a Power BI connector's settings: the customer's Entra
// app registration (its tenant and client IDs; the client secret is the
// credential), the workspaces it reads (their IDs; none reads every
// workspace the app is in) and the tables a sync reads (none reads all).
type PowerBISettings struct {
	TenantID   string   `json:"tenant_id"`
	ClientID   string   `json:"client_id"`
	Workspaces []string `json:"workspaces"`
	Tables     []string `json:"tables,omitempty"`
}

// Prepare checks the IDs and the client secret's shape without touching the
// network. Workspaces are stored as lower case IDs, each once; a workspace
// may be pasted as its address in Power BI, whose path holds its ID.
func (k *powerbiKind) Prepare(src Source) (json.RawMessage, error) {
	if err := entraSecretShape(src.Secret); err != nil {
		return nil, err
	}
	var s PowerBISettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes only its tenant ID, client ID, client secret, workspaces and tables")
	}
	s.TenantID, s.ClientID = strings.ToLower(strings.TrimSpace(s.TenantID)), strings.ToLower(strings.TrimSpace(s.ClientID))
	if !entraTenantRE.MatchString(s.TenantID) {
		return nil, invalid("enter the directory (tenant) ID from the app registration's Overview")
	}
	if !entraGUIDRE.MatchString(s.ClientID) {
		return nil, invalid("enter the application (client) ID from the app registration's Overview")
	}
	workspaces := []string{}
	for _, raw := range s.Workspaces {
		id, err := powerbiWorkspaceSetting(raw)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(workspaces, id) {
			workspaces = append(workspaces, id)
		}
	}
	if len(workspaces) > powerbiMaxWorkspaces {
		return nil, invalid("name at most %d workspaces, or none to read every workspace the app is in", powerbiMaxWorkspaces)
	}
	s.Workspaces = workspaces
	s.Tables = trimmedSet(s.Tables, func(name string) string { return name })
	return json.Marshal(s)
}

// powerbiWorkspaceRE finds a workspace's ID in its address in Power BI or
// Fabric, https://app.powerbi.com/groups/<id>/list.
var powerbiWorkspaceRE = regexp.MustCompile(`/groups/([0-9a-fA-F-]{36})(/|$|\?)`)

// powerbiWorkspaceSetting is a workspace as the settings store it: its ID
// in lower case, from the ID or the workspace's address.
func powerbiWorkspaceSetting(raw string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if m := powerbiWorkspaceRE.FindStringSubmatch(id); m != nil && strings.HasPrefix(id, "https://") {
		id = m[1]
	}
	if !entraGUIDRE.MatchString(id) {
		return "", invalid("enter each workspace as its ID, or its address in Power BI (https://app.powerbi.com/groups/<ID>/…); %q is neither", raw)
	}
	return id, nil
}

// Target is the tenant and app the client secret is sent for: an edit to
// either needs the secret again.
func (k *powerbiKind) Target(settings json.RawMessage) (string, error) {
	var s PowerBISettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", invalid("Power BI settings are malformed")
	}
	return s.TenantID + "/" + s.ClientID, nil
}

// Hint is the client secret's first three characters, as the Entra admin
// center shows a secret's value.
func (k *powerbiKind) Hint(secret string) string { return entraSecretHint(secret) }

// MinInterval holds every connector to one scheduled sync every
// powerbiMinInterval: each reads every table in full.
func (k *powerbiKind) MinInterval(Source) time.Duration { return powerbiMinInterval }

// powerbiClient is one read's requests as the app, under one sign-in, its
// DAX queries and its other requests each paced.
type powerbiClient struct {
	k        *powerbiKind
	settings PowerBISettings
	// app signs in to Power BI, fabric to Fabric, both as the same app.
	app, fabric *entraApp
	pace        *rate.Limiter
	queries     *rate.Limiter
}

func (k *powerbiKind) client(src Source) (*powerbiClient, error) {
	var s PowerBISettings
	if err := json.Unmarshal(src.Settings, &s); err != nil || s.TenantID == "" || s.ClientID == "" {
		return nil, invalid("Power BI settings are malformed")
	}
	return &powerbiClient{k: k, settings: s,
		app:     newEntraApp("Power BI", k.login, k.http, s.TenantID, s.ClientID, src.Secret, powerbiScope),
		fabric:  newEntraApp("Power BI", k.login, k.http, s.TenantID, s.ClientID, src.Secret, powerbiFabricScope),
		pace:    rate.NewLimiter(rate.Every(powerbiInterval), 1),
		queries: rate.NewLimiter(rate.Every(powerbiQueryInterval), 1),
	}, nil
}

// do sends one request to the Power BI API: path is under its root.
func (c *powerbiClient) do(ctx context.Context, method, path string, payload []byte) (int, []byte, error) {
	pace := c.pace
	if method == http.MethodPost {
		pace = c.queries
	}
	status, _, body, err := c.send(ctx, c.app, pace, method, c.k.api+path, payload)
	return status, body, err
}

// send sends one request to target, a URL of the API app signs in to,
// paced by pace, with the token each attempt holds. It retries a 429 or a
// 5xx after Retry-After, and a 401 once, at once, under a new token. A rate
// limit that outlasts the retries is refused with when to try again.
func (c *powerbiClient) send(ctx context.Context, app *entraApp, pace *rate.Limiter, method, target string, payload []byte) (int, http.Header, []byte, error) {
	rejected := ""
	for attempt := 0; ; attempt++ {
		if err := pace.Wait(ctx); err != nil {
			return 0, nil, nil, err
		}
		token, err := app.tokenFor(ctx, rejected)
		if err != nil {
			return 0, nil, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
		if err != nil {
			return 0, nil, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		status, header, body, err := func() (int, http.Header, []byte, error) {
			res, err := c.k.http.Do(req)
			if err != nil {
				return 0, nil, nil, err
			}
			defer res.Body.Close()
			body, err := io.ReadAll(io.LimitReader(res.Body, maxPageBytes))
			return res.StatusCode, res.Header, body, err
		}()
		switch {
		case ctx.Err() != nil:
			return 0, nil, nil, ctx.Err()
		case err != nil:
			return 0, nil, nil, refused(err, "could not reach Power BI; try again")
		case status == http.StatusUnauthorized && rejected == "":
			rejected = token
			continue
		case (status == http.StatusTooManyRequests || status >= 500) && attempt < maxRetries && !longWait(ctx, header.Get("Retry-After")):
			select {
			case <-ctx.Done():
				return 0, nil, nil, ctx.Err()
			case <-time.After(retryBackoff(attempt, header.Get("Retry-After"))):
			}
			continue
		case status == http.StatusTooManyRequests:
			when := "in a minute"
			if seconds, err := strconv.Atoi(header.Get("Retry-After")); err == nil && seconds > 0 {
				when = "after " + time.Now().Add(time.Duration(seconds)*time.Second).UTC().Format("15:04 UTC")
			}
			return 0, nil, nil, refused(rateLimitOf(header), "Power BI is limiting this app's requests; try again %s", when)
		}
		return status, header, body, nil
	}
}

// powerbiSays is what Power BI's error answer says: a DAX error's details
// message, else its message, else its code; or Fabric's, whose message and
// errorCode are top-level.
func powerbiSays(body []byte) string {
	var answer struct {
		ErrorCode string `json:"errorCode"`
		Message   string `json:"message"`
		Error     struct {
			Code, Message string
			PBI           struct {
				Code    string `json:"code"`
				Details []struct {
					Code   string `json:"code"`
					Detail struct {
						Value string `json:"value"`
					} `json:"detail"`
				} `json:"details"`
			} `json:"pbi.error"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &answer) // an answer without one is said by its status
	for _, d := range answer.Error.PBI.Details {
		if d.Code == "DetailsMessage" && d.Detail.Value != "" {
			return strings.TrimSuffix(strings.TrimSpace(d.Detail.Value), ".")
		}
	}
	return cmp.Or(answer.Error.Message, answer.Error.PBI.Code, answer.Error.Code, answer.Message, answer.ErrorCode)
}

// status says what an answer other than a success means for what: a 401
// (after a new token) or a 403 is errPowerBIDenied, worded with the setting
// or role that allows it; a 404 errPowerBIGone; a 400 errPowerBIQuery in
// Power BI's words. Power BI answers 401 for an app its tenant settings
// don't let in, which is no rejected credential: Entra took the secret.
func (c *powerbiClient) status(status int, body []byte, what string) error {
	if status < 300 {
		return nil
	}
	said := powerbiSays(body)
	switch {
	case status == http.StatusUnauthorized:
		return refused(errPowerBIDenied, "Power BI won't let the app read %s (%s): a Fabric administrator must turn on "+
			"\"Service principals can call Fabric public APIs\" for it in the tenant settings", what, cmp.Or(said, "unauthorized"))
	case status == http.StatusForbidden:
		return refused(errPowerBIDenied, "Power BI won't let the app read %s (%s): add it to the workspace as a Contributor, "+
			"and have a Fabric administrator turn on \"Semantic Model Execute Queries REST API\"", what, cmp.Or(said, "forbidden"))
	case status == http.StatusNotFound:
		return refused(errPowerBIGone, "Power BI has no %s the app can read; check that the app is still in its workspace", what)
	case status == http.StatusBadRequest:
		return refused(errPowerBIQuery, "Power BI refused a query of %s: %s", what, cmp.Or(said, "no reason given"))
	case status >= 500:
		return refused(nil, "Power BI failed a request for %s; try again", what)
	}
	return refused(nil, "Power BI returned HTTP %d for %s: %s", status, what, cmp.Or(said, "no reason"))
}

// get is one GET of path, decoded into out.
func (c *powerbiClient) get(ctx context.Context, path, what string, out any) error {
	status, body, err := c.do(ctx, http.MethodGet, path, nil)
	if err == nil {
		err = c.status(status, body, what)
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("powerbi %s: the answer is not JSON: %w", what, err)
	}
	return nil
}

// powerbiWorkspace is a workspace the app is in.
type powerbiWorkspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// powerbiModel is a semantic model, and the prefix its tables' names take.
type powerbiModel struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	WebURL            string `json:"webUrl"`
	ConfiguredBy      string `json:"configuredBy"`
	CreatedDate       string `json:"createdDate"`
	TargetStorageMode string `json:"targetStorageMode"`
	IsRefreshable     bool   `json:"isRefreshable"`
	// IsEffectiveIdentityRequired is row-level security, under which Power
	// BI lets no app query the model.
	IsEffectiveIdentityRequired bool `json:"isEffectiveIdentityRequired"`

	workspace powerbiWorkspace
	prefix    string
}

func (m powerbiModel) label() string { return m.workspace.Name + " / " + m.Name }

// workspaces are the settings' workspaces, or else every workspace the app
// is in, by ID. A named workspace the app isn't in refuses the read, and so
// does none at all: an app removed from its workspaces must not publish
// empty tables.
func (c *powerbiClient) workspaces(ctx context.Context) ([]powerbiWorkspace, error) {
	var all []powerbiWorkspace
	for skip := 0; ; skip += powerbiWorkspacePage {
		var page struct {
			Value []powerbiWorkspace `json:"value"`
		}
		q := url.Values{"$top": {strconv.Itoa(powerbiWorkspacePage)}, "$skip": {strconv.Itoa(skip)}}
		if err := c.get(ctx, "/groups?"+q.Encode(), "the workspaces", &page); err != nil {
			return nil, err
		}
		if page.Value == nil {
			return nil, errors.New("powerbi /groups: the answer is not a list of workspaces")
		}
		for _, w := range page.Value {
			if w.ID == "" {
				return nil, errors.New("powerbi /groups: a listed workspace has no id")
			}
			w.ID = strings.ToLower(w.ID)
			all = append(all, w)
		}
		if len(page.Value) < powerbiWorkspacePage {
			break
		}
	}
	if len(c.settings.Workspaces) == 0 {
		if len(all) == 0 {
			return nil, refused(nil, "the app is in no Power BI workspace: add it to each workspace to read, as a Contributor (Manage access in the workspace)")
		}
		slices.SortFunc(all, func(a, b powerbiWorkspace) int { return strings.Compare(a.ID, b.ID) })
		return all, nil
	}
	var named []powerbiWorkspace
	for _, id := range c.settings.Workspaces {
		i := slices.IndexFunc(all, func(w powerbiWorkspace) bool { return w.ID == id })
		if i < 0 {
			return nil, refused(nil, "the app isn't in workspace %s: add it as a Contributor (Manage access in the workspace), and check the ID", id)
		}
		named = append(named, all[i])
	}
	return named, nil
}

// models are the workspaces' semantic models, oldest first, each with the
// prefix of its tables' names: its name as a slug and the start of its ID,
// which no other model's takes.
func (c *powerbiClient) models(ctx context.Context) ([]powerbiModel, error) {
	workspaces, err := c.workspaces(ctx)
	if err != nil {
		return nil, err
	}
	var models []powerbiModel
	for _, w := range workspaces {
		var page struct {
			Value []powerbiModel `json:"value"`
		}
		if err := c.get(ctx, "/groups/"+url.PathEscape(w.ID)+"/datasets", "the semantic models of workspace "+w.Name, &page); err != nil {
			return nil, err
		}
		if page.Value == nil {
			return nil, fmt.Errorf("powerbi workspace %s: the answer is not a list of semantic models", w.ID)
		}
		for _, m := range page.Value {
			if !entraGUIDRE.MatchString(strings.ToLower(m.ID)) {
				return nil, fmt.Errorf("powerbi workspace %s: a listed semantic model's id is %q", w.ID, m.ID)
			}
			m.ID, m.workspace = strings.ToLower(m.ID), w
			models = append(models, m)
		}
	}
	slices.SortFunc(models, func(a, b powerbiModel) int {
		return cmp.Or(strings.Compare(a.CreatedDate, b.CreatedDate), strings.Compare(a.ID, b.ID))
	})
	taken := map[string]bool{powerbiModelsTable: true, powerbiMeasuresTable: true}
	for i, m := range models {
		prefix := cmp.Or(notionSlug(m.Name), "model") + "__" + m.ID[:8]
		if taken[prefix] {
			prefix = notionSuffixed(taken, prefix, m.ID)
		}
		taken[prefix] = true
		models[i].prefix = prefix
	}
	return models, nil
}

// powerbiTableName is a model table's name in the connection.
func powerbiTableName(m powerbiModel, table string) string { return m.prefix + "." + table }

// powerbiAnswer is one DAX query's rows, or why it has none or only some.
type powerbiAnswer struct {
	rows []json.RawMessage
	// cut is Power BI's word that the rows are not all of them: a cap hit.
	cut string
}

// query runs one DAX query on model and returns its one table's rows. A
// query Power BI refused is errPowerBIQuery; an answer cut short by a cap
// says so in cut.
func (c *powerbiClient) query(ctx context.Context, m powerbiModel, dax string) (powerbiAnswer, error) {
	payload, err := json.Marshal(map[string]any{
		"queries":            []map[string]string{{"query": dax}},
		"serializerSettings": map[string]bool{"includeNulls": true},
	})
	if err != nil {
		return powerbiAnswer{}, err
	}
	status, body, err := c.do(ctx, http.MethodPost,
		"/groups/"+url.PathEscape(m.workspace.ID)+"/datasets/"+url.PathEscape(m.ID)+"/executeQueries", payload)
	if err == nil {
		err = c.status(status, body, "semantic model "+m.label())
	}
	if err != nil {
		return powerbiAnswer{}, err
	}
	type failure struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	var answer struct {
		Error   *failure `json:"error"`
		Results []struct {
			Error  *failure `json:"error"`
			Tables []struct {
				Rows  []json.RawMessage `json:"rows"`
				Error *failure          `json:"error"`
			} `json:"tables"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return powerbiAnswer{}, fmt.Errorf("powerbi semantic model %s: the answer is not JSON: %w", m.ID, err)
	}
	said := func(f *failure) string { return cmp.Or(f.Message, f.Code, "an error") }
	switch {
	case answer.Error != nil:
		return powerbiAnswer{}, refused(errPowerBIQuery, "Power BI refused a query of semantic model %s: %s", m.label(), said(answer.Error))
	case len(answer.Results) != 1:
		return powerbiAnswer{}, fmt.Errorf("powerbi semantic model %s: %d results for one query", m.ID, len(answer.Results))
	case answer.Results[0].Error != nil:
		return powerbiAnswer{}, refused(errPowerBIQuery, "Power BI refused a query of semantic model %s: %s", m.label(), said(answer.Results[0].Error))
	case len(answer.Results[0].Tables) != 1:
		return powerbiAnswer{}, fmt.Errorf("powerbi semantic model %s: %d tables for one query", m.ID, len(answer.Results[0].Tables))
	}
	t := answer.Results[0].Tables[0]
	if t.Rows == nil {
		t.Rows = []json.RawMessage{}
	}
	if t.Error != nil {
		if len(t.Rows) == 0 {
			return powerbiAnswer{}, refused(errPowerBIQuery, "Power BI refused a query of semantic model %s: %s", m.label(), said(t.Error))
		}
		return powerbiAnswer{rows: t.Rows, cut: said(t.Error)}, nil
	}
	return powerbiAnswer{rows: t.Rows}, nil
}

// powerbiRow decodes one result row, its numbers kept as written, by its
// columns' names: a result column is keyed Table[Column] for a model
// column, and [Name] for one a query names.
func powerbiRow(raw json.RawMessage) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var keyed map[string]any
	if err := decoder.Decode(&keyed); err != nil || keyed == nil {
		return nil, fmt.Errorf("powerbi: a result row is not an object")
	}
	row := make(map[string]any, len(keyed))
	for key, v := range keyed {
		row[powerbiColumnOf(key)] = v
	}
	return row, nil
}

// powerbiColumnOf is a result column's name without its table: what is
// between the first [ and the last ], with ]] read as ].
//
//	powerbiColumnOf("Sales[Amount]")    // "Amount"
//	powerbiColumnOf("[Name]")           // "Name"
//	powerbiColumnOf("T[a]]b]")          // "a]b"
func powerbiColumnOf(key string) string {
	open := strings.IndexByte(key, '[')
	if open < 0 || !strings.HasSuffix(key, "]") {
		return key
	}
	return strings.ReplaceAll(key[open+1:len(key)-1], "]]", "]")
}

// powerbiTable is a table reference in DAX: its name in single quotes.
func powerbiTable(name string) string { return "'" + strings.ReplaceAll(name, "'", "''") + "'" }

// powerbiColumn is a column reference in DAX: its table's, then its name
// in square brackets.
func powerbiColumn(table, column string) string {
	return powerbiTable(table) + "[" + strings.ReplaceAll(column, "]", "]]") + "]"
}

// powerbiString is a string literal in DAX.
func powerbiString(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// powerbiSchema is what a model holds, as the INFO.VIEW functions say:
// its tables (by their names in the model) with their columns, keys and
// relationships. described says the functions answered; a model that
// refused them is read through COLUMNSTATISTICS, without types, keys,
// relationships or measures.
type powerbiSchema struct {
	tables    []*Table
	described bool
}

func (s powerbiSchema) table(name string) *Table {
	for _, t := range s.tables {
		if strings.EqualFold(t.Name, name) {
			return t
		}
	}
	return nil
}

// powerbiTypes are the column types INFO.VIEW.COLUMNS writes (Int64,
// Number, Decimal, String, DateTime, Boolean, Binary, as a live model
// writes them; Power BI Desktop's names too), by what a column holds:
// Whole number (Int64), Decimal number (Double), Fixed decimal number
// (Decimal), Text, Date/time, True/false, Binary.
var powerbiTypes = map[string]string{
	"int64": "Int64", "whole number": "Int64", "integer": "Int64",
	"double": "Double", "decimal number": "Double", "number": "Double",
	"decimal": "Decimal", "fixed decimal number": "Decimal", "currency": "Decimal",
	"string": "String", "text": "String",
	"datetime": "DateTime", "date/time": "DateTime", "date": "DateTime", "time": "DateTime",
	"boolean": "Boolean", "true/false": "Boolean",
	"binary": "Binary",
}

// schema reads model's tables with INFO.VIEW.TABLES and INFO.VIEW.COLUMNS,
// its keys and relationships with INFO.VIEW.RELATIONSHIPS, and when Power
// BI refuses the INFO.VIEW functions, its tables and columns with
// COLUMNSTATISTICS. Private tables (Power BI's own date tables) and row
// number columns are left out. Tables are named as the model names them.
func (c *powerbiClient) schema(ctx context.Context, m powerbiModel) (powerbiSchema, error) {
	tables, err := c.query(ctx, m, "EVALUATE INFO.VIEW.TABLES()")
	if errors.Is(err, errPowerBIQuery) {
		return c.statistics(ctx, m)
	}
	if err != nil {
		return powerbiSchema{}, err
	}
	s := powerbiSchema{described: true}
	for _, raw := range tables.rows {
		row, err := powerbiRow(raw)
		if err != nil {
			return powerbiSchema{}, err
		}
		name, _ := row["Name"].(string)
		if name == "" {
			return powerbiSchema{}, fmt.Errorf("powerbi semantic model %s: INFO.VIEW.TABLES lists a table without a name", m.ID)
		}
		if row["IsPrivate"] != true {
			s.tables = append(s.tables, &Table{Name: name})
		}
	}
	columns, err := c.query(ctx, m, "EVALUATE INFO.VIEW.COLUMNS()")
	if err != nil {
		return powerbiSchema{}, err
	}
	for _, raw := range columns.rows {
		row, err := powerbiRow(raw)
		if err != nil {
			return powerbiSchema{}, err
		}
		table, _ := row["Table"].(string)
		name, _ := row["Name"].(string)
		typ, _ := row["DataType"].(string)
		category, _ := row["DataCategory"].(string)
		kind, _ := row["Type"].(string)
		t := s.table(table)
		if t == nil || name == "" || strings.EqualFold(category, "RowNumber") || strings.EqualFold(kind, "RowNumber") {
			continue
		}
		t.Columns = append(t.Columns, Column{Name: name, Type: cmp.Or(powerbiTypes[strings.ToLower(typ)], typ), Nullable: row["IsNullable"] != false})
		if row["IsKey"] == true && len(t.PrimaryKey) == 0 {
			t.PrimaryKey = []string{name}
		}
	}
	relationships, err := c.query(ctx, m, "EVALUATE INFO.VIEW.RELATIONSHIPS()")
	if err != nil {
		return powerbiSchema{}, err
	}
	for _, raw := range relationships.rows {
		row, err := powerbiRow(raw)
		if err != nil {
			return powerbiSchema{}, err
		}
		from, to := s.table(fmt.Sprint(row["FromTable"])), s.table(fmt.Sprint(row["ToTable"]))
		if from == nil || to == nil || !strings.EqualFold(fmt.Sprint(row["ToCardinality"]), "One") {
			continue
		}
		fromColumn, toColumn := powerbiColumnNamed(*from, fmt.Sprint(row["FromColumn"])), powerbiColumnNamed(*to, fmt.Sprint(row["ToColumn"]))
		if fromColumn == "" || toColumn == "" {
			continue
		}
		// The one side of a relationship holds each value once: Power BI
		// refuses a refresh that would repeat one.
		if len(to.PrimaryKey) == 0 {
			to.PrimaryKey = []string{toColumn}
		}
		from.ForeignKeys = append(from.ForeignKeys, ForeignKey{Column: fromColumn, ReferencedTable: powerbiTableName(m, to.Name), ReferencedColumn: toColumn})
	}
	return s, nil
}

// powerbiColumnNamed is t's column named name, as DAX names match: case
// aside; "" when it has none.
func powerbiColumnNamed(t Table, name string) string {
	for _, c := range t.Columns {
		if strings.EqualFold(c.Name, name) {
			return c.Name
		}
	}
	return ""
}

// statistics reads model's tables and columns with COLUMNSTATISTICS, a DAX
// function any reader may run, for a model that refuses INFO.VIEW. Power
// BI's own date tables and row number columns are left out by name.
func (c *powerbiClient) statistics(ctx context.Context, m powerbiModel) (powerbiSchema, error) {
	answer, err := c.query(ctx, m, "EVALUATE COLUMNSTATISTICS()")
	if err != nil {
		return powerbiSchema{}, err
	}
	var s powerbiSchema
	for _, raw := range answer.rows {
		row, err := powerbiRow(raw)
		if err != nil {
			return powerbiSchema{}, err
		}
		table, _ := row["Table Name"].(string)
		column, _ := row["Column Name"].(string)
		if table == "" || column == "" || strings.HasPrefix(column, "RowNumber-") ||
			strings.HasPrefix(table, "LocalDateTable_") || strings.HasPrefix(table, "DateTableTemplate_") {
			continue
		}
		t := s.table(table)
		if t == nil {
			t = &Table{Name: table}
			s.tables = append(s.tables, t)
		}
		t.Columns = append(t.Columns, Column{Name: column, Nullable: true})
	}
	return s, nil
}

// counts are the rows of each of tables, in one query.
func (c *powerbiClient) counts(ctx context.Context, m powerbiModel, tables []*Table) (map[string]int64, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	parts := make([]string, len(tables))
	for i, t := range tables {
		parts[i] = fmt.Sprintf(`ROW("table", %s, "rows", COUNTROWS(%s))`, powerbiString(t.Name), powerbiTable(t.Name))
	}
	dax := "EVALUATE " + parts[0]
	if len(parts) > 1 {
		dax = "EVALUATE UNION(" + strings.Join(parts, ", ") + ")"
	}
	answer, err := c.query(ctx, m, dax)
	if err != nil {
		return nil, err
	}
	counts := map[string]int64{}
	for _, raw := range answer.rows {
		row, err := powerbiRow(raw)
		if err != nil {
			return nil, err
		}
		n, _ := row["rows"].(json.Number) // an empty table counts BLANK
		rows, _ := n.Int64()
		counts[fmt.Sprint(row["table"])] = rows
	}
	return counts, nil
}

// Discover proves the client secret with a token, then lists what the app
// may read: the semantic models of its workspaces, each model's tables with
// their columns, keys and relationships, and the models and their measures
// as two tables of their own. A model with row-level security, or one Power
// BI won't let the app query, is unavailable, saying why; none readable at
// all refuses the test with the first one's reason.
func (k *powerbiKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, models, err := k.run(ctx, src, true)
	if err != nil {
		return Discovery{}, err
	}
	d := Discovery{Tables: []Table{{Name: powerbiModelsTable, PrimaryKey: []string{"id"}, Columns: powerbiModelColumns}}}
	measures, described, plain, firstWhy := false, 0, 0, ""
	unavailable := func(m powerbiModel, why string) {
		d.Unavailable = append(d.Unavailable, Unavailable{Name: m.label(), Reason: why})
		firstWhy = cmp.Or(firstWhy, why)
	}
	var data []Table
	for _, m := range models {
		if m.IsEffectiveIdentityRequired {
			unavailable(m, "it has row-level security, under which Power BI lets no app query a model")
			continue
		}
		s, err := c.schema(ctx, m)
		var refusal *RefusedError
		switch {
		case (errors.Is(err, errPowerBIQuery) || errors.Is(err, errPowerBIDenied) || errors.Is(err, errPowerBIGone)) && errors.As(err, &refusal):
			unavailable(m, refusal.Message)
			continue
		case err != nil:
			return Discovery{}, err
		}
		// A table of measures alone has no column to read.
		s.tables = slices.DeleteFunc(s.tables, func(t *Table) bool { return len(t.Columns) == 0 })
		// The counts are a test's hint: a model that won't count (a
		// DirectQuery source that is down) is still listed.
		var counts map[string]int64
		if !src.ForSync {
			if counts, err = c.counts(ctx, m, s.tables); err != nil && !errors.Is(err, errPowerBIQuery) {
				return Discovery{}, err
			}
		}
		if s.described {
			measures, described = true, described+1
		} else {
			plain++
		}
		for _, t := range s.tables {
			name := t.Name
			t.Name = powerbiTableName(m, name)
			if n, ok := counts[name]; ok {
				t.EstimatedRows = &n
			}
			data = append(data, *t)
		}
	}
	if len(data) == 0 {
		if firstWhy != "" {
			return Discovery{}, refused(nil, "the app can read no semantic model: %s", firstWhy)
		}
		return Discovery{}, refused(nil, "the app's workspaces hold no semantic model with a table to read")
	}
	if measures {
		d.Tables = append(d.Tables, Table{Name: powerbiMeasuresTable, PrimaryKey: []string{"model_id", "table", "name"}, Columns: powerbiMeasureColumns,
			ForeignKeys: []ForeignKey{foreignKey("model_id", powerbiModelsTable, "id")}})
	}
	slices.SortFunc(data, func(a, b Table) int { return strings.Compare(a.Name, b.Name) })
	for i, t := range data {
		if i >= powerbiMaxTables {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t.Name,
				Reason: fmt.Sprintf("past the %d tables one connection reads; name fewer workspaces to read it", powerbiMaxTables)})
			continue
		}
		d.Tables = append(d.Tables, t)
	}
	for _, name := range c.settings.Tables {
		if !slices.ContainsFunc(d.Tables, func(t Table) bool { return t.Name == name }) {
			return Discovery{}, invalid("table %q is not in the semantic models the app can read", name)
		}
	}
	if !src.ForSync && plain > 0 {
		d.Warnings = append(d.Warnings, fmt.Sprintf("Power BI wouldn't describe %d of %d semantic models (INFO.VIEW), so their columns have no types, "+
			"their relationships no foreign keys, and their measures aren't listed", plain, plain+described))
	}
	return d, nil
}

// powerbiModelColumns are the semantic_models table's.
var powerbiModelColumns = []Column{
	{Name: "id", Type: "string"}, {Name: "name", Type: "string"}, {Name: "workspace_id", Type: "string"},
	{Name: "workspace", Type: "string"}, {Name: "web_url", Type: "string", Nullable: true},
	{Name: "configured_by", Type: "string", Nullable: true}, {Name: "created_at", Type: "string", Nullable: true},
	{Name: "storage_mode", Type: "string", Nullable: true}, {Name: "refreshable", Type: "boolean"},
	{Name: "row_level_security", Type: "boolean"}, {Name: "table_prefix", Type: "string"},
}

// powerbiMeasureColumns are the measures table's: each measure's DAX, never
// its value.
var powerbiMeasureColumns = []Column{
	{Name: "model_id", Type: "string"}, {Name: "table", Type: "string"}, {Name: "name", Type: "string"},
	{Name: "expression", Type: "string", Nullable: true}, {Name: "description", Type: "string", Nullable: true},
	{Name: "format_string", Type: "string", Nullable: true}, {Name: "display_folder", Type: "string", Nullable: true},
	{Name: "data_type", Type: "string", Nullable: true}, {Name: "hidden", Type: "boolean", Nullable: true},
	{Name: "state", Type: "string", Nullable: true},
}

// Sync reads one table in full: the models, their measures, or a model
// table, page by page, with the client and models its read's Discover
// listed (run).
func (k *powerbiKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	c, models, err := k.run(ctx, src, false)
	if err != nil {
		return table, err
	}
	switch table.Name {
	case powerbiModelsTable:
		for _, m := range models {
			if err := w.Write(map[string]any{
				"id": m.ID, "name": m.Name, "workspace_id": m.workspace.ID, "workspace": m.workspace.Name,
				"web_url": nilIfEmpty(m.WebURL), "configured_by": nilIfEmpty(m.ConfiguredBy), "created_at": nilIfEmpty(m.CreatedDate),
				"storage_mode": nilIfEmpty(m.TargetStorageMode), "refreshable": m.IsRefreshable,
				"row_level_security": m.IsEffectiveIdentityRequired, "table_prefix": m.prefix,
			}); err != nil {
				return table, err
			}
		}
		return table, nil
	case powerbiMeasuresTable:
		return table, c.measures(ctx, models, w)
	}
	prefix, name, ok := strings.Cut(table.Name, ".")
	i := slices.IndexFunc(models, func(m powerbiModel) bool { return m.prefix == prefix })
	if !ok || i < 0 {
		return table, refused(nil, "table %s's semantic model is no longer in a workspace the app reads; test the connection again", table.Name)
	}
	return c.rows(ctx, models[i], name, table, w)
}

// measures writes every measure of the models that INFO.VIEW describes; a
// model with row-level security, or one whose INFO.VIEW query Power BI
// refuses, has none to read. INFO.VIEW leaves out a measure's DAX through
// the Execute Queries API, so each comes from the model's definition
// (definitions) where the app may read it, and is null where not.
func (c *powerbiClient) measures(ctx context.Context, models []powerbiModel, w RowWriter) error {
	for _, m := range models {
		if m.IsEffectiveIdentityRequired {
			continue
		}
		answer, err := c.query(ctx, m, "EVALUATE INFO.VIEW.MEASURES()")
		switch {
		case errors.Is(err, errPowerBIQuery):
			continue // a model Power BI won't describe, as Discover found it
		case err != nil:
			return err
		}
		var rows []map[string]any
		dax := false
		for _, raw := range answer.rows {
			row, err := powerbiRow(raw)
			if err != nil {
				return err
			}
			out := map[string]any{"model_id": m.ID}
			for column, field := range map[string]string{"table": "Table", "name": "Name", "expression": "Expression", "description": "Description",
				"format_string": "FormatString", "display_folder": "DisplayFolder", "data_type": "DataType", "hidden": "IsHidden", "state": "State"} {
				out[column] = row[field]
			}
			if out["table"] == nil || out["name"] == nil {
				return fmt.Errorf("powerbi semantic model %s: INFO.VIEW.MEASURES lists a measure without its table or name", m.ID)
			}
			dax = dax || out["expression"] != nil
			rows = append(rows, out)
		}
		if len(rows) > 0 && !dax {
			expressions, err := c.definitions(ctx, m)
			switch {
			case errors.Is(err, errPowerBIDefinition):
				// One model Fabric won't export can't hold back every
				// other's measures: its DAX is left null.
				log.From(ctx).Warn("powerbi: a semantic model's definition failed; its measures are written without their DAX",
					"model", m.ID, "err", err)
			case err != nil:
				return err
			}
			for _, out := range rows {
				if e, ok := expressions[powerbiMeasureKey(fmt.Sprint(out["table"]), fmt.Sprint(out["name"]))]; ok {
					out["expression"] = e
				}
			}
		}
		for _, out := range rows {
			if err := w.Write(out); err != nil {
				return err
			}
		}
	}
	return nil
}

// powerbiMeasureKey names a measure as DAX matches names: case aside.
func powerbiMeasureKey(table, name string) string {
	return strings.ToLower(table) + "\x00" + strings.ToLower(name)
}

// errPowerBIDefinition is a model whose definition Fabric refused (a 4xx,
// such as OperationNotSupportedForItem), failed to export, or took too long
// to: that model's, not the read's.
var errPowerBIDefinition = errors.New("powerbi: the model's definition can't be read")

// definitions are model's measures' DAX by powerbiMeasureKey, from its
// TMSL definition (Fabric's getDefinition, a long-running operation polled
// by its id on Fabric's own host), which an app may read only with write
// permission on the model: a Contributor of its workspace. A model the app
// may not read so has none, and no error; one Fabric refuses, fails or
// takes too long for is errPowerBIDefinition; Fabric unreachable, throttling
// past the retries or failing with a 5xx fails the read.
func (c *powerbiClient) definitions(ctx context.Context, m powerbiModel) (map[string]string, error) {
	what := "the definition of semantic model " + m.label()
	status, header, body, err := c.send(ctx, c.fabric, c.pace, http.MethodPost,
		c.k.fabric+"/workspaces/"+url.PathEscape(m.workspace.ID)+"/semanticModels/"+url.PathEscape(m.ID)+"/getDefinition?format=TMSL", []byte("{}"))
	if err == nil {
		err = c.status(status, body, what)
	}
	switch {
	case errors.Is(err, errPowerBIDenied) || errors.Is(err, errPowerBIGone):
		return nil, nil
	case err != nil && status >= 400 && status < 500:
		return nil, fmt.Errorf("%w: %w", errPowerBIDefinition, err)
	case err != nil:
		return nil, err
	}
	if status == http.StatusAccepted {
		operation := header.Get("x-ms-operation-id")
		if !entraGUIDRE.MatchString(strings.ToLower(operation)) {
			return nil, fmt.Errorf("powerbi %s: Fabric named no operation (%q)", what, operation)
		}
		for poll := 0; ; poll++ {
			if poll == powerbiOperationPolls {
				return nil, refused(errPowerBIDefinition, "Fabric took too long to give %s", what)
			}
			wait := powerbiOperationPoll
			if seconds, err := strconv.Atoi(header.Get("Retry-After")); err == nil && seconds > 0 {
				wait = min(time.Duration(seconds)*time.Second, powerbiOperationWait)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
			if status, header, body, err = c.send(ctx, c.fabric, c.pace, http.MethodGet, c.k.fabric+"/operations/"+operation, nil); err == nil {
				err = c.status(status, body, what)
			}
			if err != nil {
				return nil, err
			}
			var state struct {
				Status string `json:"status"`
				Error  *struct {
					ErrorCode string `json:"errorCode"`
					Message   string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(body, &state); err != nil {
				return nil, fmt.Errorf("powerbi %s: the operation's state is not JSON: %w", what, err)
			}
			if state.Status == "Failed" {
				said := "no reason given"
				if state.Error != nil {
					said = cmp.Or(state.Error.Message, state.Error.ErrorCode, said)
				}
				return nil, refused(errPowerBIDefinition, "Fabric failed to give %s: %s", what, said)
			}
			if state.Status == "Succeeded" {
				break
			}
		}
		if status, _, body, err = c.send(ctx, c.fabric, c.pace, http.MethodGet, c.k.fabric+"/operations/"+operation+"/result", nil); err == nil {
			err = c.status(status, body, what)
		}
		if err != nil {
			return nil, err
		}
	}
	return powerbiDefinitionMeasures(body)
}

// powerbiDefinitionMeasures reads the measures' DAX from a getDefinition
// result: its model.bim part, TMSL, whose expressions are a string or an
// array of lines.
func powerbiDefinitionMeasures(body []byte) (map[string]string, error) {
	var result struct {
		Definition struct {
			Parts []struct {
				Path    string `json:"path"`
				Payload string `json:"payload"`
			} `json:"parts"`
		} `json:"definition"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("powerbi: a model definition is not JSON: %w", err)
	}
	payload := ""
	for _, part := range result.Definition.Parts {
		if part.Path == "model.bim" {
			payload = part.Payload
		}
	}
	if payload == "" {
		return nil, errors.New("powerbi: a model definition has no model.bim")
	}
	bim, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return nil, fmt.Errorf("powerbi: model.bim is not base64: %w", err)
	}
	var model struct {
		Model struct {
			Tables []struct {
				Name     string `json:"name"`
				Measures []struct {
					Name       string          `json:"name"`
					Expression json.RawMessage `json:"expression"`
				} `json:"measures"`
			} `json:"tables"`
		} `json:"model"`
	}
	if err := json.Unmarshal(bim, &model); err != nil {
		return nil, fmt.Errorf("powerbi: model.bim is not a TMSL model: %w", err)
	}
	expressions := map[string]string{}
	for _, t := range model.Model.Tables {
		for _, m := range t.Measures {
			var text string
			var lines []string
			switch {
			case json.Unmarshal(m.Expression, &text) == nil:
			case json.Unmarshal(m.Expression, &lines) == nil:
				text = strings.Join(lines, "\n")
			default:
				return nil, fmt.Errorf("powerbi: model.bim's measure %s has no expression", m.Name)
			}
			expressions[powerbiMeasureKey(t.Name, m.Name)] = text
		}
	}
	return expressions, nil
}

// powerbiPageTypes are the column types a table is paged by, best first:
// the ones whose values DAX compares and writes exactly. A column without a
// type (a model INFO.VIEW doesn't describe) is paged by its values' JSON.
var powerbiPageTypes = []string{"Int64", "String", "Decimal", "Double", ""}

// rows reads model table name in full. A table that fits one query's
// caps is read whole; a larger one in pages of the column with the most
// distinct values (paged): its blank rows first, then TOPN of the rows
// past the last page's value, every row tied with a page's last included.
// The rows read must be the rows Power BI counted first, or the read fails:
// a page cut short with no word of it, or a refresh in the middle, would
// otherwise publish a part of the table.
func (c *powerbiClient) rows(ctx context.Context, m powerbiModel, name string, table Table, w RowWriter) (Table, error) {
	count, err := c.query(ctx, m, "EVALUATE ROW(\"rows\", COUNTROWS("+powerbiTable(name)+"))")
	if err != nil {
		return table, err
	}
	var total int64
	if len(count.rows) == 1 {
		row, err := powerbiRow(count.rows[0])
		if err != nil {
			return table, err
		}
		if n, ok := row["rows"].(json.Number); ok {
			if total, err = n.Int64(); err != nil {
				return table, fmt.Errorf("powerbi table %s: COUNTROWS is %v", table.Name, n)
			}
		}
	}
	page := powerbiMaxRows
	if len(table.Columns) > 0 {
		page = max(min(powerbiMaxRows, powerbiMaxValues/len(table.Columns)), powerbiMinPage)
	}
	out := powerbiWriter{table: table, w: w}
	if total <= int64(page) {
		answer, err := c.query(ctx, m, "EVALUATE "+powerbiTable(name))
		if err != nil {
			return table, err
		}
		if answer.cut == "" && int64(len(answer.rows)) == total {
			if err := out.write(answer.rows); err != nil {
				return table, err
			}
			return out.table, nil
		}
		// Power BI cut the table short (its 15 MB cap): read it in pages.
		page = max(page/2, powerbiMinPage)
	}
	column, err := c.pageColumn(ctx, m, name, table)
	if err != nil {
		return table, err
	}
	ref := powerbiColumn(name, column.Name)
	blanks, err := c.query(ctx, m, "EVALUATE FILTER("+powerbiTable(name)+", ISBLANK("+ref+"))")
	switch {
	case err != nil:
		return table, err
	case blanks.cut != "":
		return table, refused(nil, "table %s has more rows with no %s than one Power BI query can read (%s); it can't be read", table.Name, column.Name, blanks.cut)
	}
	if err := out.write(blanks.rows); err != nil {
		return table, err
	}
	last := ""
	for {
		filter := "NOT ISBLANK(" + ref + ")"
		if last != "" {
			filter += " && " + ref + " > " + last
		}
		dax := fmt.Sprintf("EVALUATE TOPN(%d, FILTER(%s, %s), %s, ASC) ORDER BY %s ASC", page, powerbiTable(name), filter, ref, ref)
		answer, err := c.query(ctx, m, dax)
		if err != nil {
			return table, err
		}
		if answer.cut != "" {
			if page == powerbiMinPage {
				return table, refused(nil, "a page of %d rows of table %s is more than one Power BI query can read (%s); it can't be read", page, table.Name, answer.cut)
			}
			page = max(page/2, powerbiMinPage)
			continue
		}
		if len(answer.rows) == 0 {
			break
		}
		if err := out.write(answer.rows); err != nil {
			return table, err
		}
		if out.n > total {
			break
		}
		lastRow, err := powerbiRow(answer.rows[len(answer.rows)-1])
		if err != nil {
			return table, err
		}
		if last, err = powerbiLiteral(column.Type, lastRow[column.Name]); err != nil {
			return table, fmt.Errorf("powerbi table %s, column %s: %w", table.Name, column.Name, err)
		}
	}
	if out.n != total {
		return table, refused(nil, "Power BI gave %d rows of table %s, which counted %d; the model may have refreshed while it was read, so Helix will read it again",
			out.n, table.Name, total)
	}
	return out.table, nil
}

// pageColumn is the column table is paged by: of the columns of a type in
// powerbiPageTypes, the one with the most distinct values, counted in one
// query; a tie goes to the better type, then the earlier column.
func (c *powerbiClient) pageColumn(ctx context.Context, m powerbiModel, name string, table Table) (Column, error) {
	var candidates []Column
	for _, col := range table.Columns {
		if slices.Contains(powerbiPageTypes, col.Type) {
			candidates = append(candidates, col)
		}
	}
	if len(candidates) == 0 {
		return Column{}, refused(nil, "table %s is too large for one Power BI query and has no whole number, text or decimal column to read it in pages by", table.Name)
	}
	parts := make([]string, len(candidates))
	for i, col := range candidates {
		parts[i] = fmt.Sprintf(`"c%d", DISTINCTCOUNTNOBLANK(%s)`, i, powerbiColumn(name, col.Name))
	}
	answer, err := c.query(ctx, m, "EVALUATE ROW("+strings.Join(parts, ", ")+")")
	if err != nil {
		return Column{}, err
	}
	if len(answer.rows) != 1 {
		return Column{}, fmt.Errorf("powerbi table %s: the distinct counts are %d rows", table.Name, len(answer.rows))
	}
	row, err := powerbiRow(answer.rows[0])
	if err != nil {
		return Column{}, err
	}
	best, bestCount := -1, int64(-1)
	for i, col := range candidates {
		n, _ := row["c"+strconv.Itoa(i)].(json.Number)
		count, _ := n.Int64()
		if best < 0 || count > bestCount || count == bestCount &&
			slices.Index(powerbiPageTypes, col.Type) < slices.Index(powerbiPageTypes, candidates[best].Type) {
			best, bestCount = i, count
		}
	}
	return candidates[best], nil
}

// powerbiNumberRE is a number DAX reads as a literal.
var powerbiNumberRE = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

// powerbiLiteral is a value of a column of type typ as a DAX literal, for a
// page's filter: text quoted, numbers as written. A value DAX can't read
// back exactly, such as a number in exponent form, is an error.
func powerbiLiteral(typ string, v any) (string, error) {
	switch v := v.(type) {
	case string:
		if typ == "" || typ == "String" {
			return powerbiString(v), nil
		}
	case json.Number:
		s := v.String()
		switch {
		case typ == "String":
		case typ == "Int64" && strings.Contains(s, "."):
		case powerbiNumberRE.MatchString(s):
			return s, nil
		}
	}
	return "", fmt.Errorf("can't page by the value %v", v)
}

// powerbiWriter writes a model table's rows: each as one JSON object of
// the table's columns in their order, then any the rows hold that the table
// doesn't (added since discovery), sorted; a Fixed decimal number as its
// digits in a string, never a float. It counts the rows it writes.
type powerbiWriter struct {
	table Table
	w     RowWriter
	names []string
	types map[string]string
	n     int64
}

func (p *powerbiWriter) write(rows []json.RawMessage) error {
	for _, raw := range rows {
		row, err := powerbiRow(raw)
		if err != nil {
			return err
		}
		if p.names == nil {
			p.types = map[string]string{}
			var extra []string
			for _, col := range p.table.Columns {
				if _, ok := row[col.Name]; ok {
					p.names = append(p.names, col.Name)
					p.types[col.Name] = col.Type
				}
			}
			for name := range row {
				if _, ok := p.types[name]; !ok {
					extra = append(extra, name)
				}
			}
			slices.Sort(extra)
			p.names = append(p.names, extra...)
			columns := make([]Column, 0, len(p.names))
			for _, name := range p.names {
				col := Column{Name: name, Nullable: true}
				if i := slices.IndexFunc(p.table.Columns, func(c Column) bool { return c.Name == name }); i >= 0 {
					col = p.table.Columns[i]
				}
				columns = append(columns, col)
			}
			p.table.Columns = columns
		}
		values := make([]any, len(p.names))
		for i, name := range p.names {
			v, ok := row[name]
			if !ok {
				return fmt.Errorf("powerbi table %s: a row has no column %s", p.table.Name, name)
			}
			if n, isNumber := v.(json.Number); isNumber && p.types[name] == "Decimal" {
				v = n.String()
			}
			values[i] = v
		}
		if len(row) != len(p.names) {
			return fmt.Errorf("powerbi table %s: a row has %d columns, the table %d", p.table.Name, len(row), len(p.names))
		}
		encoded, err := jsonObject(p.names, values)
		if err != nil {
			return err
		}
		if err := p.w.WriteJSON(encoded); err != nil {
			return err
		}
		p.n++
	}
	return nil
}
