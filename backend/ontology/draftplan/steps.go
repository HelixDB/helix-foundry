package draftplan

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/onboarding/sample"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

const (
	// maxInterface bounds a scope's interface sources (build spec M13).
	maxInterface = 20
	// stepHeadroomBytes is what a step's draft may add to its head's: a head
	// within it of engine.MaxDefinitionBytes is too large to draft
	// another step over.
	stepHeadroomBytes = 256 << 10
	// maxScopedBaseBytes bounds the base a scoped turn starts from (its
	// review_json without cards and its two files), so the scoped session
	// state stays under the engine's 1 MiB MAX_STATE_BYTES.
	maxScopedBaseBytes = 640 << 10
)

// Deps are what StepInput reads: the store, the workspace's AI setting
// (ai.Resolver, whose Usable refuses model work as the workers would), and
// foundry.ontology.max_tables and max_document_sets (model.NoCap for none).
type Deps struct {
	Store           Store
	AI              AISetting
	MaxTables       model.Cap
	MaxDocumentSets model.Cap
}

// AISetting refuses a workspace's model work before any is queued, as
// ai.Resolver.Usable does: ai.ErrNotConfigured, ai.ErrProRequired, or an
// error reading the setting.
type AISetting interface {
	Usable(ctx context.Context, workspaceID string) error
}

// Refusal is why a plan step can't be queued now, in the words to show: its
// Reason is model.HoldRefused (the AI setting, a source gone or not ready,
// the plan and its head disagreeing) or model.HoldTooLarge (the head too
// large to draft one more subgraph over). The plan holds with it.
type Refusal struct {
	Reason  model.HoldReason
	Message string
}

// Hold is the plan's hold on entry for the refusal, its message cut to fit.
//
//	(&Refusal{Reason: model.HoldRefused, Message: "…"}).Hold(1) // {Reason: refused, Entry: 1, Detail: "…"}
func (r *Refusal) Hold(entry int) model.PlanHold {
	return model.PlanHold{Reason: r.Reason, Entry: entry, Detail: model.HoldDetail(r.Message)}
}

// refused is a Refusal with model.HoldRefused.
func refused(format string, args ...any) *Refusal {
	return &Refusal{Reason: model.HoldRefused, Message: fmt.Sprintf(format, args...)}
}

