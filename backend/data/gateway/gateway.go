// Package gateway holds the rules of what a customer's Helix Gateway pushes to
// a SharePoint Server connection (connector kind sharepoint_server; the
// protocol is plans/SHAREPOINT_SERVER_PUSH.md): batches of documents,
// tombstones, and audience snapshots in parts. It is pure: it decodes and
// checks the bodies the foundry-events door forwards, and assembles a
// snapshot from its parts. The API applies a write under the connection's
// row lock (store), and the sharepoint_server kind reads what was stored.
package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

const (
	// MaxBatchDocuments is the most documents one upsert holds.
	MaxBatchDocuments = 100
	// MaxDeleteIDs is the most external ids one delete names.
	MaxDeleteIDs = 1000
	// MaxAudienceParts is the most parts a snapshot is sent in.
	MaxAudienceParts = 16
	// MaxPeople is the most people a snapshot lists.
	MaxPeople = 100_000
	// MaxItems is the most items a snapshot lists: a reader holds at most
	// access.MaxHeldItems of one source, and a connection holds at most
	// 1,000 documents, so no more scopes matter.
	MaxItems = access.MaxHeldItems
	// MaxURLBytes is the longest source URL kept, as connector documents keep theirs.
	MaxURLBytes = 2048
	// Retention is how long a write's client token answers its replays.
	Retention = 7 * 24 * time.Hour
	// MaxSnapshotBytes is the most a complete snapshot holds as JSON: it is
	// stored in one MEDIUMBLOB (16 MiB), with room to spare.
	MaxSnapshotBytes = 15 << 20
)

// Limits are what a connection holds and one document carries, from the
// deployment's foundry.documents: MaxDocuments is max_per_stream (the live
// documents a connection keeps), MaxTextBytes max_bytes (one document's
// Markdown).
type Limits struct {
	MaxDocuments int
	MaxTextBytes int
}

// Document is one document the gateway pushed: its farm file's metadata,
// the permission scope it inherits from (Item) and its Markdown.
type Document struct {
	ExternalID string    `json:"external_id"`
	Version    string    `json:"version"`
	Library    string    `json:"library"`
	Title      string    `json:"title"`
	URL        string    `json:"url,omitempty"`
	ModifiedAt time.Time `json:"modified_at"`
	Item       string    `json:"item"`
	Text       string    `json:"text"`
}

// SHA256 is the hex digest of the document's text, which a write compares
// with what the connection holds without reading its text back.
func (d Document) SHA256() string {
	sum := sha256.Sum256([]byte(d.Text))
	return hex.EncodeToString(sum[:])
}

// Upsert is a checked batch of documents, each external id once.
type Upsert struct {
	ClientToken string
	Documents   []Document
}

// Delete is a checked batch of tombstones, each external id once.
type Delete struct {
	ClientToken string
	ExternalIDs []string
}

// Person is one of the farm's accounts.
type Person struct {
	Email string `json:"email"`
	Guest bool   `json:"guest,omitempty"`
}

// Item is one permission scope and who it is shared with: Everyone, or the
// Members it lists by email.
type Item struct {
	ID       string   `json:"id"`
	Everyone bool     `json:"everyone,omitempty"`
	Members  []string `json:"members,omitempty"`
}

// AudiencePart is one checked part of a snapshot.
type AudiencePart struct {
	ClientToken string
	Generation  int64
	Part, Parts int
	People      []Person
	Items       []Item
}

// Snapshot is a complete audience snapshot: every person once, every item
// once, each member one of People. Emails are trimmed and lowercased.
type Snapshot struct {
	Generation int64    `json:"generation"`
	People     []Person `json:"people"`
	Items      []Item   `json:"items"`
}

// Refusal is a body the protocol refuses, worded for the gateway's operator.
type Refusal struct{ Message string }

func (r *Refusal) Error() string { return r.Message }

func refuse(format string, args ...any) error { return &Refusal{Message: fmt.Sprintf(format, args...)} }

// Request is the hex SHA-256 of a write's body as sent, which a replay of
// its client token must match.
func Request(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// decode reads body into v, refusing unknown fields and anything after it.
func decode(body []byte, v any, what string) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return refuse("the body is not %s: %v", what, err)
	}
	if dec.More() {
		return refuse("the body holds more than %s", what)
	}
	return nil
}

// ValidClientToken is 16 to 64 printable ASCII characters with no space,
// as an API source's send takes.
func ValidClientToken(token string) bool { return len(token) >= 16 && printable(token, 64, false) }

// printable is 1 to max bytes of printable ASCII, a space only when space.
func printable(s string, max int, space bool) bool {
	if s == "" || len(s) > max {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r > '~' || r < ' ' || r == ' ' && !space })
}

// name is 1 to 255 characters of UTF-8 with no control character and no
// space around them.
func name(s string) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 255 && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, unicode.IsControl)
}

