package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
}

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
	{name: "payouts", path: "/payouts", embedded: "payouts", scopes: "payouts.read", query: "limit=100"},
	{name: "invoices", path: "/invoices", embedded: "invoices", scopes: "invoices.read", query: "limit=100"},
	{name: "sales_invoices", path: "/sales-invoices", embedded: "invoices", scopes: "sales-invoices.read", query: "limit=100"},
	{name: "payment_links", path: "/payment-links", embedded: "payment_links", scopes: "payment-links.read", query: "limit=100"},
	{name: "payment_link_payments", path: "/payment-links/%s/payments", embedded: "payments", scopes: "payment-links.read payments.read", parent: "payment_links", parentKey: "payment_link_id", query: "limit=100"},
	{name: "customers", path: "/customers", embedded: "customers", scopes: "customers.read", query: "limit=100"},
	{name: "mandates", path: "/customers/%s/mandates", embedded: "mandates", scopes: "customers.read mandates.read", parent: "customers", parentKey: "customer_id", query: "limit=100"},
	{name: "subscriptions", path: "/subscriptions", embedded: "subscriptions", scopes: "subscriptions.read profiles.read", query: "limit=100", profileScoped: true},
	{name: "disputes", path: "/disputes", embedded: "disputes", scopes: "disputes.read", query: "limit=100"},
	{name: "dispute_defenses", path: "/disputes/%s/defenses", embedded: "disputeDefenses", scopes: "disputes.read", parent: "disputes", parentKey: "dispute_id", query: "limit=100"},
	{name: "files", path: "/files", embedded: "files", scopes: "files.read", query: "limit=100"},
	{name: "terminals", path: "/terminals", embedded: "terminals", scopes: "terminals.read", query: "limit=100"},
	{name: "profiles", path: "/profiles", embedded: "profiles", scopes: "profiles.read", query: "limit=100"},
	{name: "payment_methods", path: "/methods/all", embedded: "methods", scopes: "payments.read profiles.read", profileScoped: true},
	{name: "organizations", path: "/organizations/me", scopes: "organizations.read"},
	{name: "onboarding", path: "/onboarding/me", scopes: "onboarding.read"},
	{name: "connect_balance_transfers", path: "/connect/balance-transfers", embedded: "connect_balance_transfers", scopes: "balance-transfers.read", query: "limit=100"},
	{name: "unmatched_credit_transfers", path: "/unmatched-credit-transfers", embedded: "unmatched-credit-transfers", scopes: "unmatched-credit-transfers.read", query: "limit=100"},
	{name: "webhooks", path: "/webhooks", embedded: "webhooks", scopes: "webhooks.read", query: "limit=100"},
}

var mollieFields = []struct{ field, column string }{
	{"resource", "resource"}, {"mode", "mode"}, {"status", "status"}, {"type", "type"},
	{"description", "description"}, {"reference", "reference"}, {"currency", "currency"},
	{"createdAt", "created_at"}, {"settledAt", "settled_at"}, {"paidAt", "paid_at"},
	{"reversedAt", "reversed_at"},
	{"method", "method"}, {"balanceId", "balance_id"}, {"settlementId", "settlement_id"},
	{"paymentId", "payment_id"}, {"profileId", "profile_id"}, {"invoiceId", "invoice_id"},
	{"customerId", "customer_id"}, {"subscriptionId", "subscription_id"}, {"mandateId", "mandate_id"},
	{"paymentLinkId", "payment_link_id"}, {"disputeId", "dispute_id"},
	{"name", "name"}, {"filename", "filename"}, {"dueAt", "due_at"}, {"issuedAt", "issued_at"},
	{"captureId", "capture_id"}, {"refundId", "refund_id"}, {"chargebackId", "chargeback_id"},
	{"transferId", "transfer_id"}, {"completedAt", "completed_at"}, {"canceledAt", "canceled_at"},
}

var mollieAmounts = []struct{ field, prefix string }{
	{"amount", "amount"}, {"settlementAmount", "settlement_amount"},
	{"availableAmount", "available_amount"}, {"pendingAmount", "pending_amount"},
	{"initialAmount", "initial_amount"}, {"resultAmount", "result_amount"}, {"deductions", "deductions"},
	{"netAmount", "net_amount"}, {"vatAmount", "vat_amount"}, {"grossAmount", "gross_amount"},
	{"amountDue", "amount_due"}, {"subtotalAmount", "subtotal_amount"}, {"totalAmount", "total_amount"},
	{"totalVatAmount", "total_vat_amount"}, {"discountedSubtotalAmount", "discounted_subtotal_amount"},
	{"amountRefunded", "amount_refunded"}, {"amountRemaining", "amount_remaining"},
	{"amountCaptured", "amount_captured"}, {"amountChargedBack", "amount_charged_back"},
}

