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
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	xhtml "golang.org/x/net/html"
	"golang.org/x/time/rate"

	"github.com/helixdb/helix-foundry/backend/config"
)

// The hubspot kind reads a HubSpot account with a service key or a private
// app's access token (or, signed in, an OAuth token): its CRM objects
// (contacts, companies, deals, tickets, tasks, products, line items, quotes
// and each custom object), the associations between them, its owners and
// its deal and ticket pipelines, and its notes, emails, calls and meetings,
// each also a Markdown document, as far as the token's scopes allow.
//
// Objects and associations are followed by their last-modified date
// (hubspot_changes.go); owners and pipelines, which are small, are read in
// full on every sync.
var (
	_ PassKind     = (*hubspotKind)(nil)
	_ ChangeReader = (*hubspotKind)(nil)
	_ Identifier   = (*hubspotKind)(nil)
)

// hubspotVersion is the dated version of HubSpot's APIs every path names.
const hubspotVersion = "2026-09"

// hubspotSearchPage is the records a search page asks for (HubSpot's
// most). The live test lowers it to page a small account by key.
var hubspotSearchPage = 200

const (
	// hubspotListPage is the records a list page asks for (HubSpot's most)
	// and hubspotBatch the records a batch read asks for (its most).
	hubspotListPage = 100
	hubspotBatch    = 100
	// hubspotAssociationBatch is the records a batch read of associations
	// asks about (its most).
	hubspotAssociationBatch = 1000
	// hubspotPreviewRows are the rows a test shows of each object's table.
	hubspotPreviewRows = 5
	// hubspotRelated is the records of each type a document names.
	hubspotRelated = 10
)

// hubspotPace and hubspotSearchPace space one read's requests, and its
// searches besides: HubSpot allows a private app or service key 100
// requests in 10 seconds on its lowest tier (an OAuth app 110), and every
// app of an account 5 searches a second together. hubspotPace is where a
// read starts: once an answer says the token's own limit, the read goes at
// hubspotHeadroom of it (hubspotPaceOf). Tests lift them.
var (
	hubspotPace       = rate.Limit(9)
	hubspotSearchPace = rate.Limit(4)
)

// hubspotHeadroom is the share of the token's limit a read takes, leaving
// the rest to the account's other integrations on the same app.
const hubspotHeadroom = 0.9

// hubspotTokenRE is a service key's or private app's access token:
// pat-, its region (na1, eu1), then a UUID.
var hubspotTokenRE = regexp.MustCompile(`^pat-[a-z]{2}[0-9]-[0-9A-Za-z-]{36}$`)

// hubspotUIDomainRE is the host an account's pages are on (app.hubspot.com,
// app-eu1.hubspot.com).
var hubspotUIDomainRE = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)*\.hubspot\.com$`)

// hubspotObject is a CRM object and its table: one row per record.
type hubspotObject struct {
	// table is its table's name; api its name in paths (a custom
	// object's is its type id); typeID its object type id, as record
	// pages' paths name it.
	table, api, typeID string
	// singular names it in its association tables and their columns.
	singular string
	// scope is the read scope it needs; modified the property holding a
	// record's last change.
	scope, modified string
	// names are the properties that name one of its records.
	names []string
}

// hubspotObjects are the objects every account may have, in their tables'
// order. Contacts keep their last change in lastmodifieddate, the rest in
// hs_lastmodifieddate. HubSpot reads tasks, notes, calls and meetings with
// the contacts' scope, and emails with sales-email-read besides.
var hubspotObjects = []hubspotObject{
	{table: "contacts", api: "contacts", typeID: "0-1", singular: "contact", scope: "crm.objects.contacts.read",
		modified: "lastmodifieddate", names: []string{"firstname", "lastname", "email"}},
	{table: "companies", api: "companies", typeID: "0-2", singular: "company", scope: "crm.objects.companies.read",
		modified: "hs_lastmodifieddate", names: []string{"name", "domain"}},
	{table: "deals", api: "deals", typeID: "0-3", singular: "deal", scope: "crm.objects.deals.read",
		modified: "hs_lastmodifieddate", names: []string{"dealname"}},
	{table: "tickets", api: "tickets", typeID: "0-5", singular: "ticket", scope: "crm.objects.tickets.read",
		modified: "hs_lastmodifieddate", names: []string{"subject"}},
	{table: "tasks", api: "tasks", typeID: "0-27", singular: "task", scope: "crm.objects.contacts.read",
		modified: "hs_lastmodifieddate", names: []string{"hs_task_subject"}},
	{table: "notes", api: "notes", typeID: "0-46", singular: "note", scope: "crm.objects.contacts.read", modified: "hs_lastmodifieddate"},
	{table: "emails", api: "emails", typeID: "0-49", singular: "email", scope: "sales-email-read", modified: "hs_lastmodifieddate"},
	{table: "calls", api: "calls", typeID: "0-48", singular: "call", scope: "crm.objects.contacts.read", modified: "hs_lastmodifieddate"},
	{table: "meetings", api: "meetings", typeID: "0-47", singular: "meeting", scope: "crm.objects.contacts.read", modified: "hs_lastmodifieddate"},
	{table: "products", api: "products", typeID: "0-7", singular: "product", scope: "crm.objects.products.read",
		modified: "hs_lastmodifieddate", names: []string{"name"}},
	{table: "line_items", api: "line_items", typeID: "0-8", singular: "line_item", scope: "crm.objects.line_items.read",
		modified: "hs_lastmodifieddate", names: []string{"name"}},
	{table: "quotes", api: "quotes", typeID: "0-14", singular: "quote", scope: "crm.objects.quotes.read",
		modified: "hs_lastmodifieddate", names: []string{"hs_title"}},
}

// hubspotFixedObject is the object of a fixed table, by name.
func hubspotFixedObject(table string) (hubspotObject, bool) {
	i := slices.IndexFunc(hubspotObjects, func(o hubspotObject) bool { return o.table == table })
	if i < 0 {
		return hubspotObject{}, false
	}
	return hubspotObjects[i], true
}

// hubspotPairs are the associations every account may have, from the
// first object's records to the second's; each also has the activities'.
var hubspotPairs = func() [][2]string {
	pairs := [][2]string{{"contacts", "companies"}, {"deals", "contacts"}, {"deals", "companies"}, {"tickets", "contacts"},
		{"tickets", "companies"}, {"tickets", "deals"}, {"deals", "line_items"}, {"quotes", "deals"}, {"quotes", "line_items"},
		{"quotes", "contacts"}, {"quotes", "companies"}, {"companies", "companies"}}
	for _, from := range []string{"tasks", "notes", "emails", "calls", "meetings"} {
		for _, to := range []string{"contacts", "companies", "deals", "tickets"} {
			pairs = append(pairs, [2]string{from, to})
		}
	}
	return pairs
}()

// hubspotPair is an association's table: a row per associated pair of
// records and association type.
type hubspotPair struct {
	table          string
	from, to       hubspotObject
	fromCol, toCol string
}

// newHubSpotPair is the association table of from's records to to's: its
// columns are named by their objects' singulars, the second prefixed
// associated_ when both singulars are one (a company's companies, or a
// custom object whose singular is another's).
func newHubSpotPair(from, to hubspotObject) hubspotPair {
	p := hubspotPair{table: from.singular + "_" + to.table, from: from, to: to,
		fromCol: from.singular + "_id", toCol: to.singular + "_id"}
	if from.singular == to.singular {
		p.toCol = "associated_" + to.singular + "_id"
	}
	return p
}

// columns are an association's: its records, its type's id and category,
// and its label. A type id is unique only within its category: HubSpot
// numbers an account's own labels (USER_DEFINED) from 1, so one may share
// its id with one of HubSpot's types (HUBSPOT_DEFINED) on the same pair,
// and the key holds both.
func (p hubspotPair) columns() []Column {
	return []Column{{Name: p.fromCol, Type: "string"}, {Name: p.toCol, Type: "string"}, {Name: "type_id", Type: "number"},
		{Name: "category", Type: "string"}, {Name: "label", Type: "string", Nullable: true}}
}

// key is an association table's primary key.
func (p hubspotPair) key() []string { return []string{p.fromCol, p.toCol, "category", "type_id"} }

// The fixed tables' columns, and those every object's table starts with
// before a column per property. Times are as HubSpot gives them, ISO 8601
// in UTC.
var (
	hubspotRecordColumns = []Column{{Name: "id", Type: "string"}, {Name: "created_at", Type: "string", Nullable: true},
		{Name: "updated_at", Type: "string", Nullable: true}}
	hubspotOwnerColumns = []Column{{Name: "id", Type: "string"}, {Name: "email", Type: "string", Nullable: true},
		{Name: "first_name", Type: "string", Nullable: true}, {Name: "last_name", Type: "string", Nullable: true},
		{Name: "user_id", Type: "number", Nullable: true}, {Name: "archived", Type: "boolean"}, {Name: "teams", Nullable: true},
		{Name: "created_at", Type: "string", Nullable: true}, {Name: "updated_at", Type: "string", Nullable: true}}
	hubspotPipelineColumns = []Column{{Name: "object_type", Type: "string"}, {Name: "pipeline_id", Type: "string"},
		{Name: "label", Type: "string", Nullable: true}, {Name: "display_order", Type: "number", Nullable: true},
		{Name: "archived", Type: "boolean"}, {Name: "created_at", Type: "string", Nullable: true},
		{Name: "updated_at", Type: "string", Nullable: true}}
	hubspotStageColumns = []Column{{Name: "object_type", Type: "string"}, {Name: "pipeline_id", Type: "string"},
		{Name: "stage_id", Type: "string"}, {Name: "label", Type: "string", Nullable: true},
		{Name: "display_order", Type: "number", Nullable: true}, {Name: "probability", Type: "number", Nullable: true},
		{Name: "is_closed", Type: "boolean", Nullable: true}, {Name: "ticket_state", Type: "string", Nullable: true},
		{Name: "archived", Type: "boolean"}}
)

// hubspotPipelineObjects are the objects whose pipelines are read.
var hubspotPipelineObjects = []string{"deals", "tickets"}

// hubspotStream is an activity's documents: the properties its document
// reads, and how it is titled, described and given its body.
type hubspotStream struct {
	Stream
	props   []string
	title   func(p hubspotProps) string
	details func(p hubspotProps) [][2]string
	body    func(p hubspotProps) string
}

// hubspotProps are a record's properties, as HubSpot gives them.
type hubspotProps map[string]string

// md is property name's HTML as Markdown.
func (p hubspotProps) md(name string) string {
	if strings.TrimSpace(p[name]) == "" {
		return ""
	}
	return m365TeamsMarkdown(m365Body{ContentType: "html", Content: p[name]})
}

// hubspotBlocks are the elements that start a line of a note's text.
var hubspotBlocks = map[string]bool{"address": true, "article": true, "blockquote": true, "br": true, "dd": true, "div": true,
	"dl": true, "dt": true, "footer": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"header": true, "hr": true, "li": true, "ol": true, "p": true, "pre": true, "section": true, "table": true, "td": true,
	"th": true, "tr": true, "ul": true}

// hubspotLines writes the text under n to b, each block on lines of its
// own, leaving out scripts and styles: a note's title is its first line of
// text, never its Markdown, so no mark of emphasis, link or escape reaches
// the document's name.
func hubspotLines(n *xhtml.Node, b *strings.Builder) {
	switch {
	case n.Type == xhtml.TextNode:
		b.WriteString(n.Data)
		return
	case n.Type == xhtml.ElementNode && (n.Data == "script" || n.Data == "style"):
		return
	}
	block := n.Type == xhtml.ElementNode && hubspotBlocks[n.Data]
	if block {
		b.WriteByte('\n')
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		hubspotLines(c, b)
	}
	if block {
		b.WriteByte('\n')
	}
}

// hubspotWords is a value of HubSpot's (INBOUND, NO_ANSWER) in words.
func hubspotWords(v string) string {
	v = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(v), "_", " "))
	if v == "" {
		return ""
	}
	return strings.ToUpper(v[:1]) + v[1:]
}

// hubspotEmailDirections are an email's directions in words.
var hubspotEmailDirections = map[string]string{"EMAIL": "Sent", "INCOMING_EMAIL": "Received", "FORWARDED_EMAIL": "Forwarded"}

// hubspotStreams are the activities' documents, in their fixed order. The
// names and titles are stored: never rename one.
var hubspotStreams = []hubspotStream{
	{Stream: Stream{Name: "notes", Table: "notes", Title: "Notes", Format: Markdown,
		Description: "Notes logged in HubSpot on its records, one document each: a heading from the note's first line, when " +
			"it was logged, its owner and the contacts, companies, deals and tickets it is on, then its body. The notes " +
			"table holds each note's properties, and note_contacts, note_companies, note_deals and note_tickets its records."},
		props: []string{"hs_note_body"},
		title: func(p hubspotProps) string {
			doc, err := xhtml.Parse(strings.NewReader(p["hs_note_body"]))
			if err != nil {
				return "Note" // the parser fails only on a failing reader
			}
			var b strings.Builder
			hubspotLines(doc, &b)
			for line := range strings.Lines(b.String()) {
				if words := strings.Fields(line); len(words) > 0 {
					return strings.Join(words, " ")
				}
			}
			return "Note"
		},
		details: func(hubspotProps) [][2]string { return nil },
		body:    func(p hubspotProps) string { return p.md("hs_note_body") }},
	{Stream: Stream{Name: "emails", Table: "emails", Title: "Emails", Format: Markdown,
		Description: "Emails logged in HubSpot, one document each: the subject as a heading, when it was sent, its owner, " +
			"direction, status, sender and recipients, and the contacts, companies, deals and tickets it is on, then its " +
			"text. The emails table holds each email's properties, and email_contacts, email_companies, email_deals and " +
			"email_tickets its records."},
		props: []string{"hs_email_subject", "hs_email_text", "hs_email_html", "hs_email_direction", "hs_email_status",
			"hs_email_from_email", "hs_email_from_firstname", "hs_email_from_lastname", "hs_email_to_email", "hs_email_cc_email"},
		title: func(p hubspotProps) string { return cmp.Or(strings.TrimSpace(p["hs_email_subject"]), "Email") },
		details: func(p hubspotProps) [][2]string {
			from := strings.TrimSpace(p["hs_email_from_firstname"] + " " + p["hs_email_from_lastname"])
			if email := strings.TrimSpace(p["hs_email_from_email"]); email != "" {
				from = strings.TrimSpace(from + " <" + email + ">")
			}
			return [][2]string{{"Direction", hubspotEmailDirections[p["hs_email_direction"]]},
				{"Status", hubspotWords(p["hs_email_status"])}, {"From", from},
				{"To", strings.Join(hubspotSplit(p["hs_email_to_email"]), ", ")},
				{"Cc", strings.Join(hubspotSplit(p["hs_email_cc_email"]), ", ")}}
		},
		body: func(p hubspotProps) string {
			return cmp.Or(strings.TrimSpace(strings.ReplaceAll(p["hs_email_text"], "\r\n", "\n")), p.md("hs_email_html"))
		}},
	{Stream: Stream{Name: "calls", Table: "calls", Title: "Calls", Format: Markdown,
		Description: "Calls logged in HubSpot, one document each: the call's title as a heading, when it was, its owner, " +
			"direction, status, length and numbers, and the contacts, companies, deals and tickets it is on, then its " +
			"notes. The calls table holds each call's properties, and call_contacts, call_companies, call_deals and " +
			"call_tickets its records."},
		props: []string{"hs_call_title", "hs_call_body", "hs_call_direction", "hs_call_status", "hs_call_duration",
			"hs_call_from_number", "hs_call_to_number", "hs_call_recording_url"},
		title: func(p hubspotProps) string { return cmp.Or(strings.TrimSpace(p["hs_call_title"]), "Call") },
		details: func(p hubspotProps) [][2]string {
			var length string
			if ms, err := strconv.ParseFloat(strings.TrimSpace(p["hs_call_duration"]), 64); err == nil && ms > 0 {
				s := int64(ms / 1000)
				length = fmt.Sprintf("%d:%02d", s/60, s%60)
				if s >= 3600 {
					length = fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
				}
			}
			recording := strings.TrimSpace(p["hs_call_recording_url"])
			if !strings.HasPrefix(recording, "https://") {
				recording = ""
			}
			return [][2]string{{"Direction", hubspotWords(p["hs_call_direction"])}, {"Status", hubspotWords(p["hs_call_status"])},
				{"Length", length}, {"From", strings.TrimSpace(p["hs_call_from_number"])},
				{"To", strings.TrimSpace(p["hs_call_to_number"])}, {"Recording", recording}}
		},
		body: func(p hubspotProps) string { return p.md("hs_call_body") }},
	{Stream: Stream{Name: "meetings", Table: "meetings", Title: "Meetings", Format: Markdown,
		Description: "Meetings logged in HubSpot, one document each: the meeting's title as a heading, when it was, its " +
			"owner, start, end, location and outcome, and the contacts, companies, deals and tickets it is on, then its " +
			"description and internal notes. The meetings table holds each meeting's properties, and meeting_contacts, " +
			"meeting_companies, meeting_deals and meeting_tickets its records."},
		props: []string{"hs_meeting_title", "hs_meeting_body", "hs_internal_meeting_notes", "hs_meeting_start_time",
			"hs_meeting_end_time", "hs_meeting_location", "hs_meeting_outcome"},
		title: func(p hubspotProps) string { return cmp.Or(strings.TrimSpace(p["hs_meeting_title"]), "Meeting") },
		details: func(p hubspotProps) [][2]string {
			return [][2]string{{"Start", hubspotWhen(p["hs_meeting_start_time"])}, {"End", hubspotWhen(p["hs_meeting_end_time"])},
				{"Location", strings.TrimSpace(p["hs_meeting_location"])}, {"Outcome", hubspotWords(p["hs_meeting_outcome"])}}
		},
		body: func(p hubspotProps) string {
			body, notes := p.md("hs_meeting_body"), p.md("hs_internal_meeting_notes")
			if notes == "" {
				return body
			}
			return strings.TrimSpace(body + "\n\n## Internal notes\n\n" + notes)
		}},
}

// hubspotStreamOf is the stream on table, if one is.
func hubspotStreamOf(table string) (hubspotStream, bool) {
	i := slices.IndexFunc(hubspotStreams, func(s hubspotStream) bool { return s.Table == table })
	if i < 0 {
		return hubspotStream{}, false
	}
	return hubspotStreams[i], true
}

// hubspotTime is a time as HubSpot gives it, ISO 8601 or epoch
// milliseconds, or the zero time for none.
func hubspotTime(v string) time.Time {
	v = strings.TrimSpace(v)
	if ms, err := strconv.ParseInt(v, 10, 64); err == nil {
		return time.UnixMilli(ms).UTC()
	}
	t, _ := time.Parse(time.RFC3339Nano, v)
	return t.UTC()
}

// hubspotWhen is a time for a person, to the minute in UTC.
func hubspotWhen(v string) string {
	t := hubspotTime(v)
	if t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02 15:04 UTC")
}

type hubspotKind struct {
	base string
	http *http.Client
}

func (k *hubspotKind) Name() string        { return "hubspot" }
func (k *hubspotKind) DisplayName() string { return "HubSpot" }

// Prepare takes a service key or private app access token (pat-, its
// region, then a UUID) and no settings: the connector reads everything its
// scopes allow. A token the broker vended (an OAuth app's) has no format of
// ours to check.
func (k *hubspotKind) Prepare(src Source) (json.RawMessage, error) {
	if !src.SignIn && !hubspotTokenRE.MatchString(strings.TrimSpace(src.Secret)) {
		return nil, invalid("enter a HubSpot service key or private app access token (pat-…)")
	}
	if err := emptySettings(src.Settings); err != nil {
		return nil, err
	}
	return json.RawMessage(`{}`), nil
}

func (k *hubspotKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 0) }

// Identity is the account the token reads: its name, else its id (the
// portal id, or Hub ID), which identifies it.
func (k *hubspotKind) Identity(ctx context.Context, src Source) (string, string, error) {
	acct, err := k.client(src).account(ctx)
	if err != nil {
		return "", "", err
	}
	return cmp.Or(acct.name, "HubSpot account "+acct.portal), acct.portal, nil
}

// Streams are the four activities' documents, always.
func (k *hubspotKind) Streams(Source) []Stream {
	streams := make([]Stream, len(hubspotStreams))
	for i, s := range hubspotStreams {
		streams[i] = s.Stream
	}
	return streams
}

// Discover proves the token with the account's details, then lists each
// object's properties and asks for its first records (a test's preview), its
// owners and its pipelines. A table HubSpot refuses the token (403) is
// unavailable, naming the scope it lacks, and so is an association whose
// objects aren't both readable; custom objects are listed from their
// schemas, which only Enterprise accounts have.
func (k *hubspotKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	c := k.client(src)
	if _, err := c.account(ctx); err != nil {
		return Discovery{}, err
	}
	l, err := c.listing(ctx)
	if err != nil {
		return Discovery{}, err
	}
	var d Discovery
	add := func(t Table, why string) {
		if why != "" {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t.Name, Reason: why})
			return
		}
		d.Tables = append(d.Tables, t)
	}
	why := map[string]string{}
	tables := map[string]Table{}
	rows := 1
	if !src.ForSync {
		rows = hubspotPreviewRows
	}
	for _, o := range l.objects {
		t, reason, err := c.objectTable(ctx, o, rows)
		if err != nil {
			return Discovery{}, err
		}
		why[o.table], tables[o.table] = reason, t
	}
	ownersWhy, err := c.probe(ctx, "/crm/owners/"+hubspotVersion, "crm.objects.owners.read", url.Values{"limit": {"1"}})
	if err != nil {
		return Discovery{}, err
	}
	pipelinesWhy := ""
	for _, object := range hubspotPipelineObjects {
		w, err := c.probe(ctx, "/crm/pipelines/"+hubspotVersion+"/"+object, "crm.objects."+object+".read", nil)
		if err != nil {
			return Discovery{}, err
		}
		if w == "" {
			pipelinesWhy = ""
			break
		}
		pipelinesWhy = cmp.Or(pipelinesWhy, w)
	}
	ownerKey := func(t Table) Table {
		if ownersWhy == "" && slices.ContainsFunc(t.Columns, func(c Column) bool { return c.Name == "hubspot_owner_id" }) {
			t.ForeignKeys = append(t.ForeignKeys, foreignKey("hubspot_owner_id", "owners", "id"))
		}
		return t
	}
	for _, o := range l.objects {
		t := ownerKey(tables[o.table])
		if o.table == "line_items" && why["products"] == "" && slices.ContainsFunc(t.Columns, func(c Column) bool { return c.Name == "hs_product_id" }) {
			t.ForeignKeys = append(t.ForeignKeys, foreignKey("hs_product_id", "products", "id"))
		}
		add(t, why[o.table])
	}
	d.Unavailable = append(d.Unavailable, l.unavailable...)
	add(Table{Name: "owners", Columns: slices.Clone(hubspotOwnerColumns), PrimaryKey: []string{"id"}, Dense: true}, ownersWhy)
	add(Table{Name: "pipelines", Columns: slices.Clone(hubspotPipelineColumns), PrimaryKey: []string{"object_type", "pipeline_id"},
		Dense: true}, pipelinesWhy)
	add(Table{Name: "pipeline_stages", Columns: slices.Clone(hubspotStageColumns),
		PrimaryKey: []string{"object_type", "pipeline_id", "stage_id"}, Dense: true}, pipelinesWhy)
	for _, p := range l.pairs {
		reason := ""
		for _, end := range []string{p.from.table, p.to.table} {
			if reason == "" && why[end] != "" {
				reason = "the " + end + " table can't be read: " + why[end]
			}
		}
		add(Table{Name: p.table, Columns: p.columns(), PrimaryKey: p.key(), Dense: true,
			ForeignKeys: []ForeignKey{foreignKey(p.fromCol, p.from.table, "id"), foreignKey(p.toCol, p.to.table, "id")}}, reason)
	}
	if len(d.Tables) == 0 {
		return Discovery{}, refused(nil, "this HubSpot token has none of the read scopes Helix reads with; give it read access "+
			"to contacts, companies, deals or tickets in HubSpot, then test again")
	}
	return d, nil
}

// objectTable is o's table: its columns from its properties, and up to rows
// of its records as a preview when rows is above 1. Its reason is HubSpot
// refusing the token its properties or its records.
func (c *hubspotClient) objectTable(ctx context.Context, o hubspotObject, rows int) (Table, string, error) {
	t := Table{Name: o.table, Columns: slices.Clone(hubspotRecordColumns), PrimaryKey: []string{"id"}, Dense: true}
	var props struct {
		Results []struct {
			Name            string `json:"name"`
			Type            string `json:"type"`
			DataSensitivity string `json:"dataSensitivity"`
		} `json:"results"`
	}
	err := c.get(ctx, "/crm/properties/"+hubspotVersion+"/"+url.PathEscape(o.api), nil, &props)
	if denied := (*hubspotDenied)(nil); errors.As(err, &denied) {
		return t, denied.reason(o.scope), nil
	}
	if err != nil {
		return t, "", err
	}
	var columns []Column
	for _, p := range props.Results {
		// A sensitive property needs a scope of its own: it is left out.
		sensitive := p.DataSensitivity != "" && p.DataSensitivity != "non_sensitive" && p.DataSensitivity != "none"
		if p.Name == "" || sensitive || slices.ContainsFunc(hubspotRecordColumns, func(c Column) bool { return c.Name == p.Name }) {
			continue
		}
		column := Column{Name: p.Name, Type: "string", Nullable: true}
		switch p.Type {
		case "number":
			column.Type = "number"
		case "bool":
			column.Type = "boolean"
		}
		columns = append(columns, column)
	}
	slices.SortFunc(columns, func(a, b Column) int { return strings.Compare(a.Name, b.Name) })
	t.Columns = append(t.Columns, columns...)
	var ids []string
	err = c.list(ctx, o, false, rows, func(r hubspotRecord) error {
		if ids = append(ids, r.ID); len(ids) == rows {
			return errStopPaging
		}
		return nil
	})
	if denied := (*hubspotDenied)(nil); errors.As(err, &denied) {
		return t, denied.reason(o.scope), nil
	}
	if err != nil {
		return t, "", err
	}
	if rows > 1 && len(ids) > 0 {
		records, err := c.read(ctx, o, ids, hubspotPropNames(t.Columns))
		if err != nil {
			return t, "", err
		}
		for _, r := range records {
			row, err := json.Marshal(r.row(t.Columns))
			if err != nil {
				return t, "", err
			}
			t.Preview = append(t.Preview, row)
		}
	}
	return t, "", nil
}

// Sync and SyncDocuments read one table through SyncPass. The syncer
// reads a PassKind's tables in one pass and calls neither.
func (k *hubspotKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

func (k *hubspotKind) SyncDocuments(ctx context.Context, src Source, table Table, rows RowWriter, docs DocumentWriter) (Table, error) {
	written, err := k.SyncPass(ctx, src, []Table{table}, map[string]RowWriter{table.Name: rows}, docs)
	return written[0], err
}

// SyncPass reads each table in full: owners and pipelines from their lists,
// and each object's records listed once for its own table (their
// properties, and its stream's documents) and for every association table
// it is the from end of (their associations), so an activity is listed
// once, not once per table. A custom object's table is named only by the
// schemas, so one whose object is gone, or was renamed, is refused, and
// the sync's next Discover names it anew.
func (k *hubspotKind) SyncPass(ctx context.Context, src Source, tables []Table, rows map[string]RowWriter, docs DocumentWriter) ([]Table, error) {
	c := k.client(src)
	written := slices.Clone(tables)
	// reads are what each object's listing feeds, in the tables' order.
	type reads struct {
		object hubspotObject
		table  *Table
		pairs  []hubspotPair
	}
	var objects []*reads
	of := func(o hubspotObject) *reads {
		i := slices.IndexFunc(objects, func(r *reads) bool { return r.object.table == o.table })
		if i < 0 {
			objects = append(objects, &reads{object: o})
			i = len(objects) - 1
		}
		return objects[i]
	}
	for i, table := range tables {
		switch table.Name {
		case "owners", "pipelines", "pipeline_stages":
			continue
		}
		s, err := c.source(ctx, table.Name)
		if err != nil {
			return written, err
		}
		if s.pair != nil {
			r := of(s.pair.from)
			r.pairs = append(r.pairs, *s.pair)
		} else {
			of(*s.object).table = &written[i]
		}
	}
	for _, table := range tables {
		var err error
		switch table.Name {
		case "owners":
			err = c.owners(ctx, rows[table.Name].Write)
		case "pipelines", "pipeline_stages":
			err = c.pipelines(ctx, table.Name, rows[table.Name])
		}
		if err != nil {
			return written, err
		}
	}
	for _, r := range objects {
		if err := c.records(ctx, r.object, r.table, r.pairs, rows, docs); err != nil {
			return written, err
		}
	}
	return written, nil
}

// hubspotSource is what a table reads: an object's records or an
// association's pairs.
type hubspotSource struct {
	object *hubspotObject
	pair   *hubspotPair
}

// source is the object or association table reads: a fixed one's without
// a request, else one the schemas name.
func (c *hubspotClient) source(ctx context.Context, table string) (hubspotSource, error) {
	l := hubspotListing{objects: hubspotObjects}
	l.pairs = l.fixedPairs()
	if s, ok := l.source(table); ok {
		return s, nil
	}
	l, err := c.listing(ctx)
	if err != nil {
		return hubspotSource{}, err
	}
	if s, ok := l.source(table); ok {
		return s, nil
	}
	return hubspotSource{}, refused(nil, "the HubSpot object of table %s no longer exists in HubSpot, or was renamed; test the connection again", table)
}

// hubspotListing is the objects an account has, fixed and custom, and the
// associations between them; unavailable what of them it can't read.
type hubspotListing struct {
	objects     []hubspotObject
	pairs       []hubspotPair
	unavailable []Unavailable
}

func (l hubspotListing) source(table string) (hubspotSource, bool) {
	if i := slices.IndexFunc(l.objects, func(o hubspotObject) bool { return o.table == table }); i >= 0 {
		return hubspotSource{object: &l.objects[i]}, true
	}
	if i := slices.IndexFunc(l.pairs, func(p hubspotPair) bool { return p.table == table }); i >= 0 {
		return hubspotSource{pair: &l.pairs[i]}, true
	}
	return hubspotSource{}, false
}

func (l hubspotListing) fixedPairs() []hubspotPair {
	var pairs []hubspotPair
	for _, p := range hubspotPairs {
		from, _ := hubspotFixedObject(p[0])
		to, _ := hubspotFixedObject(p[1])
		pairs = append(pairs, newHubSpotPair(from, to))
	}
	return pairs
}

// listing reads the custom objects' schemas once, a table each, named by
// the object's name unless a fixed table, or another custom object's,
// already has it, and each one's associations to the objects listed, named
// the same way. A token HubSpot refuses the schemas (no scope, or an
// account without custom objects) lists the fixed objects alone.
func (c *hubspotClient) listing(ctx context.Context) (hubspotListing, error) {
	if c.listed != nil {
		return *c.listed, nil
	}
	l := hubspotListing{objects: slices.Clone(hubspotObjects)}
	l.pairs = l.fixedPairs()
	var schemas struct {
		Results []struct {
			ObjectTypeID string `json:"objectTypeId"`
			Name         string `json:"name"`
			Labels       struct {
				Singular string `json:"singular"`
			} `json:"labels"`
			PrimaryDisplayProperty string `json:"primaryDisplayProperty"`
			Archived               bool   `json:"archived"`
			Associations           []struct {
				FromObjectTypeID string `json:"fromObjectTypeId"`
				ToObjectTypeID   string `json:"toObjectTypeId"`
			} `json:"associations"`
		} `json:"results"`
	}
	err := c.get(ctx, "/crm-object-schemas/"+hubspotVersion+"/schemas", nil, &schemas)
	if denied := (*hubspotDenied)(nil); errors.As(err, &denied) {
		why := denied.reason("crm.schemas.custom.read") + ", or the account's plan has no custom objects"
		l.unavailable = append(l.unavailable, Unavailable{Name: "custom objects", Reason: why})
		c.listed = &l
		return l, nil
	}
	if err != nil {
		return l, err
	}
	taken := map[string]bool{"owners": true, "pipelines": true, "pipeline_stages": true}
	for _, o := range l.objects {
		taken[o.table] = true
	}
	for _, p := range l.pairs {
		taken[p.table] = true
	}
	for _, s := range schemas.Results {
		if s.Archived || !strings.HasPrefix(s.ObjectTypeID, "2-") {
			continue
		}
		name := cmp.Or(notionSlug(s.Name), "custom_object")
		if taken[name] {
			name += "_" + strings.ReplaceAll(s.ObjectTypeID, "-", "_")
		}
		taken[name] = true
		o := hubspotObject{table: name, api: s.ObjectTypeID, typeID: s.ObjectTypeID,
			singular: cmp.Or(notionSlug(s.Labels.Singular), name), scope: "crm.objects.custom.read", modified: "hs_lastmodifieddate"}
		if s.PrimaryDisplayProperty != "" {
			o.names = []string{s.PrimaryDisplayProperty}
		}
		l.objects = append(l.objects, o)
	}
	// Each custom object's associations, once per pair of objects.
	byType := map[string]hubspotObject{}
	for _, o := range l.objects {
		byType[o.typeID] = o
	}
	paired := map[[2]string]bool{}
	for _, s := range schemas.Results {
		from, ok := byType[s.ObjectTypeID]
		if !ok || s.Archived {
			continue
		}
		for _, a := range s.Associations {
			other := a.ToObjectTypeID
			if other == s.ObjectTypeID {
				other = a.FromObjectTypeID
			}
			to, ok := byType[other]
			key := [2]string{min(from.typeID, to.typeID), max(from.typeID, to.typeID)}
			if !ok || paired[key] {
				continue
			}
			paired[key] = true
			p := newHubSpotPair(from, to)
			if taken[p.table] {
				p.table += "_" + strings.ReplaceAll(from.typeID+"_"+to.typeID, "-", "_")
			}
			if taken[p.table] {
				l.unavailable = append(l.unavailable, Unavailable{Name: "associations of " + from.table + " to " + to.table,
					Reason: "another table already has the name " + p.table})
				continue
			}
			taken[p.table] = true
			l.pairs = append(l.pairs, p)
		}
	}
	c.listed = &l
	return l, nil
}

// hubspotClient is one read's requests, paced under HubSpot's limits, with
// what it learned once: the account, its listing, and the names of owners
// and records its documents name.
type hubspotClient struct {
	k     *hubspotKind
	token string
	// renew is a signed-in connector's token through the read (Source.Renew).
	renew            *Renewal
	pace, searchPace *rate.Limiter
	acct             *hubspotAccount
	listed           *hubspotListing
	ownerNames       map[string]string
	names            map[string]string
}

// client starts at the read's newest token: one an earlier client of the
// same read renewed, rather than the one it found rejected.
func (k *hubspotKind) client(src Source) *hubspotClient {
	token := strings.TrimSpace(src.Secret)
	if src.Renew != nil {
		token = src.Renew.Token()
	}
	return &hubspotClient{k: k, token: token, renew: src.Renew, pace: rate.NewLimiter(hubspotPace, 1),
		searchPace: rate.NewLimiter(hubspotSearchPace, 1), names: map[string]string{}}
}

// do sends one request with the token: a GET of path with query, or with
// body a POST of it as JSON, which only reads too (a search, a batch read).
// A rate limit of the 10-second window, an outage and a dropped connection
// (resend) are retried (retryBackoff); the account's daily limit is not,
// since it lasts until midnight in the account's time zone. A rejected
// token is refused here, unless it is a signed-in connector's: its token
// lives 30 minutes, which a large account's read outlasts, so the request
// is sent again once with a fresh one, and only that one's rejection
// refuses it. A rate limit that outlasts the retries is refused with when
// it lifts (rateLimitOf).
func (c *hubspotClient) do(ctx context.Context, method, path string, query url.Values, body any) (int, []byte, error) {
	target := c.k.base + path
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
	renewed := false
	for attempt := 0; ; attempt++ {
		if err := c.pace.Wait(ctx); err != nil {
			return 0, nil, err
		}
		if strings.HasSuffix(path, "/search") {
			if err := c.searchPace.Wait(ctx); err != nil {
				return 0, nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
		if err != nil {
			return 0, nil, err
		}
		req.Header = http.Header{"Authorization": {"Bearer " + c.token}, "Accept": {"application/json"}}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		readOnly(req)
		res, err := c.k.http.Do(req)
		if err != nil {
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			return 0, nil, refused(err, "could not reach HubSpot; try again")
		}
		out, err := io.ReadAll(io.LimitReader(res.Body, maxPageBytes))
		res.Body.Close()
		if err != nil {
			if err = resend(ctx, req, attempt, err); err == nil {
				continue
			}
			return 0, nil, refused(err, "could not read HubSpot's answer; try again")
		}
		if limit, ok := hubspotPaceOf(res.Header); ok {
			c.pace.SetLimit(limit)
		}
		switch {
		case res.StatusCode == http.StatusUnauthorized && c.renew != nil && !renewed:
			token, err := c.renew.Renew(ctx, c.token)
			if err != nil {
				return 0, nil, hubspotRejected()
			}
			c.token, renewed = token, true
			continue
		case res.StatusCode == http.StatusUnauthorized:
			return 0, nil, hubspotRejected()
		case res.StatusCode == http.StatusTooManyRequests && hubspotDailyLimit(out):
			return 0, nil, refused(nil, "this HubSpot account has used its daily API limit; Helix will sync again once it resets")
		case (res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500) && attempt < maxRetries &&
			!longWait(ctx, res.Header.Get("Retry-After")):
			select {
			case <-ctx.Done():
				return 0, nil, ctx.Err()
			case <-time.After(retryBackoff(attempt, res.Header.Get("Retry-After"))):
			}
			continue
		case res.StatusCode == http.StatusTooManyRequests:
			return 0, nil, refused(rateLimitOf(res.Header), "this HubSpot token has used up its rate limit; Helix will retry")
		}
		return res.StatusCode, out, nil
	}
}

// hubspotPaceOf is the pace a token's limit allows, from an answer's
// headers: hubspotHeadroom of the requests in its window
// (X-HubSpot-RateLimit-Max per -Interval-Milliseconds). ok is false for
// an answer that doesn't say it, as searches' don't. -Secondly is left
// alone: HubSpot no longer enforces the limit it names.
func hubspotPaceOf(h http.Header) (limit rate.Limit, ok bool) {
	most, err := strconv.Atoi(h.Get("X-HubSpot-RateLimit-Max"))
	window, werr := strconv.Atoi(h.Get("X-HubSpot-RateLimit-Interval-Milliseconds"))
	if err != nil || werr != nil || most <= 0 || window <= 0 {
		return 0, false
	}
	return rate.Limit(hubspotHeadroom * float64(most) * 1000 / float64(window)), true
}

// hubspotDailyLimit says a 429's body is the account's daily limit.
func hubspotDailyLimit(body []byte) bool {
	var e struct {
		PolicyName string `json:"policyName"`
	}
	return json.Unmarshal(body, &e) == nil && e.PolicyName == "DAILY"
}

// hubspotRejected is the refusal of a token HubSpot doesn't know: deleted,
// rotated or mistyped.
func hubspotRejected() error {
	return rejectedCredential("HubSpot", nil, "HubSpot rejected this token; check it and enter it again")
}

// hubspotDenied is HubSpot refusing the token one read (403): a scope it
// lacks (MISSING_SCOPES, naming the scopes any one of which would do), or
// a feature the account's plan lacks, which HubSpot words the same way.
type hubspotDenied struct {
	scopes  []string
	message string
}

func (e *hubspotDenied) Error() string { return "hubspot denied the read: " + e.message }

// reason is the denial as a table's unavailable reason: the scope expected
// when HubSpot names it or names none, else the first HubSpot names.
func (e *hubspotDenied) reason(expected string) string {
	scope := expected
	if len(e.scopes) > 0 && !slices.Contains(e.scopes, expected) {
		scope = e.scopes[0]
	}
	return "the token lacks the " + scope + " scope"
}

// errHubSpotNoRecycleBin is HubSpot refusing to list an object's archived
// records (400): it can't page through the deleted meetings, for one.
var errHubSpotNoRecycleBin = errors.New("hubspot lists none of the object's archived records")

// hubspotRefusal words a refused request with HubSpot's own message; its
// error body is {status, category, message, errors[{context}]}.
func hubspotRefusal(status int, body []byte, path string) error {
	var e struct {
		Category string `json:"category"`
		Message  string `json:"message"`
		Errors   []struct {
			Context map[string][]string `json:"context"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(body, &e)
	why := strings.TrimSpace(e.Message)
	switch {
	case status == http.StatusForbidden:
		denied := &hubspotDenied{message: cmp.Or(why, "HubSpot refused the token access")}
		for _, item := range e.Errors {
			denied.scopes = append(denied.scopes, item.Context["requiredGranularScopes"]...)
			denied.scopes = append(denied.scopes, item.Context["requiredScopes"]...)
		}
		return refused(denied, "HubSpot refused the token %s: %s", path, denied.message)
	case status == http.StatusBadRequest && strings.HasPrefix(why, "Paging through deleted objects is not yet supported"):
		return refused(errHubSpotNoRecycleBin, "HubSpot returned HTTP %d for %s: %s", status, path, why)
	case why == "":
		return refused(nil, "HubSpot returned HTTP %d for %s; try again", status, path)
	}
	return refused(nil, "HubSpot returned HTTP %d for %s: %s", status, path, why)
}

