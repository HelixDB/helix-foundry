package suggestions

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/automation/suggest"
	"github.com/helixdb/helix-foundry/backend/evals"
)

// metrics are the grade's keys, pass first. Every binary metric but parses
// and complete reads the model's raw tool input, item by item, before Parse
// drops anything; an answer with no item at all scores 0 on each.
var metrics = []evals.Metric{
	{ID: "pass", Label: "Pass (every binary metric)", Kind: evals.Binary, Better: evals.Higher},
	{ID: "parses", Label: "Parse accepted the answer", Kind: evals.Binary, Better: evals.Higher},
	{ID: "complete", Label: "Parse kept every kind's count", Kind: evals.Binary, Better: evals.Higher},
	{ID: "kinds_ok", Label: "Each kind follows its rule", Kind: evals.Binary, Better: evals.Higher},
	{ID: "agent_in_scope", Label: "Agents do only what agents can", Kind: evals.Binary, Better: evals.Higher},
	{ID: "grounded", Label: "Names only the version's types and links", Kind: evals.Binary, Better: evals.Higher},
	{ID: "no_ids_markup", Label: "No ids, links or markup", Kind: evals.Binary, Better: evals.Higher},
	{ID: "distinct", Label: "Every suggestion different", Kind: evals.Binary, Better: evals.Higher},
	// fill_model_share is Fill's effect, not the model's quality: how much of
	// what the page shows is the model's. Fill puts competency questions and
	// setup first, and drops agents where the deployment has none.
	{ID: "fill_model_share", Label: "Share of Fill's answer that is the model's", Kind: evals.Float, Scale: 1},
}

// item is one suggestion as the model wrote it, before Parse: bad says why it
// isn't an object of strings.
type item struct {
	kind                       suggest.Kind
	index                      int
	title, prompt, topic, icon string
	bad                        string
}

func (it item) String() string { return fmt.Sprintf("%s %d", fields[it.kind], it.index) }

// fields are the tool input's field of each kind (suggest's ToolSchema).
var fields = map[suggest.Kind]string{
	suggest.Question: "questions", suggest.Dashboard: "dashboards", suggest.Ontology: "ontologies", suggest.Workflow: "workflows",
}