// StepInput builds the generation of a plan step that drafts (draft) or
// redrafts (redraft) step.Entry's subgraph over head, the version the step
// builds on (nil for a plan's first step over an ontology with no version):
// the one builder the API's Confirm and the run sweep share, run with no
// lock held. It answers the generation to queue, or a Refusal the plan
// holds with, or an error a retry may clear (a store or setting read).
//
// It refuses (model.HoldRefused):
//   - model work the workspace can't run now (ai.Resolver.Usable: no
//     provider, an own key off Pro), in ai.ResolveFailure's words;
//   - an entry without a description;
//   - a head that doesn't read, isn't split, or disagrees with the step: a
//     draft of a subgraph it declares, a redraft of one it doesn't or with
//     another description or uses, uses it doesn't declare; without a head,
//     anything but a draft with no uses;
//   - an own source that is gone (its connection, named by its table, its
//     table, file or set) or has nothing to read yet, resolved as
//     GenerateOntology resolves sources (EventSourceTable, EventSourceSet,
//     DraftSet); the sample company's data, unless the head's input
//     already reads it (it drafts only the sample's own ontology); own
//     sources with no table, file or text to read; more than
//     deps.MaxDocumentSets sets or deps.MaxTables tables and files.
//
// It holds too_large (model.HoldTooLarge) when the head's definition is
// within 256 KiB of engine.MaxDefinitionBytes, or its base (review
// without cards, and both files) exceeds 640 KiB.
//
// The generation's Input reads what loads and the version's scope read:
// the head generation's tables, sets and table files, the head's scope,
// the entry's own sources and the interface's, together (sets deleted
// since left out). Its Scope is the engine's Start.scope: the entry's own
// source ids; the interface, at most 20 sources whose head mappings create
// a type a subgraph the entry uses exports, ranked those an own source's
// mapping looks up and bridges to first, then those it looks up, then
// those it bridges to, then the rest, by id within each, with the sources
// of the mappings theirs look up (the engine checks each interface
// mapping against the sources sent, so one whose lookup target isn't sent
// is left out with what it creates); the bridges
// between own and interface tables either way (engine's
// ForeignKeyEdges); and the later entries that use it. Its title is "Draft
// <name>" or "Redraft <name>", its goal the plan's, its requester the
// plan's driver.
func StepInput(ctx context.Context, deps Deps, plan *model.OntologyPlan, step Enqueue, head *model.OntologyVersion) (*model.OntologyGeneration, *Refusal, error) {
	if step.Mode != model.PlanStepDraft && step.Mode != model.PlanStepRedraft {
		return nil, nil, fmt.Errorf("StepInput builds draft and redraft steps, not %q", step.Mode)
	}
	if step.Entry < 0 || step.Entry >= len(plan.Plan.Entries) {
		return nil, nil, fmt.Errorf("plan %s has no entry %d", plan.ID, step.Entry)
	}
	ws, entry := plan.WorkspaceID, plan.Plan.Entries[step.Entry]
	switch err := deps.AI.Usable(ctx, ws); {
	case errors.Is(err, ai.ErrNotConfigured), errors.Is(err, ai.ErrProRequired):
		return nil, refused("%s", ai.ResolveFailure(err).Message), nil
	case err != nil:
		return nil, nil, err
	}
	if strings.TrimSpace(entry.Description) == "" {
		return nil, refused("%s has no description: say what it holds on the plan, then continue", entry.Name), nil
	}
	files, refusal := readHead(head)
	if refusal != nil {
		return nil, refusal, nil
	}
	if refusal := fitsHead(files.base, entry, step.Mode); refusal != nil {
		return nil, refusal, nil
	}
	b := &builder{ctx: ctx, deps: deps, ws: ws, rows: map[string][]*model.ConnectorTable{}}
	var err error
	if b.connectors, err = deps.Store.ListConnectors(ctx, ws); err != nil {
		return nil, nil, fmt.Errorf("list connectors: %w", err)
	}
	if b.sets, err = deps.Store.ListFoundryDocumentSets(ctx, ws); err != nil {
		return nil, nil, fmt.Errorf("list document sets: %w", err)
	}
	baseInput := model.OntologyGenerationInput{}
	if head != nil && head.GenerationID != nil {
		switch gen, err := deps.Store.GetOntologyGeneration(ctx, plan.OntologyID, *head.GenerationID); {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return nil, nil, fmt.Errorf("get the head's generation %s: %w", *head.GenerationID, err)
		default:
			baseInput = gen.Input
		}
	}
	headSets := baseInput.DocumentSetIDs
	if head != nil && head.DocumentSetIDs != nil {
		headSets = append(slices.Clone(headSets), *head.DocumentSetIDs...)
	}
	own, refusal, err := b.ownSources(entry, baseInput, headSets)
	if refusal != nil || err != nil {
		return nil, refusal, err
	}
	iface, bridges, err := b.interfaceOf(files, entry, own, baseInput)
	if err != nil {
		return nil, nil, err
	}
	if reads := len(own.tables) + len(own.files) + len(iface.tables) + len(iface.files); !deps.MaxTables.Allows(int64(reads)) {
		return nil, refused("%s reads %d tables and files with those it uses, and one generation covers at most %d: give it fewer sources",
			entry.Name, reads, deps.MaxTables), nil
	}
	wantedSets := slices.Concat(headSets, own.sets)
	for _, f := range slices.Concat(own.files, iface.files) {
		wantedSets = append(wantedSets, f.SetID)
	}
	readSets, err := ReadSets(b.sets, wantedSets, deps.MaxDocumentSets)
	if err != nil { // ReadSets only refuses
		return nil, refused("%s", err), nil
	}
	requester := plan.DriverUserID
	if requester == nil {
		requester = &plan.CreatedByUserID
	}
	gen := &model.OntologyGeneration{ID: id.New(), WorkspaceID: ws, OntologyID: plan.OntologyID, RequestedByUserID: requester}
	title := "Draft " + entry.Name
	if step.Mode == model.PlanStepRedraft {
		title = "Redraft " + entry.Name
	}
	gen.Title = &title
	if goal := plan.Plan.Goal; goal != "" {
		gen.Goal = &goal
	}
	gen.Input = model.OntologyGenerationInput{
		Tables:         union(slices.Concat(baseInput.Tables, own.tables, iface.tables), func(t model.OntologyGenerationTable) [2]string { return [2]string{t.ConnectorID, t.Table} }),
		DocumentSetIDs: readSets,
		Documents:      union(slices.Concat(baseInput.Documents, own.files, iface.files), func(d model.OntologyGenerationDocument) string { return d.ID }),
		Plan:           &model.OntologyPlanStep{PlanID: plan.ID, Entry: step.Entry, Mode: step.Mode, Counted: step.Counted},
		Scope: &model.OntologyScope{
			Subgraph: entry.Name, Description: strings.TrimSpace(entry.Description), Uses: append([]string{}, entry.Uses...),
			Sources: own.ids, Interface: iface.ids, Bridges: bridges, Dependents: dependents(plan.Plan, step.Entry),
		},
	}
	if head != nil {
		gen.Input.BaseVersionID = head.ID
	}
	return gen, nil, nil
}

