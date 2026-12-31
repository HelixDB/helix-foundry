package connector

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// sevdeskKind reads a sevdesk account's bookkeeping through sevdesk's REST
// API (https://my.sevdesk.de/api/v1, for German and Austrian accounts
// alike) with an administrator's API token, sent as it is in the
// Authorization header. sevdesk publishes no rate limit, but blocks a token
// that makes too many requests answering an error, so the kind keeps those
// few: it paces a token to three requests a second, retries a server error
// at most twice (sevdesk says one may be a missed 400), and asks the lists
// outside sevdesk's published API (CheckAccountTransactionLog,
// AccountingType, TaxRule, Document, AccountDatev, Category, SevClient) and
// the lists a token may not read only when a person tests the connection,
// recording what it found in the settings, which syncs then follow without
// asking again (SevdeskSettings); the tables added since (tax rules,
// documents, balances, the lookups and the account itself), which settings
// recorded before them say nothing of, a sync asks for one row unless a
// test found them unreadable (sevdeskTable's late). A connector that
// chooses its tables asks sevdesk for those lists alone, but for
// check_account_balances, which reads the check accounts and their
// transactions to know which months to ask.
//
// Tax rules (TaxRule, also outside the published API) are sevdesk's own
// list, the same for every account of a country: each invoice, credit note,
// order and voucher of bookkeeping system 2.0 names one by id (taxRule), so
// a position reaches its rule through its document (voucher_positions'
// voucher_id, then vouchers' tax_rule_id), and every rule is a row whether
// or not a document names it. Its name may change; its id doesn't.
//
// Lists page by offset over a sort sevdesk doesn't keep stable (ties on a
// document date come back in another order on each request, and sorting by
// id is refused), so contacts, invoices, credit notes, orders and vouchers,
// whose creation time is filterable and never changes, are read in windows of
// creation time each answered in one page: no row crosses a page boundary.
// The other lists have no such filter: they are paged whole, deduplicated by
// id, and read again at other page sizes until the ids seen reach sevdesk's
// count, else the read fails. That count can't see a row deleted during the
// read that shifted a live one past the page it was on (both leave the count
// even); the next read finds it. A sync holds every id it read of the table
// it reads, about 25 bytes an id (50 MB for two million rows, the most a
// table holds by default).
//
// Plans that follow changes read contacts, invoices, credit notes, orders
// and vouchers changed since the last sync (updateAfter, which sevdesk
// honours on credit notes without documenting it), and each changed
// document's positions again; transactions (whose list ignores every time
// filter) and the rest are read in full, so a connector syncs at most
// hourly (MinInterval). Deletes (drafts, vouchers not yet enshrined,
// imported transactions) show at the daily reconcile. The API has no BWA,
// SuSa or EÜR, and the kind never calls the DATEV export, the API's only
// route to account-level bookings (manual entries, depreciation): an
// ontology derives a BWA from voucher and invoice positions by account,
// without those. Nor does it read what sevdesk answers one object at a time
// where a list holds it already or most accounts hold none: a part's stock
// (Part/{id}/getStock; parts carry stock), an order's related objects and
// discounts (Order/{id}/getRelatedObjects, getDiscounts; orders carry their
// origin). Vouchers' and invoices' PDFs are read one at a time only when the
// settings ask for them (sevdeskKind's Streams).
type sevdeskKind struct {
	base string
	http *http.Client

	// paces holds the limiter of each token in use.
	paces keyPaces
	// noPDF holds the file versions that were no PDF within the cap, so a
	// read doesn't download them again; until this process ends.
	noPDF sync.Map
}

var (
	_ ChangeReader  = (*sevdeskKind)(nil)
	_ DocumentKind  = (*sevdeskKind)(nil)
	_ IntervalFloor = (*sevdeskKind)(nil)
)

// sevdeskTokenRE is a sevdesk API token: 32 hexadecimal characters.
var sevdeskTokenRE = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)

// sevdeskEvery paces one token's requests: three a second, one at a time,
// as importers that read whole accounts do. sevdeskServerRetries is how
// often a server error is asked again. Tests replace them.
var (
	sevdeskEvery         = time.Second / 3
	sevdeskServerRetries = 2
)

// sevdeskPage is the most rows a page holds (sevdesk refuses more than
// 1,000), and sevdeskSplit the most windows one window of creation time is
// split into. Tests shrink them.
var (
	sevdeskPage  = 1000
	sevdeskSplit = 16
)

// maxSevdeskPages bounds one read of a list, which would not end if it grew
// as fast as it is read: 20 million rows at full pages.
const maxSevdeskPages = 20_000

// sevdeskEpoch is where windows of creation time begin, before sevdesk
// made any account (2013). A read finds no row created before it, or fails.
var sevdeskEpoch = time.Date(2010, time.January, 1, 0, 0, 0, 0, time.UTC)

// sevdeskMinInterval is the least time between two scheduled syncs: every
// sync reads transactions and the lists without a change filter in full, against a rate limit the customer's other sevdesk apps
// share.
const sevdeskMinInterval = time.Hour

// sevdeskRead is how a table's list is read.
type sevdeskRead int

const (
	// sevdeskPaged pages the whole list by offset, checked against its count.
	sevdeskPaged sevdeskRead = iota
	// sevdeskWindowed reads windows of creation time, each in one page.
	sevdeskWindowed
	// sevdeskOneAnswer is one answer that holds the whole list.
	sevdeskOneAnswer
	// sevdeskBalances asks each check account's balance at each month's
	// end (sevdeskReader's balances).
	sevdeskBalances
)

// sevdeskTable is one table: the list it reads, with the query every read
// of it sends, its key column and how it is read. A list outside sevdesk's
// published API (unpublished) is asked only by a test while it may be gone.
// A list of bookkeeping system 2.0 alone (system2, why it is unavailable on
// 1.0) is never asked of a 1.0 account. sevdesk's own list, which every
// account has rows of (fixed, what the table holds in words), is unavailable
// when a test or a sync's ask finds none, and fails a read that finds none
// rather than empty the table. A table added after tests began recording
// what a token can't read (late) is one that settings recorded before it say
// nothing of: a sync of recorded settings that don't name it asks it for
// one row first, so a list sevdesk refuses this account is unavailable, not
// a failure of the whole sync. Settings say nothing of a readable table
// either, so such a sync asks it each time: one request more. A connection
// synced without it before, so nothing else waits for it: one sevdesk gives
// no answer for fails alone (tableAlone), when it is asked and when it is
// read.
type sevdeskTable struct {
	name, path string
	query      url.Values
	// also is a second query of a paged list, for rows query's leaves out.
	also        url.Values
	key         string
	read        sevdeskRead
	unpublished bool
	system2     string
	fixed       string
	late        bool
	// refs is the voucher positions' reference to the list's rows (such as
	// accountDatev): an id they name that the list leaves out is read on its
	// own (sevdeskReader's referenced).
	refs string
}

var sevdeskTables = []sevdeskTable{
	// Without depth=1 sevdesk lists organisations only, leaving persons out.
	{name: "contacts", path: "/Contact", query: url.Values{"depth": {"1"}}, key: "id", read: sevdeskWindowed},
	{name: "contact_addresses", path: "/ContactAddress", key: "id"},
	{name: "communication_ways", path: "/CommunicationWay", key: "id"},
	// What each communication way's key (key_id) means: work, private, invoice address.
	{name: "communication_way_keys", path: "/CommunicationWayKey", key: "id", fixed: "communication way keys", late: true},
	{name: "accounting_contacts", path: "/AccountingContact", key: "id"},
	// The account's own contact fields (settings) and each contact's values of them.
	{name: "contact_custom_field_settings", path: "/ContactCustomFieldSetting", key: "id", late: true},
	{name: "contact_custom_fields", path: "/ContactCustomField", key: "id", late: true},
	// sevdesk's categories of contacts (customer, supplier...), addresses, documents and tasks, by object_type.
	{name: "categories", path: "/Category", key: "id", unpublished: true, fixed: "categories", late: true},
	// showAll lists dunnings and recurring invoices too, which the list leaves out by default.
	{name: "invoices", path: "/Invoice", query: url.Values{"showAll": {"true"}}, key: "id", read: sevdeskWindowed},
	{name: "invoice_positions", path: "/InvoicePos", key: "id"},
	// Credit notes filter by creation and update time as invoices do, though
	// sevdesk documents only their document date filter.
	{name: "credit_notes", path: "/CreditNote", key: "id", read: sevdeskWindowed},
	{name: "credit_note_positions", path: "/CreditNotePos", key: "id"},
	{name: "orders", path: "/Order", key: "id", read: sevdeskWindowed},
	{name: "order_positions", path: "/OrderPos", key: "id"},
	{name: "vouchers", path: "/Voucher", key: "id", read: sevdeskWindowed},
	{name: "voucher_positions", path: "/VoucherPos", key: "id"},
	// The files of the account's documents: a receipt's names its voucher
	// (base_object_id, base_object_type Voucher), so a voucher no row names
	// has no receipt file. Their bytes aren't read.
	{name: "documents", path: "/Document", key: "id", unpublished: true, late: true},
	// sevdesk's list leaves archived accounts out; with status=0 (not in its
	// published API) it answers them beside the active ones.
	{name: "check_accounts", path: "/CheckAccount", key: "id", also: url.Values{"status": {"0"}}},
	// Each check account's balance at the end of each month from its first
	// transaction's to this one (this month's: so far), as sevdesk sums the
	// transactions it knows up to that day.
	{name: "check_account_balances", path: "/CheckAccount", key: "check_account_id,day", read: sevdeskBalances, late: true},
	{name: "check_account_transactions", path: "/CheckAccountTransaction", key: "id"},
	// Which document each transaction was booked to, and for how much.
	{name: "transaction_bookings", path: "/CheckAccountTransactionLog", key: "id", unpublished: true},
	// The rules that mark transactions private, by purpose or counterpart.
	{name: "private_transaction_rules", path: "/PrivateTransactionRule", key: "id", late: true},
	// The booking accounts of the client's chart (SKR03 or SKR04); bookkeeping system 2.0 only.
	{name: "accounts", path: "/ReceiptGuidance/forAllAccounts", key: "account_datev_id", read: sevdeskOneAnswer, system2: sevdeskLegacyAccounts},
	// DATEV accounts by id: sevdesk's list of a hundred, and each account a
	// voucher position names (account_datev_id) that the list leaves out.
	{name: "datev_accounts", path: "/AccountDatev", key: "id", unpublished: true, fixed: "DATEV accounts", late: true, refs: "accountDatev"},
	// The booking accounts of bookkeeping system 1.0, which older positions
	// name, with each one a voucher position names that the list leaves out.
	{name: "accounting_types", path: "/AccountingType", key: "id", unpublished: true, refs: "accountingType"},
	// The tax rules documents name (taxRule), every one sevdesk has, by id.
	{name: "tax_rules", path: "/TaxRule", key: "id", unpublished: true, system2: sevdeskLegacyTaxRules, fixed: "tax rules", late: true},
	{name: "parts", path: "/Part", key: "id"},
	{name: "tags", path: "/Tag", key: "id"},
	{name: "tag_relations", path: "/TagRelation", key: "id"},
	// The sevdesk client (account) itself: its name, chart of accounts and
	// default_currency, the currency of every sum_*_accounting.
	{name: "tenant", path: "/SevClient", key: "id", unpublished: true, fixed: "account details", late: true},
}

// sevdeskForeignKeys are the references whose both ends are tables; a
// reference to an invoice, voucher or credit note by type (an object's
// object_id and object_type) has none.
var sevdeskForeignKeys = map[string][]ForeignKey{
	"contacts":            {foreignKey("parent_id", "contacts", "id"), foreignKey("category_id", "categories", "id")},
	"contact_addresses":   {foreignKey("contact_id", "contacts", "id"), foreignKey("category_id", "categories", "id")},
	"communication_ways":  {foreignKey("contact_id", "contacts", "id"), foreignKey("key_id", "communication_way_keys", "id")},
	"accounting_contacts": {foreignKey("contact_id", "contacts", "id")},
	"contact_custom_fields": {foreignKey("contact_id", "contacts", "id"),
		foreignKey("contact_custom_field_setting_id", "contact_custom_field_settings", "id")},
	"invoices":          {foreignKey("contact_id", "contacts", "id"), foreignKey("tax_rule_id", "tax_rules", "id")},
	"invoice_positions": {foreignKey("invoice_id", "invoices", "id"), foreignKey("part_id", "parts", "id")},
	"credit_notes": {foreignKey("contact_id", "contacts", "id"), foreignKey("ref_src_invoice_id", "invoices", "id"),
		foreignKey("tax_rule_id", "tax_rules", "id")},
	"credit_note_positions": {foreignKey("credit_note_id", "credit_notes", "id"), foreignKey("part_id", "parts", "id")},
	"orders":                {foreignKey("contact_id", "contacts", "id"), foreignKey("tax_rule_id", "tax_rules", "id")},
	"order_positions":       {foreignKey("order_id", "orders", "id"), foreignKey("part_id", "parts", "id")},
	"vouchers":              {foreignKey("supplier_id", "contacts", "id"), foreignKey("tax_rule_id", "tax_rules", "id")},
	"voucher_positions": {foreignKey("voucher_id", "vouchers", "id"),
		foreignKey("account_datev_id", "accounts", "account_datev_id"), foreignKey("accounting_type_id", "accounting_types", "id")},
	"check_account_transactions": {foreignKey("check_account_id", "check_accounts", "id"),
		foreignKey("source_transaction_id", "check_account_transactions", "id"),
		foreignKey("target_transaction_id", "check_account_transactions", "id")},
	"check_account_balances": {foreignKey("check_account_id", "check_accounts", "id")},
	"transaction_bookings":   {foreignKey("check_account_transaction_id", "check_account_transactions", "id")},
	"tag_relations":          {foreignKey("tag_id", "tags", "id")},
}

func sevdeskTableNamed(name string) (sevdeskTable, bool) {
	for _, t := range sevdeskTables {
		if t.name == name {
			return t, true
		}
	}
	return sevdeskTable{}, false
}

// SevdeskSettings are the tables a connector syncs and what its last test
// found the token can't read of them, so a sync never asks sevdesk for
// those lists. Tables, in sevdeskTables' order, are the only lists a test
// or a sync asks (besides the bookkeeping system version); none is every
// table. Unreadable is each such table with why; nil (settings never
// tested) has a sync ask sevdesk itself, as a test does.
//
// Settings are read strictly: a field this binary doesn't know makes them
// unreadable, a permanent failure. A binary from before Tables so refuses a
// connector that chose tables, and pauses it; a rollback past Tables first
// removes the field (JSON_REMOVE(config, '$.tables')), which reads every
// table, as before.
type SevdeskSettings struct {
	Tables []string `json:"tables,omitempty"`
	// Files asks for the vouchers' and invoices' PDFs as documents.
	Files      bool              `json:"files,omitempty"`
	Unreadable map[string]string `json:"unreadable"`
}

// chosen says the settings sync the table named.
func (s SevdeskSettings) chosen(name string) bool {
	return len(s.Tables) == 0 || slices.Contains(s.Tables, name)
}

func sevdeskSettingsOf(raw json.RawMessage) (SevdeskSettings, error) {
	var s SevdeskSettings
	if len(raw) == 0 || string(raw) == "null" {
		return s, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return s, invalid("these sevdesk settings can't be read; enter the API token again")
	}
	return s, nil
}

func (k *sevdeskKind) Name() string        { return "sevdesk" }
func (k *sevdeskKind) DisplayName() string { return "sevdesk" }

// Prepare takes the token and the tables to sync, kept in sevdeskTables'
// order (none: every table): what the token can read of them is the next
// test's to find.
func (k *sevdeskKind) Prepare(src Source) (json.RawMessage, error) {
	if !sevdeskTokenRE.MatchString(strings.TrimSpace(src.Secret)) {
		return nil, invalid("a sevdesk API token is 32 hexadecimal characters; copy it from Erweiterungen › API")
	}
	s, err := sevdeskSettingsOf(src.Settings)
	if err != nil {
		return nil, err
	}
	if s.Unreadable != nil {
		return nil, invalid("this connector takes no settings besides its key and the tables to sync")
	}
	chosen := trimmedSet(s.Tables, func(name string) string { return name })
	for _, name := range chosen {
		if _, ok := sevdeskTableNamed(name); !ok {
			return nil, invalid("sevdesk has no table %q; test the connection and choose among its tables", name)
		}
	}
	var tables []string
	for _, t := range sevdeskTables {
		if slices.Contains(chosen, t.name) {
			tables = append(tables, t.name)
		}
	}
	return encodeJSON(struct {
		Tables []string `json:"tables,omitempty"`
		Files  bool     `json:"files,omitempty"`
	}{tables, s.Files}), nil
}

func (k *sevdeskKind) Hint(secret string) string { return keyHint(strings.TrimSpace(secret), 0) }

// MinInterval keeps a connector to one scheduled sync an hour (sevdeskMinInterval).
func (k *sevdeskKind) MinInterval(Source) time.Duration { return sevdeskMinInterval }

// sevdeskLegacyAccounts and sevdeskLegacyTaxRules are why accounts and
// tax_rules are unavailable on bookkeeping system 1.0.
const (
	sevdeskLegacyAccounts = "sevdesk serves booking accounts this way only on bookkeeping system 2.0"
	sevdeskLegacyTaxRules = "sevdesk has tax rules only on bookkeeping system 2.0; documents of 1.0 name a tax type instead"
)

// Discover proves the token on the account's bookkeeping system version,
// which a wrong token can't read. A test (or a sync of settings no test
// recorded) then asks each chosen list for a few rows (never a list the
// settings don't sync): a list the token may not read, or an unpublished
// one sevdesk no longer serves, is unavailable, and the settings returned
// record them beside the choice. A sync of recorded settings asks only the
// late lists they don't name, for one row, and records what it found for
// that sync alone (the syncer stores no settings). A late list that gives no
// answer (oneTables) is unavailable for now, which says nothing lasting of
// the token, so no settings record it. Accounts and tax rules are
// unavailable on bookkeeping system 1.0, which a test warns of.
func (k *sevdeskKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	settings, err := sevdeskSettingsOf(src.Settings)
	if err != nil {
		return Discovery{}, err
	}
	c := k.client(src)
	legacy, err := c.legacy(ctx)
	if err != nil {
		return Discovery{}, err
	}
	// probe is a test, or a sync of settings no test recorded: it asks each
	// chosen list. A sync of recorded settings asks only the late lists they
	// don't name (sevdeskTable's late), and so asked says it asked any.
	probe := !src.ForSync || settings.Unreadable == nil
	unreadable, previews, asked := maps.Clone(settings.Unreadable), map[string][]json.RawMessage{}, probe
	if probe {
		unreadable = map[string]string{}
	}
	// unanswered are why the late lists that gave no answer didn't.
	unanswered := map[string]string{}
	limit := 5
	if src.ForSync {
		limit = 1
	}
	for _, t := range sevdeskTables {
		_, recorded := unreadable[t.name]
		if !settings.chosen(t.name) || legacy && t.system2 != "" || !probe && (recorded || !t.late) {
			continue
		}
		asked = true
		rows, reason, err := c.probe(ctx, t, limit)
		noAnswer, alone := oneTables(ctx, err)
		switch {
		// A rate limit is the token's, so every list's.
		case alone && t.late && !errors.Is(err, errSevdeskLimited):
			// sevdesk may be down: the lists after this one are asked once each.
			c.serverRetries = 0
			unanswered[t.name] = noAnswer
		case err != nil:
			return Discovery{}, err
		case reason != "":
			unreadable[t.name] = reason
		default:
			previews[t.name] = rows
		}
	}
	objects := make([]saasTable, 0, len(sevdeskTables))
	for _, t := range sevdeskTables {
		objects = append(objects, saasTable{t.name, t.key})
	}
	// why is why a table can't be read, empty when it can.
	why := func(name string) string {
		if t, _ := sevdeskTableNamed(name); legacy && t.system2 != "" {
			return t.system2
		}
		return cmp.Or(unreadable[name], unanswered[name])
	}
	d := saasDiscovery(objects, func(name string) bool {
		_, out := unreadable[name]
		return !out && why(name) == ""
	}, sevdeskForeignKeys)
	for i, u := range d.Unavailable {
		d.Unavailable[i].Reason = why(u.Name)
		if unanswered[u.Name] != "" {
			d.Passing = append(d.Passing, u.Name)
		}
	}
	for i := range d.Tables {
		if t, _ := sevdeskTableNamed(d.Tables[i].Name); strings.Contains(t.key, ",") {
			d.Tables[i].PrimaryKey = strings.Split(t.key, ",")
		}
	}
	if !src.ForSync {
		for i := range d.Tables {
			d.Tables[i].Preview = previews[d.Tables[i].Name]
		}
	}
	if legacy {
		d.Warnings = append(d.Warnings, "this account still uses sevdesk's bookkeeping system 1.0; booking accounts come from accounting types")
	}
	if asked {
		d.Settings = encodeJSON(SevdeskSettings{Tables: settings.Tables, Files: settings.Files, Unreadable: unreadable})
	}
	return d, nil
}

func (k *sevdeskKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return k.SyncDocuments(ctx, src, table, w, noDocuments{})
}

// SyncDocuments reads table, then offers the files its rows name.
func (k *sevdeskKind) SyncDocuments(ctx context.Context, src Source, table Table, w RowWriter, docs DocumentWriter) (Table, error) {
	t, ok := sevdeskTableNamed(table.Name)
	if !ok {
		return table, invalid("sevdesk has no table %q", table.Name)
	}
	settings, err := sevdeskSettingsOf(src.Settings)
	if err != nil {
		return table, err
	}
	var stopped error // the writer's own failure, which is no answer of sevdesk's
	c, files := k.client(src), sevdeskFilesOf(t.name)
	r := c.reader(t, func(row map[string]any) error {
		if files != nil && settings.Files {
			files.add(row)
		}
		stopped = w.Write(row)
		return stopped
	})
	alone := t.late
	if err = r.all(ctx); err == nil {
		// Rows beyond the list are the table's own extra, late or not.
		alone, err = true, r.referenced(ctx, settings)
	}
	// Discover found rows here this sync; none now is a read gone wrong.
	if err == nil && t.fixed != "" && len(r.seen) == 0 {
		err = refused(fmt.Errorf("%s listed no rows", t.path), "sevdesk listed no %s; Helix will read them again", t.fixed)
	}
	if alone && stopped == nil {
		err = tableAlone(ctx, t.name, err)
	}
	if err == nil && files != nil {
		err = c.offer(ctx, files, docs)
	}
	return table, err
}

// client is a read of src's token, paced with every other read of it.
func (k *sevdeskKind) client(src Source) *sevdeskClient {
	key := strings.TrimSpace(src.Secret)
	return &sevdeskClient{base: k.base, http: k.http, key: key, pace: k.pace(key), serverRetries: sevdeskServerRetries, noPDF: &k.noPDF}
}

// pace is key's limiter, shared by every read of the key in this
// process (keyPaces).
func (k *sevdeskKind) pace(key string) *rate.Limiter {
	return k.paces.of(key, rate.Every(sevdeskEvery), 1)
}

// sevdeskClient sends one token's requests.
type sevdeskClient struct {
	base, key string
	http      *http.Client
	pace      *rate.Limiter
	// serverRetries is how often it asks again after a server error or a
	// dropped connection.
	serverRetries int
	once          bool // get repeats nothing, whatever the answer
	noPDF         *sync.Map
}

// errSevdeskLimited marks the refusal of a request sevdesk's rate limit
// stopped.
var errSevdeskLimited = errors.New("sevdesk limits the token's requests")

// errSevdeskSilent marks a request sevdesk gave no answer to: no connection,
// a broken one or an HTTP 5xx.
var errSevdeskSilent = errors.New("sevdesk did not answer")

// get sends one paced GET. A rejected token is an AuthError; a rate limit
// is waited out (all of its Retry-After, else retryBackoff's doubling) up to
// maxRetries times unless longWait says it asks too long, and then refused
// with when it lifts; a server error or a dropped connection (resend) is
// asked again serverRetries times, since sevdesk may block a token for the
// errors it causes. A client of once does none of these. Any other answer
// comes back as it is.
func (c *sevdeskClient) get(ctx context.Context, path string, query url.Values) (int, []byte, error) {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	for attempt := 0; ; attempt++ {
		if err := awaitTurn(ctx, c.pace); err != nil {
			return 0, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header = http.Header{"Authorization": {c.key}, "Accept": {"application/json"}, "User-Agent": {"Helix Foundry"}}
		res, err := c.http.Do(req)
		if err != nil {
			if !c.once && attempt < c.serverRetries {
				if err = resend(ctx, req, attempt, err); err == nil {
					continue
				}
			}
			// The URL holds no secret, but an error never names more than it must.
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			return 0, nil, refused(errors.Join(errSevdeskSilent, err), "could not reach sevdesk; try again")
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, maxPageBytes))
		res.Body.Close()
		if err != nil {
			if !c.once && attempt < c.serverRetries {
				if err = resend(ctx, req, attempt, err); err == nil {
					continue
				}
			}
			return 0, nil, refused(errors.Join(errSevdeskSilent, err), "could not read sevdesk's answer; try again")
		}
		status, retryAfter := res.StatusCode, res.Header.Get("Retry-After")
		switch {
		case status == http.StatusUnauthorized:
			return 0, nil, rejectedCredential("sevdesk", nil, "sevdesk rejected the API token; copy the current one from Erweiterungen › API")
		case status == http.StatusTooManyRequests:
			if c.once || attempt >= maxRetries || longWait(ctx, retryAfter) {
				return 0, nil, refused(errors.Join(errSevdeskLimited, rateLimitOf(res.Header)), "sevdesk is limiting requests; Helix will try again when it allows more")
			}
		case status >= 500:
			if c.once || attempt >= c.serverRetries {
				return 0, nil, refused(errors.Join(errSevdeskSilent, fmt.Errorf("HTTP %d for %s", status, path)), "sevdesk failed to answer; Helix will retry")
			}
			retryAfter = ""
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

// legacy reads the account's bookkeeping system version: true for 1.0,
// whose booking accounts are accounting types. A token without API access
// (a tariff below Buchhaltung Pro) is refused.
func (c *sevdeskClient) legacy(ctx context.Context) (bool, error) {
	const path = "/Tools/bookkeepingSystemVersion"
	status, body, err := c.get(ctx, path, nil)
	switch {
	case err != nil:
		return false, err
	case status == http.StatusForbidden:
		return false, refused(nil, "sevdesk refused API access; the API needs the Buchhaltung Pro tariff or higher")
	case status != http.StatusOK:
		return false, refused(fmt.Errorf("HTTP %d", status), "sevdesk answered HTTP %d for %s; try again", status, path)
	}
	var answer struct {
		Objects struct {
			Version string `json:"version"`
		} `json:"objects"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.Objects.Version == "" {
		return false, fmt.Errorf("sevdesk %s: no version in its answer", path)
	}
	return answer.Objects.Version == "1.0", nil
}

// sevdeskUnreadable is why a list's answer of status means the token can't
// read it; empty when the status says nothing of the kind.
func sevdeskUnreadable(t sevdeskTable, status int) string {
	switch {
	case status == http.StatusForbidden:
		return fmt.Sprintf("the sevdesk user this token belongs to may not read %s; use an administrator's API token",
			strings.ReplaceAll(t.name, "_", " "))
	case t.unpublished && (status == http.StatusNotFound || status == http.StatusBadRequest):
		return fmt.Sprintf("sevdesk no longer serves %s, which is not part of its published API", t.path)
	}
	return ""
}

// list reads one answer of t's list with query: its rows as sevdesk wrote
// them, and the count countAll asked for (-1 when it gave none). A list
// the token can't read is refused saying why.
func (c *sevdeskClient) list(ctx context.Context, t sevdeskTable, query url.Values) ([]map[string]any, int, error) {
	status, body, err := c.get(ctx, t.path, query)
	if err != nil {
		return nil, 0, err
	}
	if reason := sevdeskUnreadable(t, status); reason != "" {
		return nil, 0, refused(nil, "%s", reason)
	}
	return sevdeskAnswer(t, query, status, body)
}

// probe asks t's list for up to limit rows: the rows as the table holds
// them, or why the token can't read it.
func (c *sevdeskClient) probe(ctx context.Context, t sevdeskTable, limit int) ([]json.RawMessage, string, error) {
	if t.read == sevdeskBalances {
		return c.probeBalance(ctx, t)
	}
	query := t.query
	if t.read != sevdeskOneAnswer {
		query = sevdeskPageQuery(query, limit, 0)
	}
	status, body, err := c.get(ctx, t.path, query)
	if err != nil {
		return nil, "", err
	}
	if reason := sevdeskUnreadable(t, status); reason != "" {
		return nil, reason, nil
	}
	rows, _, err := sevdeskAnswer(t, query, status, body)
	if err != nil {
		return nil, "", err
	}
	if t.fixed != "" && len(rows) == 0 {
		return nil, fmt.Sprintf("sevdesk lists no %s for this account", t.fixed), nil
	}
	previews := make([]json.RawMessage, 0, min(len(rows), 5))
	for _, row := range rows[:min(len(rows), 5)] {
		previews = append(previews, encodeJSON(sevdeskRow(row)))
	}
	return previews, "", nil
}

// sevdeskAnswer decodes one answer of t's list: its rows and its count (-1
// when it gave none). Another status than 200 fails: a 400, which a query
// of ours caused, for good; the others worded for the customer.
func sevdeskAnswer(t sevdeskTable, query url.Values, status int, body []byte) ([]map[string]any, int, error) {
	switch {
	case status == http.StatusBadRequest:
		return nil, 0, fmt.Errorf("sevdesk %s refused the query %s: %.300s", t.path, query.Encode(), body)
	case status != http.StatusOK:
		return nil, 0, refused(fmt.Errorf("HTTP %d: %.300s", status, body), "sevdesk answered HTTP %d for %s; try again", status, t.path)
	}
	var answer struct {
		Objects *[]json.RawMessage `json:"objects"`
		Total   json.RawMessage    `json:"total"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, 0, fmt.Errorf("decode sevdesk %s: %w", t.path, err)
	}
	if answer.Objects == nil {
		return nil, 0, fmt.Errorf("sevdesk %s: the answer has no objects", t.path)
	}
	rows := make([]map[string]any, 0, len(*answer.Objects))
	for _, raw := range *answer.Objects {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var row map[string]any
		if err := dec.Decode(&row); err != nil || row == nil {
			return nil, 0, fmt.Errorf("sevdesk %s: a row that is not an object", t.path)
		}
		rows = append(rows, row)
	}
	if len(answer.Total) == 0 || string(answer.Total) == "null" {
		return rows, -1, nil
	}
	total, err := strconv.Atoi(strings.Trim(string(answer.Total), `"`))
	if err != nil || total < 0 {
		return nil, 0, fmt.Errorf("sevdesk %s: total %s is not a count", t.path, answer.Total)
	}
	return rows, total, nil
}

// sevdeskPageQuery is query with a page of limit rows from offset, counted.
// Every list call names its limit: without one sevdesk answers a few rows.
func sevdeskPageQuery(query url.Values, limit, offset int) url.Values {
	q := maps.Clone(query)
	if q == nil {
		q = url.Values{}
	}
	q.Set("limit", strconv.Itoa(limit))
	q.Set("offset", strconv.Itoa(offset))
	q.Set("countAll", "true")
	return q
}

// count is how many rows t's list holds with query.
func (c *sevdeskClient) count(ctx context.Context, t sevdeskTable, query url.Values) (int, error) {
	_, total, err := c.list(ctx, t, sevdeskPageQuery(query, 1, 0))
	if err == nil && total < 0 {
		err = fmt.Errorf("sevdesk %s: no count in its answer", t.path)
	}
	return total, err
}

// sevdeskAccountLists are the lists account reads while every table syncs.
var sevdeskAccountLists = []string{"contacts", "invoices", "vouchers", "check_accounts", "parts", "tags"}

// account is the sevdesk client (account) the token reads, from the first
// row of the first list that holds one: a few lists while every table
// syncs, else the chosen ones sevdesk pages (so no list the settings leave
// out is asked), leaving out lists the last test found unreadable; empty
// for an account that holds none.
func (c *sevdeskClient) account(ctx context.Context, s SevdeskSettings) (string, error) {
	names := sevdeskAccountLists
	if len(s.Tables) > 0 {
		names = s.Tables
	}
	for _, name := range names {
		t, ok := sevdeskTableNamed(name)
		if _, out := s.Unreadable[name]; !ok || out || t.unpublished || t.fixed != "" || t.read != sevdeskPaged && t.read != sevdeskWindowed {
			continue
		}
		rows, _, err := c.list(ctx, t, sevdeskPageQuery(t.query, 1, 0))
		if err != nil {
			return "", err
		}
		if len(rows) == 0 {
			continue
		}
		client, _ := rows[0]["sevClient"].(map[string]any)
		if id, ok := client["id"]; ok && id != nil && fmt.Sprint(id) != "" {
			return fmt.Sprint(id), nil
		}
		return "", fmt.Errorf("sevdesk %s: a row names no client", t.path)
	}
	return "", nil
}

// sevdeskReader reads one table's rows once each: seen holds the ids it
// wrote, and write takes each row as the table holds it.
type sevdeskReader struct {
	c     *sevdeskClient
	t     sevdeskTable
	seen  map[uint64]struct{}
	write func(map[string]any) error
}

func (c *sevdeskClient) reader(t sevdeskTable, write func(map[string]any) error) *sevdeskReader {
	return &sevdeskReader{c: c, t: t, seen: map[uint64]struct{}{}, write: write}
}

// all reads every row of the table.
func (r *sevdeskReader) all(ctx context.Context) error {
	switch r.t.read {
	case sevdeskPaged:
		if err := r.paged(ctx, r.t.query, r.seen); err != nil || r.t.also == nil {
			return err
		}
		// Its own found: each query's ids reach its own count.
		return r.paged(ctx, r.t.also, map[uint64]struct{}{})
	case sevdeskWindowed:
		return r.windowed(ctx, r.t.query)
	case sevdeskOneAnswer:
		rows, _, err := r.c.list(ctx, r.t, r.t.query)
		if err != nil {
			return err
		}
		_, err = r.emit(rows)
		return err
	case sevdeskBalances:
		return r.balances(ctx)
	}
	return fmt.Errorf("sevdesk %s: no way to read it (%d)", r.t.name, r.t.read)
}

// emit writes each row the reader hasn't, as the table holds it, and
// returns every row's id.
func (r *sevdeskReader) emit(rows []map[string]any) ([]uint64, error) {
	ids := make([]uint64, 0, len(rows))
	for _, raw := range rows {
		row := sevdeskRow(raw)
		id, err := strconv.ParseUint(fmt.Sprint(row[r.t.key]), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("sevdesk %s: a row whose %s %v is not an id", r.t.path, r.t.key, row[r.t.key])
		}
		ids = append(ids, id)
		if _, done := r.seen[id]; done {
			continue
		}
		r.seen[id] = struct{}{}
		if err := r.write(row); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// paged reads every row of the list with query by offset, recording each
// id it returned in found (the reader's seen for a whole list). Rows that
// move while it pages can repeat or be skipped, so the list is read again
// at other page sizes until found holds as many ids as sevdesk counts, and
// the read fails when it never does. An unpublished list that gives no
// count is read once.
func (r *sevdeskReader) paged(ctx context.Context, query url.Values, found map[uint64]struct{}) error {
	total := -1
	for _, size := range []int{sevdeskPage, sevdeskPage - 1, sevdeskPage - 3, sevdeskPage - 9} {
		for offset, pages := 0, 0; ; offset, pages = offset+size, pages+1 {
			if pages == maxSevdeskPages {
				return fmt.Errorf("sevdesk %s: more than %d pages", r.t.path, maxSevdeskPages)
			}
			rows, n, err := r.c.list(ctx, r.t, sevdeskPageQuery(query, size, offset))
			if err != nil {
				return err
			}
			if n < 0 && !r.t.unpublished {
				return fmt.Errorf("sevdesk %s: no count in its answer", r.t.path)
			}
			total = n
			ids, err := r.emit(rows)
			if err != nil {
				return err
			}
			for _, id := range ids {
				found[id] = struct{}{}
			}
			if len(rows) < size {
				break
			}
		}
		if total < 0 || len(found) >= total {
			return nil
		}
	}
	return refused(fmt.Errorf("%d of %d ids after 4 reads", len(found), total),
		"sevdesk returned %s incompletely (%d of %d); Helix will read it again", r.t.name, len(found), total)
}

// windowed reads every row of the list with query, from sevdeskEpoch to a
// day from now, by windows of creation time (createAfter, createBefore).
// A list that holds rows created before the epoch, or that ignores the
// filter, fails the read before it starts.
func (r *sevdeskReader) windowed(ctx context.Context, query url.Values) error {
	q := maps.Clone(query)
	if q == nil {
		q = url.Values{}
	}
	q.Set("createBefore", strconv.FormatInt(sevdeskEpoch.Unix(), 10))
	before, err := r.c.count(ctx, r.t, q)
	if err != nil {
		return err
	}
	if before > 0 {
		return refused(fmt.Errorf("%d rows created before %s", before, sevdeskEpoch.Format(time.DateOnly)),
			"sevdesk listed %s created before sevdesk existed; Helix can't read %s by creation time", r.t.name, r.t.name)
	}
	return r.window(ctx, query, sevdeskEpoch.Unix(), time.Now().Add(24*time.Hour).Unix())
}

// window reads the rows created from lo to hi, Unix seconds, both
// included. sevdesk's documentation says both that its filters include
// their bounds and that they don't, so a window asks a second more each
// way and rows read twice are written once. A window of at most a page is
// read in one answer; a larger one is split, and one second too large to
// split is paged (paged), its count the target.
func (r *sevdeskReader) window(ctx context.Context, query url.Values, lo, hi int64) error {
	q := maps.Clone(query)
	if q == nil {
		q = url.Values{}
	}
	q.Set("createAfter", strconv.FormatInt(lo-1, 10))
	q.Set("createBefore", strconv.FormatInt(hi+1, 10))
	rows, total, err := r.c.list(ctx, r.t, sevdeskPageQuery(q, sevdeskPage, 0))
	switch {
	case err != nil:
		return err
	case total < 0:
		return fmt.Errorf("sevdesk %s: no count in its answer", r.t.path)
	case total <= sevdeskPage && len(rows) < total:
		return refused(fmt.Errorf("a page of %d rows counted %d", len(rows), total),
			"sevdesk returned %s incompletely (%d of %d); Helix will read it again", r.t.name, len(rows), total)
	case total <= sevdeskPage:
		_, err := r.emit(rows)
		return err
	case lo == hi:
		return r.paged(ctx, q, map[uint64]struct{}{})
	}
	parts := min(max(2, (total+sevdeskPage*4/5-1)/(sevdeskPage*4/5)), sevdeskSplit, int(hi-lo+1))
	step := (hi - lo + int64(parts)) / int64(parts)
	for from := lo; from <= hi; from += step {
		if err := r.window(ctx, query, from, min(from+step-1, hi)); err != nil {
			return err
		}
	}
	return nil
}

// sevdeskBooks is where sevdesk keeps its accounts' books (Germany and
// Austria alike): the day a month ends there.
var sevdeskBooks = func() *time.Location {
	if l, err := time.LoadLocation("Europe/Berlin"); err == nil {
		return l
	}
	return time.UTC
}()

// sevdeskNow is the time a read of balances takes as now. Tests replace it.
var sevdeskNow = time.Now

// sevdeskMaxBalances are the balances one read of the table asks for: 20
// minutes at sevdesk's pace. Tests lower it.
var sevdeskMaxBalances = 3600

// balances writes each check account's balance at the end of each month,
// from the month of its first transaction to this month, whose row is its
// balance so far. An account without a transaction has this month's row
// alone. sevdesk's balance at a day is the sum of the transactions it knows
// up to it, so a day's balance inside a month is its month's start plus
// that month's transactions to the day; asking every day would cost a
// request a day an account.
//
// The transactions' list, read whole, says each account's months. Only
// those with a transaction, and this month, are asked for: another month
// ends as the one before it. A value date that is no date, or lies before
// sevdeskEpoch or after this month, is a slip of a hand (0024-05-01) and
// names no month, while its amount is in every balance sevdesk gives. An
// account can so ask no more months than there are since sevdeskEpoch, and
// a read of more than sevdeskMaxBalances is refused before it asks one.
func (r *sevdeskReader) balances(ctx context.Context) error {
	accountsTable, _ := sevdeskTableNamed("check_accounts")
	type account struct {
		id       string
		currency any
		months   map[time.Time]bool
	}
	now := sevdeskNow().In(sevdeskBooks)
	this := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	var accounts []*account
	byID := map[string]*account{}
	err := r.c.reader(accountsTable, func(row map[string]any) error {
		a := &account{id: fmt.Sprint(row["id"]), currency: row["currency"], months: map[time.Time]bool{this: true}}
		accounts, byID[a.id] = append(accounts, a), a
		return nil
	}).all(ctx)
	if err != nil || len(accounts) == 0 {
		return err
	}
	transactions, _ := sevdeskTableNamed("check_account_transactions")
	err = r.c.reader(transactions, func(row map[string]any) error {
		a := byID[fmt.Sprint(row["check_account_id"])]
		day, err := time.Parse(time.DateOnly, fmt.Sprint(row["value_date"]))
		if a == nil || err != nil || day.Before(sevdeskEpoch) {
			return nil
		}
		if month := day.AddDate(0, 0, 1-day.Day()); month.Before(this) {
			a.months[month] = true
		}
		return nil
	}).all(ctx)
	if err != nil {
		return err
	}
	asks := 0
	for _, a := range accounts {
		asks += len(a.months)
	}
	if asks > sevdeskMaxBalances {
		return tableLimit(nil, "table %s can't be synced: its check accounts' history takes %d balances, and a sync asks sevdesk for at most %d; leave it out in the connection's settings if you don't need it",
			r.t.name, asks, sevdeskMaxBalances)
	}
	for _, a := range accounts {
		var balance json.Number
		first := slices.MinFunc(slices.Collect(maps.Keys(a.months)), time.Time.Compare)
		for month := first; !month.After(this); month = month.AddDate(0, 1, 0) {
			day := month.AddDate(0, 1, -1).Format(time.DateOnly)
			if a.months[month] {
				var (
					status int
					err    error
				)
				if status, balance, err = r.c.balance(ctx, a.id, day); err != nil {
					return err
				}
				if status != http.StatusOK {
					return sevdeskBalanceRefused(r.t, status)
				}
			}
			if err := r.write(map[string]any{"check_account_id": a.id, "day": day, "balance": balance, "currency": a.currency}); err != nil {
				return err
			}
		}
	}
	return nil
}

// balance is check account id's balance at the end of day, exact, with
// sevdesk's status: another than 200 comes back without a balance.
func (c *sevdeskClient) balance(ctx context.Context, id, day string) (int, json.Number, error) {
	path := "/CheckAccount/" + url.PathEscape(id) + "/getBalanceAtDate"
	status, body, err := c.get(ctx, path, url.Values{"date": {day}})
	if err != nil || status != http.StatusOK {
		return status, "", err
	}
	var answer struct {
		Objects json.RawMessage `json:"objects"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return 0, "", fmt.Errorf("decode sevdesk %s: %w", path, err)
	}
	balance := strings.Trim(string(answer.Objects), `"`)
	if !sevdeskDecimalRE.MatchString(balance) {
		return 0, "", fmt.Errorf("sevdesk %s: balance %.40s is not a number", path, answer.Objects)
	}
	return status, json.Number(balance), nil
}

// sevdeskBalanceRefused is why a balance's answer of status fails its read.
func sevdeskBalanceRefused(t sevdeskTable, status int) error {
	if reason := sevdeskUnreadable(t, status); reason != "" {
		return refused(nil, "%s", reason)
	}
	return refused(fmt.Errorf("HTTP %d", status), "sevdesk answered HTTP %d for a check account's balance; try again", status)
}

// probeBalance reads one check account's balance this month so far: the
// balances' preview, or why the token can't read them.
func (c *sevdeskClient) probeBalance(ctx context.Context, t sevdeskTable) ([]json.RawMessage, string, error) {
	query := sevdeskPageQuery(nil, 1, 0)
	status, body, err := c.get(ctx, t.path, query)
	if err != nil {
		return nil, "", err
	}
	if reason := sevdeskUnreadable(t, status); reason != "" {
		return nil, reason, nil
	}
	rows, _, err := sevdeskAnswer(t, query, status, body)
	if err != nil || len(rows) == 0 {
		return nil, "", err
	}
	now := sevdeskNow().In(sevdeskBooks)
	day := time.Date(now.Year(), now.Month()+1, 0, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	id := fmt.Sprint(rows[0]["id"])
	status, balance, err := c.balance(ctx, id, day)
	switch {
	case err != nil:
		return nil, "", err
	case sevdeskUnreadable(t, status) != "":
		return nil, sevdeskUnreadable(t, status), nil
	case status != http.StatusOK:
		return nil, "", sevdeskBalanceRefused(t, status)
	}
	row := map[string]any{"check_account_id": id, "day": day, "balance": balance, "currency": rows[0]["currency"]}
	return []json.RawMessage{encodeJSON(row)}, "", nil
}

// referenced writes, after the list, each row a voucher position names by
// t's refs that the list left out, read on its own (path/{id}): sevdesk
// lists a hundred DATEV accounts of the thousands a chart holds, and leaves
// retired accounting types out of their list. It reads the voucher
// positions only while the settings sync them and the token can read them,
// and an id sevdesk no longer has is skipped.
func (r *sevdeskReader) referenced(ctx context.Context, s SevdeskSettings) error {
	if r.t.refs == "" || !s.chosen("voucher_positions") {
		return nil
	}
	if _, out := s.Unreadable["voucher_positions"]; out {
		return nil
	}
	positions, _ := sevdeskTableNamed("voucher_positions")
	column := snakeCase(r.t.refs) + "_id"
	named := map[uint64]bool{}
	err := r.c.reader(positions, func(row map[string]any) error {
		if id, err := strconv.ParseUint(fmt.Sprint(row[column]), 10, 64); err == nil {
			named[id] = true
		}
		return nil
	}).all(ctx)
	if err != nil {
		return err
	}
	ids := slices.Sorted(maps.Keys(named))
	for _, id := range ids {
		if _, done := r.seen[id]; done {
			continue
		}
		path := r.t.path + "/" + strconv.FormatUint(id, 10)
		status, body, err := r.c.get(ctx, path, nil)
		if err != nil {
			return err
		}
		if status == http.StatusNotFound || status == http.StatusBadRequest {
			continue
		}
		if reason := sevdeskUnreadable(r.t, status); reason != "" {
			return refused(nil, "%s", reason)
		}
		rows, _, err := sevdeskAnswer(r.t, nil, status, body)
		if err != nil {
			return err
		}
		if _, err := r.emit(rows); err != nil {
			return err
		}
	}
	return nil
}

// sevdeskPolymorphic are references whose object's type varies: the type
// is kept beside the id, as <name>_type.
var sevdeskPolymorphic = map[string]bool{"object": true, "origin": true, "baseObject": true}

var (
	sevdeskDecimalRE = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
	sevdeskStampRE   = regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2})T[0-9]{2}:[0-9]{2}:[0-9]{2}(Z|[+-][0-9]{2}:[0-9]{2})$`)
)

// sevdeskDays are the fields that hold a day, which sevdesk sends as a time
// where the account keeps its books: midnight when a person chose the day,
// any other time when an API client sent one or sevdesk took the day from
// the clock (a credit note made from an invoice), so one column holds both.
var sevdeskDays = map[string]bool{
	"invoiceDate": true, "deliveryDate": true, "deliveryDateUntil": true, "creditNoteDate": true, "orderDate": true,
	"voucherDate": true, "payDate": true, "paymentDeadline": true, "valueDate": true, "entryDate": true, "bookingDate": true,
}

// sevdeskDecimal says a field holds an amount, a rate or a quantity, which
// sevdesk sends as a decimal string.
func sevdeskDecimal(field string) bool {
	switch field {
	case "amount", "amountPaid", "paidAmount", "quantity", "taxRate", "balance", "stock", "discount", "currencyRate":
		return true
	}
	return strings.HasPrefix(field, "sum") || strings.HasPrefix(field, "price")
}

// sevdeskRow is a row as its table holds it: fields in snake_case, create
// and update as created_at and updated_at, a reference as <name>_id (and
// <name>_type when its type varies), the client and object name dropped,
// amounts as exact numbers, and a day (sevdeskDays) sent as a time where
// the account keeps its books ("2024-04-08T00:00:00+02:00") as that day
// (2024-04-08), whatever the time, never moved to UTC, which would put it
// on the day before. Other times stay as sevdesk sent them.
func sevdeskRow(raw map[string]any) map[string]any {
	row := make(map[string]any, len(raw))
	for field, value := range raw {
		switch field {
		case "objectName", "sevClient":
			continue
		case "create":
			row["created_at"] = value
			continue
		case "update":
			row["updated_at"] = value
			continue
		}
		name := snakeCase(field)
		if ref, ok := value.(map[string]any); ok && ref["id"] != nil && ref["objectName"] != nil {
			row[name+"_id"] = ref["id"]
			if sevdeskPolymorphic[field] {
				row[name+"_type"] = ref["objectName"]
			}
			continue
		}
		if s, ok := value.(string); ok {
			if m := sevdeskStampRE.FindStringSubmatch(s); m != nil && sevdeskDays[field] {
				value = m[1]
			} else if sevdeskDecimal(field) && sevdeskDecimalRE.MatchString(s) {
				value = json.Number(s)
			}
		}
		row[name] = value
	}
	return row
}