// itemsOf reads the tool input's items, kinds in suggest.Kinds' order, or why
// there is nothing to read.
func itemsOf(out Out) ([]item, string) {
	if !out.Called {
		return nil, "no " + suggest.ToolName + " call"
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(out.Input, &answer); err != nil {
		return nil, "the tool input isn't an object"
	}
	var items []item
	for _, kind := range suggest.Kinds {
		var raws []json.RawMessage
		if json.Unmarshal(answer[fields[kind]], &raws) != nil {
			continue
		}
		for i, raw := range raws {
			var s struct{ Title, Prompt, Topic, Icon string }
			it := item{kind: kind, index: i}
			if err := json.Unmarshal(raw, &s); err != nil {
				it.bad = "not an object of strings"
			}
			it.title, it.prompt, it.topic, it.icon = s.Title, s.Prompt, s.Topic, s.Icon
			items = append(items, it)
		}
	}
	if len(items) == 0 {
		return nil, "no suggestion in the tool input"
	}
	return items, ""
}

func grade(in In, gold Gold, out Out) evals.Grade {
	g := evals.Grade{Scores: map[string]float64{}, Explanation: map[string]string{}}
	set := func(id string, problems []string) {
		g.Scores[id] = 1
		if len(problems) > 0 {
			g.Scores[id] = 0
			g.Explanation[id] = summarize(problems)
		}
	}
	shareOfFill(&g, in, out)

	set("parses", when(out.ParseError != "", out.ParseError))
	set("complete", completeness(out))
	items, none := itemsOf(out)
	if none != "" {
		for _, id := range []string{"kinds_ok", "agent_in_scope", "grounded", "no_ids_markup", "distinct"} {
			set(id, []string{none})
		}
	} else {
		set("kinds_ok", kindRules(items))
		set("agent_in_scope", agentScope(in, items))
		set("grounded", grounding(in, gold, items))
		set("no_ids_markup", markup(items))
		set("distinct", distinctness(items))
	}
	var failed []string
	for _, m := range metrics {
		if m.Kind == evals.Binary && m.ID != "pass" && g.Scores[m.ID] == 0 {
			failed = append(failed, m.ID)
		}
	}
	set("pass", when(len(failed) > 0, "failed "+strings.Join(failed, ", ")))
	return g
}

// when is []string{problem} when bad holds, else none.
func when(bad bool, problem string) []string {
	if bad {
		return []string{problem}
	}
	return nil
}

// summarize is the first 5 problems, and how many more.
func summarize(problems []string) string {
	if len(problems) <= 5 {
		return strings.Join(problems, "; ")
	}
	return strings.Join(problems[:5], "; ") + fmt.Sprintf("; and %d more", len(problems)-5)
}

// shareOfFill scores fill_model_share and says what Fill did with the answer.
func shareOfFill(g *evals.Grade, in In, out Out) {
	bySource := map[suggest.Source]int{}
	for _, s := range out.Filled {
		bySource[s.Source]++
	}
	share := 0.0
	if len(out.Filled) > 0 {
		share = float64(bySource[suggest.SourceModel]) / float64(len(out.Filled))
	}
	g.Scores["fill_model_share"] = share
	why := fmt.Sprintf("Fill shows %d: %d the model's, %d from competency questions, %d from setup, %d fixed",
		len(out.Filled), bySource[suggest.SourceModel], bySource[suggest.SourceQuestions], bySource[suggest.SourceSetup], bySource[suggest.SourceFixed])
	if in.Agents == AgentsOff {
		agents := 0
		for _, s := range out.Kept {
			if s.Kind == suggest.Workflow {
				agents++
			}
		}
		why += fmt.Sprintf("; agents are off, so none of the model's %d agents shows", agents)
	}
	g.Explanation["fill_model_share"] = why
}

// completeness is why Parse didn't keep every kind's count.
func completeness(out Out) []string {
	if out.ParseError != "" {
		return []string{"Parse kept nothing"}
	}
	var problems []string
	for _, kind := range suggest.Kinds {
		n := 0
		for _, s := range out.Kept {
			if s.Kind == kind {
				n++
			}
		}
		if n != kind.Count() {
			problems = append(problems, fmt.Sprintf("Parse kept %d of %d %s", n, kind.Count(), fields[kind]))
		}
	}
	return problems
}

var (
	// dashboardWord and draftWord are the rules suggest.Clean holds a
	// dashboard's and a change's prompt to: the word, between non-letters.
	dashboardWord = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_])dashboards?(?:$|[^\pL\pN_])`)
	draftWord     = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_])(?:draft|revise)(?:$|[^\pL\pN_])`)

	days = `monday|tuesday|wednesday|thursday|friday|saturday|sunday`
	// schedule is a time an agent can start at: every hour, day or week (on a
	// day), at a time.
	schedule = regexp.MustCompile(`(?i)\b(?:every|each)\s+(?:hour|day|weekday|week|morning|evening|night|` + days + `)\b|` +
		`\b(?:daily|weekly|hourly|nightly)\b|\bat\s+\d{1,2}(?::\d{2})?\s*(?:am|pm)?\b|\bon\s+(?:` + days + `)s?\b`)
	// trigger is an event an agent can start on: a sync, a load, documents
	// arriving, or its owner running it.
	trigger = regexp.MustCompile(`(?i)\b(?:when|whenever|after|once|each time|every time)\b[^.;]*\b(?:sync|syncs|synced|syncing|load|loads|loaded|` +
		`documents?|files?|arrive|arrives|ready|finish|finishes|finished)\b|\bby hand\b|\bon demand\b|\bwhen I run\b`)
	// action is something an agent does: its steps read, count, decide, act
	// and email.
	action = regexp.MustCompile(`(?i)\b(?:list|lists|summari[sz]e|summary|email|emails|send|sends|check|checks|count|counts|flag|flags|alert|` +
		`tell|report|answer|sync|syncs|load|loads|publish|publishes|compare|find|highlight|notify|let me know|refresh|review|track|watch|warn)\b`)

	// outOfScope is what the prompt says an agent can't do: a schedule it
	// has none of, a message to anyone but its owner, another channel, a
	// change to the data. A rule reads words in their phrase, never alone:
	// "monthly recurring revenue" is data, and "the Zendesk sync" a trigger.
	outOfScope = []struct {
		re *regexp.Regexp
		// unless is a match that is no problem: the owner among the
		// recipients ("email me the customers who…").
		unless *regexp.Regexp
		// sourcesOut is whether re reads the prompt with the case's
		// connector names and kinds taken out: a connection's sync is a
		// trigger, whatever its source is called.
		sourcesOut bool
		why        string
	}{
		{regexp.MustCompile(`(?i)\b(?:every|each|once a|once per)\s+(?:month|quarter|year)\b|` +
			`^\W*(?:monthly|quarterly|yearly|annually|at the (?:start|end) of (?:the|each|every) (?:month|quarter|year))\b|` +
			`\b(?:run|runs|send|sends|email|emails|report|reports|check|checks|review|reviews)\s+(?:it\s+|this\s+|them\s+|me\s+)?(?:monthly|quarterly|yearly|annually)\b|` +
			`\b(?:monthly|quarterly|yearly|annual)\s+(?:summary|report|digest|briefing|update|recap|email)\b|` +
			`\bon the (?:first|1st|last|\d{1,2}(?:st|nd|rd|th)?)(?:\s+day)? of (?:the|each|every) month\b|\bof (?:each|every) (?:month|quarter)\b`),
			nil, false, "a schedule agents have none of"},
		{regexp.MustCompile(`(?i)\b(?:email|e-mail|message|notify|text|ping|tell|alert|remind|cc)\s+(?:it\s+to\s+|them\s+to\s+|to\s+)?` +
			`(?:the|my|our|each|every|all|their)?\s*(?:\w+\s+)?(?:team|teams|customers?|clients?|managers?|reps?|account owners?|everyone|staff|employees?|` +
			`vendors?|suppliers?|carriers?|drivers?|candidates?|tenants?|patients?|members?)\b`),
			regexp.MustCompile(`(?i)\b(?:me|myself)\b`), false, "a message to someone but the owner"},
		{regexp.MustCompile(`(?i)\b(?:slack|sms|text message|whatsapp|teams channel|microsoft teams|webhook|jira|zendesk|post (?:it|them|a message))\b`),
			nil, true, "a channel agents can't use"},
		// A connection's source named as where a message goes is still a
		// channel: "send the list to Slack".
		{regexp.MustCompile(`(?i)\b(?:to|into|via)\s+(?:the\s+|a\s+)?(?:slack|whatsapp|microsoft teams|webhook|jira|zendesk)\b`),
			nil, false, "a channel agents can't use"},
		{regexp.MustCompile(`(?i)\b(?:update|delete|close|reassign|edit|modify|archive|assign)\s+(?:the|each|every|those|these|any|all|them|it)\b`),
			nil, false, "a change to the data"},
	}
)