// headFiles is what StepInput reads of a step's head: the subgraphs it
// declares, the types each exports, and its mappings; zero for no head.
type headFiles struct {
	base     *Base
	exports  map[string][]string
	mappings []headMapping
}

// headMapping is one `[mappings.<name>]` of a head: the source it reads (a
// nested mapping its parent's; "" when that can't be told), the types it
// binds, and the sources of the mappings its binds look up.
type headMapping struct {
	source  string
	binds   []headBind
	lookups []string
}

// headBind is a mapping's binding of a type: creating what it doesn't find
// (missing = "create"), or only looking it up.
type headBind struct {
	typ    string
	create bool
}

// readHead reads head's definition, refusing one that doesn't read as a
// finished agent draft, isn't split, or is too large to draft another step
// over.
func readHead(head *model.OntologyVersion) (headFiles, *Refusal) {
	if head == nil {
		return headFiles{}, nil
	}
	if len(head.Definition)+stepHeadroomBytes > engine.MaxDefinitionBytes {
		return headFiles{}, &Refusal{Reason: model.HoldTooLarge, Message: fmt.Sprintf(
			"version %d's draft is %d KiB, and a draft is at most %d KiB: this ontology is too large to draft one more subgraph in a step",
			head.Version, len(head.Definition)>>10, engine.MaxDefinitionBytes>>10)}
	}
	unreadable := func(why error) *Refusal {
		return refused("version %d, which this step builds on, can't be read (%v): draft the ontology whole instead", head.Version, why)
	}
	if head.Format != model.OntologyFormatAgentBundle {
		return headFiles{}, unreadable(errors.New("it isn't the ontology agent's draft"))
	}
	var def engine.Definition
	if err := json.Unmarshal(head.Definition, &def); err != nil {
		return headFiles{}, unreadable(err)
	}
	// A step's turn drafts over a finished draft alone (its scopedBase).
	if def.Status != engine.StatusDone {
		return headFiles{}, refused("version %d's draft stopped before it finished, so no subgraph can be drafted over it: "+
			"cancel this plan and start one over the newest finished version, or draft the ontology whole", head.Version)
	}
	bundle, err := engine.BaseOf(def, true)
	if err != nil {
		return headFiles{}, unreadable(err)
	}
	if size := len(bundle.ReviewJSON) + len(bundle.OntologyTOML) + len(bundle.MappingsTOML); size > maxScopedBaseBytes {
		return headFiles{}, &Refusal{Reason: model.HoldTooLarge, Message: fmt.Sprintf(
			"version %d's items and files are %d KiB, and a step drafts over at most %d KiB: this ontology is too large to draft one more subgraph in a step",
			head.Version, size>>10, maxScopedBaseBytes>>10)}
	}
	// BaseOf read ontology.toml as TOML, so these reads can't fail.
	base, _ := NewBase(def.OntologyTOML)
	if len(base.Subgraphs) == 0 {
		return headFiles{}, refused("this ontology isn't split into subgraphs yet: split it on the version's Subgraphs tab first")
	}
	var ontology map[string]any
	_, _ = toml.Decode(def.OntologyTOML, &ontology)
	subgraphs, _ := ontology["subgraphs"].(map[string]any)
	files := headFiles{base: base, exports: map[string][]string{}}
	for name, s := range subgraphs {
		declared, _ := s.(map[string]any)
		list, _ := declared["exports"].([]any)
		for _, t := range list {
			if typ, ok := t.(string); ok {
				files.exports[name] = append(files.exports[name], typ)
			}
		}
	}
	var mappings struct {
		Mappings map[string]struct {
			Source string `toml:"source"`
			Parent string `toml:"parent"`
			Bind   map[string]struct {
				Type    string `toml:"type"`
				Missing string `toml:"missing"`
				Lookup  struct {
					Mapping string `toml:"mapping"`
				} `toml:"lookup"`
			} `toml:"bind"`
		} `toml:"mappings"`
	}
	if _, err := toml.Decode(def.MappingsTOML, &mappings); err != nil {
		return headFiles{}, unreadable(fmt.Errorf("its mappings.toml doesn't read: %w", err))
	}
	// sourceOf follows parents to the source a mapping reads; a cycle or a
	// missing parent reads none.
	sourceOf := func(name string) string {
		for range len(mappings.Mappings) {
			m := mappings.Mappings[name]
			if m.Source != "" || m.Parent == "" {
				return m.Source
			}
			name = m.Parent
		}
		return ""
	}
	for _, name := range slices.Sorted(maps.Keys(mappings.Mappings)) {
		m := headMapping{source: sourceOf(name)}
		for _, alias := range slices.Sorted(maps.Keys(mappings.Mappings[name].Bind)) {
			bind := mappings.Mappings[name].Bind[alias]
			m.binds = append(m.binds, headBind{typ: bind.Type, create: bind.Missing == "create"})
			if target := bind.Lookup.Mapping; target != "" {
				if source := sourceOf(target); source != "" && !slices.Contains(m.lookups, source) {
					m.lookups = append(m.lookups, source)
				}
			}
		}
		files.mappings = append(files.mappings, m)
	}
	return files, nil
}