// get reads one answer of path into out.
func (c *hubspotClient) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.call(ctx, http.MethodGet, path, query, nil, out)
}

// call sends one request and reads its answer into out. A batch's 207,
// which lists the records it could not find, is an answer.
func (c *hubspotClient) call(ctx context.Context, method, path string, query url.Values, body, out any) error {
	status, raw, err := c.do(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	if status >= 300 {
		return hubspotRefusal(status, raw, path)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode hubspot %s: %w", path, err)
	}
	return nil
}

// probe is why HubSpot refuses the token path, or "" when it reads it.
func (c *hubspotClient) probe(ctx context.Context, path, scope string, query url.Values) (string, error) {
	var out json.RawMessage
	err := c.get(ctx, path, query, &out)
	if denied := (*hubspotDenied)(nil); errors.As(err, &denied) {
		return denied.reason(scope), nil
	}
	return "", err
}

// hubspotAccount is the account a token reads: its id, its name, and the
// host its pages are on.
type hubspotAccount struct{ portal, name, uiDomain string }

// account reads the account's details once.
func (c *hubspotClient) account(ctx context.Context) (hubspotAccount, error) {
	if c.acct != nil {
		return *c.acct, nil
	}
	var details struct {
		PortalID   json.Number `json:"portalId"`
		PortalName string      `json:"portalName"`
		UIDomain   string      `json:"uiDomain"`
	}
	if err := c.get(ctx, "/account-info/"+hubspotVersion+"/details", nil, &details); err != nil {
		return hubspotAccount{}, err
	}
	if details.PortalID == "" {
		return hubspotAccount{}, errors.New("hubspot account details name no portal")
	}
	acct := hubspotAccount{portal: details.PortalID.String(), name: strings.TrimSpace(details.PortalName), uiDomain: "app.hubspot.com"}
	if hubspotUIDomainRE.MatchString(details.UIDomain) {
		acct.uiDomain = details.UIDomain
	}
	c.acct = &acct
	return acct, nil
}

// recordURL is a record's page in HubSpot.
func (a hubspotAccount) recordURL(o hubspotObject, id string) string {
	return "https://" + a.uiDomain + "/contacts/" + url.PathEscape(a.portal) + "/record/" + url.PathEscape(o.typeID) + "/" + url.PathEscape(id)
}

// hubspotRecord is one record as HubSpot gives it.
type hubspotRecord struct {
	ID         string         `json:"id"`
	Properties map[string]any `json:"properties"`
	CreatedAt  string         `json:"createdAt"`
	UpdatedAt  string         `json:"updatedAt"`
	ArchivedAt string         `json:"archivedAt"`
}

// prop is a property's value, "" for none.
func (r hubspotRecord) prop(name string) string {
	switch v := r.Properties[name].(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// row is the record as a row of a table of columns: its id and times, then
// each property, a number or a boolean as its column's JSON type and
// anything else as the string HubSpot gives; an empty value is null.
func (r hubspotRecord) row(columns []Column) map[string]any {
	row := make(map[string]any, len(columns))
	for _, col := range columns {
		switch col.Name {
		case "id":
			row[col.Name] = r.ID
		case "created_at":
			row[col.Name] = orNull(r.CreatedAt)
		case "updated_at":
			row[col.Name] = orNull(r.UpdatedAt)
		default:
			row[col.Name] = hubspotValue(col.Type, r.prop(col.Name))
		}
	}
	return row
}

// hubspotValue is a property's value as a column of type holds it: a
// number HubSpot gives as a decimal string, "true" or "false", or the
// string; null for an empty value, or one not of its type.
func hubspotValue(typ, v string) any {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return nil
	case typ == "number":
		var f float64
		if json.Unmarshal([]byte(v), &f) != nil {
			return nil
		}
		return json.Number(v)
	case typ == "boolean":
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil
		}
		return b
	}
	return v
}

// hubspotPropNames are the properties a table's columns hold.
func hubspotPropNames(columns []Column) []string {
	var names []string
	for _, c := range columns {
		if !slices.ContainsFunc(hubspotRecordColumns, func(f Column) bool { return f.Name == c.Name }) {
			names = append(names, c.Name)
		}
	}
	return names
}

// list calls each with every record of o, by id, archived ones or the
// rest, limit a page; each ends it early with errStopPaging.
func (c *hubspotClient) list(ctx context.Context, o hubspotObject, archived bool, limit int, each func(hubspotRecord) error) error {
	query := url.Values{"limit": {strconv.Itoa(limit)}, "archived": {strconv.FormatBool(archived)}, "properties": {"hs_object_id"}}
	path := "/crm/objects/" + hubspotVersion + "/" + url.PathEscape(o.api)
	for {
		var page struct {
			Results []hubspotRecord `json:"results"`
			Paging  struct {
				Next struct {
					After string `json:"after"`
				} `json:"next"`
			} `json:"paging"`
		}
		if err := c.get(ctx, path, query, &page); err != nil {
			return err
		}
		for _, r := range page.Results {
			if r.ID == "" {
				return fmt.Errorf("hubspot %s: a listed record has no id", path)
			}
			if err := each(r); errors.Is(err, errStopPaging) {
				return nil
			} else if err != nil {
				return err
			}
		}
		if page.Paging.Next.After == "" {
			return nil
		}
		query.Set("after", page.Paging.Next.After)
	}
}

// read is the records of o by id, with props, in the order of ids: a
// record HubSpot no longer finds (archived or merged meanwhile) is left out.
func (c *hubspotClient) read(ctx context.Context, o hubspotObject, ids, props []string) ([]hubspotRecord, error) {
	inputs := make([]map[string]string, len(ids))
	for i, id := range ids {
		inputs[i] = map[string]string{"id": id}
	}
	var out struct {
		Results []hubspotRecord `json:"results"`
	}
	path := "/crm/objects/" + hubspotVersion + "/" + url.PathEscape(o.api) + "/batch/read"
	body := map[string]any{"properties": append([]string{}, props...), "propertiesWithHistory": []string{}, "inputs": inputs}
	if err := c.call(ctx, http.MethodPost, path, url.Values{"archived": {"false"}}, body, &out); err != nil {
		return nil, err
	}
	order := map[string]int{}
	for i, id := range ids {
		order[id] = i
	}
	slices.SortStableFunc(out.Results, func(a, b hubspotRecord) int { return cmp.Compare(order[a.ID], order[b.ID]) })
	return out.Results, nil
}

// batches calls each with ids n at a time.
func hubspotBatches(ids []string, n int, each func([]string) error) error {
	for len(ids) > 0 {
		chunk := ids[:min(n, len(ids))]
		ids = ids[len(chunk):]
		if err := each(chunk); err != nil {
			return err
		}
	}
	return nil
}

// records lists every record of o once. With table, it writes each as a
// row of table, reading each page's properties; with o's stream on, it
// then offers the documents of the newest config.MaxDocumentsPerStream
// records with a body, or whose document the stream holds, newest first: a
// full read keeps the first it offers up to its cap. For each of pairs, it
// writes the records' associations, hubspotAssociationBatch at a time.
func (c *hubspotClient) records(ctx context.Context, o hubspotObject, table *Table, pairs []hubspotPair, rows map[string]RowWriter, docs DocumentWriter) error {
	var (
		stream hubspotStream
		on     bool
		props  []string
	)
	if table != nil {
		s, isStream := hubspotStreamOf(table.Name)
		stream, on = s, isStream && !docs.Paused(s.Name)
		props = hubspotPropNames(table.Columns)
		if on {
			props = hubspotUnion(props, stream.props, []string{"hs_timestamp", "hubspot_owner_id"})
		}
	}
	var offers hubspotActivityHeap
	var ids, linked []string
	flush := func() error {
		records, err := c.read(ctx, o, ids, props)
		if err != nil {
			return err
		}
		ids = ids[:0]
		for _, r := range records {
			if err := rows[table.Name].Write(r.row(table.Columns)); err != nil {
				return err
			}
			if !on {
				continue
			}
			a := stream.activity(r)
			if _, held := docs.Held(stream.Name, a.id); a.empty && !held {
				continue
			}
			heap.Push(&offers, a)
			if len(offers) > config.MaxDocumentsPerStream {
				heap.Pop(&offers)
			}
		}
		return nil
	}
	link := func() error {
		for _, p := range pairs {
			if err := c.associations(ctx, p, linked, rows[p.table].Write); err != nil {
				return err
			}
		}
		linked = linked[:0]
		return nil
	}
	err := c.list(ctx, o, false, hubspotListPage, func(r hubspotRecord) error {
		if table != nil {
			if ids = append(ids, r.ID); len(ids) == hubspotBatch {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		if len(pairs) > 0 {
			if linked = append(linked, r.ID); len(linked) == hubspotAssociationBatch {
				return link()
			}
		}
		return nil
	})
	if err == nil && len(ids) > 0 {
		err = flush()
	}
	if err == nil && len(linked) > 0 {
		err = link()
	}
	if err != nil || !on {
		return err
	}
	return c.offer(ctx, stream, o, slices.SortedFunc(slices.Values(offers), hubspotActivityOrder), docs)
}

// hubspotUnion is the names of every list, each once, in order.
func hubspotUnion(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		for _, name := range l {
			if !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// associations calls each with a row of p's table for every association of
// the records ids, following the pages of a record with more than one.
func (c *hubspotClient) associations(ctx context.Context, p hubspotPair, ids []string, each func(map[string]any) error) error {
	path := "/crm/associations/" + hubspotVersion + "/" + url.PathEscape(p.from.api) + "/" + url.PathEscape(p.to.api) + "/batch/read"
	type input struct {
		ID    string `json:"id"`
		After string `json:"after,omitempty"`
	}
	var inputs []input
	for _, id := range ids {
		inputs = append(inputs, input{ID: id})
	}
	for len(inputs) > 0 {
		chunk := inputs[:min(hubspotAssociationBatch, len(inputs))]
		inputs = inputs[len(chunk):]
		var out struct {
			Results []struct {
				From struct {
					ID json.Number `json:"id"`
				} `json:"from"`
				To []struct {
					ToObjectID       json.Number `json:"toObjectId"`
					AssociationTypes []struct {
						Category string      `json:"category"`
						TypeID   json.Number `json:"typeId"`
						Label    *string     `json:"label"`
					} `json:"associationTypes"`
				} `json:"to"`
				Paging struct {
					Next struct {
						After string `json:"after"`
					} `json:"next"`
				} `json:"paging"`
			} `json:"results"`
		}
		if err := c.call(ctx, http.MethodPost, path, nil, map[string]any{"inputs": chunk}, &out); err != nil {
			return err
		}
		for _, r := range out.Results {
			for _, to := range r.To {
				for _, t := range to.AssociationTypes {
					if t.Category == "" {
						return fmt.Errorf("hubspot %s: an association of %s has a type without a category", path, r.From.ID)
					}
					var label any
					if t.Label != nil && *t.Label != "" {
						label = *t.Label
					}
					row := map[string]any{p.fromCol: r.From.ID.String(), p.toCol: to.ToObjectID.String(), "type_id": t.TypeID,
						"category": t.Category, "label": label}
					if err := each(row); err != nil {
						return err
					}
				}
			}
			if r.Paging.Next.After != "" {
				inputs = append(inputs, input{ID: r.From.ID.String(), After: r.Paging.Next.After})
			}
		}
	}
	return nil
}

// owners calls each with a row of every owner, active then deactivated,
// so a record's hubspot_owner_id finds its owner either way.
func (c *hubspotClient) owners(ctx context.Context, each func(map[string]any) error) error {
	path := "/crm/owners/" + hubspotVersion
	for _, archived := range []bool{false, true} {
		query := url.Values{"limit": {strconv.Itoa(hubspotListPage)}, "archived": {strconv.FormatBool(archived)}}
		for {
			var page struct {
				Results []struct {
					ID        string          `json:"id"`
					Email     string          `json:"email"`
					FirstName string          `json:"firstName"`
					LastName  string          `json:"lastName"`
					UserID    json.Number     `json:"userId"`
					Archived  bool            `json:"archived"`
					Teams     json.RawMessage `json:"teams"`
					CreatedAt string          `json:"createdAt"`
					UpdatedAt string          `json:"updatedAt"`
				} `json:"results"`
				Paging struct {
					Next struct {
						After string `json:"after"`
					} `json:"next"`
				} `json:"paging"`
			}
			if err := c.get(ctx, path, query, &page); err != nil {
				return err
			}
			for _, o := range page.Results {
				if o.ID == "" {
					return fmt.Errorf("hubspot %s: a listed owner has no id", path)
				}
				var userID, teams any
				if o.UserID != "" {
					userID = o.UserID
				}
				if len(o.Teams) > 0 && string(o.Teams) != "null" {
					teams = o.Teams
				}
				row := map[string]any{"id": o.ID, "email": orNull(o.Email), "first_name": orNull(o.FirstName),
					"last_name": orNull(o.LastName), "user_id": userID, "archived": o.Archived || archived, "teams": teams,
					"created_at": orNull(o.CreatedAt), "updated_at": orNull(o.UpdatedAt)}
				if err := each(row); err != nil {
					return err
				}
			}
			if page.Paging.Next.After == "" {
				break
			}
			query.Set("after", page.Paging.Next.After)
		}
	}
	return nil
}

// pipelines writes the deal and ticket pipelines, or their stages, as
// table names: an object whose pipelines HubSpot refuses the token has
// none.
func (c *hubspotClient) pipelines(ctx context.Context, table string, rows RowWriter) error {
	for _, object := range hubspotPipelineObjects {
		var out struct {
			Results []struct {
				ID           string `json:"id"`
				Label        string `json:"label"`
				DisplayOrder *int64 `json:"displayOrder"`
				Archived     bool   `json:"archived"`
				CreatedAt    string `json:"createdAt"`
				UpdatedAt    string `json:"updatedAt"`
				Stages       []struct {
					ID           string            `json:"id"`
					Label        string            `json:"label"`
					DisplayOrder *int64            `json:"displayOrder"`
					Archived     bool              `json:"archived"`
					Metadata     map[string]string `json:"metadata"`
				} `json:"stages"`
			} `json:"results"`
		}
		err := c.get(ctx, "/crm/pipelines/"+hubspotVersion+"/"+object, nil, &out)
		if denied := (*hubspotDenied)(nil); errors.As(err, &denied) {
			continue
		}
		if err != nil {
			return err
		}
		for _, p := range out.Results {
			if p.ID == "" {
				return fmt.Errorf("hubspot %s pipelines: a pipeline has no id", object)
			}
			if table == "pipelines" {
				row := map[string]any{"object_type": object, "pipeline_id": p.ID, "label": orNull(p.Label),
					"display_order": p.DisplayOrder, "archived": p.Archived, "created_at": orNull(p.CreatedAt),
					"updated_at": orNull(p.UpdatedAt)}
				if err := rows.Write(row); err != nil {
					return err
				}
				continue
			}
			for _, s := range p.Stages {
				if s.ID == "" {
					return fmt.Errorf("hubspot %s pipeline %s: a stage has no id", object, p.ID)
				}
				row := map[string]any{"object_type": object, "pipeline_id": p.ID, "stage_id": s.ID, "label": orNull(s.Label),
					"display_order": s.DisplayOrder, "probability": hubspotValue("number", s.Metadata["probability"]),
					"is_closed": hubspotValue("boolean", s.Metadata["isClosed"]), "ticket_state": orNull(s.Metadata["ticketState"]),
					"archived": s.Archived}
				if err := rows.Write(row); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// hubspotActivity is a note, email, call or meeting as its document needs
// it: the properties its stream reads, its time and owner.
type hubspotActivity struct {
	id, owner string
	at        time.Time
	props     hubspotProps
	// empty is an activity with no body, which has no document.
	empty bool
}

// activity is r as s's document needs it. Its time is when it happened
// (hs_timestamp), else its creation.
func (s hubspotStream) activity(r hubspotRecord) *hubspotActivity {
	a := &hubspotActivity{id: r.ID, owner: r.prop("hubspot_owner_id"), props: hubspotProps{}}
	for _, name := range s.props {
		if v := r.prop(name); v != "" {
			a.props[name] = v
		}
	}
	a.at = hubspotTime(r.prop("hs_timestamp"))
	if a.at.IsZero() {
		a.at = hubspotTime(r.CreatedAt)
	}
	a.empty = strings.TrimSpace(s.body(a.props)) == ""
	return a
}

// hubspotActivityOrder is the order a read offers documents in: the newest
// first, since a full read keeps the first it offers up to its cap; then
// the lower id.
func hubspotActivityOrder(a, b *hubspotActivity) int {
	return cmp.Or(b.at.Compare(a.at), strings.Compare(a.id, b.id))
}

// hubspotActivityHeap is a heap of activities, the last in
// hubspotActivityOrder on top.
type hubspotActivityHeap []*hubspotActivity

func (h hubspotActivityHeap) Len() int           { return len(h) }
func (h hubspotActivityHeap) Less(i, j int) bool { return hubspotActivityOrder(h[i], h[j]) > 0 }
func (h hubspotActivityHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *hubspotActivityHeap) Push(a any)        { *h = append(*h, a.(*hubspotActivity)) }
func (h *hubspotActivityHeap) Pop() any {
	a := (*h)[len(*h)-1]
	*h = (*h)[:len(*h)-1]
	return a
}

// hubspotLink is a record an activity is on, as its document names it.
type hubspotLink struct{ name, url string }

// hubspotRelatedTypes are the records an activity's document names, with
// the word for each.
var hubspotRelatedTypes = []struct{ table, word string }{
	{"contacts", "Contacts"}, {"companies", "Companies"}, {"deals", "Deals"}, {"tickets", "Tickets"}}

// offer offers the documents of activities of o, in their order, to docs,
// a batch at a time: it reads the records each batch is on, and their
// names, then Puts each document docs wants, and Drops one whose body is
// gone.
func (c *hubspotClient) offer(ctx context.Context, s hubspotStream, o hubspotObject, activities []*hubspotActivity, docs DocumentWriter) error {
	if len(activities) == 0 {
		return nil
	}
	acct, err := c.account(ctx)
	if err != nil {
		return err
	}
	for len(activities) > 0 {
		batch := activities[:min(hubspotBatch, len(activities))]
		activities = activities[len(batch):]
		related, err := c.related(ctx, o, batch, acct)
		if err != nil {
			return err
		}
		for _, a := range batch {
			owner, err := c.ownerName(ctx, a.owner)
			if err != nil {
				return err
			}
			doc := s.document(a, owner, related[a.id])
			switch {
			case !docs.Want(s.Name, a.id, doc.Version):
			case a.empty:
				err = docs.Drop(s.Name, a.id)
			default:
				err = docs.Put(ctx, s.Name, doc)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// related is the records each of activities is on, by activity id and
// type: the first hubspotRelated of each type, named. A type HubSpot
// refuses the token is left out.
func (c *hubspotClient) related(ctx context.Context, o hubspotObject, activities []*hubspotActivity, acct hubspotAccount) (map[string][][]hubspotLink, error) {
	var ids []string
	for _, a := range activities {
		if !a.empty {
			ids = append(ids, a.id)
		}
	}
	out := map[string][][]hubspotLink{}
	for i, rt := range hubspotRelatedTypes {
		to, _ := hubspotFixedObject(rt.table)
		p := newHubSpotPair(o, to)
		targets := map[string][]string{}
		var want []string
		err := c.associations(ctx, p, ids, func(row map[string]any) error {
			from, target := row[p.fromCol].(string), row[p.toCol].(string)
			if len(targets[from]) < hubspotRelated && !slices.Contains(targets[from], target) {
				targets[from] = append(targets[from], target)
				if _, known := c.names[to.typeID+"/"+target]; !known && !slices.Contains(want, target) {
					want = append(want, target)
				}
			}
			return nil
		})
		if denied := (*hubspotDenied)(nil); errors.As(err, &denied) {
			continue
		}
		if err != nil {
			return nil, err
		}
		err = hubspotBatches(want, hubspotBatch, func(chunk []string) error {
			records, err := c.read(ctx, to, chunk, to.names)
			if err != nil {
				return err
			}
			for _, r := range records {
				c.names[to.typeID+"/"+r.ID] = hubspotName(to, r)
			}
			return nil
		})
		if denied := (*hubspotDenied)(nil); err != nil && !errors.As(err, &denied) {
			return nil, err
		}
		for from, list := range targets {
			if out[from] == nil {
				out[from] = make([][]hubspotLink, len(hubspotRelatedTypes))
			}
			for _, id := range list {
				name := cmp.Or(c.names[to.typeID+"/"+id], strings.TrimSuffix(rt.word, "s")+" "+id)
				out[from][i] = append(out[from][i], hubspotLink{name: name, url: acct.recordURL(to, id)})
			}
		}
	}
	return out, nil
}

// hubspotName is a record's name: a contact's first and last name, else
// its email; another object's name property.
func hubspotName(o hubspotObject, r hubspotRecord) string {
	if o.table == "contacts" {
		return cmp.Or(strings.TrimSpace(r.prop("firstname")+" "+r.prop("lastname")), strings.TrimSpace(r.prop("email")))
	}
	for _, name := range o.names {
		if v := strings.TrimSpace(r.prop(name)); v != "" {
			return v
		}
	}
	return ""
}

// ownerName is an owner's name, else email, from the owners read once; ""
// for none, or when HubSpot refuses the token its owners.
func (c *hubspotClient) ownerName(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	if c.ownerNames == nil {
		c.ownerNames = map[string]string{}
		err := c.owners(ctx, func(row map[string]any) error {
			first, _ := row["first_name"].(string)
			last, _ := row["last_name"].(string)
			email, _ := row["email"].(string)
			c.ownerNames[row["id"].(string)] = cmp.Or(strings.TrimSpace(first+" "+last), email)
			return nil
		})
		if denied := (*hubspotDenied)(nil); err != nil && !errors.As(err, &denied) {
			return "", err
		}
	}
	return c.ownerNames[id], nil
}

// hubspotEscape keeps a plain-text name plain where Markdown shows it, as
// a heading or a link's text: no mark of it starts emphasis, code or a
// link, or closes the link it is the text of.
var hubspotEscape = strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "*", `\*`, "_", `\_`, "`", "\\`", "<", `\<`)

// document is an activity's document: its title as a heading, a list of
// when it was, its owner, its stream's details and the records it is on,
// then its body. It links the first record it is on (an activity has no
// page of its own), and its version is a hash of its text, so it changes
// with anything the text shows.
func (s hubspotStream) document(a *hubspotActivity, owner string, related [][]hubspotLink) Document {
	title := strings.Join(strings.Fields(s.title(a.props)), " ")
	if r := []rune(title); len(r) > 120 {
		title = string(r[:119]) + "…"
	}
	var b strings.Builder
	b.WriteString("# " + hubspotEscape.Replace(title) + "\n\n")
	details := append([][2]string{{"When", a.at.UTC().Format("2006-01-02 15:04 UTC")}, {"Owner", owner}}, s.details(a.props)...)
	link := ""
	for i, links := range related {
		if len(links) == 0 {
			continue
		}
		link = cmp.Or(link, links[0].url)
		named := make([]string, len(links))
		for j, l := range links {
			named[j] = "[" + hubspotEscape.Replace(l.name) + "](" + l.url + ")"
		}
		details = append(details, [2]string{hubspotRelatedTypes[i].word, strings.Join(named, ", ")})
	}
	for _, d := range details {
		if v := strings.Join(strings.Fields(d[1]), " "); v != "" {
			b.WriteString("- " + d[0] + ": " + v + "\n")
		}
	}
	if body := strings.TrimSpace(s.body(a.props)); body != "" {
		b.WriteString("\n" + body + "\n")
	}
	text := b.String()
	sum := sha256.Sum256([]byte(text))
	return Document{ExternalID: a.id, Version: "1|" + hex.EncodeToString(sum[:])[:32], At: a.at, Title: title, URL: link,
		Text: []byte(text)}
}
