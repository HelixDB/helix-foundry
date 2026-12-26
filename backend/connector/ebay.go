package connector

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	ebayFinancesScope    = "https://api.ebay.com/oauth/api_scope/sell.finances"
	ebayFulfillmentScope = "https://api.ebay.com/oauth/api_scope/sell.fulfillment.readonly"
	ebayIdentityScope    = "https://api.ebay.com/oauth/api_scope/commerce.identity.readonly"
	ebayTimestamp        = "2006-01-02T15:04:05.000Z"
	maxEbayPages         = 20_000
	maxEbayReads         = 4
)

// ebayKind reads one seller's transactions, payouts and orders in monthly
// chunks. Buyer names, addresses, notes and gift messages are not read. The
// whole window is reread for late corrections: 90 days at under 1,000 rows a
// month takes about 12 requests. With a signing key, Finances requests carry
// eBay's digital signature, which it requires for EU and UK sellers only.
type ebayKind struct {
	// api is api.ebay.com, finances apiz.ebay.com, which serves the seller's
	// identity too.
	api, finances string
	http          *http.Client
}

type EbaySettings struct {
	ClientID      string `json:"client_id"`
	MarketplaceID string `json:"marketplace_id"`
	HistoryStart  string `json:"history_start,omitempty"`
	// SellerID is eBay's id of the account read, as the last test found it.
	SellerID string `json:"seller_id,omitempty"`
}

// EbaySellerChanged reports whether next, as a test found it, reads another
// seller than current: the rows kept from before the window would mix two
// sellers' money.
func EbaySellerChanged(current, next json.RawMessage) bool {
	was, errWas := ebaySettingsOf(current)
	now, errNow := ebaySettingsOf(next)
	return errWas != nil || errNow != nil || was.SellerID != now.SellerID
}

type ebaySecret struct {
	ClientSecret      string `json:"client_secret"`
	RefreshToken      string `json:"refresh_token"`
	SigningKeyJWE     string `json:"signing_key_jwe"`
	SigningKeyPrivate string `json:"signing_key_private"`
	// key is SigningKeyPrivate parsed; nil without one.
	key ed25519.PrivateKey
}

type ebayColumn struct{ field, column, kind string }

type ebayTable struct {
	name, path, list, filter, sort, limit, dated string
	// changed filters by last modification, for rows that change once listed.
	changed string
	// signed marks the Finances API, served by its own host.
	signed bool
	// years is how far back eBay returns this list.
	years   int
	key     []string
	columns []ebayColumn
}