// fitsHead refuses a step the head it builds on disagrees with, as the
// engine's Start would (scope.check_base), before any model is paid for.
func fitsHead(base *Base, entry model.PlanEntry, mode model.PlanStepMode) *Refusal {
	if base == nil {
		if mode != model.PlanStepDraft || len(entry.Uses) > 0 {
			return refused("%s needs the version the plan builds on, and this ontology has none: draft it whole first", entry.Name)
		}
		return nil
	}
	declared, ok := base.subgraph(entry.Name)
	switch {
	case mode == model.PlanStepDraft && ok:
		return refused("%s is already a subgraph of the version this step builds on: redraft it instead", entry.Name)
	case mode == model.PlanStepRedraft && !ok:
		return refused("%s isn't a subgraph of the version this step builds on: add it as a new subgraph", entry.Name)
	case mode == model.PlanStepRedraft && (strings.TrimSpace(declared.Description) != strings.TrimSpace(entry.Description) ||
		!sameSet(declared.Uses, entry.Uses)):
		return refused("%s's description or uses differ from the version this step builds on: a redraft keeps its subgraph's description and uses", entry.Name)
	}
	for _, u := range entry.Uses {
		if _, ok := base.subgraph(u); !ok {
			return refused("%s uses %s, which the version this step builds on doesn't have: draft %s first", entry.Name, u, u)
		}
	}
	return nil
}

// builder resolves a step's sources over the workspace's connectors and
// sets, read once, and their tables, read once a connector.
type builder struct {
	ctx        context.Context
	deps       Deps
	ws         string
	connectors []*model.Connector
	sets       []*model.FoundryDocumentSet
	rows       map[string][]*model.ConnectorTable
}

