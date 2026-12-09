package connector

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/sync/errgroup"
)

// The salesforce kind reads a Salesforce org through its REST API, signed in
// with the client credentials flow of an External Client App (or Connected
// App) the customer makes: its consumer key and secret, sent to the org's My
// Domain, give a session of the app's Run As user, whose profile and
// permission sets decide every object, field and record the connector reads.
//
// Its tables are a fixed set of standard objects (salesforceStandard) and
// every custom object (…__c) the Run As user can query, each keyed by Id,
// with a column per field its describe lists (compound addresses and
// locations as one JSON object, binary fields left out) and a foreign key
// per lookup to one other table. Every read is a REST query paged by keyset
// (salesforceClient.page); an object that archives its old records, as
// tasks and events do, is read through queryAll, which alone returns them
// (salesforceArchives). Changes are read by SystemModstamp, and deletes
// from the getDeleted resource, or the recycle bin for an object Salesforce
// keeps no deletes of (salesforce_changes.go). Every request names the one
// API version salesforceAPIVersion.
var (
	_ Targeted     = (*salesforceKind)(nil)
	_ ChangeReader = (*salesforceKind)(nil)
)

// salesforceAPIVersion is the REST API version every request names
// (Winter '25). A new version is a deliberate change: Salesforce keeps each
// for years, and its describes, errors and limits may differ.
const salesforceAPIVersion = "v62.0"

// salesforceData is the root of every REST resource the kind reads.
const salesforceData = "/services/data/" + salesforceAPIVersion

// salesforceStandard are the standard objects the connector reads, in the
// order it lists them, when the org has them and the Run As user may query
// them. Custom objects follow, by name.
var salesforceStandard = []string{
	"Account", "Contact", "Lead", "Opportunity", "OpportunityContactRole", "OpportunityLineItem", "Case", "CaseComment",
	"User", "Campaign", "CampaignMember", "Task", "Event", "Contract", "Order", "OrderItem", "Product2", "Pricebook2",
	"PricebookEntry", "Quote",
}

const (
	// salesforcePage is the records one query of an object asks for: the
	// REST API's largest batch. salesforceWidePage is a page's records when
	// an object's fields take several queries, few enough that their ids
	// fit the IN list of the queries after the first in one URL.
	salesforcePage     = 2000
	salesforceWidePage = 200
	// salesforceFieldBudget is the bytes of field names one query selects.
	// Salesforce refuses a URL over 16,384 bytes; this leaves room for the
	// object, the WHERE clause and salesforceWidePage ids, encoded.
	salesforceFieldBudget = 8000
	// salesforceDescribes is how many objects Discover describes at once.
	salesforceDescribes = 8
	// salesforcePreviews are the tables a test reads salesforcePreviewRows
	// rows of, and salesforceCounted the objects one record count asks for.
	salesforcePreviews    = 20
	salesforcePreviewRows = 5
	salesforceCounted     = 100
	// salesforceReserve is the percent of the org's daily API requests a
	// read leaves to the customer's other integrations: it stops once
	// Sforce-Limit-Info says fewer remain.
	salesforceReserve = 10
	// salesforceMaxField bounds a consumer key and secret, which Salesforce
	// makes far shorter.
	salesforceMaxField = 255
	// salesforceTimeout is how long a request may take: a query runs for up
	// to 120 seconds before Salesforce answers, and its page then arrives.
	salesforceTimeout = 150 * time.Second
)

// salesforceDomainSuffixes are the hosts a My Domain may end in, as
// Salesforce documents its My Domain URLs: production, sandbox, Developer
// Edition, scratch and demo orgs all under my.salesforce.com, and
// Government Cloud Plus under my.salesforce.mil.
var salesforceDomainSuffixes = []string{".my.salesforce.com", ".my.salesforce.mil"}

var (
	salesforceLabelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	// salesforceIDRE is a record id as the API writes it: 15 or 18 letters
	// and digits. Ids are written into SOQL only once they match it.
	salesforceIDRE = regexp.MustCompile(`^[A-Za-z0-9]{15}([A-Za-z0-9]{3})?$`)
	// salesforceNameRE is an object's or field's API name. Names are
	// written into SOQL only once they match it.
	salesforceNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)
	// salesforceUsageRE is Sforce-Limit-Info's daily API usage: used/allowed.
	salesforceUsageRE = regexp.MustCompile(`api-usage=(\d+)/(\d+)`)
)

