package model

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"golang.org/x/text/unicode/norm"
)

// FoundryReviewDecisionKind selects one of the decision shapes.
type FoundryReviewDecisionKind string

const (
	FoundryReviewResolve FoundryReviewDecisionKind = "resolve"
	FoundryReviewProp    FoundryReviewDecisionKind = "prop"
	FoundryReviewRelease FoundryReviewDecisionKind = "release"
	FoundryReviewReject  FoundryReviewDecisionKind = "reject"
	// FoundryReviewWithdraw is a release a person took back after a load may
	// have written it (contract 4.16.0): the release as it was sent, same id,
	// time, claim, place and statement, with this kind. Only a load's list
	// holds one (foundry_load_decisions), in place of that load's copy of the
	// release, which an Extract sends with its document as the engine's
	// `withdraw` decision: what the release wrote is taken back, and the claim
	// is held again. The ontology keeps no decision for it, so no later load
	// reads the approval.
	FoundryReviewWithdraw FoundryReviewDecisionKind = "withdraw"
)

// FoundryReviewDecision is an ontology-wide override, applied from the next
// load; a release also joins the current load's list as it is settled, and a
// resend job applies it there (store.SettleFoundryReviews). Resolve identifies a
// document name; a nil EntityKey means not in data.
// Prop identifies an entity property and carries a JSON scalar (including null).
// Release identifies one review of a document holding a claim back, by its
// ClaimKey and ClaimSpan: a person's word that what it states holds, bound by
// StatementHash to what they read. It names no type, as what it writes is the
// engine's to read from the document. Reject identifies a review as a
// release does, and is a person's word that what it states is wrong: it
// goes to no engine and no load's list, and a claim has a release or a
// reject, never both (store.SettleFoundryReviews). Validate guards this sum
// type at every storage boundary.
type FoundryReviewDecision struct {
	ID              string
	OntologyID      string
	Kind            FoundryReviewDecisionKind
	Type            string
	DocID           *string
	NormName        *string
	EntityKey       *string
	Prop            *string
	Value           json.RawMessage
	ClaimKey        *string
	ClaimSpan       *FoundryClaimSpan
	StatementHash   *string
	DecidedByUserID string
	DecidedAt       time.Time
	// DocumentIDs are the documents the review quoted, which a prop
	// decision's value came from; settling records them, and nothing reads
	// them back into the decision.
	DocumentIDs []string
	// Applied is what became of the decision in the ontology's current load,
	// which ListFoundryReviewDecisions and store.SettleFoundryReviews read: nil
	// when that load's list doesn't hold it, or no job has reported on it.
	Applied *FoundryDecisionApplied
	// Drawn is how the review queue showed the card the decision was made
	// on; nil for one made elsewhere. Only foundry_review_decisions keeps
	// it: no load's list or Extract carries it.
	Drawn *FoundryReviewDrawn
}

// FoundryReviewDrawn is how the review queue showed a card: in its order of
// facts written, or drawn at random from a score band to measure precision.
type FoundryReviewDrawn string

const (
	FoundryDrawnRanked FoundryReviewDrawn = "ranked"
	FoundryDrawnRandom FoundryReviewDrawn = "random"
)

// ParseFoundryReviewDrawn reads a settle's drawn: empty is none (a decision
// made outside the queue), and anything but ranked or random is refused.
func ParseFoundryReviewDrawn(s string) (*FoundryReviewDrawn, error) {
	switch d := FoundryReviewDrawn(s); d {
	case "":
		return nil, nil
	case FoundryDrawnRanked, FoundryDrawnRandom:
		return &d, nil
	default:
		return nil, fmt.Errorf("drawn must be ranked or random, not %q", s)
	}
}

