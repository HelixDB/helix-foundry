package ontologyagent

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// subgraphs.go reads which subgraph each part of a version belongs to: the
// Go port of the ontology agent's homing (contract 4.47.0; the engine's
// crates/schema/src/subgraph.rs Frame and crates/mapping/src/subgraph.rs
// Mappings::homes), as the site's src/web/areas/ontology/subgraphs.ts ports
// it too. All three are held to the engine's case table,
// testdata/subgraph_cases.json. Only types, relations, rules and constraints
// name their subgraph; a link, a mapping and an extraction route belong
// where they write, which no file says.
//
// A reload of a subgraph pins what that subgraph's mappings read, a remap
// re-reads its routes' documents, and a grant of a subgraph holds its
// tables and sets: each reads the members here, never the files again.

// SubgraphMember is what one subgraph of a version holds, every list sorted
// and each entry once.
type SubgraphMember struct {
	// Name is the subgraph's name; Uses the subgraphs it lists in `uses`.
	Name string
	Uses []string
	// Types are the types whose `subgraph` is Name.
	Types []string
	// Mappings are the `[mappings.<name>]` that write into it, and Sources
	// the source ids they read. A nested mapping reads its parent's source,
	// wherever the parent belongs.
	Mappings []string
	Sources  []string
	// Routes are the `[extractions.<name>]` routes that write into it, and
	// Sets the document set ids they name; AllSets is set when one of them
	// reads every set (`documents = "all"`).
	Routes  []string
	Sets    []string
	AllSets bool
}

// SubgraphMembers is a version's subgraphs, read by ReadSubgraphMembers.
// It is immutable: every accessor returns a copy, so one value may be
// cached and shared.
type SubgraphMembers struct {
	members []SubgraphMember // in name order
	mapped  []string         // every source id a mapping reads
}

// SubgraphFinding is one reason a version's subgraphs don't read: the
// boundary it breaks and the item it is about ("" for the declaration as a
// whole), as the engine reports it (revise_result.json $defs/Boundary).
type SubgraphFinding struct {
	Boundary ReviseBoundary
	ItemID   string
}

// SubgraphsRefusedError is a version whose subgraphs the engine would
// refuse: its findings in the engine's order, the first 100 and then one
// BoundaryMore. A stored version never is one, since the engine checked it;
// a reader that meets one reads none of its subgraphs.
type SubgraphsRefusedError struct {
	Findings []SubgraphFinding
}

func (e *SubgraphsRefusedError) Error() string {
	words := make([]string, 0, min(len(e.Findings), 3))
	for _, f := range e.Findings[:min(len(e.Findings), 3)] {
		words = append(words, cmp.Or(f.ItemID, "the ontology")+": "+string(f.Boundary))
	}
	more := ""
	if n := len(e.Findings) - len(words); n > 0 {
		more = fmt.Sprintf(" and %d more", n)
	}
	return "the version's subgraphs don't read: " + strings.Join(words, ", ") + more
}

// ReadSubgraphMembers reads which subgraph each type, mapping and route of
// def belongs to. A version that declares no subgraphs is whole: nil, nil.
// One whose files don't parse, whose declaration or crossings the engine
// would refuse (a *SubgraphsRefusedError), or one of whose routes names its
// documents in another shape than "all" or a non-empty list of set ids is
// an error.
//
// A mapping belongs to the one subgraph it fills (a binding that sets
// props, or a link it states), else to the one it creates in; a route to
// the one subgraph it creates, fills or states a link in. One that writes
// nothing belongs to none: its source, or its sets, are no subgraph's.
//
//	members, _ := ReadSubgraphMembers(Definition{
//		OntologyTOML: `
//	[subgraphs.billing]
//	description = "Invoices."
//	[types.Invoice]
//	subgraph = "billing"
//	`,
//		MappingsTOML: `
//	[mappings.invoices]
//	source = "src_1"
//	[mappings.invoices.bind.invoice]
//	type = "Invoice"
//	props = { total = "total" }
//	`,
//	})
//	members.Members()[0].Sources // ["src_1"]
func ReadSubgraphMembers(def Definition) (*SubgraphMembers, error) {
	var ontology, mappings map[string]any
	if _, err := toml.Decode(def.OntologyTOML, &ontology); err != nil {
		return nil, fmt.Errorf("read ontology: %w", err)
	}
	if _, err := toml.Decode(def.MappingsTOML, &mappings); err != nil {
		return nil, fmt.Errorf("read mappings: %w", err)
	}
	doc := readSubgraphDoc(ontology, mappings)
	if len(doc.declared) == 0 {
		if found := doc.stray(); len(found) > 0 {
			return nil, &SubgraphsRefusedError{Findings: listedFindings(found)}
		}
		return nil, nil
	}
	if found := doc.structure(); len(found) > 0 {
		return nil, &SubgraphsRefusedError{Findings: listedFindings(found)}
	}
	cut := doc.cut()
	if found := cut.crossings(); len(found) > 0 {
		return nil, &SubgraphsRefusedError{Findings: listedFindings(found)}
	}
	return cut.members()
}