// ParseUpsert checks an upsert's body: a client token, 1 to
// MaxBatchDocuments documents, each external id once, each document by
// checkDocument. A refusal names the first document it refuses, from 1.
func ParseUpsert(body []byte, limits Limits) (Upsert, error) {
	var req struct {
		ClientToken string     `json:"client_token"`
		Documents   []Document `json:"documents"`
	}
	if err := decode(body, &req, `{"client_token", "documents"}`); err != nil {
		return Upsert{}, err
	}
	if !ValidClientToken(req.ClientToken) {
		return Upsert{}, errClientToken
	}
	if n := len(req.Documents); n == 0 || n > MaxBatchDocuments {
		return Upsert{}, refuse("an upsert holds 1 to %d documents; this one holds %d", MaxBatchDocuments, n)
	}
	seen := map[string]bool{}
	for i, d := range req.Documents {
		if err := checkDocument(d, limits); err != nil {
			return Upsert{}, refuse("documents[%d] (%q): %v", i, d.ExternalID, err)
		}
		if seen[d.ExternalID] {
			return Upsert{}, refuse("documents[%d]: external_id %q is in the batch twice", i, d.ExternalID)
		}
		seen[d.ExternalID] = true
		req.Documents[i].ModifiedAt = d.ModifiedAt.UTC()
		if u, err := url.Parse(d.URL); d.URL != "" && (err != nil || u.Scheme != "https" || u.Host == "" || len(d.URL) > MaxURLBytes) {
			req.Documents[i].URL = "" // stored as none, as a connector document's
		}
	}
	return Upsert{ClientToken: req.ClientToken, Documents: req.Documents}, nil
}

// checkDocument is every rule one pushed document keeps but its URL's, which
// is dropped rather than refused.
func checkDocument(d Document, limits Limits) error {
	switch {
	case !printable(d.ExternalID, 255, false):
		return refuse("external_id must be 1 to 255 printable ASCII characters with no space")
	case !printable(d.Version, 128, true):
		return refuse("version must be 1 to 128 printable ASCII characters")
	case !name(d.Library):
		return refuse("library must be 1 to 255 characters, with no control character or space around them")
	case !name(d.Title):
		return refuse("title must be 1 to 255 characters, with no control character or space around them")
	case d.ModifiedAt.IsZero() || d.ModifiedAt.Year() < 1000 || d.ModifiedAt.Year() > 9999:
		return refuse("modified_at must be an RFC 3339 time in the years 1000 to 9999")
	case !printable(d.Item, 255, false):
		return refuse("item must be 1 to 255 printable ASCII characters with no space: the permission scope the file inherits from")
	case d.Text == "":
		return refuse("text is empty: send the file's Markdown")
	case len(d.Text) > limits.MaxTextBytes:
		return refuse("text is %d bytes; a document holds at most %d", len(d.Text), limits.MaxTextBytes)
	}
	// encoding/json replaces invalid UTF-8 with U+FFFD, so text is valid.
	return nil
}

var errClientToken = refuse("client_token must be 16 to 64 printable ASCII characters with no spaces: a new random value, such as a UUID, for each request")

// ParseDelete checks a delete's body: a client token and 1 to MaxDeleteIDs
// external ids, each valid and named once.
func ParseDelete(body []byte) (Delete, error) {
	var req struct {
		ClientToken string   `json:"client_token"`
		ExternalIDs []string `json:"external_ids"`
	}
	if err := decode(body, &req, `{"client_token", "external_ids"}`); err != nil {
		return Delete{}, err
	}
	if !ValidClientToken(req.ClientToken) {
		return Delete{}, errClientToken
	}
	if n := len(req.ExternalIDs); n == 0 || n > MaxDeleteIDs {
		return Delete{}, refuse("a delete names 1 to %d external ids; this one names %d", MaxDeleteIDs, n)
	}
	seen := map[string]bool{}
	for i, id := range req.ExternalIDs {
		switch {
		case !printable(id, 255, false):
			return Delete{}, refuse("external_ids[%d] must be 1 to 255 printable ASCII characters with no space", i)
		case seen[id]:
			return Delete{}, refuse("external_ids[%d]: %q is named twice", i, id)
		}
		seen[id] = true
	}
	return Delete{ClientToken: req.ClientToken, ExternalIDs: req.ExternalIDs}, nil
}