func (d FoundryReviewDecision) Validate() error {
	nonempty := func(s *string) bool { return s != nil && *s != "" }
	if d.ID == "" || d.OntologyID == "" || d.DecidedByUserID == "" {
		return fmt.Errorf("decision identity and actor are required")
	}
	if d.Drawn != nil {
		if _, err := ParseFoundryReviewDrawn(string(*d.Drawn)); err != nil || *d.Drawn == "" {
			return fmt.Errorf("invalid drawn %q", *d.Drawn)
		}
	}
	if d.OfClaim() {
		if d.Type != "" || !nonempty(d.DocID) || !foundrySHA256(d.ClaimKey) || !foundrySHA256(d.StatementHash) || d.ClaimSpan == nil || d.ClaimSpan.Start >= d.ClaimSpan.End ||
			d.NormName != nil || d.EntityKey != nil || d.Prop != nil || len(d.Value) != 0 {
			return fmt.Errorf("invalid %s decision", d.Kind)
		}
		return nil
	}
	if d.Type == "" || d.ClaimKey != nil || d.ClaimSpan != nil || d.StatementHash != nil {
		return fmt.Errorf("decision identity and actor are required")
	}
	switch d.Kind {
	case FoundryReviewResolve:
		if !nonempty(d.DocID) || !nonempty(d.NormName) || d.Prop != nil || len(d.Value) != 0 || (d.EntityKey != nil && !nonempty(d.EntityKey)) {
			return fmt.Errorf("invalid resolve decision")
		}
	case FoundryReviewProp:
		if d.DocID != nil || d.NormName != nil || !nonempty(d.EntityKey) || !nonempty(d.Prop) || !json.Valid(d.Value) {
			return fmt.Errorf("invalid prop decision")
		}
		var v any
		if err := json.Unmarshal(d.Value, &v); err != nil {
			return err
		}
		switch v.(type) {
		case []any, map[string]any:
			return fmt.Errorf("property value must be a scalar")
		}
	default:
		return fmt.Errorf("unknown decision kind %q", d.Kind)
	}
	return nil
}

// OfClaim reports a decision on one review of a held claim, which it names
// by its document, its claim's key and its quote's place: a release, a
// reject, or a release taken back (a withdraw).
func (d FoundryReviewDecision) OfClaim() bool {
	return d.Kind == FoundryReviewRelease || d.Kind == FoundryReviewReject || d.Kind == FoundryReviewWithdraw
}

// FoundryClaimSpan is where a review's quote is in its document, as the engine
// keeps it: its section, and its byte range in the section.
type FoundryClaimSpan struct {
	Section, Start, End uint32
}

// FoundryStatementHash is what binds a release to the claim a person read: the
// SHA-256, in lowercase hexadecimal, of the review's link and stored statement,
// which the card shows. The engine reads the same (held::Statement::hash), and
// so does the site (reviews/model.ts statementHash).
func FoundryStatementHash(link, statement string) string {
	sum := sha256.Sum256([]byte(link + "\x1f" + statement))
	return hex.EncodeToString(sum[:])
}

// FoundryHeldValue is a value the engine held back for a person (a review of
// reason attribute_low_confidence): whose and which property's it is, and the
// claim that states it, by its key and place in its document. The key hashes
// the claim, its value with it, and is the same in every load.
type FoundryHeldValue struct {
	Type, EntityKey, Prop string
	DocID, ClaimKey       string
	Span                  FoundryClaimSpan
}

// Hash binds a rejection of h to what a person read: whose value it is and
// which claim states it, as the cards index (reviewcards.HeldValueHash) and
// the site (reviews/model.ts heldValueHash) hash it. A load that reads the
// claim as another entity's asks again.
func (h FoundryHeldValue) Hash() string {
	return FoundryStatementHash(h.Type+"\x1f"+h.EntityKey+"\x1f"+h.Prop, h.ClaimKey)
}

// foundrySHA256 reports whether hash is one the engine takes
// (held::ClaimKey::parse, held::StatementHash::parse): 64 lowercase hexadecimal
// digits. One it doesn't fails the whole Extract, so none is stored.
func foundrySHA256(hash *string) bool {
	if hash == nil || len(*hash) != 64 {
		return false
	}
	return strings.IndexFunc(*hash, func(r rune) bool {
		return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f')
	}) < 0
}

// FoundryPropType is a property's declared type in an ontology's TOML
// (schema::PropType): what a prop decision's value must parse as.
type FoundryPropType string

