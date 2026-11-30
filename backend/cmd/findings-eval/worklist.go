package main

import (
	"bytes"
	"cmp"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/findings"
)

// A person labels findings for the precision@5 judge (plan §14, "LLM judge + 50 hand labels"): the worklist is the
// findings of the latest recordings that no label holds yet, each with the claim as the product words it and the
// reads behind it in plain form, in one page and one CSV. `labels --apply` puts the filled file's yes and no into
// tests/findings/acme/labels.json, and `precision` then scores the judge against them.

// workItem is one finding to label.
type workItem struct {
	ID     int    `json:"id"`
	Family string `json:"family"`
	Kind   string `json:"kind"`
	Claim  string `json:"claim"`
	Proof  string `json:"proof"`
}

// worklistColumns are the CSV's columns, the page's download too: a person fills `useful` (yes or no) and may write a note.
var worklistColumns = []string{"id", "family", "claim", "proof", "useful", "note"}

// quotedShown is how many of the numbers a proof quotes are listed for a read.
const quotedShown = 4

// worklist picks up to want findings for a person to label, in this order: the verified findings of the Acme
// recordings (a family at a time, biggest first, one of each key), the findings an agent wrote
// in the extra recordings (their words only: the recording keeps no reads of them), and the verified findings of the
// extra recordings; the leads of the extra recordings, spread over their list, fill what is left of want. None is one
// a label holds already.
func worklist(acme map[string]score.Recording, extra map[string]score.Recording, labelled map[string]bool, want int) ([]workItem, error) {
	seenKey, seenText := map[string]bool{}, map[string]bool{}
	fresh := func(text string) bool {
		if labelled[text] || seenText[text] {
			return false
		}
		seenText[text] = true
		return true
	}
	// a finding of a label's key is that label's finding again, under other numbers
	for _, name := range slices.Sorted(mapKeys(acme)) {
		rep, err := acme[name].Replay()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for _, o := range rep.Observed {
			if o.Verified && labelled[o.Text] {
				seenKey[o.Key] = true
			}
		}
	}
	signals := func(recs map[string]score.Recording) ([]workItem, error) {
		byFamily := map[string][]score.Observed{}
		for _, name := range slices.Sorted(mapKeys(recs)) {
			rep, err := recs[name].Replay()
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			for _, o := range rep.Observed {
				if !o.Verified || seenKey[o.Key] || !fresh(o.Text) {
					continue
				}
				seenKey[o.Key] = true
				fam := string(o.Signal.Family)
				byFamily[fam] = append(byFamily[fam], o)
			}
		}
		families := slices.SortedFunc(mapKeys(byFamily), func(a, b string) int {
			return cmp.Or(cmp.Compare(len(byFamily[b]), len(byFamily[a])), cmp.Compare(a, b))
		})
		for _, os := range byFamily {
			slices.SortStableFunc(os, func(a, b score.Observed) int {
				return cmp.Or(cmp.Compare(b.Signal.Magnitude, a.Signal.Magnitude), cmp.Compare(a.Text, b.Text))
			})
		}
		var items []workItem
		for round := 0; ; round++ {
			took := false
			for _, fam := range families {
				if round < len(byFamily[fam]) {
					o := byFamily[fam][round]
					items = append(items, workItem{Family: fam, Kind: string(o.Signal.Kind), Claim: o.Text, Proof: plainProof(o.Signal)})
					took = true
				}
			}
			if !took {
				return items, nil
			}
		}
	}
	items, err := signals(acme)
	if err != nil {
		return nil, err
	}
	var agent []workItem
	var leadTexts []score.Published
	for _, name := range slices.Sorted(mapKeys(extra)) {
		for _, p := range extra[name].Published {
			switch {
			case p.Kind == "lead":
				if !slices.ContainsFunc(leadTexts, func(l score.Published) bool { return l.Text == p.Text }) {
					leadTexts = append(leadTexts, p)
				}
			case p.Origin != "detector" && fresh(p.Text):
				agent = append(agent, workItem{Family: p.Family, Kind: p.Kind, Claim: p.Text, Proof: "(written by the model path; the recording keeps its words, not its reads)"})
			}
		}
	}
	slices.SortFunc(leadTexts, func(a, b score.Published) int { return cmp.Compare(a.Text, b.Text) })
	more, err := signals(extra)
	if err != nil {
		return nil, err
	}
	items = append(append(items, agent...), more...)
	if len(items) > want {
		items = items[:want]
	}
	room := min(want-len(items), len(leadTexts))
	for i := range room {
		p := leadTexts[i*len(leadTexts)/room]
		if fresh(p.Text) {
			items = append(items, workItem{Family: p.Family, Kind: p.Kind, Claim: p.Text, Proof: "(a lead: the fund's criteria, read subject by subject; the recording keeps the lead's words, not those reads)"})
		}
	}
	for i := range items {
		items[i].ID = i + 1
	}
	return items, nil
}

