package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type mollieKind struct {
	base string
	http *http.Client
}

const maxMolliePages = 20_000

type mollieObject map[string]json.RawMessage

func (o mollieObject) text(key string) string {
	var s string
	_ = json.Unmarshal(o[key], &s)
	return s
}

type mollieTable struct {
	name, path, embedded, scopes string
	// A templated collection is enumerated from its upstream parent list.
	parent, parentKey string
	query             string
	profileScoped     bool
	alone             bool // a list the connection can do without
}

// errMollieList marks a list Mollie refuses or answers unreadably, which is that
// list's failure; a rate limit or an outage is the whole sync's.
var errMollieList = errors.New("mollie list unreadable")

var mollieTables = []mollieTable{
	{name: "settlements", path: "/settlements", embedded: "settlements", scopes: "settlements.read", query: "limit=100"},
	{name: "current_settlements", scopes: "settlements.read"},
	{name: "settlement_payments", path: "/settlements/%s/payments", embedded: "payments", scopes: "settlements.read payments.read profiles.read", parent: "settlements", parentKey: "settlement_id", query: "limit=100", profileScoped: true},
	{name: "settlement_captures", path: "/settlements/%s/captures", embedded: "captures", scopes: "settlements.read payments.read", parent: "settlements", parentKey: "settlement_id", query: "limit=100&embed=payment"},
	{name: "settlement_refunds", path: "/settlements/%s/refunds", embedded: "refunds", scopes: "settlements.read refunds.read", parent: "settlements", parentKey: "settlement_id", query: "limit=100"},
	{name: "settlement_chargebacks", path: "/settlements/%s/chargebacks", embedded: "chargebacks", scopes: "settlements.read payments.read", parent: "settlements", parentKey: "settlement_id", query: "limit=100"},
	{name: "payments", path: "/payments", embedded: "payments", scopes: "payments.read profiles.read", query: "limit=100&sort=desc", profileScoped: true},
	{name: "captures", path: "/payments/%s/captures", embedded: "captures", scopes: "payments.read profiles.read", parent: "payments", parentKey: "payment_id", query: "limit=100"},
	{name: "refunds", path: "/refunds", embedded: "refunds", scopes: "refunds.read profiles.read", query: "limit=100&sort=desc", profileScoped: true},
	{name: "chargebacks", path: "/chargebacks", embedded: "chargebacks", scopes: "payments.read profiles.read", query: "limit=100&sort=desc", profileScoped: true},
	{name: "balances", path: "/balances", embedded: "balances", scopes: "balances.read", query: "limit=100"},
	{name: "balance_transactions", path: "/balances/%s/transactions", embedded: "balance_transactions", scopes: "balances.read", parent: "balances", parentKey: "balance_id", query: "limit=100"},
	{name: "invoices", path: "/invoices", embedded: "invoices", scopes: "invoices.read", query: "limit=100"},
	{name: "disputes", path: "/disputes", embedded: "disputes", scopes: "disputes.read", query: "limit=100", alone: true},
	{name: "payouts", path: "/payouts", embedded: "payouts", scopes: "payouts.read", query: "limit=100", alone: true},
	{name: "sales_invoices", path: "/sales-invoices", embedded: "invoices", scopes: "sales-invoices.read", query: "limit=100", alone: true},
	{name: "unmatched_credit_transfers", path: "/unmatched-credit-transfers", embedded: "unmatched-credit-transfers", scopes: "unmatched-credit-transfers.read", query: "limit=100", alone: true},
}

// Not a table: profile-scoped collections are read once per profile.
var mollieProfiles = mollieTable{name: "profiles", path: "/profiles", embedded: "profiles", query: "limit=100"}

const molliePaymentColumns = "mode status description method profile_id customer_id settlement_id subscription_id mandate_id payment_link_id created_at paid_at canceled_at " +
	"amount settlement_amount amount_refunded amount_remaining amount_captured amount_charged_back"
const molliePaymentExtras = "authorized_at capture_before expired_at expires_at failed_at country_code due_date locale order_id " +
	"status_reason_code details_due_date details_failure_reason details_transfer_reference"
