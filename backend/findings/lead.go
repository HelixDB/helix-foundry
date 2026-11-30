package findings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// SubjectRead is one read of a lead's proof: a criterion's query with start.ids
// set to the subject, the rest verbatim from the confirmed revision.
type SubjectRead struct {
	ID        EvidenceID
	Role      Role
	Criterion string
	Branch    int
	Alt       int
	Read      json.RawMessage
}

// SubjectReads are the reads that decide whether subject is a lead, one per criterion
// query (at most 16), match first.
func (c Criteria) SubjectReads(subjectID string) ([]SubjectRead, error) {
	return c.SubjectReadsFor(subjectID, 0)
}

// SubjectReadsFor are the reads of the match and of the first alts alternatives (0: all of them): the alternatives
// are tried in order, so a later one is read only when the earlier ones do not hold.
func (c Criteria) SubjectReadsFor(subjectID string, alts int) ([]SubjectRead, error) {
	var out []SubjectRead
	for _, rc := range c.all() {
		if alts > 0 && rc.Alt >= alts {
			continue
		}
		for i, q := range rc.Any {
			q, err := WithIDs(q, []string{subjectID})
			if err != nil {
				return nil, fmt.Errorf("criterion %q: %w", rc.Name, err)
			}
			read, err := json.Marshal(map[string]json.RawMessage{"query": q})
			if err != nil {
				return nil, err
			}
			out = append(out, SubjectRead{ID: evidenceIDOf(rc.Name, i), Role: rc.Role, Criterion: rc.Name, Branch: i, Alt: rc.Alt, Read: read})
		}
	}
	return out, nil
}

func evidenceIDOf(criterion string, branch int) EvidenceID {
	return EvidenceID(fmt.Sprintf("%s.%d", criterion, branch))
}

// criterionOf is the criterion an evidence id of a lead names.
func criterionOf(id EvidenceID) string {
	s := string(id)
	if i := strings.LastIndexByte(s, '.'); i >= 0 {
		return s[:i]
	}
	return s
}

// CiteID is the evidence id of a lead's cite.
const CiteID EvidenceID = "cite"

// MaxMatchCites is how many properties a lead's match cites.
const MaxMatchCites = 4

// MaxLeadCites is how many cites a lead holds: the success date's and the match's properties.
const MaxLeadCites = 1 + MaxMatchCites

// CiteRead is the read that cites the words behind a lead's success date: the stored evidence of the date property of
// the subject itself, in the success branch whose date is the latest. Criteria and the success reads' answers make
// it, so a lead can cite no other read; a success dated by another entity (a round row) has no cite.
func (c Criteria) CiteRead(b Lead, evidence []Evidence) (json.RawMessage, bool) {
	if b.Success == nil || int(b.Alt) >= len(c.Alts) || c.Alts[b.Alt].Success == nil {
		return nil, false
	}
	success := c.Alts[b.Alt].Success
	pointer := fmt.Sprintf("/result/rows/0/cells/%d", success.Date)
	branch, latest := -1, Period{}
	for _, ev := range evidence {
		if ev.ID == CiteID || criterionOf(ev.ID) != success.Name {
			continue
		}
		p, ok := ev.Resolved[pointer].(Period)
		i, err := strconv.Atoi(strings.TrimPrefix(string(ev.ID), success.Name+"."))
		if !ok || err != nil || i < 0 || i >= len(success.Any) {
			continue
		}
		if branch < 0 || p.End > latest.End {
			branch, latest = i, p
		}
	}
	if branch < 0 {
		return nil, false
	}
	q, err := parseQuery(success.Any[branch])
	if err != nil || q.Return.Rows == nil || int(success.Date) >= len(q.Return.Rows.Columns) || q.Start.Type != c.Subject {
		return nil, false
	}
	col := q.Return.Rows.Columns[success.Date]
	if col.At != 0 || col.Prop == nil {
		return nil, false
	}
	read, err := json.Marshal(map[string]any{"evidence": map[string]any{
		"entity": map[string]string{"type": q.Start.Type, "id": b.Subject.ID}, "prop": *col.Prop,
	}})
	return read, err == nil
}