// Amounts are decimal strings and stay strings: a float would round money.
var ebayTables = []ebayTable{
	{name: "transactions", path: "/transaction", list: "transactions", filter: "transactionDate",
		limit: "1000", dated: "transaction_date", signed: true, years: 5,
		key: []string{"transaction_id", "transaction_type", "booking_entry"},
		columns: []ebayColumn{
			{"amount.convertedFromCurrency", "amount_converted_from_currency", "string"},
			{"amount.convertedFromValue", "amount_converted_from_value", "string"},
			{"amount.convertedToCurrency", "amount_converted_to_currency", "string"},
			{"amount.convertedToValue", "amount_converted_to_value", "string"},
			{"amount.currency", "amount_currency", "string"},
			{"amount.exchangeRate", "amount_exchange_rate", "string"},
			{"amount.value", "amount_value", "string"},
			{"bookingEntry", "booking_entry", "string"},
			{"eBayCollectedTaxAmount.convertedFromCurrency", "ebay_collected_tax_amount_converted_from_currency", "string"},
			{"eBayCollectedTaxAmount.convertedFromValue", "ebay_collected_tax_amount_converted_from_value", "string"},
			{"eBayCollectedTaxAmount.convertedToCurrency", "ebay_collected_tax_amount_converted_to_currency", "string"},
			{"eBayCollectedTaxAmount.convertedToValue", "ebay_collected_tax_amount_converted_to_value", "string"},
			{"eBayCollectedTaxAmount.currency", "ebay_collected_tax_amount_currency", "string"},
			{"eBayCollectedTaxAmount.exchangeRate", "ebay_collected_tax_amount_exchange_rate", "string"},
			{"eBayCollectedTaxAmount.value", "ebay_collected_tax_amount_value", "string"},
			{"feeJurisdiction.regionName", "fee_jurisdiction_region_name", "string"},
			{"feeJurisdiction.regionType", "fee_jurisdiction_region_type", "string"},
			{"feeType", "fee_type", "string"},
			{"orderId", "order_id", "string"},
			{"orderLineItems", "order_line_items", "array"},
			{"paymentsEntity", "payments_entity", "string"},
			{"payoutDetails.payoutIds", "payout_details_payout_ids", "array"},
			{"payoutDetails.payoutReference", "payout_details_payout_reference", "string"},
			{"payoutId", "payout_id", "string"},
			{"references", "references", "array"},
			{"salesRecordReference", "sales_record_reference", "string"},
			{"taxes", "taxes", "array"},
			{"totalFeeAmount.convertedFromCurrency", "total_fee_amount_converted_from_currency", "string"},
			{"totalFeeAmount.convertedFromValue", "total_fee_amount_converted_from_value", "string"},
			{"totalFeeAmount.convertedToCurrency", "total_fee_amount_converted_to_currency", "string"},
			{"totalFeeAmount.convertedToValue", "total_fee_amount_converted_to_value", "string"},
			{"totalFeeAmount.currency", "total_fee_amount_currency", "string"},
			{"totalFeeAmount.exchangeRate", "total_fee_amount_exchange_rate", "string"},
			{"totalFeeAmount.value", "total_fee_amount_value", "string"},
			{"totalFeeBasisAmount.convertedFromCurrency", "total_fee_basis_amount_converted_from_currency", "string"},
			{"totalFeeBasisAmount.convertedFromValue", "total_fee_basis_amount_converted_from_value", "string"},
			{"totalFeeBasisAmount.convertedToCurrency", "total_fee_basis_amount_converted_to_currency", "string"},
			{"totalFeeBasisAmount.convertedToValue", "total_fee_basis_amount_converted_to_value", "string"},
			{"totalFeeBasisAmount.currency", "total_fee_basis_amount_currency", "string"},
			{"totalFeeBasisAmount.exchangeRate", "total_fee_basis_amount_exchange_rate", "string"},
			{"totalFeeBasisAmount.value", "total_fee_basis_amount_value", "string"},
			{"transactionDate", "transaction_date", "string"},
			{"transactionId", "transaction_id", "string"},
			{"transactionMemo", "transaction_memo", "string"},
			{"transactionStatus", "transaction_status", "string"},
			{"transactionType", "transaction_type", "string"},
		}},
	{name: "payouts", path: "/payout", list: "payouts", filter: "payoutDate",
		sort: "payoutDate", limit: "200", dated: "payout_date", signed: true, years: 5,
		key: []string{"payout_id"},
		columns: []ebayColumn{
			{"amount.convertedFromCurrency", "amount_converted_from_currency", "string"},
			{"amount.convertedFromValue", "amount_converted_from_value", "string"},
			{"amount.convertedToCurrency", "amount_converted_to_currency", "string"},
			{"amount.convertedToValue", "amount_converted_to_value", "string"},
			{"amount.currency", "amount_currency", "string"},
			{"amount.exchangeRate", "amount_exchange_rate", "string"},
			{"amount.value", "amount_value", "string"},
			{"bankReference", "bank_reference", "string"},
			{"lastAttemptedPayoutDate", "last_attempted_payout_date", "string"},
			{"payoutDate", "payout_date", "string"},
			{"payoutId", "payout_id", "string"},
			{"payoutInstrument.instrumentType", "payout_instrument_instrument_type", "string"},
			{"payoutInstrument.payoutPercentage", "payout_instrument_payout_percentage", "string"},
			{"payoutMemo", "payout_memo", "string"},
			{"payoutReference", "payout_reference", "string"},
			{"payoutStatus", "payout_status", "string"},
			{"payoutStatusDescription", "payout_status_description", "string"},
			{"totalAmount.convertedFromCurrency", "total_amount_converted_from_currency", "string"},
			{"totalAmount.convertedFromValue", "total_amount_converted_from_value", "string"},
			{"totalAmount.convertedToCurrency", "total_amount_converted_to_currency", "string"},
			{"totalAmount.convertedToValue", "total_amount_converted_to_value", "string"},
			{"totalAmount.currency", "total_amount_currency", "string"},
			{"totalAmount.exchangeRate", "total_amount_exchange_rate", "string"},
			{"totalAmount.value", "total_amount_value", "string"},
			{"totalFee.convertedFromCurrency", "total_fee_converted_from_currency", "string"},
			{"totalFee.convertedFromValue", "total_fee_converted_from_value", "string"},
			{"totalFee.convertedToCurrency", "total_fee_converted_to_currency", "string"},
			{"totalFee.convertedToValue", "total_fee_converted_to_value", "string"},
			{"totalFee.currency", "total_fee_currency", "string"},
			{"totalFee.exchangeRate", "total_fee_exchange_rate", "string"},
			{"totalFee.value", "total_fee_value", "string"},
			{"totalFeeDetails", "total_fee_details", "array"},
			{"transactionCount", "transaction_count", "number"},
		}},
	{name: "orders", path: "/order", list: "orders", filter: "creationdate", changed: "lastmodifieddate",
		limit: "200", dated: "creation_date", years: 2,
		key: []string{"order_id"},
		columns: []ebayColumn{
			{"buyer.taxAddress.countryCode", "buyer_tax_address_country_code", "string"},
			{"cancelStatus.cancelledDate", "cancel_status_cancelled_date", "string"},
			{"cancelStatus.cancelRequests", "cancel_status_cancel_requests", "array"},
			{"cancelStatus.cancelState", "cancel_status_cancel_state", "string"},
			{"creationDate", "creation_date", "string"},
			{"ebayCollectAndRemitTax", "ebay_collect_and_remit_tax", "boolean"},
			{"fulfillmentHrefs", "fulfillment_hrefs", "array"},
			{"lastModifiedDate", "last_modified_date", "string"},
			{"lineItems", "line_items", "array"},
			{"orderFulfillmentStatus", "order_fulfillment_status", "string"},
			{"orderId", "order_id", "string"},
			{"orderPaymentStatus", "order_payment_status", "string"},
			{"paymentSummary.payments", "payment_summary_payments", "array"},
			{"paymentSummary.refunds", "payment_summary_refunds", "array"},
			{"paymentSummary.totalDueSeller.convertedFromCurrency", "payment_summary_total_due_seller_converted_from_currency", "string"},
			{"paymentSummary.totalDueSeller.convertedFromValue", "payment_summary_total_due_seller_converted_from_value", "string"},
			{"paymentSummary.totalDueSeller.currency", "payment_summary_total_due_seller_currency", "string"},
			{"paymentSummary.totalDueSeller.value", "payment_summary_total_due_seller_value", "string"},
			{"pricingSummary.adjustment.convertedFromCurrency", "pricing_summary_adjustment_converted_from_currency", "string"},
			{"pricingSummary.adjustment.convertedFromValue", "pricing_summary_adjustment_converted_from_value", "string"},
			{"pricingSummary.adjustment.currency", "pricing_summary_adjustment_currency", "string"},
			{"pricingSummary.adjustment.value", "pricing_summary_adjustment_value", "string"},
			{"pricingSummary.deliveryCost.convertedFromCurrency", "pricing_summary_delivery_cost_converted_from_currency", "string"},
			{"pricingSummary.deliveryCost.convertedFromValue", "pricing_summary_delivery_cost_converted_from_value", "string"},
			{"pricingSummary.deliveryCost.currency", "pricing_summary_delivery_cost_currency", "string"},
			{"pricingSummary.deliveryCost.value", "pricing_summary_delivery_cost_value", "string"},
			{"pricingSummary.deliveryDiscount.convertedFromCurrency", "pricing_summary_delivery_discount_converted_from_currency", "string"},
			{"pricingSummary.deliveryDiscount.convertedFromValue", "pricing_summary_delivery_discount_converted_from_value", "string"},
			{"pricingSummary.deliveryDiscount.currency", "pricing_summary_delivery_discount_currency", "string"},
			{"pricingSummary.deliveryDiscount.value", "pricing_summary_delivery_discount_value", "string"},
			{"pricingSummary.fee.convertedFromCurrency", "pricing_summary_fee_converted_from_currency", "string"},
			{"pricingSummary.fee.convertedFromValue", "pricing_summary_fee_converted_from_value", "string"},
			{"pricingSummary.fee.currency", "pricing_summary_fee_currency", "string"},
			{"pricingSummary.fee.value", "pricing_summary_fee_value", "string"},
			{"pricingSummary.priceDiscount.convertedFromCurrency", "pricing_summary_price_discount_converted_from_currency", "string"},
			{"pricingSummary.priceDiscount.convertedFromValue", "pricing_summary_price_discount_converted_from_value", "string"},
			{"pricingSummary.priceDiscount.currency", "pricing_summary_price_discount_currency", "string"},
			{"pricingSummary.priceDiscount.value", "pricing_summary_price_discount_value", "string"},
			{"pricingSummary.priceSubtotal.convertedFromCurrency", "pricing_summary_price_subtotal_converted_from_currency", "string"},
			{"pricingSummary.priceSubtotal.convertedFromValue", "pricing_summary_price_subtotal_converted_from_value", "string"},
			{"pricingSummary.priceSubtotal.currency", "pricing_summary_price_subtotal_currency", "string"},
			{"pricingSummary.priceSubtotal.value", "pricing_summary_price_subtotal_value", "string"},
			{"pricingSummary.tax.convertedFromCurrency", "pricing_summary_tax_converted_from_currency", "string"},
			{"pricingSummary.tax.convertedFromValue", "pricing_summary_tax_converted_from_value", "string"},
			{"pricingSummary.tax.currency", "pricing_summary_tax_currency", "string"},
			{"pricingSummary.tax.value", "pricing_summary_tax_value", "string"},
			{"pricingSummary.total.convertedFromCurrency", "pricing_summary_total_converted_from_currency", "string"},
			{"pricingSummary.total.convertedFromValue", "pricing_summary_total_converted_from_value", "string"},
			{"pricingSummary.total.currency", "pricing_summary_total_currency", "string"},
			{"pricingSummary.total.value", "pricing_summary_total_value", "string"},
			{"program.authenticityVerification.outcomeReason", "program_authenticity_verification_outcome_reason", "string"},
			{"program.authenticityVerification.status", "program_authenticity_verification_status", "string"},
			{"program.ebayShipping.shippingLabelProvidedBy", "program_ebay_shipping_shipping_label_provided_by", "string"},
			{"program.ebayVault.fulfillmentType", "program_ebay_vault_fulfillment_type", "string"},
			{"program.ebayInternationalShipping.returnsManagedBy", "program_ebay_international_shipping_returns_managed_by", "string"},
			{"program.fulfillmentProgram.fulfilledBy", "program_fulfillment_program_fulfilled_by", "string"},
			{"salesRecordReference", "sales_record_reference", "string"},
			{"sellerId", "seller_id", "string"},
			{"totalFeeBasisAmount.convertedFromCurrency", "total_fee_basis_amount_converted_from_currency", "string"},
			{"totalFeeBasisAmount.convertedFromValue", "total_fee_basis_amount_converted_from_value", "string"},
			{"totalFeeBasisAmount.currency", "total_fee_basis_amount_currency", "string"},
			{"totalFeeBasisAmount.value", "total_fee_basis_amount_value", "string"},
			{"totalMarketplaceFee.convertedFromCurrency", "total_marketplace_fee_converted_from_currency", "string"},
			{"totalMarketplaceFee.convertedFromValue", "total_marketplace_fee_converted_from_value", "string"},
			{"totalMarketplaceFee.currency", "total_marketplace_fee_currency", "string"},
			{"totalMarketplaceFee.value", "total_marketplace_fee_value", "string"},
		}},
}