// plainProof is what a finding rests on, in words: each read it made and what the engine answered, and the numbers
// of the answers the claim quotes.
func plainProof(s findings.Signal) string {
	var b strings.Builder
	const most = 6
	for i, ev := range s.Evidence {
		if i == most {
			fmt.Fprintf(&b, "(and %d more reads)\n", len(s.Evidence)-most)
			break
		}
		role := ""
		switch ev.ID {
		case s.Before:
			role = " (what it was when last recorded)"
		case s.After:
			role = " (what it is now)"
		}
		fmt.Fprintf(&b, "Read %s%s: %s\nAnswer: %s\n", ev.ID, role, plainRead(ev.Read), plainAnswer(ev.Answer))
		if len(ev.Resolved) > 0 {
			var quoted []string
			for _, p := range slices.Sorted(mapKeys(ev.Resolved)) {
				if len(quoted) == quotedShown {
					quoted = append(quoted, fmt.Sprintf("… %d numbers in all", len(ev.Resolved)))
					break
				}
				quoted = append(quoted, fmt.Sprintf("%s = %s", p, strings.Trim(fmt.Sprint(ev.Resolved[p]), "{}")))
			}
			fmt.Fprintf(&b, "Numbers it quotes: %s\n", strings.Join(quoted, "; "))
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

type condition struct {
	Op    string `json:"op"`
	Prop  string `json:"prop"`
	Value any    `json:"value"`
}

func (c condition) String() string {
	if c.Op == "not_null" {
		return c.Prop + " is set"
	}
	return fmt.Sprintf("%s %s %v", c.Prop, c.Op, c.Value)
}

func where(cs []condition) string {
	if len(cs) == 0 {
		return ""
	}
	parts := make([]string, len(cs))
	for i, c := range cs {
		parts[i] = c.String()
	}
	return " where " + strings.Join(parts, " and ")
}

// plainRead words a query read; a read of a shape it does not know is shown as it is.
func plainRead(raw json.RawMessage) string {
	var r struct {
		Query struct {
			Start struct {
				Type  string      `json:"type"`
				Where []condition `json:"where"`
			} `json:"start"`
			Steps []struct {
				To    string      `json:"to"`
				Dir   string      `json:"dir"`
				Via   string      `json:"via"`
				Where []condition `json:"where"`
			} `json:"steps"`
			Return  map[string]json.RawMessage `json:"return"`
			Filters []map[string]any           `json:"filters"`
		} `json:"query"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || r.Query.Start.Type == "" {
		return string(raw)
	}
	q := r.Query
	var b strings.Builder
	fmt.Fprintf(&b, "every %s%s", q.Start.Type, where(q.Start.Where))
	for _, s := range q.Steps {
		fmt.Fprintf(&b, ", then the %s linked %s through %s%s", s.To, s.Dir, s.Via, where(s.Where))
	}
	for _, f := range q.Filters {
		switch {
		case f["violates"] != nil:
			fmt.Fprintf(&b, ", keeping those that break the rule %v", f["violates"])
		case f["holds"] != nil:
			fmt.Fprintf(&b, ", keeping those where %v holds", f["holds"])
		case f["lacks"] != nil:
			fmt.Fprintf(&b, ", keeping those that lack the link %v", f["lacks"])
		case f["stated_by"] != nil:
			fmt.Fprintf(&b, ", keeping those a source states (%v)", f["stated_by"])
		}
	}
	for kind, body := range q.Return {
		var ret struct {
			At      int      `json:"at"`
			Prop    string   `json:"prop"`
			Fns     []string `json:"fns"`
			Limit   int      `json:"limit"`
			GroupBy *struct {
				At   int    `json:"at"`
				Prop string `json:"prop"`
			} `json:"group_by"`
			Bucket *struct {
				Grain string `json:"grain"`
				From  string `json:"from"`
				To    string `json:"to"`
			} `json:"bucket"`
			Columns []struct {
				Prop string `json:"prop"`
			} `json:"columns"`
			OrderBy *struct {
				Prop string `json:"prop"`
				Desc bool   `json:"desc"`
			} `json:"order_by"`
		}
		_ = json.Unmarshal(body, &ret)
		switch kind {
		case "count":
			b.WriteString("; count them")
		case "group_count":
			fmt.Fprintf(&b, "; count them by %s", ret.Prop)
			if ret.Bucket != nil {
				fmt.Fprintf(&b, " per %s from %s to %s", ret.Bucket.Grain, ret.Bucket.From, ret.Bucket.To)
			}
		case "aggregate":
			fmt.Fprintf(&b, "; take the %s of %s", strings.Join(ret.Fns, ", "), ret.Prop)
			if ret.GroupBy != nil {
				by := "each entity"
				if ret.GroupBy.Prop != "" {
					by = "each " + ret.GroupBy.Prop
				}
				fmt.Fprintf(&b, " for %s", by)
			}
		case "rows":
			var cols []string
			for _, c := range ret.Columns {
				cols = append(cols, c.Prop)
			}
			fmt.Fprintf(&b, "; list %s", strings.Join(cols, ", "))
			if ret.OrderBy != nil {
				dir := "lowest"
				if ret.OrderBy.Desc {
					dir = "highest"
				}
				fmt.Fprintf(&b, " of the %d with the %s %s", ret.Limit, dir, ret.OrderBy.Prop)
			}
		default:
			fmt.Fprintf(&b, "; %s %s", kind, body)
		}
	}
	return b.String()
}

// plainAnswer words a query answer: the count, the groups' counts, the totals and top groups of a fold, the first rows.
func plainAnswer(raw json.RawMessage) string {
	var a struct {
		Result struct {
			Kind   string `json:"kind"`
			Count  *int64 `json:"count"`
			Groups []struct {
				Count   *int64              `json:"count"`
				Value   any                 `json:"value"`
				Key     any                 `json:"key"`
				Values  int64               `json:"values"`
				Results map[string]*float64 `json:"results"`
			} `json:"groups"`
			Total json.RawMessage `json:"total"`
			Rows  []struct {
				Cells []any `json:"cells"`
			} `json:"rows"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &a); err != nil || a.Result.Kind == "" {
		return string(raw)
	}
	r := a.Result
	number := func(f *float64) string {
		if f == nil {
			return "none"
		}
		return strconv.FormatFloat(*f, 'g', 6, 64)
	}
	results := func(m map[string]*float64) string {
		var parts []string
		for _, k := range slices.Sorted(mapKeys(m)) {
			parts = append(parts, k+" "+number(m[k]))
		}
		return strings.Join(parts, ", ")
	}
	name := func(k any) string {
		switch k := k.(type) {
		case nil:
			return "(no value)"
		case map[string]any:
			return fmt.Sprint(k["id"])
		}
		return fmt.Sprint(k)
	}
	const shown = 8
	var b strings.Builder
	switch r.Kind {
	case "count":
		fmt.Fprintf(&b, "%d", *r.Count)
	case "group_count":
		fmt.Fprintf(&b, "%d groups:", len(r.Groups))
		for i, g := range r.Groups {
			if i == shown {
				b.WriteString(" …")
				break
			}
			fmt.Fprintf(&b, " %s=%d", name(g.Value), *g.Count)
		}
	case "fold":
		var total struct {
			Values  int64               `json:"values"`
			Results map[string]*float64 `json:"results"`
		}
		if json.Unmarshal(r.Total, &total) == nil {
			fmt.Fprintf(&b, "over %d values: %s", total.Values, results(total.Results))
		}
		for i, g := range r.Groups {
			if i == shown {
				fmt.Fprintf(&b, "\n  … %d groups in all", len(r.Groups))
				break
			}
			fmt.Fprintf(&b, "\n  %s (%d values): %s", name(g.Key), g.Values, results(g.Results))
		}
	case "rows":
		for i, row := range r.Rows {
			if i == shown {
				b.WriteString(" …")
				break
			}
			fmt.Fprintf(&b, " %v", row.Cells)
		}
	default:
		return string(raw)
	}
	return strings.TrimSpace(b.String())
}

// writeWorklist writes labels-worklist.html and labels-worklist.csv into dir.
func writeWorklist(dir string, items []workItem, already int) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write(worklistColumns)
	for _, it := range items {
		_ = w.Write([]string{strconv.Itoa(it.ID), it.Family, it.Claim, it.Proof, "", ""})
	}
	w.Flush()
	if err := os.WriteFile(filepath.Join(dir, "labels-worklist.csv"), buf.Bytes(), 0o644); err != nil {
		return err
	}
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}
	cols, _ := json.Marshal(worklistColumns)
	page := strings.NewReplacer("{{ITEMS}}", string(data), "{{COLUMNS}}", string(cols), "{{N}}", strconv.Itoa(len(items)),
		"{{ALREADY}}", strconv.Itoa(already), "{{TOTAL}}", strconv.Itoa(already+len(items)), "{{TITLE}}", html.EscapeString("Findings worth acting on?")).Replace(worklistPage)
	return os.WriteFile(filepath.Join(dir, "labels-worklist.html"), []byte(page), 0o644)
}

// applyLabels puts the yes and no of a filled worklist CSV into the labels file as rater's labels (no source; an empty
// rater is a person's, by hand) and records the rater in the file, keeps every label already there, and drops from
// `to_label` what is labelled now. Rows left blank, or marked skip, are not labels. Labels already there from another
// rater are refused: the file states one rater for them.
func applyLabels(p paths, filled io.Reader, rater string) (added, skipped int, err error) {
	rows, err := csv.NewReader(filled).ReadAll()
	if err != nil {
		return 0, 0, err
	}
	if len(rows) == 0 {
		return 0, 0, fmt.Errorf("the file is empty")
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	claim, useful := -1, -1
	if i, ok := col["claim"]; ok {
		claim = i
	}
	if i, ok := col["useful"]; ok {
		useful = i
	}
	if claim < 0 || useful < 0 {
		return 0, 0, fmt.Errorf("the file needs the columns claim and useful (it has %v)", rows[0])
	}
	var labels Labels
	if raw, err := os.ReadFile(p.labels()); err == nil {
		if err := json.Unmarshal(raw, &labels); err != nil {
			return 0, 0, fmt.Errorf("%s: %w", p.labels(), err)
		}
	}
	labelled := map[string]bool{}
	for _, l := range labels.Labels {
		labelled[l.Text] = true
		if l.Source == "" && labels.Rater != rater {
			return 0, 0, fmt.Errorf("%s holds labels rated by %s, not %s", p.labels(), labels.words(), cmp.Or(rater, "a person"))
		}
	}
	labels.Rater = rater
	for n, row := range rows[1:] {
		if len(row) <= max(claim, useful) {
			return 0, 0, fmt.Errorf("row %d is short", n+2)
		}
		text := row[claim]
		var yes bool
		switch strings.ToLower(strings.TrimSpace(row[useful])) {
		case "yes", "y", "true", "1":
			yes = true
		case "no", "n", "false", "0":
		case "", "skip", "unsure", "?":
			skipped++
			continue
		default:
			return 0, 0, fmt.Errorf("row %d: useful is %q, not yes or no (or blank to skip)", n+2, row[useful])
		}
		if labelled[text] {
			continue
		}
		labelled[text] = true
		labels.Labels = append(labels.Labels, struct {
			Text   string `json:"text"`
			Useful bool   `json:"useful"`
			Source string `json:"source,omitempty"`
		}{Text: text, Useful: yes})
		added++
	}
	labels.ToLabel = slices.DeleteFunc(labels.ToLabel, func(t string) bool { return labelled[t] })
	doc, err := json.MarshalIndent(labels, "", " ")
	if err != nil {
		return 0, 0, err
	}
	return added, skipped, os.WriteFile(p.labels(), append(doc, '\n'), 0o644)
}

const worklistPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>{{TITLE}}</title>
<style>
body{font:15px/1.45 system-ui,sans-serif;max-width:860px;margin:2rem auto;padding:0 1rem;color:#1b1f23}
h1{font-size:1.3rem} .rule{background:#f3f6fa;border-left:4px solid #5b8def;padding:.6rem 1rem;margin:1rem 0}
.card{border:1px solid #d0d7de;border-radius:6px;padding:.8rem 1rem;margin:1rem 0}
.card.done{border-color:#2da44e}.claim{font-weight:600;margin:.2rem 0 .5rem}.fam{color:#57606a;font-size:.8rem}
pre{white-space:pre-wrap;background:#f6f8fa;padding:.6rem;border-radius:4px;font-size:.82rem;overflow-x:auto}
label{margin-right:1.2rem;cursor:pointer} textarea{width:100%;margin-top:.5rem;font:inherit}
#bar{position:sticky;top:0;background:#fff;padding:.5rem 0;border-bottom:1px solid #d0d7de;display:flex;gap:1rem;align-items:center}
button{font:inherit;padding:.3rem .8rem}
</style></head><body>
<h1>{{TITLE}}</h1>
<div class="rule">For each finding, say <b>yes</b> if a person who runs the business would act on it: it names something specific that changed, is unusually large or is wrong, and someone can do something about it. Say <b>no</b> if it only restates a count, describes the data's own state, or is too vague to act on. <b>Skip</b> if you cannot tell (it is not scored). "Proof" shows what the finding was read from. {{N}} findings here; {{ALREADY}} more are labelled already, which makes {{TOTAL}}.</div>
<div id="bar"><span id="count"></span><button id="save">Download labels.csv</button><span>Answers are kept in this browser as you go.</span></div>
<div id="list"></div>
<script id="items" type="application/json">{{ITEMS}}</script>
<script>
const items = JSON.parse(document.getElementById("items").textContent);
const columns = {{COLUMNS}};
const key = "findings-labels:" + items.map(i => i.claim).join("|").length;
const state = JSON.parse(localStorage.getItem(key) || "{}");
const list = document.getElementById("list");
function refresh() {
  const n = items.filter(i => ["yes","no"].includes((state[i.id]||{}).useful)).length;
  document.getElementById("count").textContent = n + " of " + items.length + " labelled";
  localStorage.setItem(key, JSON.stringify(state));
  items.forEach(i => document.getElementById("c"+i.id).classList.toggle("done", ["yes","no","skip"].includes((state[i.id]||{}).useful)));
}
items.forEach(i => {
  const c = document.createElement("div"); c.className = "card"; c.id = "c"+i.id;
  const esc = s => s.replace(/[&<>]/g, ch => ({"&":"&amp;","<":"&lt;",">":"&gt;"}[ch]));
  c.innerHTML = '<div class="fam">#'+i.id+' · '+esc(i.family)+' · '+esc(i.kind)+'</div><div class="claim">'+esc(i.claim)+'</div>'+
    '<details><summary>Proof</summary><pre>'+esc(i.proof)+'</pre></details>'+
    ["yes","no","skip"].map(v => '<label><input type="radio" name="u'+i.id+'" value="'+v+'"> '+v+'</label>').join("")+
    '<textarea rows="1" placeholder="note (optional)"></textarea>';
  const s = state[i.id] || {};
  c.querySelectorAll("input").forEach(r => { r.checked = r.value === s.useful; r.onchange = () => { (state[i.id] = state[i.id]||{}).useful = r.value; refresh(); }; });
  const t = c.querySelector("textarea"); t.value = s.note || ""; t.oninput = () => { (state[i.id] = state[i.id]||{}).note = t.value; refresh(); };
  list.appendChild(c);
});
const cell = v => '"' + String(v).replace(/"/g, '""') + '"';
document.getElementById("save").onclick = () => {
  const rows = [columns.map(cell).join(",")].concat(items.map(i => {
    const s = state[i.id] || {};
    const v = {id:i.id, family:i.family, claim:i.claim, proof:i.proof, useful:s.useful==="skip"?"":(s.useful||""), note:s.note||""};
    return columns.map(k => cell(v[k])).join(",");
  }));
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([rows.join("\n")+"\n"], {type:"text/csv"})); a.download = "labels.csv"; a.click();
};
refresh();
</script></body></html>
`

// worklistCommand writes the worklist of the committed Acme recordings into dir.
func worklistCommand(p paths, dir, also string) int {
	recs, err := score.LoadDir(filepath.Join(p.testdata, "acme"))
	if err != nil || recs["anchor"].Name == "" {
		fmt.Fprintln(os.Stderr, "the worklist needs the Acme recordings (scripts/findings-record.sh):", err)
		return 1
	}
	var labels Labels
	if raw, err := os.ReadFile(p.labels()); err == nil {
		if err := json.Unmarshal(raw, &labels); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", p.labels(), err)
			return 1
		}
	}
	labelled := map[string]bool{}
	for _, l := range labels.Labels {
		labelled[l.Text] = true
	}
	extra := map[string]score.Recording{}
	for _, d := range strings.FieldsFunc(also, func(r rune) bool { return r == ',' }) {
		more, err := score.LoadDir(d)
		if err != nil || len(more) == 0 {
			fmt.Fprintf(os.Stderr, "no recordings in %s: %v\n", d, err)
			return 1
		}
		for name, r := range more {
			extra[filepath.Base(d)+"/"+name] = r
		}
	}
	items, err := worklist(recs, extra, labelled, max(minLabels-len(labels.Labels), 0))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := writeWorklist(dir, items, len(labels.Labels)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("%d findings to label (%d labelled already), in %s\n", len(items), len(labels.Labels), dir)
	return 0
}

// applyCommand reads a filled worklist CSV into the labels file.
func applyCommand(p paths, file, rater string) int {
	f, err := os.Open(file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer f.Close()
	added, skipped, err := applyLabels(p, f, rater)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("%d labels added, %d left blank or skipped, in %s\n", added, skipped, p.labels())
	return 0
}