const mollieCaptureExtras = "shipment_id"
const mollieRefundExtras = "external_reference_id external_reference_type"
const mollieSettlementColumns = "status reference balance_id invoice_id created_at settled_at amount periods"
const mollieMoveColumns = "mode status description payment_id settlement_id created_at amount settlement_amount"
const mollieChargebackColumns = "payment_id settlement_id created_at reversed_at reason_code reason_description amount settlement_amount"

// Columns read from a nested path. Every row is offered all of them; the
// table's column list decides which it keeps.
var mollieExtras = []struct{ column, path, typ string }{
	{"authorized_at", "authorizedAt", "timestamp"}, {"capture_before", "captureBefore", "timestamp"},
	{"expired_at", "expiredAt", "timestamp"}, {"expires_at", "expiresAt", "timestamp"}, {"failed_at", "failedAt", "timestamp"},
	{"country_code", "countryCode", "string"}, {"due_date", "dueDate", "date"}, {"locale", "locale", "string"},
	{"order_id", "orderId", "string"}, {"status_reason_code", "statusReason.code", "string"},
	{"details_due_date", "details.dueDate", "date"}, {"details_failure_reason", "details.failureReason", "string"},
	{"details_transfer_reference", "details.transferReference", "string"},
	{"external_reference_id", "externalReference.id", "string"}, {"external_reference_type", "externalReference.type", "string"},
	{"shipment_id", "shipmentId", "string"},
	{"context_fee_type", "context.feeType", "string"},
	{"transfer_destination_type", "transferDestination.type", "string"},
	{"transfer_frequency", "transferFrequency", "string"}, {"transfer_reference", "transferReference", "string"},
	{"transfer_threshold_value", "transferThreshold.value", "number"},
	{"transfer_threshold_currency", "transferThreshold.currency", "string"},
	{"response_due_before", "responseDueBefore", "timestamp"}, {"updated_at", "updatedAt", "timestamp"},
	{"initiated_at", "initiatedAt", "timestamp"}, {"completed_at", "completedAt", "timestamp"},
	{"invoice_number", "invoiceNumber", "string"}, {"is_e_invoice", "isEInvoice", "boolean"},
	{"e_invoice_status", "eInvoiceStatus", "string"}, {"payment_term", "paymentTerm", "string"},
	{"vat_mode", "vatMode", "string"}, {"vat_scheme", "vatScheme", "string"},
	{"discount_type", "discount.type", "string"}, {"discount_value", "discount.value", "number"},
	{"source_format", "source.format", "string"}, {"payment_ids", "paymentIds", "array"},
}

// The columns beside id; a name containing "amount" stands for its value and currency.
var mollieColumnNames = map[string]string{
	"settlements":            mollieSettlementColumns,
	"current_settlements":    mollieSettlementColumns + " observation",
	"payments":               molliePaymentColumns + " " + molliePaymentExtras,
	"settlement_payments":    molliePaymentColumns + " " + molliePaymentExtras + " payment_id",
	"captures":               mollieMoveColumns + " " + mollieCaptureExtras,
	"settlement_captures":    mollieMoveColumns + " " + mollieCaptureExtras + " method",
	"refunds":                mollieMoveColumns + " " + mollieRefundExtras + " profile_id",
	"settlement_refunds":     mollieMoveColumns + " " + mollieRefundExtras,
	"chargebacks":            mollieChargebackColumns + " profile_id",
	"settlement_chargebacks": mollieChargebackColumns,
	"balances":               "mode status description currency created_at available_amount pending_amount transfer_destination_type transfer_frequency transfer_reference transfer_threshold_value transfer_threshold_currency",
	"balance_transactions":   "type created_at balance_id payment_id capture_id refund_id chargeback_id settlement_id invoice_id transfer_id initial_amount result_amount deductions_amount deduction_details context_fee_type",
	"invoices":               "reference status issued_at due_at paid_at net_amount vat_amount gross_amount",
	"disputes":               "mode status amount payment_id created_at updated_at response_due_before reason_code reason_description",
	"payouts":                "mode status amount balance_id created_at initiated_at completed_at canceled_at status_reason_code",
	"sales_invoices": "mode status profile_id invoice_number created_at issued_at due_at paid_at payment_term vat_mode vat_scheme is_e_invoice e_invoice_status " +
		"discount_type discount_value amount_due subtotal_amount discounted_subtotal_amount total_amount total_vat_amount",
	"unmatched_credit_transfers": "status profile_id amount created_at expires_at source_format payment_ids",
}