// ParseAudiencePart checks one part of a snapshot: a client token, a
// positive generation, part 1 to parts of 1 to MaxAudienceParts, valid
// emails (lowercased), items of valid ids, each everyone or members and
// not both, within the snapshot's caps on its own. What needs every part
// (repeats across parts, members among people) is Assemble's.
func ParseAudiencePart(body []byte) (AudiencePart, error) {
	var req struct {
		ClientToken string   `json:"client_token"`
		Generation  int64    `json:"generation"`
		Part        int      `json:"part"`
		Parts       int      `json:"parts"`
		People      []Person `json:"people"`
		Items       []Item   `json:"items"`
	}
	if err := decode(body, &req, `{"client_token", "generation", "part", "parts", "people", "items"}`); err != nil {
		return AudiencePart{}, err
	}
	switch {
	case !ValidClientToken(req.ClientToken):
		return AudiencePart{}, errClientToken
	case req.Generation < 1:
		return AudiencePart{}, refuse("generation must be a positive number the gateway raises for each snapshot")
	case req.Parts < 1 || req.Parts > MaxAudienceParts || req.Part < 1 || req.Part > req.Parts:
		return AudiencePart{}, refuse("part must be 1 to parts, and parts 1 to %d", MaxAudienceParts)
	case len(req.People) > MaxPeople:
		return AudiencePart{}, refuse("a snapshot lists at most %d people", MaxPeople)
	case len(req.Items) > MaxItems:
		return AudiencePart{}, refuse("a snapshot lists at most %d items", MaxItems)
	}
	for i, p := range req.People {
		email, ok := Email(p.Email)
		if !ok {
			return AudiencePart{}, refuse("people[%d]: %q is not an email address", i, p.Email)
		}
		req.People[i].Email = email
	}
	for i, item := range req.Items {
		switch {
		case !printable(item.ID, 255, false):
			return AudiencePart{}, refuse("items[%d]: id must be 1 to 255 printable ASCII characters with no space", i)
		case item.Everyone && len(item.Members) > 0:
			return AudiencePart{}, refuse("items[%d] (%q): an item is shared with everyone or lists its members, not both", i, item.ID)
		case len(item.Members) > MaxPeople:
			return AudiencePart{}, refuse("items[%d] (%q): an item lists at most %d members", i, item.ID, MaxPeople)
		}
		for j, m := range item.Members {
			email, ok := Email(m)
			if !ok {
				return AudiencePart{}, refuse("items[%d].members[%d]: %q is not an email address", i, j, m)
			}
			req.Items[i].Members[j] = email
		}
	}
	return AudiencePart{ClientToken: req.ClientToken, Generation: req.Generation, Part: req.Part, Parts: req.Parts,
		People: req.People, Items: req.Items}, nil
}

// Email is raw trimmed and lowercased, as people are matched
// (connector.ParseEmail): false for no local part and domain around one @,
// white space, or over 320 bytes.
func Email(raw string) (string, bool) {
	address := strings.ToLower(strings.TrimSpace(raw))
	local, domain, found := strings.Cut(address, "@")
	if !found || local == "" || domain == "" || strings.ContainsAny(address, " \t\r\n") || len(address) > 320 {
		return "", false
	}
	return address, true
}

// Assemble joins a generation's parts, one of each number from 1 to its
// parts, into its snapshot: a person listed in several parts once (a guest
// in any is a guest), each item in one part only, every member one of the
// people, within MaxPeople and MaxItems in all. Members are sorted and
// unique.
func Assemble(parts []AudiencePart) (Snapshot, error) {
	if len(parts) == 0 {
		return Snapshot{}, refuse("a snapshot needs its parts")
	}
	slices.SortFunc(parts, func(a, b AudiencePart) int { return a.Part - b.Part })
	snap := Snapshot{Generation: parts[0].Generation}
	people := map[string]int{}
	items := map[string]bool{}
	for i, p := range parts {
		if p.Generation != snap.Generation || p.Part != i+1 || p.Parts != len(parts) {
			return Snapshot{}, refuse("snapshot %d's parts must be numbered 1 to %d, each once", snap.Generation, len(parts))
		}
		for _, person := range p.People {
			if at, ok := people[person.Email]; ok {
				snap.People[at].Guest = snap.People[at].Guest || person.Guest
				continue
			}
			people[person.Email] = len(snap.People)
			snap.People = append(snap.People, person)
		}
		for _, item := range p.Items {
			if items[item.ID] {
				return Snapshot{}, refuse("snapshot %d lists item %q twice", snap.Generation, item.ID)
			}
			items[item.ID] = true
			slices.Sort(item.Members)
			item.Members = slices.Compact(item.Members)
			snap.Items = append(snap.Items, item)
		}
	}
	if len(snap.People) > MaxPeople || len(snap.Items) > MaxItems {
		return Snapshot{}, refuse("snapshot %d lists %d people and %d items; a snapshot lists at most %d and %d",
			snap.Generation, len(snap.People), len(snap.Items), MaxPeople, MaxItems)
	}
	for _, item := range snap.Items {
		for _, m := range item.Members {
			if _, ok := people[m]; !ok {
				return Snapshot{}, refuse("snapshot %d: item %q lists %s, who is not among its people", snap.Generation, item.ID, m)
			}
		}
	}
	return snap, nil
}

// EncodeSnapshot is snap as stored: its JSON, refused past MaxSnapshotBytes.
func EncodeSnapshot(snap Snapshot) ([]byte, error) {
	raw, err := json.Marshal(snap)
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxSnapshotBytes {
		return nil, refuse("snapshot %d is %d bytes as JSON; a snapshot holds at most %d: list members once per item, and only the scopes the documents name",
			snap.Generation, len(raw), MaxSnapshotBytes)
	}
	return raw, nil
}