// SalesforceSettings are a Salesforce connector's stored settings; the
// consumer secret is its credential.
type SalesforceSettings struct {
	// MyDomain is the org's My Domain origin, https://<name>.my.salesforce.com.
	MyDomain string `json:"my_domain"`
	// ConsumerKey is the External Client App's consumer key (its client id).
	ConsumerKey string `json:"consumer_key"`
}

type salesforceKind struct {
	// org replaces every org's My Domain when set: tests point it at a fake.
	org  string
	http *http.Client
}

func (k *salesforceKind) Name() string        { return "salesforce" }
func (k *salesforceKind) DisplayName() string { return "Salesforce" }

// Prepare checks the My Domain, the consumer key and the secret, and stores
// the My Domain as its https origin.
func (k *salesforceKind) Prepare(src Source) (json.RawMessage, error) {
	var s SalesforceSettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes only its My Domain URL, consumer key and consumer secret")
	}
	domain, err := salesforceDomain(s.MyDomain)
	if err != nil {
		return nil, err
	}
	token := func(v string) bool {
		return v != "" && len(v) <= salesforceMaxField &&
			!strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
	}
	key := strings.TrimSpace(s.ConsumerKey)
	if !token(key) {
		return nil, invalid("enter the External Client App's consumer key")
	}
	if !token(strings.TrimSpace(src.Secret)) {
		return nil, invalid("enter the External Client App's consumer secret")
	}
	return json.Marshal(SalesforceSettings{MyDomain: domain, ConsumerKey: key})
}

// salesforceDomain is a My Domain URL as its https origin, lower case; a
// bare host is taken as https.
func salesforceDomain(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" ||
		strings.Trim(u.Path, "/") != "" {
		return "", invalid("enter the org's My Domain URL, such as https://acme.my.salesforce.com")
	}
	host := strings.ToLower(u.Hostname())
	i := slices.IndexFunc(salesforceDomainSuffixes, func(suffix string) bool { return strings.HasSuffix(host, suffix) })
	if i < 0 {
		return "", invalid("enter the org's My Domain URL, which ends in .my.salesforce.com (Setup › My Domain), not its lightning.force.com address")
	}
	name := strings.TrimSuffix(host, salesforceDomainSuffixes[i])
	if name == "" || slices.ContainsFunc(strings.Split(name, "."), func(label string) bool { return !salesforceLabelRE.MatchString(label) }) {
		return "", invalid("enter the org's My Domain URL, such as https://acme.my.salesforce.com")
	}
	return "https://" + host, nil
}

func (k *salesforceKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 0) }

// Target is the org and the app the secret signs in to: a secret is the
// app's, so a new consumer key needs it entered again too.
func (k *salesforceKind) Target(settings json.RawMessage) (string, error) {
	var s SalesforceSettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", err
	}
	return s.MyDomain + " " + s.ConsumerKey, nil
}

// salesforceObject is an object as describeGlobal lists it.
type salesforceObject struct {
	Name                string `json:"name"`
	Label               string `json:"label"`
	Queryable           bool   `json:"queryable"`
	Retrieveable        bool   `json:"retrieveable"`
	Replicateable       bool   `json:"replicateable"`
	DeprecatedAndHidden bool   `json:"deprecatedAndHidden"`
}

// salesforceField is a field as an object's describe lists it.
type salesforceField struct {
	Name                string   `json:"name"`
	Type                string   `json:"type"`
	Nillable            bool     `json:"nillable"`
	ReferenceTo         []string `json:"referenceTo"`
	CompoundFieldName   string   `json:"compoundFieldName"`
	DeprecatedAndHidden bool     `json:"deprecatedAndHidden"`
}

// salesforceTypes are the field types whose values are JSON numbers,
// booleans or objects; every other type's are strings (dates and times in
// ISO 8601), except anyType's, which may be any of them.
var salesforceTypes = map[string]string{
	"boolean": "boolean", "int": "number", "long": "number", "double": "number", "currency": "number", "percent": "number",
	"address": "object", "location": "object", "anyType": "",
}