func mollieColumns(t mollieTable) []Column {
	columns := []Column{{Name: "id", Type: "string"}}
	for _, name := range strings.Fields(mollieColumnNames[t.name]) {
		required := name == t.parentKey || name == "profile_id" && t.profileScoped || name == "observation"
		add := func(name, typ string) {
			columns = append(columns, Column{Name: name, Type: typ, Nullable: !required})
		}
		switch {
		case strings.Contains(name, "amount"):
			prefix := name
			if name == "deductions_amount" {
				prefix = "deductions"
			}
			add(prefix+"_value", "number")
			add(prefix+"_currency", "string")
		case t.name == "invoices" && strings.HasSuffix(name, "_at"):
			add(name, "date")
		case strings.HasSuffix(name, "_at"):
			add(name, "timestamp")
		case name == "periods" || name == "deduction_details":
			add(name, "object")
		default:
			typ := "string"
			for _, extra := range mollieExtras {
				if extra.column == name {
					typ = extra.typ
				}
			}
			add(name, typ)
		}
	}
	return columns
}

var mollieFields = []struct{ field, column string }{
	{"mode", "mode"}, {"status", "status"}, {"type", "type"},
	{"description", "description"}, {"reference", "reference"}, {"currency", "currency"},
	{"createdAt", "created_at"}, {"settledAt", "settled_at"}, {"paidAt", "paid_at"},
	{"reversedAt", "reversed_at"}, {"canceledAt", "canceled_at"},
	{"method", "method"}, {"balanceId", "balance_id"}, {"settlementId", "settlement_id"},
	{"paymentId", "payment_id"}, {"profileId", "profile_id"}, {"invoiceId", "invoice_id"},
	{"customerId", "customer_id"}, {"subscriptionId", "subscription_id"}, {"mandateId", "mandate_id"},
	{"paymentLinkId", "payment_link_id"}, {"dueAt", "due_at"}, {"issuedAt", "issued_at"},
	{"captureId", "capture_id"}, {"refundId", "refund_id"}, {"chargebackId", "chargeback_id"},
	{"transferId", "transfer_id"},
}

var mollieAmounts = []struct{ field, prefix string }{
	{"amount", "amount"}, {"settlementAmount", "settlement_amount"},
	{"availableAmount", "available_amount"}, {"pendingAmount", "pending_amount"},
	{"initialAmount", "initial_amount"}, {"resultAmount", "result_amount"}, {"deductions", "deductions"},
	{"netAmount", "net_amount"}, {"vatAmount", "vat_amount"}, {"grossAmount", "gross_amount"},
	{"amountRefunded", "amount_refunded"}, {"amountRemaining", "amount_remaining"},
	{"amountCaptured", "amount_captured"}, {"amountChargedBack", "amount_charged_back"},
	{"amountDue", "amount_due"}, {"subtotalAmount", "subtotal_amount"}, {"discountedSubtotalAmount", "discounted_subtotal_amount"},
	{"totalAmount", "total_amount"}, {"totalVatAmount", "total_vat_amount"},
}

var mollieReferences = []struct{ column, table string }{
	{"balance_id", "balances"}, {"settlement_id", "settlements"}, {"payment_id", "payments"},
	{"invoice_id", "invoices"}, {"capture_id", "captures"}, {"refund_id", "refunds"}, {"chargeback_id", "chargebacks"},
}

func (*mollieKind) Name() string                     { return "mollie" }
func (*mollieKind) DisplayName() string              { return "Mollie" }
func (*mollieKind) Hint(string) string               { return "Mollie advanced access token" }
func (*mollieKind) MinInterval(Source) time.Duration { return time.Hour }

func (*mollieKind) Prepare(src Source) (json.RawMessage, error) {
	if strings.TrimSpace(src.Secret) == "" {
		return nil, invalid("enter a Mollie advanced access token")
	}
	if err := emptySettings(src.Settings); err != nil {
		return nil, err
	}
	return json.RawMessage("{}"), nil
}