var ebayMarketplaceRE = regexp.MustCompile(`^EBAY_[A-Z]{2}(_[A-Z]{2})?$`)

// ebayPEMRE is what PEM adds to a key: its markers, and line breaks JSON escaped.
var ebayPEMRE = regexp.MustCompile(`-----(BEGIN|END) PRIVATE KEY-----|\\n`)

func (*ebayKind) Name() string                     { return "ebay" }
func (*ebayKind) DisplayName() string              { return "eBay" }
func (*ebayKind) Hint(string) string               { return "eBay OAuth" }
func (*ebayKind) MinInterval(Source) time.Duration { return time.Hour }

func ebaySettingsOf(raw json.RawMessage) (s EbaySettings, err error) {
	if json.Unmarshal(raw, &s) != nil {
		return s, invalid("enter eBay settings")
	}
	s.ClientID, s.HistoryStart = strings.TrimSpace(s.ClientID), strings.TrimSpace(s.HistoryStart)
	s.MarketplaceID = strings.ToUpper(strings.TrimSpace(s.MarketplaceID))
	if s.ClientID == "" || !ebayMarketplaceRE.MatchString(s.MarketplaceID) {
		return s, invalid("enter the eBay App ID and the seller's marketplace ID, such as EBAY_DE")
	}
	return s, nil
}

func ebayCredentials(value string) (ebaySecret, error) {
	var s ebaySecret
	if json.Unmarshal([]byte(value), &s) != nil {
		return s, invalid("enter the eBay client secret and refresh token")
	}
	unprintable := func(r rune) bool { return r < ' ' || r > '~' }
	for _, v := range []*string{&s.ClientSecret, &s.RefreshToken} {
		*v = strings.TrimSpace(*v)
		if *v == "" || strings.ContainsFunc(*v, unprintable) {
			return s, invalid("enter the eBay client secret and refresh token")
		}
	}
	s.SigningKeyJWE, s.SigningKeyPrivate = strings.TrimSpace(s.SigningKeyJWE), strings.TrimSpace(s.SigningKeyPrivate)
	if s.SigningKeyJWE == "" && s.SigningKeyPrivate == "" {
		return s, nil
	}
	bad := invalid("enter the signing key's JWE and its Ed25519 private key together, as eBay's Key Management API made them")
	if s.SigningKeyJWE == "" || strings.ContainsFunc(s.SigningKeyJWE, unprintable) {
		return s, bad
	}
	// eBay hands out the key as base64 PKCS #8. Its guide adds PEM's lines,
	// which a form's one-line field runs together.
	body := strings.Fields(ebayPEMRE.ReplaceAllString(s.SigningKeyPrivate, " "))
	der, err := base64.StdEncoding.DecodeString(strings.Join(body, ""))
	if err != nil {
		return s, bad
	}
	key, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return s, bad
	}
	var ok bool
	if s.key, ok = key.(ed25519.PrivateKey); !ok {
		return s, bad
	}
	return s, nil
}

// window is the first and the end (exclusive) of the days read.
func (s EbaySettings) window(now time.Time) (time.Time, time.Time, error) {
	if s.HistoryStart == "" {
		return now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -90), now.UTC(), nil
	}
	start, err := time.Parse(time.DateOnly, s.HistoryStart)
	if err != nil || start.After(now) {
		return time.Time{}, time.Time{}, invalid("history start must be a past date as YYYY-MM-DD")
	}
	return start, now.UTC(), nil
}

func (*ebayKind) Prepare(src Source) (json.RawMessage, error) {
	s, err := ebaySettingsOf(src.Settings)
	if err != nil {
		return nil, err
	}
	if _, _, err := s.window(time.Now()); err != nil {
		return nil, err
	}
	if _, err := ebayCredentials(src.Secret); err != nil {
		return nil, err
	}
	return json.Marshal(s)
}

// prefix is the API version each list lives under.
func (t ebayTable) prefix() string {
	if t.signed {
		return "/sell/finances/v1"
	}
	return "/sell/fulfillment/v1"
}

func (t ebayTable) table() Table {
	out := Table{Name: t.name, PrimaryKey: t.key}
	for _, c := range t.columns {
		out.Columns = append(out.Columns, Column{Name: c.column, Type: c.kind, Nullable: c.column != t.key[0]})
	}
	return out
}

// Discover reads yesterday's first page of every list, so a missing scope, or
// a signature eBay requires or refuses, fails the test rather than a later sync.
// A test also puts the seller it reads in the settings (EbaySellerChanged).
func (k *ebayKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	var d Discovery
	var c *ebayClient
	if !src.ForSync {
		var err error
		if c, err = k.client(src); err != nil {
			return d, err
		}
		settings := c.settings
		if settings.SellerID, err = c.seller(ctx); err != nil {
			return d, err
		}
		d.Settings = encodeJSON(settings)
	}
	for _, t := range ebayTables {
		if c != nil {
			if _, _, err := c.page(ctx, t, time.Now().Add(-24*time.Hour), time.Now(), 0); err != nil {
				return Discovery{}, err
			}
		}
		d.Tables = append(d.Tables, t.table())
	}
	return d, nil
}

func (k *ebayKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	for _, t := range ebayTables {
		if t.name != table.Name {
			continue
		}
		c, err := k.client(src)
		if err != nil {
			return table, err
		}
		now := time.Now()
		start, end, err := c.settings.window(now)
		if err != nil {
			return table, err
		}
		// Rows before the default window, or older than eBay keeps them, stay.
		// A first day of history eBay still serves is all the person asked for,
		// so none before it is kept. The floor is a day inside eBay's
		// retention, which refuses an older filter.
		if floor := now.UTC().Truncate(24*time.Hour).AddDate(-t.years, 0, 2); c.settings.HistoryStart == "" || start.Before(floor) {
			start = maxTime(start, floor)
			if err := keepUnwrittenBefore(w, start, t.dated); err != nil {
				return table, err
			}
		}
		filters := []string{t.filter}
		// An older order can still be refunded or cancelled. A history start
		// drops everything before it, so only the default window looks back.
		if t.changed != "" && c.settings.HistoryStart == "" {
			filters = append(filters, t.changed)
		}
		written := map[string]bool{}
		for _, filter := range filters {
			list := t
			list.filter = filter
			for from := start; from.Before(end); {
				to := time.Date(from.Year(), from.Month()+1, 1, 0, 0, 0, 0, time.UTC)
				if to.After(end) {
					to = end
				}
				rows, err := c.read(ctx, list, from, to)
				if err != nil {
					// Alone, so a list eBay won't give never stops the others.
					return table, tableAlone(ctx, t.name, err)
				}
				for _, row := range rows {
					if key := t.rowKey(row); !written[key] {
						written[key] = true
						if err := w.Write(row); err != nil {
							return table, err
						}
					}
				}
				from = to
			}
		}
		return table, nil
	}
	return table, invalid("unknown eBay table %q", table.Name)
}

type ebayClient struct {
	kind     *ebayKind
	settings EbaySettings
	secret   ebaySecret
	oauth    oauth2.Config
	token    *oauth2.Token
}

func (k *ebayKind) client(src Source) (*ebayClient, error) {
	s, err := ebaySettingsOf(src.Settings)
	if err != nil {
		return nil, err
	}
	secret, err := ebayCredentials(src.Secret)
	if err != nil {
		return nil, err
	}
	return &ebayClient{kind: k, settings: s, secret: secret, oauth: oauth2.Config{
		ClientID: s.ClientID, ClientSecret: secret.ClientSecret, Scopes: []string{ebayFinancesScope, ebayFulfillmentScope, ebayIdentityScope},
		Endpoint: oauth2.Endpoint{TokenURL: k.api + "/identity/v1/oauth2/token", AuthStyle: oauth2.AuthStyleInHeader},
	}}, nil
}

func (c *ebayClient) access(ctx context.Context) error {
	if c.token != nil && time.Until(c.token.Expiry) > time.Minute {
		return nil
	}
	token, err := c.oauth.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, c.kind.http),
		&oauth2.Token{RefreshToken: c.secret.RefreshToken}).Token()
	if err != nil {
		var reply *oauth2.RetrieveError
		if errors.As(err, &reply) && (reply.ErrorCode == "invalid_grant" || reply.ErrorCode == "invalid_client") {
			return rejectedCredential(c.kind.DisplayName(), nil, "eBay rejected the grant; check the app keys and renew consent")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return refused(nil, "eBay could not refresh the access token")
	}
	c.token = token
	return nil
}

