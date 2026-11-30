package findings

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Bounds of a hunt's criteria pass (§6 H1).
const (
	// SeedPage is the rows of an anchor page; ScreenPage the subjects of a screen (MAX_GROUPS).
	SeedPage   = 200
	ScreenPage = 100
	// MaxAnchorRowsPerPass bounds a pass; the cursor rotates until every anchor row was reached.
	MaxAnchorRowsPerPass = 5000
	// MaxSurvivorProofs is how many survivors a pass proves; NewLeadsPerRun how many new leads publish.
	MaxSurvivorProofs = 25
	NewLeadsPerRun    = 20
	MaxOpenLeads      = 100
	// MaxMissIDs is how many subjects a miss-pattern read names (MAX_IDS).
	MaxMissIDs = 1000
)

// HuntMark is what the last hunter run saw: the hunter (H2) is skipped at $0 while the mark has not moved.
type HuntMark struct {
	Load        LoadState
	CriteriaRev uint32
	DismissSeq  uint64
}

// Unchanged says nothing the hunter reads has changed since last: the load state, the confirmed
// criteria and the dismissals are the same.
//
//	HuntMark{Load: s, CriteriaRev: 2, DismissSeq: 5}.Unchanged(HuntMark{Load: s, CriteriaRev: 2, DismissSeq: 5}) // true
func (m HuntMark) Unchanged(last HuntMark) bool { return m == last }

// HuntOutcome is how a hunt's run ended, for coverage. Closed: HuntRan, HuntUnchanged, HuntNoAI,
// HuntBudget, HuntPaused. NoAI and Budget still ran the criteria pass.
type HuntOutcome interface{ huntOutcome() }

type (
	// HuntRan: the pass and the hunter ran; Counts are the leads' verdicts.
	HuntRan struct{ Verified, Rejected, Published uint32 }
	// HuntUnchanged: the hunter was skipped, its mark unchanged.
	HuntUnchanged struct{}
	// HuntNoAI: no usable AI provider; Reason says why (not configured, excluded server, Pro required).
	HuntNoAI struct{ Reason string }
	// HuntBudget: the month's cap has no room for the hunter.
	HuntBudget struct{}
	// HuntPaused: the pass was not run: Skip says why (busy, throttled, ...).
	HuntPaused struct{ Skip model.FindingSkip }
)

func (HuntRan) huntOutcome()       {}
func (HuntUnchanged) huntOutcome() {}
func (HuntNoAI) huntOutcome()      {}
func (HuntBudget) huntOutcome()    {}
func (HuntPaused) huntOutcome()    {}

// HuntCoverage is what a hunt's run reports.
type HuntCoverage struct {
	Goal    GoalID
	Outcome HuntOutcome
	// Reached of Of anchor rows were seeded; the pass is complete when they are equal.
	Reached, Of uint32
	// SuccessCoverage is the share of subjects passing Match and an anchor that have any success row.
	SuccessCoverage float64
	Rejected        map[Reason]uint32
	Variants        uint32
}

// HuntShares are the two numbers a complete pass puts into history: the miss share (leads over the
// subjects passing Match and an anchor) and the success coverage.
func HuntShares(leads, anchored, withSuccess uint32) (missShare, successCoverage float64, ok bool) {
	if anchored == 0 {
		return 0, 0, false
	}
	return float64(leads) / float64(anchored), float64(withSuccess) / float64(anchored), true
}

// ---- seeding ----

// SeedCursor is where the keyset pagination of one anchor query stands: the date of the last row
// read, the ids seen at that date, and the offset within that date when a page lay entirely on it
// (a bulk date). Typed `offset` stops at 10,000, so pages key on the date instead.
type SeedCursor struct {
	Date   *Day     `json:"date,omitempty"`
	Seen   []string `json:"seen,omitempty"`
	Offset int      `json:"offset,omitempty"`
	Done   bool     `json:"done,omitempty"`
}

// dateColumn is where a criterion's date lives: its position and prop.
func dateColumn(q tQuery, date uint8) (at uint, prop string, err error) {
	if q.Return.Rows == nil || int(date) >= len(q.Return.Rows.Columns) {
		return 0, "", errors.New("no such date column")
	}
	col := q.Return.Rows.Columns[date]
	if col.Prop == nil {
		return 0, "", errors.New("the date column is not a property")
	}
	return col.At, *col.Prop, nil
}

// SeedRead is the page of an anchor branch's rows after cur: the query as confirmed, `limit` 200 and
// `where date <= last` on its date column (the offset within a bulk date). Dedup to subjects is
// ApplySeedPage's.
func (c Criteria) SeedRead(alt, branch int, cur SeedCursor) (json.RawMessage, error) {
	if alt < 0 || alt >= len(c.Alts) {
		return nil, fmt.Errorf("no alternative %d", alt)
	}
	a := c.Alts[alt].Anchor
	cr := a.criterion()
	if branch < 0 || branch >= len(cr.Any) {
		return nil, fmt.Errorf("no query %d", branch)
	}
	q, err := parseQuery(cr.Any[branch])
	if err != nil {
		return nil, err
	}
	at, prop, err := dateColumn(q, a.date())
	if err != nil {
		return nil, err
	}
	raw := cr.Any[branch]
	if cur.Date != nil {
		step := int(at) - 1
		raw, err = editWhere(raw, CondAt{Step: step}, func(w []map[string]json.RawMessage) ([]map[string]json.RawMessage, error) {
			return append(w, map[string]json.RawMessage{
				"prop": mustJSON(prop), "op": mustJSON("<="), "value": mustJSON(cur.Date.String()),
			}), nil
		})
		if err != nil {
			return nil, err
		}
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	var ret map[string]map[string]json.RawMessage
	if err := json.Unmarshal(m["return"], &ret); err != nil {
		return nil, err
	}
	ret["rows"]["limit"] = mustJSON(SeedPage)
	ret["rows"]["offset"] = mustJSON(cur.Offset)
	if m["return"], err = json.Marshal(ret); err != nil {
		return nil, err
	}
	enc, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]json.RawMessage{"query": enc})
}

func mustJSON(v any) json.RawMessage {
	out, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("findings: %v", err)) // plain values always encode
	}
	return out
}

// ApplySeedPage reads a seed page's answer: the subjects it names (those not already in seen are new), the
// anchor dates, and the cursor for the next page. A page of fewer than 200 rows, or whose dates run
// out, ends the branch. A page that lies wholly on the cursor's date is a bulk date: the next
// page pages by offset within it.
func ApplySeedPage(cur SeedCursor, a Answered, date uint8) (next SeedCursor, subjects []string, err error) {
	rows, _, err := a.Rows()
	if err != nil {
		return cur, nil, err
	}
	seen := map[string]bool{}
	for _, id := range cur.Seen {
		seen[id] = true
	}
	var lastDate *Day
	sameDate := true
	atLast := map[string]bool{}
	for _, row := range rows {
		var ref EntityRef
		if len(row) == 0 || json.Unmarshal(row[0], &ref) != nil || ref.ID == "" {
			return cur, nil, errors.New("a seed row without a subject")
		}
		var ds string
		if int(date) >= len(row) || json.Unmarshal(row[date], &ds) != nil || ds == "" {
			// dates run out: absent dates come last, and an undated row is no anchor
			next = SeedCursor{Done: true}
			return next, subjects, nil
		}
		p, err := ParsePeriod(ds)
		if err != nil {
			return cur, nil, err
		}
		if !seen[ref.ID] {
			seen[ref.ID] = true
			subjects = append(subjects, ref.ID)
		}
		// A month or a year (2022) sorts before its first day, as the engine orders dates: the cursor is
		// that first day, so `date <= last` reads the rest of it and no row already read again.
		d := p.Start
		if cur.Date == nil || d != *cur.Date {
			sameDate = false
		}
		if lastDate == nil || d != *lastDate {
			lastDate, atLast = &d, map[string]bool{}
		}
		atLast[ref.ID] = true
	}
	if len(rows) < SeedPage || lastDate == nil {
		return SeedCursor{Done: true}, subjects, nil
	}
	if sameDate {
		next = SeedCursor{Date: cur.Date, Seen: cur.Seen, Offset: cur.Offset + len(rows)}
		for id := range atLast {
			next.Seen = append(next.Seen, id)
		}
		next.Seen = slices.Compact(sortedStrings(next.Seen))
		return next, subjects, nil
	}
	next = SeedCursor{Date: lastDate}
	for id := range atLast {
		next.Seen = append(next.Seen, id)
	}
	next.Seen = sortedStrings(next.Seen)
	return next, subjects, nil
}

func sortedStrings(s []string) []string { sort.Strings(s); return s }

// ---- screening ----

// latestOf is a fold group's greatest day (`max`), nil when it has none.
func latestOf(dates map[string]Period) *Period {
	if p, ok := dates["max"]; ok {
		return &p
	}
	return nil
}

// ScreenRead is one read of a screen: an entity-grouped count (a fold of `count`, grouped by the subject), or an
// entity-grouped latest date (a fold of `max`), of a criterion query over a page of subjects.
type ScreenRead struct {
	ID        string
	Role      Role
	Criterion string
	Branch    int
	Alt       int
	// Dates says this read folds the latest date of the criterion's date column; Rank that it folds the greatest
	// number of the criteria's rank column; else it counts.
	Dates, Rank bool
	Read        json.RawMessage
}

// ScreenReads are the reads that screen a page of at most 100 subjects: per criterion query one
// entity-grouped count with start.ids set, and for the anchor and every success branch an
// entity-grouped `max` of its date column, so the "after" test is decided at the screen. A criteria with a Rank also
// folds the greatest of the rank column, so the survivors are proven in the order the rank scores them.
func (c Criteria) ScreenReads(ids []string) ([]ScreenRead, error) {
	if len(ids) == 0 || len(ids) > ScreenPage {
		return nil, fmt.Errorf("a screen takes 1 to %d subjects, not %d", ScreenPage, len(ids))
	}
	var out []ScreenRead
	for _, rc := range c.all() {
		for i, raw := range rc.Any {
			q, err := parseQuery(raw)
			if err != nil {
				return nil, err
			}
			base, err := WithIDs(raw, ids)
			if err != nil {
				return nil, err
			}
			make1 := func(ret any, dates, rank bool) error {
				var m map[string]json.RawMessage
				if err := json.Unmarshal(base, &m); err != nil {
					return err
				}
				m["return"] = mustJSON(ret)
				enc, err := json.Marshal(m)
				if err != nil {
					return err
				}
				read, err := json.Marshal(map[string]json.RawMessage{"query": enc})
				if err != nil {
					return err
				}
				suffix := "count"
				switch {
				case dates:
					suffix = "date"
				case rank:
					suffix = "rank"
				}
				out = append(out, ScreenRead{ID: fmt.Sprintf("%s.%d.%s", rc.Name, i, suffix), Role: rc.Role, Criterion: rc.Name, Branch: i, Alt: rc.Alt, Dates: dates, Rank: rank, Read: read})
				return nil
			}
			// the entities at the query's last position, counted for each subject: a subject with none has no group
			count := map[string]any{"fns": []string{"count"}, "at": len(q.Steps), "prop": "name", "group_by": map[string]any{"at": 0}, "limit": ScreenPage}
			if err := make1(map[string]any{"aggregate": count}, false, false); err != nil {
				return nil, err
			}
			if rc.Date != nil {
				at, prop, err := dateColumn(q, *rc.Date)
				if err != nil {
					return nil, err
				}
				agg := map[string]any{"fns": []string{"max"}, "at": at, "prop": prop, "group_by": map[string]any{"at": 0}, "limit": ScreenPage}
				if err := make1(map[string]any{"aggregate": agg}, true, false); err != nil {
					return nil, err
				}
			}
			if c.Rank != nil && c.Rank.Criterion == rc.Name && q.Return.Rows != nil && int(c.Rank.Col) < len(q.Return.Rows.Columns) {
				col := q.Return.Rows.Columns[c.Rank.Col]
				if col.Prop != nil {
					agg := map[string]any{"fns": []string{"max"}, "at": col.At, "prop": *col.Prop, "group_by": map[string]any{"at": 0}, "limit": ScreenPage}
					if err := make1(map[string]any{"aggregate": agg}, false, true); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	return out, nil
}

// Verdict of a screen on one subject.
type ScreenVerdict uint8

const (
	// ScreenFail: the subject cannot be a lead.
	ScreenFail ScreenVerdict = iota
	// ScreenPass: it passes Match and an alternative at the screen.
	ScreenPass
	// ScreenUndecided: something it needs was not decided (a page past its groups, a date not to the
	// day, a failed read): it goes to proof, never read as absent.
	ScreenUndecided
)

// Screened is the screen's verdict on one subject.
type Screened struct {
	ID      string
	Verdict ScreenVerdict
	// Alt is the first alternative that passed (or the first undecided one).
	Alt int
	// Date is the latest success (else anchor) day: leads are proven in this order, newest first.
	Date Day
	// AnchorDay and SuccessDay are the latest days across the branches of the alternative the subject passed; the
	// success day is nil when the alternative has no success.
	AnchorDay  Day
	SuccessDay *Day
	// Rank is the greatest number of the criteria's rank column over the subject's rows of its criterion, as it is
	// (a negative number is below 0); 0 where none was read (no Rank, a fold that failed, no row). Survivors are
	// proven largest first, newest first among equals. A lead's own score (leadMagnitude) takes a number below 0 for
	// none and scores by recency.
	Rank float64
}

// OnImportDay says the screen alone settles a subject that passed: the latest day of the anchor, or of the success,
// across the passing alternative's branches is an import day (bulk, by criterion name), which row 0 of the branch that
// holds it carries into the proof, where the gate refuses it as BulkDate. Such a subject is not proven.
func (c Criteria) OnImportDay(s Screened, bulk map[string][]Day) bool {
	if s.Verdict != ScreenPass || s.Alt < 0 || s.Alt >= len(c.Alts) {
		return false
	}
	alt := c.Alts[s.Alt]
	if slices.Contains(bulk[alt.Anchor.criterion().Name], s.AnchorDay) {
		return true
	}
	return alt.Success != nil && s.SuccessDay != nil && slices.Contains(bulk[alt.Success.Name], *s.SuccessDay)
}

type presence uint8

const (
	none presence = iota
	some
	unknown
)

// Screen decides a page of subjects from its reads' outcomes (by ScreenRead id). A read that failed, or
// whose page holds fewer groups than its total, leaves a subject it does not name unknown, never none.
func (c Criteria) Screen(ids []string, outcomes map[string]Outcome) ([]Screened, error) {
	reads, err := c.ScreenReads(ids)
	if err != nil {
		return nil, err
	}
	type branchInfo struct {
		complete bool
		ok       bool
		present  map[string]bool
		dates    map[string]*Period
	}
	info := map[string]*branchInfo{}
	// the greatest rank number of each subject over the branches that answered, a negative one included (it sorts
	// below a subject none was read of, which stands at 0): a failed fold only leaves the order
	ranks := map[string]float64{}
	for _, r := range reads {
		if r.Rank {
			if a, ok := outcomes[r.ID].(Answered); ok && !a.Unfilled {
				if g, err := a.Groups(); err == nil {
					for _, grp := range g.Groups {
						v := grp.Value
						if m := grp.Results["max"]; m != nil {
							v = m
						}
						if grp.Entity != nil && v != nil {
							if cur, seen := ranks[grp.Entity.ID]; !seen || *v > cur {
								ranks[grp.Entity.ID] = *v
							}
						}
					}
				}
			}
			continue
		}
		key := fmt.Sprintf("%s.%d", r.Criterion, r.Branch)
		bi := info[key]
		if bi == nil {
			bi = &branchInfo{present: map[string]bool{}, dates: map[string]*Period{}, complete: true, ok: true}
			info[key] = bi
		}
		a, ok := outcomes[r.ID].(Answered)
		if !ok || a.Unfilled {
			bi.ok = false
			continue
		}
		g, err := a.Groups()
		if err != nil {
			bi.ok = false
			continue
		}
		if !r.Dates && g.TotalGroups > uint64(len(g.Groups)) {
			bi.complete = false
		}
		for _, grp := range g.Groups {
			if grp.Entity == nil {
				continue
			}
			if r.Dates {
				bi.dates[grp.Entity.ID] = latestOf(grp.Dates)
			} else {
				bi.present[grp.Entity.ID] = true
			}
		}
	}
	pres := func(crit string, branches int, id string) presence {
		p := none
		for b := 0; b < branches; b++ {
			bi := info[fmt.Sprintf("%s.%d", crit, b)]
			switch {
			case bi == nil || !bi.ok:
				if p == none {
					p = unknown
				}
			case bi.present[id]:
				return some
			case !bi.complete && p == none:
				p = unknown
			}
		}
		return p
	}
	// latest is the latest date across a criterion's branches for id; precise is false when a present
	// branch had no day date (the aggregate skipped it).
	latest := func(crit string, branches int, id string) (day Day, found, precise bool) {
		precise = true
		for b := 0; b < branches; b++ {
			bi := info[fmt.Sprintf("%s.%d", crit, b)]
			if bi == nil || !bi.present[id] {
				continue
			}
			p := bi.dates[id]
			if p == nil || !p.Precise() {
				precise = false
				continue
			}
			if !found || p.Start > day {
				day, found = p.Start, true
			}
		}
		return day, found, precise
	}
	branches := map[string]int{}
	for _, rc := range c.all() {
		branches[rc.Name] = len(rc.Any)
	}
	out := make([]Screened, 0, len(ids))
	for _, id := range ids {
		s := Screened{ID: id, Verdict: ScreenFail, Alt: -1, Rank: ranks[id]}
		matchUnknown, matchFail := false, false
		for _, m := range c.Match {
			switch pres(m.Name, branches[m.Name], id) {
			case none:
				matchFail = true
			case unknown:
				matchUnknown = true
			}
		}
		if matchFail {
			out = append(out, s)
			continue
		}
		undecidedAlt := -1
		for ai, alt := range c.Alts {
			anchor := alt.Anchor.criterion()
			ap := pres(anchor.Name, branches[anchor.Name], id)
			if ap == none {
				continue
			}
			altUnknown := ap == unknown
			failed := false
			for _, ab := range alt.Absent {
				switch pres(ab.Name, branches[ab.Name], id) {
				case some:
					failed = true
				case unknown:
					altUnknown = true
				}
			}
			if failed {
				continue
			}
			aDay, aFound, aPrecise := latest(anchor.Name, branches[anchor.Name], id)
			s.Date, s.AnchorDay, s.SuccessDay = aDay, aDay, nil
			if alt.Success != nil {
				sp := pres(alt.Success.Name, branches[alt.Success.Name], id)
				if sp == none {
					continue
				}
				sDay, sFound, sPrecise := latest(alt.Success.Name, branches[alt.Success.Name], id)
				switch {
				case sp == unknown || ap == unknown || !aPrecise || !sPrecise || !aFound || !sFound:
					altUnknown = true
				case sDay <= aDay:
					continue
				default:
					s.Date, s.SuccessDay = sDay, &sDay
				}
			}
			if altUnknown {
				if undecidedAlt < 0 {
					undecidedAlt = ai
				}
				continue
			}
			if matchUnknown {
				undecidedAlt = ai
				break
			}
			s.Verdict, s.Alt = ScreenPass, ai
			break
		}
		if s.Verdict != ScreenPass && undecidedAlt >= 0 {
			s.Verdict, s.Alt = ScreenUndecided, undecidedAlt
		}
		out = append(out, s)
	}
	return out, nil
}

// Survivors are the screened subjects that pass or are undecided, the greatest rank number first (none: all equal),
// then newest first, at most n.
func Survivors(screened []Screened, n int) []Screened {
	var out []Screened
	for _, s := range screened {
		if s.Verdict != ScreenFail {
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Rank != out[j].Rank {
			return out[i].Rank > out[j].Rank
		}
		if out[i].Date != out[j].Date {
			return out[i].Date > out[j].Date
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// ---- the miss pattern ----

// MissColumns are the categorical columns of the anchor queries a miss pattern groups by: the
// text props of an anchor's columns (not the date, not the subject), at most 3, by alternative.
func (c Criteria) MissColumns(s Schema) []string {
	var out []string
	for _, alt := range c.Alts {
		cr := alt.Anchor.criterion()
		for _, raw := range cr.Any {
			q, err := parseQuery(raw)
			if err != nil || q.Return.Rows == nil {
				continue
			}
			for i, col := range q.Return.Rows.Columns {
				if col.Prop == nil || i == int(alt.Anchor.date()) {
					continue
				}
				t, ok := q.typeAt(col.At)
				if ok && s.Types[t].Props[*col.Prop] == PropText && !slices.Contains(out, *col.Prop) {
					out = append(out, *col.Prop)
				}
			}
		}
	}
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

// MissRead is the group_count of prop over the first anchor branch of alt with start.ids set to subjects
// (at most 1,000): run over those passing Match and an anchor, then over the leads.
func (c Criteria) MissRead(alt int, prop string, subjects []string) (json.RawMessage, error) {
	if len(subjects) == 0 || len(subjects) > MaxMissIDs {
		return nil, fmt.Errorf("a miss-pattern read names 1 to %d subjects, not %d", MaxMissIDs, len(subjects))
	}
	raw := c.Alts[alt].Anchor.criterion().Any[0]
	q, err := parseQuery(raw)
	if err != nil || q.Return.Rows == nil {
		return nil, errors.New("an anchor returns rows")
	}
	at := uint(0)
	for _, col := range q.Return.Rows.Columns {
		if col.Prop != nil && *col.Prop == prop {
			at = col.At
		}
	}
	base, err := WithIDs(raw, subjects)
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(base, &m); err != nil {
		return nil, err
	}
	m["return"] = mustJSON(map[string]any{"group_count": map[string]any{"at": at, "prop": prop, "limit": 100}})
	enc, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]json.RawMessage{"query": enc})
}

// MissType is the type whose rows a miss-pattern read of prop counts: the type at the anchor column that holds it
// (a count of passes is a count of Deals, not of the companies they were passed on).
func (c Criteria) MissType(alt int, prop string) (string, bool) {
	q, err := parseQuery(c.Alts[alt].Anchor.criterion().Any[0])
	if err != nil || q.Return.Rows == nil {
		return "", false
	}
	for _, col := range q.Return.Rows.Columns {
		if col.Prop != nil && *col.Prop == prop {
			return q.typeAt(col.At)
		}
	}
	return "", false
}

// MissIn is what a miss-pattern test works from: the two group reads of one prop.
type MissIn struct {
	// Run.MissTests is the number of groups the hunt tested, the m of the Bonferroni level the gate holds the pattern's z to.
	Run  Run
	Goal GoalID
	Prop string
	// Matched is the read over subjects passing Match and an anchor, Leads the same read over the leads.
	Matched, Leads Measure
	Names          Names
}

// MissTests is how many groups a pass tests: the groups of each matched read (the columns of the anchor) that hold at
// least GroupMin rows, the m of the miss pattern's Bonferroni level.
func MissTests(matched ...Measure) int {
	n := 0
	for _, m := range matched {
		a, ok := m.Usable()
		if !ok {
			continue
		}
		g, err := a.Groups()
		if err != nil {
			continue
		}
		for _, x := range g.Groups {
			if !x.Null && x.Count >= GroupMin {
				n++
			}
		}
	}
	return n
}

// MissFloor is the fewest groups a miss pattern's level may span: the groups of at least GroupMin rows in the reads its
// proof holds. The level spans every column the pass tested, so a proof's own column bounds it from below, never fixes it.
func MissFloor(p Proof) int {
	n := 0
	for _, ev := range p.Evidence {
		n = max(n, MissTests(Measure{Outcome: Answered{Answer: ev.Answer, Unfilled: ev.Unfilled}}))
	}
	return n
}

// MissLevel is the number of groups a stored miss pattern was held to: the least m of at least MissFloor(p) whose z_open
// is the one its claim states. It is false when the claim states a level below the floor or none.
func MissLevel(p Proof) (int, bool) {
	var stated *Num
	for _, cl := range p.Claims {
		tp, ok := cl.V.(TwoProp)
		if k, isConst := tp.AtLeast.(Const); ok && isConst && k.Name == "z_open" {
			if v, isNum := k.V.(Num); isNum {
				stated = &v
			}
		}
	}
	if stated == nil {
		return 0, false
	}
	lo := max(MissFloor(p), 1)
	m := lo + sort.Search(math.MaxUint16-lo+1, func(i int) bool {
		v, _ := ConstValue("z_open", lo+i)
		return v.D.Cmp(stated.D) >= 0
	})
	v, _ := ConstValue("z_open", m)
	return m, m <= math.MaxUint16 && v.D.Equal(stated.D)
}

// MissPattern is the insight "Passes with owner X became leads 4× as often as the fund's average": a two-proportion test
// (z ≥ z_open at the Bonferroni level over the groups tested, group n ≥ GroupMin, ≥ 5 leads) of each group's lead
// rate against the rest, replayable from its two reads and the number of groups tested. The sentence's multiple is
// the group's lead rate over the whole fund's. It returns the groups that stand out.
func MissPattern(in MissIn) []Signal {
	ma, ok1 := in.Matched.Usable()
	la, ok2 := in.Leads.Usable()
	if !ok1 || !ok2 {
		return nil
	}
	mg, err1 := ma.Groups()
	lg, err2 := la.Groups()
	if err1 != nil || err2 != nil {
		return nil
	}
	if in.Run.MissTests < 1 {
		return nil
	}
	d := &dctx{in: DetectIn{Run: in.Run}, m: in.Run.MissTests}
	for _, g := range mg.Groups {
		if g.Null {
			continue
		}
		li := groupIndex(lg, g.Key)
		if li < 0 {
			continue
		}
		gi := g.Index
		identity := "miss|" + string(in.Goal) + "|" + in.Prop + "|" + shortHash(g.Key)
		d.try(identity, model.FamilyHunt, model.FindingInsight, func(b *builder) bool {
			n1 := b.ref(in.Matched, false, "/result/groups/"+strconv.Itoa(gi)+"/count")
			x1 := b.ref(in.Leads, false, "/result/groups/"+strconv.Itoa(li)+"/count")
			sumM, sumL := b.sumCounts(in.Matched, mg), b.sumCounts(in.Leads, lg)
			x2, n2 := Diff{sumL, x1}, Diff{sumM, n1}
			b.minSupport(x1, "miss.leads")
			b.minSupport(n1, "group_min")
			b.minSupport(n2, "group_min")
			b.claim(TwoProp{X1: x1, N1: n1, X2: x2, N2: n2, AtLeast: b.th.C("z_open"), MinDiff: b.th.C("zero")})
			rate1, fund := Ratio{x1, n1}, Ratio{sumL, sumM}
			b.slotName("prop", NameProp, in.Matched.Types[0], in.Prop)
			b.slot("group", b.ref(in.Matched, false, "/result/groups/"+strconv.Itoa(gi)+"/value"), UnitLabel{})
			b.slot("times", Ratio{rate1, fund}, UnitTimes{})
			b.slot("share", rate1, UnitPercent{})
			b.slot("total", n1, UnitCount{Type: in.Matched.Types[0], Bare: true})
			b.sig.Text.Template = "hunt.miss_pattern"
			b.sig.Magnitude = clamp01(1 - math.Exp(-(b.num(rate1)-b.num(Ratio{x2, n2}))/0.25))
			return true
		})
	}
	for i := range d.out.Signals {
		d.out.Signals[i].Goal = in.Goal
	}
	return d.out.Signals
}

// MissReads are the two group reads a stored miss pattern's proof rests on, as measures: the one that names more
// subjects is the matched read, the other the leads'. The prop is the one both group by.
func MissReads(goal GoalID, p Proof) (in MissIn, ok bool) {
	var ids [2]int
	var ms [2]Measure
	n := 0
	for _, ev := range p.Evidence {
		var item struct {
			Query struct {
				Start struct {
					IDs []string `json:"ids"`
				} `json:"start"`
				Return struct {
					GroupCount struct {
						Prop string `json:"prop"`
					} `json:"group_count"`
				} `json:"return"`
			} `json:"query"`
		}
		at, live := ev.At.(AtLive)
		ty, counted := countedType(ev.Read)
		if json.Unmarshal(ev.Read, &item) != nil || item.Query.Return.GroupCount.Prop == "" || !live || !counted {
			continue
		}
		if n == 2 {
			return MissIn{}, false
		}
		in.Prop = item.Query.Return.GroupCount.Prop
		ids[n] = len(item.Query.Start.IDs)
		ms[n] = Measure{Identity: "miss|" + string(goal) + "|" + in.Prop, Family: model.FamilyHunt, Types: []string{ty}, Read: ev.Read,
			Outcome: Answered{Answer: ev.Answer, Unfilled: ev.Unfilled}, State: at.State, VersionID: at.VersionID, AskedOn: at.AskedOn}
		n++
	}
	if n != 2 || ids[0] == ids[1] {
		return MissIn{}, false
	}
	if ids[0] < ids[1] {
		ms[0], ms[1] = ms[1], ms[0]
	}
	ms[0].Key, ms[1].Key = ms[0].Identity+"|matched", ms[1].Identity+"|leads"
	in.Goal, in.Matched, in.Leads = goal, ms[0], ms[1]
	return in, true
}

// sumCounts is the total of a group read's counts, as an operand.
func (b *builder) sumCounts(m Measure, g Groups) Operand {
	refs := make([]Operand, 0, len(g.Groups))
	for _, x := range g.Groups {
		refs = append(refs, b.ref(m, false, "/result/groups/"+strconv.Itoa(x.Index)+"/count"))
	}
	return Sum{refs}
}