func mollieTableOf(name string) mollieTable {
	for _, t := range mollieTables {
		if t.name == name {
			return t
		}
	}
	return mollieTable{}
}

const mollieInvoicingInactive = "You must activate Mollie Invoicing in the Mollie Dashboard before you can use the Sales Invoices API."

func (k *mollieKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	granted := map[string]bool{}
	if err := k.list(ctx, src, mollieTable{name: "permissions", path: "/permissions", embedded: "permissions"}, "/permissions", func(o mollieObject) error {
		var allowed *bool
		if err := json.Unmarshal(o["granted"], &allowed); err != nil || allowed == nil {
			return refused(nil, "Mollie returned a permission without a grant status")
		}
		granted[o.text("id")] = *allowed
		return nil
	}); err != nil {
		return Discovery{}, err
	}

	readable := map[string]bool{}
	var d Discovery
	for _, t := range mollieTables {
		var missing []string
		for _, scope := range strings.Fields(t.scopes) {
			if !granted[scope] {
				missing = append(missing, scope)
			}
		}
		if len(missing) > 0 {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: t.name, Reason: "Mollie token needs " + strings.Join(missing, ", ")})
			continue
		}
		readable[t.name] = true
	}
	// The read scope is granted before Mollie Invoicing is activated. Only that
	// answer leaves the table out; every other one is for the sync to report.
	if readable["sales_invoices"] {
		status, body, err := k.get(ctx, src, k.base+mollieTableOf("sales_invoices").path+"?limit=1")
		var answer struct{ Error string }
		if err == nil && status == http.StatusUnprocessableEntity && json.Unmarshal(body, &answer) == nil && answer.Error == mollieInvoicingInactive {
			delete(readable, "sales_invoices")
			d.Unavailable = append(d.Unavailable, Unavailable{Name: "sales_invoices", Reason: "activate Mollie Invoicing in the Mollie Dashboard"})
		}
	}
	for _, t := range mollieTables {
		if !readable[t.name] {
			continue
		}
		table := Table{Name: t.name, PrimaryKey: []string{"id"}, Columns: mollieColumns(t)}
		for _, ref := range mollieReferences {
			if ref.table != t.name && readable[ref.table] && mollieHasColumn(table, ref.column) {
				table.ForeignKeys = append(table.ForeignKeys, ForeignKey{Column: ref.column, ReferencedTable: ref.table, ReferencedColumn: "id"})
			}
		}
		d.Tables = append(d.Tables, table)
	}
	if len(d.Tables) == 0 {
		return Discovery{}, refused(nil, "this Mollie token cannot read any supported resources")
	}
	return d, nil
}

func mollieHasColumn(t Table, name string) bool {
	return slices.ContainsFunc(t.Columns, func(c Column) bool { return c.Name == name })
}

// mollieValue reads a vendor value of a column's type. Absent, null and ""
// are no value; anything of another shape is not ok.
func mollieValue(data json.RawMessage, typ string) (value any, ok bool) {
	if len(data) == 0 || string(data) == "null" {
		return nil, true
	}
	switch typ {
	case "boolean":
		var b bool
		return data, json.Unmarshal(data, &b) == nil
	case "array":
		var list []*string
		err := json.Unmarshal(data, &list)
		return data, err == nil && !slices.Contains(list, nil)
	}
	var s string
	if json.Unmarshal(data, &s) != nil {
		return nil, false
	}
	if s == "" {
		return nil, true
	}
	if typ == "number" {
		// The writer encodes the literal as it is, so it must be a JSON number
		// without padding, and a finite one.
		_, encodeErr := json.Marshal(json.Number(s))
		_, rangeErr := strconv.ParseFloat(s, 64)
		return json.Number(s), encodeErr == nil && rangeErr == nil
	}
	return s, true
}