// MatchCite is the read that cites the words behind a property a match criterion filters the subject on.
type MatchCite struct {
	ID   EvidenceID
	Read json.RawMessage
}

// Stated says which props of each type an extraction of the version may state, so the words behind a prop that no
// extraction states are never asked for: what a table fills cannot be quoted, and its cite would be dropped as
// unquoted. A type with no entry has none; the prop "*" stands for every prop of a type. A nil Stated knows nothing,
// and every prop is cited.
type Stated map[string]map[string]bool

func (s Stated) may(ty, prop string) bool {
	if s == nil {
		return true
	}
	return s[ty]["*"] || s[ty][prop]
}

// MatchCiteReads are the cites of the properties the lead's match rests on, made from the criteria and the
// answering branch of each match criterion (the proof's evidence of it): one evidence read per property its
// start filters, in criterion order. whole says every match criterion is a filter on the subject's own
// properties and every one is cited, so that the match can rest on documents only; a criterion that reaches
// through a step, or has no filter, says nothing of where its facts come from.
func (c Criteria) MatchCiteReads(subject EntityRef, evidence []Evidence, stated Stated) (cites []MatchCite, whole bool) {
	whole = true
	for _, m := range c.Match {
		branch := -1
		for _, ev := range evidence {
			if i, err := strconv.Atoi(strings.TrimPrefix(string(ev.ID), m.Name+".")); err == nil && criterionOf(ev.ID) == m.Name && i >= 0 && i < len(m.Any) {
				branch = i
				break
			}
		}
		if branch < 0 {
			whole = false
			continue
		}
		q, err := parseQuery(m.Any[branch])
		if err != nil || q.Start.Type != c.Subject || len(q.Start.Where) == 0 {
			whole = false
			continue
		}
		for _, st := range q.Steps {
			if len(st.Where) > 0 {
				whole = false
			}
		}
		seen := map[string]bool{}
		for _, cond := range q.Start.Where {
			if seen[cond.Prop] {
				continue
			}
			seen[cond.Prop] = true
			if !stated.may(c.Subject, cond.Prop) {
				whole = false // a prop no document states: the match does not rest on documents alone
				continue
			}
			read, err := json.Marshal(map[string]any{"evidence": map[string]any{
				"entity": map[string]string{"type": subject.Type, "id": subject.ID}, "prop": cond.Prop,
			}})
			if err != nil || len(cites) == MaxMatchCites {
				whole = false
				continue
			}
			cites = append(cites, MatchCite{ID: EvidenceID("cite:" + m.Name + ":" + cond.Prop), Read: read})
		}
	}
	return cites, whole && len(cites) > 0
}

// citeEvidence is the cite's answer as evidence when it holds a document's words, and whether it holds
// nothing else (the property is stated by documents only).
func citeEvidence(id EvidenceID, read json.RawMessage, stamp Stamp, a Answered) (Evidence, bool, bool) {
	var res struct {
		Items []struct {
			Kind string `json:"kind"`
		} `json:"items"`
	}
	if json.Unmarshal(a.Answer, &res) != nil {
		return Evidence{}, false, false
	}
	quotes := 0
	for _, it := range res.Items {
		if it.Kind == "quote" {
			quotes++
		}
	}
	ev, err := NewEvidence(id, read, AtLive{stamp}, a.Answer)
	if err != nil || quotes == 0 || a.Unfilled {
		return Evidence{}, false, false
	}
	return ev, true, quotes == len(res.Items)
}

