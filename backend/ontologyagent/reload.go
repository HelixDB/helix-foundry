package ontologyagent

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// reload.go works out, from a version's files and its generation, what a
// subgraph reload of the version reads (PlanReload) and what each of its
// subgraphs reads for the load's status rows (SubgraphReads). The store
// reads no definition, so it is handed these and checks the rest (the load,
// the ontology's live work, the snapshots) under the ontology's lock.

// GoneFileWords says, for the person, that the version maps a table file
// that is gone (ResolveDocumentTables' gone): a load of it fails, and a
// reload of it is refused, until the version is revised or the file put
// back.
func GoneFileWords(name string) string {
	return fmt.Sprintf("the file %q this version maps was deleted or moved out of its document sets; "+
		"revise the version to stop mapping it, or put the file back, then load again", name)
}

// ReloadInput is what PlanReload reads.
type ReloadInput struct {
	Reload model.FoundryReload
	// Target is the version the reload writes: the load's, or for a remap
	// the ontology's current version.
	Target *model.OntologyVersion
	// From, only for a remap, is the load's version, the one it moves from.
	From *model.OntologyVersion
	// Generation is Target's generation, nil when it has none.
	Generation *model.OntologyGeneration
	// Gone are the table files Generation recorded that can't be read any
	// more (ResolveDocumentTables).
	Gone []GoneDocumentTable
}

// PlanReload works out what a reload of in.Reload into in.Target reads:
// each table Target's generation names, read fresh when a mapping of the
// selection reads it, as the load holds it when only another mapping does,
// and carried when none does (model.FoundryReloadPlan). It refuses, in the
// plan, a version that declares no subgraphs (or, for a remap, a load
// version that declares none), a name Target doesn't declare and a version
// that enriches people (Refused); and a version that maps a file that is
// gone, or a source its generation doesn't name (SourcesRefused). An error
// is a version whose files don't read, which a stored version never is.
func PlanReload(in ReloadInput) (*model.FoundryReloadPlan, error) {
	plan := &model.FoundryReloadPlan{Reload: in.Reload, VersionID: in.Target.ID, Version: in.Target.Version}
	_, remap := in.Reload.RemapFrom()
	if remap && in.From == nil {
		return nil, fmt.Errorf("a remap needs the version the load moves from")
	}
	members, def, err := readReloadMembers(in.Target)
	if err != nil {
		return nil, err
	}
	switch {
	case members == nil:
		plan.Refused = model.FoundryReloadWhole(in.Target.Version)
		return plan, nil
	case remap && len(in.From.Subgraphs) == 0:
		plan.Refused = model.FoundryReloadFromWhole(in.From.Version, in.Target.Version)
		return plan, nil
	}
	for _, name := range in.Reload.Subgraphs() {
		if _, ok := members.Member(name); !ok {
			plan.Refused = model.FoundryReloadUnknown(in.Target.Version, name)
			return plan, nil
		}
	}
	enriches, sources, err := versionBlocked(in.Target.Version, def, members, in.Generation, in.Gone)
	switch {
	case err != nil:
		return nil, err
	case enriches != nil:
		plan.Refused = enriches
		return plan, nil
	}
	plan.SourcesRefused = sources
	// By is the first subgraph, in name order, whose mappings read a source:
	// one of the selection's for a fresh table, another for a held one.
	readers := func(id string, selected bool) (string, bool) {
		for _, m := range members.Members() {
			if in.Reload.Covers(m.Name) == selected && slices.Contains(m.Sources, id) {
				return m.Name, true
			}
		}
		return "", false
	}
	mapped := members.MappedSources()
	if in.Generation != nil {
		seen := map[model.FoundryTableRef]bool{}
		for _, t := range in.Generation.Input.Tables {
			ref := model.FoundryTableRef{ConnectorID: t.ConnectorID, Table: t.Table}
			if seen[ref] {
				continue
			}
			seen[ref] = true
			id := TableSourceID(t.ConnectorID, t.Table)
			row := model.FoundryReloadTable{FoundryTableRef: ref, Read: model.FoundryReloadCarried}
			if by, ok := readers(id, true); ok {
				row.Read, row.By = model.FoundryReloadFresh, by
			} else if slices.Contains(mapped, id) {
				row.Read = model.FoundryReloadHeld
				row.By, _ = readers(id, false)
			}
			plan.Tables = append(plan.Tables, row)
		}
	}
	return plan, nil
}