// mollieRow reads t's columns out of o. A field of another shape is the list's
// failure, never a silently empty column.
func mollieRow(o mollieObject, t mollieTable) (map[string]any, error) {
	table := Table{Columns: mollieColumns(t)}
	row := map[string]any{"id": o.text("id")}
	var unreadable error
	set := func(data json.RawMessage, column, typ string) {
		if !mollieHasColumn(table, column) {
			return
		}
		value, ok := mollieValue(data, typ)
		if !ok {
			unreadable = refused(errMollieList, "Mollie returned a %s row with an unreadable %s", t.name, column)
		} else if value != nil {
			row[column] = value
		}
	}
	nested := func(parent string, columns ...string) mollieObject {
		var object mollieObject
		if data := o[parent]; len(data) > 0 && json.Unmarshal(data, &object) != nil &&
			slices.ContainsFunc(columns, func(c string) bool { return mollieHasColumn(table, c) }) {
			unreadable = refused(errMollieList, "Mollie returned a %s row with an unreadable %s", t.name, parent)
		}
		return object
	}
	for _, f := range mollieFields {
		set(o[f.field], f.column, "string")
	}
	reason := nested("reason", "reason_code", "reason_description")
	set(reason["code"], "reason_code", "string")
	set(reason["description"], "reason_description", "string")
	for _, a := range mollieAmounts {
		amount := nested(a.field, a.prefix+"_value", a.prefix+"_currency")
		set(amount["value"], a.prefix+"_value", "number")
		set(amount["currency"], a.prefix+"_currency", "string")
	}
	for _, extra := range mollieExtras {
		data := o[extra.path]
		if parent, field, ok := strings.Cut(extra.path, "."); ok {
			data = nested(parent, extra.column)[field]
		}
		typ := extra.typ
		if typ != "number" && typ != "boolean" && typ != "array" {
			typ = "string"
		}
		set(data, extra.column, typ)
	}
	return row, unreadable
}

func (k *mollieKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	t := mollieTableOf(table.Name)
	err := k.syncRows(ctx, src, t, time.Time{}, w.Write)
	if t.alone && errors.Is(err, errMollieList) {
		err = tableAlone(ctx, t.name, err)
	}
	return table, err
}

func (k *mollieKind) syncRows(ctx context.Context, src Source, t mollieTable, since time.Time, write func(map[string]any) error) error {
	if t.name == "" {
		return invalid("unknown Mollie table")
	}
	// A provider object has fields its table does not declare.
	table, out := Table{Columns: mollieColumns(t)}, write
	write = func(row map[string]any) error {
		maps.DeleteFunc(row, func(name string, _ any) bool { return !mollieHasColumn(table, name) })
		return out(row)
	}
	if t.name == "current_settlements" {
		return k.current(ctx, src, write)
	}
	if t.parent == "" {
		return k.readList(ctx, src, t, t.path, func(o mollieObject) error {
			if mollieBefore(o, "createdAt", since) {
				return errMollieOlder
			}
			row, err := mollieRow(o, t)
			if err != nil {
				return err
			}
			if t.name == "settlements" {
				if err := mollieSettlementRow(o, row); err != nil {
					return err
				}
			}
			return write(row)
		})
	}
	parent := mollieTableOf(t.parent)
	methods := map[string]string{}
	return k.readList(ctx, src, parent, parent.path, func(p mollieObject) error {
		switch parent.name {
		case "payments":
			if mollieBefore(p, "createdAt", since) {
				return errMollieOlder
			}
			if !mollieCanHaveCaptures(p) {
				return nil
			}
		case "settlements":
			// The settlement list does not promise sort order. Only skip
			// child reads for individually known, already paid settlements.
			if p.text("status") == "paidout" && mollieBefore(p, "settledAt", since) {
				return nil
			}
		}
		id := p.text("id")
		return k.readList(ctx, src, t, fmt.Sprintf(t.path, url.PathEscape(id)), func(o mollieObject) error {
			if t.name == "balance_transactions" && mollieBefore(o, "createdAt", since) {
				return errMollieOlder
			}
			row, err := mollieRow(o, t)
			if err != nil {
				return err
			}
			if reported := row[t.parentKey]; reported != nil && reported != id {
				return refused(nil, "Mollie returned a %s row linked to a different parent", t.name)
			}
			row[t.parentKey] = id
			switch t.name {
			case "settlement_payments":
				row["payment_id"] = row["id"]
			case "balance_transactions":
				var contextFields mollieObject
				if data := o["context"]; data != nil {
					if err := json.Unmarshal(data, &contextFields); err != nil {
						return refused(nil, "Mollie returned malformed balance transaction context")
					}
				}
				for _, f := range mollieFields {
					if row[f.column] == nil && strings.HasSuffix(f.column, "_id") {
						if id := contextFields.text(f.field); id != "" {
							row[f.column] = id
						}
					}
				}
				if data := o["deductionDetails"]; len(data) > 0 && string(data) != "null" {
					row["deduction_details"] = data
				}
			}
			if t.name == "settlement_captures" {
				paymentID := o.text("paymentId")
				if !mollieID(paymentID) {
					return refused(nil, "Mollie returned a capture without a valid payment id")
				}
				method, ok := methods[paymentID]
				if !ok {
					var embed struct{ Payment mollieObject }
					if data := o["_embedded"]; data != nil {
						if err := json.Unmarshal(data, &embed); err != nil {
							return refused(nil, "Mollie returned a malformed embedded payment")
						}
					}
					payment := embed.Payment
					if payment == nil {
						var err error
						payment, err = k.object(ctx, src, "/payments/"+url.PathEscape(paymentID), false)
						if err != nil {
							return err
						}
					}
					method = payment.text("method")
					if payment.text("id") != paymentID || method == "" {
						return refused(nil, "Mollie returned no matching payment method for a settlement capture")
					}
					methods[paymentID] = method
				}
				row["method"] = method
			}
			return write(row)
		})
	})
}

