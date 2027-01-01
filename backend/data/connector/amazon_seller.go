package connector

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/snapshot"
)

// The amazon_seller kind reads an Amazon seller account through the Selling
// Partner API, as the seller's own private (self-authorized) app: its LWA
// client id, client secret and a refresh token, in one region (NA, EU or
// FE) and the marketplaces chosen there (none is every one the seller sells
// in). It keeps no buyer details: no Orders API, the order reports' ship
// city and postal code are dropped (state and country stay), and the one
// report behind a Restricted Data Token, the optional VAT transactions',
// keeps a fixed list of columns that leaves the buyer's out
// (amazon_seller_vat.go).
//
// Bulk history comes from Amazon's reports (orders, settlements, returns,
// listings), Finances (transactions, payouts) and Data Kiosk (sales and
// traffic by day). The owner may add optional tables (settings.extra_tables,
// amazon_seller_streams.go): each transaction's fee breakdowns, flat, and
// report streams of fees, storage, reimbursements, removals, stranded
// inventory, replacements, the seller's service metrics and VAT
// transactions. Every date-windowed table starts at the history start
// (settings.history_start, stored as a date: two years before the connector
// was made unless the owner chose one), clamped to what Amazon serves:
// order reports show orders under two years old, so older windows read the
// archived-orders report (amazonArchiveAge); transactions, payouts and
// sales and traffic reach back two years (amazonFinanceFloor,
// amazonKioskRange); settlement reports are kept 90 days. Since a full read
// replaces a table's rows, while the history start is older than Amazon
// serves it keeps every stored transaction, payout and sales and traffic
// day from before what Amazon serves, those before the history start
// included, and it keeps every settlement line it doesn't read again (a
// settlement's report is written once): a marketplace left out later keeps
// its settlements, and a settlement a newer report gives with fewer lines
// keeps the extra ones, as change reads do.
//
// Change reads (Pro and up; Free reads in full once a day) re-read what
// Amazon restates: orders updated since the cursor (one last-update report),
// transactions posted in the last 48 hours, and every 4 hours the last 30
// days of transactions and returns and the last 60 days of sales and
// traffic (returns metrics settle about 45 days late); settlement reports
// not read yet; listings read in full every 4 hours and catalog items every
// 24. Nothing at Amazon reports deletes, and the windowed tables never treat
// a row that left the window as one.
//
// Amazon cancels a report it has no data for, and some fail: such a period
// is unread (amazonRead.reports), never read as empty, and so is a marketplace
// whose sales and traffic Amazon won't give (amazonRead.kiosk). Its stored rows
// stay, the table's covered days leave it out and the sync names it. A retry of a
// full read keeps the tables an earlier attempt read (KeepsFullRead) and
// reads the reports it had accepted for the one it failed on.
//
// Limits this kind can't lift without changes the owner hasn't approved:
//   - Every full read, the daily reconcile included, reads the whole history
//     of the tables every connector reads again, closed settlement months
//     and order windows included (the optional report streams read only
//     their last report_months, keeping closed months): about one
//     report a minute after a burst of 15 (getReportDocument's 0.0167 rps),
//     so two years cost about 1.5 hours of the app's report quota a day.
//   - A full read goes on over the sync's attempts, each at most
//     foundry.sync.timeout (2 hours), then starts again at the next sync, so
//     a history start too far back may never finish: a test warns of it
//     (amazonFirstReadWarning), and a local install can raise the timeout.
//   - The secret holds the client secret and the refresh token together: an
//     edit that changes either enters both. Amazon makes the client secret
//     rotate every 180 days.

var (
	_ FullReadSpacer  = (*amazonSellerKind)(nil)
	_ FullReadResumer = (*amazonSellerKind)(nil)
	_ Targeted        = (*amazonSellerKind)(nil)
)

// amazonRegion is a Selling Partner API region: the host it reads and the
// marketplaces it holds.
type amazonRegion string

const (
	amazonNA amazonRegion = "na"
	amazonEU amazonRegion = "eu"
	amazonFE amazonRegion = "fe"
)

// amazonMarketplaces are each region's marketplaces by id, with their
// countries, as Amazon lists them (docs/marketplace-ids).
var amazonMarketplaces = map[amazonRegion]map[string]string{
	amazonNA: {"A2EUQ1WTGCTBG2": "CA", "ATVPDKIKX0DER": "US", "A1AM78C64UM0Y8": "MX", "A2Q3Y263D00KWC": "BR"},
	amazonEU: {"A28R8C7NBKEWEA": "IE", "A1RKKUPIHCS9HS": "ES", "A1F83G8C2ARO7P": "UK", "A13V1IB3VIYZZH": "FR",
		"AMEN7PMS3EDWL": "BE", "A1805IZSGTT6HS": "NL", "A1PA6795UKMFR9": "DE", "APJ6JRA9NG5V4": "IT", "A2NODRKZP88ZB9": "SE",
		"AE08WJ6YKNBMC": "ZA", "A1C3SOZRARQ6R3": "PL", "ARBP9OOSHTCHU": "EG", "A33AVAJ2PDY3EV": "TR", "A17E79C6D8DWNP": "SA",
		"A2VIGQ35RCS4UG": "AE", "A21TJRUUN4KGV": "IN"},
	amazonFE: {"A19VAU5U5O7RUS": "SG", "A39IBJ37TRP1C6": "AU", "A1VC38T7YXB528": "JP"},
}

const (
	amazonClientIDPrefix     = "amzn1.application-oa2-client."
	amazonClientSecretPrefix = "amzn1.oa2-cs.v1."
	amazonRefreshTokenPrefix = "Atzr|"
	// amazonHistoryYears is the default history: two years before the
	// connector is made, as long as every table but settlements serves.
	amazonHistoryYears = 2
)

// amazonEarliestHistory is the earliest history start a connector takes.
var amazonEarliestHistory = time.Date(2015, 1, 1, 0, 0, 0, 0, time.UTC)

// amazonArchiveAge is how old an order is before Amazon's order reports
// leave it out ("order reports only support orders that are less than two
// years old"): order windows older than it read the archived-orders report.
const amazonArchiveAge = 2 * 365 * 24 * time.Hour

// AmazonSellerSettings are an Amazon seller connector's settings: the
// selling region, the marketplaces read (none is every one the seller sells
// in there), the private app's LWA client id, and the first day of history
// the date-windowed tables read, stored as a date. ExtraTables are the
// optional tables chosen (amazonOptional), in display order, and
// ReportMonths how many months a dated report stream's full read asks for
// (0 is amazonReportMonths; kept only with a dated stream chosen).
type AmazonSellerSettings struct {
	Region         string   `json:"region"`
	MarketplaceIDs []string `json:"marketplace_ids,omitempty"`
	ClientID       string   `json:"client_id"`
	HistoryStart   string   `json:"history_start"`
	ExtraTables    []string `json:"extra_tables,omitempty"`
	ReportMonths   int      `json:"report_months,omitempty"`
}

// offers says the settings read table t: every connector reads it, or the
// owner chose it.
func (s AmazonSellerSettings) offers(t amazonTable) bool {
	return !t.optional || slices.Contains(s.ExtraTables, t.name)
}

// amazonSellerSecret is the sealed credential, as JSON: the app's client
// secret and the seller's refresh token, both write-only.
type amazonSellerSecret struct {
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
}

// AmazonSellerSecret is the sealed credential for a client secret and a
// refresh token: empty when both are blank (an edit that keeps the stored
// one), else their JSON, which Prepare checks, refusing one alone.
func AmazonSellerSecret(clientSecret, refreshToken string) string {
	clientSecret, refreshToken = strings.TrimSpace(clientSecret), strings.TrimSpace(refreshToken)
	if clientSecret == "" && refreshToken == "" {
		return ""
	}
	return string(encodeJSON(amazonSellerSecret{ClientSecret: clientSecret, RefreshToken: refreshToken}))
}

// amazonFollow is how a change read follows a table.
type amazonFollow int

const (
	// amazonFull: every sync reads the table in full, or the first once
	// `every` has passed (FullReadEvery).
	amazonFull amazonFollow = iota
	// amazonUpdated: orders Amazon says were updated since the cursor.
	amazonUpdated
	// amazonRecent: the last recentDays again, at most every `every`
	// (transactions also read their last 48 hours on every change read).
	amazonRecent
	// amazonNewReports: settlement reports not read yet.
	amazonNewReports
	// amazonResetEvery: read in full again once `every` has passed.
	amazonResetEvery
)

// amazonSource is where a table's rows come from.
type amazonSource int

const (
	amazonFromParticipations amazonSource = iota
	amazonFromReport
	amazonFromTransactions
	amazonFromEventGroups
	amazonFromInventory
	amazonFromCatalog
	amazonFromKiosk
	// amazonFromBreakdowns: the transactions' breakdowns, a row each.
	amazonFromBreakdowns
	// amazonFromStream: an optional report stream (span says how it covers
	// time).
	amazonFromStream
)

// amazonTable is one table: its key, what reads it, the roles any one of
// which lets the app read it, and how changes follow it.
type amazonTable struct {
	name     string
	key      []string
	source   amazonSource
	roles    []string
	windowed bool
	// report is the report type a full read requests; windowDays the most
	// one report covers (0: one report, no date range).
	report     string
	windowDays int
	follow     amazonFollow
	recentDays int
	every      time.Duration
	// optional is a table read only when the owner chooses it
	// (settings.extra_tables); span how a report stream covers time, and
	// nullable the key columns a stream's rows may leave empty.
	optional bool
	span     amazonSpan
	nullable []string
}

const (
	amazonOrdersByDate    = "GET_FLAT_FILE_ALL_ORDERS_DATA_BY_ORDER_DATE_GENERAL"
	amazonOrdersByUpdate  = "GET_FLAT_FILE_ALL_ORDERS_DATA_BY_LAST_UPDATE_GENERAL"
	amazonOrdersArchived  = "GET_FLAT_FILE_ARCHIVED_ORDERS_DATA_BY_ORDER_DATE"
	amazonSettlements     = "GET_V2_SETTLEMENT_REPORT_DATA_FLAT_FILE_V2"
	amazonFBAReturns      = "GET_FBA_FULFILLMENT_CUSTOMER_RETURNS_DATA"
	amazonMerchantReturns = "GET_FLAT_FILE_RETURNS_DATA_BY_RETURN_DATE"
	amazonListings        = "GET_MERCHANT_LISTINGS_ALL_DATA"
)

const (
	amazonRoleFinance     = "Finance and Accounting"
	amazonRoleOrders      = "Inventory and Order Tracking"
	amazonRoleFulfillment = "Amazon Fulfillment"
	amazonRolePricing     = "Pricing"
	amazonRoleListing     = "Product Listing"
	amazonRoleBrand       = "Brand Analytics"
	amazonRoleInsights    = "Selling Partner Insights"
)

// amazonTables are the tables in display order.
var amazonTables = []amazonTable{
	{name: "marketplaces", key: []string{"marketplace_id"}, source: amazonFromParticipations},
	// Amazon's order reports have no order item id: a line is its order's,
	// its SKU's and its place among the order's lines of that SKU.
	{name: "order_items", key: []string{"amazon_order_id", "sku", "line"}, source: amazonFromReport, windowed: true,
		roles: []string{amazonRoleOrders, amazonRoleFulfillment, amazonRolePricing}, report: amazonOrdersByDate, windowDays: 30, follow: amazonUpdated},
	{name: "transactions", key: []string{"transaction_id", "line"}, source: amazonFromTransactions, windowed: true,
		roles: []string{amazonRoleFinance}, follow: amazonRecent, recentDays: 30, every: 4 * time.Hour},
	// A breakdown is its place in its line's tree of breakdowns ("2.1").
	{name: "transaction_breakdowns", key: []string{"transaction_id", "line", "breakdown"}, source: amazonFromBreakdowns, windowed: true,
		roles: []string{amazonRoleFinance}, follow: amazonRecent, recentDays: 30, every: 4 * time.Hour, optional: true},
	{name: "financial_event_groups", key: []string{"financial_event_group_id"}, source: amazonFromEventGroups, windowed: true,
		roles: []string{amazonRoleFinance}},
	{name: "settlement_lines", key: []string{"settlement_id", "line"}, source: amazonFromReport, windowed: true,
		roles: []string{amazonRoleFinance}, report: amazonSettlements, follow: amazonNewReports},
	{name: "fba_inventory", key: []string{"marketplace_id", "seller_sku"}, source: amazonFromInventory,
		roles: []string{amazonRoleFulfillment}},
	{name: "listings", key: []string{"marketplace_id", "seller_sku"}, source: amazonFromReport,
		roles: []string{amazonRoleListing, amazonRoleOrders, amazonRolePricing}, report: amazonListings, follow: amazonResetEvery, every: 4 * time.Hour},
	{name: "catalog_items", key: []string{"marketplace_id", "asin"}, source: amazonFromCatalog,
		roles: []string{amazonRoleListing}, follow: amazonResetEvery, every: 24 * time.Hour},
	{name: "fba_returns", key: []string{"order_id", "sku", "license_plate_number", "return_date"}, source: amazonFromReport, windowed: true,
		roles: []string{amazonRoleFulfillment, amazonRolePricing}, report: amazonFBAReturns, windowDays: 30,
		follow: amazonRecent, recentDays: 30, every: 4 * time.Hour},
	{name: "merchant_returns", key: []string{"order_id", "amazon_rma_id", "order_item_id"}, source: amazonFromReport, windowed: true,
		roles: []string{amazonRoleOrders}, report: amazonMerchantReturns, windowDays: 60, follow: amazonRecent, recentDays: 30, every: 4 * time.Hour},
	{name: "sales_traffic_daily", key: []string{"marketplace_id", "date"}, source: amazonFromKiosk, windowed: true,
		roles: []string{amazonRoleBrand}, follow: amazonRecent, recentDays: 60, every: 4 * time.Hour},
	{name: "sales_traffic_asin_daily", key: []string{"marketplace_id", "date", "asin"}, source: amazonFromKiosk, windowed: true,
		roles: []string{amazonRoleBrand}, follow: amazonRecent, recentDays: 60, every: 4 * time.Hour},
	// The optional report streams (amazon_seller_streams.go): a dated one is
	// keyed by its month where Amazon's rows are a month's charges, and
	// followed by its current and previous month once a day; a snapshot is
	// read in full again once a day.
	{name: "fba_fee_estimates", key: []string{"sku", "amazon_store"}, nullable: []string{"amazon_store"}, source: amazonFromStream,
		roles: []string{amazonRoleFulfillment}, report: amazonFeePreview, span: amazonSnapshot, follow: amazonResetEvery, every: 24 * time.Hour, optional: true},
	{name: "fba_inventory_ledger", key: []string{"date", "location", "fnsku", "msku", "disposition", "store"}, nullable: []string{"store"},
		source: amazonFromStream, windowed: true, roles: []string{amazonRoleFulfillment}, report: amazonLedger, span: amazonMonthly,
		every: 24 * time.Hour, optional: true},
	{name: "storage_fees", key: []string{"month", "fnsku", "fulfillment_center"}, source: amazonFromStream, windowed: true,
		roles: []string{amazonRoleFulfillment}, report: amazonStorageFees, span: amazonMonthly, follow: amazonRecent, recentDays: 31, every: 24 * time.Hour, optional: true},
	{name: "long_term_storage_fees", key: []string{"month", "sku", "fnsku", "country", "surcharge_age_tier"}, nullable: []string{"fnsku", "country", "surcharge_age_tier"},
		source: amazonFromStream, windowed: true, roles: []string{amazonRoleFulfillment}, report: amazonLongTermStorage, span: amazonMonthly,
		follow: amazonRecent, recentDays: 31, every: 24 * time.Hour, optional: true},
	{name: "storage_overage_fees", key: []string{"month", "country_code", "storage_type"}, nullable: []string{"storage_type"}, source: amazonFromStream,
		windowed: true, roles: []string{amazonRoleFulfillment}, report: amazonStorageOverage, span: amazonMonthly, follow: amazonRecent, recentDays: 31,
		every: 24 * time.Hour, optional: true},
	{name: "reimbursements", key: []string{"reimbursement_id", "sku", "fnsku"}, nullable: []string{"sku", "fnsku"}, source: amazonFromStream, windowed: true,
		roles: []string{amazonRoleFulfillment}, report: amazonReimbursements, span: amazonMonthly, follow: amazonRecent, recentDays: 31, every: 24 * time.Hour, optional: true},
	{name: "removal_orders", key: []string{"order_id", "sku", "fnsku", "disposition"}, nullable: []string{"sku", "fnsku", "disposition"}, source: amazonFromStream,
		windowed: true, roles: []string{amazonRoleFulfillment}, report: amazonRemovalOrders, span: amazonMonthly, follow: amazonRecent, recentDays: 31,
		every: 24 * time.Hour, optional: true},
	{name: "removal_shipments", key: []string{"order_id", "sku", "fnsku", "disposition", "shipment_date", "tracking_number"},
		nullable: []string{"sku", "fnsku", "disposition", "shipment_date", "tracking_number"}, source: amazonFromStream, windowed: true,
		roles: []string{amazonRoleFulfillment}, report: amazonRemovalShipments, span: amazonMonthly, follow: amazonRecent, recentDays: 31, every: 24 * time.Hour, optional: true},
	{name: "stranded_inventory", key: []string{"sku", "fnsku"}, nullable: []string{"fnsku"}, source: amazonFromStream,
		roles: []string{amazonRoleFulfillment}, report: amazonStranded, span: amazonSnapshot, follow: amazonResetEvery, every: 24 * time.Hour, optional: true},
	{name: "replacements", key: []string{"replacement_amazon_order_id", "sku"}, nullable: []string{"sku"}, source: amazonFromStream, windowed: true,
		roles: []string{amazonRoleFulfillment}, report: amazonReplacements, span: amazonMonthly, follow: amazonRecent, recentDays: 31, every: 24 * time.Hour, optional: true},
	{name: "seller_feedback", key: []string{"order_id", "date"}, source: amazonFromStream, windowed: true,
		roles: []string{amazonRoleInsights}, report: amazonFeedback, span: amazonMonthly, follow: amazonRecent, recentDays: 31, every: 24 * time.Hour, optional: true},
	{name: "seller_performance", key: []string{"marketplace_id", "metric", "fulfillment_channel"}, source: amazonFromStream,
		roles: []string{amazonRoleInsights}, report: amazonSellerPerformance, span: amazonSnapshot, follow: amazonResetEvery, every: 24 * time.Hour, optional: true},
	// Amazon documents no key of its VAT report: a row is a SKU's in one
	// movement, sale, refund or return.
	{name: "vat_transactions", key: []string{"activity_transaction_id", "transaction_type", "transaction_event_id", "seller_sku"},
		nullable: []string{"transaction_event_id", "seller_sku"}, source: amazonFromStream, windowed: true,
		roles: []string{amazonRoleTaxInvoicing}, report: amazonVATTransactions, span: amazonMonthly, every: 24 * time.Hour, optional: true},
}

// amazonForeignKeys tie the marketplace tables to marketplaces and
// transactions to their payouts. Order ids join tables by name only: no
// table keys on an order alone.
var amazonForeignKeys = map[string][]ForeignKey{
	"order_items":              {foreignKey("marketplace_id", "marketplaces", "marketplace_id")},
	"transactions":             {foreignKey("financial_event_group_id", "financial_event_groups", "financial_event_group_id")},
	"transaction_breakdowns":   {foreignKey("marketplace_id", "marketplaces", "marketplace_id")},
	"seller_performance":       {foreignKey("marketplace_id", "marketplaces", "marketplace_id")},
	"fba_inventory":            {foreignKey("marketplace_id", "marketplaces", "marketplace_id")},
	"listings":                 {foreignKey("marketplace_id", "marketplaces", "marketplace_id")},
	"catalog_items":            {foreignKey("marketplace_id", "marketplaces", "marketplace_id")},
	"sales_traffic_daily":      {foreignKey("marketplace_id", "marketplaces", "marketplace_id")},
	"sales_traffic_asin_daily": {foreignKey("marketplace_id", "marketplaces", "marketplace_id")},
}

func amazonTableOf(name string) (amazonTable, bool) {
	i := slices.IndexFunc(amazonTables, func(t amazonTable) bool { return t.name == name })
	if i < 0 {
		return amazonTable{}, false
	}
	return amazonTables[i], true
}

// amazonLacks is why the app can't read a table: none of its roles, with
// the fix (a refresh token carries the roles the app had when it was made).
func amazonLacks(roles []string) string {
	const fix = ": add it to the app in Seller Central, authorize the app again and enter the new refresh token"
	if len(roles) == 1 {
		return "the app lacks the " + roles[0] + " role" + fix
	}
	return "the app has none of the roles " + strings.Join(roles[:len(roles)-1], ", ") + " or " + roles[len(roles)-1] +
		strings.Replace(fix, "add it", "add one", 1)
}

type amazonSellerKind struct {
	// api is the Selling Partner API's root, "{region}" where the region
	// goes (sellingpartnerapi-na); lwa is Login with Amazon's token endpoint.
	api, lwa string
	http     *http.Client
	// files downloads report and Data Kiosk documents from Amazon's
	// presigned S3 URLs: a document may take minutes and hold gigabytes.
	files *http.Client

	mu       sync.Mutex
	accounts map[string]*amazonAccount
}

func newAmazonSellerKind(api, lwa string, saas *http.Client) *amazonSellerKind {
	files := &http.Client{Timeout: 30 * time.Minute, CheckRedirect: noRedirects}
	if saas != nil {
		files.Transport = saas.Transport // the catalog's guard on where a read may connect
	}
	return &amazonSellerKind{api: api, lwa: lwa, http: saas, files: files, accounts: map[string]*amazonAccount{}}
}

func (k *amazonSellerKind) Name() string        { return "amazon_seller" }
func (k *amazonSellerKind) DisplayName() string { return "Amazon Seller Central" }

// Prepare checks the settings and both secrets without the network, and
// stores the history start as a date: empty is two years before today.
func (k *amazonSellerKind) Prepare(src Source) (json.RawMessage, error) {
	var s AmazonSellerSettings
	decoder := json.NewDecoder(bytes.NewReader(orEmpty(src.Settings)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&s); err != nil {
		return nil, invalid("this connector takes only its region, marketplaces, LWA client id, history start, optional tables and report months besides its secrets")
	}
	region := amazonRegion(strings.ToLower(strings.TrimSpace(s.Region)))
	table, ok := amazonMarketplaces[region]
	if !ok {
		return nil, invalid("choose the region you sell in: na (North America and Brazil), eu (Europe, Middle East, India and Africa) or fe (Far East)")
	}
	s.Region = string(region)
	s.ClientID = strings.TrimSpace(s.ClientID)
	switch {
	case strings.HasPrefix(s.ClientID, "amzn1.sp.solution.") || strings.HasPrefix(s.ClientID, "amzn1.sellerapps.app."):
		return nil, invalid("that is the app's ID; copy the LWA client identifier under View LWA credentials (amzn1.application-oa2-client.…)")
	case !strings.HasPrefix(s.ClientID, amazonClientIDPrefix) || len(s.ClientID) == len(amazonClientIDPrefix):
		return nil, invalid("enter the app's LWA client identifier (amzn1.application-oa2-client.…)")
	}
	ids := make([]string, 0, len(s.MarketplaceIDs))
	for _, id := range s.MarketplaceIDs {
		id = strings.ToUpper(strings.TrimSpace(id))
		if _, ok := table[id]; !ok {
			return nil, invalid("%q is not a marketplace of the %s region", id, region)
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	s.MarketplaceIDs = slices.Compact(ids)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	switch s.HistoryStart = strings.TrimSpace(s.HistoryStart); {
	case s.HistoryStart == "":
		s.HistoryStart = today.AddDate(-amazonHistoryYears, 0, 0).Format(time.DateOnly)
	default:
		start, err := time.Parse(time.DateOnly, s.HistoryStart)
		switch {
		case err != nil:
			return nil, invalid("enter the history start as a date, YYYY-MM-DD")
		case start.After(today):
			return nil, invalid("the history start can't be in the future")
		case start.Before(amazonEarliestHistory):
			return nil, invalid("the history start can't be before %s", amazonEarliestHistory.Format(time.DateOnly))
		}
	}
	optional := amazonOptional()
	chosen := map[string]bool{}
	for _, name := range s.ExtraTables {
		name = strings.TrimSpace(name)
		if !slices.Contains(optional, name) {
			return nil, invalid("%q is no table this connector can add: choose %s or %s", name,
				strings.Join(optional[:len(optional)-1], ", "), optional[len(optional)-1])
		}
		chosen[name] = true
	}
	s.ExtraTables = nil
	dated := false
	for _, t := range amazonTables {
		if chosen[t.name] {
			s.ExtraTables = append(s.ExtraTables, t.name)
			dated = dated || t.span == amazonMonthly
		}
	}
	switch {
	case s.ReportMonths != 0 && (s.ReportMonths < 1 || s.ReportMonths > amazonMaxReportMonths):
		return nil, invalid("the report streams read 1 to %d months back", amazonMaxReportMonths)
	case !dated || s.ReportMonths == amazonReportMonths:
		s.ReportMonths = 0
	}
	if _, err := amazonSecretOf(src.Secret); err != nil {
		return nil, err
	}
	return json.Marshal(s)
}

// amazonSecretOf decodes and checks the sealed credential.
func amazonSecretOf(secret string) (amazonSellerSecret, error) {
	var c amazonSellerSecret
	decoder := json.NewDecoder(strings.NewReader(secret))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&c) != nil {
		return c, invalid("enter the app's client secret and the refresh token")
	}
	c.ClientSecret, c.RefreshToken = strings.TrimSpace(c.ClientSecret), strings.TrimSpace(c.RefreshToken)
	switch {
	case c.ClientSecret == "" || c.RefreshToken == "":
		return c, invalid("enter the client secret and the refresh token together: a change to either needs both")
	case !strings.HasPrefix(c.ClientSecret, amazonClientSecretPrefix) || len(c.ClientSecret) == len(amazonClientSecretPrefix):
		return c, invalid("enter the app's LWA client secret (amzn1.oa2-cs.v1.…), under View LWA credentials")
	case !strings.HasPrefix(c.RefreshToken, amazonRefreshTokenPrefix) || len(c.RefreshToken) == len(amazonRefreshTokenPrefix):
		return c, invalid("enter the refresh token Seller Central shows when you authorize the app (Atzr|…)")
	}
	return c, nil
}

// Hint is the refresh token's prefix and last four characters.
func (k *amazonSellerKind) Hint(secret string) string {
	c, err := amazonSecretOf(secret)
	if err != nil || len(c.RefreshToken) < 12 {
		return "…"
	}
	return amazonRefreshTokenPrefix + "…" + c.RefreshToken[len(c.RefreshToken)-4:]
}

// Target is the region and the app: a kept secret never goes to another
// region's host or with another app's client id.
func (k *amazonSellerKind) Target(settings json.RawMessage) (string, error) {
	s, err := amazonSettingsOf(settings)
	if err != nil {
		return "", err
	}
	return s.Region + "|" + s.ClientID, nil
}

// amazonSettingsOf decodes prepared settings.
func amazonSettingsOf(raw json.RawMessage) (AmazonSellerSettings, error) {
	var s AmazonSellerSettings
	if err := json.Unmarshal(orEmpty(raw), &s); err != nil {
		return s, invalid("the Amazon settings are not valid")
	}
	if _, ok := amazonMarketplaces[amazonRegion(s.Region)]; !ok {
		return s, invalid("the Amazon settings name no region")
	}
	if _, err := time.Parse(time.DateOnly, s.HistoryStart); err != nil {
		return s, invalid("the Amazon settings have no history start")
	}
	return s, nil
}

// amazonRead is one read's settings, credential and marketplaces.
type amazonRead struct {
	settings     AmazonSellerSettings
	client       *amazonClient
	marketplaces []amazonMarketplace
	historyStart time.Time
	// unread are the periods Amazon gave no report for, and gap, when set,
	// is told each.
	unread []amazonReportSpec
	gap    func(ReadGap)
	// accepted are the reports a full read asked for, by
	// amazonReportSpec.key, which part keeps for a retry of the sync.
	accepted map[string]amazonAccepted
	part     PartKeeper
}

// unreadRow says a stored row of t may be of a period Amazon gave no report
// for. One whose period can't be told may.
func (r *amazonRead) unreadRow(t amazonTable, row map[string]json.RawMessage) bool {
	text := func(column string) (s string) {
		_ = json.Unmarshal(row[column], &s) // no text is no value
		return s
	}
	for _, spec := range r.unread {
		if m := text("marketplace_id"); t.source == amazonFromKiosk && m != "" && !slices.Contains(spec.Marketplaces, m) {
			continue // a query is one marketplace's
		}
		if spec.Start.IsZero() || t.span == amazonSnapshot {
			if m := text("marketplace_id"); m == "" || slices.Contains(spec.Marketplaces, m) {
				return true
			}
			continue
		}
		if t.span == amazonMonthly && t.report != amazonLedger {
			if m := text("month"); m == "" || m == amazonMonthOf(spec.Start).Format(time.DateOnly) {
				return true
			}
			continue
		}
		at := cmp.Or(text("purchase_date"), text("return_date"), text("return_request_date"), text("date"))
		if when, err := ParseRowTime(at); err == nil {
			if !when.Before(spec.Start) && when.Before(spec.End) {
				return true
			}
			continue
		}
		if day, err := time.Parse(time.DateOnly, at); err != nil || spec.touches(day) {
			return true
		}
	}
	return false
}

// covered is the last run of whole days from first to last that Amazon gave
// reports for: all of them when no period is unread.
func (r *amazonRead) covered(first, last time.Time) (from, through time.Time) {
	from, through = first, last
	for _, spec := range slices.Backward(r.unread) { // the newest first, as read
		if spec.End.Before(through) {
			return maxTime(first, spec.End), through
		}
		through = spec.Start.UTC().Truncate(24 * time.Hour).Add(-time.Second)
	}
	return from, through
}

// read opens a read: the settings, a client, and the marketplaces it reads,
// which proves the credential.
func (k *amazonSellerKind) read(ctx context.Context, src Source) (*amazonRead, error) {
	s, err := amazonSettingsOf(src.Settings)
	if err != nil {
		return nil, err
	}
	secret, err := amazonSecretOf(src.Secret)
	if err != nil {
		return nil, err
	}
	c := k.client(s, secret)
	markets, err := c.marketplaces(ctx)
	if err != nil {
		return nil, err
	}
	start, _ := time.Parse(time.DateOnly, s.HistoryStart)
	return &amazonRead{settings: s, client: c, marketplaces: markets, historyStart: start}, nil
}

// ids are the read's marketplace ids, sorted.
func (r *amazonRead) ids() []string {
	ids := make([]string, len(r.marketplaces))
	for i, m := range r.marketplaces {
		ids[i] = m.ID
	}
	slices.Sort(ids)
	return ids
}

// Discover proves the credential by listing the seller's marketplaces, then
// asks once per table whether the app's roles read it (cached an hour, as a
// sync's Discover asks every time). A test shows rows of the tables a probe
// reads, and warns of history Amazon doesn't serve and of a first read
// longer than a sync attempt.
func (k *amazonSellerKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	r, err := k.read(ctx, src)
	if err != nil {
		return Discovery{}, err
	}
	probes, err := r.client.probe(ctx, r, !src.ForSync)
	if err != nil {
		return Discovery{}, err
	}
	var d Discovery
	for _, t := range amazonTables {
		switch {
		case !r.settings.offers(t):
			continue
		case t.name == "replacements" && !r.replacementsServed():
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t.name, Reason: "Amazon reports replacements only in North America and India"})
			continue
		case t.report == amazonVATTransactions && !r.vatServed():
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t.name, Reason: "Amazon reports VAT transactions only for Belgium, France, Germany, Ireland, Italy, " +
				"the Netherlands, Poland, Spain, Sweden, the UK, Saudi Arabia and the UAE"})
			continue
		case !probes.readable[t.name]:
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t.name, Reason: amazonLacks(t.roles)})
			continue
		}
		table := Table{Name: t.name, PrimaryKey: slices.Clone(t.key), Windowed: WindowedTable(k.Name(), t.name)}
		for _, fk := range amazonForeignKeys[t.name] {
			if probes.readable[fk.ReferencedTable] {
				table.ForeignKeys = append(table.ForeignKeys, fk)
			}
		}
		if !src.ForSync {
			for _, row := range probes.preview[t.name] {
				table.Preview = append(table.Preview, encodeJSON(row))
			}
		}
		d.Tables = append(d.Tables, table)
	}
	if !src.ForSync {
		d.Warnings = amazonWarnings(r, probes.readable, time.Now().UTC())
	}
	return d, nil
}

// amazonWarnings are a test's: history older than some tables serve, and a
// first full read longer than one sync attempt.
func amazonWarnings(r *amazonRead, readable map[string]bool, now time.Time) []string {
	var out []string
	if r.historyStart.Before(now.UTC().Truncate(24*time.Hour).AddDate(-2, 0, 0)) && (readable["transactions"] ||
		readable["financial_event_groups"] || readable["sales_traffic_daily"] || readable["settlement_lines"]) {
		out = append(out, "Amazon serves transactions, payouts and sales and traffic for the last 2 years and settlement reports for the last 90 days, "+
			"whatever the history start; what earlier syncs read before then is kept, and orders older than 2 years come from Amazon's archived-orders report")
	}
	if w := amazonFirstReadWarning(r, now, readable); w != "" {
		out = append(out, w)
	}
	return out
}

// amazonFirstReadWarning says when a full read's reports take longer than
// one sync attempt: Amazon hands out one report document a minute after a
// burst of 15, each windowed report table needs one a window, and the
// listings, catalog and settlements need about 9 a marketplace, a dated
// report stream one a month of its last report_months and a snapshot
// stream one.
func amazonFirstReadWarning(r *amazonRead, now time.Time, readable map[string]bool) string {
	start, marketplaces := r.historyStart, len(r.marketplaces)
	days := int(now.Sub(start)/(24*time.Hour)) + 1
	reports := 0
	for _, t := range amazonTables {
		switch {
		case !readable[t.name] || !r.settings.offers(t):
		case t.source == amazonFromStream:
			reports += len(r.streamSpecs(t, r.streamFloor(t, now), now))
		case t.windowDays > 0:
			reports += (days + t.windowDays - 1) / t.windowDays
		case t.name == "listings" || t.name == "catalog_items":
			reports += marketplaces
		case t.name == "settlement_lines":
			reports += 7 * marketplaces
		}
	}
	minutes := max(reports-15, 0) + 10
	if minutes < 100 {
		return ""
	}
	return fmt.Sprintf("a full read asks Amazon for about %d reports, which takes about %.1f hours at Amazon's pace of one a minute: "+
		"longer than one 2-hour sync attempt, so it may never finish. Choose a later history start, or on a local install raise foundry.sync.timeout",
		reports, float64(minutes)/60)
}

// Sync reads one table in full.
func (k *amazonSellerKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	t, ok := amazonTableOf(table.Name)
	if !ok {
		return table, invalid("Amazon has no table %q", table.Name)
	}
	r, err := k.read(ctx, src)
	if err != nil {
		return table, err
	}
	if !r.settings.offers(t) {
		return table, invalid("the Amazon %s table is off: choose it in the connection's settings", table.Name)
	}
	now := time.Now().UTC()
	// A full read replaces the table's rows, so what Amazon no longer serves
	// is kept as earlier syncs read it: transactions and payouts before
	// Amazon's two years and sales and traffic days before its first day,
	// while the history start reaches back further, and every settlement
	// line, as a settlement's report is written once and listed for 90 days.
	finance := amazonFinanceFloor(now)
	kiosk, _, _ := amazonKioskRange(r.historyStart, now)
	switch {
	case (t.source == amazonFromTransactions || t.source == amazonFromBreakdowns) && r.historyStart.Before(finance):
		err = keepUnwrittenBefore(w, finance, "posted_date")
	case t.report == amazonLedger:
		// ledger keeps its own.
	case t.span == amazonMonthly && r.streamFloor(t, now).After(amazonMonthOf(r.historyStart)):
		// A dated stream reads its last report_months: the months before
		// them stay as read, as Amazon writes a closed month once.
		err = keepUnwrittenBefore(w, r.streamFloor(t, now), "month")
	case t.source == amazonFromEventGroups && r.historyStart.Before(finance):
		err = keepUnwrittenBefore(w, finance, "group_start")
	case t.source == amazonFromKiosk && r.historyStart.Before(kiosk):
		err = keepUnwrittenBefore(w, kiosk, "date")
	case t.name == "settlement_lines":
		err = keepUnwritten(w)
	}
	if err != nil {
		return table, err
	}
	if keeper, ok := w.(UnreadKeeper); ok && t.name != "settlement_lines" &&
		(t.source == amazonFromReport || t.source == amazonFromStream || t.source == amazonFromCatalog || t.source == amazonFromKiosk) {
		if err := keeper.KeepUnread(func(row map[string]json.RawMessage) bool { return r.unreadRow(t, row) }); err != nil {
			return table, err
		}
		r.gap = keeper.Unread
	}
	if part, ok := w.(PartKeeper); ok {
		r.part, r.accepted = part, map[string]amazonAccepted{}
		_ = json.Unmarshal(part.Part(), &r.accepted) // none left by an earlier attempt
		part.NotePart(encodeJSON(r.accepted))        // so a read that fails before it asks for one keeps the sync's gaps too
	}
	from := r.historyStart
	if t.span == amazonMonthly {
		from = r.streamFloor(t, now)
	}
	switch t.source {
	case amazonFromParticipations:
		for _, m := range r.marketplaces {
			if err := w.Write(m.row()); err != nil {
				return table, err
			}
		}
	case amazonFromReport:
		err = r.fullReport(ctx, t, now, w.Write)
	case amazonFromTransactions:
		err = r.transactions(ctx, r.historyStart, now, w.Write)
	case amazonFromBreakdowns:
		err = r.breakdowns(ctx, r.historyStart, now, w.Write)
	case amazonFromStream:
		switch t.report {
		case amazonLedger:
			err = r.ledger(ctx, t, now, w)
		case amazonVATTransactions:
			err = r.streamAlone(ctx, t, now, w.Write)
		default:
			err = r.stream(ctx, t, r.streamFloor(t, now), now, w.Write)
		}
	case amazonFromEventGroups:
		err = r.eventGroups(ctx, r.historyStart, now, w.Write)
	case amazonFromInventory:
		err = r.inventory(ctx, w.Write)
	case amazonFromCatalog:
		err = r.catalog(ctx, now, w.Write)
	case amazonFromKiosk:
		err = r.kiosk(ctx, t, r.historyStart, now, w.Write)
	}
	switch {
	case errors.Is(err, errAmazonHeader):
		err = tableAlone(ctx, t.name, err)
	case (errors.Is(err, snapshot.ErrRowLimit) || errors.Is(err, snapshot.ErrByteLimit)) && t.windowed && t.span != amazonMonthly:
		err = tableLimit(err, "table %s holds more since %s than one table may: choose a later history start, or leave the table out",
			t.name, r.historyStart.Format(time.DateOnly))
	}
	if err != nil {
		return table, err
	}
	if first, last, ok := r.asked(t, from, now); ok {
		covered, through := r.covered(first, last)
		// Rows from before its first day are kept where that is later than
		// the history start (above, and ledger).
		kept := covered
		if covered.Equal(first) && first.After(r.historyStart) {
			kept = time.Time{}
		}
		coversKeeping(w, covered, through, kept)
	}
	return table, nil
}

// asked are the first and last times a read of t from from to now asks
// Amazon for rows of; ok is false for a table asked for as it stands
// (listings, stock), and for settlements, which Amazon lists by when their
// reports were made.
func (r *amazonRead) asked(t amazonTable, from, now time.Time) (first, last time.Time, ok bool) {
	switch {
	case t.source == amazonFromKiosk:
		return amazonKioskRange(from, now)
	case t.source == amazonFromTransactions || t.source == amazonFromBreakdowns || t.source == amazonFromEventGroups:
		return maxTime(from, amazonFinanceFloor(now)), now, true
	case t.span == amazonMonthly:
		specs := r.streamSpecs(t, from, now)
		if len(specs) == 0 {
			return time.Time{}, time.Time{}, false
		}
		return specs[0].Start, specs[len(specs)-1].End.Add(-time.Second), true
	case t.name == "order_items" || t.name == "fba_returns" || t.name == "merchant_returns":
		return from, now, true
	}
	return time.Time{}, time.Time{}, false
}

// fullReport writes every row of a report table: one report a window from
// the history start, one per marketplace (listings) or every retained one
// (settlements).
func (r *amazonRead) fullReport(ctx context.Context, t amazonTable, now time.Time, write func(map[string]any) error) error {
	switch t.name {
	case "listings":
		for _, m := range r.marketplaces {
			err := r.reports(ctx, []amazonReportSpec{{Type: amazonListings, Marketplaces: []string{m.ID}}}, func(_ amazonReportSpec, row map[string]any) error {
				if err := amazonListingsColumn(row, "seller_sku"); err != nil {
					return err
				}
				row["marketplace_id"] = m.ID
				return write(row)
			})
			if err != nil {
				return err
			}
		}
		return nil
	case "settlement_lines":
		return r.settlements(ctx, now.AddDate(0, 0, -90), nil, write)
	case "order_items":
		return r.reports(ctx, amazonOrderSpecs(r.ids(), r.historyStart, now), r.orderRow(write))
	}
	var specs []amazonReportSpec
	for _, w := range amazonWindows(r.historyStart, now, t.windowDays) {
		specs = append(specs, amazonReportSpec{Type: t.report, Marketplaces: r.ids(), Start: w[0], End: w[1]})
	}
	return r.reports(ctx, specs, amazonDedupe(t.key, write, nil))
}

// amazonOrderSpecs are the order reports from start to now, 30 days each:
// the archived-orders report for the part older than amazonArchiveAge, the
// order-date report for the rest. All but the one that part ends in and the
// newest stay the same as now moves on, so a retry finds their reports.
func amazonOrderSpecs(marketplaces []string, start, now time.Time) []amazonReportSpec {
	var specs []amazonReportSpec
	boundary := now.Add(-amazonArchiveAge).Truncate(time.Second)
	for _, w := range amazonWindows(start, now, 30) {
		if w[0].Before(boundary) {
			specs = append(specs, amazonReportSpec{Type: amazonOrdersArchived, Marketplaces: marketplaces, Start: w[0], End: minTime(w[1], boundary)})
		}
		if w[1].After(boundary) {
			specs = append(specs, amazonReportSpec{Type: amazonOrdersByDate, Marketplaces: marketplaces, Start: maxTime(w[0], boundary), End: w[1]})
		}
	}
	return specs
}

// amazonWindows splits from..to into spans of at most days, oldest first;
// none when to isn't after from.
func amazonWindows(from, to time.Time, days int) [][2]time.Time {
	var out [][2]time.Time
	for start := from; start.Before(to); {
		end := start.AddDate(0, 0, days)
		if end.After(to) {
			end = to
		}
		out = append(out, [2]time.Time{start, end})
		start = end
	}
	return out
}

// amazonDedupe writes each key once: report windows meet at their ends, and
// a row on a boundary may show in both. differs, unless nil, is told of each
// row left out whose values, but for the month it was asked for, aren't those
// of the row written.
func amazonDedupe(key []string, write func(map[string]any) error, differs func()) func(amazonReportSpec, map[string]any) error {
	seen, seed := map[string]uint64{}, maphash.MakeSeed()
	return func(_ amazonReportSpec, row map[string]any) error {
		parts := make([]any, len(key))
		for i, column := range key {
			parts[i] = row[column]
		}
		id := string(encodeJSON(parts))
		var values uint64
		if differs != nil {
			rest := maps.Clone(row)
			delete(rest, "month")
			values = maphash.Bytes(seed, encodeJSON(rest))
		}
		if first, ok := seen[id]; ok {
			if first != values {
				differs()
			}
			return nil
		}
		seen[id] = values
		return write(row)
	}
}

// orderRow writes an order report's row with its marketplace, from its
// sales channel (Amazon.de is the marketplace whose domain is
// www.amazon.de; Amazon.co.jp is the name of the one whose domain is
// www.amazon.jp); a row of a marketplace not chosen is left out, and a
// channel that is no marketplace (Non-Amazon) keeps none. Each row gets its
// line: 1 for an order's first line of a SKU, 2 for its second, counted
// within one report (windows don't overlap, so an order sits in one).
func (r *amazonRead) orderRow(write func(map[string]any) error) func(amazonReportSpec, map[string]any) error {
	byDomain := map[string]string{}
	for _, m := range r.marketplaces {
		byDomain[amazonDomain(m.Domain)] = m.ID
		byDomain[amazonDomain(m.Name)] = m.ID
	}
	all := amazonMarketplaces[amazonRegion(r.settings.Region)]
	var report amazonReportSpec
	var lines map[string]int
	return func(spec amazonReportSpec, row map[string]any) error {
		if lines == nil || spec.Type != report.Type || !spec.Start.Equal(report.Start) || !spec.End.Equal(report.End) {
			report, lines = spec, map[string]int{}
		}
		sku := string(encodeJSON([]any{row["amazon_order_id"], row["sku"]}))
		lines[sku]++
		row["line"] = lines[sku]
		channel, _ := row["sales_channel"].(string)
		id, ok := byDomain[amazonDomain(channel)]
		switch {
		case ok:
			row["marketplace_id"] = id
		case amazonKnownDomain(all, channel):
			return nil // a marketplace the connector doesn't read
		default:
			row["marketplace_id"] = nil
		}
		return write(row)
	}
}

// amazonDomain is a sales channel or domain as compared: amazon.de.
func amazonDomain(s string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "www.")
}

// amazonKnownDomain says channel is an Amazon marketplace's domain of the
// region by its country code (amazon.co.uk, amazon.de, amazon.com.au…),
// whether or not the connector reads it.
func amazonKnownDomain(region map[string]string, channel string) bool {
	d := amazonDomain(channel)
	if !strings.HasPrefix(d, "amazon.") {
		return false
	}
	tld := d[strings.LastIndexByte(d, '.')+1:]
	for _, country := range region {
		c := strings.ToLower(country)
		if c == tld || c == "us" && tld == "com" {
			return true
		}
	}
	return false
}