const (
	FoundryPropString   FoundryPropType = "string"
	FoundryPropInteger  FoundryPropType = "integer"
	FoundryPropFloat    FoundryPropType = "float"
	FoundryPropBoolean  FoundryPropType = "boolean"
	FoundryPropDate     FoundryPropType = "date"
	FoundryPropDateTime FoundryPropType = "datetime"
)

// FoundryDecisionType is what a decision is checked against of one type of
// an ontology: its props' types, and its key props, none for a named type.
type FoundryDecisionType struct {
	Props map[string]FoundryPropType
	Key   []string
}

// FoundryDecisionTypes reads the type/property identities of an ontology TOML.
// Missing types means an empty ontology. Invalid TOML fails closed.
func FoundryDecisionTypes(ontologyTOML string) (map[string]FoundryDecisionType, error) {
	var schema struct {
		Types map[string]FoundryDecisionType
	}
	_, err := toml.Decode(ontologyTOML, &schema)
	return schema.Types, err
}

// FoundryOneValuedLink reports whether an ontology TOML declares link as a
// link that holds one value (`cardinality = "one"`; the engine's default is
// "many", schema::Cardinality). A missing link holds none. Invalid TOML fails
// closed.
//
// From contract 4.14.0 a person's approval of a held claim of such a link is
// a decision of what it holds, so a claim held as `conflict` there can be
// approved; on any other link a `conflict` is a property that differs from
// the fact the graph holds, which an approval can't change.
func FoundryOneValuedLink(ontologyTOML, link string) (bool, error) {
	var schema struct {
		Links map[string]struct{ Cardinality string }
	}
	if _, err := toml.Decode(ontologyTOML, &schema); err != nil {
		return false, err
	}
	return schema.Links[link].Cardinality == "one", nil
}

// Fits reports whether the ontology of types still takes d as the engine
// checks an Extract's decisions (decision::Decisions::validate), which
// refuses the whole request over one that doesn't: d's type is there, its
// entity key names an entity of that type (Identifies), a resolve's
// normalized name is one, and a prop decision's prop is there and its value
// parses as the prop's type. A version that changes a prop's type, or a
// type's key, leaves decisions that no longer fit.
func (d FoundryReviewDecision) Fits(types map[string]FoundryDecisionType) bool {
	// A decision on a claim names no type: any version takes it.
	if d.OfClaim() {
		return d.Validate() == nil
	}
	ty, ok := types[d.Type]
	if !ok || d.Validate() != nil || d.EntityKey != nil && !ty.Identifies(*d.EntityKey) {
		return false
	}
	if d.Kind == FoundryReviewResolve {
		return strings.TrimSpace(*d.DocID) != "" && FoundryNormName(*d.NormName) == *d.NormName
	}
	kind, ok := ty.Props[*d.Prop]
	if !ok {
		return false
	}
	_, err := kind.DecisionValue(d.Value)
	return err == nil
}

// Extractable reports whether an Extract of a version of types takes d, as
// the engine reads its decisions (decision::Decisions::fit): every decision
// that Fits, and a resolve of a type still there, with its document and
// normalized name, whose entity_key the type's identity no longer reads (a
// key changed since it was settled). The engine keeps that resolve
// (decision::Choice::Stale), so its name is reviewed again rather than
// matched another way, and counts it in stale_decisions. A reject fits every
// version, so no version prunes it, and is sent with no Extract: no load's
// list holds one.
func (d FoundryReviewDecision) Extractable(types map[string]FoundryDecisionType) bool {
	if d.Kind != FoundryReviewResolve {
		return d.Fits(types)
	}
	_, ok := types[d.Type]
	return ok && d.Validate() == nil && strings.TrimSpace(*d.DocID) != "" && FoundryNormName(*d.NormName) == *d.NormName
}

// Identifies reports whether key names an entity of t as a decision's
// entity_key does (decision::entity): for a named type its normalized name
// (FoundryNormName of itself), for a keyed one the canonical encoding
// (schema::Key) of one value per key prop, each tagged with its prop's type.
func (t FoundryDecisionType) Identifies(key string) bool {
	if len(t.Key) == 0 {
		return key != "" && FoundryNormName(key) == key
	}
	values, ok := decodeFoundryKey(key)
	if !ok || len(values) != len(t.Key) {
		return false
	}
	tags := map[FoundryPropType]rune{FoundryPropString: 's', FoundryPropInteger: 'i', FoundryPropDate: 'd', FoundryPropDateTime: 't'}
	for i, v := range values {
		tag, keyable := tags[t.Props[t.Key[i]]]
		if !keyable || tag != v.tag {
			return false
		}
	}
	return true
}