func mollieCanHaveCaptures(payment mollieObject) bool {
	var links mollieObject
	_ = json.Unmarshal(payment["_links"], &links)
	// Mollie's payment resource exposes the capture collection link, capture
	// mode or amount captured on capture-capable payments.
	return payment.text("captureMode") != "" ||
		len(payment["amountCaptured"]) > 0 && string(payment["amountCaptured"]) != "null" ||
		len(links["captures"]) > 0 && string(links["captures"]) != "null"
}

func mollieID(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) < 0
}

func mollieSettlementRow(o mollieObject, row map[string]any) error {
	if row["status"] == nil || row["amount_value"] == nil || row["amount_currency"] == nil {
		return refused(nil, "Mollie returned an incomplete settlement")
	}
	if data := o["periods"]; len(data) > 0 && string(data) != "null" {
		row["periods"] = data
	}
	return nil
}

func (k *mollieKind) current(ctx context.Context, src Source, write func(map[string]any) error) error {
	rows := map[string]map[string]any{}
	var ids []string
	for _, slot := range []string{"open", "next"} {
		o, err := k.object(ctx, src, "/settlements/"+slot, true)
		if err != nil {
			return err
		}
		if o == nil {
			continue
		}
		id := o.text("id")
		row, err := mollieRow(o, mollieTableOf("current_settlements"))
		if err != nil {
			return err
		}
		if err := mollieSettlementRow(o, row); err != nil {
			return err
		}
		row["observation"] = slot
		if prior := rows[id]; prior != nil {
			row["observation"] = prior["observation"].(string) + "," + slot
		} else {
			ids = append(ids, id)
		}
		rows[id] = row
	}
	for _, id := range ids {
		if err := write(rows[id]); err != nil {
			return err
		}
	}
	return nil
}

func (k *mollieKind) get(ctx context.Context, src Source, target string) (int, []byte, error) {
	header := http.Header{"Authorization": {"Bearer " + strings.TrimSpace(src.Secret)}, "Accept": {"application/hal+json"}}
	status, answered, body, err := fetchWithHeader(ctx, k.http, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err == nil {
			req.Header = header.Clone()
		}
		return req, err
	})
	switch {
	case ctx.Err() != nil:
		return 0, nil, ctx.Err()
	case err != nil:
		// Do not surface transport errors containing provider cursor URLs.
		return 0, nil, refused(nil, "could not read Mollie; try again")
	case status == http.StatusUnauthorized:
		return 0, nil, rejectedCredential("Mollie", nil, "Mollie rejected this access token")
	case status == http.StatusForbidden:
		return 0, nil, refused(errMollieList, "Mollie refused this read; check the token scopes and account access")
	case status == http.StatusTooManyRequests:
		return 0, nil, refused(rateLimitOf(answered), "Mollie is limiting this token's requests; Helix will retry when the limit lifts")
	}
	return status, body, nil
}