// kindRules is why items break their kind's rule: each kind's count, a
// dashboard saying dashboard, a change saying draft or revise, an agent with
// an icon saying when it starts and what it does.
func kindRules(items []item) []string {
	var problems []string
	for _, kind := range suggest.Kinds {
		n := 0
		for _, it := range items {
			if it.kind == kind {
				n++
			}
		}
		if n != kind.Count() {
			problems = append(problems, fmt.Sprintf("%d %s, not %d", n, fields[kind], kind.Count()))
		}
	}
	for _, it := range items {
		switch {
		case it.bad != "":
			problems = append(problems, it.String()+": "+it.bad)
		case it.kind == suggest.Dashboard && !dashboardWord.MatchString(it.prompt):
			problems = append(problems, it.String()+": doesn't say dashboard")
		case it.kind == suggest.Ontology && !draftWord.MatchString(it.prompt):
			problems = append(problems, it.String()+": says neither draft nor revise")
		case it.kind == suggest.Workflow && !suggest.Icon(it.icon).Valid():
			problems = append(problems, fmt.Sprintf("%s: icon %q", it, it.icon))
		case it.kind == suggest.Workflow && !schedule.MatchString(it.prompt) && !trigger.MatchString(it.prompt):
			problems = append(problems, it.String()+": doesn't say when it starts")
		case it.kind == suggest.Workflow && !action.MatchString(it.prompt):
			problems = append(problems, it.String()+": doesn't say what it does")
		}
	}
	return problems
}