// resolved are sources a step reads: its tables and table files, its sets
// (own only), and their source ids, sorted, each once; rows are its
// connector tables' discovery (own only), whose foreign keys bridge.
type resolved struct {
	tables []model.OntologyGenerationTable
	files  []model.OntologyGenerationDocument
	sets   []string
	ids    []string
	rows   []engine.SentTable
}

// connector is the workspace's live connector with the id.
func (b *builder) connector(connectorID string) (*model.Connector, bool) {
	i := slices.IndexFunc(b.connectors, func(c *model.Connector) bool { return c.ID == connectorID })
	if i < 0 {
		return nil, false
	}
	return b.connectors[i], true
}

// deletedName is the name of the workspace's connector id, which the
// workspace no longer lists; "" for one the store has no row of. A deleted
// connector keeps its row, so a refusal names it from there and nothing
// new is stored.
func (b *builder) deletedName(connectorID string) (string, error) {
	name, err := b.deps.Store.GetConnectorName(b.ctx, b.ws, connectorID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("read deleted connector %s: %w", connectorID, err)
	}
	return name, nil
}

// table is the synced table of the connector, if it still has it.
func (b *builder) table(c *model.Connector, name string) (*model.ConnectorTable, error) {
	rows, ok := b.rows[c.ID]
	if !ok {
		var err error
		if rows, err = b.deps.Store.ListConnectorTables(b.ctx, b.ws, c.ID); err != nil {
			return nil, fmt.Errorf("list connector %s tables: %w", c.ID, err)
		}
		b.rows[c.ID] = rows
	}
	i := slices.IndexFunc(rows, func(t *model.ConnectorTable) bool { return t.TableName == name })
	if i < 0 {
		return nil, nil
	}
	return rows[i], nil
}

// readTableFile reports whether d is an uploaded table file whose read
// succeeded, as ListReadFoundryTableDocuments lists them.
func readTableFile(d *model.FoundryDocument) bool {
	return d.Status == model.FoundryDocumentUploaded && d.DeletedAt == nil && d.MediaType.ReadKind() == model.FoundryReadTable &&
		d.Read != nil && d.Read.Status == model.FoundryFileReadSucceeded
}

// sampleConnector reports whether c reads the sample company's database: a
// PostgreSQL connection to its database as its user, wherever it is served.
func sampleConnector(c *model.Connector) bool {
	var db struct{ Database, User string }
	return c.Kind == "postgres" && json.Unmarshal(c.Config, &db) == nil && db.Database == sample.DatabaseName && db.User == sample.DatabaseUser
}