// LeadFacts are what code can't see in the answers and the caller knows.
type LeadFacts struct {
	// DocsOnly: the match or the success cites documents only (confidence ×0.7). Derive sets it when the cites
	// say so and never clears what the caller set; the gate derives it again from the proof.
	DocsOnly bool
	// AttributeSuccess: the success is an Attio attribute's change, which proves only that
	// Attio's record changed (confidence ×0.5).
	AttributeSuccess bool
	// Imprecise: the success or anchor date is a month or a year (confidence ×0.7).
	Imprecise bool
}

// LeadInput is what Derive works from.
type LeadInput struct {
	Goal     GoalID
	Rev      uint32
	Subject  EntityRef
	Stamp    Stamp
	Outcomes map[EvidenceID]Outcome
	Names    Names
	Fills    map[string][]string
	Facts    LeadFacts
	// Stated is which props the version's extractions may state; nil cites every prop of the match.
	Stated Stated
	// Alts is how many alternatives the outcomes hold the reads of, and Derive considers (0: all of them).
	Alts int
}

// AltResult is how one alternative fared.
type AltResult struct {
	Name string
	// Anchor says the anchor's rows exist, Absent that every absence holds, HasSuccess that
	// the alternative has a success and Success that it has rows, After that its date is
	// after the anchor's, Hold that the whole alternative holds.
	Anchor, Absent, HasSuccess, Success, After, Hold bool
}

// Derivation is what the criteria say of one subject.
type Derivation struct {
	// Candidate is the lead, if the subject matches and an alternative holds.
	Candidate *Candidate
	// Match says every match criterion holds.
	Match bool
	Alts  []AltResult
	// Undecided names the reads that failed or were not made: no verdict.
	Undecided []EvidenceID
	// Cite is the read that cites the candidate's success date (CiteRead), which the caller makes and gives back
	// as the outcome of CiteID; nil when the lead has none.
	Cite json.RawMessage
	// MatchCites are the reads that cite the properties its match rests on (MatchCiteReads), given back as the
	// outcomes of their ids.
	MatchCites []MatchCite
}