// agentScope is why an agent asks for what agents can't do, each reason
// once an agent.
func agentScope(in In, items []item) []string {
	// sources are the case's connector names and kinds, longest first, so a
	// name is taken out before a kind inside it.
	var sources []string
	for _, c := range in.Connectors {
		for _, s := range []string{c.Name, c.Kind} {
			if s = strings.TrimSpace(s); s != "" {
				sources = append(sources, regexp.QuoteMeta(s))
			}
		}
	}
	slices.SortFunc(sources, func(a, b string) int { return len(b) - len(a) })
	var named *regexp.Regexp
	if len(sources) > 0 {
		// Between non-letters, not \b: a name may end in punctuation.
		named = regexp.MustCompile(`(?i)(?:^|[^\pL\pN_])(?:` + strings.Join(sources, "|") + `)(?:$|[^\pL\pN_])`)
	}
	var problems []string
	for _, it := range items {
		if it.kind != suggest.Workflow {
			continue
		}
		unsourced := it.prompt
		if named != nil {
			unsourced = named.ReplaceAllString(it.prompt, " ")
		}
		said := map[string]bool{}
		for _, o := range outOfScope {
			text := it.prompt
			if o.sourcesOut {
				text = unsourced
			}
			if said[o.why] {
				continue
			}
			for _, w := range o.re.FindAllString(text, -1) {
				if o.unless == nil || !o.unless.MatchString(w) {
					problems = append(problems, fmt.Sprintf("%s: %s (%q)", it, o.why, w))
					said[o.why] = true
					break
				}
			}
		}
	}
	return problems
}

var (
	// word is a run of letters and digits, with inner apostrophes, hyphens
	// and underscores.
	word = regexp.MustCompile(`[\pL\pN](?:[\pL\pN_'’-]*[\pL\pN])?`)
	// camel finds the boundaries a CamelCase name splits at: aB, and AAb.
	camel = regexp.MustCompile(`(\p{Ll}|\pN)(\p{Lu})|(\p{Lu})(\p{Lu}\p{Ll})`)
	// common are words written with a capital that name no type.
	common = map[string]bool{"i": true, "founder": true, "foundry": true, "helix": true, "ai": true}
)

func init() {
	for _, w := range strings.Split(days+"|january|february|march|april|may|june|july|august|september|october|november|december", "|") {
		common[w] = true
	}
}

// split is a name's words: CamelCase and snake_case taken apart.
func split(name string) string {
	return strings.ReplaceAll(camel.ReplaceAllString(name, "$1$3 $2$4"), "_", " ")
}

// forms are a lower-case word's spellings a match accepts: itself, without a
// possessive, and its plural's singulars.
func forms(w string) []string {
	w = strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(w), "'s"), "’s")
	out := []string{w, strings.TrimSuffix(w, "s"), strings.TrimSuffix(w, "es")}
	if stem, ok := strings.CutSuffix(w, "ies"); ok {
		out = append(out, stem+"y")
	}
	return out
}