// salesforceSkipped are field types the connector never reads: binary
// content, which the REST API serves only one record at a time.
var salesforceSkipped = map[string]bool{"base64": true}

// Discover signs in, lists the objects the Run As user may query and
// describes each one the connector reads. A standard object the org lacks
// or hides from the user, or one Salesforce refuses to describe, is
// unavailable, saying why. A test (not a sync) also reads each table's
// record count and a few rows of the first tables, or why Salesforce
// refused them (Table.Problem).
func (k *salesforceKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	objects, err := c.objects(ctx)
	if err != nil {
		return Discovery{}, err
	}
	var (
		d    Discovery
		read []salesforceObject
	)
	for _, name := range salesforceStandard {
		o, ok := objects[name]
		switch {
		case !ok:
			d.Unavailable = append(d.Unavailable, Unavailable{Name: name, Reason: "the org doesn't have this object, or the Run As user " +
				"may not read it; give the user Read access to it in a permission set"})
		case !o.Queryable || !o.Retrieveable || o.DeprecatedAndHidden:
			d.Unavailable = append(d.Unavailable, Unavailable{Name: name, Reason: "Salesforce doesn't let the API query this object"})
		default:
			read = append(read, o)
		}
	}
	var custom []string
	for name, o := range objects {
		if strings.HasSuffix(name, "__c") && o.Queryable && o.Retrieveable && !o.DeprecatedAndHidden {
			custom = append(custom, name)
		}
	}
	slices.Sort(custom)
	for _, name := range custom {
		read = append(read, objects[name])
	}
	tables := make([]*Table, len(read))
	refs := make([]map[string][]string, len(read))
	why := make([]string, len(read))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(salesforceDescribes)
	for i, o := range read {
		g.Go(func() error {
			var err error
			tables[i], refs[i], err = c.describe(gctx, o.Name)
			var denied *salesforceAPIError
			if errors.As(err, &denied) && denied.denied() {
				why[i], err = denied.message, nil
			}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return Discovery{}, err
	}
	readable := map[string]bool{}
	for i, t := range tables {
		if t != nil {
			readable[t.Name] = true
		} else if why[i] == "" {
			why[i] = "the object has no Id field"
		}
	}
	for i, t := range tables {
		if t == nil {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: read[i].Name, Reason: why[i]})
			continue
		}
		// A lookup to one readable object is its foreign key; one that may
		// point at several (a task's WhoId) is none.
		for _, column := range t.Columns {
			targets := slices.DeleteFunc(slices.Clone(refs[i][column.Name]), func(name string) bool { return !readable[name] })
			if len(targets) == 1 {
				t.ForeignKeys = append(t.ForeignKeys, foreignKey(column.Name, targets[0], "Id"))
			}
		}
		d.Tables = append(d.Tables, *t)
	}
	if len(d.Tables) == 0 {
		return Discovery{}, refused(nil, "the Run As user of this app may read none of the objects Helix reads; give it Read access "+
			"to accounts, contacts, opportunities or other objects in a permission set, then test again")
	}
	if src.ForSync {
		return d, nil
	}
	if err := c.count(ctx, d.Tables); err != nil {
		return Discovery{}, err
	}
	for i := range d.Tables[:min(len(d.Tables), salesforcePreviews)] {
		t := &d.Tables[i]
		scope := salesforceScopeOf(*t, salesforceCurrent)
		rows, _, err := c.page(ctx, t.Name, salesforceChunks(t.Columns), scope, salesforceWhere(scope.keep), "Id", salesforcePreviewRows)
		// An object Salesforce won't query as a sync would says so on its
		// table, which the sync then fails on; the others still show.
		var refusal *salesforceAPIError
		if errors.As(err, &refusal) {
			t.Problem = "Salesforce refused to read it: " + refusal.message
			continue
		}
		if err != nil {
			return Discovery{}, err
		}
		for _, row := range rows {
			raw, _ := json.Marshal(row) // decoded JSON always encodes
			t.Preview = append(t.Preview, raw)
		}
	}
	return d, nil
}