// Derive derives a lead's claims from the confirmed criteria and the per-subject reads'
// outcomes, never from a model. Every Match criterion must hold; the alternatives are tried in
// order and the first that holds (its anchor, its absences, its success after the anchor
// as periods) is kept. A criterion's date is the latest across every `Any` branch's first
// row, not the first branch that hits.
func (c Criteria) Derive(in LeadInput) (Derivation, error) {
	reads, err := c.SubjectReadsFor(in.Subject.ID, in.Alts)
	if err != nil {
		return Derivation{}, err
	}
	var d Derivation
	roles := map[string]roleCriterion{}
	for _, rc := range c.all() {
		roles[rc.Name] = rc
	}
	rows := map[EvidenceID][]json.RawMessage{}
	for _, r := range reads {
		o, ok := in.Outcomes[r.ID]
		a, answered := o.(Answered)
		if !ok || !answered {
			d.Undecided = append(d.Undecided, r.ID)
			continue
		}
		cells, _, err := a.Rows()
		if err != nil {
			return Derivation{}, fmt.Errorf("read %s: %w", r.ID, err)
		}
		// A row with no date is not an anchor, a success or an absence's row: a record that holds no date says nothing
		// about when (a company in the CRM with no creation date).
		if len(cells) > 0 {
			if rc := roles[r.Criterion]; rc.Date != nil && int(*rc.Date) < len(cells[0]) && isNullCell(cells[0][*rc.Date]) {
				continue
			}
			rows[r.ID] = cells[0]
		}
	}
	if len(d.Undecided) > 0 {
		return d, nil
	}
	byCrit := map[string][]SubjectRead{}
	for _, r := range reads {
		byCrit[r.Criterion] = append(byCrit[r.Criterion], r)
	}
	first := func(crit string) (SubjectRead, bool) {
		for _, r := range byCrit[crit] {
			if len(rows[r.ID]) > 0 {
				return r, true
			}
		}
		return SubjectRead{}, false
	}
	dateCell := func(rc roleCriterion, r SubjectRead) string { return fmt.Sprintf("/result/rows/0/cells/%d", *rc.Date) }

	// evidence: each read, resolving what claims and text name.
	pointers := map[EvidenceID][]string{}
	for _, r := range reads {
		rc := roles[r.Criterion]
		switch {
		case rc.Role == RoleAbsent:
			pointers[r.ID] = append(pointers[r.ID], "/result/total")
		case rc.Date != nil && len(rows[r.ID]) > 0:
			pointers[r.ID] = append(pointers[r.ID], dateCell(rc, r))
		}
		if c.Rank != nil && c.Rank.Criterion == rc.Name && len(rows[r.ID]) > 0 {
			pointers[r.ID] = append(pointers[r.ID], fmt.Sprintf("/result/rows/0/cells/%d", c.Rank.Col))
		}
	}
	evidence := make(map[EvidenceID]Evidence, len(reads))
	for _, r := range reads {
		a := in.Outcomes[r.ID].(Answered)
		ev, err := NewEvidence(r.ID, r.Read, AtLive{in.Stamp}, a.Answer, pointers[r.ID]...)
		if err != nil {
			return Derivation{}, err
		}
		ev.Unfilled = a.Unfilled
		evidence[r.ID] = ev
	}
	var all []Evidence
	for _, r := range reads {
		all = append(all, evidence[r.ID])
	}

	// match
	var claims []Named[Claim]
	var matchIDs []ClaimID
	matchWords := make([]string, 0, len(c.Match))
	d.Match = true
	var matchRead SubjectRead
	for i, m := range c.Match {
		r, ok := first(m.Name)
		if !ok {
			d.Match = false
			break
		}
		if i == 0 {
			matchRead = r
		}
		id := ClaimID("match." + m.Name)
		claims = append(claims, Named[Claim]{id, NonEmpty{E: r.ID}})
		matchIDs = append(matchIDs, id)
	}
	if !d.Match {
		return d, nil
	}
	for _, line := range c.Words(in.Names) {
		if line.Role == RoleMatch {
			matchWords = append(matchWords, plainText(line.Segments))
		}
	}

	identity := in.Subject.ID
	if id, ok := c.identityFromRow(matchRead, rows[matchRead.ID]); ok {
		identity = id
	}

	// alternatives, in order
	for ai, alt := range c.Alts {
		if in.Alts > 0 && ai >= in.Alts {
			break
		}
		res := AltResult{Name: alt.Name}
		anchorCrit := alt.Anchor.criterion()
		anchorRC := roles[anchorCrit.Name]
		var anchorRefs []Ref
		for _, r := range byCrit[anchorCrit.Name] {
			if len(rows[r.ID]) > 0 {
				anchorRefs = append(anchorRefs, Ref{r.ID, dateCell(anchorRC, r)})
			}
		}
		altClaims := []Named[Claim]{}
		var gap []ClaimID
		res.Anchor = len(anchorRefs) > 0
		anchorID := ClaimID("anchor." + alt.Name)
		if res.Anchor {
			altClaims = append(altClaims, Named[Claim]{anchorID, NonEmpty{E: anchorRefs[0].E}})
			gap = append(gap, anchorID)
		}
		res.Absent = true
		for _, ab := range alt.Absent {
			for _, r := range byCrit[ab.Name] {
				id := ClaimID(fmt.Sprintf("absent.%s.%d", ab.Name, r.Branch))
				altClaims = append(altClaims, Named[Claim]{id, Compare{
					L: Ref{r.ID, "/result/total"}, Op: Eq, R: Const{Name: "criteria:absent", V: NumInt(0)},
				}})
				gap = append(gap, id)
				if len(rows[r.ID]) > 0 {
					res.Absent = false
				}
			}
		}
		var successID *ClaimID
		var successRefs []Ref
		if alt.Success != nil {
			res.HasSuccess = true
			sc := roles[alt.Success.Name]
			for _, r := range byCrit[alt.Success.Name] {
				if len(rows[r.ID]) > 0 {
					successRefs = append(successRefs, Ref{r.ID, dateCell(sc, r)})
				}
			}
			res.Success = len(successRefs) > 0
			if res.Success && res.Anchor {
				id := ClaimID("success." + alt.Name)
				successID = &id
				altClaims = append(altClaims, Named[Claim]{id, Compare{L: Latest{successRefs}, Op: Gt, R: Latest{anchorRefs}}})
			}
		}
		holds := res.Anchor && res.Absent && (!res.HasSuccess || successID != nil)
		if holds {
			for _, cl := range altClaims {
				r, err := Eval(cl.V, all)
				if err != nil || !r.Holds {
					holds = false
					if cl.ID == ClaimID("success."+alt.Name) {
						res.After = false
					}
					break
				}
				if cl.ID == ClaimID("success."+alt.Name) {
					res.After = true
				}
			}
		}
		res.Hold = holds
		d.Alts = append(d.Alts, res)
		if !holds || d.Candidate != nil {
			continue
		}

		// the lead
		all := append(append([]Named[Claim]{}, claims...), altClaims...)
		used := map[EvidenceID]bool{}
		for _, cl := range all {
			for _, r := range ClaimRefs(cl.V) {
				used[r] = true
			}
		}
		var ev []Evidence
		var context []json.RawMessage
		for _, r := range reads {
			context = append(context, r.Read)
			if used[r.ID] {
				ev = append(ev, evidence[r.ID])
			}
		}
		anchorPeriod, err := Resolve(Latest{anchorRefs}, ev)
		if err != nil {
			return Derivation{}, err
		}
		var successPeriod Value
		datePeriod := anchorPeriod
		if successID != nil {
			if successPeriod, err = Resolve(Latest{successRefs}, ev); err != nil {
				return Derivation{}, err
			}
			datePeriod = successPeriod
		}
		facts := in.Facts
		facts.Imprecise = !anchorPeriod.(Period).Precise() || (successPeriod != nil && !successPeriod.(Period).Precise())

		how := "known since"
		if _, ok := alt.Anchor.(Decided); ok {
			how = "passed on"
		}
		anchorType := c.dateType(anchorRC, c.queryOf(byCrit[anchorCrit.Name][0]))
		slots := map[string]Slot{
			"subject":     {Unit: UnitEntity{Type: in.Subject.Type, ID: in.Subject.ID}},
			"fits":        {Unit: UnitLabel{}, V: Label{strings.Join(matchWords, "; ")}},
			"how":         {Unit: UnitLabel{}, V: Label{how}},
			"anchor":      {Operand: Latest{anchorRefs}, Unit: UnitDate{}, V: anchorPeriod},
			"anchor_type": {Unit: UnitName{Kind: NameType, Name: anchorType}},
			"gap":         {Unit: UnitLabel{}, V: Label{absenceWords(c, alt, in)}},
		}
		tid := TemplateID("lead.not_pursued")
		if successID != nil {
			tid = "lead.v1"
			slots["success"] = Slot{Operand: Latest{successRefs}, Unit: UnitDate{}, V: successPeriod}
			slots["success_type"] = Slot{Unit: UnitName{Kind: NameType, Name: c.dateType(roles[alt.Success.Name], c.queryOf(byCrit[alt.Success.Name][0]))}}
		}
		lead := Lead{Goal: in.Goal, Subject: in.Subject, Identity: identity, CriteriaRev: in.Rev, Alt: uint8(ai), Match: matchIDs, Gap: gap, Success: successID}
		targetsOf := targets(ev, in.Subject)
		var matchOnly, successOnly bool
		d.MatchCites, matchOnly = c.MatchCiteReads(in.Subject, ev, in.Stated)
		matchOnly = matchOnly && len(d.MatchCites) > 0
		// a cite that was read and not answered (failed, or unfilled) leaves it unknown whether documents alone state
		// the match or the success: no lead until it is read, never one scored as if tables did
		var unread []EvidenceID
		for _, mc := range d.MatchCites {
			o, asked := in.Outcomes[mc.ID]
			a, answered := o.(Answered)
			if asked && (!answered || a.Unfilled) {
				unread = append(unread, mc.ID)
			}
			if !answered {
				matchOnly = false
				continue
			}
			cite, quoted, only := citeEvidence(mc.ID, mc.Read, in.Stamp, a)
			if quoted {
				ev, context = append(ev, cite), append(context, mc.Read)
			}
			matchOnly = matchOnly && quoted && only
		}
		if read, ok := c.CiteRead(lead, ev); ok {
			d.Cite = read
			o, asked := in.Outcomes[CiteID]
			a, answered := o.(Answered)
			if asked && (!answered || a.Unfilled) {
				unread = append(unread, CiteID)
			}
			if answered {
				if cite, quoted, only := citeEvidence(CiteID, read, in.Stamp, a); quoted {
					ev, context, successOnly = append(ev, cite), append(context, read), only
				}
			}
		}
		if len(unread) > 0 {
			d.Undecided = append(d.Undecided, unread...)
			return d, nil
		}
		facts.DocsOnly = facts.DocsOnly || matchOnly || successOnly
		cand := Candidate{
			Origin: FromCriteria{GoalID: in.Goal, Rev: in.Rev}, Family: model.FamilyHunt, Tab: model.TabLeads,
			Body: lead, Goal: in.Goal, Context: context, Challenge: model.ChallengeNone,
			Proof: Proof{Evidence: ev, Claims: all, Text: Rendered{Template: tid, Slots: slots}},
			Facts: &facts,
		}
		cand.Magnitude = c.leadMagnitude(in, evidence, byCrit, rows, datePeriod.(Period))
		cand.Targets = targetsOf
		d.Candidate = &cand
	}
	return d, nil
}

