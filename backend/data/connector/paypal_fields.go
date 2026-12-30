package connector

import (
	"bytes"
	"encoding/json"
	"regexp"
)

// paypalFields is an allowlist of response fields. PayPal mixes payer
// identities and free text into the same objects, so nothing unnamed is kept.
type paypalFields map[string]paypalFields

var paypalFieldToken = regexp.MustCompile(`[{}]|[a-z_]+`)

// paypalAllow reads "a b{c d{e}}".
func paypalAllow(spec string) paypalFields {
	root := paypalFields{}
	stack := []paypalFields{root}
	var last paypalFields
	for _, token := range paypalFieldToken.FindAllString(spec, -1) {
		switch token {
		case "{":
			stack = append(stack, last)
		case "}":
			stack = stack[:len(stack)-1]
		default:
			last = paypalFields{}
			stack[len(stack)-1][token] = last
		}
	}
	return root
}

// keep copies the allowed part of v, or returns nil. A field without children
// keeps only scalars, so an unexpected object cannot slip through. Lists keep
// their length where their elements are objects.
func (f paypalFields) keep(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, 0, len(x))
		for _, element := range x {
			if kept := f.keep(element); kept != nil {
				out = append(out, kept)
			} else if len(f) > 0 {
				out = append(out, map[string]any{})
			}
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for name, sub := range f {
			if kept := sub.keep(x[name]); kept != nil {
				out[name] = kept
			}
		}
		if len(out) > 0 {
			return out
		}
	case string, bool, json.Number:
		if len(f) == 0 {
			return x
		}
	}
	return nil
}

func paypalDecode(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	return d.Decode(v)
}

var paypalTransactionFields = paypalAllow(`
	transaction_info{bank_reference_id instrument_type instrument_sub_type payment_method_type
		protection_eligibility custom_field payment_tracking_id credit_term annual_percentage_rate}
	cart_info{paypal_invoice_id tax_inclusive item_details{item_code item_name item_quantity invoice_number
		item_unit_price{currency_code value} item_amount{currency_code value}
		discount_amount{currency_code value} adjustment_amount{currency_code value}
		tax_percentage tax_amounts{tax_amount{currency_code value}} total_item_amount{currency_code value}}}
	incentive_info{incentive_details{incentive_type incentive_code incentive_program_code
		incentive_amount{currency_code value}}}
`)

// The transaction_info strings and money amounts stored as columns of their own.
var paypalTransactionStrings = []string{"bank_reference_id", "instrument_type", "instrument_sub_type",
	"payment_method_type", "protection_eligibility", "custom_field", "payment_tracking_id", "credit_term",
	"annual_percentage_rate"}

var paypalTransactionMoney = []string{"discount", "sales_tax", "shipping", "shipping_discount",
	"shipping_tax", "insurance", "tip", "other", "credit_transactional_fee", "credit_promotional_fee"}

// paypalMoneyColumns names the amount and currency columns of a money field,
// and the response field they come from.
func paypalMoneyColumns(name string) (amount, currency, field string) {
	switch name {
	case "credit_transactional_fee", "credit_promotional_fee":
		return name, name + "_currency_code", name
	}
	return name + "_amount", name + "_currency_code", name + "_amount"
}

func paypalTransactionExtraColumns() []Column {
	columns := []Column{
		{Name: "cart_items", Type: "array", Nullable: true},
		{Name: "paypal_invoice_id", Type: "string", Nullable: true},
		{Name: "tax_inclusive", Type: "boolean", Nullable: true},
		{Name: "incentive_details", Type: "array", Nullable: true},
	}
	for _, name := range paypalTransactionStrings {
		columns = append(columns, Column{Name: name, Type: "string", Nullable: true})
	}
	for _, name := range paypalTransactionMoney {
		amount, currency, _ := paypalMoneyColumns(name)
		columns = append(columns, Column{Name: amount, Type: "number", Nullable: true}, Column{Name: currency, Type: "string", Nullable: true})
	}
	return columns
}

// paypalTransactionExtra fills the optional columns; what PayPal leaves out,
// or sends in another shape, stays null.
func paypalTransactionExtra(detail map[string]any, row map[string]any) {
	kept, _ := paypalTransactionFields.keep(detail).(map[string]any)
	info, _ := kept["transaction_info"].(map[string]any)
	cart, _ := kept["cart_info"].(map[string]any)
	incentive, _ := kept["incentive_info"].(map[string]any)
	row["cart_items"], row["incentive_details"] = paypalList(cart["item_details"]), paypalList(incentive["incentive_details"])
	invoice, _ := cart["paypal_invoice_id"].(string)
	row["paypal_invoice_id"] = paypalOptional(invoice)
	row["tax_inclusive"] = nil
	if inclusive, ok := cart["tax_inclusive"].(bool); ok {
		row["tax_inclusive"] = inclusive
	}
	for _, name := range paypalTransactionStrings {
		s, _ := info[name].(string)
		row[name] = paypalOptional(s)
	}
	raw, _ := detail["transaction_info"].(map[string]any)
	for _, name := range paypalTransactionMoney {
		amount, currency, field := paypalMoneyColumns(name)
		row[amount], row[currency] = nil, nil
		var money paypalMoney
		if data, err := json.Marshal(raw[field]); err == nil && json.Unmarshal(data, &money) == nil && money.valid() {
			row[amount], row[currency] = json.Number(money.Value), money.Currency
		}
	}
}