// Sync reads every record of the table's object, by Id.
func (k *salesforceKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	c, err := k.client(src)
	if err != nil {
		return table, err
	}
	return table, c.read(ctx, table, salesforceCurrent, "", w.WriteJSON)
}

// salesforceClient is one read's requests to an org, with the session its
// client credentials gave, which every call shares.
type salesforceClient struct {
	k *salesforceKind
	// org is the My Domain as stored; origin is where requests go, the same
	// unless a test replaces it.
	org, origin, key, secret string
	mu                       sync.Mutex
	session                  string
}

func (k *salesforceKind) client(src Source) (*salesforceClient, error) {
	var s SalesforceSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil || s.MyDomain == "" {
		return nil, invalid("Salesforce settings are malformed; enter them again")
	}
	return &salesforceClient{k: k, org: s.MyDomain, origin: cmp.Or(k.org, s.MyDomain), key: s.ConsumerKey, secret: strings.TrimSpace(src.Secret)}, nil
}

// token is the session to send: the one held, else a new one. stale is a
// session the org refused: a new one replaces it, unless another call
// already did.
func (c *salesforceClient) token(ctx context.Context, stale string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != "" && c.session != stale {
		return c.session, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {c.key}, "client_secret": {c.secret}}
	status, body, err := fetch(ctx, c.k.http, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, c.origin+"/services/oauth2/token", strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Accept", "application/json")
			readOnly(req) // a token exchange changes nothing
		}
		return req, err
	})
	if err != nil {
		return "", refused(err, "could not reach Salesforce at %s; check the My Domain URL", c.origin)
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &answer) // an answer that isn't JSON is worded by its status
	switch {
	case status == http.StatusOK && answer.AccessToken != "":
		c.session = answer.AccessToken
		return c.session, nil
	case status == http.StatusOK:
		return "", fmt.Errorf("salesforce token: the answer holds no access token")
	case status != http.StatusBadRequest && status != http.StatusUnauthorized:
		return "", refused(nil, "Salesforce's sign-in failed (HTTP %d); try again", status)
	}
	return "", salesforceSignInRefused(answer.Error, answer.Description)
}

// salesforceSignInRefused words the token endpoint's refusal (Salesforce's
// OAuth error codes). Each stays until someone changes the app or enters
// another key or secret, so each is a rejected credential.
func salesforceSignInRefused(code, description string) error {
	why := cmp.Or(strings.TrimSpace(description), code, "no reason given")
	switch code {
	case "invalid_client", "invalid_client_id", "invalid_client_credentials":
		return rejectedCredential("Salesforce", nil, "Salesforce rejected the consumer key or secret (%s); copy both from the External Client App again", why)
	case "unsupported_grant_type":
		return rejectedCredential("Salesforce", nil, "the External Client App doesn't allow the client credentials flow (%s); enable it in the app's OAuth settings", why)
	case "oauth_flow_disabled":
		return rejectedCredential("Salesforce", nil, "the External Client App is disabled (%s); enable it in Setup › External Client App Manager", why)
	case "invalid_grant":
		// The client credentials flow grants only the api scope: an app
		// without it (Full access alone included) is "no valid scopes defined".
		if strings.Contains(description, "scope") {
			return rejectedCredential("Salesforce", nil, "the External Client App has no scope this flow grants (%s); add the "+
				"Manage user data via APIs (api) scope to its OAuth settings", why)
		}
		return rejectedCredential("Salesforce", nil, "Salesforce refused the client credentials flow (%s); enable it on the External Client App, "+
			"choose its Run As user, and use the org's My Domain URL", why)
	}
	return rejectedCredential("Salesforce", nil, "Salesforce refused to sign in (%s)", why)
}

// salesforceAPIError is a REST call's refusal: its HTTP status and the
// first of Salesforce's errors, [{"message": …, "errorCode": …}].
type salesforceAPIError struct {
	status        int
	code, message string
}

func (e *salesforceAPIError) Error() string {
	return fmt.Sprintf("salesforce: HTTP %d %s: %s", e.status, e.code, e.message)
}

