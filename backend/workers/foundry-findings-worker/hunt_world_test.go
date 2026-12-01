package foundryfindingsworker

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The VC "missed deals" hunt of the plan, over a made-up world of companies: a company is a lead when it fits the
// thesis (devtools) and was passed on (or known and never met) before a funding round of at least $5M.

const huntGoalID = "01GOAL000000000000000000AA"

const huntTOML = `version = "draft"

[types.Company]
props = { company_id = "string", sector = "string", domain = "string", first_seen_on = "date", created_at = "datetime" }
key = ["company_id"]
identifiers = { domain = "domain" }

[types.Deal]
props = { status = "string", status_since = "date", sourced_on = "date", owner = "string" }

[types.FundingRound]
props = { announced_on = "date", amount_usd = "float", amount_usd_currency = "string" }
`

func rowsQ(start, steps, columns string, orderAt int, orderProp string) string {
	return fmt.Sprintf(`{"start":%s,"steps":%s,"return":{"rows":{"columns":%s,"limit":3,"order_by":{"at":%d,"prop":%q,"desc":true}}}}`, start, steps, columns, orderAt, orderProp)
}

func vcCriteria() string {
	company := func(where string) string { return `{"type":"Company","where":` + where + `,"ids":null,"text":null}` }
	thesis := rowsQ(company(`[{"prop":"sector","op":"=","value":"devtools"}]`), `[]`, `[{"at":0,"prop":null},{"at":0,"prop":"domain"},{"at":0,"prop":"first_seen_on"}]`, 0, "first_seen_on")
	passed := rowsQ(company(`[]`), `[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"status","op":"=","value":"passed"}]}]`, `[{"at":0,"prop":null},{"at":1,"prop":"status_since"}]`, 1, "status_since")
	round := rowsQ(company(`[]`), `[{"via":"raised","dir":"out","to":"FundingRound","where":[{"prop":"amount_usd","op":">=","value":5000000},{"prop":"amount_usd_currency","op":"=","value":"USD"}]}]`, `[{"at":0,"prop":null},{"at":1,"prop":"announced_on"}]`, 1, "announced_on")
	known := rowsQ(company(`[]`), `[]`, `[{"at":0,"prop":null},{"at":0,"prop":"created_at"}]`, 0, "created_at")
	noDeal := rowsQ(company(`[]`), `[{"via":"deal_for","dir":"in","to":"Deal","where":[]}]`, `[{"at":0,"prop":null},{"at":1,"prop":"sourced_on"}]`, 1, "sourced_on")
	roundKnown := strings.Replace(round, "5000000", "5500000", 1)
	return fmt.Sprintf(`{"subject":"Company","identity":"domain",
 "match":[{"name":"thesis","any":[%s]}],
 "alternatives":[
  {"name":"passed","anchor":{"decided":{"name":"passed_deal","any":[%s],"date":1}},"absent":[],"success":{"name":"later_round","any":[%s],"date":1}},
  {"name":"cold","anchor":{"known":{"name":"crm_known","any":[%s],"date":1}},"absent":[{"name":"no_deal","any":[%s]}],"success":{"name":"later_round_known","any":[%s],"date":1}}
 ]}`, thesis, passed, round, known, noDeal, roundKnown)
}

// company is one company of the world.
type company struct {
	id, domain string
	devtools   bool
	sub        string // a sub-sector of devtools the thesis can name ("=") or leave out ("!=")
	synonym    bool   // fits when the thesis also names "devtools2"
	synonym3   bool   // fits when the thesis also names "devtools3"
	passed     string // the day it was passed on, or ""
	known      string // the day the fund's CRM first held it, or ""
	deal       bool   // whether a deal exists (for "never met")
	round      string // the day of a round of $5.5M or more, or ""
	owner      string // the partner who passed on it
}

type world struct {
	companies []company
}

func (w *world) get(id string) *company {
	for i := range w.companies {
		if w.companies[i].id == id {
			return &w.companies[i]
		}
	}
	return nil
}

func ent(id string) string { return fmt.Sprintf(`{"type":"Company","id":%q,"name":%q}`, id, id) }

func queryAnswer(result string) string {
	return fmt.Sprintf(`{"kind":"query","query_echo":{},"result":%s,"stats":{"matched":1,"patterns":0,"terminal":"store"}}`, result)
}