// identityFromRow is the identity a match read's row carries in the criteria's identity column.
func (c Criteria) identityFromRow(r SubjectRead, row []json.RawMessage) (string, bool) {
	if c.Identity == nil {
		return "", false
	}
	q, _ := parseQuery(c.queryOf(r))
	col := identityColumn(q, *c.Identity)
	if col < 0 || col >= len(row) {
		return "", false
	}
	var s string
	if json.Unmarshal(row[col], &s) != nil || strings.TrimSpace(s) == "" {
		return "", false
	}
	return NormalizeIdentity(s), true
}

// IdentityReads are the reads of the first Match criterion, whose first branch with a row names the subject's
// identity (Derive's rule), so a lead can be told from a dismissed one before the rest of its reads are made.
func (c Criteria) IdentityReads(subjectID string) ([]SubjectRead, error) {
	reads, err := c.SubjectReads(subjectID)
	if err != nil || c.Identity == nil || len(c.Match) == 0 {
		return nil, err
	}
	return slices.DeleteFunc(reads, func(r SubjectRead) bool { return r.Criterion != c.Match[0].Name }), nil
}

// IdentityOf is the identity the answers of IdentityReads name, false when no branch is answered with a row (the
// reads may be unanswered, or the subject may not match: the rest of the proof decides).
func (c Criteria) IdentityOf(reads []SubjectRead, outcomes map[EvidenceID]Outcome) (string, bool) {
	for _, r := range reads {
		a, ok := outcomes[r.ID].(Answered)
		if !ok {
			return "", false
		}
		rows, _, err := a.Rows()
		if err != nil || len(rows) == 0 {
			continue
		}
		return c.identityFromRow(r, rows[0])
	}
	return "", false
}