// denied is a refusal of the Run As user's access to one object, not of the
// connection: Discover lists that object as unavailable.
func (e *salesforceAPIError) denied() bool {
	switch e.code {
	case "INSUFFICIENT_ACCESS", "INSUFFICIENT_ACCESS_OR_READONLY", "INVALID_TYPE", "NOT_FOUND":
		return true
	}
	return e.status == http.StatusNotFound
}

// get sends one GET of path (under the org, or a nextRecordsUrl) and returns
// its body. fetch retries a rate limit and an outage. A session the org
// refuses is replaced once (a session may time out mid-read); a second
// refusal is a rejected credential. Every answer's Sforce-Limit-Info is
// checked against salesforceReserve.
func (c *salesforceClient) get(ctx context.Context, path string, query url.Values) ([]byte, error) {
	target := c.origin + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	stale := ""
	for {
		session, err := c.token(ctx, stale)
		if err != nil {
			return nil, err
		}
		status, header, body, err := fetchWithHeader(ctx, c.k.http, func() (*http.Request, error) {
			req, err := http.NewRequest(http.MethodGet, target, nil)
			if err == nil {
				req.Header = http.Header{"Authorization": {"Bearer " + session}, "Accept": {"application/json"}}
			}
			return req, err
		})
		if err != nil {
			return nil, refused(err, "could not reach Salesforce; try again")
		}
		if status == http.StatusUnauthorized && stale == "" {
			stale = session
			continue
		}
		if err := salesforceUsage(header.Get("Sforce-Limit-Info")); err != nil {
			return nil, err
		}
		if status/100 == 2 {
			return body, nil
		}
		return nil, salesforceRefusal(status, body)
	}
}

// salesforceUsage refuses to go on once the org's daily API requests left
// are under salesforceReserve percent, so a sync never spends the requests
// the customer's other integrations need. The refusal is retried.
func salesforceUsage(info string) error {
	m := salesforceUsageRE.FindStringSubmatch(info)
	if m == nil {
		return nil
	}
	used, _ := strconv.ParseInt(m[1], 10, 64) // the pattern holds digits only
	allowed, _ := strconv.ParseInt(m[2], 10, 64)
	if allowed > 0 && used*100 >= allowed*(100-salesforceReserve) {
		return refused(nil, "this Salesforce org has used %d of its %d API requests of the last 24 hours; Helix leaves the last %d%% "+
			"to your other integrations and will retry", used, allowed, salesforceReserve)
	}
	return nil
}

// salesforceRefusal words a REST call Salesforce refused.
func salesforceRefusal(status int, body []byte) error {
	var errs []struct {
		Message   string `json:"message"`
		ErrorCode string `json:"errorCode"`
	}
	_ = json.Unmarshal(body, &errs) // a body that isn't Salesforce's errors is worded by its status
	e := &salesforceAPIError{status: status, message: fmt.Sprintf("HTTP %d", status)}
	if len(errs) > 0 {
		e.code, e.message = errs[0].ErrorCode, cmp.Or(strings.TrimSpace(errs[0].Message), e.message)
	}
	switch {
	case status == http.StatusUnauthorized:
		return rejectedCredential("Salesforce", e, "Salesforce rejected the session the app's client credentials gave (%s); "+
			"check the External Client App and its Run As user", e.message)
	case e.code == "API_DISABLED_FOR_ORG" || e.code == "API_CURRENTLY_DISABLED":
		return rejectedCredential("Salesforce", e, "Salesforce API access is off for this org or the Run As user (%s); "+
			"give the user the API Enabled permission, on an edition with API access", e.message)
	case e.code == "REQUEST_LIMIT_EXCEEDED":
		return refused(e, "Salesforce refused the request for a limit of the org (%s); Helix will retry", e.message)
	case e.denied():
		return refused(e, "Salesforce refused the Run As user access (%s); give it Read access in a permission set", e.message)
	}
	return refused(e, "Salesforce refused a request (%s)", e.message)
}

// objects are describeGlobal's objects, by name; a name SOQL couldn't hold is left out.
func (c *salesforceClient) objects(ctx context.Context) (map[string]salesforceObject, error) {
	body, err := c.get(ctx, salesforceData+"/sobjects", nil)
	if err != nil {
		return nil, err
	}
	var global struct {
		SObjects []salesforceObject `json:"sobjects"`
	}
	if err := json.Unmarshal(body, &global); err != nil || global.SObjects == nil {
		return nil, fmt.Errorf("salesforce describeGlobal: the answer lists no objects")
	}
	out := make(map[string]salesforceObject, len(global.SObjects))
	for _, o := range global.SObjects {
		if salesforceNameRE.MatchString(o.Name) {
			out[o.Name] = o
		}
	}
	return out, nil
}

// describe is an object's table and each column's lookup targets; a nil
// table for an object without an Id.
func (c *salesforceClient) describe(ctx context.Context, object string) (*Table, map[string][]string, error) {
	body, err := c.get(ctx, salesforceData+"/sobjects/"+url.PathEscape(object)+"/describe", nil)
	if err != nil {
		return nil, nil, err
	}
	var described struct {
		Fields []salesforceField `json:"fields"`
	}
	if err := json.Unmarshal(body, &described); err != nil || described.Fields == nil {
		return nil, nil, fmt.Errorf("salesforce describe %s: the answer lists no fields", object)
	}
	// A compound address or location is read whole, as one object, so its
	// components (BillingCity, …) are left out.
	compound := map[string]bool{}
	for _, f := range described.Fields {
		if f.Type == "address" || f.Type == "location" {
			compound[f.Name] = true
		}
	}
	table := &Table{Name: object, PrimaryKey: []string{"Id"}, Dense: true}
	refs := map[string][]string{}
	hasID := false
	for _, f := range described.Fields {
		if f.DeprecatedAndHidden || salesforceSkipped[f.Type] || compound[f.CompoundFieldName] || !salesforceNameRE.MatchString(f.Name) {
			continue
		}
		hasID = hasID || f.Name == "Id"
		kind, typed := salesforceTypes[f.Type]
		if !typed {
			kind = "string"
		}
		table.Columns = append(table.Columns, Column{Name: f.Name, Type: kind, Nullable: f.Nillable})
		if len(f.ReferenceTo) > 0 {
			refs[f.Name] = f.ReferenceTo
		}
	}
	if !hasID {
		return nil, nil, nil
	}
	return table, refs, nil
}

// count sets each table's EstimatedRows from Salesforce's record counts,
// which it refreshes now and then: a hint for a test.
func (c *salesforceClient) count(ctx context.Context, tables []Table) error {
	for batch := range slices.Chunk(tables, salesforceCounted) {
		names := make([]string, len(batch))
		for i, t := range batch {
			names[i] = t.Name
		}
		body, err := c.get(ctx, salesforceData+"/limits/recordCount", url.Values{"sObjects": {strings.Join(names, ",")}})
		var refusal *salesforceAPIError
		if errors.As(err, &refusal) {
			return nil // an org that refuses its counts shows none
		}
		if err != nil {
			return err
		}
		var counts struct {
			SObjects []struct {
				Name  string `json:"name"`
				Count int64  `json:"count"`
			} `json:"sObjects"`
		}
		if err := json.Unmarshal(body, &counts); err != nil {
			return fmt.Errorf("salesforce record counts: %w", err)
		}
		for _, n := range counts.SObjects {
			if i := slices.Index(names, n.Name); i >= 0 {
				batch[i].EstimatedRows = &n.Count
			}
		}
	}
	return nil
}

// salesforceChunks splits the columns into the field lists of the queries
// that read a page: each list within salesforceFieldBudget, the first
// starting with Id (and SystemModstamp, which change reads order by), the
// others with Id alone, which joins their records to the first's.
func salesforceChunks(columns []Column) [][]string {
	first := []string{"Id"}
	if slices.ContainsFunc(columns, func(c Column) bool { return c.Name == "SystemModstamp" }) {
		first = append(first, "SystemModstamp")
	}
	chunks, size := [][]string{first}, len(strings.Join(first, ","))
	for _, column := range columns {
		if column.Name == "Id" || column.Name == "SystemModstamp" {
			continue
		}
		if size+1+len(column.Name) > salesforceFieldBudget {
			chunks, size = append(chunks, []string{"Id"}), len("Id")
		}
		last := len(chunks) - 1
		chunks[last], size = append(chunks[last], column.Name), size+1+len(column.Name)
	}
	return chunks
}

// salesforceRecords are which of an object's records a read takes.
type salesforceRecords int

const (
	// salesforceCurrent are the records not deleted, archived ones included.
	salesforceCurrent salesforceRecords = iota
	// salesforceRecycled are the deleted records the recycle bin still holds.
	salesforceRecycled
)

// salesforceScope is how a read of an object's records asks for them:
// through queryAll or query, and the conditions every page keeps.
type salesforceScope struct {
	all  bool
	keep []string
}

// salesforceArchives says an object archives its old records (IsArchived:
// tasks and events a year past), which query leaves out and only queryAll
// returns, with the deleted ones besides.
func salesforceArchives(t Table) bool {
	has := func(name string) bool {
		return slices.ContainsFunc(t.Columns, func(c Column) bool { return c.Name == name })
	}
	return has("IsArchived") && has("IsDeleted")
}

// salesforceScopeOf is how a read of table takes records. query takes the
// live ones but leaves out what an object archived, so an object that
// archives is read through queryAll, without its deleted records; the
// recycle bin's are read through queryAll too.
func salesforceScopeOf(table Table, records salesforceRecords) salesforceScope {
	switch {
	case records == salesforceRecycled:
		return salesforceScope{all: true, keep: []string{"IsDeleted = true"}}
	case salesforceArchives(table):
		return salesforceScope{all: true, keep: []string{"IsDeleted = false"}}
	}
	return salesforceScope{}
}

// salesforceWhere is a WHERE clause of every condition given, or none.
func salesforceWhere(conds []string) string {
	conds = slices.DeleteFunc(slices.Clone(conds), func(c string) bool { return c == "" })
	if len(conds) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(conds, " AND ")
}

// read writes every record of table among records where cond holds (a SOQL
// condition, or none), as one JSON object each. A full read pages by Id, a
// change read (cond on SystemModstamp) by SystemModstamp then Id: each
// page starts after the last record of the one before, which needs no
// server cursor and reads a record changed meanwhile again, never skips
// one.
func (c *salesforceClient) read(ctx context.Context, table Table, records salesforceRecords, cond string, write func([]byte) error) error {
	chunks := salesforceChunks(table.Columns)
	limit := salesforcePage
	if len(chunks) > 1 {
		limit = salesforceWidePage
	}
	order, byTime := "Id", cond != ""
	if byTime {
		order = "SystemModstamp, Id"
	}
	scope := salesforceScopeOf(table, records)
	where := salesforceWhere(append(slices.Clone(scope.keep), cond))
	for previous := ""; ; {
		rows, last, err := c.page(ctx, table.Name, chunks, scope, where, order, limit)
		if err != nil {
			return err
		}
		for _, row := range rows {
			raw, _ := json.Marshal(row) // decoded JSON always encodes
			if err := write(raw); err != nil {
				return err
			}
		}
		if last == nil {
			return nil
		}
		id, _ := salesforceID(last) // page checked every id
		if id == previous {
			return fmt.Errorf("salesforce %s: a page ends where the one before did", table.Name)
		}
		previous = id
		after := fmt.Sprintf("Id > '%s'", id)
		if byTime {
			var text string
			_ = json.Unmarshal(last["SystemModstamp"], &text) // salesforceTime refuses what isn't text
			at, err := salesforceTime(text)
			if err != nil {
				return fmt.Errorf("salesforce %s: a record's SystemModstamp: %w", table.Name, err)
			}
			stamp := at.Format(salesforceSOQLTime)
			after = fmt.Sprintf("(SystemModstamp > %s OR (SystemModstamp = %s AND Id > '%s'))", stamp, stamp, id)
		}
		where = salesforceWhere(append(slices.Clone(scope.keep), after))
	}
}