// criterion names which criterion a query is by what it starts at and steps through: a seed's, a screen's
// and a subject's read of one criterion differ only in what they return.
func criterion(item string) string {
	var r struct {
		Query struct {
			Start struct {
				Where []struct {
					Prop string `json:"prop"`
				} `json:"where"`
			} `json:"start"`
			Steps []struct {
				To    string `json:"to"`
				Where []struct {
					Prop  string `json:"prop"`
					Value any    `json:"value"`
				} `json:"where"`
			} `json:"steps"`
		} `json:"query"`
	}
	if json.Unmarshal([]byte(item), &r) != nil {
		return ""
	}
	q := r.Query
	switch {
	case len(q.Steps) == 0 && len(q.Start.Where) > 0:
		return "thesis"
	case len(q.Steps) == 0:
		return "crm_known"
	case q.Steps[0].To == "Deal" && len(q.Steps[0].Where) > 0:
		return "passed_deal"
	case q.Steps[0].To == "Deal":
		return "no_deal"
	case q.Steps[0].To == "FundingRound" && len(q.Steps[0].Where) > 0 && fmt.Sprint(q.Steps[0].Where[0].Value) == "5.5e+06":
		return "later_round_known"
	case q.Steps[0].To == "FundingRound":
		return "later_round"
	}
	return ""
}

// presence is a company's date for a criterion, and whether it has any.
func (c company) presence(crit, value string) (string, bool) {
	switch crit {
	case "thesis":
		return "2022-01-01", c.devtools && value != "devtools2" && value != "devtools3" || c.synonym && value == "devtools2" || c.synonym3 && value == "devtools3"
	case "passed_deal":
		return c.passed, c.passed != ""
	case "later_round", "later_round_known":
		return c.round, c.round != ""
	case "crm_known":
		return c.known, c.known != ""
	case "no_deal":
		return "2022-01-01", c.deal
	}
	return "", false
}