// foundryKeyValue is one value of a key's encoding: its type's tag and its
// text, unescaped.
type foundryKeyValue struct {
	tag  rune
	body string
}

// decodeFoundryKey reads a key's encoding as schema::Key::parse does: values
// separated by '|', each tagged s(tring), i(nteger), d(ate) or t (datetime);
// a string escapes '\', '|' and control characters (\u{hex}). It accepts
// only an encoding the engine makes: canonical for every value's type, so
// encoding the values again gives the key back.
func decodeFoundryKey(encoded string) ([]foundryKeyValue, bool) {
	var values []foundryKeyValue
	runes := []rune(encoded)
	for i := 0; ; {
		if i >= len(runes) {
			return nil, false
		}
		v := foundryKeyValue{tag: runes[i]}
		i++
		var body strings.Builder
		ended := false
		for i < len(runes) && !ended {
			c := runes[i]
			i++
			switch {
			case c == '|':
				ended = true
			case c == '\\' && v.tag == 's':
				if i >= len(runes) {
					return nil, false
				}
				e := runes[i]
				i++
				switch e {
				case '\\', '|':
					body.WriteRune(e)
				case 'u':
					end := slices.Index(runes[i:], '}')
					if end < 0 || end == 0 || runes[i] != '{' {
						return nil, false
					}
					code, err := strconv.ParseUint(string(runes[i+1:i+end]), 16, 32)
					if err != nil || !utf8.ValidRune(rune(code)) {
						return nil, false
					}
					body.WriteRune(rune(code))
					i += end + 1
				default:
					return nil, false
				}
			case unicode.IsControl(c):
				return nil, false
			default:
				body.WriteRune(c)
			}
		}
		v.body = body.String()
		values = append(values, v)
		if !ended {
			break
		}
	}
	var again strings.Builder
	for i, v := range values {
		if i > 0 {
			again.WriteRune('|')
		}
		again.WriteRune(v.tag)
		switch v.tag {
		case 's':
			if v.body == "" {
				return nil, false
			}
			for _, c := range v.body {
				switch {
				case c == '\\':
					again.WriteString(`\\`)
				case c == '|':
					again.WriteString(`\|`)
				case unicode.IsControl(c):
					fmt.Fprintf(&again, `\u{%x}`, c)
				default:
					again.WriteRune(c)
				}
			}
		case 'i':
			n, err := strconv.ParseInt(v.body, 10, 64)
			if err != nil {
				return nil, false
			}
			again.WriteString(strconv.FormatInt(n, 10))
		case 'd':
			if !foundryISODate(v.body) {
				return nil, false
			}
			again.WriteString(v.body)
		case 't':
			canonical, ok := foundryDateTime(v.body)
			if !ok {
				return nil, false
			}
			again.WriteString(canonical)
		default:
			return nil, false
		}
	}
	return values, again.String() == encoded
}

// DecisionValue reads raw, a decision's JSON value, as the engine does
// (decision::Value::parse, then schema::PropType::parse): null removes the
// prop, and anything else must be of the JSON kind ty takes, with no
// coercion: a string for string, date and datetime, true or false for
// boolean, an integer that fits 64 bits for integer and a finite number for
// float. Strings are trimmed and must not be empty; a date is YYYY, YYYY-MM
// or YYYY-MM-DD with a real month and day; a datetime is RFC 3339 whose UTC
// year has four digits. It returns the value as the engine keeps it: a
// trimmed string, or a datetime in UTC truncated to the millisecond
// (foundryDateTime); an error is a value the engine refuses.
func (ty FoundryPropType) DecisionValue(raw json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil || decoder.More() {
		return nil, fmt.Errorf("decision value %s is not one JSON value", raw)
	}
	refused := fmt.Errorf("decision value %s is not a %s", raw, ty)
	var parsed any
	switch v := value.(type) {
	case nil:
		return json.RawMessage("null"), nil
	case string:
		text := strings.TrimSpace(v)
		switch ty {
		case FoundryPropString:
			if text == "" {
				return nil, refused
			}
			parsed = text
		case FoundryPropDate:
			if !foundryISODate(text) {
				return nil, refused
			}
			parsed = text
		case FoundryPropDateTime:
			canonical, ok := foundryDateTime(text)
			if !ok {
				return nil, refused
			}
			parsed = canonical
		default:
			return nil, refused
		}
	case bool:
		if ty != FoundryPropBoolean {
			return nil, refused
		}
		parsed = v
	case json.Number:
		switch ty {
		case FoundryPropInteger:
			n, err := strconv.ParseInt(v.String(), 10, 64)
			if err != nil {
				return nil, refused
			}
			parsed = n
		case FoundryPropFloat:
			f, err := strconv.ParseFloat(v.String(), 64)
			if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
				return nil, refused
			}
			parsed = f
		default:
			return nil, refused
		}
	default:
		return nil, refused
	}
	return json.Marshal(parsed)
}

// foundryISODate is schema's is_iso_date: YYYY, YYYY-MM or YYYY-MM-DD with a
// real month and a real day for that month.
func foundryISODate(value string) bool {
	parts := strings.Split(value, "-")
	number := func(part string, digits int) (int, bool) {
		if len(part) != digits || strings.Trim(part, "0123456789") != "" {
			return 0, false
		}
		n, err := strconv.Atoi(part)
		return n, err == nil
	}
	year, ok := number(parts[0], 4)
	if !ok || len(parts) > 3 {
		return false
	}
	if len(parts) == 1 {
		return true
	}
	month, ok := number(parts[1], 2)
	if !ok || month < 1 || month > 12 {
		return false
	}
	if len(parts) == 2 {
		return true
	}
	day, ok := number(parts[2], 2)
	// The day after the month's last rolls into the next month.
	return ok && day >= 1 && time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC).Day() == day
}

// foundryDateTime is an RFC 3339 instant as schema keeps a datetime
// (schema::Instant, which Helix stores as its DateTime): in UTC, truncated to
// the millisecond, written with Z and no fraction when that millisecond is 0,
// else three digits (Instant's Display, chrono's AutoSi of a millisecond);
// false when it isn't one, or its UTC year doesn't have four digits. It is
// the one canonical form: decision values are written in it, and
// decodeFoundryKey requires a key's datetime to be in it already, so an
// entity_key the engine wrote before it kept datetimes to the millisecond
// (with a finer fraction) names no entity.
func foundryDateTime(value string) (string, bool) {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return "", false
	}
	utc := t.UTC()
	if utc.Year() < 0 || utc.Year() > 9999 {
		return "", false
	}
	fraction := ""
	// Nanosecond is within the second and never negative, so dividing floors,
	// before 1970 too, as timestamp_millis does.
	if ms := utc.Nanosecond() / 1_000_000; ms != 0 {
		fraction = fmt.Sprintf(".%03d", ms)
	}
	return utc.Format("2006-01-02T15:04:05") + fraction + "Z", true
}

// FoundryNormName is the name the engine matches entities by and keys a
// named type's entities with (text::norm_name): NFKC, lowercased (İ as I,
// final sigma as sigma), NFC, then every run of separators one space,
// trimmed. Letters, digits, combining marks and + # & @ $ are kept, and a
// '.' that starts a word (".NET") or joins a run of two or more to a letter
// or digit ("Node.js"). Folding a name twice gives what folding it once did.
func FoundryNormName(name string) string {
	folded := []rune(norm.NFC.String(strings.Map(func(r rune) rune {
		if r == '\u0130' {
			r = 'I'
		}
		if r = unicode.ToLower(r); r == 'ς' {
			r = 'σ'
		}
		return r
	}, norm.NFKC.String(name))))
	alphanumeric := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Other_Alphabetic, r)
	}
	var out []rune
	for i, c := range folded {
		joinsDot := func() bool {
			wordStart := len(out) == 0 || out[len(out)-1] == ' '
			run := 0
			for j := len(out) - 1; j >= 0 && alphanumeric(out[j]); j-- {
				run++
			}
			return i+1 < len(folded) && alphanumeric(folded[i+1]) && (wordStart || run >= 2)
		}
		switch {
		case alphanumeric(c) || unicode.Is(unicode.M, c) || strings.ContainsRune("+#&@$", c) || c == '.' && joinsDot():
			out = append(out, c)
		case len(out) > 0 && out[len(out)-1] != ' ':
			out = append(out, ' ')
		}
	}
	return strings.TrimSuffix(string(out), " ")
}