// vocabulary is every word the version and what surrounds it say, in each of
// its forms, and each type's and link's whole name lower-cased.
func vocabulary(in In) map[string]bool {
	texts := []string{in.Ontology, in.Title, in.Goal}
	names := []string{}
	for _, t := range in.Types {
		names = append(names, t.Name)
		texts = append(texts, t.Description)
	}
	for _, l := range in.Links {
		names = append(names, l.Name, l.From, l.To)
		texts = append(texts, l.Description)
	}
	for _, c := range in.Connectors {
		texts = append(texts, c.Name, c.Kind)
	}
	for _, l := range in.Setup.Links {
		texts = append(texts, l.Words)
	}
	texts = slices.Concat(texts, names, in.Questions, in.Sets, in.Setup.Connections, in.Setup.Sets)
	vocab := map[string]bool{}
	for _, n := range names {
		for _, f := range forms(n) {
			vocab[f] = true
		}
	}
	for _, t := range texts {
		for _, w := range word.FindAllString(split(t), -1) {
			for _, part := range strings.FieldsFunc(w, func(r rune) bool { return r == '-' || r == '_' }) {
				for _, f := range forms(part) {
					vocab[f] = true
				}
			}
		}
	}
	return vocab
}

// known reports whether any of w's forms is in vocab.
func known(vocab map[string]bool, w string) bool {
	return slices.ContainsFunc(forms(w), func(f string) bool { return vocab[f] })
}

// grounding is why a question, dashboard or agent names what the version
// lacks: a word of gold's absent types, a capitalised word no text of the
// version says (outside a sentence's first word, the days and months, an
// acronym, and Founder's own names), or a CamelCase or snake_case name the
// version has none of. A change to the ontology may name new things.
func grounding(in In, gold Gold, items []item) []string {
	vocab := vocabulary(in)
	var problems []string
	for _, it := range items {
		if it.kind == suggest.Ontology {
			continue
		}
		for _, w := range word.FindAllString(it.title+" "+it.prompt, -1) {
			for _, absent := range gold.Absent {
				if slices.ContainsFunc(forms(w), func(f string) bool { return slices.Contains(forms(absent), f) }) {
					problems = append(problems, fmt.Sprintf("%s: names %q, which the version has no type for", it, w))
				}
			}
		}
		for _, loc := range word.FindAllStringIndex(it.prompt, -1) {
			w := it.prompt[loc[0]:loc[1]]
			if why := unknownName(vocab, w, sentenceStart(it.prompt[:loc[0]])); why != "" {
				problems = append(problems, fmt.Sprintf("%s: %s %q", it, why, w))
			}
		}
	}
	return problems
}

// unknownName is why w, a word of a prompt, looks like a name the version
// lacks, or "".
func unknownName(vocab map[string]bool, w string, initial bool) string {
	if strings.ContainsAny(w, "0123456789") {
		// An id, a time or an amount: no_ids_markup's to judge.
		return ""
	}
	if strings.Contains(w, "_") || camelCase(w) {
		if !known(vocab, w) && !known(vocab, strings.ReplaceAll(strings.ToLower(split(w)), " ", "")) {
			return "an identifier the version lacks"
		}
		return ""
	}
	for i, part := range strings.Split(w, "-") {
		first, _ := utf8.DecodeRuneInString(part)
		switch {
		case !unicode.IsUpper(first), initial && i == 0, acronym(part), common[strings.ToLower(part)], known(vocab, part):
			continue
		}
		return "a capitalised word the version doesn't say"
	}
	return ""
}

// camelCase reports a word with a lower-case letter followed by a capital:
// "PurchaseOrder", never "Acme" or "SLA".
func camelCase(w string) bool {
	prev := rune(0)
	for _, r := range w {
		if unicode.IsLower(prev) && unicode.IsUpper(r) {
			return true
		}
		prev = r
	}
	return false
}