var mollieReferences = []struct{ column, table string }{
	{"balance_id", "balances"}, {"settlement_id", "settlements"}, {"payment_id", "payments"},
	{"profile_id", "profiles"}, {"invoice_id", "invoices"}, {"customer_id", "customers"},
	{"subscription_id", "subscriptions"}, {"mandate_id", "mandates"},
	{"payment_link_id", "payment_links"}, {"dispute_id", "disputes"},
	{"capture_id", "captures"}, {"refund_id", "refunds"}, {"chargeback_id", "chargebacks"},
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
	for _, t := range mollieTables {
		if !readable[t.name] {
			continue
		}
		table := Table{Name: t.name, PrimaryKey: []string{"id"}, Columns: []Column{{Name: "id", Type: "string"}}}
		if t.name == "payment_methods" {
			table.PrimaryKey = append(table.PrimaryKey, "profile_id")
		}
		for _, f := range mollieFields {
			table.Columns = append(table.Columns, Column{Name: f.column, Type: "string", Nullable: f.column != t.parentKey && !(t.profileScoped && f.column == "profile_id")})
		}
		for _, a := range mollieAmounts {
			for _, suffix := range []string{"_value", "_currency"} {
				table.Columns = append(table.Columns, Column{Name: a.prefix + suffix, Type: "string", Nullable: true})
			}
		}
		if t.name == "settlements" || t.name == "current_settlements" {
			table.Columns = append(table.Columns, Column{Name: "periods", Type: "string", Nullable: true})
		}
		if t.embedded == "chargebacks" {
			table.Columns = append(table.Columns, Column{Name: "reason_code", Type: "string", Nullable: true},
				Column{Name: "reason_description", Type: "string", Nullable: true})
		}
		if t.name == "balance_transactions" {
			table.Columns = append(table.Columns, Column{Name: "deduction_details", Type: "string", Nullable: true})
		}
		if t.name == "current_settlements" {
			table.Columns = append(table.Columns, Column{Name: "observation", Type: "string"}, Column{Name: "observed_at", Type: "string"})
		}
		for _, ref := range mollieReferences {
			if ref.table != t.name && readable[ref.table] && (ref.column == t.parentKey || ref.column == "profile_id" && t.profileScoped || mollieHasReference(t.name, ref.column)) {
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

func mollieHasReference(table, column string) bool {
	switch table {
	case "settlements", "current_settlements":
		return column == "balance_id" || column == "invoice_id"
	case "payments", "settlement_payments", "payment_link_payments":
		if table != "payments" && column == "payment_id" {
			return true
		}
		return column == "profile_id" || column == "customer_id" || column == "settlement_id" ||
			column == "subscription_id" || column == "mandate_id" || column == "payment_link_id"
	case "captures", "refunds", "chargebacks", "settlement_captures", "settlement_refunds", "settlement_chargebacks":
		return column == "payment_id" || column == "settlement_id"
	case "subscriptions":
		return column == "customer_id" || column == "mandate_id"
	case "disputes":
		return column == "payment_id"
	case "payouts":
		return column == "balance_id" || column == "settlement_id"
	case "balance_transactions":
		return column == "payment_id" || column == "capture_id" || column == "refund_id" ||
			column == "chargeback_id" || column == "settlement_id" || column == "invoice_id"
	case "payment_links", "terminals", "files":
		return column == "profile_id"
	}
	return false
}

func mollieRow(o mollieObject) map[string]any {
	row := map[string]any{"id": o.text("id")}
	for _, f := range mollieFields {
		if s := o.text(f.field); s != "" {
			row[f.column] = s
		}
	}
	var reason mollieObject
	if json.Unmarshal(o["reason"], &reason) == nil {
		for _, field := range []string{"code", "description"} {
			if value := reason.text(field); value != "" {
				row["reason_"+field] = value
			}
		}
	}
	for _, a := range mollieAmounts {
		var amount mollieObject
		if json.Unmarshal(o[a.field], &amount) == nil && amount != nil {
			if v := amount.text("value"); v != "" {
				row[a.prefix+"_value"] = v
			}
			if v := amount.text("currency"); v != "" {
				row[a.prefix+"_currency"] = v
			}
		}
	}
	return row
}

func (k *mollieKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return table, k.syncRows(ctx, src, mollieTableOf(table.Name), time.Time{}, w.Write)
}

func (k *mollieKind) syncRows(ctx context.Context, src Source, t mollieTable, since time.Time, write func(map[string]any) error) error {
	if t.name == "" {
		return invalid("unknown Mollie table")
	}
	if t.name == "current_settlements" {
		return k.current(ctx, src, write)
	}
	if t.embedded == "" {
		o, err := k.object(ctx, src, t.path, false)
		if err != nil {
			return err
		}
		return write(mollieRow(o))
	}
	if t.parent == "" {
		return k.readList(ctx, src, t, t.path, func(o mollieObject) error {
			if mollieBefore(o, "createdAt", since) {
				return errMollieOlder
			}
			row := mollieRow(o)
			if t.name == "customers" {
				delete(row, "name")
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
			row := mollieRow(o)
			if reported := row[t.parentKey]; reported != nil && reported != id {
				return refused(nil, "Mollie returned a %s row linked to a different parent", t.name)
			}
			row[t.parentKey] = id
			switch t.name {
			case "settlement_payments", "payment_link_payments":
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
					row["deduction_details"] = string(data)
				}
			}
			if t.name == "settlement_captures" {
				if row["amount_value"] == nil || row["amount_currency"] == nil {
					return refused(nil, "Mollie returned a settlement capture without an amount")
				}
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
		row["periods"] = string(data)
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
		row := mollieRow(o)
		if err := mollieSettlementRow(o, row); err != nil {
			return err
		}
		row["observed_at"] = time.Now().UTC().Format(time.RFC3339Nano)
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
	status, body, err := fetchGet(ctx, k.http, target, nil, header)
	switch {
	case ctx.Err() != nil:
		return 0, nil, ctx.Err()
	case err != nil:
		// Do not surface transport errors containing provider cursor URLs.
		return 0, nil, refused(nil, "could not read Mollie; try again")
	case status == http.StatusUnauthorized:
		return 0, nil, rejectedCredential("Mollie", nil, "Mollie rejected this access token")
	case status == http.StatusForbidden:
		return 0, nil, refused(nil, "Mollie refused this read; check the token scopes and account access")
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
	if path == "/onboarding/me" && o.text("status") != "" {
		o["id"] = json.RawMessage(`"me"`)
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
	profiles := mollieTableOf("profiles")
	return k.list(ctx, src, profiles, profiles.path, func(profile mollieObject) error {
		id := profile.text("id")
		q, err := url.ParseQuery(t.query)
		if err != nil {
			return err
		}
		q.Set("profileId", id)
		read := t
		read.query = q.Encode()
		return k.list(ctx, src, read, path, func(o mollieObject) error {
			if reported := o.text("profileId"); reported != "" && reported != id {
				return refused(nil, "Mollie returned a %s row linked to a different profile", t.name)
			}
			o["profileId"] = encodeJSON(id)
			return write(o)
		})
	})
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
			return refused(nil, "Mollie repeated a %s page", t.name)
		}
		visited[target.String()] = true
		status, body, err := k.get(ctx, src, target.String())
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return refused(nil, "Mollie returned HTTP %d for %s", status, t.name)
		}
		var page struct {
			Embedded map[string][]mollieObject `json:"_embedded"`
			Links    *struct {
				Next *struct{ Href string }
			} `json:"_links"`
		}
		if err := json.Unmarshal(body, &page); err != nil || page.Embedded[t.embedded] == nil || page.Links == nil {
			return refused(nil, "Mollie returned a malformed %s page", t.name)
		}
		for _, row := range page.Embedded[t.embedded] {
			if id := row.text("id"); id == "" || (t.name != "permissions" && !mollieID(id)) {
				return refused(nil, "Mollie returned a %s row without a valid id", t.name)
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
			return refused(nil, "Mollie returned an invalid %s page link", t.name)
		}
		// Copy the cursor, never provider-supplied filters or credential targets.
		query := target.Query()
		query.Set("from", next.Query().Get("from"))
		target.RawQuery = query.Encode()
	}
	return refused(nil, "Mollie %s exceeded %d pages", t.name, maxMolliePages)
}