// SubgraphReads is what each subgraph of version reads, for the status rows
// of a load at it (model.SubgraphStatuses): its generation's tables its
// mappings read, its routes' sets and the subgraphs it shares a source with;
// and why none can be reloaded by the version's files alone (Blocked). A
// version that declares no subgraphs reads as none. gen and gone are as
// ReloadInput's.
func SubgraphReads(version *model.OntologyVersion, gen *model.OntologyGeneration, gone []GoneDocumentTable) (model.FoundryReloadReads, error) {
	reads := model.FoundryReloadReads{VersionID: version.ID}
	members, def, err := readReloadMembers(version)
	if err != nil || members == nil {
		return reads, err
	}
	enriches, sources, err := versionBlocked(version.Version, def, members, gen, gone)
	if err != nil {
		return reads, err
	}
	if blocked := cmp.Or(enriches, sources); blocked != nil {
		reads.Blocked = blocked.Message
	}
	tables := map[string]model.FoundryTableRef{}
	if gen != nil {
		for _, t := range gen.Input.Tables {
			tables[TableSourceID(t.ConnectorID, t.Table)] = model.FoundryTableRef{ConnectorID: t.ConnectorID, Table: t.Table}
		}
	}
	all := members.Members()
	for _, m := range all {
		sub := model.FoundrySubgraphReads{Name: m.Name, Sets: m.Sets, AllSets: m.AllSets}
		for _, id := range m.Sources {
			if ref, ok := tables[id]; ok {
				sub.Tables = append(sub.Tables, ref)
			}
		}
		slices.SortFunc(sub.Tables, func(a, b model.FoundryTableRef) int {
			return cmp.Or(cmp.Compare(a.ConnectorID, b.ConnectorID), cmp.Compare(a.Table, b.Table))
		})
		for _, other := range all {
			if other.Name != m.Name && slices.ContainsFunc(m.Sources, func(id string) bool { return slices.Contains(other.Sources, id) }) {
				sub.SharedWith = append(sub.SharedWith, other.Name)
			}
		}
		reads.Subgraphs = append(reads.Subgraphs, sub)
	}
	return reads, nil
}

// readReloadMembers reads version's definition and its subgraphs: nil
// members for a version that declares none, as every Definition v1 does.
func readReloadMembers(version *model.OntologyVersion) (*SubgraphMembers, Definition, error) {
	var def Definition
	if len(version.Subgraphs) == 0 || version.Format != model.OntologyFormatAgentBundle {
		return nil, def, nil
	}
	if err := json.Unmarshal(version.Definition, &def); err != nil {
		return nil, def, fmt.Errorf("read version %s: %w", version.ID, err)
	}
	members, err := ReadSubgraphMembers(def)
	if err != nil {
		return nil, def, fmt.Errorf("read version %s's subgraphs: %w", version.ID, err)
	}
	return members, def, nil
}

// versionBlocked is why a version that declares subgraphs can't have any of
// them reloaded, whatever its load: enriches when it enriches people, else
// sources when it maps a file that is gone or a source its generation
// doesn't name; both nil when none holds.
func versionBlocked(version int, def Definition, members *SubgraphMembers, gen *model.OntologyGeneration,
	gone []GoneDocumentTable) (enriches, sources *model.FoundryReloadRefusal, err error) {
	item, err := ParseEnrichments(def.MappingsTOML)
	if err != nil {
		return nil, nil, fmt.Errorf("read the version's People enrichment item: %w", err)
	}
	if item != nil {
		return model.FoundryReloadEnriches(version), nil, nil
	}
	named := map[string]bool{}
	if gen != nil {
		for _, t := range gen.Input.Tables {
			named[TableSourceID(t.ConnectorID, t.Table)] = true
		}
		for _, d := range gen.Input.Documents {
			named[d.ID] = true
		}
	}
	mapped := members.MappedSources()
	for _, g := range gone {
		if !slices.Contains(mapped, g.ID) {
			continue
		}
		by := ""
		for _, m := range members.Members() {
			if slices.Contains(m.Sources, g.ID) {
				by = m.Name
				break
			}
		}
		return nil, model.FoundryReloadFileGone(GoneFileWords(g.Name), by), nil
	}
	for _, id := range mapped {
		if !named[id] {
			return nil, model.FoundryReloadNotGenerated(version), nil
		}
	}
	return nil, nil, nil
}