// ownSources resolves entry's sources, refusing one gone or with nothing to
// read, or the sample's data where base doesn't read it already.
func (b *builder) ownSources(entry model.PlanEntry, base model.OntologyGenerationInput, headSets []string) (resolved, *Refusal, error) {
	var own resolved
	var fileIDs []string
	sampleData := func(what string) *Refusal {
		return refused("%s reads %s, the sample company's data, which only drafts the sample's own ontology: leave it out", entry.Name, what)
	}
	asRefusal := func(err error) (*Refusal, error) {
		var refusal *SourceError
		if errors.As(err, &refusal) {
			return refused("%s", refusal.Message), nil
		}
		return nil, err
	}
	for _, ref := range entry.Sources {
		switch src := ref.Source.(type) {
		case model.PlanTable:
			c, ok := b.connector(src.ConnectorID)
			if !ok {
				switch name, err := b.deletedName(src.ConnectorID); {
				case err != nil:
					return resolved{}, nil, err
				case name == "":
					return resolved{}, refused("%s read %s from a connection that was deleted: give %s other sources", entry.Name, src.Table, entry.Name), nil
				default:
					return resolved{}, refused("%s read %s from %q, a connection that was deleted: give %s other sources", entry.Name, src.Table, name, entry.Name), nil
				}
			}
			if model.TakesPieces(c.Kind) {
				return resolved{}, refused("%q is an API source: add it to %s as one, with how to read it", c.Name, entry.Name), nil
			}
			row, err := b.table(c, src.Table)
			if err != nil {
				return resolved{}, nil, err
			}
			if row == nil {
				return resolved{}, refused("%q no longer syncs %s: sync it again, or give %s other sources", c.Name, src.Table, entry.Name), nil
			}
			if sampleConnector(c) && !slices.ContainsFunc(base.Tables, func(t model.OntologyGenerationTable) bool {
				return t.ConnectorID == c.ID && t.Table == src.Table
			}) {
				return resolved{}, sampleData(src.Table), nil
			}
			own.tables = append(own.tables, model.OntologyGenerationTable{ConnectorID: c.ID, Table: row.TableName, SyncID: row.SyncID})
			own.ids = append(own.ids, engine.TableSourceID(c.ID, row.TableName))
			own.rows = append(own.rows, engine.SentTable{ConnectorID: c.ID, Row: row})
		case model.PlanEventSource:
			c, ok := b.connector(src.ConnectorID)
			switch {
			case !ok:
				switch name, err := b.deletedName(src.ConnectorID); {
				case err != nil:
					return resolved{}, nil, err
				case name == "":
					return resolved{}, refused("%s read an API source that was deleted: give %s other sources", entry.Name, entry.Name), nil
				default:
					return resolved{}, refused("%s read the API source %q, which was deleted: give %s other sources", entry.Name, name, entry.Name), nil
				}
			case !model.TakesPieces(c.Kind):
				return resolved{}, refused("%q is not an API source: add its tables to %s instead", c.Name, entry.Name), nil
			}
			if src.Mode == model.PlanEventStructured {
				table, err := EventSourceTable(b.ctx, b.deps.Store, c)
				if err != nil {
					refusal, err := asRefusal(err)
					return resolved{}, refusal, err
				}
				own.tables = append(own.tables, table)
				own.ids = append(own.ids, engine.TableSourceID(c.ID, table.Table))
				continue
			}
			set, err := EventSourceSet(c, b.sets)
			if err != nil {
				refusal, err := asRefusal(err)
				return resolved{}, refusal, err
			}
			own.sets = append(own.sets, set)
			own.ids = append(own.ids, set)
		case model.PlanSet:
			set, err := DraftSet(b.sets, src.SetID)
			if err != nil { // DraftSet only refuses
				return resolved{}, refused("%s", err), nil
			}
			if set.Owner == nil && set.Name == sample.SetName && !slices.Contains(headSets, set.ID) {
				return resolved{}, sampleData(fmt.Sprintf("the set %q", set.Name)), nil
			}
			own.sets = append(own.sets, set.ID)
			own.ids = append(own.ids, set.ID)
		case model.PlanFile:
			fileIDs = append(fileIDs, src.DocumentID)
		}
	}
	docs, err := b.deps.Store.ListFoundryDocumentsByID(b.ctx, b.ws, fileIDs)
	if err != nil {
		return resolved{}, nil, fmt.Errorf("list table files: %w", err)
	}
	for _, fileID := range fileIDs {
		d, ok := docs[fileID]
		switch {
		case !ok || d.DeletedAt != nil || d.Status != model.FoundryDocumentUploaded:
			name := "a file"
			if ok {
				name = fmt.Sprintf("the file %q", d.Name)
			}
			return resolved{}, refused("%s read %s, which was deleted: give %s other sources", entry.Name, name, entry.Name), nil
		case !readTableFile(d):
			return resolved{}, refused("the file %q of %s hasn't been read as a table: wait for its read, or give %s other sources", d.Name, entry.Name, entry.Name), nil
		}
		own.files = append(own.files, model.OntologyGenerationDocument{ID: d.ID, SetID: d.SetID})
		own.ids = append(own.ids, d.ID)
	}
	if len(own.tables)+len(own.files) == 0 {
		text, err := b.deps.Store.CountReadableFoundryTextDocuments(b.ctx, b.ws, own.sets)
		if err != nil {
			return resolved{}, nil, fmt.Errorf("count documents: %w", err)
		}
		if text == 0 {
			return resolved{}, refused("%s has nothing to read yet: its document sets hold no Markdown, MDX, text, transcript or read PDF", entry.Name), nil
		}
	}
	slices.Sort(own.ids)
	own.ids = slices.Compact(own.ids)
	return own, nil, nil
}

// interfaceOf is the scope's interface over the head's files, with the
// bridges between its tables and the entry's own: see StepInput. A source
// that no longer resolves (its connection, table or file gone) is no
// interface source; the engine leaves its mappings out of the turn.
func (b *builder) interfaceOf(head headFiles, entry model.PlanEntry, own resolved, base model.OntologyGenerationInput) (resolved, []model.OntologyScopeBridge, error) {
	bridges := []model.OntologyScopeBridge{}
	if head.base == nil || len(entry.Uses) == 0 {
		return resolved{ids: []string{}}, bridges, nil
	}
	candidates := interfaceCandidates(head, entry.Uses, own.ids)
	// Each candidate as the head's generation read it, if it still resolves.
	tables := map[string]model.OntologyGenerationTable{}
	rows := map[string]engine.SentTable{}
	for _, t := range base.Tables {
		sourceID := engine.TableSourceID(t.ConnectorID, t.Table)
		if _, ok := candidates[sourceID]; !ok {
			continue
		}
		c, ok := b.connector(t.ConnectorID)
		if !ok {
			continue
		}
		row, err := b.table(c, t.Table)
		if err != nil {
			return resolved{}, nil, err
		}
		if row != nil {
			tables[sourceID] = model.OntologyGenerationTable{ConnectorID: c.ID, Table: row.TableName, SyncID: row.SyncID}
			rows[sourceID] = engine.SentTable{ConnectorID: c.ID, Row: row}
		}
	}
	var fileIDs []string
	for _, d := range base.Documents {
		if _, ok := candidates[d.ID]; ok {
			fileIDs = append(fileIDs, d.ID)
		}
	}
	docs, err := b.deps.Store.ListFoundryDocumentsByID(b.ctx, b.ws, fileIDs)
	if err != nil {
		return resolved{}, nil, fmt.Errorf("list table files: %w", err)
	}
	readFiles := map[string]model.OntologyGenerationDocument{}
	for _, d := range docs {
		if readTableFile(d) {
			readFiles[d.ID] = model.OntologyGenerationDocument{ID: d.ID, SetID: d.SetID}
		}
	}
	// The foreign keys between own tables and candidate tables, either way.
	sent := slices.Clone(own.rows)
	for _, sourceID := range slices.Sorted(maps.Keys(rows)) {
		sent = append(sent, rows[sourceID])
	}
	ownIDs := map[string]bool{}
	for _, sourceID := range own.ids {
		ownIDs[sourceID] = true
	}
	bridged := map[string]bool{}
	var edges []engine.ForeignKeyEdge
	for _, edge := range engine.ForeignKeyEdges(b.connectors, sent) {
		_, fromCandidate := rows[edge.From]
		_, toCandidate := rows[edge.To]
		switch {
		case ownIDs[edge.From] && toCandidate:
			bridged[edge.To] = true
		case ownIDs[edge.To] && fromCandidate:
			bridged[edge.From] = true
		default:
			continue
		}
		edges = append(edges, edge)
	}
	// Ranked: looked up and bridged, looked up, bridged, the rest; by id.
	rank := func(sourceID string) int {
		switch lookedUp := candidates[sourceID]; {
		case lookedUp && bridged[sourceID]:
			return 0
		case lookedUp:
			return 1
		case bridged[sourceID]:
			return 2
		}
		return 3
	}
	var ranked []string
	for sourceID := range candidates {
		_, table := tables[sourceID]
		_, file := readFiles[sourceID]
		if table || file {
			ranked = append(ranked, sourceID)
		}
	}
	slices.SortFunc(ranked, func(x, y string) int { return cmp.Or(cmp.Compare(rank(x), rank(y)), strings.Compare(x, y)) })
	ranked = withLookups(head, ranked[:min(len(ranked), maxInterface)], own.ids)
	iface := resolved{ids: append([]string{}, ranked...)}
	slices.Sort(iface.ids)
	for _, sourceID := range iface.ids {
		if t, ok := tables[sourceID]; ok {
			iface.tables = append(iface.tables, t)
		} else {
			iface.files = append(iface.files, readFiles[sourceID])
		}
	}
	for _, edge := range edges {
		end := edge.To
		if ownIDs[edge.To] {
			end = edge.From
		}
		if !slices.Contains(iface.ids, end) {
			continue
		}
		bridge := model.OntologyScopeBridge{From: edge.From, To: edge.To, Columns: edge.Columns}
		if edge.Constraint != "" {
			bridge.Constraint = &edge.Constraint
		}
		bridges = append(bridges, bridge)
	}
	return iface, bridges, nil
}

// interfaceCandidates are the sources whose mappings in head create a type
// a subgraph of uses exports, other than own's, each true when one of own's
// mappings looks the type up (binds it without creating it).
func interfaceCandidates(head headFiles, uses, own []string) map[string]bool {
	exported := map[string]bool{}
	for _, u := range uses {
		for _, typ := range head.exports[u] {
			exported[typ] = true
		}
	}
	creators := map[string][]string{} // an exported type to the sources creating it
	lookedUp := map[string]bool{}     // exported types own's mappings look up
	for _, m := range head.mappings {
		for _, bind := range m.binds {
			switch {
			case !exported[bind.typ]:
			case bind.create:
				creators[bind.typ] = append(creators[bind.typ], m.source)
			case slices.Contains(own, m.source):
				lookedUp[bind.typ] = true
			}
		}
	}
	out := map[string]bool{}
	for typ, sources := range creators {
		for _, source := range sources {
			if source != "" && !slices.Contains(own, source) {
				out[source] = out[source] || lookedUp[typ]
			}
		}
	}
	// And the sources of what their mappings look up, ranked as the first
	// candidate that needs them, so each mapping sent can find its targets.
	for queue := slices.Sorted(maps.Keys(out)); len(queue) > 0; queue = queue[1:] {
		for _, need := range head.lookupsOf(queue[0]) {
			if _, ok := out[need]; !ok && !slices.Contains(own, need) {
				out[need] = out[queue[0]]
				queue = append(queue, need)
			}
		}
	}
	return out
}

// lookupsOf is the sources of the mappings that mappings reading source
// look up.
func (h headFiles) lookupsOf(source string) []string {
	var out []string
	for _, m := range h.mappings {
		if m.source == source {
			for _, need := range m.lookups {
				if need != source && !slices.Contains(out, need) {
					out = append(out, need)
				}
			}
		}
	}
	return out
}

// withLookups is kept, in its order, without each source a mapping of
// which looks up a source neither own nor kept: the engine would read such
// a mapping as one that no longer fits the sources sent. Dropping one may
// strand another, so it repeats until none is dropped.
//
//	// customers looks up nothing; employees looks up departments, which the
//	// cap left out: employees goes too.
//	withLookups(head, []string{"customers", "employees"}, nil) // [customers]
func withLookups(head headFiles, kept, own []string) []string {
	for {
		in := map[string]bool{}
		for _, source := range append(slices.Clone(own), kept...) {
			in[source] = true
		}
		next := slices.DeleteFunc(slices.Clone(kept), func(source string) bool {
			return slices.ContainsFunc(head.lookupsOf(source), func(need string) bool { return !in[need] })
		})
		if len(next) == len(kept) {
			return kept
		}
		kept = next
	}
}

// dependents are the entries after entry that use it, by plan order: the
// subgraphs drafted after it that may read what it adds.
func dependents(plan model.DraftPlan, entry int) []model.OntologyScopeDependent {
	name, uses := plan.Entries[entry].Name, plan.Entries[entry].Uses
	out := []model.OntologyScopeDependent{}
	for _, later := range plan.Entries[entry+1:] {
		if slices.Contains(later.Uses, name) && !slices.Contains(uses, later.Name) &&
			!slices.ContainsFunc(out, func(d model.OntologyScopeDependent) bool { return d.Name == later.Name }) {
			out = append(out, model.OntologyScopeDependent{Name: later.Name, Description: strings.TrimSpace(later.Description)})
		}
	}
	return out
}

// union is items with each key once, at its first place.
func union[T any, K comparable](items []T, key func(T) K) []T {
	seen := map[K]bool{}
	var out []T
	for _, item := range items {
		if k := key(item); !seen[k] {
			seen[k] = true
			out = append(out, item)
		}
	}
	return out
}