func (k *mollieKind) object(ctx context.Context, src Source, path string, optional bool) (mollieObject, error) {
	status, body, err := k.get(ctx, src, k.base+path)
	if err != nil {
		return nil, err
	}
	if optional && status == http.StatusNoContent {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, refused(nil, "Mollie returned HTTP %d for a resource read", status)
	}
	var o mollieObject
	if err := json.Unmarshal(body, &o); err != nil || o == nil {
		return nil, refused(nil, "Mollie returned a malformed resource")
	}
	if !mollieID(o.text("id")) {
		return nil, refused(nil, "Mollie returned a resource without a valid id")
	}
	return o, nil
}

// Organization-level tokens must name a profile for these collections. Do not
// fall back to a default profile, which could silently lose the others.
func (k *mollieKind) readList(ctx context.Context, src Source, t mollieTable, path string, write func(mollieObject) error) error {
	if !t.profileScoped {
		return k.list(ctx, src, t, path, write)
	}
	var profiles []string
	if err := k.list(ctx, src, mollieProfiles, mollieProfiles.path, func(profile mollieObject) error {
		profiles = append(profiles, profile.text("id"))
		return nil
	}); err != nil {
		return err
	}
	for _, id := range profiles {
		q, err := url.ParseQuery(t.query)
		if err != nil {
			return err
		}
		q.Set("profileId", id)
		read := t
		read.query = q.Encode()
		if err := k.list(ctx, src, read, path, func(o mollieObject) error {
			if reported := o.text("profileId"); reported != "" && reported != id {
				// A settlement's payments come back for every profile, whatever
				// profileId asks for: each row is kept in its own profile's pass.
				if t.parent == "settlements" && slices.Contains(profiles, reported) {
					return nil
				}
				return refused(nil, "Mollie returned a %s row linked to a different profile", t.name)
			}
			o["profileId"] = encodeJSON(id)
			return write(o)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (k *mollieKind) list(ctx context.Context, src Source, t mollieTable, path string, write func(mollieObject) error) error {
	origin, err := url.Parse(k.base + path)
	if err != nil {
		return err
	}
	target := *origin
	target.RawQuery = t.query
	visited := map[string]bool{}
	for range maxMolliePages {
		if visited[target.String()] {
			return refused(errMollieList, "Mollie repeated a %s page", t.name)
		}
		visited[target.String()] = true
		status, body, err := k.get(ctx, src, target.String())
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			var why error
			if status < http.StatusInternalServerError {
				why = errMollieList
			}
			return refused(why, "Mollie returned HTTP %d for %s", status, t.name)
		}
		var page struct {
			Embedded map[string][]mollieObject `json:"_embedded"`
			Links    *struct {
				Next *struct{ Href string }
			} `json:"_links"`
		}
		if err := json.Unmarshal(body, &page); err != nil || page.Embedded[t.embedded] == nil || page.Links == nil {
			return refused(errMollieList, "Mollie returned a malformed %s page", t.name)
		}
		for _, row := range page.Embedded[t.embedded] {
			if id := row.text("id"); id == "" || (t.name != "permissions" && !mollieID(id)) {
				return refused(errMollieList, "Mollie returned a %s row without a valid id", t.name)
			}
			if err := write(row); err != nil {
				if errors.Is(err, errMollieOlder) {
					return nil
				}
				return err
			}
		}
		if page.Links.Next == nil {
			return nil
		}
		next, err := target.Parse(page.Links.Next.Href)
		if err != nil || next.Scheme != origin.Scheme || next.Host != origin.Host ||
			next.EscapedPath() != origin.EscapedPath() || next.User != nil ||
			next.Fragment != "" || next.Query().Get("from") == "" {
			return refused(errMollieList, "Mollie returned an invalid %s page link", t.name)
		}
		// Copy the cursor, never provider-supplied filters or credential targets.
		query := target.Query()
		query.Set("from", next.Query().Get("from"))
		target.RawQuery = query.Encode()
	}
	return refused(errMollieList, "Mollie %s exceeded %d pages", t.name, maxMolliePages)
}