// queryOf is the (first) query of a read's criterion branch.
func (c Criteria) queryOf(r SubjectRead) json.RawMessage {
	for _, rc := range c.all() {
		if rc.Name == r.Criterion {
			return rc.Any[r.Branch]
		}
	}
	return nil
}

// dateType is the type at a criterion's date column.
func (c Criteria) dateType(rc roleCriterion, query json.RawMessage) string {
	q, err := parseQuery(query)
	if err != nil || rc.Date == nil || q.Return.Rows == nil || int(*rc.Date) >= len(q.Return.Rows.Columns) {
		return c.Subject
	}
	t, _ := q.typeAt(q.Return.Rows.Columns[*rc.Date].At)
	return t
}

// absenceWords says what was not found and where it was looked for: ", no Meeting recorded
// in Google Calendar or Attio".
func absenceWords(c Criteria, alt Alternative, in LeadInput) string {
	var parts []string
	for _, ab := range alt.Absent {
		q, err := parseQuery(ab.Any[0])
		if err != nil {
			continue
		}
		ty := q.Start.Type
		if n := len(q.Steps); n > 0 {
			ty = q.Steps[n-1].To
		}
		var srcs []string
		for _, id := range in.Fills[ty] {
			srcs = append(srcs, in.Names.Source(id))
		}
		w := "no " + in.Names.Name(NameType, "", ty) + " recorded"
		if len(srcs) > 0 {
			w += " in " + strings.Join(srcs, " or ")
		}
		parts = append(parts, w)
	}
	if len(parts) == 0 {
		return ""
	}
	return ", " + strings.Join(parts, ", ")
}

