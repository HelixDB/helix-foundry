package connector

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	textunicode "golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
	"golang.org/x/time/rate"

	"github.com/helixdb/helix-foundry/backend/config"
)

// The microsoft365 kind reads a Microsoft 365 tenant through Microsoft
// Graph v1.0 (the version is the Endpoints.MicrosoftGraph root) as the
// customer's own Entra app registration: an app-only token from the
// client-credentials grant, under the application permissions its admin
// granted with admin consent. It reads the SharePoint sites the app may
// read (all of them, or the ones the settings name), their document
// libraries and lists, every user's OneDrive when the settings ask, the
// directory's users and groups, and, with Teams on, the teams the
// customer's Teams package was added to (microsoft365_teams.go).
var (
	_ PassKind     = (*m365Kind)(nil)
	_ ChangeReader = (*m365Kind)(nil)
	_ Targeted     = (*m365Kind)(nil)
	_ Audienced    = (*m365Kind)(nil)
)

// The application permissions each part of the tenant needs, as the Entra
// admin center names them.
const (
	m365SitesPermission  = "Sites.Read.All"
	m365FilesPermission  = "Files.Read.All"
	m365UsersPermission  = "User.Read.All"
	m365GroupsPermission = "GroupMember.Read.All"
)

const (
	// m365Scope asks for every application permission the app was granted.
	m365Scope = "https://graph.microsoft.com/.default"
	// m365MaxPages bounds one listing; past it the read fails rather than
	// publish a part.
	m365MaxPages = 100_000
	// m365MaxSites is the most SharePoint sites one connection reads without
	// naming them: every sync lists each one's lists.
	m365MaxSites = 2_000
	// m365MaxNamedSites is the most sites the settings may name.
	m365MaxNamedSites = 100
	// m365MaxLists is the most SharePoint lists one connection reads as
	// tables; the rest are unavailable, saying so.
	m365MaxLists = 200
	// m365BatchSize is the most requests one JSON batch of Graph's holds.
	m365BatchSize = 20
	// m365DownloadTimeout bounds one file's download, a converted PDF's
	// included, which Graph makes as it is asked.
	m365DownloadTimeout = 2 * time.Minute
	// m365DownloadFailures is how many documents in a row Graph may fail to
	// give, each skipped, before the read fails: that many is Graph failing.
	m365DownloadFailures = 3
	// m365ConvertMaxBytes is the largest Office file asked for as a PDF.
	m365ConvertMaxBytes = 50 << 20
	// m365TextMaxBytes is the largest text file downloaded; the syncer keeps
	// a document's first foundry.documents.max_bytes.
	m365TextMaxBytes = 10 << 20
	// m365PDFMaxBytes is the largest PDF kept, as downloaded or converted:
	// the most foundry.documents.max_pdf_bytes may be.
	m365PDFMaxBytes = config.MaxDocumentBytes
)

// m365Interval spaces one read's requests: 20 a second stays well under
// Graph's and SharePoint's per-app limits for a tenant, which the customer's
// other apps share. Tests set it to 0.
var m365Interval = 50 * time.Millisecond

var m365DocsSkipped = promauto.NewCounter(prometheus.CounterOpts{
	Name: "foundry_connector_microsoft365_documents_skipped_total",
	Help: "Microsoft 365 files a sync left as their sets hold them because Graph failed to give them; the next sync tries again.",
})

var m365DrivesSkipped = promauto.NewCounter(prometheus.CounterOpts{
	Name: "foundry_connector_microsoft365_drives_skipped_total",
	Help: "Microsoft 365 sites, OneDrives and document libraries a read left out because Graph refused (403) or locked (423) them.",
})

var (
	// m365SiteIDRE is a site's Graph id: its host, site collection id and web id.
	m365SiteIDRE = regexp.MustCompile(`^[a-z0-9.-]+\.sharepoint\.com,[0-9a-f-]{36},[0-9a-f-]{36}$`)
)

var m365Objects = []saasTable{
	{"sites", "site_id"},
	{"drives", "drive_id"},
	{"files", "file_id"},
	{"users", "user_id"},
	{"groups", "group_id"},
	// Keyed by (group_id, member_id) in Discover.
	{"group_members", "group_id"},
}

var m365ForeignKeys = map[string][]ForeignKey{
	"drives":        {foreignKey("site_id", "sites", "site_id")},
	"files":         {foreignKey("drive_id", "drives", "drive_id"), foreignKey("site_id", "sites", "site_id")},
	"group_members": {foreignKey("group_id", "groups", "group_id")},
}

// m365CompositeKeys are the keys of the tables keyed by two columns.
var m365CompositeKeys = map[string][]string{
	"group_members":   {"group_id", "member_id"},
	"team_members":    {"team_id", "user_id"},
	"channel_members": {"channel_id", "user_id"},
}

// The document streams: each site's document libraries' files, and each
// user's OneDrive's when the settings ask, in two formats each. A file's
// document's external id is its file_id.
var (
	m365FilesStream = Stream{Name: "files", Table: "files", Title: "Files", Format: PDF,
		Description: "Each PDF and Office document (Word, PowerPoint, Excel, RTF and OpenDocument) in the SharePoint sites' document " +
			"libraries, as a PDF: a PDF as it is stored, of at most 3 MiB, and an Office file of at most 50 MiB as Microsoft 365 " +
			"converts it. Its text is read once, page by page, as an uploaded PDF's is."}
	m365FileTextsStream = Stream{Name: "files_text", Table: "files", Title: "Text files", Format: Markdown,
		Description: "Each Markdown (.md) and plain text (.txt) file in the SharePoint sites' document libraries: its name, path, " +
			"last modified time and editor, then its text."}
	m365OneDriveStream = Stream{Name: "onedrive", Table: "files", Title: "OneDrive", Format: PDF,
		Description: "Each PDF and Office document in the users' OneDrives, as a PDF: a PDF as it is stored, of at most 3 MiB, and an " +
			"Office file of at most 50 MiB as Microsoft 365 converts it. Its text is read once, page by page, as an uploaded PDF's is."}
	m365OneDriveTextsStream = Stream{Name: "onedrive_text", Table: "files", Title: "OneDrive text files", Format: Markdown,
		Description: "Each Markdown (.md) and plain text (.txt) file in the users' OneDrives: its name, path, last modified time and " +
			"editor, then its text."}
)

// m365Converted are the extensions of the Office files Graph converts to PDF.
var m365Converted = []string{".doc", ".docx", ".ppt", ".pptx", ".xls", ".xlsx", ".rtf", ".odt", ".odp", ".ods"}

var (
	// errM365Denied is a 403: the app lacks a permission, or one site's.
	errM365Denied = errors.New("microsoft365: denied")
	// errM365Gone is a 404: the object is gone, or never was.
	errM365Gone = errors.New("microsoft365: not found")
	// errM365Locked is a 423: an admin locked the site or OneDrive.
	errM365Locked = errors.New("microsoft365: locked")
	// errM365Unreachable is a request Graph gave no answer to, or a server
	// error after the retries.
	errM365Unreachable = errors.New("microsoft365: no answer")
	// errM365DeltaGone is a delta link Graph no longer takes (410 Gone,
	// resyncRequired).
	errM365DeltaGone = errors.New("microsoft365: the delta link is no longer valid")
)

type m365Kind struct {
	// graph is Graph's root with its version (https://graph.microsoft.com/v1.0);
	// login is Entra's (https://login.microsoftonline.com).
	graph, login string
	http         *http.Client
	// files fetches the pre-authenticated links Graph redirects a file's
	// content to, on SharePoint's hosts, through the guard.
	files *http.Client
}

func (k *m365Kind) Name() string        { return "microsoft365" }
func (k *m365Kind) DisplayName() string { return "Microsoft 365" }

// Microsoft365Settings are a Microsoft 365 connector's settings: the
// customer's Entra app registration (its tenant and client IDs; the client
// secret is the credential), the sites it reads (site URLs or Graph site
// ids; none reads every site the app may), whether it reads every user's
// OneDrive, and whether it reads Microsoft Teams. Teams is left out when
// off, so a connection stored before it keeps its settings byte for byte.
type Microsoft365Settings struct {
	TenantID string   `json:"tenant_id"`
	ClientID string   `json:"client_id"`
	Sites    []string `json:"sites"`
	OneDrive bool     `json:"one_drive"`
	Teams    bool     `json:"teams,omitempty"`
}

// Prepare checks the IDs, the client secret's shape and each site, without
// touching the network. Sites are stored as https://<host><path>, lower
// case, or as a Graph site id, each once.
func (k *m365Kind) Prepare(src Source) (json.RawMessage, error) {
	if err := entraSecretShape(src.Secret); err != nil {
		return nil, err
	}
	var s Microsoft365Settings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes only its tenant ID, client ID, client secret, sites, and whether it reads OneDrive and Teams")
	}
	s.TenantID, s.ClientID = strings.ToLower(strings.TrimSpace(s.TenantID)), strings.ToLower(strings.TrimSpace(s.ClientID))
	if !entraTenantRE.MatchString(s.TenantID) {
		return nil, invalid("enter the directory (tenant) ID from the app registration's Overview")
	}
	if !entraGUIDRE.MatchString(s.ClientID) {
		return nil, invalid("enter the application (client) ID from the app registration's Overview")
	}
	sites := []string{}
	for _, raw := range s.Sites {
		site, err := m365SiteSetting(raw)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(sites, site) {
			sites = append(sites, site)
		}
	}
	if len(sites) > m365MaxNamedSites {
		return nil, invalid("name at most %d sites, or none to read every site the app may", m365MaxNamedSites)
	}
	s.Sites = sites
	return json.Marshal(s)
}

// m365SiteSetting is a site as the settings store it: a site URL's https://, lower
// case host and path, without a trailing slash, or a Graph site id.
func m365SiteSetting(raw string) (string, error) {
	site := strings.ToLower(strings.TrimSpace(raw))
	if m365SiteIDRE.MatchString(site) {
		return site, nil
	}
	u, err := url.Parse(site)
	switch {
	case err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Port() != "" ||
		!strings.HasSuffix(u.Host, ".sharepoint.com") || strings.Contains(u.Path, ":"):
		return "", invalid("enter each site as its address, such as https://contoso.sharepoint.com/sites/sales, or its Graph site id (%q is neither)", raw)
	case strings.HasSuffix(u.Host, "-my.sharepoint.com"):
		return "", invalid("%q is a OneDrive; read OneDrive instead of naming it as a site", raw)
	}
	return "https://" + u.Host + strings.TrimRight(u.EscapedPath(), "/"), nil
}

// m365SitePath is the Graph path of a site the settings name.
func m365SitePath(site string) string {
	if m365SiteIDRE.MatchString(site) {
		return "/sites/" + site
	}
	u, _ := url.Parse(site) // Prepare stored it
	if u.Path == "" {
		return "/sites/" + u.Host
	}
	return "/sites/" + u.Host + ":" + u.EscapedPath()
}

// Target is the tenant and app the client secret is sent for: an edit to
// either needs the secret again.
func (k *m365Kind) Target(settings json.RawMessage) (string, error) {
	var s Microsoft365Settings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", invalid("Microsoft 365 settings are malformed")
	}
	return s.TenantID + "/" + s.ClientID, nil
}

// Hint is the client secret's first three characters, as the Entra admin
// center shows a secret's value.
func (k *m365Kind) Hint(secret string) string { return entraSecretHint(secret) }

// Streams are the sites' files, the OneDrives' when the settings read them,
// and Teams' conversations when they read Teams.
func (k *m365Kind) Streams(src Source) []Stream {
	streams := []Stream{m365FilesStream, m365FileTextsStream}
	var s Microsoft365Settings
	if json.Unmarshal(src.Settings, &s) != nil {
		return streams
	}
	if s.OneDrive {
		streams = append(streams, m365OneDriveStream, m365OneDriveTextsStream)
	}
	if s.Teams {
		streams = append(streams, m365TeamsStream)
	}
	return streams
}

// m365Client is one read's requests as the app, paced together, under one
// sign-in (entraApp).
type m365Client struct {
	k        *m365Kind
	settings Microsoft365Settings
	app      *entraApp
	pace     *rate.Limiter
}

func (k *m365Kind) client(src Source) (*m365Client, error) {
	var s Microsoft365Settings
	if err := json.Unmarshal(src.Settings, &s); err != nil || s.TenantID == "" || s.ClientID == "" {
		return nil, invalid("Microsoft 365 settings are malformed")
	}
	return &m365Client{k: k, settings: s, pace: rate.NewLimiter(rate.Every(m365Interval), 1),
		app: newEntraApp("Microsoft 365", k.login, k.http, s.TenantID, s.ClientID, src.Secret, m365Scope)}, nil
}

// tokenFor is the app's access token (entraApp.tokenFor).
func (c *m365Client) tokenFor(ctx context.Context, rejected string) (string, error) {
	return c.app.tokenFor(ctx, rejected)
}

// do sends one request to Graph, paced, with the token each attempt holds:
// target is a path under the Graph root and its query, or a link Graph gave
// (a nextLink or deltaLink), which must be under the root, so the token is
// never sent elsewhere. It retries a 429 or a 5xx after Retry-After, a
// dropped connection, and a 401 once, at once, under a new token. A rate
// limit that outlasts the retries is refused with when to try again; no
// answer is errM365Unreachable.
func (c *m365Client) do(ctx context.Context, method, target string, payload []byte) (int, http.Header, []byte, error) {
	return c.send(ctx, method, target, payload, nil)
}

// send is do with extra headers on every attempt, such as Teams' Prefer.
func (c *m365Client) send(ctx context.Context, method, target string, payload []byte, extra http.Header) (int, http.Header, []byte, error) {
	switch {
	case strings.HasPrefix(target, "/"):
		target = c.k.graph + target
	case !strings.HasPrefix(target, c.k.graph+"/"):
		return 0, nil, nil, fmt.Errorf("microsoft365: Graph gave a link outside its root: %q", target)
	}
	return entraCall{
		http: c.k.http, app: c.app, pace: c.pace, extra: extra,
		unreachable: func(err error) error {
			return refused(fmt.Errorf("%w: %w", errM365Unreachable, err), "could not reach Microsoft Graph; try again")
		},
		throttled: func(header http.Header) error { return m365Throttled(header.Get("Retry-After")) },
	}.send(ctx, method, target, payload)
}

// m365Throttled is a rate limit that outlasted the retries, refused with
// when to try again, so the sync retries rather than failing for good, and
// once it lifts (rateLimitOf).
func m365Throttled(retryAfter string) error {
	when := "in a few minutes"
	if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
		when = "after " + time.Now().Add(time.Duration(seconds)*time.Second).UTC().Format("15:04 UTC")
	}
	return refused(rateLimitOf(http.Header{"Retry-After": {retryAfter}}), "Microsoft Graph is throttling this app; try again %s", when)
}

// status says what an answer other than a success means for what, an
// object the app reads under the permission need: a 403 is errM365Denied,
// worded as the permission to grant; a 404 errM365Gone; a 423
// errM365Locked; a 410 errM365DeltaGone.
func (c *m365Client) status(status int, body []byte, what, need string) error {
	if status < 300 {
		return nil
	}
	var answer struct {
		Error struct{ Code, Message string }
	}
	_ = json.Unmarshal(body, &answer) // an answer without one is judged by its status
	switch {
	case status == http.StatusUnauthorized && strings.Contains(answer.Error.Message, "roles claim"):
		// Entra issues a token without roles to an app whose permissions
		// were added but never consented to, and Graph refuses it: "Either
		// scp or roles claim need to be present in the token."
		return refused(nil, "the app has no Microsoft Graph application permission with admin consent; in Microsoft Entra, open the app's "+
			"API permissions, click Grant admin consent for your organization, then test again")
	case status == http.StatusUnauthorized:
		return refused(nil, "Microsoft Graph refused the app's access token for %s; try again", what)
	case status == http.StatusForbidden:
		return refused(errM365Denied, "the app may not read %s; grant it the %s application permission with admin consent, then test again", what, need)
	case status == http.StatusNotFound:
		return refused(errM365Gone, "Microsoft Graph has no %s", what)
	case status == http.StatusLocked:
		return refused(errM365Locked, "an admin locked %s in Microsoft 365, so it can't be read", what)
	case status == http.StatusGone:
		return refused(errM365DeltaGone, "Microsoft Graph no longer holds the changes of %s; try again", what)
	case status >= 500:
		return refused(errM365Unreachable, "could not reach Microsoft Graph; try again")
	}
	return refused(nil, "Microsoft Graph returned HTTP %d for %s: %s", status, what, cmp.Or(answer.Error.Message, answer.Error.Code, "no reason"))
}

// get is one GET of target, decoded into out, under need.
func (c *m365Client) get(ctx context.Context, target, what, need string, out any) error {
	status, _, body, err := c.do(ctx, http.MethodGet, target, nil)
	if err == nil {
		err = c.status(status, body, what, need)
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("microsoft365 %s: the answer is not JSON: %w", what, err)
	}
	return nil
}

// pages lists a Graph collection from target, following @odata.nextLink,
// and passes each item of value to each, in order. It returns the last
// page's @odata.deltaLink, which a delta query gives, and "" for a list
// without one. Only the first page refused or gone says the list can't be
// read (errM365Denied, errM365Gone); a later one, a page without a value
// list, a null item, or a nextLink that is the page asked for, fails the
// read: ending early would publish a partial table.
func (c *m365Client) pages(ctx context.Context, target, what, need string, each func(item json.RawMessage) error) (string, error) {
	return c.pagesWith(ctx, target, what, need, nil, each)
}

// pagesWith is pages with extra headers on every page's request.
func (c *m365Client) pagesWith(ctx context.Context, target, what, need string, extra http.Header, each func(item json.RawMessage) error) (string, error) {
	for page := 0; ; page++ {
		if page == m365MaxPages {
			return "", fmt.Errorf("microsoft365 %s: more than %d pages", what, m365MaxPages)
		}
		status, _, body, err := c.send(ctx, http.MethodGet, target, nil, extra)
		if err != nil {
			return "", err
		}
		if err := c.status(status, body, what, need); err != nil {
			if page > 0 && (m365Unreadable(err) || errors.Is(err, errM365Gone)) {
				return "", refused(nil, "Microsoft Graph stopped listing %s part way through; try again", what)
			}
			return "", err
		}
		var p struct {
			Value []json.RawMessage `json:"value"`
			Next  string            `json:"@odata.nextLink"`
			Delta string            `json:"@odata.deltaLink"`
		}
		if err := json.Unmarshal(body, &p); err != nil || p.Value == nil {
			return "", fmt.Errorf("microsoft365 %s: the answer is not a page of items", what)
		}
		for _, item := range p.Value {
			if string(item) == "null" {
				return "", fmt.Errorf("microsoft365 %s: a page lists a null item", what)
			}
			if err := each(item); err != nil {
				return "", err
			}
		}
		switch {
		case p.Next == "":
			return p.Delta, nil
		case p.Next == target || p.Next == c.k.graph+target:
			return "", fmt.Errorf("microsoft365 %s: a page links to itself", what)
		}
		target = p.Next
	}
}

// m365Answer is one answer of a JSON batch.
type m365Answer struct {
	ID      string            `json:"id"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

// batch GETs each of targets, paths under the Graph root, m365BatchSize at a
// time in Graph's JSON batches, and passes each answer to each with its
// target's index, in no set order. An answer throttled or failed by the
// server is asked again in the next batch after Retry-After, up to the
// retries; one throttled past them is refused as do refuses one.
func (c *m365Client) batch(ctx context.Context, targets []string, each func(i, status int, body json.RawMessage) error) error {
	for start := 0; start < len(targets); start += m365BatchSize {
		pending := make([]int, 0, m365BatchSize)
		for i := start; i < min(start+m365BatchSize, len(targets)); i++ {
			pending = append(pending, i)
		}
		for attempt := 0; len(pending) > 0; attempt++ {
			type request struct {
				ID     string `json:"id"`
				Method string `json:"method"`
				URL    string `json:"url"`
			}
			requests := make([]request, len(pending))
			for j, i := range pending {
				requests[j] = request{ID: strconv.Itoa(i), Method: http.MethodGet, URL: targets[i]}
			}
			payload, _ := json.Marshal(map[string]any{"requests": requests}) // strings always encode
			status, _, body, err := c.do(ctx, http.MethodPost, "/$batch", payload)
			if err == nil {
				err = c.status(status, body, "a batch of requests", m365SitesPermission)
			}
			if err != nil {
				return err
			}
			var answers struct{ Responses []m365Answer }
			if err := json.Unmarshal(body, &answers); err != nil {
				return fmt.Errorf("microsoft365 $batch: the answer is not a batch: %w", err)
			}
			answered := map[int]bool{}
			var again []int
			retryAfter := ""
			for _, a := range answers.Responses {
				i, err := strconv.Atoi(a.ID)
				if err != nil || !slices.Contains(pending, i) || answered[i] {
					return fmt.Errorf("microsoft365 $batch: an answer names no request asked (%q)", a.ID)
				}
				answered[i] = true
				switch {
				case (a.Status == http.StatusTooManyRequests || a.Status >= 500) && attempt < maxRetries &&
					!longWait(ctx, cmp.Or(a.Headers["Retry-After"], a.Headers["retry-after"])):
					again = append(again, i)
					retryAfter = cmp.Or(a.Headers["Retry-After"], a.Headers["retry-after"], retryAfter)
					continue
				case a.Status == http.StatusTooManyRequests:
					return m365Throttled(cmp.Or(a.Headers["Retry-After"], a.Headers["retry-after"]))
				}
				if err := each(i, a.Status, a.Body); err != nil {
					return err
				}
			}
			if len(answered) != len(pending) {
				return fmt.Errorf("microsoft365 $batch: %d of %d requests have no answer", len(pending)-len(answered), len(pending))
			}
			if pending = again; len(pending) > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(retryBackoff(attempt, retryAfter)):
				}
			}
		}
	}
	return nil
}

// m365Identity is one side of a Graph identitySet.
type m365Identity struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"displayName"`
	LoginName   string `json:"loginName"`
}

// m365IdentitySet is who did something, or whom something is granted to.
type m365IdentitySet struct {
	User      *m365Identity `json:"user"`
	Group     *m365Identity `json:"group"`
	SiteUser  *m365Identity `json:"siteUser"`
	SiteGroup *m365Identity `json:"siteGroup"`
}

// email is the identity set's user's email, lower case; nil for none.
func (s m365IdentitySet) email() any {
	if s.User == nil {
		return nil
	}
	return googleEmail(s.User.Email)
}

func (s m365IdentitySet) name() any {
	if s.User == nil || s.User.DisplayName == "" {
		return nil
	}
	return s.User.DisplayName
}

type m365Site struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	DisplayName    string `json:"displayName"`
	WebURL         string `json:"webUrl"`
	Description    string `json:"description"`
	Created        string `json:"createdDateTime"`
	Modified       string `json:"lastModifiedDateTime"`
	IsPersonalSite bool   `json:"isPersonalSite"`
}

func (s m365Site) row() map[string]any {
	return map[string]any{"site_id": s.ID, "name": nilIfEmpty(s.Name), "display_name": nilIfEmpty(s.DisplayName),
		"web_url": nilIfEmpty(s.WebURL), "description": nilIfEmpty(s.Description),
		"created_at": googleTime(s.Created), "modified_at": googleTime(s.Modified)}
}

const m365SiteFields = "id,name,displayName,webUrl,description,createdDateTime,lastModifiedDateTime,isPersonalSite"

// m365Drive is a document library or a OneDrive. Site is its site's id, ""
// for a OneDrive.
type m365Drive struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	DriveType string `json:"driveType"`
	WebURL    string `json:"webUrl"`
	Created   string `json:"createdDateTime"`
	Modified  string `json:"lastModifiedDateTime"`
	Owner     struct {
		User  *m365Identity `json:"user"`
		Group *m365Identity `json:"group"`
	} `json:"owner"`
	Site string `json:"-"`
}

func (d m365Drive) row() map[string]any {
	row := map[string]any{"drive_id": d.ID, "site_id": nilIfEmpty(d.Site), "name": nilIfEmpty(d.Name), "drive_type": nilIfEmpty(d.DriveType),
		"web_url": nilIfEmpty(d.WebURL), "created_at": googleTime(d.Created), "modified_at": googleTime(d.Modified),
		"owner_user_id": nil, "owner_email": nil, "owner_group_id": nil}
	if u := d.Owner.User; u != nil {
		row["owner_user_id"], row["owner_email"] = nilIfEmpty(u.ID), googleEmail(u.Email)
	}
	if g := d.Owner.Group; g != nil {
		row["owner_group_id"] = nilIfEmpty(g.ID)
	}
	return row
}

// oneDrive reports a drive that is a user's OneDrive.
func (d m365Drive) oneDrive() bool { return d.Site == "" }

const m365DriveFields = "id,name,driveType,webUrl,createdDateTime,lastModifiedDateTime,owner"

// m365Item is a drive item as a delta query or a GET gives it.
type m365Item struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Size       *int64          `json:"size"`
	ETag       string          `json:"eTag"`
	WebURL     string          `json:"webUrl"`
	Created    string          `json:"createdDateTime"`
	Modified   string          `json:"lastModifiedDateTime"`
	CreatedBy  m365IdentitySet `json:"createdBy"`
	ModifiedBy m365IdentitySet `json:"lastModifiedBy"`
	Parent     struct {
		ID   string `json:"id"`
		Path string `json:"path"`
	} `json:"parentReference"`
	File *struct {
		MimeType string `json:"mimeType"`
	} `json:"file"`
	Folder  json.RawMessage `json:"folder"`
	Root    json.RawMessage `json:"root"`
	Deleted json.RawMessage `json:"deleted"`
}

// m365FileID is a drive item's file_id: its drive's id and its own, since
// Graph promises an item's id unique only within its drive. Neither holds a
// colon.
func m365FileID(drive, item string) string { return drive + ":" + item }

// m365File is a drive item's files row, at path (nil when unknown), and,
// for a file that is a document of one of the drive's streams, its
// document's parts; nil for any other.
func m365File(drive m365Drive, it m365Item, path any) (map[string]any, *m365Doc) {
	var parent any
	if it.Parent.ID != "" {
		parent = m365FileID(drive.ID, it.Parent.ID)
	}
	var size, mimeType any
	if it.Size != nil {
		size = *it.Size
	}
	if it.File != nil {
		mimeType = nilIfEmpty(it.File.MimeType)
	}
	row := map[string]any{
		"file_id": m365FileID(drive.ID, it.ID), "drive_id": drive.ID, "item_id": it.ID, "site_id": nilIfEmpty(drive.Site),
		"parent_id": parent, "path": path, "name": nilIfEmpty(it.Name), "is_folder": it.Folder != nil, "size": size,
		"mime_type": mimeType, "web_url": nilIfEmpty(it.WebURL),
		"created_at": googleTime(it.Created), "created_by_email": it.CreatedBy.email(), "created_by_name": it.CreatedBy.name(),
		"modified_at": googleTime(it.Modified), "modified_by_email": it.ModifiedBy.email(), "modified_by_name": it.ModifiedBy.name(),
	}
	return row, m365DocOf(drive, it, path)
}

// m365Doc is a file that is a document of a stream: a PDF, or an Office
// file fetched as a PDF (convert), in the PDF stream; Markdown or text in the
// text stream. A withheld one is over its format's cap, or listed without a
// size: it can't be a document, and has no time.
type m365Doc struct {
	stream, id, drive, item  string
	name, path, link, editor string
	version                  string
	modified                 time.Time
	convert, withheld        bool
}

// m365DocOf is a drive item's document's parts; nil for an item no stream
// takes: a folder, or a file of another type.
func m365DocOf(drive m365Drive, it m365Item, filePath any) *m365Doc {
	if it.File == nil {
		return nil
	}
	ext := strings.ToLower(path.Ext(it.Name))
	pdf, text := m365FilesStream.Name, m365FileTextsStream.Name
	if drive.oneDrive() {
		pdf, text = m365OneDriveStream.Name, m365OneDriveTextsStream.Name
	}
	var size int64
	if it.Size != nil {
		size = *it.Size
	}
	doc := &m365Doc{id: m365FileID(drive.ID, it.ID), drive: drive.ID, item: it.ID, name: strings.Join(strings.Fields(it.Name), " "), link: it.WebURL}
	doc.path, _ = filePath.(string)
	doc.editor, _ = it.ModifiedBy.email().(string)
	switch {
	case ext == ".pdf":
		doc.stream, doc.withheld = pdf, size < 1 || size > m365PDFMaxBytes
	case slices.Contains(m365Converted, ext):
		doc.stream, doc.convert, doc.withheld = pdf, true, size < 1 || size > m365ConvertMaxBytes
	case ext == ".md" || ext == ".markdown" || ext == ".txt":
		doc.stream, doc.withheld = text, size < 1 || size > m365TextMaxBytes
	default:
		return nil
	}
	// The version is a render revision, the item's eTag (which changes with
	// its bytes and its name) and modified time, then a digest of what a text document shows
	// besides its bytes, which may change without the eTag: a folder above
	// it renamed, or its editor's email.
	shown := sha256.Sum256([]byte(doc.name + "\x00" + doc.path + "\x00" + doc.editor + "\x00" + doc.link))
	printable := func(s string, n int) string {
		s = strings.Map(func(r rune) rune {
			if r <= ' ' || r > '~' {
				return -1
			}
			return r
		}, s)
		return s[:min(len(s), n)]
	}
	revision := "1"
	if doc.stream == text {
		revision = "2" // 1 read UTF-16 as bytes
	}
	doc.version = revision + "|" + printable(it.ETag, 70) + "|" + printable(it.Modified, 30) + "|" + hex.EncodeToString(shown[:8])
	if doc.withheld {
		return doc
	}
	modified, err := time.Parse(time.RFC3339, it.Modified)
	if err != nil {
		doc.withheld = true // no time to order it by
		return doc
	}
	doc.modified = modified
	return doc
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// m365Listing is what a read finds of the tenant's SharePoint: the sites it
// reads, sorted by id, and the lists it reads as tables, in table order.
// sitesWhy says why the sites are unreadable ("" when they are).
type m365Listing struct {
	sites    []m365Site
	sitesWhy string
	lists    []m365List
	// overLists are the tables of the lists past m365MaxLists.
	overLists []string
}

// m365List is a SharePoint list read as a table: its site, its id and the
// columns its items' fields fill, by their names in Graph.
type m365List struct {
	site, id string
	table    Table
	fields   []string // the Graph name of each list column, in the table's order after m365ListColumns
}

// m365ListField is a list column and what its table calls it.
type m365ListField struct{ name, field, typ string }

// m365ListColumns are the columns every list's table has before its own.
var m365ListColumns = []Column{
	{Name: "item_id", Type: "string"}, {Name: "site_id", Type: "string"}, {Name: "list_id", Type: "string"},
	{Name: "web_url", Type: "string", Nullable: true}, {Name: "created_at", Type: "string", Nullable: true},
	{Name: "created_by_email", Type: "string", Nullable: true}, {Name: "modified_at", Type: "string", Nullable: true},
	{Name: "modified_by_email", Type: "string", Nullable: true},
}

// m365SkippedFields are list columns the fixed columns hold, or SharePoint
// computes for its own pages.
var m365SkippedFields = []string{"ID", "Created", "Modified", "Author", "Editor", "ContentType", "Attachments", "Edit",
	"LinkTitle", "LinkTitleNoMenu", "DocIcon", "ItemChildCount", "FolderChildCount", "AppAuthor", "AppEditor", "ComplianceAssetId",
	"_AssetCaption", "_CheckinComment", "_ColorHex", "_ColorTag", "_CommentCount", "_CommentFlags", "_ComplianceFlags", "_ComplianceTag",
	"_ComplianceTagUserId", "_ComplianceTagWrittenTime", "_CopySource", "_Dirty", "_EditMenuTableEnd", "_EditMenuTableStart", "_EditMenuTableStart2",
	"_Emoji", "_ExtendedDescription", "_HasCopyDestinations", "_HasEncryptedContent", "_IpLabelAssignmentMethod", "_IpLabelHash", "_IpLabelId",
	"_IpLabelPromotionCtagVersion", "_IsCurrentVersion", "_IsRecord", "_Level", "_LikeCount", "_ListSchemaVersion", "_ModerationComments",
	"_ModerationStatus", "_Parsable", "_RansomwareAnomalyMetaInfo", "_SharedFileIndex", "_ShortcutSiteId", "_ShortcutUniqueId", "_ShortcutUrl",
	"_ShortcutWebId", "_SourceUrl", "_StubFile", "_UIVersion", "_UIVersionString", "_VirusInfo", "_VirusStatus", "_VirusVendorID"}

// m365EncodedRE is a character SharePoint can't keep in a column's own name:
// a space or symbol, a letter outside its set, a digit at its start.
var m365EncodedRE = regexp.MustCompile(`_x([0-9a-fA-F]{4})_`)

// m365Column names the table column of a list column whose name starts with
// an underscore: the characters SharePoint encoded are put back, and letters
// and digits of every script kept in lower case, each other run of
// characters one underscore ("_x0032_026_x0020_Budget" is 2026_budget).
func m365Column(name string) string {
	units := []uint16{}
	for at := 0; at < len(name); {
		if m := m365EncodedRE.FindStringSubmatchIndex(name[at:]); m != nil && m[0] == 0 {
			unit, _ := strconv.ParseUint(name[at+m[2]:at+m[3]], 16, 16) // four hex digits
			units, at = append(units, uint16(unit)), at+m[1]
			continue
		}
		r, size := utf8.DecodeRuneInString(name[at:])
		units, at = utf16.AppendRune(units, r), at+size
	}
	words := strings.FieldsFunc(norm.NFC.String(string(utf16.Decode(units))), func(r rune) bool {
		return r == utf8.RuneError || !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.Is(unicode.M, r)
	})
	return strings.ToLower(strings.Join(words, "_"))
}

// sites are the sites the settings name, each read by its address or id,
// or else every site the app may read, OneDrives left out. A named site the
// app can't read refuses the read; every site refused (an app granted
// Sites.Selected only) is sitesWhy, and so are more than m365MaxSites.
func (c *m365Client) sites(ctx context.Context) ([]m365Site, string, error) {
	var sites []m365Site
	if len(c.settings.Sites) > 0 {
		for _, named := range c.settings.Sites {
			var s m365Site
			err := c.get(ctx, m365SitePath(named)+"?$select="+m365SiteFields, "site "+named, m365SitesPermission, &s)
			switch {
			case errors.Is(err, errM365Denied) || errors.Is(err, errM365Gone):
				return nil, "", refused(nil, "the app can't read site %s: check its address, and grant the app %s, or Sites.Selected with read access to it",
					named, m365SitesPermission)
			case err != nil:
				return nil, "", err
			case s.ID == "":
				return nil, "", fmt.Errorf("microsoft365 site %s: the answer has no id", named)
			}
			if !slices.ContainsFunc(sites, func(o m365Site) bool { return o.ID == s.ID }) {
				sites = append(sites, s)
			}
		}
	} else {
		_, err := c.pages(ctx, "/sites/getAllSites?$select="+m365SiteFields, "every site", m365SitesPermission, func(raw json.RawMessage) error {
			var s m365Site
			if err := json.Unmarshal(raw, &s); err != nil || s.ID == "" {
				return errors.New("microsoft365 /sites/getAllSites: a listed site has no id")
			}
			if !s.IsPersonalSite && !strings.Contains(strings.ToLower(s.WebURL), "-my.sharepoint.com") {
				sites = append(sites, s)
			}
			return nil
		})
		switch {
		case errors.Is(err, errM365Denied):
			return nil, "needs " + m365SitesPermission + " to list every site; with Sites.Selected, name the sites it was granted", nil
		case err != nil:
			return nil, "", err
		case len(sites) > m365MaxSites:
			return nil, fmt.Sprintf("the tenant has more than %d sites; name the sites to read", m365MaxSites), nil
		}
	}
	slices.SortFunc(sites, func(a, b m365Site) int { return strings.Compare(a.ID, b.ID) })
	return sites, "", nil
}

// listing finds the sites and, when withLists, each one's lists that are
// neither document libraries nor hidden nor SharePoint's own, with their
// columns, as tables named list_<name>__<digest of site and list id>, which
// no other list's takes. Lists past m365MaxLists, in site then name order,
// are left without columns, in overLists. A site whose lists are refused
// or locked, or gone since it was listed, has none.
func (c *m365Client) listing(ctx context.Context, withLists bool) (m365Listing, error) {
	var l m365Listing
	var err error
	if l.sites, l.sitesWhy, err = c.sites(ctx); err != nil || !withLists {
		return l, err
	}
	taken := map[string]bool{}
	for _, o := range m365Objects {
		taken[o.name] = true
	}
	for _, site := range l.sites {
		var lists []m365List
		_, err := c.pages(ctx, "/sites/"+site.ID+"/lists?$select=id,name,displayName,list,system", "the lists of site "+site.ID,
			m365SitesPermission, func(raw json.RawMessage) error {
				var li struct {
					ID, Name, DisplayName string
					List                  struct {
						Template string `json:"template"`
						Hidden   bool   `json:"hidden"`
					}
					System json.RawMessage
				}
				if err := json.Unmarshal(raw, &li); err != nil || li.ID == "" {
					return fmt.Errorf("microsoft365 site %s: a listed list has no id", site.ID)
				}
				if li.List.Template == "documentLibrary" || li.List.Hidden || li.System != nil {
					return nil
				}
				name := "list_" + cmp.Or(notionSlug(li.DisplayName), notionSlug(li.Name), "list")
				lists = append(lists, m365List{site: site.ID, id: li.ID, table: Table{Name: name}})
				return nil
			})
		switch {
		case m365Unreadable(err), errors.Is(err, errM365Gone):
			continue
		case err != nil:
			return m365Listing{}, err
		}
		slices.SortFunc(lists, func(a, b m365List) int {
			return cmp.Or(strings.Compare(a.table.Name, b.table.Name), strings.Compare(a.id, b.id))
		})
		for _, li := range lists {
			li.table.Name = notionSuffixed(taken, li.table.Name, li.site+"/"+li.id)
			if len(l.lists) == m365MaxLists {
				l.overLists = append(l.overLists, li.table.Name)
				continue
			}
			if li, err = c.columns(ctx, li); err != nil {
				return m365Listing{}, err
			}
			l.lists = append(l.lists, li)
		}
	}
	return l, nil
}

// columns gives li's table its columns: the fixed ones, then each of the
// list's own that isn't hidden or a fixed one's, named in snake case, a name
// taken twice suffixed by its Graph name, typed by its kind. Those whose
// name starts with an underscore (m365Column) come after the others, so
// none takes a name another had.
func (c *m365Client) columns(ctx context.Context, li m365List) (m365List, error) {
	li.table.PrimaryKey = []string{"item_id"}
	li.table.Columns = slices.Clone(m365ListColumns)
	li.table.ForeignKeys = []ForeignKey{foreignKey("site_id", "sites", "site_id")}
	li.table.Dense = true
	taken := map[string]bool{}
	for _, col := range m365ListColumns {
		taken[col.Name] = true
	}
	var underscored []m365ListField
	add := func(name, field, typ string) {
		if taken[name] {
			name = notionSuffixed(taken, name, field)
		}
		taken[name] = true
		li.table.Columns = append(li.table.Columns, Column{Name: name, Type: typ, Nullable: true})
		li.fields = append(li.fields, field)
	}
	_, err := c.pages(ctx, "/sites/"+li.site+"/lists/"+li.id+"/columns", "the columns of list "+li.table.Name, m365SitesPermission,
		func(raw json.RawMessage) error {
			var col struct {
				Name   string
				Hidden bool
				// The facet that says the column's kind.
				Number, Currency, Boolean, Text, DateTime          json.RawMessage
				HyperlinkOrPicture, Geolocation, Thumbnail, Choice json.RawMessage
			}
			if err := json.Unmarshal(raw, &col); err != nil || col.Name == "" {
				return fmt.Errorf("microsoft365 list %s: a column has no name", li.table.Name)
			}
			if col.Hidden || slices.Contains(m365SkippedFields, col.Name) {
				return nil
			}
			typ := ""
			switch {
			case col.Number != nil || col.Currency != nil:
				typ = "number"
			case col.Boolean != nil:
				typ = "boolean"
			case col.Text != nil || col.DateTime != nil:
				typ = "string"
			case col.HyperlinkOrPicture != nil || col.Geolocation != nil || col.Thumbnail != nil:
				typ = "object"
			}
			if strings.HasPrefix(col.Name, "_") {
				underscored = append(underscored, m365ListField{name: cmp.Or(m365Column(col.Name), "field"), field: col.Name, typ: typ})
				return nil
			}
			add(cmp.Or(notionSlug(snakeCase(col.Name)), "field"), col.Name, typ)
			return nil
		})
	for _, col := range underscored {
		add(col.name, col.field, col.typ)
	}
	switch {
	case m365Unreadable(err), errors.Is(err, errM365Gone):
		return li, nil // its items are refused too; a sync says so
	}
	return li, err
}

// Discover proves the client secret with a token, then lists what the app
// may read: the sites and their lists (Sites.Read.All, or Sites.Selected
// with the sites named), the users (User.Read.All) and the groups
// (GroupMember.Read.All). A permission the app lacks makes its tables
// unavailable, saying which to grant. With OneDrive on, the app must read
// the users, whose OneDrives it lists, and their files (Files.Read.All).
// With Teams on, it must list the teams (Team.ReadBasic.All), and the
// teams and channels its Teams package is missing from are warnings
// (discoverTeams).
func (k *m365Kind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	if _, err := c.tokenFor(ctx, ""); err != nil {
		return Discovery{}, err
	}
	// probe is why the app can't read a list ("" when it can), and the id
	// of its first item.
	probe := func(target, what, need string) (string, string, error) {
		var first struct{ Value []struct{ ID string } }
		err := c.get(ctx, target, what, need, &first)
		switch {
		case errors.Is(err, errM365Denied):
			return "needs " + need, "", nil
		case err != nil || len(first.Value) == 0:
			return "", "", err
		}
		return "", first.Value[0].ID, nil
	}
	usersWhy, user, err := probe("/users?$top=1&$select=id", "the users", m365UsersPermission)
	switch {
	case err != nil:
		return Discovery{}, err
	case usersWhy != "" && c.settings.OneDrive:
		return Discovery{}, refused(nil, "reading OneDrive needs the %s application permission, to list the users whose OneDrives it reads; "+
			"grant it, or turn OneDrive off", m365UsersPermission)
	case user != "" && c.settings.OneDrive:
		if err := c.probeOneDrive(ctx, user); err != nil {
			return Discovery{}, err
		}
	}
	groupsWhy, _, err := probe("/groups?$top=1&$select=id", "the groups", m365GroupsPermission)
	if err != nil {
		return Discovery{}, err
	}
	l, err := c.listing(ctx, true)
	if err != nil {
		return Discovery{}, err
	}
	why := map[string]string{"users": usersWhy, "groups": groupsWhy, "group_members": groupsWhy, "sites": l.sitesWhy}
	if !c.settings.OneDrive {
		why["drives"], why["files"] = l.sitesWhy, l.sitesWhy
	}
	objects, foreignKeys := m365Objects, m365ForeignKeys
	var warnings []string
	if c.settings.Teams {
		if warnings, err = c.discoverTeams(ctx); err != nil {
			return Discovery{}, err
		}
		objects, foreignKeys = slices.Concat(m365Objects, m365TeamsObjects), maps.Clone(m365ForeignKeys)
		maps.Copy(foreignKeys, m365TeamsForeignKeys)
	}
	d := saasDiscovery(objects, func(name string) bool { return why[name] == "" }, foreignKeys)
	d.Warnings = warnings
	for i, u := range d.Unavailable {
		d.Unavailable[i].Reason = why[u.Name]
	}
	for i, t := range d.Tables {
		if key, ok := m365CompositeKeys[t.Name]; ok {
			d.Tables[i].PrimaryKey = key
		}
		d.Tables[i].Windowed = WindowedTable("microsoft365", t.Name)
	}
	for _, li := range l.lists {
		d.Tables = append(d.Tables, li.table)
	}
	for _, name := range l.overLists {
		d.Unavailable = append(d.Unavailable, Unavailable{Name: name,
			Reason: fmt.Sprintf("past the %d lists one connection reads; name fewer sites to read it", m365MaxLists)})
	}
	if len(d.Tables) == 0 {
		return Discovery{}, refused(nil, "the app may read none of the tenant's sites, users or groups; grant it %s, %s and %s with admin consent, then test again",
			m365SitesPermission, m365UsersPermission, m365GroupsPermission)
	}
	return d, nil
}

// probeOneDrive reads user's OneDrive, refusing the discovery when the app
// may not read users' files. A user with no OneDrive proves nothing either way.
func (c *m365Client) probeOneDrive(ctx context.Context, user string) error {
	var drive m365Drive
	err := c.get(ctx, "/users/"+m365Escape(user)+"/drive?$select=id", "a user's OneDrive", m365FilesPermission, &drive)
	switch {
	case errors.Is(err, errM365Denied):
		return refused(nil, "reading OneDrive needs the %s application permission; grant it with admin consent, or turn OneDrive off", m365FilesPermission)
	case errors.Is(err, errM365Gone):
		return nil
	}
	return err
}

// Sync and SyncDocuments read one table through SyncPass. The syncer
// reads a PassKind's tables in one pass and calls neither.
func (k *m365Kind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

func (k *m365Kind) SyncDocuments(ctx context.Context, src Source, table Table, rows RowWriter, docs DocumentWriter) (Table, error) {
	written, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: rows}, docs)
	return written[0], err
}

// SyncPass reads each table in full: the sites, every drive (each site's
// document libraries, and each user's OneDrive when on) and each drive's
// items, offering their documents once every drive is listed, newest first;
// the users, groups and each group's direct members; and each list's items.
// A list's table is named only by the listing, so one whose list is gone,
// or renamed, is refused, and the sync's next Discover names it anew; each
// is returned with the columns this listing read.
func (k *m365Kind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, docs DocumentWriter) ([]Table, error) {
	written := slices.Clone(tables)
	c, err := k.client(src)
	if err != nil {
		return written, err
	}
	fixed := map[string]bool{}
	for _, o := range slices.Concat(m365Objects, m365TeamsObjects) {
		fixed[o.name] = true
	}
	withLists := slices.ContainsFunc(tables, func(t Table) bool { return !fixed[t.Name] })
	var l m365Listing
	if withLists || rows["sites"] != nil || rows["drives"] != nil || rows["files"] != nil {
		if l, err = c.listing(ctx, withLists); err != nil {
			return written, err
		}
	}
	lists := map[string]m365List{}
	for i, t := range tables {
		if fixed[t.Name] {
			continue
		}
		li := slices.IndexFunc(l.lists, func(li m365List) bool { return li.table.Name == t.Name })
		if li < 0 {
			return written, refused(nil, "the SharePoint list of table %s no longer exists, or was renamed; test the connection again", t.Name)
		}
		lists[t.Name], written[i] = l.lists[li], l.lists[li].table
	}
	if w := rows["sites"]; w != nil {
		if l.sitesWhy != "" {
			return written, refused(nil, "the app can't list the sites: %s", l.sitesWhy)
		}
		for _, s := range l.sites {
			if err := w.Write(s.row()); err != nil {
				return written, err
			}
		}
	}
	var users []m365User
	if rows["users"] != nil || (c.settings.OneDrive && (rows["drives"] != nil || rows["files"] != nil)) {
		if users, err = c.users(ctx); err != nil {
			return written, err
		}
		if w := rows["users"]; w != nil {
			for _, u := range users {
				if err := w.Write(u.row()); err != nil {
					return written, err
				}
			}
		}
	}
	if rows["drives"] != nil || rows["files"] != nil {
		drives, unreadable, err := c.drives(ctx, l.sites, users)
		if err != nil {
			return written, err
		}
		// A site unreadable this time keeps its libraries' rows and documents.
		for _, site := range unreadable {
			for _, name := range []string{"drives", "files"} {
				if w := rows[name]; w != nil {
					if err := keepWhere(w, "site_id", site); err != nil {
						return written, err
					}
				}
			}
		}
		if w := rows["drives"]; w != nil {
			for _, d := range drives {
				if err := w.Write(d.row()); err != nil {
					return written, err
				}
			}
		}
		if w := rows["files"]; w != nil {
			if err := c.files(ctx, drives, w, docs); err != nil {
				return written, err
			}
		}
	}
	if rows["groups"] != nil || rows["group_members"] != nil {
		if err := c.groups(ctx, rows["groups"], rows["group_members"]); err != nil {
			return written, err
		}
	}
	for _, t := range tables {
		if li, ok := lists[t.Name]; ok {
			if err := c.listItems(ctx, li, rows[t.Name]); err != nil {
				return written, err
			}
		}
	}
	if slices.ContainsFunc(m365TeamsObjects, func(o saasTable) bool { return rows[o.name] != nil }) {
		if err := c.syncTeams(ctx, rows, docs); err != nil {
			return written, err
		}
	}
	return written, nil
}

// m365User is a directory user; email is its mail, else its user principal name.
type m365User struct {
	ID                string `json:"id"`
	DisplayName       string `json:"displayName"`
	Mail              string `json:"mail"`
	UserPrincipalName string `json:"userPrincipalName"`
	GivenName         string `json:"givenName"`
	Surname           string `json:"surname"`
	JobTitle          string `json:"jobTitle"`
	Department        string `json:"department"`
	OfficeLocation    string `json:"officeLocation"`
	AccountEnabled    *bool  `json:"accountEnabled"`
	UserType          string `json:"userType"`
	Created           string `json:"createdDateTime"`
}

func (u m365User) email() any { return googleEmail(cmp.Or(u.Mail, u.UserPrincipalName)) }

func (u m365User) row() map[string]any {
	return map[string]any{"user_id": u.ID, "display_name": nilIfEmpty(u.DisplayName), "email": u.email(),
		"user_principal_name": nilIfEmpty(u.UserPrincipalName), "given_name": nilIfEmpty(u.GivenName), "surname": nilIfEmpty(u.Surname),
		"job_title": nilIfEmpty(u.JobTitle), "department": nilIfEmpty(u.Department), "office_location": nilIfEmpty(u.OfficeLocation),
		"account_enabled": u.AccountEnabled == nil || *u.AccountEnabled, "user_type": nilIfEmpty(u.UserType),
		"created_at": googleTime(u.Created)}
}

// users lists the directory's users.
func (c *m365Client) users(ctx context.Context) ([]m365User, error) {
	var users []m365User
	_, err := c.pages(ctx, "/users?$top=999&$select=id,displayName,mail,userPrincipalName,givenName,surname,jobTitle,department,"+
		"officeLocation,accountEnabled,userType,createdDateTime", "the users", m365UsersPermission, func(raw json.RawMessage) error {
		var u m365User
		if err := json.Unmarshal(raw, &u); err != nil || u.ID == "" {
			return errors.New("microsoft365 /users: a listed user has no id")
		}
		users = append(users, u)
		return nil
	})
	return users, err
}

// drives are each site's document libraries, then each enabled member's
// OneDrive when on (a user without one, never signed in or unlicensed, has
// none), each once, read in batches. A site or OneDrive Graph refuses or
// an admin locked is left out (m365Skipping), unless every one is; unreadable
// are the sites left out so, whose rows a full read keeps.
//
// A OneDrive left out so keeps nothing: Graph gives no id of a drive it
// refuses, so its files can't be told apart.
func (c *m365Client) drives(ctx context.Context, sites []m365Site, users []m365User) (drives []m365Drive, unreadable []string, _ error) {
	seen := map[string]bool{}
	add := func(d m365Drive) {
		if !seen[d.ID] {
			seen[d.ID] = true
			drives = append(drives, d)
		}
	}
	skipping := m365Skipping{what: "sites"}
	for _, s := range sites {
		_, err := c.pages(ctx, "/sites/"+s.ID+"/drives?$select="+m365DriveFields, "the document libraries of site "+s.ID, m365SitesPermission,
			func(raw json.RawMessage) error {
				var d m365Drive
				if err := json.Unmarshal(raw, &d); err != nil || d.ID == "" {
					return fmt.Errorf("microsoft365 site %s: a listed drive has no id", s.ID)
				}
				d.Site = s.ID
				add(d)
				return nil
			})
		switch {
		case err == nil:
		case !skipping.skip(err):
			return nil, nil, err
		case m365Unreadable(err):
			unreadable = append(unreadable, s.ID)
		}
	}
	if err := skipping.done(ctx, len(sites)); err != nil {
		return nil, nil, err
	}
	if !c.settings.OneDrive {
		return drives, unreadable, nil
	}
	var targets []string
	for _, u := range users {
		if u.UserType != "Guest" && (u.AccountEnabled == nil || *u.AccountEnabled) {
			targets = append(targets, "/users/"+m365Escape(u.ID)+"/drive?$select="+m365DriveFields)
		}
	}
	found := make([]*m365Drive, len(targets))
	oneDrives := m365Skipping{what: "OneDrives"}
	err := c.batch(ctx, targets, func(i, status int, body json.RawMessage) error {
		switch err := c.status(status, body, "a user's OneDrive", m365FilesPermission); {
		case oneDrives.skip(err):
			return nil
		case err != nil:
			return err
		}
		var d m365Drive
		if err := json.Unmarshal(body, &d); err != nil || d.ID == "" {
			return errors.New("microsoft365 a user's OneDrive has no id")
		}
		found[i] = &d
		return nil
	})
	for _, d := range found {
		if d != nil {
			add(*d)
		}
	}
	if err == nil {
		err = oneDrives.done(ctx, len(targets))
	}
	return drives, unreadable, err
}

// m365Unreadable is a site, drive or OneDrive Graph refused (403: one
// whose access an admin restricted to a group) or that an admin locked (423).
func m365Unreadable(err error) bool {
	return errors.Is(err, errM365Denied) || errors.Is(err, errM365Locked)
}

// m365Skipping counts the sites or drives a read leaves out: gone since
// they were listed (404), with nothing to read, or unreadable, so that one
// can't fail the read of every other. When every one that isn't gone is
// unreadable, the app itself lacks the permission, and the first refusal
// fails the read.
type m365Skipping struct {
	what          string
	skipped, gone int
	first         error
}

// skip reports whether err leaves its site or drive out, gone or
// unreadable, and counts it.
func (s *m365Skipping) skip(err error) bool {
	switch {
	case errors.Is(err, errM365Gone):
		s.gone++
		return true
	case !m365Unreadable(err):
		return false
	}
	if s.skipped++; s.first == nil {
		s.first = err
	}
	return true
}

// done is the first refusal when every one of the read's total that isn't
// gone was refused, else nil, logging those left out.
func (s *m365Skipping) done(ctx context.Context, total int) error {
	switch {
	case s.skipped == 0:
		return nil
	case s.skipped == total-s.gone:
		return s.first
	}
	m365DrivesSkipped.Add(float64(s.skipped))
	log.From(ctx).Warn("microsoft365: left out what Graph refused or an admin locked", "what", s.what, "skipped", s.skipped, "of", total,
		"err", s.first)
	return nil
}

// driveItems lists every item of drive with a delta query from its start,
// then passes each item but the root to each with its path from the root
// (/Folder/name), nil when a folder above it wasn't listed. It returns the
// delta link the listing ended with.
func (c *m365Client) driveItems(ctx context.Context, drive m365Drive, each func(it m365Item, path any) error) (string, error) {
	var items []m365Item
	link, err := c.pages(ctx, "/drives/"+m365Escape(drive.ID)+"/root/delta", "the files of drive "+drive.ID, m365FilesPermission,
		func(raw json.RawMessage) error {
			var it m365Item
			if err := json.Unmarshal(raw, &it); err != nil || it.ID == "" {
				return fmt.Errorf("microsoft365 drive %s: a listed item has no id", drive.ID)
			}
			items = append(items, it)
			return nil
		})
	if err != nil {
		return "", err
	}
	// A delta listing may show an item twice; the later is the later state.
	last := map[string]int{}
	for i, it := range items {
		last[it.ID] = i
	}
	folders := map[string]m365Item{}
	for i, it := range items {
		if last[it.ID] == i && (it.Folder != nil || it.Root != nil) {
			folders[it.ID] = it
		}
	}
	paths := m365Paths{folders: folders, known: map[string]any{}}
	for i, it := range items {
		if last[it.ID] != i || it.Root != nil || it.Deleted != nil {
			continue
		}
		if err := each(it, paths.of(it)); err != nil {
			return "", err
		}
	}
	return link, nil
}

// m365Paths resolves items' paths from the folders a listing holds.
type m365Paths struct {
	folders map[string]m365Item
	known   map[string]any // a folder's own path, by id
}

// of is it's path, nil when a folder above it is missing.
func (p m365Paths) of(it m365Item) any {
	parent := p.folder(it.Parent.ID, 0)
	if parent == nil {
		return nil
	}
	return parent.(string) + "/" + it.Name
}

// folder is the path of folder id ("" for the root), nil when unknown.
func (p m365Paths) folder(id string, depth int) any {
	if got, ok := p.known[id]; ok {
		return got
	}
	f, ok := p.folders[id]
	var got any
	switch {
	case !ok || depth > 400:
	case f.Root != nil:
		got = ""
	default:
		if parent := p.folder(f.Parent.ID, depth+1); parent != nil {
			got = parent.(string) + "/" + f.Name
		}
	}
	p.known[id] = got
	return got
}

// files lists every drive's items into the files table and, once every
// drive is listed, offers the documents among them newest first: the syncer
// keeps the first it is offered up to its cap.
func (c *m365Client) files(ctx context.Context, drives []m365Drive, w RowWriter, docs DocumentWriter) error {
	var listed []m365Doc
	skipping := m365Skipping{what: "drives"}
	for _, drive := range drives {
		_, err := c.driveItems(ctx, drive, func(it m365Item, path any) error {
			row, doc := m365File(drive, it, path)
			if doc != nil && !doc.withheld {
				listed = append(listed, *doc)
			}
			return w.Write(row)
		})
		switch {
		case err == nil:
		case !skipping.skip(err):
			return err
		case m365Unreadable(err):
			// Unreadable this time, not deleted: its rows and documents stay.
			if err := keepWhere(w, "drive_id", drive.ID); err != nil {
				return err
			}
		}
	}
	if err := skipping.done(ctx, len(drives)); err != nil {
		return err
	}
	slices.SortStableFunc(listed, func(a, b m365Doc) int { return b.modified.Compare(a.modified) })
	fetcher := m365Fetcher{c: c, docs: docs}
	for _, doc := range listed {
		if err := fetcher.offer(ctx, doc); err != nil {
			return err
		}
	}
	return nil
}

// m365Fetcher offers a read's documents and fetches the ones wanted: an
// unchanged one costs nothing. One Graph refuses now (gone, unshared, or
// that it can't convert) is dropped, as is a PDF over m365PDFMaxBytes. One
// Graph fails to give is skipped and counted, keeping what its stream holds
// of it until a later sync gets it, unless m365DownloadFailures fail in a
// row.
type m365Fetcher struct {
	c      *m365Client
	docs   DocumentWriter
	failed int // in a row
}

// errM365NoDocument is a file Graph won't give, or gives over its cap.
var errM365NoDocument = errors.New("microsoft365: the file can't be a document")

func (f *m365Fetcher) offer(ctx context.Context, doc m365Doc) error {
	if !f.docs.Want(doc.stream, doc.id, doc.version) {
		return nil
	}
	limit := int64(m365TextMaxBytes)
	if doc.stream == m365FilesStream.Name || doc.stream == m365OneDriveStream.Name {
		limit = m365PDFMaxBytes
	}
	body, err := f.c.download(ctx, doc, limit)
	if errors.Is(err, errM365Unreachable) {
		if f.failed++; f.failed == m365DownloadFailures {
			return err
		}
		m365DocsSkipped.Inc()
		return f.docs.Missed(doc.stream, doc.id, MissUnanswered)
	}
	f.failed = 0
	switch {
	case errors.Is(err, errM365NoDocument):
		return f.docs.Drop(doc.stream, doc.id)
	case err != nil:
		return err
	}
	if limit != m365PDFMaxBytes {
		body = m365Text(doc, body)
	}
	return f.docs.Put(ctx, doc.stream, Document{ExternalID: doc.id, Version: doc.version, At: doc.modified,
		Title: doc.name, URL: doc.link, Text: body})
}

// m365Text is a text file's document: its name, path, editor and last
// modified time, then its text, as valid UTF-8 with LF line ends. A file that
// starts with a UTF-16 byte order mark is read as UTF-16.
func m365Text(doc m365Doc, body []byte) []byte {
	var text strings.Builder
	fmt.Fprintf(&text, "# %s\n\n", cmp.Or(doc.name, "Untitled file"))
	if doc.path != "" {
		fmt.Fprintf(&text, "Path: %s\n", doc.path)
	}
	if doc.editor != "" {
		fmt.Fprintf(&text, "Last modified by: %s\n", doc.editor)
	}
	fmt.Fprintf(&text, "Last modified: %s\n", doc.modified.UTC().Format("2006-01-02 15:04 UTC"))
	// The decoder replaces what it can't read rather than fail.
	body, _, _ = transform.Bytes(textunicode.BOMOverride(transform.Nop), body)
	content := strings.ReplaceAll(strings.TrimPrefix(strings.ToValidUTF8(string(body), "\uFFFD"), "\uFEFF"), "\r\n", "\n")
	if content = strings.TrimSpace(content); content != "" {
		text.WriteString("\n" + content + "\n")
	}
	return []byte(text.String())
}

// download is doc's bytes, of at most limit, a converted Office file's as a
// PDF. Graph answers /content with a redirect to a pre-authenticated link on
// SharePoint's host, which is fetched without the token through the guard,
// under m365DownloadTimeout; or with the bytes themselves. err wraps
// errM365NoDocument for a file Graph refuses (gone, unshared, or one it
// can't convert) or that is over limit, and errM365Unreachable for no
// answer or a server error after the retries.
func (c *m365Client) download(ctx context.Context, doc m365Doc, limit int64) ([]byte, error) {
	target := "/drives/" + m365Escape(doc.drive) + "/items/" + m365Escape(doc.item) + "/content"
	if doc.convert {
		target += "?format=pdf"
	}
	status, header, body, err := c.do(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	switch {
	case status >= 300 && status < 400:
		location := header.Get("Location")
		if u, err := url.Parse(location); err != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, fmt.Errorf("microsoft365 %s: the redirect has no link", target)
		}
		dctx, cancel := context.WithTimeout(ctx, m365DownloadTimeout)
		defer cancel()
		status, _, body, err = fetchWithHeader(dctx, c.k.files, func() (*http.Request, error) {
			return http.NewRequest(http.MethodGet, location, nil)
		})
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case err != nil || status >= 500:
			return nil, refused(fmt.Errorf("%w: %v", errM365Unreachable, err), "could not download a file from SharePoint; try again")
		case status != http.StatusOK:
			return nil, fmt.Errorf("%w: SharePoint answered HTTP %d", errM365NoDocument, status)
		}
	case status >= 500:
		return nil, refused(errM365Unreachable, "could not reach Microsoft Graph; try again")
	case status == http.StatusUnauthorized:
		return nil, c.status(status, body, "a file", m365FilesPermission)
	case status >= 400:
		return nil, fmt.Errorf("%w: Graph answered HTTP %d", errM365NoDocument, status)
	}
	if int64(len(body)) > limit || len(body) == 0 {
		return nil, fmt.Errorf("%w: %d bytes", errM365NoDocument, len(body))
	}
	return body, nil
}

// groups lists the directory's groups into groups and, when members is
// read, each one's direct members.
func (c *m365Client) groups(ctx context.Context, groups, members RowWriter) error {
	var ids []string
	_, err := c.pages(ctx, "/groups?$top=999&$select=id,displayName,description,mail,mailEnabled,securityEnabled,groupTypes,visibility,"+
		"createdDateTime", "the groups", m365GroupsPermission, func(raw json.RawMessage) error {
		var g struct {
			ID, DisplayName, Description, Mail, Visibility string
			MailEnabled, SecurityEnabled                   bool
			GroupTypes                                     []string
			Created                                        string `json:"createdDateTime"`
		}
		if err := json.Unmarshal(raw, &g); err != nil || g.ID == "" {
			return errors.New("microsoft365 /groups: a listed group has no id")
		}
		ids = append(ids, g.ID)
		if groups == nil {
			return nil
		}
		return groups.Write(map[string]any{"group_id": g.ID, "display_name": nilIfEmpty(g.DisplayName),
			"description": nilIfEmpty(g.Description), "mail": googleEmail(g.Mail), "mail_enabled": g.MailEnabled,
			"security_enabled": g.SecurityEnabled, "group_types": append([]string{}, g.GroupTypes...),
			"visibility": nilIfEmpty(g.Visibility), "created_at": googleTime(g.Created)})
	})
	if err != nil || members == nil {
		return err
	}
	// Each group's first page of members comes in a JSON batch of
	// m365BatchSize groups, not a request of its own; a group with more
	// members pages on from its next link.
	targets := make([]string, len(ids))
	for i, id := range ids {
		targets[i] = "/groups/" + m365Escape(id) + "/members?$top=999&$select=id,displayName,mail,userPrincipalName"
	}
	return c.batch(ctx, targets, func(i, status int, body json.RawMessage) error {
		id, what := ids[i], "the members of group "+ids[i]
		write := func(raw json.RawMessage) error {
			var m struct {
				Type                                 string `json:"@odata.type"`
				ID, DisplayName, Mail, PrincipalName string
			}
			if err := json.Unmarshal(raw, &m); err != nil || m.ID == "" {
				return fmt.Errorf("microsoft365 group %s: a listed member has no id", id)
			}
			return members.Write(map[string]any{"group_id": id, "member_id": m.ID,
				"member_type":  nilIfEmpty(strings.TrimPrefix(m.Type, "#microsoft.graph.")),
				"display_name": nilIfEmpty(m.DisplayName), "email": googleEmail(cmp.Or(m.Mail, m.PrincipalName))})
		}
		switch err := c.status(status, body, what, m365GroupsPermission); {
		case errors.Is(err, errM365Gone):
			return nil // deleted since the groups were listed
		case err != nil:
			return err
		}
		var page struct {
			Value []json.RawMessage `json:"value"`
			Next  string            `json:"@odata.nextLink"`
		}
		if err := json.Unmarshal(body, &page); err != nil || page.Value == nil {
			return fmt.Errorf("microsoft365 %s: the answer is not a page of items", what)
		}
		for _, raw := range page.Value {
			if string(raw) == "null" {
				return fmt.Errorf("microsoft365 %s: a page lists a null item", what)
			}
			if err := write(raw); err != nil {
				return err
			}
		}
		if page.Next == "" {
			return nil
		}
		// A later page that fails fails the read: the group's members would be partial.
		_, err := c.pages(ctx, page.Next, what, m365GroupsPermission, write)
		return err
	})
}

// listItems lists li's items with their fields into w, every column of its
// table in each row: a field's value, else its lookup's id (SharePoint gives
// a person or lookup column as <name>LookupId), else null. SharePoint's own
// API puts OData_ before a name that starts with an underscore, and a list
// may give its fields so here too.
func (c *m365Client) listItems(ctx context.Context, li m365List, w RowWriter) error {
	_, err := c.pages(ctx, "/sites/"+li.site+"/lists/"+li.id+"/items?$expand=fields", "the items of list "+li.table.Name, m365SitesPermission,
		func(raw json.RawMessage) error {
			var it struct {
				ID         string                     `json:"id"`
				WebURL     string                     `json:"webUrl"`
				Created    string                     `json:"createdDateTime"`
				Modified   string                     `json:"lastModifiedDateTime"`
				CreatedBy  m365IdentitySet            `json:"createdBy"`
				ModifiedBy m365IdentitySet            `json:"lastModifiedBy"`
				Fields     map[string]json.RawMessage `json:"fields"`
			}
			if err := json.Unmarshal(raw, &it); err != nil || it.ID == "" {
				return fmt.Errorf("microsoft365 list %s: a listed item has no id", li.table.Name)
			}
			row := map[string]any{"item_id": it.ID, "site_id": li.site, "list_id": li.id, "web_url": nilIfEmpty(it.WebURL),
				"created_at": googleTime(it.Created), "created_by_email": it.CreatedBy.email(),
				"modified_at": googleTime(it.Modified), "modified_by_email": it.ModifiedBy.email()}
			for i, field := range li.fields {
				names := []string{field, field + "LookupId"}
				if strings.HasPrefix(field, "_") {
					names = append(names, "OData_"+field, "OData_"+field+"LookupId")
				}
				var value json.RawMessage
				if i := slices.IndexFunc(names, func(name string) bool { _, ok := it.Fields[name]; return ok }); i >= 0 {
					value = it.Fields[names[i]]
				}
				var v any
				if len(value) > 0 {
					_ = json.Unmarshal(value, &v) // a field Graph gave is JSON
				}
				row[li.table.Columns[len(m365ListColumns)+i].Name] = v
			}
			return w.Write(row)
		})
	if errors.Is(err, errM365Gone) {
		return refused(nil, "the SharePoint list of table %s no longer exists; test the connection again", li.table.Name)
	}
	return err
}

// m365Files is the client a Microsoft 365 connector downloads files with:
// the guard's, which never follows a redirect, given a download's time.
func m365Files(guard Guard) *http.Client {
	client := guard.HTTPClient()
	client.Timeout = m365DownloadTimeout
	return client
}

// m365Escape is an id as a path segment: escaped, but for the "!" of a
// drive's id, which Graph's own links keep as it is.
func m365Escape(id string) string { return strings.ReplaceAll(url.PathEscape(id), "%21", "!") }