// page reads one page of an object: up to limit records where the WHERE
// clause holds, in order, with every field of chunks. The first chunk's
// query picks the records; each other chunk's reads the same records by Id,
// and a record one of them no longer finds (deleted meanwhile) is left
// out. last is the first query's last record when it filled the page, so
// more may follow; nil when the object holds no more.
func (c *salesforceClient) page(ctx context.Context, object string, chunks [][]string, scope salesforceScope, where, order string,
	limit int) (rows []map[string]json.RawMessage, last map[string]json.RawMessage, err error) {
	soql := fmt.Sprintf("SELECT %s FROM %s%s ORDER BY %s LIMIT %d", strings.Join(chunks[0], ","), object, where, order, limit)
	rows, err = c.query(ctx, soql, scope.all)
	if err != nil {
		return nil, nil, err
	}
	if len(rows) > limit {
		return nil, nil, fmt.Errorf("salesforce %s: a page holds more records than it asked for", object)
	}
	if len(rows) == limit {
		last = rows[len(rows)-1]
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		if ids[i], err = salesforceID(row); err != nil {
			return nil, nil, fmt.Errorf("salesforce %s: %w", object, err)
		}
	}
	for _, chunk := range chunks[1:] {
		if len(rows) == 0 {
			break
		}
		in := fmt.Sprintf("Id IN ('%s')", strings.Join(ids, "','"))
		soql := fmt.Sprintf("SELECT %s FROM %s%s", strings.Join(chunk, ","), object, salesforceWhere(append(slices.Clone(scope.keep), in)))
		more, err := c.query(ctx, soql, scope.all)
		if err != nil {
			return nil, nil, err
		}
		byID := make(map[string]map[string]json.RawMessage, len(more))
		for _, m := range more {
			id, err := salesforceID(m)
			if err != nil {
				return nil, nil, fmt.Errorf("salesforce %s: %w", object, err)
			}
			byID[id] = m
		}
		kept, keptIDs := rows[:0], ids[:0]
		for i, row := range rows {
			m, ok := byID[ids[i]]
			if !ok {
				continue
			}
			for field, value := range m {
				row[field] = value
			}
			kept, keptIDs = append(kept, row), append(keptIDs, ids[i])
		}
		rows, ids = kept, keptIDs
	}
	return rows, last, nil
}

// query runs one SOQL query, through queryAll when all is set, following
// nextRecordsUrl until Salesforce says it is done (a wide object's batches
// can be smaller than asked), and returns its records without their
// attributes.
func (c *salesforceClient) query(ctx context.Context, soql string, all bool) ([]map[string]json.RawMessage, error) {
	path, params := salesforceData+"/query", url.Values{"q": {soql}}
	if all {
		path = salesforceData + "/queryAll"
	}
	var out []map[string]json.RawMessage
	for {
		body, err := c.get(ctx, path, params)
		if err != nil {
			return nil, err
		}
		var page struct {
			Done           *bool                        `json:"done"`
			NextRecordsURL string                       `json:"nextRecordsUrl"`
			Records        []map[string]json.RawMessage `json:"records"`
		}
		if err := json.Unmarshal(body, &page); err != nil || page.Done == nil {
			return nil, fmt.Errorf("salesforce query: the answer is not a page of records")
		}
		for _, record := range page.Records {
			delete(record, "attributes")
			out = append(out, record)
		}
		if *page.Done {
			return out, nil
		}
		if !strings.HasPrefix(page.NextRecordsURL, salesforceData+"/query/") && !strings.HasPrefix(page.NextRecordsURL, salesforceData+"/queryAll/") {
			return nil, fmt.Errorf("salesforce query: a page says more follow but gives no next page")
		}
		path, params = page.NextRecordsURL, nil
	}
}

// salesforceID is a record's Id, refused unless it is one.
func salesforceID(record map[string]json.RawMessage) (string, error) {
	var id string
	if err := json.Unmarshal(record["Id"], &id); err != nil || !salesforceIDRE.MatchString(id) {
		return "", fmt.Errorf("a record has no valid Id: %s", record["Id"])
	}
	return id, nil
}

// salesforceSOQLTime is a SOQL datetime literal, in UTC to the millisecond.
const salesforceSOQLTime = "2006-01-02T15:04:05.000Z"

// salesforceTime reads a datetime as the REST API writes it
// (2026-11-02T10:00:00.000+0000), or in RFC 3339.
func salesforceTime(text string) (time.Time, error) {
	for _, layout := range []string{"2006-01-02T15:04:05.000-0700", time.RFC3339Nano} {
		if t, err := time.Parse(layout, text); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a datetime", text)
}