func paypalList(v any) any {
	if list, ok := v.([]any); ok {
		return list
	}
	return nil
}

var paypalDisputeFields = paypalAllow(`
	buyer_response_due_date external_reason_code dispute_outcome{outcome_reason}
	adjudications{type adjudication_time reason dispute_life_cycle_stage}
	messages{posted_by time_posted}
	supporting_info{source provided_time dispute_life_cycle_stage}
	allowed_response_options{accept_claim{accept_claim_types}
		acknowledge_return_item{acknowledgement_types} make_offer{offer_types}}
	offer{offer_type buyer_requested_amount{currency_code value} seller_offered_amount{currency_code value}
		history{actor event_type offer_type offer_time dispute_life_cycle_stage offer_amount{currency_code value}}}
	refund_details{allowed_refund_amount{currency_code value}
		transactions{id create_time gross_amount{currency_code value}}}
	disputed_transactions{seller_transaction_id buyer_transaction_id reference_id create_time transaction_status
		invoice_number custom gross_amount{currency_code value}
		items{item_id item_name item_description item_quantity item_type partner_transaction_id reason
			dispute_amount{currency_code value}}}
	evidences{evidence_type source date item_id item_type dispute_life_cycle_stage
		action_info{action mandatory response_option}
		evidence_info{refund_ids tracking_info{carrier_name carrier_name_other tracking_number tracking_url}}}
	extensions{merchant_contacted merchant_contacted_outcome merchant_contacted_time merchant_contacted_mode
		buyer_contacted_time buyer_contacted_channel reported_source
		billing_dispute_properties{
			duplicate_transaction{received_duplicate original_transaction{buyer_transaction_id seller_transaction_id
				reference_id create_time transaction_status invoice_number custom gross_amount{currency_code value}
				items{item_id item_name item_description item_quantity item_type partner_transaction_id reason
					dispute_amount{currency_code value}}}}
			incorrect_transaction_amount{correct_transaction_amount{currency_code value} correct_transaction_time}
			payment_by_other_means{charge_different_from_original received_duplicate payment_method}
			credit_not_processed{issue_type expected_refund{currency_code value}
				cancellation_details{cancellation_date cancellation_number cancelled cancellation_mode}
				product_details{expected_delivery_date product_received product_received_time sub_reasons purchase_url
					return_details{return_time mode receipt return_confirmation_number returned}}
				service_details{service_started sub_reasons purchase_url}
				agreed_refund_details{merchant_agreed_refund merchant_agreed_refund_time}}
			canceled_recurring_billing{expected_refund{currency_code value}
				cancellation_details{cancellation_date cancellation_number cancelled cancellation_mode}}}
		merchandize_dispute_properties{issue_type
			product_details{expected_delivery_date product_received product_received_time sub_reasons purchase_url
				return_details{return_time mode receipt return_confirmation_number returned}}
			service_details{service_started sub_reasons purchase_url}
			cancellation_details{cancellation_date cancellation_number cancelled cancellation_mode}}}
`)

var paypalDisputeLists = []string{"disputed_transactions", "adjudications", "messages", "evidences", "supporting_info"}

var paypalDisputeObjects = []string{"extensions", "offer", "refund_details", "allowed_response_options"}

func paypalDisputeExtraColumns() []Column {
	columns := []Column{
		{Name: "buyer_response_due_date", Type: "timestamp", Nullable: true},
		{Name: "external_reason_code", Type: "string", Nullable: true},
		{Name: "outcome_reason", Type: "string", Nullable: true},
	}
	for _, name := range paypalDisputeLists {
		columns = append(columns, Column{Name: name, Type: "array", Nullable: true})
	}
	for _, name := range paypalDisputeObjects {
		columns = append(columns, Column{Name: name, Type: "object", Nullable: true})
	}
	return columns
}

func paypalDisputeExtra(detail map[string]any, row map[string]any) {
	kept, _ := paypalDisputeFields.keep(detail).(map[string]any)
	due, _ := kept["buyer_response_due_date"].(string)
	code, _ := kept["external_reason_code"].(string)
	outcome, _ := kept["dispute_outcome"].(map[string]any)
	reason, _ := outcome["outcome_reason"].(string)
	row["buyer_response_due_date"] = paypalOptional(paypalTime(due))
	row["external_reason_code"], row["outcome_reason"] = paypalOptional(code), paypalOptional(reason)
	for _, name := range paypalDisputeLists {
		row[name] = paypalList(kept[name])
	}
	for _, name := range paypalDisputeObjects {
		row[name] = kept[name]
	}
}