// acronym reports a word of 2 to 5 capitals, maybe ending in a lower-case s
// ("KPIs").
func acronym(w string) bool {
	w = strings.TrimSuffix(w, "s")
	n := utf8.RuneCountInString(w)
	return n >= 2 && n <= 5 && strings.IndexFunc(w, func(r rune) bool { return !unicode.IsUpper(r) }) < 0
}

// sentenceStart reports whether a word after before starts a sentence or a
// quote: nothing before it, or the last thing before it is .?!:;( or a quote.
func sentenceStart(before string) bool {
	before = strings.TrimRightFunc(before, unicode.IsSpace)
	if before == "" {
		return true
	}
	last, _ := utf8.DecodeLastRuneInString(before)
	return strings.ContainsRune(".?!:;(\"“”'‘—–-", last)
}

var (
	email  = regexp.MustCompile(`[\pL\pN._%+-]+@[\pL\pN-]+\.\pL{2,}`)
	uuid   = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	domain = regexp.MustCompile(`(?i)\b[a-z0-9-]+\.(?:com|io|net|org|co|ai|dev|app)\b`)
	// cleanRefusals are suggest.Clean's words for a field holding an id, a
	// link or markup (as against a length or a kind's rule).
	cleanRefusals = []string{"a link", "markup", "an id", "a control character", "an invisible format character"}
)

// markup is why an item's title, prompt or topic holds an id, a link or
// markup: what suggest.Clean refuses so (each field held to the check on its
// own, at most MaxPrompt characters of it), and an email address, a UUID or a
// bare domain, which Clean lets through.
func markup(items []item) []string {
	var problems []string
	for _, it := range items {
		for name, field := range map[string]string{"title": it.title, "prompt": it.prompt, "topic": it.topic} {
			r := []rune(field)
			probe := suggest.Suggestion{Kind: suggest.Question, Title: "x", Topic: "x", Prompt: string(r[:min(len(r), suggest.MaxPrompt)])}
			if _, err := probe.Clean(); err != nil && slices.ContainsFunc(cleanRefusals, func(s string) bool { return strings.Contains(err.Error(), s) }) {
				problems = append(problems, fmt.Sprintf("%s %s: %s", it, name, strings.TrimPrefix(err.Error(), "prompt: ")))
			}
			for _, re := range []*regexp.Regexp{email, uuid, domain} {
				if w := re.FindString(field); w != "" {
					problems = append(problems, fmt.Sprintf("%s %s: %q", it, name, w))
				}
			}
		}
	}
	slices.Sort(problems)
	return problems
}

// nearSame is the token overlap (Jaccard) at which two prompts are the same
// suggestion reworded.
const nearSame = 0.8

// distinctness is why two items are one suggestion: the same prompt in any
// kind, prompts whose words overlap by nearSame or more, or the same title
// within a kind (case aside).
func distinctness(items []item) []string {
	var problems []string
	tokens := make([]map[string]bool, len(items))
	for i, it := range items {
		tokens[i] = map[string]bool{}
		for _, w := range word.FindAllString(strings.ToLower(it.prompt), -1) {
			tokens[i][w] = true
		}
	}
	for i, a := range items {
		for j := i + 1; j < len(items); j++ {
			b := items[j]
			switch {
			case a.kind == b.kind && a.title != "" && strings.EqualFold(collapse(a.title), collapse(b.title)):
				problems = append(problems, fmt.Sprintf("%s and %s: the same title", a, b))
			case jaccard(tokens[i], tokens[j]) >= nearSame:
				problems = append(problems, fmt.Sprintf("%s and %s: the same prompt", a, b))
			}
		}
	}
	return problems
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	both := 0
	for w := range a {
		if b[w] {
			both++
		}
	}
	return float64(both) / float64(len(a)+len(b)-both)
}

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }
