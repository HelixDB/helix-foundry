package connector

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/mail"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"
	"golang.org/x/time/rate"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/transcript"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

var _ PassKind = (*googleKind)(nil)

const (
	defaultGoogleEventDays = 90
	// googleFutureDays is how far ahead of now calendar events are read.
	googleFutureDays = 30
	maxGooglePages   = 10_000
	googleDocType    = "application/vnd.google-apps.document"
	googleFolderType = "application/vnd.google-apps.folder"
	// googleFileFieldList are the fields of a file a Drive listing or
	// change feed asks for: Drive returns only id, name and mimeType of each
	// file unless asked.
	googleFileFieldList = "id,name,mimeType,driveId,parents,owners(emailAddress),lastModifyingUser(emailAddress),createdTime," +
		"modifiedTime,size,md5Checksum,webViewLink,shared,starred,version,capabilities(canDownload)"
	// googleFileFields are the fields a Drive listing asks for.
	googleFileFields = "nextPageToken,incompleteSearch,files(" + googleFileFieldList + ")"
	// googleTokenMargin is how much of a token's life must be left for a
	// request to use it: Google's tokens live an hour, and a request with
	// its retries takes well under this.
	googleTokenMargin = 5 * time.Minute
	// googleExportTimeout bounds one export, which Drive makes of up to
	// 10 MB as it is asked, slower than a page of a list, and one download
	// of a file.
	googleExportTimeout = 2 * time.Minute
	// googleExportFailures is how many files in a row, but Sheets and
	// presentations (googleExporter), Drive may fail to export or download,
	// each skipped, before the read fails: that many is Drive failing, not
	// the files.
	googleExportFailures = 3
	// googleTranscriptType is the type Drive gives a WebVTT file.
	googleTranscriptType = "text/vtt"
	// googleTranscriptMaxBytes is the largest transcript downloaded, as large
	// as the Markdown Drive exports of a Doc: hours of a meeting are well
	// under it, and the syncer keeps a document's first
	// foundry.documents.max_bytes.
	googleTranscriptMaxBytes = 10 << 20
	// googlePDFType is the type Drive gives a PDF.
	googlePDFType = "application/pdf"
	// googlePDFMaxBytes is the largest PDF downloaded: the most
	// foundry.documents.max_pdf_bytes may be, past which the syncer drops a
	// PDF, since a PDF is never cut.
	googlePDFMaxBytes = config.MaxDocumentBytes
)

var (
	// googleImageData is a reference definition Drive's Markdown export
	// writes for each image of a Doc, on a line of its own, with the image's
	// bytes as a data URI; googleImageUse is a use of one, ![alt][label].
	googleImageData = regexp.MustCompile(`(?m)^\[([^\]\n]+)\]:[ \t]*<?data:image/[^\n]*\n?`)
	googleImageUse  = regexp.MustCompile(`!\[([^\]\n]*)\]\[([^\]\n]+)\]`)
)

var googleDocsSkipped = promauto.NewCounter(prometheus.CounterOpts{
	Name: "foundry_connector_google_docs_skipped_total",
	Help: "Google Docs, transcripts and PDFs a sync left as their sets hold them because Drive failed to export or download them; the next sync tries again.",
})

// googleLimits are the reasons Google gives a 403 or 429 for a rate limit or
// a quota: the request is retried with backoff, then refused with when to try
// again.
var googleLimits = []string{"rateLimitExceeded", "userRateLimitExceeded", "RATE_LIMIT_EXCEEDED",
	"quotaExceeded", "dailyLimitExceeded", "usageLimits"}

// googleInterval spaces one read's requests, to all three APIs together:
// 10 a second stays well under each API's per-user quota and leaves room
// for the user's other clients. Tests set it to 0.
var googleInterval = 100 * time.Millisecond

// googleAPI is one of the APIs a connector reads. Each is read under a token
// of its own scope, so a scope the admin didn't delegate makes only its
// tables unavailable.
type googleAPI struct {
	name  string // as the Google Cloud console names it
	scope string
	probe string // a one-item list, path and query, that proves it readable
}

var (
	googleDirectory = googleAPI{"Admin SDK", "https://www.googleapis.com/auth/admin.directory.user.readonly",
		"/admin/directory/v1/users?customer=my_customer&maxResults=1"}
	googleDrive    = googleAPI{"Drive", "https://www.googleapis.com/auth/drive.readonly", "/drive/v3/files?pageSize=1"}
	googleCalendar = googleAPI{"Google Calendar", "https://www.googleapis.com/auth/calendar.readonly",
		"/calendar/v3/users/me/calendarList?maxResults=1"}
)

var googleObjects = []saasTable{
	{"users", "user_id"},
	{"files", "file_id"},
	{"calendars", "calendar_id"},
	// An event's id is its calendar's id and its own, since Google repeats
	// an event's id in each calendar it is on.
	{"calendar_events", "event_id"},
	// An event's attendees come with the event; Discover keys them by (event_id, email).
	{"event_attendees", "event_id"},
}

// googleAPIOf is the API each object is read from.
var googleAPIOf = map[string]googleAPI{
	"users": googleDirectory, "files": googleDrive,
	"calendars": googleCalendar, "calendar_events": googleCalendar, "event_attendees": googleCalendar,
}

var googleForeignKeys = map[string][]ForeignKey{
	"calendar_events": {foreignKey("calendar_id", "calendars", "calendar_id")},
	"event_attendees": {foreignKey("event_id", "calendar_events", "event_id")},
}

// googleDocsStream is every Google Doc in the files table.
var googleDocsStream = Stream{Name: "docs", Table: "files", Title: "Docs", Format: Markdown,
	Description: "Each Google Doc the connection's user can open and download in Drive, as Markdown: its title, owner, last " +
		"modified time and file id, then the Doc's text as Drive exports it, with its headings, lists, tables and links; its " +
		"images are left out, keeping their alt text, and a Doc whose export is over Drive's 10 MB limit is its plain text."}

// googleTranscriptsStream is every WebVTT transcript in the files table: a
// file of type text/vtt, or named .vtt, that is no Google file.
var googleTranscriptsStream = Stream{Name: "transcripts", Table: "files", Title: "Transcripts", Format: WebVTT,
	Description: "Each WebVTT transcript (.vtt file) of a meeting or call that the connection's user can open and download in " +
		"Drive, as its recording exported it: a note of its file name, owner, last modified time and file id, then its cues, " +
		"which are read as one line per turn with its start, its speaker when the file names them, and the words said."}

// googlePDFsStream is every PDF in the files table that the user may
// download, of at most googlePDFMaxBytes: the file itself, whose text the
// document worker reads once, as it reads an uploaded PDF's.
var googlePDFsStream = Stream{Name: "pdfs", Table: "files", Title: "PDFs", Format: PDF,
	Description: "Each PDF of at most 3 MiB that the connection's user can open and download in Drive, as the file itself: " +
		"its text is read once, page by page, as an uploaded PDF's is (up to 150 pages). A scan with no text layer, or an " +
		"encrypted or damaged PDF, is kept but has no text to read. A larger PDF gets no document, and its files row " +
		"says too_large in document_exclusion."}

var (
	// errUnreadable is an API the connection can't read; its refusal's
	// message is why, worded as the fix.
	errUnreadable = errors.New("google: the API is unreadable")
	// errNoAccess is a 403 or 404 for one object the user can't read, such
	// as a calendar they see only the free/busy of.
	errNoAccess = errors.New("google: no access")
	// errUnreachable is a request Google gave no answer to, or a server
	// error after the retries.
	errUnreachable = errors.New("google: no answer")
	// errTokenGone is a change feed's token Google no longer takes: Drive's
	// page token or Calendar's sync token. A change read reads the feed's
	// tables in full instead.
	errTokenGone = errors.New("google: the change token is no longer valid")
)

type googleKind struct {
	base     string
	tokenURL string
	http     *http.Client
}

func (k *googleKind) Name() string        { return "google" }
func (k *googleKind) DisplayName() string { return "Google Workspace" }

// GoogleSettings are a Google Workspace connector's settings: the user the
// service account acts as, how many days of past calendar events it keeps,
// and the Drive folders it reads the files of.
type GoogleSettings struct {
	Subject   string `json:"subject"`
	EventDays int    `json:"event_days"`
	// Folders, when set, keeps the files table, and the Docs, transcripts
	// and PDFs made of it, to these folders and every folder under them;
	// nil reads every file the user can open. Left out of the JSON when nil,
	// so the settings of a connector without it read as before.
	Folders *GoogleFolders `json:"drive_folders,omitempty"`
	// FolderNames are the folders' names in Drive, by id, which name their
	// PDF sets: read by Discover, never given, and kept only when each
	// folder has one.
	FolderNames map[string]string `json:"folder_names,omitempty"`
}

// GoogleFolders are the Drive folders a connector reads the files of, by
// id: at least one, at most maxGoogleFolders, each once, as Prepare stores
// them. Prepare refuses an empty list, which would otherwise read as
// nothing or, worse, everything.
type GoogleFolders struct {
	IDs []string `json:"folder_ids"`
	// PDFSetPerFolder gives each folder a PDF set of its own, with its own
	// cap, in place of the one set of them all (pdfStreams). It takes at
	// most maxGooglePDFSets folders.
	PDFSetPerFolder bool `json:"pdf_set_per_folder,omitempty"`
}

// maxGoogleFolders is how many Drive folders a connector may name.
const maxGoogleFolders = 50

// googleDriveID is a Drive file's id, a folder's or a shared drive's: what
// a folder's link holds after /folders/.
var googleDriveID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// googleFolderIDs are ids trimmed, each once, in the order given; invalid
// unless there are 1 to maxGoogleFolders of them and each is a Drive id.
func googleFolderIDs(ids []string) ([]string, error) {
	var out []string
	for _, id := range ids {
		id = strings.TrimSpace(id)
		switch {
		case !googleDriveID.MatchString(id):
			return nil, invalid("a Drive folder is named by its id, the part of its link after /folders/: %q is not one", id)
		case !slices.Contains(out, id):
			out = append(out, id)
		}
	}
	switch {
	case len(out) == 0:
		return nil, invalid("choose at least one Drive folder, or leave the folders out to read every file the user can open")
	case len(out) > maxGoogleFolders:
		return nil, invalid("choose at most %d Drive folders", maxGoogleFolders)
	}
	return out, nil
}

// googleKey is what a connector uses of a service account's JSON key.
type googleKey struct {
	Type         string `json:"type"`
	ClientEmail  string `json:"client_email"`
	PrivateKey   string `json:"private_key"`
	PrivateKeyID string `json:"private_key_id"`
}

// parseGoogleKey reads a service account's JSON key; ok is false unless it
// has every field the token exchange signs with, and a PEM RSA private key,
// as Google makes them.
func parseGoogleKey(secret string) (key googleKey, ok bool) {
	if json.Unmarshal([]byte(strings.TrimSpace(secret)), &key) != nil || key.Type != "service_account" ||
		key.ClientEmail == "" || key.PrivateKeyID == "" {
		return key, false
	}
	block, _ := pem.Decode([]byte(key.PrivateKey))
	if block == nil {
		return key, false
	}
	if parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		_, ok = parsed.(*rsa.PrivateKey)
		return key, ok
	}
	_, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	return key, err == nil
}

var _ Identifier = (*googleKind)(nil)

// Prepare checks a service account's key and the user it acts as. A
// signed-in source reads as the user who signed in: it takes no key of
// ours to check, and no user to act as.
func (k *googleKind) Prepare(src Source) (json.RawMessage, error) {
	if _, ok := parseGoogleKey(src.Secret); !ok && !src.SignIn {
		return nil, invalid("paste the service account's JSON key")
	}
	var s GoogleSettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes only its key, the user it acts as, how many days of past events to keep and which Drive folders to read")
	}
	s.Subject = strings.ToLower(strings.TrimSpace(s.Subject))
	switch {
	case src.SignIn && s.Subject != "":
		return nil, invalid("a signed-in Google Workspace connector reads as the user who signed in, and acts as no other")
	case src.SignIn:
	default:
		if address, err := mail.ParseAddress(s.Subject); err != nil || address.Address != s.Subject || strings.Count(s.Subject, "@") != 1 {
			return nil, invalid("enter the email of the Workspace user Foundry acts as")
		}
	}
	switch {
	case s.EventDays == 0:
		s.EventDays = defaultGoogleEventDays
	case s.EventDays < 1 || s.EventDays > 365:
		return nil, invalid("keep 1 to 365 days of past events")
	}
	if s.Folders != nil {
		ids, err := googleFolderIDs(s.Folders.IDs)
		if err != nil {
			return nil, err
		}
		if s.Folders.PDFSetPerFolder && len(ids) > maxGooglePDFSets {
			return nil, invalid("a PDF set for each folder takes at most %d Drive folders; name fewer, or keep every folder's PDFs in one set", maxGooglePDFSets)
		}
		s.Folders = &GoogleFolders{IDs: ids, PDFSetPerFolder: s.Folders.PDFSetPerFolder}
	}
	if !s.pdfSets() {
		s.FolderNames = nil
	}
	return json.Marshal(s)
}

// Streams are the Docs, the transcripts, the PDFs, in one set or one per
// folder (pdfStreams), the office files, and the Slides and text files, always.
func (k *googleKind) Streams(src Source) []Stream {
	var s GoogleSettings
	_ = json.Unmarshal(orEmpty(src.Settings), &s) // Prepare stored them
	return slices.Concat([]Stream{googleDocsStream, googleTranscriptsStream}, s.pdfStreams(), []Stream{googleOfficeStream, googleTextStream})
}

// Discover exchanges the key for each API's token and lists one item of
// each, concurrently. A scope the admin didn't delegate, an API the
// service account's project hasn't enabled, or a Directory the user may
// not read makes only that API's tables unavailable, saying how to fix it.
// The six requests are cheap enough for every sync to make them too.
func (k *googleKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c, err := k.client(src)
	if err != nil {
		return Discovery{}, err
	}
	apis := map[string]googleAPI{}
	for _, api := range googleAPIOf {
		apis[api.name] = api
	}
	var mu sync.Mutex
	reasons := map[string]string{}
	readable, err := probeAll(ctx, slices.Collect(maps.Keys(apis)), func(ctx context.Context, name string) (bool, error) {
		api := apis[name]
		status, body, err := c.get(ctx, c.k.http, api, api.probe)
		if err == nil {
			err = c.status(status, body, api, api.probe)
		}
		var refusal *RefusedError
		switch {
		case errors.Is(err, errUnreadable) && errors.As(err, &refusal):
			mu.Lock()
			defer mu.Unlock()
			reasons[name] = refusal.Message
			return false, nil
		case errors.Is(err, errNoAccess):
			return false, nil
		}
		return err == nil, err
	})
	if err != nil {
		return Discovery{}, err
	}
	d := saasDiscovery(googleObjects, func(name string) bool { return readable[googleAPIOf[name].name] }, googleForeignKeys)
	switch {
	case len(d.Tables) == 0 && c.signIn:
		return Discovery{}, refused(nil, "this sign-in cannot read Drive, Calendar or the Directory; sign it in again, allowing them")
	case len(d.Tables) == 0:
		return Discovery{}, refused(nil, "the service account cannot read Drive, Calendar or the Directory as %s; "+
			"check its domain-wide delegation and test again", c.settings.Subject)
	}
	// A test refuses a folder the user can't read; a sync reads the rest
	// (roots), and asks only when the folders' names name their PDF sets.
	if readable[googleDrive.name] && c.settings.Folders != nil && (!src.ForSync || c.settings.pdfSets()) {
		roots, missing, err := c.roots(ctx)
		switch {
		case err != nil:
			return Discovery{}, err
		case len(missing) > 0 && !src.ForSync:
			return Discovery{}, missing[0]
		}
		if c.settings.pdfSets() {
			// A folder's set goes by the id Drive gives it, by which the
			// files it holds name it.
			named := c.settings
			named.Folders = &GoogleFolders{PDFSetPerFolder: true}
			for _, id := range c.settings.Folders.IDs {
				if i := slices.IndexFunc(roots, func(r googleRoot) bool { return r.named == id }); i >= 0 {
					id = roots[i].id
				}
				if !slices.Contains(named.Folders.IDs, id) {
					named.Folders.IDs = append(named.Folders.IDs, id)
				}
			}
			if named.FolderNames, err = c.folderNames(ctx, roots); err != nil {
				return Discovery{}, err
			}
			if d.Settings, err = json.Marshal(named); err != nil {
				return Discovery{}, err
			}
		}
	}
	for i, u := range d.Unavailable {
		d.Unavailable[i].Reason = reasons[googleAPIOf[u.Name].name]
	}
	for i, t := range d.Tables {
		if t.Name == "event_attendees" {
			d.Tables[i].PrimaryKey = []string{"event_id", "email"}
		}
		// Events are read from event_days ago to googleFutureDays ahead.
		d.Tables[i].Windowed = WindowedTable("google", t.Name)
	}
	return d, nil
}

// googleRoot is a chosen Drive folder the user can read: the id the
// settings name it by, the id Drive gives it (another only for Drive's
// alias root, My Drive's own folder, which no file names as its parent),
// the shared drive it is in ("" for none: My Drive, or shared with the
// user), whose listing lists what it holds, and the folder as Drive shows
// it.
type googleRoot struct {
	named, id, drive string
	file             map[string]any
}

// roots are the settings' folders the user can read, in their order, and
// why each other one can't be read: one Drive doesn't show them, a file
// that is no folder, or a folder in the trash. A shared drive's id is its
// top folder's, which Drive shows as a folder. A test refuses a scope with
// any such folder (Discover). A sync reads the rest (scope): a folder
// deleted, trashed or unshared since takes its files out of the table, as
// a read without a scope drops what the user can no longer read, and
// Calendar and the Directory read on. A scope none of whose folders can be
// read reads no file, never every file. The settings must have a folder
// scope.
func (c *googleClient) roots(ctx context.Context) (roots []googleRoot, missing []error, err error) {
	for _, id := range c.settings.Folders.IDs {
		target := "/drive/v3/files/" + url.PathEscape(id) + "?" +
			url.Values{"supportsAllDrives": {"true"}, "fields": {googleFileFieldList + ",trashed"}}.Encode()
		status, body, err := c.get(ctx, c.k.http, googleDrive, target)
		if err == nil {
			err = c.status(status, body, googleDrive, target)
		}
		switch {
		case errors.Is(err, errNoAccess):
			missing = append(missing, refused(nil, "%s cannot read Drive folder %s as %s; check its id and that it is shared with them", c.credential(), id, c.who()))
			continue
		case err != nil:
			return nil, nil, err
		}
		var folder map[string]any
		if err := json.Unmarshal(body, &folder); err != nil {
			return nil, nil, fmt.Errorf("decode google drive folder %s: %w", id, err)
		}
		switch {
		case folder["mimeType"] != googleFolderType:
			missing = append(missing, refused(nil, "Drive file %s is not a folder; name a folder by the part of its link after /folders/", id))
		case folder["trashed"] == true:
			missing = append(missing, refused(nil, "Drive folder %s is in the trash; restore it, or leave it out of the folders", id))
		default:
			drive, _ := folder["driveId"].(string)
			root := googleRoot{named: id, id: id, drive: drive, file: folder}
			if own, _ := folder["id"].(string); own != "" {
				root.id = own
			}
			roots = append(roots, root)
		}
	}
	return roots, missing, nil
}

// Identity is the email of the user the credential reads as, from Drive's
// about; its id is the user's Drive permission id, else the email.
func (k *googleKind) Identity(ctx context.Context, src Source) (string, string, error) {
	c, err := k.client(src)
	if err != nil {
		return "", "", err
	}
	const about = "/drive/v3/about?fields=user"
	status, body, err := c.get(ctx, c.k.http, googleDrive, about)
	if err == nil {
		err = c.status(status, body, googleDrive, about)
	}
	if err != nil {
		return "", "", err
	}
	var reply struct {
		User struct {
			EmailAddress string `json:"emailAddress"`
			PermissionID string `json:"permissionId"`
		} `json:"user"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return "", "", fmt.Errorf("decode google drive about: %w", err)
	}
	if reply.User.EmailAddress == "" {
		return "", "", errors.New("google drive about names no user")
	}
	return reply.User.EmailAddress, cmp.Or(reply.User.PermissionID, reply.User.EmailAddress), nil
}

// Hint is the key's service account and the last four characters of its
// key id, e.g. foundry@acme.iam.gserviceaccount.com…1a2b.
func (k *googleKind) Hint(secret string) string {
	key, ok := parseGoogleKey(secret)
	if !ok {
		return "…"
	}
	return key.ClientEmail + "…" + key.PrivateKeyID[max(0, len(key.PrivateKeyID)-4):]
}

// Sync and SyncDocuments read one table through SyncPass. The syncer
// reads a PassKind's tables in one pass and calls neither.
func (k *googleKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

func (k *googleKind) SyncDocuments(ctx context.Context, src Source, table Table, rows RowWriter, docs DocumentWriter) (Table, error) {
	_, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: rows}, docs)
	return table, err
}

// SyncPass reads each API the tables need once: the Directory's users;
// Drive's files, then the Docs among them as documents; and the calendar
// list, then each calendar's events, which fill both event tables.
func (k *googleKind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, docs DocumentWriter) ([]Table, error) {
	for _, table := range tables {
		if _, ok := googleAPIOf[table.Name]; !ok {
			return tables, invalid("Google Workspace has no object %q", table.Name)
		}
	}
	c, err := k.client(src)
	if err != nil {
		return tables, err
	}
	if w := rows["users"]; w != nil {
		if err := c.users(ctx, w); err != nil {
			return tables, err
		}
	}
	if w := rows["files"]; w != nil {
		if err := c.files(ctx, w, docs); err != nil {
			return tables, err
		}
	}
	if rows["calendars"] != nil || rows["calendar_events"] != nil || rows["event_attendees"] != nil {
		if err := c.calendars(ctx, rows); err != nil {
			return tables, err
		}
	}
	return tables, nil
}

// googleClient is one read's requests as the settings' user, paced together
// under one limit, with a token per API's scope; or, signed in, as the user
// who signed in, with the token the broker vended for every API.
type googleClient struct {
	k        *googleKind
	settings GoogleSettings
	tokens   map[string]*googleToken // by scope
	// signIn is a signed-in source's client, and vended its token.
	signIn bool
	vended string
	pace   *rate.Limiter
	// exports is the kind's HTTP client with googleExportTimeout.
	exports *http.Client
	// paths are the folders a read of the files table knows; nil until it starts.
	paths *googlePaths
}

// googleToken is one scope's access token: exchanged when first used, again
// once it has under googleTokenMargin left, and again when an API refuses it.
type googleToken struct {
	config *jwt.Config
	mu     sync.Mutex
	token  *oauth2.Token
}

// client reads the prepared settings and the key. A subject is required:
// without one the assertion names no user, and the service account would
// read as itself. A signed-in source has neither key nor subject: its
// vended token reads as the user who signed in.
func (k *googleKind) client(src Source) (*googleClient, error) {
	var s GoogleSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return nil, invalid("Google Workspace settings are malformed")
	}
	exports := *k.http
	exports.Timeout = googleExportTimeout
	c := &googleClient{k: k, settings: s, tokens: map[string]*googleToken{}, pace: rate.NewLimiter(rate.Every(googleInterval), 1), exports: &exports}
	if src.SignIn {
		c.signIn, c.vended = true, strings.TrimSpace(src.Secret)
		return c, nil
	}
	key, ok := parseGoogleKey(src.Secret)
	if !ok {
		return nil, invalid("paste the service account's JSON key")
	}
	if s.Subject == "" {
		return nil, invalid("enter the email of the Workspace user Foundry acts as")
	}
	for _, api := range googleAPIOf {
		c.tokens[api.scope] = &googleToken{config: &jwt.Config{Email: key.ClientEmail, PrivateKey: []byte(key.PrivateKey),
			PrivateKeyID: key.PrivateKeyID, Scopes: []string{api.scope}, TokenURL: k.tokenURL, Subject: s.Subject}}
	}
	return c, nil
}

// token is api's access token, a new one in place of rejected, the token an
// API refused, if that is the one held. The exchange, through the kind's own
// HTTP client, is retried on no answer, a 429 or a 5xx, as fetchWithHeader
// retries. A scope the admin didn't delegate is unreadable; a user Google
// doesn't know, or a key it doesn't, is refused.
func (c *googleClient) token(ctx context.Context, api googleAPI, rejected string) (string, error) {
	if c.signIn {
		// No API takes an empty token: the broker's is rejected.
		if c.vended == "" {
			return "", rejectedCredential("Google", nil, "Google rejected the access this connector signed in with; sign it in again")
		}
		return c.vended, nil
	}
	t := c.tokens[api.scope]
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.token != nil && t.token.AccessToken != rejected && (t.token.Expiry.IsZero() || time.Until(t.token.Expiry) > googleTokenMargin) {
		return t.token.AccessToken, nil
	}
	exchange := context.WithValue(ctx, oauth2.HTTPClient, c.k.http)
	for attempt := 0; ; attempt++ {
		// A new token source holds no token, so it exchanges one.
		token, err := t.config.TokenSource(exchange).Token()
		if err == nil {
			t.token = token
			return token.AccessToken, nil
		}
		var answer *oauth2.RetrieveError
		answered := errors.As(err, &answer)
		if answered && answer.Response.StatusCode != http.StatusTooManyRequests && answer.Response.StatusCode < 500 {
			return "", c.tokenRefusal(api, answer)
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

// tokenRefusal says why the token endpoint refused api's token.
func (c *googleClient) tokenRefusal(api googleAPI, answer *oauth2.RetrieveError) error {
	var reply struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(answer.Body, &reply) // an answer without them is judged by its status
	subject := c.settings.Subject
	switch {
	case reply.Error == "unauthorized_client":
		return refused(errUnreadable, "allow the scope %s for the service account's client ID in the Admin console's domain-wide delegation", api.scope)
	case reply.Error == "invalid_grant" && (strings.Contains(reply.Description, "Invalid email or User ID") ||
		strings.Contains(strings.ToLower(reply.Description), subject)):
		return refused(nil, "Google has no user %s, or the service account may not act as them; check the email", subject)
	// A deleted service account (invalid_client) or a deleted or wrong key
	// (invalid_grant, "Invalid JWT Signature.") is refused every time until
	// someone pastes another key. Google words a clock out of step with its
	// own as invalid_grant too ("Invalid JWT: Token must be a short-lived
	// token…"), which passes, so any other invalid_grant stays a refusal a
	// sync retries.
	case reply.Error == "invalid_client" || reply.Error == "invalid_grant" && strings.Contains(reply.Description, "Invalid JWT Signature"):
		return rejectedCredential("Google", nil, "Google rejected this service account key; check it and paste it again")
	}
	return refused(answer, "Google refused the service account a token (%s); check its key and domain-wide delegation",
		cmp.Or(reply.Error, answer.Response.Status))
}

// get sends one GET of target, a path and query, under api's token through
// hc, paced, with the token each attempt holds. It retries what
// fetchWithHeader retries, a 429, a 5xx or a dropped connection, and a 403
// for a rate limit or a quota (googleLimits), which Google sends without
// Retry-After; a 401 is retried once, at once, under a new token. A rate
// limit that outlasts the retries is refused with when to try again, so the
// sync retries rather than failing for good; a request Google gave no answer
// to is refused as errUnreachable.
func (c *googleClient) get(ctx context.Context, hc *http.Client, api googleAPI, target string) (int, []byte, error) {
	return c.getRetrying(ctx, hc, api, target, maxRetries, maxPageBytes)
}

// getRetrying is get, trying a 5xx or a dropped connection again at most
// serverRetries times and reading at most limit bytes of the answer.
func (c *googleClient) getRetrying(ctx context.Context, hc *http.Client, api googleAPI, target string, serverRetries int, limit int64) (int, []byte, error) {
	rejected := ""
	for attempt := 0; ; attempt++ {
		if err := c.pace.Wait(ctx); err != nil {
			return 0, nil, err
		}
		token, err := c.token(ctx, api, rejected)
		if err != nil {
			return 0, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.k.base+target, nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header = http.Header{"Authorization": {"Bearer " + token}}
		status, header, body, err := func() (int, http.Header, []byte, error) {
			res, err := hc.Do(req)
			if err != nil {
				return 0, nil, nil, err
			}
			defer res.Body.Close()
			body, err := io.ReadAll(io.LimitReader(res.Body, limit))
			return res.StatusCode, res.Header, body, err
		}()
		switch {
		case ctx.Err() != nil:
			return 0, nil, ctx.Err()
		case err != nil:
			if attempt < serverRetries {
				if err = resend(ctx, req, attempt, err); err == nil {
					continue
				}
				if ctx.Err() != nil {
					return 0, nil, ctx.Err()
				}
			}
			return 0, nil, refused(fmt.Errorf("%w: %w", errUnreachable, err), "could not reach Google; try again")
		}
		reasons, _ := googleError(body)
		limited := status == http.StatusTooManyRequests ||
			status == http.StatusForbidden && slices.ContainsFunc(reasons, func(r string) bool { return slices.Contains(googleLimits, r) })
		switch {
		// A vended token is the only one: the broker renews it, not this read.
		case status == http.StatusUnauthorized && rejected == "" && attempt < maxRetries && !c.signIn:
			rejected = token
			continue
		case (limited && attempt < maxRetries || status >= 500 && attempt < serverRetries) && !longWait(ctx, header.Get("Retry-After")):
			select {
			case <-ctx.Done():
				return 0, nil, ctx.Err()
			case <-time.After(retryBackoff(attempt, header.Get("Retry-After"))):
			}
			continue
		case limited:
			when := "in a few minutes"
			if seconds, err := strconv.Atoi(header.Get("Retry-After")); err == nil && seconds > 0 {
				when = "after " + time.Now().Add(time.Duration(seconds)*time.Second).UTC().Format("15:04 UTC")
			}
			return 0, nil, refused(rateLimitOf(header), "%s has used up its Google rate limit; try again %s", c.credential(), when)
		}
		return status, body, nil
	}
}

// who is the user the client reads as: the settings' subject, or the user
// who signed in.
func (c *googleClient) who() string {
	if c.signIn {
		return "the signed-in user"
	}
	return c.settings.Subject
}

// credential is what the client reads with, as its messages name it.
func (c *googleClient) credential() string {
	if c.signIn {
		return "this sign-in"
	}
	return "this service account"
}

// project is the Google Cloud project whose APIs the client reads through:
// the service account's, or the signed-in app's, which is Helix's.
func (c *googleClient) project() string {
	if c.signIn {
		return "Helix Foundry's Google Cloud project"
	}
	return "the service account's Google Cloud project"
}

// status says what an answer other than a success means for api's target:
// an API the connection can't read is errUnreadable, worded as the fix;
// any other 403 or 404 is errNoAccess, one object the user can't read.
func (c *googleClient) status(status int, body []byte, api googleAPI, target string) error {
	if status < 300 {
		return nil
	}
	path, _, _ := strings.Cut(target, "?")
	reasons, message := googleError(body)
	switch {
	case status == http.StatusUnauthorized && c.signIn:
		return rejectedCredential("Google", nil, "Google rejected the access this connector signed in with; sign it in again")
	// Only a Workspace admin reads the Directory: a signed-in user who isn't
	// one, or whose account is no Workspace's, finds its first request
	// refused. A refusal past the first page is the listing stopping part
	// way (pages), and any other answer says what it says; an API not
	// enabled is said as such below.
	case api == googleDirectory && c.signIn && (status == http.StatusForbidden || status == http.StatusNotFound) &&
		!strings.Contains(target, "pageToken=") && !slices.ContainsFunc(reasons, func(r string) bool {
		return slices.Contains(googleLimits, r) || r == "accessNotConfigured" || r == "SERVICE_DISABLED"
	}):
		return refused(errUnreadable, "the signed-in user is not a Workspace admin, so the Directory's users can't be read")
	// The token endpoint took the key, and get tried a new token, so the
	// key is not the fault.
	case status == http.StatusUnauthorized:
		return refused(nil, "Google refused the %s API's access token for %s; try again", api.name, c.settings.Subject)
	case status == http.StatusForbidden && (slices.Contains(reasons, "accessNotConfigured") || slices.Contains(reasons, "SERVICE_DISABLED")):
		return refused(errUnreadable, "enable the %s API in %s", api.name, c.project())
	case status == http.StatusForbidden && api == googleDirectory && !c.signIn && strings.Contains(message, "Not Authorized to access this resource/api"):
		return refused(errUnreadable, "%s is not an admin, so the Directory's users can't be read", c.settings.Subject)
	// The Directory's probe names the user's own customer (my_customer),
	// which a user in no Workspace hasn't: a service account acting as
	// itself to read a shared drive, or a personal Google account. Google
	// answers that 400 invalid ("Invalid Input"). Only the probe's answer
	// says so: its query is fixed, so any other 400 is a request to fix.
	case status == http.StatusBadRequest && api == googleDirectory && target == googleDirectory.probe && slices.Contains(reasons, "invalid"):
		if c.signIn {
			return refused(errUnreadable, "the signed-in user is in no Google Workspace, so the Directory's users can't be read")
		}
		return refused(errUnreadable, "%s is in no Google Workspace, so the Directory's users can't be read; "+
			"to read them, act as a Workspace admin through domain-wide delegation", c.settings.Subject)
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return refused(errNoAccess, "%s cannot read %s as %s; check its access and test again", c.credential(), path, c.who())
	// Calendar's answer to a sync token it no longer takes.
	case status == http.StatusGone:
		return refused(errTokenGone, "Google no longer holds the changes of %s; try again", path)
	case status >= 500:
		return refused(errUnreachable, "could not reach Google; try again")
	}
	return refused(nil, "Google returned HTTP %d for %s", status, path)
}

// googleError is the reasons and message of a Google API's error answer:
// errors[].reason, as the older APIs give them, then details[].reason, as
// the newer do. An answer that isn't one has none.
func googleError(body []byte) (reasons []string, message string) {
	var answer struct {
		Error struct {
			Message         string
			Errors, Details []struct{ Reason string }
		}
	}
	_ = json.Unmarshal(body, &answer)
	for _, e := range slices.Concat(answer.Error.Errors, answer.Error.Details) {
		reasons = append(reasons, e.Reason)
	}
	return reasons, answer.Error.Message
}

// pages lists a Google collection a page at a time, following
// nextPageToken, and passes each item of field to each, in the order
// listed: a list that changes while it is paged may show an item twice, the
// later copy as it is later. A full read takes the first (googleOnce); a
// change read every copy, the last winning. Google leaves an empty list
// out. It returns the last page's nextSyncToken, which
// Calendar gives a list of events, and "" for a list without one. Only the
// first page refused (errNoAccess) says the user can't read the list. A
// later page refused, a page that isn't an object, whose list isn't one of
// objects, that lists an item without an id, that gives back the token it
// was asked with, or that Drive says searched only part of what the user
// can read fails the read: ending early would publish a partial table.
func (c *googleClient) pages(ctx context.Context, api googleAPI, path string, query url.Values, field string,
	each func(id string, item map[string]any) error) (string, error) {
	for page := 0; ; page++ {
		if page == maxGooglePages {
			return "", fmt.Errorf("google %s: more than %d pages", path, maxGooglePages)
		}
		target := path + "?" + query.Encode()
		status, body, err := c.get(ctx, c.k.http, api, target)
		if err != nil {
			return "", err
		}
		if err := c.status(status, body, api, target); err != nil {
			if page > 0 && errors.Is(err, errNoAccess) {
				return "", refused(nil, "Google stopped listing %s as %s part way through; try again", path, c.who())
			}
			return "", err
		}
		var (
			fields          map[string]json.RawMessage
			items           []map[string]any
			next, syncToken string
			incomplete      bool
		)
		err = json.Unmarshal(body, &fields)
		for name, into := range map[string]any{field: &items, "nextPageToken": &next, "nextSyncToken": &syncToken, "incompleteSearch": &incomplete} {
			if raw, ok := fields[name]; ok && err == nil {
				err = json.Unmarshal(raw, into)
			}
		}
		switch {
		case err != nil || fields == nil:
			return "", fmt.Errorf("google %s: the answer is not a complete page of %s", path, field)
		case incomplete:
			return "", refused(nil, "Drive searched only part of what %s can read; try again later", c.who())
		case next != "" && next == query.Get("pageToken"):
			return "", fmt.Errorf("google %s: a page gives back the token it was asked with", path)
		}
		for _, item := range items {
			id, _ := item["id"].(string)
			if id == "" {
				return "", fmt.Errorf("google %s: a listed item has no id", path)
			}
			if err := each(id, item); err != nil {
				return "", err
			}
		}
		if next == "" {
			return syncToken, nil
		}
		query.Set("pageToken", next)
	}
}

// googleOnce passes each id's first item to each, as a full read writes
// each row once.
func googleOnce(each func(id string, item map[string]any) error) func(id string, item map[string]any) error {
	seen := map[string]bool{}
	return func(id string, item map[string]any) error {
		if seen[id] {
			return nil
		}
		seen[id] = true
		return each(id, item)
	}
}

// users lists the Directory's users of the user's own customer.
func (c *googleClient) users(ctx context.Context, w RowWriter) error {
	query := url.Values{"customer": {"my_customer"}, "maxResults": {"500"}}
	_, err := c.pages(ctx, googleDirectory, "/admin/directory/v1/users", query, "users", googleOnce(func(id string, u map[string]any) error {
		name, _ := u["name"].(map[string]any)
		org, _ := firstOf(u["organizations"]).(map[string]any)
		var manager any
		relations, _ := u["relations"].([]any)
		for _, r := range relations {
			if relation, _ := r.(map[string]any); relation["type"] == "manager" {
				manager = googleEmail(relation["value"])
				break
			}
		}
		lastLogin := googleTime(u["lastLoginTime"])
		if lastLogin == "1970-01-01T00:00:00Z" { // Google's never
			lastLogin = nil
		}
		return w.Write(map[string]any{
			"user_id": id, "primary_email": googleEmail(u["primaryEmail"]),
			"full_name": name["fullName"], "given_name": name["givenName"], "family_name": name["familyName"],
			"is_admin": u["isAdmin"] == true, "suspended": u["suspended"] == true, "archived": u["archived"] == true,
			"org_unit_path": u["orgUnitPath"], "title": org["title"], "department": org["department"], "manager_email": manager,
			"created_at": googleTime(u["creationTime"]), "last_login_at": lastLogin,
		})
	}))
	return err
}

// googleDoc is a listed file that is a document of stream: a Google Doc
// (googleDocsStream), a transcript (googleTranscriptsStream) or a PDF
// (googlePDFsStream, or its folder's: place), an office file
// (googleOfficeStream), or a Slides or text file (googleTextStream). It is
// what the document is made of besides the file's bytes, the time that orders
// it, and its version. A withheld file is one its owner keeps viewers from
// downloading, and so exporting, a transcript over googleTranscriptMaxBytes, a
// PDF listed with no size or over googlePDFMaxBytes, or, in a change read, a
// file a stream holds that is no longer of its kind (googleNotOfStream): it
// can't be a document, and has no time.
type googleDoc struct {
	stream                         string
	id, name, owner, link, version string
	mimeType                       string
	size                           int64
	modified                       time.Time
	withheld                       bool
}

// googleNotOfStream is the version a change read gives a file a stream
// holds that is another's, or no document, now, withheld so that it loses
// its document: no document's version (googleFile's, from 1|).
const googleNotOfStream = "0|not-of-stream"

// googleTranscript reports a listed file that is a WebVTT transcript:
// Drive's type for one, or a name ending .vtt on a file that is no Google
// file (Drive types a file it doesn't know by its bytes).
func googleTranscript(f map[string]any) bool {
	mimeType, _ := f["mimeType"].(string)
	name, _ := f["name"].(string)
	return mimeType == googleTranscriptType ||
		strings.EqualFold(path.Ext(name), ".vtt") && !strings.HasPrefix(mimeType, "application/vnd.google-apps.")
}

// googleOffice reports a listed file of the office stream.
func googleOffice(f map[string]any) bool {
	mimeType, _ := f["mimeType"].(string)
	_, ok := googleOfficeTypes[mimeType]
	return ok
}

// googleFile is a listed file's row, with the folder_path of its folders
// (googlePaths), and, for a file of a stream (googleDoc), its document's
// parts; nil for any other file. One the user may download must be listed
// with its modifiedTime, which orders its document. md5_checksum is Drive's
// MD5 of the file's bytes, which Drive keeps for files with content of
// their own (a PDF, an upload): null for a folder or a Google Doc, Sheet
// or Slides file, so files with the same bytes share it wherever they are.
// document_exclusion is too_large for a transcript or PDF over its cap,
// which gets no document, and null otherwise.
func googleFile(id string, f map[string]any, folderPath any) (map[string]any, *googleDoc, error) {
	owner, _ := firstOf(f["owners"]).(map[string]any)
	modifier, _ := f["lastModifyingUser"].(map[string]any)
	var size, md5 any // an int64 as a string, and hex; Google's own files have neither
	if s, ok := f["size"].(string); ok {
		size = s
	}
	if s, ok := f["md5Checksum"].(string); ok && s != "" {
		md5 = s
	}
	row := map[string]any{
		"file_id": id, "name": f["name"], "mime_type": f["mimeType"], "drive_id": f["driveId"], "parent_id": firstOf(f["parents"]),
		"folder_path": folderPath, "owner_email": googleEmail(owner["emailAddress"]),
		"last_modifying_user_email": googleEmail(modifier["emailAddress"]), "created_at": googleTime(f["createdTime"]),
		"modified_at": googleTime(f["modifiedTime"]), "size": size, "md5_checksum": md5,
		"web_view_link": f["webViewLink"], "shared": f["shared"] == true, "starred": f["starred"] == true,
		"document_exclusion": nil,
	}
	doc := &googleDoc{id: id}
	switch {
	case f["mimeType"] == googleDocType:
		doc.stream = googleDocsStream.Name
	case f["mimeType"] == googlePDFType:
		doc.stream = googlePDFsStream.Name
	// A .xlsx or .docx goes by its type, whatever its name ends in; an old
	// binary type on a .vtt name is a transcript.
	case googleTranscript(f) && !googleOfficeTypes[fmt.Sprint(f["mimeType"])]:
		doc.stream = googleTranscriptsStream.Name
	case googleOffice(f):
		doc.stream = googleOfficeStream.Name
	case googleTextTypes[fmt.Sprint(f["mimeType"])]:
		doc.stream = googleTextStream.Name
	default:
		return row, nil, nil
	}
	raw, _ := f["modifiedTime"].(string)
	doc.name, _ = f["name"].(string)
	doc.owner, _ = row["owner_email"].(string)
	doc.link, _ = f["webViewLink"].(string)
	// The version is a render revision, the file's modified time and Drive's
	// version of it, then a digest of what the document shows beside the
	// file's bytes, which may change without either: an owner's email
	// renamed. A PDF shows none of them in its bytes, so a rename changes
	// its document in place, and keeps its read.
	version, _ := f["version"].(string)
	shown := sha256.Sum256([]byte(doc.name + "\x00" + doc.owner + "\x00" + doc.link))
	revision := "1"
	switch f["mimeType"] {
	case googleExcelType:
		revision = "3" // 2 showed months alone, and minutes with seconds, as numbers
	case googleSheetType: // read as the Excel file Drive exports
		revision = "2" // as Excel's 3
	case googleWordType:
		revision = "2" // 1 dropped non-breaking hyphens and kept moved text twice
	}
	doc.version = revision + "|" + raw + "|" + version + "|" + hex.EncodeToString(shown[:8])
	listed, _ := f["size"].(string)
	sizeBytes, _ := strconv.ParseInt(listed, 10, 64)
	doc.mimeType, _ = f["mimeType"].(string)
	doc.size = sizeBytes
	tooLarge := doc.stream == googleTranscriptsStream.Name && sizeBytes > googleTranscriptMaxBytes ||
		doc.stream == googlePDFsStream.Name && sizeBytes > googlePDFMaxBytes
	if tooLarge {
		row["document_exclusion"] = "too_large"
	}
	if capabilities, _ := f["capabilities"].(map[string]any); capabilities["canDownload"] == false ||
		tooLarge || doc.stream == googlePDFsStream.Name && sizeBytes < 1 {
		doc.withheld = true
		return row, doc, nil
	}
	modified, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		what := map[string]string{googleDocsStream.Name: "Doc", googleTranscriptsStream.Name: "transcript", googlePDFsStream.Name: "PDF",
			googleOfficeStream.Name: "file", googleTextStream.Name: "file"}[doc.stream]
		return row, nil, fmt.Errorf("google /drive/v3/files: %s %s is listed without its modifiedTime", what, id)
	}
	doc.modified = modified
	return row, doc, nil
}

// files lists every file the user can read that isn't in the trash,
// folders included: My Drive and what is shared with them (corpora=user),
// then each shared drive they are a member of (corpora=drive), each file
// once by its id. Drive may search only part of corpora=allDrives for a
// user in many shared drives, on every attempt, so each is listed alone. A
// shared drive whose first page is refused, one the user left since the
// drives were listed, is skipped. With a folder scope, it lists only what
// the folders hold (scope), never the rest of Drive. Once the listing is
// whole, it offers each Doc's, transcript's and PDF's document, newest
// first (googleExporter). A withheld one, or one the scope leaves out, is
// not offered, so the read, always in full, removes what its stream holds
// of it. Nor is a PDF whose folder's set can't be told (place), which the
// log says. Each row's folder_path comes from the folders the read lists
// (googlePaths): a scope's walk lists a file's folders before it, and a
// read without one lists every folder first (index).
func (c *googleClient) files(ctx context.Context, w RowWriter, docs DocumentWriter) error {
	var listed []googleDoc
	var unplaced []string // the PDFs whose folder can't be told
	seen := map[string]bool{}
	c.paths = newGooglePaths(nil, nil)
	write := func(id string, f map[string]any) error {
		if seen[id] {
			return nil
		}
		seen[id] = true
		c.paths.note(id, f)
		parent, _ := firstOf(f["parents"]).(string)
		path, err := c.paths.of(ctx, parent)
		if err != nil {
			return err
		}
		row, doc, err := googleFile(id, f, path)
		if err := w.Write(row); err != nil {
			return err
		}
		switch {
		case err != nil || doc == nil || doc.withheld:
		case c.place(doc, f):
			listed = append(listed, *doc)
		default:
			unplaced = append(unplaced, id)
		}
		return err
	}
	list := func(corpus url.Values) error {
		query := url.Values{"q": {"trashed=false"}, "includeItemsFromAllDrives": {"true"}, "supportsAllDrives": {"true"},
			"pageSize": {"1000"}, "fields": {googleFileFields}}
		maps.Copy(query, corpus)
		_, err := c.pages(ctx, googleDrive, "/drive/v3/files", query, "files", write)
		return err
	}
	if c.settings.Folders != nil {
		if _, err := c.scope(ctx, false, write); err != nil {
			return err
		}
	} else {
		drives, err := c.drives(ctx)
		if err != nil {
			return err
		}
		if err := c.index(ctx, drives); err != nil {
			return err
		}
		if err := list(url.Values{"corpora": {"user"}}); err != nil {
			return err
		}
		for _, drive := range drives {
			if err := list(url.Values{"corpora": {"drive"}, "driveId": {drive}}); err != nil && !errors.Is(err, errNoAccess) {
				return err
			}
		}
	}
	if len(unplaced) > 0 {
		log.From(ctx).Warn("google: PDFs are left out of the read, as the Drive folder that holds each can't be told",
			"pdfs", len(unplaced), "first", unplaced[0])
	}
	// The syncer keeps the first documents offered up to its cap.
	slices.SortStableFunc(listed, func(a, b googleDoc) int { return b.modified.Compare(a.modified) })
	exporter := googleExporter{c: c, docs: docs}
	for _, doc := range listed {
		if err := exporter.offer(ctx, doc); err != nil {
			return err
		}
	}
	return nil
}

// scope lists what the settings' folders hold: each folder the user can
// read (roots; the others are said in the log and left out), but a shared
// drive's top folder, which no listing shows, and then all that walk lists
// under them, passing each to each; foldersOnly lists the folders alone.
// It returns the folders it kept: the roots and every folder under them.
// A root whose listing is refused, as one in a shared drive the user is
// not a member of, is read as a read without a scope reads that drive:
// not at all. The settings must have a folder scope.
func (c *googleClient) scope(ctx context.Context, foldersOnly bool, each func(id string, f map[string]any) error) (map[string]bool, error) {
	roots, missing, err := c.roots(ctx)
	if err != nil {
		return nil, err
	}
	for _, err := range missing {
		log.From(ctx).Warn("google: a Drive folder chosen is left out of the read", "err", err)
	}
	kept := map[string]bool{}
	var drives []string // in the order of their first root
	byDrive := map[string][]string{}
	for _, root := range roots {
		kept[root.id] = true
		if c.paths != nil {
			// A shared drive's top folder, listed by no walk, names its paths too.
			c.paths.note(root.id, root.file)
		}
		if _, ok := byDrive[root.drive]; !ok {
			drives = append(drives, root.drive)
		}
		byDrive[root.drive] = append(byDrive[root.drive], root.id)
		if root.id == root.drive {
			continue
		}
		if err := each(root.id, root.file); err != nil {
			return nil, err
		}
	}
	for _, drive := range drives {
		if err := c.walk(ctx, drive, byDrive[drive], kept, foldersOnly, each); err != nil && !errors.Is(err, errNoAccess) {
			return nil, err
		}
	}
	return kept, nil
}

// googleParentsPerQuery is how many folders one listing of a walk lists
// the children of: Drive takes a query of a few kilobytes.
const googleParentsPerQuery = 25

// googleQuoted escapes a string for a Drive query's single quotes.
var googleQuoted = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

// walk lists what the folders of level hold, then what the folders among
// them hold, a level at a time, until a level holds no folder new to kept:
// drive's listing (corpora=drive) for a shared drive's folders, else the
// user's (corpora=user), as a read without a scope lists them, the
// children of up to googleParentsPerQuery folders a listing. Every folder
// under a folder is in its drive's listing, so a Drive of N folders under
// the scope takes some N/googleParentsPerQuery listings, and nothing
// outside the scope is listed. It passes each file and folder listed to
// each (a folder kept before is listed as a child but not walked again, so
// nested chosen folders are walked once), marking each folder kept;
// foldersOnly lists folders alone. A listing refused (errNoAccess) before
// anything was listed lists nothing, as a shared drive the user is not in;
// one refused after fails the walk, which would otherwise leave out part
// of the folders.
func (c *googleClient) walk(ctx context.Context, drive string, level []string, kept map[string]bool, foldersOnly bool,
	each func(id string, f map[string]any) error) error {
	corpus := url.Values{"corpora": {"user"}}
	if drive != "" {
		corpus = url.Values{"corpora": {"drive"}, "driveId": {drive}}
	}
	only, fields := "", googleFileFields
	if foldersOnly {
		only, fields = "mimeType='"+googleFolderType+"' and ", "nextPageToken,incompleteSearch,files(id,mimeType)"
	}
	listed := false
	for len(level) > 0 {
		var next []string
		for parents := range slices.Chunk(level, googleParentsPerQuery) {
			in := make([]string, len(parents))
			for i, id := range parents {
				in[i] = "'" + googleQuoted.Replace(id) + "' in parents"
			}
			query := url.Values{"q": {only + "trashed=false and (" + strings.Join(in, " or ") + ")"},
				"includeItemsFromAllDrives": {"true"}, "supportsAllDrives": {"true"}, "pageSize": {"1000"}, "fields": {fields}}
			maps.Copy(query, corpus)
			_, err := c.pages(ctx, googleDrive, "/drive/v3/files", query, "files", func(id string, f map[string]any) error {
				if f["mimeType"] == googleFolderType && !kept[id] {
					kept[id] = true
					next = append(next, id)
				}
				return each(id, f)
			})
			switch {
			case listed && errors.Is(err, errNoAccess):
				return refused(nil, "Google stopped listing the Drive folders as %s part way through; try again", c.who())
			case err != nil:
				return err
			}
			listed = true
		}
		level = next
	}
	return nil
}

// drives are the ids of the shared drives the user is a member of. A read
// of all of Drive that keeps folder paths keeps each drive's name as its
// top folder's, which no listing shows.
func (c *googleClient) drives(ctx context.Context) ([]string, error) {
	var drives []string
	_, err := c.pages(ctx, googleDrive, "/drive/v3/drives", url.Values{"pageSize": {"100"}, "fields": {"nextPageToken,drives(id,name)"}}, "drives",
		googleOnce(func(id string, d map[string]any) error {
			drives = append(drives, id)
			if c.paths != nil && c.settings.Folders == nil {
				name, _ := d["name"].(string)
				c.paths.keep(id, googleFolder{name: name})
			}
			return nil
		}))
	return drives, err
}

// googleExporter offers a read's files to their documents, exports the
// Docs they want (export), the Sheets and presentations (exportConverted),
// and downloads the others (download): an unchanged one costs nothing. One
// Drive refuses to export or download now is dropped, as is a .vtt file
// that holds no WebVTT. One Drive fails to give is skipped and counted,
// keeping what the stream holds of it until a later sync gets it, unless
// googleExportFailures fail in a row. A Sheet or a presentation doesn't
// count toward those: Drive converts it as it is asked, and some it never
// manages, which must not fail every sync. stalled bounds what those cost.
type googleExporter struct {
	c       *googleClient
	docs    DocumentWriter
	failed  int           // in a row
	stalled time.Duration // spent on Sheets and presentations Drive failed to export
}

// errNotTranscript is a .vtt file whose bytes are no WebVTT.
var errNotTranscript = errors.New("google: the file holds no WebVTT")

// offer offers doc, which is not withheld.
func (e *googleExporter) offer(ctx context.Context, doc googleDoc) error {
	if !e.docs.Want(doc.stream, doc.id, doc.version) {
		return nil
	}
	read := e.docText
	switch doc.stream {
	case googleTranscriptsStream.Name:
		read = e.transcriptText
	case googleOfficeStream.Name:
		read = e.officeText
	case googleTextStream.Name:
		read = e.textText
	}
	if doc.mimeType == googlePDFType {
		// The file as Drive holds it: the syncer drops one over its cap.
		read = func(ctx context.Context, doc googleDoc) ([]byte, error) { return e.c.download(ctx, doc.id) }
	}
	converted := doc.mimeType == googleSheetType || doc.mimeType == googleSlidesType
	if converted && e.stalled >= googleSheetGivenUp {
		googleDocsSkipped.Inc()
		return e.docs.Missed(doc.stream, doc.id, MissSkipped)
	}
	start := time.Now()
	text, err := read(ctx, doc)
	if errors.Is(err, errUnreachable) {
		if converted {
			e.stalled += time.Since(start)
		} else if e.failed++; e.failed == googleExportFailures {
			return err
		}
		googleDocsSkipped.Inc()
		return e.docs.Missed(doc.stream, doc.id, MissUnanswered)
	}
	e.failed = 0
	switch {
	case errors.Is(err, errNoAccess), errors.Is(err, errNotTranscript):
		return e.docs.Drop(doc.stream, doc.id)
	case err != nil:
		return err
	}
	return e.docs.Put(ctx, doc.stream, Document{ExternalID: doc.id, Version: doc.version, At: doc.modified,
		Title: strings.Join(strings.Fields(doc.name), " "), URL: doc.link, Text: text})
}

// docText is a Doc's document: its title, owner, last modified time and
// file id, then its export as Markdown.
func (e *googleExporter) docText(ctx context.Context, doc googleDoc) ([]byte, error) {
	export, err := e.c.export(ctx, doc.id, "text/markdown")
	if err != nil {
		return nil, err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "# %s\n\n", cmp.Or(strings.Join(strings.Fields(doc.name), " "), "Untitled document"))
	if doc.owner != "" {
		fmt.Fprintf(&text, "Owner: %s\n", doc.owner)
	}
	fmt.Fprintf(&text, "Last modified: %s\nFile id: %s\n", doc.modified.UTC().Format("2006-01-02 15:04 UTC"), doc.id)
	if export = strings.TrimSpace(export); export != "" {
		text.WriteString("\n" + export + "\n")
	}
	return []byte(text.String()), nil
}

// transcriptText is a transcript's document: the file as Drive holds it,
// with a note of its name, owner, last modified time and file id after its
// header (transcript.WithNote), which its read shows above its turns;
// errNotTranscript for a file that holds no WebVTT.
func (e *googleExporter) transcriptText(ctx context.Context, doc googleDoc) ([]byte, error) {
	body, err := e.c.download(ctx, doc.id)
	if err != nil {
		return nil, err
	}
	note := []string{cmp.Or(strings.Join(strings.Fields(doc.name), " "), "Untitled transcript")}
	if doc.owner != "" {
		note = append(note, "Owner: "+doc.owner)
	}
	note = append(note, "Last modified: "+doc.modified.UTC().Format("2006-01-02 15:04 UTC"), "File id: "+doc.id)
	text, ok := transcript.WithNote(body, note...)
	if !ok {
		return nil, errNotTranscript
	}
	return text, nil
}

// download is file id's bytes, under googleExportTimeout. err wraps
// errNoAccess when Drive won't give them to the user (its owner keeps
// viewers from downloading it, or it is gone or unshared since the
// listing), and errUnreachable when Drive gave no answer, or a server error
// after the retries; any other fails the read.
func (c *googleClient) download(ctx context.Context, id string) ([]byte, error) {
	return c.downloadUpTo(ctx, id, maxPageBytes)
}

// downloadUpTo is download, reading at most limit bytes of the file.
func (c *googleClient) downloadUpTo(ctx context.Context, id string, limit int64) ([]byte, error) {
	target := "/drive/v3/files/" + url.PathEscape(id) + "?" + url.Values{"alt": {"media"}, "supportsAllDrives": {"true"}}.Encode()
	status, body, err := c.getRetrying(ctx, c.exports, googleDrive, target, maxRetries, limit)
	if err != nil {
		return nil, err
	}
	if err := c.status(status, body, googleDrive, target); err != nil {
		return nil, err
	}
	return body, nil
}

// errExportTooLarge is a Sheet or presentation whose export is over Drive's
// limit.
var errExportTooLarge = errors.New("google: the export is over Drive's limit")

// exportConverted is Sheet or presentation id as Drive converts it to
// mediaType. hurried asks once and briefly.
func (c *googleClient) exportConverted(ctx context.Context, id, mediaType string, hurried bool) ([]byte, error) {
	hc, retries := c.exports, googleSheetRetries
	if hurried {
		brief := *c.exports
		brief.Timeout = googleSheetHurriedTimeout
		hc, retries = &brief, 0
	}
	target := "/drive/v3/files/" + url.PathEscape(id) + "/export?" + url.Values{"mimeType": {mediaType}}.Encode()
	status, body, err := c.getRetrying(ctx, hc, googleDrive, target, retries, maxPageBytes)
	if err != nil {
		return nil, err
	}
	if reasons, _ := googleError(body); status == http.StatusForbidden && slices.Contains(reasons, "exportSizeLimitExceeded") {
		return nil, errExportTooLarge
	}
	return body, c.status(status, body, googleDrive, target)
}

// googlePlainExport is the text of an export: a plain text one starts with a
// byte order mark, and ends its lines with CRLF.
func googlePlainExport(body []byte) string {
	return strings.ReplaceAll(strings.TrimPrefix(strings.ToValidUTF8(string(body), "\uFFFD"), "\uFEFF"), "\r\n", "\n")
}

// export is Doc id's text as Drive exports it as mediaType, under
// googleExportTimeout: Markdown without its images, whose bytes Drive
// writes into it as data URIs, keeping their alt text; or plain text, which
// has none, when the Markdown with its images is over Drive's 10 MB limit.
// err wraps errNoAccess when Drive won't export the Doc to the user (its
// owner keeps viewers from downloading it, it is over the limit as plain
// text too, or it is gone or unshared since the listing), and
// errUnreachable when Drive gave no answer, or a server error after the
// retries; any other fails the read: a refused token, a disabled API, a
// rate limit that outlasted the retries.
func (c *googleClient) export(ctx context.Context, id, mediaType string) (string, error) {
	target := "/drive/v3/files/" + url.PathEscape(id) + "/export?" + url.Values{"mimeType": {mediaType}}.Encode()
	status, body, err := c.get(ctx, c.exports, googleDrive, target)
	if err != nil {
		return "", err
	}
	if reasons, _ := googleError(body); status == http.StatusForbidden && mediaType == "text/markdown" &&
		slices.Contains(reasons, "exportSizeLimitExceeded") {
		return c.export(ctx, id, "text/plain")
	}
	if err := c.status(status, body, googleDrive, target); err != nil {
		return "", err
	}
	text := googlePlainExport(body)
	if mediaType != "text/markdown" {
		return text, nil
	}
	images := map[string]bool{}
	for _, m := range googleImageData.FindAllStringSubmatch(text, -1) {
		images[m[1]] = true
	}
	return googleImageUse.ReplaceAllStringFunc(googleImageData.ReplaceAllString(text, ""), func(use string) string {
		if m := googleImageUse.FindStringSubmatch(use); images[m[2]] {
			return m[1]
		}
		return use
	}), nil
}

// calendars lists the user's calendar list into the calendars table and,
// when an event table is read, each calendar's events in the window
// (googleWindow), a recurring event as its instances and a cancelled one
// left out. A calendar whose first page of events is refused (errNoAccess),
// as one the user sees only the free/busy of or one deleted since the list,
// is skipped.
func (c *googleClient) calendars(ctx context.Context, rows map[string]RowWriter) error {
	calendars, err := c.calendarList(ctx, func(id string, cal map[string]any) error {
		w := rows["calendars"]
		if w == nil {
			return nil
		}
		return w.Write(map[string]any{
			"calendar_id": id, "summary": cal["summary"], "description": cal["description"], "time_zone": cal["timeZone"],
			"access_role": cal["accessRole"], "primary": cal["primary"] == true,
		})
	})
	events, attendees := rows["calendar_events"], rows["event_attendees"]
	if err != nil || events == nil && attendees == nil {
		return err
	}
	from, to := googleWindow(time.Now(), c.settings.EventDays)
	window := url.Values{"singleEvents": {"true"}, "showDeleted": {"false"}, "maxResults": {"2500"},
		"timeMin": {from.Format(time.RFC3339)}, "timeMax": {to.Format(time.RFC3339)}}
	for _, calendar := range calendars {
		_, err := c.pages(ctx, googleCalendar, googleEventsPath(calendar), maps.Clone(window), "items", googleOnce(func(id string, e map[string]any) error {
			if e["status"] == "cancelled" {
				return nil
			}
			row, people := googleEvent(calendar, id, e)
			if events != nil {
				if err := events.Write(row); err != nil {
					return err
				}
			}
			if attendees == nil {
				return nil
			}
			for _, person := range people {
				if err := attendees.Write(person); err != nil {
					return err
				}
			}
			return nil
		}))
		if err != nil && !errors.Is(err, errNoAccess) {
			return err
		}
	}
	return nil
}

// calendarList lists the user's calendar list, passing each calendar to
// each, and returns their ids.
func (c *googleClient) calendarList(ctx context.Context, each func(id string, cal map[string]any) error) ([]string, error) {
	var calendars []string
	_, err := c.pages(ctx, googleCalendar, "/calendar/v3/users/me/calendarList", url.Values{"maxResults": {"250"}}, "items",
		googleOnce(func(id string, cal map[string]any) error {
			calendars = append(calendars, id)
			return each(id, cal)
		}))
	return calendars, err
}

// googleWindow is the window of events a read keeps, as of now: from days
// ago to googleFutureDays ahead.
func googleWindow(now time.Time, days int) (from, to time.Time) {
	now = now.UTC().Truncate(time.Second)
	return now.AddDate(0, 0, -days), now.AddDate(0, 0, googleFutureDays)
}

// googleEventsPath is the path of a calendar's events.
func googleEventsPath(calendar string) string {
	return "/calendar/v3/calendars/" + url.PathEscape(calendar) + "/events"
}

// googleEvent is a listed event's calendar_events row and its
// event_attendees rows: each person it invites once by email, a room or
// other resource being no person. An event whose attendees Google left out
// says so (attendees_omitted).
func googleEvent(calendar, id string, e map[string]any) (map[string]any, []map[string]any) {
	eventID := calendar + ":" + id
	var people []map[string]any
	seen := map[string]bool{}
	list, _ := e["attendees"].([]any)
	for _, a := range list {
		person, _ := a.(map[string]any)
		email, _ := googleEmail(person["email"]).(string)
		if email == "" || person["resource"] == true || seen[email] {
			continue
		}
		seen[email] = true
		people = append(people, map[string]any{
			"event_id": eventID, "email": email, "display_name": person["displayName"], "response_status": person["responseStatus"],
			"optional": person["optional"] == true, "organizer": person["organizer"] == true, "is_self": person["self"] == true,
		})
	}
	start, _ := e["start"].(map[string]any)
	end, _ := e["end"].(map[string]any)
	// An all-day event has dates, kept as they are; any other has times.
	at := func(when map[string]any) any {
		if date, ok := when["date"].(string); ok {
			return date
		}
		return googleTime(when["dateTime"])
	}
	_, allDay := start["date"].(string)
	organizer, _ := e["organizer"].(map[string]any)
	creator, _ := e["creator"].(map[string]any)
	return map[string]any{
		"event_id": eventID, "calendar_id": calendar, "ical_uid": e["iCalUID"], "summary": e["summary"],
		"description": e["description"], "location": e["location"], "status": e["status"],
		"start_at": at(start), "end_at": at(end), "all_day": allDay,
		"organizer_email": googleEmail(organizer["email"]), "creator_email": googleEmail(creator["email"]),
		"recurring_event_id": e["recurringEventId"], "html_link": e["htmlLink"],
		"created_at": googleTime(e["created"]), "updated_at": googleTime(e["updated"]), "attendee_count": len(people),
		"attendees_omitted": e["attendeesOmitted"] == true,
	}, people
}

// firstOf is the first item of a JSON list; nil for none.
func firstOf(v any) any {
	list, _ := v.([]any)
	if len(list) == 0 {
		return nil
	}
	return list[0]
}

// googleEmail is an email as rows hold it, in lower case, so tables join on
// it; nil for none.
func googleEmail(v any) any {
	email, _ := v.(string)
	if email = strings.ToLower(strings.TrimSpace(email)); email == "" {
		return nil
	}
	return email
}

// googleTime is a time Google gives in RFC 3339, in UTC to the second; nil
// for none.
func googleTime(v any) any {
	s, _ := v.(string)
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}