// leadMagnitude is the lead's rank value 1−exp(−v/Scale) from its own reads, else the
// recency of the success (or anchor) date, exp(−days/365).
func (c Criteria) leadMagnitude(in LeadInput, evidence map[EvidenceID]Evidence, byCrit map[string][]SubjectRead, rows map[EvidenceID][]json.RawMessage, p Period) float64 {
	if c.Rank != nil {
		for _, r := range byCrit[c.Rank.Criterion] {
			cells := rows[r.ID]
			if int(c.Rank.Col) < len(cells) {
				var v float64
				if json.Unmarshal(cells[c.Rank.Col], &v) == nil && v >= 0 {
					return clamp01(1 - math.Exp(-v/c.Rank.Scale.InexactFloat64()))
				}
			}
		}
	}
	days := float64(in.Stamp.AskedOn.Sub(p.End))
	return clamp01(math.Exp(-math.Max(days, 0) / 365))
}

func clamp01(x float64) float64 { return math.Max(0, math.Min(1, x)) }

// targets are the entities other than the subject that the used evidence's first rows name.
func targets(ev []Evidence, subject EntityRef) []Target {
	var out []Target
	seen := map[EntityRef]bool{subject: true}
	for _, e := range ev {
		var a struct {
			Result struct {
				Rows []struct {
					Cells []json.RawMessage `json:"cells"`
				} `json:"rows"`
			} `json:"result"`
		}
		if json.Unmarshal(e.Answer, &a) != nil || len(a.Result.Rows) == 0 {
			continue
		}
		for _, cell := range a.Result.Rows[0].Cells {
			cell = bytes.TrimSpace(cell)
			var ref EntityRef
			if len(cell) == 0 || cell[0] != '{' || json.Unmarshal(cell, &ref) != nil || ref.Type == "" || ref.ID == "" || seen[ref] {
				continue
			}
			seen[ref] = true
			out = append(out, Target{Type: ref.Type, ID: ref.ID, Key: ByEntityKey})
		}
	}
	if len(out) > MaxTargets {
		out = out[:MaxTargets]
	}
	return out
}

// MaxTargets is the most targets a finding names.
const MaxTargets = 10

// isNullCell says a row's cell holds no value.
func isNullCell(c json.RawMessage) bool {
	t := strings.TrimSpace(string(c))
	return t == "" || t == "null" || t == `""`
}