// Members is every subgraph, in name order.
func (m *SubgraphMembers) Members() []SubgraphMember {
	out := make([]SubgraphMember, len(m.members))
	for i, member := range m.members {
		out[i] = member.clone()
	}
	return out
}

// Member is subgraph name, and whether the version declares it.
func (m *SubgraphMembers) Member(name string) (SubgraphMember, bool) {
	i := slices.IndexFunc(m.members, func(member SubgraphMember) bool { return member.Name == name })
	if i < 0 {
		return SubgraphMember{}, false
	}
	return m.members[i].clone(), true
}

// Closure is names with every subgraph they reach through `uses` and every
// subgraph that reaches one of them, each followed through any number of
// `uses`, sorted: what a change inside names may touch. A name the version
// doesn't declare is left out.
//
//	// core is used by billing, which usage uses; ops stands apart.
//	members.Closure([]string{"billing"}) // ["billing", "core", "usage"]
func (m *SubgraphMembers) Closure(names []string) []string {
	usedBy := map[string][]string{}
	for _, member := range m.members {
		for _, used := range member.Uses {
			usedBy[used] = append(usedBy[used], member.Name)
		}
	}
	uses := func(name string) []string {
		member, _ := m.Member(name)
		return member.Uses
	}
	out := map[string]bool{}
	for _, step := range []func(string) []string{uses, func(name string) []string { return usedBy[name] }} {
		seen := map[string]bool{}
		todo := slices.DeleteFunc(slices.Clone(names), func(name string) bool {
			_, ok := m.Member(name)
			return !ok
		})
		for len(todo) > 0 {
			at := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			if seen[at] {
				continue
			}
			seen[at], out[at] = true, true
			todo = append(todo, step(at)...)
		}
	}
	return slices.Sorted(maps.Keys(out))
}

// MappedSources is every source id the version's mappings read, sorted:
// those of mappings that belong to no subgraph too.
func (m *SubgraphMembers) MappedSources() []string { return slices.Clone(m.mapped) }

// WithoutSubgraphs is ontologyTOML with its subgraphs taken out, the Go port
// of the engine's schema::without_subgraphs: the `subgraphs` table and the
// `subgraph` key of every type, relation, rule and constraint. What is left
// is the version whole, which the engine reads as it read a version before
// subgraphs (no index, no route, no scope record) and whose digests are the
// split one's, since membership is no part of them. A file that names no
// subgraph is returned as it is; one that doesn't parse is an error.
//
// A reader holding part of a load whose subgraph grants tell it of none of
// the version's subgraphs (the API's granteeSubgraphs) is given the version
// so, by the API's reads and by the ask worker, so that nothing the engine
// shows it names one.
//
//	whole, _ := WithoutSubgraphs(`
//	[subgraphs.billing]
//	description = "Invoices."
//	[types.Invoice]
//	subgraph = "billing"
//	description = "A bill."
//	`)
//	// whole holds [types.Invoice] with its description, and no subgraph.
func WithoutSubgraphs(ontologyTOML string) (string, error) {
	var file tomlTable
	if _, err := toml.Decode(ontologyTOML, &file); err != nil {
		return "", fmt.Errorf("read ontology: %w", err)
	}
	_, split := file["subgraphs"]
	delete(file, "subgraphs")
	for _, items := range []string{"types", "relations", "rules", "constraints"} {
		for _, item := range tablesOf(file[items]) {
			if _, homed := item["subgraph"]; homed {
				split = true
				delete(item, "subgraph")
			}
		}
	}
	if !split {
		return ontologyTOML, nil
	}
	var out strings.Builder
	if err := toml.NewEncoder(&out).Encode(file); err != nil {
		return "", fmt.Errorf("write ontology: %w", err)
	}
	return out.String(), nil
}

func (s SubgraphMember) clone() SubgraphMember {
	s.Uses, s.Types, s.Mappings = slices.Clone(s.Uses), slices.Clone(s.Types), slices.Clone(s.Mappings)
	s.Sources, s.Routes, s.Sets = slices.Clone(s.Sources), slices.Clone(s.Routes), slices.Clone(s.Sets)
	return s
}

// ---------------------------------------------------------------- Reading
//
// The files are read as the site reads them: what isn't a table counts as
// no item, and a value of the wrong kind as none, since only the agent
// judges a file's shape.

type tomlTable = map[string]any

// subgraphDoc is what the checks read of ontology.toml and mappings.toml.
type subgraphDoc struct {
	// declared are the `[subgraphs.*]` entries; one that isn't a table
	// reads as an empty one.
	declared                               map[string]tomlTable
	types, links, relations, rules, consts map[string]tomlTable
	mappings, extractions, enrichments     map[string]tomlTable
}

func readSubgraphDoc(ontology, mappings tomlTable) subgraphDoc {
	declared := map[string]tomlTable{}
	if all, ok := ontology["subgraphs"].(tomlTable); ok {
		for name, value := range all {
			table, _ := value.(tomlTable)
			declared[name] = table
		}
	}
	return subgraphDoc{
		declared:    declared,
		types:       tablesOf(ontology["types"]),
		links:       tablesOf(ontology["links"]),
		relations:   tablesOf(ontology["relations"]),
		rules:       tablesOf(ontology["rules"]),
		consts:      tablesOf(ontology["constraints"]),
		mappings:    tablesOf(mappings["mappings"]),
		extractions: tablesOf(mappings["extractions"]),
		enrichments: tablesOf(mappings["enrichments"]),
	}
}

// tablesOf is a table's sub-tables by name.
func tablesOf(v any) map[string]tomlTable {
	out := map[string]tomlTable{}
	table, _ := v.(tomlTable)
	for name, value := range table {
		if sub, ok := value.(tomlTable); ok {
			out[name] = sub
		}
	}
	return out
}

// listOf is an array's values: the TOML reader makes an array of tables
// []map[string]any and any other []any.
func listOf(v any) []any {
	switch list := v.(type) {
	case []any:
		return list
	case []tomlTable:
		out := make([]any, len(list))
		for i, t := range list {
			out[i] = t
		}
		return out
	}
	return nil
}

func textOf(v any) string {
	s, _ := v.(string)
	return s
}

// textsOf is an array's strings, in order.
func textsOf(v any) []string {
	var out []string
	for _, item := range listOf(v) {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// sortedSet is list sorted, each once.
func sortedSet(list []string) []string { return slices.Compact(slices.Sorted(slices.Values(list))) }

func sortedNames[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

// kinds are the items that name their subgraph, with the word an item id
// uses for each.
var homedKinds = []struct {
	what  string
	items func(subgraphDoc) map[string]tomlTable
}{
	{"type", func(d subgraphDoc) map[string]tomlTable { return d.types }},
	{"relation", func(d subgraphDoc) map[string]tomlTable { return d.relations }},
	{"rule", func(d subgraphDoc) map[string]tomlTable { return d.rules }},
	{"constraint", func(d subgraphDoc) map[string]tomlTable { return d.consts }},
}

// stray is a whole file's `subgraph` keys, each refused: it declares no
// subgraph for them to name.
func (d subgraphDoc) stray() []SubgraphFinding {
	var found []SubgraphFinding
	for _, kind := range homedKinds {
		items := kind.items(d)
		for _, name := range sortedNames(items) {
			if _, ok := items[name]["subgraph"].(string); ok {
				found = append(found, SubgraphFinding{BoundarySubgraphWithoutSubgraphs, kind.what + "." + name})
			}
		}
	}
	return found
}

// structure is the declaration's own errors (the engine's pass 1): names,
// how many, descriptions, `uses`, `exports`, and each item's `subgraph`.
func (d subgraphDoc) structure() []SubgraphFinding {
	var found []SubgraphFinding
	all := sortedNames(d.declared)
	valid := map[string]tomlTable{}
	for _, name := range all {
		if model.ValidSubgraphName(name) {
			valid[name] = d.declared[name]
		}
	}
	if len(all) > model.MaxSubgraphs {
		found = append(found, SubgraphFinding{BoundaryTooManySubgraphs, ""})
	}
	usesOf := func(s string) []string { return sortedSet(textsOf(valid[s]["uses"])) }
	for _, s := range all {
		if _, ok := valid[s]; !ok {
			found = append(found, SubgraphFinding{BoundarySubgraphName, "subgraph." + s})
		}
	}
	for _, s := range sortedNames(valid) {
		item, table := "subgraph."+s, valid[s]
		switch bytes := len(strings.TrimSpace(textOf(table["description"]))); {
		case bytes == 0:
			found = append(found, SubgraphFinding{BoundarySubgraphDescriptionEmpty, item})
		case bytes > maxSubgraphDescriptionBytes:
			found = append(found, SubgraphFinding{BoundarySubgraphDescriptionTooLong, item})
		}
		for _, use := range usesOf(s) {
			if use == s {
				found = append(found, SubgraphFinding{BoundaryUsesItself, item})
			} else if _, ok := valid[use]; !ok {
				found = append(found, SubgraphFinding{BoundaryUnknownUse, item})
			}
		}
		for _, name := range sortedSet(textsOf(table["exports"])) {
			ty, ok := d.types[name]
			if !ok {
				found = append(found, SubgraphFinding{BoundaryExportNotType, item})
				continue
			}
			// A type whose own home is missing or undeclared has its own error.
			if other := textOf(ty["subgraph"]); other != s {
				if _, ok := valid[other]; ok {
					found = append(found, SubgraphFinding{BoundaryExportElsewhere, item})
				}
			}
		}
	}
	// The first loop of `uses`, walked by name from each subgraph in turn.
	loops := func(start string) bool {
		seen := map[string]bool{}
		var walk func(at string) bool
		walk = func(at string) bool {
			for _, next := range usesOf(at) {
				if next == at { // its own error
					continue
				}
				if next == start {
					return true
				}
				if _, ok := valid[next]; !ok || seen[next] {
					continue
				}
				seen[next] = true
				if walk(next) {
					return true
				}
			}
			return false
		}
		return walk(start)
	}
	if i := slices.IndexFunc(sortedNames(valid), loops); i >= 0 {
		found = append(found, SubgraphFinding{BoundaryUsesCycle, "subgraph." + sortedNames(valid)[i]})
	}
	for _, kind := range homedKinds {
		items := kind.items(d)
		for _, name := range sortedNames(items) {
			home, ok := items[name]["subgraph"].(string)
			if !ok {
				found = append(found, SubgraphFinding{BoundaryNoSubgraph, kind.what + "." + name})
			} else if _, ok := valid[home]; !ok {
				found = append(found, SubgraphFinding{BoundaryUnknownSubgraph, kind.what + "." + name})
			}
		}
	}
	return found
}

// maxSubgraphDescriptionBytes bounds a subgraph's description, trimmed.
const maxSubgraphDescriptionBytes = 240

// ---------------------------------------------------------------- The cut

// subgraphCut is a declaration with no structural error: every type,
// relation, rule and constraint homed in a declared subgraph.
type subgraphCut struct {
	doc       subgraphDoc
	names     []string                   // the subgraphs, in name order
	uses      map[string]map[string]bool // direct uses, itself left out
	exported  map[string]map[string]bool
	types     map[string]string
	relations map[string]string
	rules     map[string]string
	consts    map[string]string
}

func (d subgraphDoc) cut() subgraphCut {
	homes := func(items map[string]tomlTable) map[string]string {
		out := map[string]string{}
		for name, item := range items {
			out[name] = textOf(item["subgraph"])
		}
		return out
	}
	c := subgraphCut{
		doc: d, names: sortedNames(d.declared),
		uses: map[string]map[string]bool{}, exported: map[string]map[string]bool{},
		types: homes(d.types), relations: homes(d.relations), rules: homes(d.rules), consts: homes(d.consts),
	}
	for name, table := range d.declared {
		c.uses[name], c.exported[name] = map[string]bool{}, map[string]bool{}
		for _, used := range textsOf(table["uses"]) {
			if used != name {
				c.uses[name][used] = true
			}
		}
		for _, ty := range textsOf(table["exports"]) {
			c.exported[name][ty] = true
		}
	}
	return c
}

func (c subgraphCut) using(s, other string) bool { return c.uses[s][other] }

// typeHidden is whether subgraph s can't see type ty: it is another's,
// which s doesn't use or which doesn't export it. A type with no home is
// hidden from no one (it has its own error).
func (c subgraphCut) typeHidden(s, ty string) bool {
	home, ok := c.types[ty]
	if !ok || home == s {
		return false
	}
	return !c.using(s, home) || !c.exported[home][ty]
}

// linkHome is where a link lives: where both its ends do, else at the end
// whose subgraph uses the other's; "" when neither does.
func (c subgraphCut) linkHome(link string) string {
	t := c.doc.links[link]
	from, okFrom := c.types[textOf(t["from"])]
	to, okTo := c.types[textOf(t["to"])]
	switch {
	case !okFrom || !okTo:
		return ""
	case from == to || c.using(from, to):
		return from
	case c.using(to, from):
		return to
	}
	return ""
}

// linkHidden is whether a rule or chain of s can't read a link: its own,
// or one of a subgraph it uses whose ends it sees.
func (c subgraphCut) linkHidden(s, link string) bool {
	home := c.linkHome(link)
	if home == "" || home == s {
		return false
	}
	t := c.doc.links[link]
	return !c.using(s, home) || c.typeHidden(s, textOf(t["from"])) || c.typeHidden(s, textOf(t["to"]))
}

// relationHidden is whether s can't read a relation: its own, or one of a
// subgraph it uses when it reads every link that implies it.
func (c subgraphCut) relationHidden(s, relation string) bool {
	home, ok := c.relations[relation]
	if !ok || home == s {
		return false
	}
	if !c.using(s, home) {
		return true
	}
	return slices.ContainsFunc(sortedNames(c.doc.links), func(link string) bool {
		return slices.Contains(textsOf(c.doc.links[link]["implies"]), relation) && c.linkHidden(s, link)
	})
}

// subgraphWrite is one write of a mapping or route into a subgraph.
type subgraphWrite struct{ subgraph, binding, ty string }

// mappingWrites are a mapping's bindings that fill (set props), those that
// only create, those that only look up, and the links it states.
func (c subgraphCut) mappingWrites(m tomlTable) (fills, creates, lookups, links []subgraphWrite) {
	bind := tablesOf(m["bind"])
	for _, binding := range sortedNames(bind) {
		b := bind[binding]
		ty := textOf(b["type"])
		home, ok := c.types[ty]
		if !ok {
			continue
		}
		props, _ := b["props"].(tomlTable)
		switch {
		case len(props) > 0:
			fills = append(fills, subgraphWrite{home, binding, ty})
		case b["missing"] == "create":
			creates = append(creates, subgraphWrite{home, binding, ty})
		default:
			lookups = append(lookups, subgraphWrite{home, binding, ty})
		}
	}
	var stated []string
	for _, spec := range listOf(m["links"]) {
		if t, ok := spec.(tomlTable); ok {
			stated = append(stated, textOf(t["link"]))
		}
	}
	for _, link := range sortedSet(stated) {
		if home := c.linkHome(link); home != "" {
			links = append(links, subgraphWrite{subgraph: home})
		}
	}
	return fills, creates, lookups, links
}

func subgraphsOf(writes ...[]subgraphWrite) []string {
	var out []string
	for _, list := range writes {
		for _, w := range list {
			out = append(out, w.subgraph)
		}
	}
	return sortedSet(out)
}

// mappingHome is the one subgraph a mapping fills, else the one it creates
// in; "" when it writes nothing or into two.
func (c subgraphCut) mappingHome(m tomlTable) string {
	fills, creates, _, links := c.mappingWrites(m)
	filled, created := subgraphsOf(fills, links), subgraphsOf(creates)
	switch {
	case len(filled) == 1:
		return filled[0]
	case len(filled) == 0 && len(created) == 1:
		return created[0]
	}
	return ""
}

// routeWrites are the types a route may create, those it only fills, those
// it only resolves, and the links it lists.
func (c subgraphCut) routeWrites(r tomlTable) (writes []subgraphWrite, resolves []string) {
	types := tablesOf(r["types"])
	var fills, creates []subgraphWrite
	for _, ty := range sortedNames(types) {
		t := types[ty]
		home, ok := c.types[ty]
		if !ok {
			continue
		}
		switch {
		case t["create"] == true:
			creates = append(creates, subgraphWrite{subgraph: home, ty: ty})
		case len(textsOf(t["props"])) > 0:
			fills = append(fills, subgraphWrite{subgraph: home, ty: ty})
		default:
			resolves = append(resolves, ty)
		}
	}
	var links []subgraphWrite
	for _, link := range sortedSet(textsOf(r["links"])) {
		if home := c.linkHome(link); home != "" {
			links = append(links, subgraphWrite{subgraph: home})
		}
	}
	return slices.Concat(fills, creates, links), resolves
}

func (c subgraphCut) routeHome(r tomlTable) string {
	writes, _ := c.routeWrites(r)
	if homes := subgraphsOf(writes); len(homes) == 1 {
		return homes[0]
	}
	return ""
}

// crossings is what the cut's links, chains, rules, mappings, routes and
// enrichment do that the subgraphs' `uses` and `exports` don't allow (the
// engine's pass 2). An item with no home is skipped: its own error says why.
func (c subgraphCut) crossings() []SubgraphFinding {
	var found []SubgraphFinding
	add := func(boundary ReviseBoundary, item string) {
		found = append(found, SubgraphFinding{boundary, item})
	}
	d := c.doc
	// Every step of a chain is readable from its owner's home.
	chain := func(item, home string, t tomlTable) {
		var steps []string
		for _, step := range listOf(t["chain"]) {
			steps = append(steps, textsOf(step)...)
		}
		seen := map[string]bool{}
		for _, step := range steps {
			if seen[step] {
				continue
			}
			seen[step] = true
			_, isLink := d.links[step]
			if (isLink && c.linkHidden(home, step)) || (!isLink && c.relationHidden(home, step)) {
				add(BoundaryChainStepHidden, item)
			}
		}
	}
	for _, link := range sortedNames(d.links) {
		t, item := d.links[link], "link."+link
		from, to := textOf(t["from"]), textOf(t["to"])
		fromHome, okFrom := c.types[from]
		toHome, okTo := c.types[to]
		if !okFrom || !okTo {
			continue
		}
		home := c.linkHome(link)
		if home == "" {
			add(BoundaryLinkUnbridged, item)
			continue
		}
		// A bridge's far end is exported by its subgraph.
		far, other := to, toHome
		if home != fromHome {
			far, other = from, fromHome
		}
		if other != home && !c.exported[other][far] {
			add(BoundaryEndNotExported, item)
		}
		for _, relation := range sortedSet(textsOf(t["implies"])) {
			if other, ok := c.relations[relation]; ok && other != home {
				add(BoundaryImpliesAcross, item)
			}
		}
		chain(item, home, t)
	}
	for _, relation := range sortedNames(d.relations) {
		t, item, home := d.relations[relation], "relation."+relation, c.relations[relation]
		targets := sortedSet(textsOf(t["implies"]))
		if inverse := textOf(t["inverse_of"]); inverse != "" {
			targets = append(targets, inverse)
		}
		for _, target := range targets {
			if other, ok := c.relations[target]; ok && other != home {
				add(BoundaryRelationAcross, item)
			}
		}
		chain(item, home, t)
	}
	c.ruleCrossings(add)
	for _, mapping := range sortedNames(d.mappings) {
		t, item := d.mappings[mapping], "mapping."+mapping
		fills, creates, lookups, links := c.mappingWrites(t)
		filled, created := subgraphsOf(fills, links), subgraphsOf(creates)
		if len(filled) > 1 || (len(filled) == 0 && len(created) > 1) {
			add(BoundaryMappingSpansSubgraphs, item)
			continue
		}
		home := c.mappingHome(t)
		if home == "" {
			continue
		}
		for _, w := range creates {
			if w.subgraph != home {
				add(BoundaryMappingCreatesForeign, item)
			}
		}
		// Its lookups, and the bindings of its parent its links end at.
		parent := tablesOf(d.mappings[textOf(t["parent"])]["bind"])
		var ends []string
		for _, spec := range listOf(t["links"]) {
			spec, _ := spec.(tomlTable)
			for _, end := range []string{textOf(spec["from"]), textOf(spec["to"])} {
				if strings.HasPrefix(end, "parent.") {
					ends = append(ends, end)
				}
			}
		}
		resolved := make([]string, 0, len(lookups))
		for _, w := range lookups {
			resolved = append(resolved, w.ty)
		}
		for _, end := range sortedSet(ends) {
			resolved = append(resolved, textOf(parent[strings.TrimPrefix(end, "parent.")]["type"]))
		}
		for _, ty := range resolved {
			if c.typeHidden(home, ty) {
				add(BoundaryMappingResolvesHidden, item)
			}
		}
	}
	for _, route := range sortedNames(d.extractions) {
		item := "extraction." + route
		writes, resolves := c.routeWrites(d.extractions[route])
		homes := subgraphsOf(writes)
		if len(homes) > 1 {
			add(BoundaryRouteSpansSubgraphs, item)
			continue
		}
		if len(homes) == 0 {
			continue
		}
		for _, ty := range resolves {
			if c.typeHidden(homes[0], ty) {
				add(BoundaryRouteResolvesHidden, item)
			}
		}
	}
	// An enrichment's work history link lives with its type.
	for _, enrichment := range sortedNames(d.enrichments) {
		t := d.enrichments[enrichment]
		work, _ := t["work_history"].(tomlTable)
		home, ok := c.types[textOf(t["type"])]
		if other := c.linkHome(textOf(work["link"])); ok && other != "" && other != home {
			add(BoundaryEnrichmentSpansSubgraphs, "enrichment."+enrichment)
		}
	}
	return found
}

// ruleCrossings is what rules and constraints read, and what rules derive,
// across the cut.
func (c subgraphCut) ruleCrossings(add func(ReviseBoundary, string)) {
	d := c.doc
	type parsed struct {
		name, home   string
		heads, reads []string
	}
	var rules []parsed
	for _, name := range sortedNames(d.rules) {
		heads, reads := datalogNames(textOf(d.rules[name]["datalog"]))
		rules = append(rules, parsed{name, c.rules[name], heads, reads})
	}
	isPrivate := func(p string) bool {
		_, ty := d.types[p]
		_, link := d.links[p]
		_, relation := d.relations[p]
		return !ty && !link && !relation
	}
	// definers are the rules that derive predicate, in name order.
	definers := func(predicate string) []parsed {
		return slices.DeleteFunc(slices.Clone(rules), func(r parsed) bool { return !slices.Contains(r.heads, predicate) })
	}
	for _, kind := range []struct {
		what  string
		items map[string]tomlTable
		homes map[string]string
	}{{"rule", d.rules, c.rules}, {"constraint", d.consts, c.consts}} {
		for _, name := range sortedNames(kind.items) {
			home, item := kind.homes[name], kind.what+"."+name
			heads, reads := datalogNames(textOf(kind.items[name]["datalog"]))
			for _, predicate := range sortedSet(reads) {
				if isPrivate(predicate) {
					// A predicate it derives itself is judged with its heads.
					if kind.what == "rule" && slices.Contains(heads, predicate) {
						continue
					}
					if slices.ContainsFunc(definers(predicate), func(r parsed) bool { return r.home != home }) {
						add(BoundaryRuleReadsPrivate, item)
					}
					continue
				}
				_, isType := d.types[predicate]
				_, isLink := d.links[predicate]
				hidden := c.relationHidden(home, predicate)
				if isType {
					hidden = c.typeHidden(home, predicate)
				} else if isLink {
					hidden = c.linkHidden(home, predicate)
				}
				if hidden {
					add(BoundaryRuleReadsHidden, item)
				}
			}
			if kind.what != "rule" {
				continue
			}
			// What it derives: a link or relation of its own subgraph, or a
			// predicate whose rules all share one.
			for _, head := range sortedSet(heads) {
				if isPrivate(head) {
					if first := definers(head)[0]; first.name != name && first.home != home {
						add(BoundaryRuleSharesPredicate, item)
					}
					continue
				}
				_, isType := d.types[head]
				_, isLink := d.links[head]
				other, ok := c.relations[head]
				if isLink {
					other = c.linkHome(head)
					ok = other != ""
				}
				if !isType && ok && other != home {
					add(BoundaryRuleForeignHead, item)
				}
			}
		}
	}
}

var (
	datalogClause = regexp.MustCompile(`\.(?:\s+|$)`)
	datalogHead   = regexp.MustCompile(`^\s*([A-Za-z][A-Za-z0-9_]*)\s*\(`)
	datalogCall   = regexp.MustCompile(`([A-Za-z][A-Za-z0-9_]*)\s*\(`)
)

// datalogNames is the predicates a rule's or constraint's Datalog derives
// (heads) and those its bodies read, each once in the order written. An
// identifier before `(` names a predicate; comments, string literals,
// `x.prop` and the value functions `date(` and `datetime(` name none.
//
//	datalogNames(`due(s) :- Subscription(s), s.status != "paid(x)". % late(s)`)
//	// heads ["due"], reads ["Subscription"]
func datalogNames(datalog string) (heads, reads []string) {
	// Without its string literals and comments.
	var code strings.Builder
	for i := 0; i < len(datalog); i++ {
		switch datalog[i] {
		case '"':
			for i++; i < len(datalog) && datalog[i] != '"'; i++ {
				if datalog[i] == '\\' {
					i++
				}
			}
			code.WriteString(`""`)
		case '%':
			for i < len(datalog) && datalog[i] != '\n' {
				i++
			}
			code.WriteByte('\n')
		default:
			code.WriteByte(datalog[i])
		}
	}
	once := func(list []string, name string) []string {
		if slices.Contains(list, name) {
			return list
		}
		return append(list, name)
	}
	// A `.` ends a clause before a space or the end, never `x.prop`.
	for _, clause := range datalogClause.Split(code.String(), -1) {
		at := strings.Index(clause, ":-")
		if at < 0 {
			continue
		}
		if head := datalogHead.FindStringSubmatch(clause); head != nil {
			heads = once(heads, head[1])
		}
		for _, call := range datalogCall.FindAllStringSubmatch(clause[at+2:], -1) {
			if call[1] != "date" && call[1] != "datetime" {
				reads = once(reads, call[1])
			}
		}
	}
	return heads, reads
}

// ---------------------------------------------------------------- Members

// errRouteDocuments is a route whose documents are neither "all" nor a
// list of set ids.
var errRouteDocuments = errors.New(`documents must be "all" or a non-empty list of set ids`)

func (c subgraphCut) members() (*SubgraphMembers, error) {
	d := c.doc
	// source follows parents to the mapping that names a source; a cycle or
	// an unknown parent reads none, which the agent refuses anyway.
	source := func(name string) string {
		for range len(d.mappings) + 1 {
			m, ok := d.mappings[name]
			if !ok {
				return ""
			}
			if s := textOf(m["source"]); s != "" {
				return s
			}
			name = textOf(m["parent"])
		}
		return ""
	}
	byName := map[string]*SubgraphMember{}
	out := &SubgraphMembers{members: make([]SubgraphMember, len(c.names))}
	for i, name := range c.names {
		out.members[i] = SubgraphMember{Name: name, Uses: sortedNames(c.uses[name])}
		byName[name] = &out.members[i]
	}
	for _, ty := range sortedNames(c.types) {
		member := byName[c.types[ty]]
		member.Types = append(member.Types, ty)
	}
	var mapped []string
	for _, mapping := range sortedNames(d.mappings) {
		src := source(mapping)
		if src != "" {
			mapped = append(mapped, src)
		}
		member, ok := byName[c.mappingHome(d.mappings[mapping])]
		if !ok {
			continue
		}
		member.Mappings = append(member.Mappings, mapping)
		if src != "" {
			member.Sources = append(member.Sources, src)
		}
	}
	for _, route := range sortedNames(d.extractions) {
		r := d.extractions[route]
		var sets []string
		all := false
		switch documents := r["documents"].(type) {
		case string:
			if documents != AllDocuments {
				return nil, fmt.Errorf("extractions.%s: %w", route, errRouteDocuments)
			}
			all = true
		case []any:
			if len(documents) == 0 {
				return nil, fmt.Errorf("extractions.%s: %w", route, errRouteDocuments)
			}
			for _, set := range documents {
				id, ok := set.(string)
				if !ok {
					return nil, fmt.Errorf("extractions.%s: %w", route, errRouteDocuments)
				}
				sets = append(sets, id)
			}
		default:
			return nil, fmt.Errorf("extractions.%s: %w", route, errRouteDocuments)
		}
		member, ok := byName[c.routeHome(r)]
		if !ok {
			continue
		}
		member.Routes = append(member.Routes, route)
		member.Sets = append(member.Sets, sets...)
		member.AllSets = member.AllSets || all
	}
	for i := range out.members {
		m := &out.members[i]
		m.Sources, m.Sets = sortedSet(m.Sources), sortedSet(m.Sets)
	}
	out.mapped = sortedSet(mapped)
	return out, nil
}

// ---------------------------------------------------------------- Listing

// subgraphItemOrder is the engine's order of the items findings are about.
var subgraphItemOrder = []string{
	"subgraph", "type", "link", "relation", "rule", "constraint", "mapping", "extraction", "enrichment",
}

// maxListedFindings is how many findings the engine lists before one
// BoundaryMore.
const maxListedFindings = 100

// listedFindings is found as the engine lists findings: those about no
// item first, then by item kind and name, then by boundary in the
// contract's order, each item's in the order found; the first 100, then
// one BoundaryMore.
func listedFindings(found []SubgraphFinding) []SubgraphFinding {
	key := func(f SubgraphFinding) (int, string) {
		if f.ItemID == "" {
			return -1, ""
		}
		kind, name, _ := strings.Cut(f.ItemID, ".")
		return slices.Index(subgraphItemOrder, kind), name
	}
	sorted := slices.Clone(found)
	slices.SortStableFunc(sorted, func(a, b SubgraphFinding) int {
		ka, na := key(a)
		kb, nb := key(b)
		return cmp.Or(
			cmp.Compare(ka, kb),
			strings.Compare(na, nb),
			cmp.Compare(slices.Index(reviseBoundaries, a.Boundary), slices.Index(reviseBoundaries, b.Boundary)),
		)
	})
	if len(sorted) <= maxListedFindings {
		return sorted
	}
	return append(sorted[:maxListedFindings], SubgraphFinding{Boundary: BoundaryMore})
}