// sign adds eBay's RFC 9421 signature for a request without a body.
func (c *ebayClient) sign(req *http.Request, now time.Time) {
	params := `("x-ebay-signature-key" "@method" "@path" "@authority");created=` + strconv.FormatInt(now.Unix(), 10)
	base := "\"x-ebay-signature-key\": " + c.secret.SigningKeyJWE +
		"\n\"@method\": " + req.Method +
		"\n\"@path\": " + req.URL.EscapedPath() +
		"\n\"@authority\": " + req.URL.Host +
		"\n\"@signature-params\": " + params
	req.Header.Set("x-ebay-signature-key", c.secret.SigningKeyJWE)
	req.Header.Set("Signature-Input", "sig1="+params)
	req.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(ed25519.Sign(c.secret.key, []byte(base)))+":")
}

// signatureRefusal is why eBay refused a request over its signature, which
// its errors 215000 to 215999 are about; nil for any other refusal.
func (c *ebayClient) signatureRefusal(body []byte) error {
	var reply struct {
		Errors []struct {
			ErrorID int `json:"errorId"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &reply) != nil || len(reply.Errors) == 0 {
		return nil
	}
	switch id := reply.Errors[0].ErrorID; {
	case id < 215000 || id > 215999:
		return nil
	case id == 215002 || id == 215003 || id == 215123:
		return refused(nil, "eBay could not check the request's signature (error %d); Helix will retry", id)
	case c.secret.key == nil:
		return rejectedCredential(c.kind.DisplayName(), nil,
			"eBay requires a signing key for this seller, as for every EU and UK seller; create one with its Key Management API and enter it with the client secret and refresh token")
	default:
		return rejectedCredential(c.kind.DisplayName(), nil,
			"eBay refused the request's signature (error %d); check that the signing key's JWE and private key were made together, for this app", id)
	}
}

// get sends one GET, signed for the Finances API when there is a key, and
// returns the answer's body, empty for a 204. A refusal names what it read and
// the scope that needs.
func (c *ebayClient) get(ctx context.Context, target, what, scope string) ([]byte, error) {
	if err := c.access(ctx); err != nil {
		return nil, err
	}
	status, body, err := fetch(ctx, c.kind.http, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.token.AccessToken)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-EBAY-C-MARKETPLACE-ID", c.settings.MarketplaceID)
		if scope == ebayFinancesScope && c.secret.key != nil {
			c.sign(req, time.Now())
		}
		return req, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, refused(nil, "eBay could not be reached for %s", what)
	}
	if status >= http.StatusBadRequest {
		if err := c.signatureRefusal(body); err != nil {
			return nil, err
		}
	}
	switch status {
	case http.StatusOK:
		return body, nil
	case http.StatusNoContent:
		return nil, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, rejectedCredential(c.kind.DisplayName(), nil, "eBay refused %s (HTTP %d); check that the seller's consent grants the scope %s", what, status, scope)
	case http.StatusTooManyRequests:
		return nil, refused(&RateLimitError{Until: time.Now().Add(time.Hour)}, "eBay is limiting this app's requests; Helix will retry")
	}
	return nil, refused(nil, "eBay %s failed (HTTP %d)", what, status)
}

// seller is eBay's id for whose account the refresh token reads, which stays
// theirs when they change their username.
func (c *ebayClient) seller(ctx context.Context) (string, error) {
	body, err := c.get(ctx, c.kind.finances+"/commerce/identity/v1/user/", "the seller's identity", ebayIdentityScope)
	if err != nil {
		return "", err
	}
	var user struct {
		UserID string `json:"userId"`
	}
	if json.Unmarshal(body, &user) != nil || user.UserID == "" {
		return "", refused(nil, "eBay did not say whose account the refresh token reads")
	}
	return user.UserID, nil
}

// page reads one page and the list's total.
func (c *ebayClient) page(ctx context.Context, t ebayTable, from, to time.Time, offset int) ([]json.RawMessage, int, error) {
	host, scope := c.kind.api, ebayFulfillmentScope
	if t.signed {
		host, scope = c.kind.finances, ebayFinancesScope
	}
	query := url.Values{"limit": {t.limit}, "offset": {strconv.Itoa(offset)}, "filter": {t.filter + ":[" +
		from.UTC().Format(ebayTimestamp) + ".." + to.UTC().Add(-time.Millisecond).Format(ebayTimestamp) + "]"}}
	if t.sort != "" {
		query.Set("sort", t.sort)
	}
	body, err := c.get(ctx, host+t.prefix()+t.path+"?"+query.Encode(), t.name, scope)
	if err != nil || body == nil {
		return nil, 0, err
	}
	var out map[string]json.RawMessage
	var total *int
	var rows []json.RawMessage
	if json.Unmarshal(body, &out) != nil || json.Unmarshal(out["total"], &total) != nil || total == nil || *total < 0 ||
		*total > 0 && out[t.list] != nil && json.Unmarshal(out[t.list], &rows) != nil {
		return nil, 0, refused(nil, "eBay returned a malformed %s page", t.name)
	}
	return rows, *total, nil
}

// errEbayMoved is a list that changed while its pages were read.
var errEbayMoved = errors.New("eBay list changed between pages")

// read returns the whole list of one window. Pages are by offset, so a row eBay
// adds or removes meanwhile shifts them: a repeated key, another total or a
// short list starts the window over. A removal and an addition show in none of
// those, so a list of several pages counts once two reads hold the same rows.
func (c *ebayClient) read(ctx context.Context, t ebayTable, from, to time.Time) ([]map[string]any, error) {
	before := ""
	for range maxEbayReads {
		rows, pages, err := c.pages(ctx, t, from, to)
		if errors.Is(err, errEbayMoved) {
			continue
		}
		if err != nil || pages == 1 {
			return rows, err
		}
		keys := make([]string, len(rows))
		for i, row := range rows {
			keys[i] = t.rowKey(row)
		}
		slices.Sort(keys)
		now := strings.Join(keys, "")
		if now == before {
			return rows, nil
		}
		before = now
	}
	return nil, refused(nil, "eBay's %s list kept changing or ended before its total; Helix will retry", t.name)
}

func (c *ebayClient) pages(ctx context.Context, t ebayTable, from, to time.Time) ([]map[string]any, int, error) {
	limit, err := strconv.Atoi(t.limit)
	if err != nil {
		return nil, 0, err
	}
	var out []map[string]any
	seen := map[string]bool{}
	first := 0
	for i := range maxEbayPages {
		rows, total, err := c.page(ctx, t, from, to, len(out))
		if err != nil {
			return nil, 0, err
		}
		if i == 0 {
			first = total
		}
		if total != first {
			return nil, 0, errEbayMoved
		}
		for _, raw := range rows {
			row, err := ebayRow(t, raw)
			if err != nil {
				return nil, 0, err
			}
			key := t.rowKey(row)
			if seen[key] {
				return nil, 0, errEbayMoved
			}
			seen[key] = true
			out = append(out, row)
		}
		if len(out) >= total {
			return out, i + 1, nil
		}
		// eBay takes only multiples of the limit as an offset.
		if len(rows) != limit {
			return nil, 0, errEbayMoved
		}
	}
	return nil, 0, tableLimit(nil, "eBay %s has more pages than one sync reads", t.name)
}

func (t ebayTable) rowKey(row map[string]any) string {
	parts := make([]any, len(t.key))
	for i, column := range t.key {
		parts[i] = row[column]
	}
	return fmt.Sprintf("%q", parts)
}

func ebayRow(t ebayTable, raw json.RawMessage) (map[string]any, error) {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return nil, refused(nil, "eBay returned a malformed %s row", t.name)
	}
	row := make(map[string]any, len(t.columns))
	for _, c := range t.columns {
		var value any = in
		for _, part := range strings.Split(c.field, ".") {
			object, _ := value.(map[string]any)
			value = object[part]
		}
		if c.column == "line_items" {
			items, _ := value.([]any)
			for _, item := range items {
				if object, ok := item.(map[string]any); ok {
					delete(object, "giftDetails")
					delete(object, "itemLocation")
				}
			}
		}
		row[c.column] = value
	}
	for _, column := range t.key {
		if v, ok := row[column].(string); !ok || v == "" {
			return nil, refused(nil, "eBay returned a %s row without its %s", t.name, column)
		}
	}
	return row, nil
}
