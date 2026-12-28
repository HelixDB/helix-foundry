package connector

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

var (
	_ PassKind     = (*atlassianKind)(nil)
	_ Targeted     = (*atlassianKind)(nil)
	_ ChangeReader = (*atlassianKind)(nil)
)

// atlassianSiteRE is an Atlassian Cloud site's host, captured without its
// domain: <site>.atlassian.net, as Atlassian names sites.
var atlassianSiteRE = regexp.MustCompile(`^([a-z0-9][a-z0-9-]{0,62})\.atlassian\.net$`)

// Jira project keys are an upper-case letter, then upper-case letters,
// digits and underscores; Confluence space keys are letters and digits,
// a personal space's a tilde and its owner's account id.
var (
	jiraProjectKeyRE     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,254}$`)
	confluenceSpaceKeyRE = regexp.MustCompile(`^~?[A-Za-z0-9_:-]{1,255}$`)
	// atlassianTokenRE takes any API token: printable ASCII without spaces.
	atlassianTokenRE = regexp.MustCompile(`^[\x21-\x7e]{16,1000}$`)
)

// atlassianMaxKeys is the most projects or spaces the settings name.
const atlassianMaxKeys = 100

// atlassianSiteTemplate is where Endpoints.Atlassian names the site.
const atlassianSiteTemplate = "{site}"

const (
	// jiraPageSize is the most issues one enhanced search page returns
	// with their fields, and the projects and users a page asks for.
	jiraPageSize = 100
	// jiraProjectChunk is how many projects one JQL names: the search
	// takes no unbounded query, so every one names its projects.
	jiraProjectChunk = 100
	// confluencePageSize is the most a Confluence v2 list returns per page,
	// confluenceSpaceChunk the most space ids its pages filter takes, and
	// confluenceIDChunk the most page ids.
	confluencePageSize   = 250
	confluenceSpaceChunk = 100
	confluenceIDChunk    = 250
)

// atlassianInterval spaces one read's requests: Atlassian's Cloud limits
// are a points budget per site and account an hour, plus bursts per
// endpoint, so a read keeps to 10 a second, and to 1 a second once
// Atlassian says it is near the limit (X-RateLimit-NearLimit). Tests set
// both to 0.
var (
	atlassianInterval     = 100 * time.Millisecond
	atlassianNearInterval = time.Second
)

// maxAtlassianPages bounds one list. Tests lower it.
var maxAtlassianPages = 100_000

type atlassianKind struct {
	// sites is where requests go: an https URL whose "{site}" is the
	// site's name, so tests point every site at one server.
	sites string
	http  *http.Client
}

func (k *atlassianKind) Name() string        { return "atlassian" }
func (k *atlassianKind) DisplayName() string { return "Atlassian" }

// AtlassianSettings are an Atlassian connector's settings: its Cloud site,
// the account the API token belongs to, and the products it reads. A
// product is on when present; its keys, when any, are the only projects or
// spaces it reads, and none reads all the account can see.
type AtlassianSettings struct {
	// Site is https://<site>.atlassian.net, with no path.
	Site       string               `json:"site"`
	Email      string               `json:"email"`
	Jira       *AtlassianJira       `json:"jira,omitempty"`
	Confluence *AtlassianConfluence `json:"confluence,omitempty"`
}

// AtlassianJira reads Jira: the projects named, or every project the account can browse.
type AtlassianJira struct {
	Projects []string `json:"projects,omitempty"`
}

// AtlassianConfluence reads Confluence: the spaces named, or every space the account can view.
type AtlassianConfluence struct {
	Spaces []string `json:"spaces,omitempty"`
}

// The Confluence pages stream: each current page's body as Markdown.
var confluencePagesStream = Stream{Name: "pages", Table: "pages", Title: "Pages", Format: Markdown,
	Description: "Each current Confluence page the account can view, as Markdown: its title as a heading, then its body, " +
		"with code macros as code blocks and info, note, warning and tip panels as quotes."}

// Prepare checks the token's shape, the site (a URL or its bare name,
// stored as https://<site>.atlassian.net), the email, that Jira or
// Confluence is on, and the keys it filters on.
func (k *atlassianKind) Prepare(src Source) (json.RawMessage, error) {
	if !atlassianTokenRE.MatchString(strings.TrimSpace(src.Secret)) {
		return nil, invalid("enter an Atlassian API token, made at id.atlassian.com › Security › API tokens")
	}
	var s AtlassianSettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes a site, an email, and Jira's projects or Confluence's spaces")
	}
	site, err := atlassianSite(s.Site)
	if err != nil {
		return nil, err
	}
	s.Site = "https://" + site + ".atlassian.net"
	email := strings.TrimSpace(s.Email)
	if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email {
		return nil, invalid("enter the email of the Atlassian account the API token belongs to")
	}
	s.Email = email
	if s.Jira == nil && s.Confluence == nil {
		return nil, invalid("turn on Jira, Confluence or both")
	}
	if s.Jira != nil {
		if s.Jira.Projects, err = atlassianKeys(s.Jira.Projects, strings.ToUpper, jiraProjectKeyRE, "Jira project"); err != nil {
			return nil, err
		}
	}
	if s.Confluence != nil {
		if s.Confluence.Spaces, err = atlassianKeys(s.Confluence.Spaces, strings.Clone, confluenceSpaceKeyRE, "Confluence space"); err != nil {
			return nil, err
		}
	}
	return json.Marshal(s)
}

// atlassianSite is the site's name from what a person typed: its name
// alone, its host, or any URL on it (a page they had open), https only.
func atlassianSite(typed string) (string, error) {
	typed = strings.ToLower(strings.TrimSpace(typed))
	if !strings.Contains(typed, "://") {
		if !strings.Contains(typed, ".") && !strings.Contains(typed, "/") {
			typed += ".atlassian.net"
		}
		typed = "https://" + typed
	}
	u, err := url.Parse(typed)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return "", invalid("enter your Atlassian Cloud site, such as https://acme.atlassian.net")
	}
	m := atlassianSiteRE.FindStringSubmatch(u.Hostname())
	if m == nil || strings.HasSuffix(m[1], "-") {
		return "", invalid("enter your Atlassian Cloud site, such as https://acme.atlassian.net: Foundry reads Cloud sites only")
	}
	return m[1], nil
}

// atlassianKeys trims, normalizes and checks keys, keeping the first of each.
func atlassianKeys(keys []string, normalize func(string) string, re *regexp.Regexp, what string) ([]string, error) {
	var out []string
	for _, key := range keys {
		key = normalize(strings.TrimSpace(key))
		if !re.MatchString(key) {
			return nil, invalid("%q is not a %s key", key, what)
		}
		if !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	if len(out) > atlassianMaxKeys {
		return nil, invalid("name at most %d %s keys, or none to read every one", atlassianMaxKeys, what)
	}
	return out, nil
}

// settings are a source's prepared settings.
func (k *atlassianKind) settings(src Source) (AtlassianSettings, error) {
	var s AtlassianSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil || s.Site == "" {
		return s, invalid("this Atlassian connector's settings are not readable; edit them and save again")
	}
	return s, nil
}

// Target is the site: the token is entered for one site's account.
func (k *atlassianKind) Target(settings json.RawMessage) (string, error) {
	s, err := k.settings(Source{Settings: settings})
	return s.Site, err
}

func (k *atlassianKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 0) }

// Streams are Confluence's pages while Confluence is on.
func (k *atlassianKind) Streams(src Source) []Stream {
	if s, err := k.settings(src); err == nil && s.Confluence != nil {
		return []Stream{confluencePagesStream}
	}
	return nil
}

// The tables of each product, and their keys.
var (
	jiraObjects = []saasTable{
		{"projects", "project_id"}, {"issues", "issue_id"}, {"issue_comments", "comment_id"},
		{"issue_links", "link_id"}, {"users", "account_id"},
	}
	confluenceObjects = []saasTable{{"spaces", "space_id"}, {"pages", "page_id"}}
	// atlassianForeignKeys join the tables; a page's author and a space's
	// are Atlassian accounts too, so they join Jira's users when it is read.
	atlassianForeignKeys = map[string][]ForeignKey{
		"projects": {foreignKey("lead_id", "users", "account_id")},
		"issues": {foreignKey("project_id", "projects", "project_id"), foreignKey("assignee_id", "users", "account_id"),
			foreignKey("reporter_id", "users", "account_id"), foreignKey("creator_id", "users", "account_id"),
			foreignKey("parent_id", "issues", "issue_id")},
		"issue_comments": {foreignKey("issue_id", "issues", "issue_id"), foreignKey("author_id", "users", "account_id")},
		"issue_links":    {foreignKey("from_issue_id", "issues", "issue_id"), foreignKey("to_issue_id", "issues", "issue_id")},
		"pages": {foreignKey("space_id", "spaces", "space_id"), foreignKey("parent_id", "pages", "page_id"),
			foreignKey("author_id", "users", "account_id"), foreignKey("owner_id", "users", "account_id")},
	}
)

// Discover proves the email and token (myself), and lists the tables of
// each product that is on:
//   - Jira: a 403 or 404 on /myself is a site without Jira for the
//     account, whose tables are unavailable. Users needs the Browse users
//     and groups global permission.
//   - Confluence: one space proves the account reads it the same way.
//
// A project or space the settings name that the account can't see is
// unavailable. A site where the account reads neither product is refused.
func (k *atlassianKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	s, err := k.settings(src)
	if err != nil {
		return Discovery{}, err
	}
	c, err := k.client(s, src.Secret)
	if err != nil {
		return Discovery{}, err
	}
	jira, err := c.myself(ctx)
	if err != nil {
		return Discovery{}, err
	}
	readable := map[string]bool{}
	var unavailable []Unavailable
	if s.Jira != nil && !jira {
		unavailable = productDenied(jiraObjects, "this account has no access to Jira on this site")
	} else if s.Jira != nil {
		u, err := c.discoverJira(ctx, *s.Jira, readable)
		if err != nil {
			return Discovery{}, err
		}
		unavailable = append(unavailable, u...)
	}
	if s.Confluence != nil {
		u, err := c.discoverConfluence(ctx, *s.Confluence, readable)
		if err != nil {
			return Discovery{}, err
		}
		unavailable = append(unavailable, u...)
	}
	var objects []saasTable
	if s.Jira != nil {
		objects = append(objects, jiraObjects...)
	}
	if s.Confluence != nil {
		objects = append(objects, confluenceObjects...)
	}
	d := saasDiscovery(objects, func(name string) bool { return readable[name] }, atlassianForeignKeys)
	// saasDiscovery lists each unreadable table without a reason; ours say why.
	d.Unavailable = unavailable
	if len(d.Tables) == 0 {
		return Discovery{}, refused(nil, "this account can read neither Jira nor Confluence on %s; check its product access and test again", s.Site)
	}
	return d, nil
}

// productDenied is a product's tables unavailable for why.
func productDenied(objects []saasTable, why string) []Unavailable {
	var out []Unavailable
	for _, o := range objects {
		out = append(out, Unavailable{Name: o.name, Reason: why})
	}
	return out
}

// Sync and SyncDocuments read one table through SyncPass. The syncer
// reads a PassKind's tables in one pass and calls neither.
func (k *atlassianKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

func (k *atlassianKind) SyncDocuments(ctx context.Context, src Source, table Table, rows RowWriter, docs DocumentWriter) (Table, error) {
	_, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: rows}, docs)
	return table, err
}

// SyncPass reads every table asked for: projects, users and spaces from
// their lists; issues, their comments and links from one search of each
// project's issues; and pages from one list of them, offering the Pages
// documents of the newest the stream keeps.
func (k *atlassianKind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, docs DocumentWriter) ([]Table, error) {
	s, err := k.settings(src)
	if err != nil {
		return tables, err
	}
	c, err := k.client(s, src.Secret)
	if err != nil {
		return tables, err
	}
	if err := c.provesJira(ctx, s); err != nil {
		return tables, err
	}
	for _, t := range tables {
		switch {
		case s.Jira != nil && slices.ContainsFunc(jiraObjects, func(o saasTable) bool { return o.name == t.Name }):
		case s.Confluence != nil && slices.ContainsFunc(confluenceObjects, func(o saasTable) bool { return o.name == t.Name }):
		default:
			return tables, invalid("this Atlassian connector has no table %q", t.Name)
		}
	}
	if s.Jira != nil {
		if err := c.syncJira(ctx, *s.Jira, rows); err != nil {
			return tables, err
		}
	}
	if s.Confluence != nil {
		if err := c.syncConfluence(ctx, *s.Confluence, rows, docs); err != nil {
			return tables, err
		}
	}
	return tables, nil
}

// atlassianClient is one read's requests to one site, paced together.
type atlassianClient struct {
	k *atlassianKind
	// base is where requests go; site is the site's URL as people open it,
	// which rows and documents link.
	base, site string
	auth       string
	pace       *rate.Limiter
}

func (k *atlassianKind) client(s AtlassianSettings, secret string) (*atlassianClient, error) {
	name, err := atlassianSite(s.Site)
	if err != nil {
		return nil, err
	}
	credential := base64.StdEncoding.EncodeToString([]byte(s.Email + ":" + strings.TrimSpace(secret)))
	return &atlassianClient{k: k, base: strings.ReplaceAll(k.sites, atlassianSiteTemplate, name), site: s.Site,
		auth: "Basic " + credential, pace: rate.NewLimiter(rate.Every(atlassianInterval), 1)}, nil
}

// do sends one request: a GET of path with query, or with body a POST of
// it as JSON. fetch retries 429 and 5xx, waiting Retry-After. Once
// Atlassian says the account is near its limit, the rest of the read slows
// down. A 401 is a rejected email and token, refused here; few paths
// answer one (myself).
func (c *atlassianClient) do(ctx context.Context, method, path string, query url.Values, body any) (int, []byte, error) {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return 0, nil, err
		}
	}
	status, header, out, err := fetchWithHeader(ctx, c.k.http, func() (*http.Request, error) {
		if err := c.pace.Wait(ctx); err != nil {
			return nil, err
		}
		req, err := http.NewRequest(method, target, bytes.NewReader(payload))
		if err == nil {
			req.Header = http.Header{"Authorization": {c.auth}, "Accept": {"application/json"}}
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
				readOnly(req) // every POST here is a search
			}
		}
		return req, err
	})
	if err != nil {
		return 0, nil, refused(err, "could not reach %s; try again", c.site)
	}
	if strings.EqualFold(header.Get("X-RateLimit-NearLimit"), "true") {
		c.pace.SetLimit(rate.Every(atlassianNearInterval))
	}
	if status == http.StatusUnauthorized {
		return 0, nil, rejectedCredential("Atlassian", nil,
			"Atlassian rejected this email and API token for %s; check both and enter the token again", c.site)
	}
	return status, out, nil
}

// myself proves the email and token before a read lists anything: Jira's
// /rest/api/3/myself answers a rejected pair 401, which do refuses, while
// every other path answers it as it answers anyone signed out (Jira's
// projects and issues as none, its users 403, Confluence 404), which a
// read would take for an account that sees nothing. A 403 or 404 is an
// account without Jira on the site, which proves nothing more; jira says
// whether the account reads Jira.
func (c *atlassianClient) myself(ctx context.Context) (jira bool, err error) {
	status, raw, err := c.do(ctx, http.MethodGet, "/rest/api/3/myself", nil, nil)
	switch {
	case err != nil:
		return false, err
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return false, nil
	case status != http.StatusOK:
		return false, atlassianRefusal(status, raw, "/rest/api/3/myself")
	}
	return true, nil
}

// provesJira proves the email and token (myself), and, for a connector
// that reads Jira, that the account still has Jira on the site: without
// it, Jira lists no projects to anyone, which a read would publish as
// empty tables.
func (c *atlassianClient) provesJira(ctx context.Context, s AtlassianSettings) error {
	jira, err := c.myself(ctx)
	if err == nil && s.Jira != nil && !jira {
		return refused(nil, "this account has no access to Jira on %s any more; give it Jira back, or edit the connection to read Confluence alone", c.site)
	}
	return err
}

// atlassianRefusal words a failed request with Atlassian's own message:
// Jira's errorMessages and errors, or Confluence v2's errors' titles.
func atlassianRefusal(status int, body []byte, path string) error {
	var e struct {
		ErrorMessages []string        `json:"errorMessages"`
		Errors        json.RawMessage `json:"errors"`
		Message       string          `json:"message"`
	}
	_ = json.Unmarshal(body, &e)
	why := append([]string(nil), e.ErrorMessages...)
	var jira map[string]string
	var confluence []struct {
		Title  string `json:"title"`
		Detail string `json:"detail"`
	}
	switch {
	case json.Unmarshal(e.Errors, &jira) == nil:
		for _, field := range slices.Sorted(maps.Keys(jira)) {
			why = append(why, field+": "+jira[field])
		}
	case json.Unmarshal(e.Errors, &confluence) == nil:
		for _, ce := range confluence {
			why = append(why, cmp.Or(ce.Detail, ce.Title))
		}
	}
	if e.Message != "" {
		why = append(why, e.Message)
	}
	if text := strings.TrimSpace(strings.Join(why, "; ")); text != "" {
		return refused(nil, "Atlassian returned HTTP %d for %s: %s", status, path, text)
	}
	return refused(nil, "Atlassian returned HTTP %d for %s; try again", status, path)
}

// get reads one answer of path into out.
func (c *atlassianClient) get(ctx context.Context, path string, query url.Values, out any) error {
	status, raw, err := c.do(ctx, http.MethodGet, path, query, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return atlassianRefusal(status, raw, path)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode atlassian %s: %w", path, err)
	}
	return nil
}

// atlassianTime is an Atlassian time as RFC 3339 in UTC: Jira's
// 2006-01-02T15:04:05.000-0700, or Confluence's RFC 3339. Anything else is
// kept as it came, and nothing is nil.
func atlassianTime(v any) any {
	s, ok := v.(string)
	if !ok || s == "" {
		return nil
	}
	if t, ok := parseAtlassianTime(s); ok {
		return t.Format(time.RFC3339Nano)
	}
	return s
}

func parseAtlassianTime(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02T15:04:05.000-0700", time.RFC3339Nano} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