// FoundrySettle is one item of a batch settle (store.SettleFoundryReviews):
// a decision read from a review, and, for a resolve, how the load the review
// was read from holds its name. Name is set exactly when D is a resolve
// (Validate). Held is the value the review held back, if it held one: D is
// then a value of its property or a rejection of it.
type FoundrySettle struct {
	D    *FoundryReviewDecision
	Name FoundryNameLink
	Held *FoundryHeldValue
}

// FoundryNameLink is how the reviewed load holds a resolve's name: exactly
// one of FoundryNameAsking and FoundryNameLinked, so a name can't be both.
type FoundryNameLink interface{ foundryNameLink() }

// FoundryNameAsking: the load links the name to no one yet, and its reviews
// ask about it. Documents are the other documents whose reviews ask about it,
// which an alias reaches when they are sent again (contract 4.22.0); "not in
// data" names none.
type FoundryNameAsking struct{ Documents []string }

// FoundryNameLinked: the load links the name already (adjudicated,
// legal_form, part_name, own_name), so the decision is the next load's while
// that load is current: the engine would say bound.
type FoundryNameLinked struct{}

func (FoundryNameAsking) foundryNameLink() {}
func (FoundryNameLinked) foundryNameLink() {}

// Validate checks the decision, and that a resolve, and only a resolve, says
// how its load holds its name. A withdraw is no person's decision to settle.
func (s FoundrySettle) Validate() error {
	if s.D == nil {
		return fmt.Errorf("a settle needs its decision")
	}
	if err := s.D.Validate(); err != nil {
		return err
	}
	if s.D.Kind == FoundryReviewWithdraw {
		return fmt.Errorf("a withdraw is not settled")
	}
	if (s.Name != nil) != (s.D.Kind == FoundryReviewResolve) {
		return fmt.Errorf("decision %s: a resolve, and only a resolve, says how its load holds the name", s.D.ID)
	}
	if h := s.Held; h != nil {
		switch d := s.D; {
		case d.Kind == FoundryReviewProp && d.Type == h.Type && *d.EntityKey == h.EntityKey && *d.Prop == h.Prop:
		case d.Kind == FoundryReviewReject && *d.DocID == h.DocID && *d.ClaimKey == h.ClaimKey && *d.ClaimSpan == h.Span && *d.StatementHash == h.Hash():
		default:
			return fmt.Errorf("decision %s is not of the value its review held back", s.D.ID)
		}
	}
	return nil
}

// FoundrySettleReason is why one item of a batch settle was refused: a
// closed set, named as the API's FoundryReviewSettleRefusalReason.
type FoundrySettleReason int

const (
	// FoundrySettleStale: the load or the review reads differently now (the
	// current load changed, or its version no longer takes the decision).
	FoundrySettleStale FoundrySettleReason = iota + 1
	// FoundrySettleDecided: another person decided the card (expect open).
	FoundrySettleDecided
	// FoundrySettleFull: the ontology holds the most value decisions a load
	// can be sent.
	FoundrySettleFull
	// FoundrySettleInvalid: this choice can't settle this review.
	FoundrySettleInvalid
	// FoundrySettleNotFound: the load holds no such review.
	FoundrySettleNotFound
)

// FoundrySettleRefusal is one refused item: why (Reason), the error a single
// settle answers with (Err), and for FoundrySettleDecided the decision that
// decided it.
type FoundrySettleRefusal struct {
	Reason  FoundrySettleReason
	Err     error
	Decided *FoundryReviewDecision
}