// answer is the engine's answer to a read of the hunt: seed pages, screens, and per-subject reads.
func (w *world) answer(item string) (string, bool) {
	var read struct {
		Query struct {
			Start struct {
				Type  string   `json:"type"`
				IDs   []string `json:"ids"`
				Where []struct {
					Prop  string `json:"prop"`
					Op    string `json:"op"`
					Value any    `json:"value"`
				} `json:"where"`
			} `json:"start"`
			Steps []struct {
				Where []struct {
					Prop  string `json:"prop"`
					Op    string `json:"op"`
					Value any    `json:"value"`
				} `json:"where"`
			} `json:"steps"`
			Return map[string]json.RawMessage `json:"return"`
		} `json:"query"`
	}
	if json.Unmarshal([]byte(item), &read) != nil || read.Query.Return == nil {
		return "", false
	}
	if read.Query.Return["count"] != nil && len(read.Query.Start.IDs) == 1 { // does the subject exist
		if w.get(read.Query.Start.IDs[0]) != nil {
			return queryAnswer(`{"kind":"count","count":1}`), true
		}
		return queryAnswer(`{"kind":"count","count":0}`), true
	}
	var agg struct {
		GroupBy *struct {
			Prop string `json:"prop"`
		} `json:"group_by"`
		Limit int `json:"limit"`
	}
	if raw := read.Query.Return["aggregate"]; raw != nil && json.Unmarshal(raw, &agg) == nil && agg.GroupBy != nil && agg.GroupBy.Prop != "" {
		return w.values(read.Query.Start.Type, agg.GroupBy.Prop, agg.Limit)
	}
	if raw := read.Query.Return["group_count"]; raw != nil && len(read.Query.Start.IDs) > 0 { // a miss pattern's read: the passes by owner
		counts := map[string]int{}
		for _, id := range read.Query.Start.IDs {
			if c := w.get(id); c != nil && c.passed != "" {
				counts[c.owner]++
			}
		}
		var owners []string
		for o := range counts {
			owners = append(owners, o)
		}
		sort.Slice(owners, func(i, j int) bool {
			return counts[owners[i]] > counts[owners[j]] || counts[owners[i]] == counts[owners[j]] && owners[i] < owners[j]
		})
		var groups []string
		for _, o := range owners {
			groups = append(groups, fmt.Sprintf(`{"value":%q,"count":%d}`, o, counts[o]))
		}
		return queryAnswer(fmt.Sprintf(`{"kind":"group_count","groups":[%s],"total_groups":%d}`, strings.Join(groups, ","), len(groups))), true
	}
	if rows := read.Query.Return["rows"]; rows != nil && len(read.Query.Start.IDs) > 0 && len(read.Query.Start.Where) == 0 && strings.Contains(string(rows), `"prop":"sector"`) {
		// the identity and sector of each subject: what a dismissed lead's hash is read back from
		var out []string
		for _, id := range read.Query.Start.IDs {
			c := w.get(id)
			if c == nil {
				continue
			}
			sector := "null"
			switch {
			case c.sub != "":
				sector = fmt.Sprintf("%q", c.sub)
			case c.devtools:
				sector = `"devtools"`
			}
			out = append(out, fmt.Sprintf(`{"cells":[%s,%q,%s],"edges":[]}`, ent(c.id), c.domain, sector))
		}
		return queryAnswer(fmt.Sprintf(`{"kind":"rows","rows":[%s],"total":%d}`, strings.Join(out, ","), len(out))), true
	}
	crit := criterion(item)
	if crit == "" {
		return "", false
	}
	ids := read.Query.Start.IDs
	value := "devtools"
	if crit == "thesis" && len(read.Query.Start.Where) > 0 {
		value = fmt.Sprint(read.Query.Start.Where[0].Value)
	}
	// the thesis holds when every condition on the sector does
	thesis := func(c company) bool {
		for _, wc := range read.Query.Start.Where {
			v := fmt.Sprint(wc.Value)
			holds := v == "devtools" && c.devtools || v == "devtools2" && c.synonym || v == "devtools3" && c.synonym3 || v != "" && v == c.sub && c.devtools
			if wc.Op == "!=" {
				holds = !(v != "" && v == c.sub)
			}
			if !holds {
				return false
			}
		}
		return true
	}
	has := func(c company) (string, bool) {
		if crit == "thesis" {
			return "2022-01-01", thesis(c)
		}
		return c.presence(crit, value)
	}
	cellsOf := func(c company) string {
		date, _ := has(c)
		if crit == "thesis" {
			return fmt.Sprintf(`{"cells":[%s,%q,%q],"edges":[]}`, ent(c.id), c.domain, date)
		}
		return fmt.Sprintf(`{"cells":[%s,%q],"edges":[]}`, ent(c.id), date)
	}
	switch {
	case read.Query.Return["rows"] != nil && len(ids) == 0: // a seed page: the anchor's rows, newest first
		var rows struct {
			Limit  int `json:"limit"`
			Offset int `json:"offset"`
		}
		_ = json.Unmarshal(read.Query.Return["rows"], &rows)
		var matching []company
		for _, c := range w.companies {
			if _, ok := has(c); ok && (crit == "passed_deal" || crit == "crm_known" || crit == "thesis") {
				matching = append(matching, c)
			}
		}
		sort.SliceStable(matching, func(i, j int) bool {
			a, _ := has(matching[i])
			b, _ := has(matching[j])
			return a > b
		})
		// the keyset condition the cursor adds: date <= last
		wheres := read.Query.Start.Where
		for _, st := range read.Query.Steps {
			wheres = append(wheres, st.Where...)
		}
		for _, wc := range wheres {
			if wc.Op == "<=" {
				last := fmt.Sprint(wc.Value)
				matching = filterCompanies(matching, func(c company) bool { d, _ := has(c); return d <= last })
			}
		}
		total := len(matching) // the rows that match the seed (and its keyset condition), before the page
		if rows.Offset < len(matching) {
			matching = matching[rows.Offset:]
		} else {
			matching = nil
		}
		if rows.Limit > 0 && len(matching) > rows.Limit {
			matching = matching[:rows.Limit]
		}
		out := make([]string, len(matching))
		for i, c := range matching {
			out[i] = cellsOf(c)
		}
		return queryAnswer(fmt.Sprintf(`{"kind":"rows","rows":[%s],"total":%d}`, strings.Join(out, ","), total)), true
	case read.Query.Return["rows"] != nil: // a subject's own read
		var out []string
		for _, id := range ids {
			if c := w.get(id); c != nil {
				if _, ok := has(*c); ok {
					out = append(out, cellsOf(*c))
				}
			}
		}
		return queryAnswer(fmt.Sprintf(`{"kind":"rows","rows":[%s],"total":%d}`, strings.Join(out, ","), len(out))), true
	case read.Query.Return["aggregate"] != nil && strings.Contains(string(read.Query.Return["aggregate"]), `"max"`): // a screen's latest date
		var groups []string
		for _, id := range ids {
			if c := w.get(id); c != nil {
				if d, ok := has(*c); ok {
					groups = append(groups, fmt.Sprintf(`{"key":%s,"results":{"max":%q},"values":1}`, ent(id), d))
				}
			}
		}
		return queryAnswer(fmt.Sprintf(`{"kind":"fold","groups":[%s],"total_groups":%d,"total":{"results":{"max":null},"values":%d}}`, strings.Join(groups, ","), len(groups), len(groups))), true
	case read.Query.Return["aggregate"] != nil: // a screen's count for each subject
		var groups []string
		for _, id := range ids {
			if c := w.get(id); c != nil {
				if _, ok := has(*c); ok {
					groups = append(groups, fmt.Sprintf(`{"key":%s,"results":{"count":1},"values":1}`, ent(id)))
				}
			}
		}
		return queryAnswer(fmt.Sprintf(`{"kind":"fold","groups":[%s],"total_groups":%d,"total":{"results":{"count":%d},"values":%d}}`, strings.Join(groups, ","), len(groups), len(groups), len(groups))), true
	}
	return "", false
}

// values is the engine's answer to a count of a type's rows grouped by a date prop, as its `values` read answers one:
// the days by count (most first, at most the limit) and the rows with none, each company holding one row of each type.
func (w *world) values(ty, prop string, limit int) (string, bool) {
	day := map[string]func(company) string{
		"Deal.status_since":         func(c company) string { return c.passed },
		"FundingRound.announced_on": func(c company) string { return c.round },
		"Company.first_seen_on":     func(company) string { return "2022-01-01" },
	}[ty+"."+prop]
	if day == nil {
		return "", false
	}
	counts := map[string]int{}
	for _, c := range w.companies {
		counts[day(c)]++
	}
	var keys []string
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return counts[keys[i]] > counts[keys[j]] || counts[keys[i]] == counts[keys[j]] && keys[i] < keys[j]
	})
	var groups []string
	for _, k := range keys[:min(len(keys), limit)] {
		key := "null"
		if k != "" {
			key = fmt.Sprintf("%q", k)
		}
		groups = append(groups, fmt.Sprintf(`{"key":%s,"values":%d,"results":{"count":%d}}`, key, counts[k], counts[k]))
	}
	return queryAnswer(fmt.Sprintf(`{"kind":"fold","groups":[%s],"total":{"results":{"count":%d},"values":%d}}`, strings.Join(groups, ","), len(w.companies), len(w.companies))), true
}

func filterCompanies(cs []company, keep func(company) bool) []company {
	var out []company
	for _, c := range cs {
		if keep(c) {
			out = append(out, c)
		}
	}
	return out
}

// huntFixture is a run of a hunt over the world: the goal, its criteria, the sources that fill the types and the engine.
func huntFixture(t *testing.T, w *world) *fixture {
	t.Helper()
	fx := newFixture(t)
	fx.db.toml = huntTOML
	connected := func(table string) string { return ontologyagent.TableSourceID("c1", table) }
	fx.db.sources = []model.FoundryLoadSource{
		{ConnectorID: "c1", Table: "companies", SyncedAt: testNow.AddDate(0, 0, -1)},
		{ConnectorID: "c1", Table: "deals", SyncedAt: testNow.AddDate(0, 0, -1)},
		{ConnectorID: "c1", Table: "rounds", SyncedAt: testNow.AddDate(0, 0, -1)},
	}
	fx.planOverride = fmt.Sprintf(`{"kind":"measures","measures":[],"preds":[],"fills":{"Company":[%q],"Deal":[%q],"FundingRound":[%q]},"ends":{},"left_out":0,"refused":[]}`,
		connected("companies"), connected("deals"), connected("rounds"))
	prev := fx.read.answerFn
	fx.read.answerFn = func(item string) (string, bool) {
		if a, ok := w.answer(item); ok {
			return a, true
		}
		return prev(item)
	}
	row := &model.FoundryGoal{ID: huntGoalID, WorkspaceID: wsID, OntologyID: ontID, Text: "Find missed deals", Kind: model.GoalHunt{CriteriaJSON: json.RawMessage(vcCriteria()), Rev: 3}}
	fx.db.goals = []*model.FoundryGoal{row}
	fx.db.hunts = []model.FoundryHuntDue{{Goal: *row, Weekly: false}}
	return fx
}

// leadsOf are the leads a run published, by subject id.
func leadsOf(t *testing.T, fx *fixture) map[string]findings.Lead {
	t.Helper()
	out := map[string]findings.Lead{}
	for _, w := range fx.db.written() {
		if w.Kind != model.FindingLead {
			continue
		}
		b, err := findings.ParseBody(w.Body)
		require.NoError(t, err)
		lead := b.(findings.Lead)
		out[lead.Subject.ID] = lead
	}
	return out
}
