package ontologyagent

import (
	"cmp"
	"container/list"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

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
	read, err := readReloadMembers(in.Target)
	if err != nil {
		return nil, err
	}
	members := read.members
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
	enriches, sources := versionBlocked(in.Target.Version, read, in.Generation, in.Gone)
	switch {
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
	read, err := readReloadMembers(version)
	members := read.members
	if err != nil || members == nil {
		return reads, err
	}
	enriches, sources := versionBlocked(version.Version, read, gen, gone)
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

// reloadMembers is what a reload reads of a version's files alone: its
// subgraphs (nil when it declares none, as every Definition v1 does) and
// whether it enriches people.
type reloadMembers struct {
	members  *SubgraphMembers
	enriches bool
}

// VersionSubgraphs is the subgraphs version declares (nil when it declares
// none, as every Definition v1 does) and, for a version that declares some,
// whether it enriches people, read once per version as a reload reads them.
// A version whose files or subgraphs don't read is an error. Package
// sourceaccess expands subgraph grants from it.
func VersionSubgraphs(version *model.OntologyVersion) (*SubgraphMembers, bool, error) {
	read, err := readReloadMembers(version)
	return read.members, read.enriches, err
}

// readReloadMembers reads version's subgraphs and People enrichment item,
// kept in reloadMembersCache: a version's files never change, and the Loads
// page asks its current load's at every poll.
func readReloadMembers(version *model.OntologyVersion) (reloadMembers, error) {
	if len(version.Subgraphs) == 0 || version.Format != model.OntologyFormatAgentBundle {
		return reloadMembers{}, nil
	}
	sum := sha256.Sum256(version.Definition)
	if read, ok := reloadMembersCache.get(version.ID, sum); ok {
		return read, nil
	}
	var def Definition
	if err := json.Unmarshal(version.Definition, &def); err != nil {
		return reloadMembers{}, fmt.Errorf("read version %s: %w", version.ID, err)
	}
	members, err := ReadSubgraphMembers(def)
	if err != nil {
		return reloadMembers{}, fmt.Errorf("read version %s's subgraphs: %w", version.ID, err)
	}
	read := reloadMembers{members: members}
	if members != nil {
		item, err := ParseEnrichments(def.MappingsTOML)
		if err != nil {
			return reloadMembers{}, fmt.Errorf("read version %s's People enrichment item: %w", version.ID, err)
		}
		read.enriches = item != nil
	}
	reloadMembersCache.put(version.ID, sum, read)
	return read, nil
}

// reloadMembersCache keeps the newest reloadMembersCap versions read.
var reloadMembersCache = membersCache{byID: map[string]*list.Element{}, order: list.New()}

// reloadMembersCap is how many versions reloadMembersCache keeps.
const reloadMembersCap = 256

// membersCache is a least-recently-used cache of what readReloadMembers
// read, by version id. An entry holds only for the definition it was read
// from (its SHA-256): ids are unique, and a version's definition never
// changes, but this never trusts the second. A *SubgraphMembers is never
// changed once read, so callers share it.
type membersCache struct {
	mu    sync.Mutex
	order *list.List // of *membersEntry, the most recently used first
	byID  map[string]*list.Element
}

type membersEntry struct {
	id   string
	sum  [sha256.Size]byte
	read reloadMembers
}

func (c *membersCache) get(id string, sum [sha256.Size]byte) (reloadMembers, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.byID[id]
	if !ok || e.Value.(*membersEntry).sum != sum {
		return reloadMembers{}, false
	}
	c.order.MoveToFront(e)
	return e.Value.(*membersEntry).read, true
}

func (c *membersCache) put(id string, sum [sha256.Size]byte, read reloadMembers) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.byID[id]; ok {
		e.Value = &membersEntry{id: id, sum: sum, read: read}
		c.order.MoveToFront(e)
		return
	}
	c.byID[id] = c.order.PushFront(&membersEntry{id: id, sum: sum, read: read})
	for c.order.Len() > reloadMembersCap {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.byID, oldest.Value.(*membersEntry).id)
	}
}

// versionBlocked is why a version that declares subgraphs (read) can't have
// any of them reloaded, whatever its load: enriches when it enriches
// people, else sources when it maps a file that is gone or a source its
// generation doesn't name; both nil when none holds.
func versionBlocked(version int, read reloadMembers, gen *model.OntologyGeneration,
	gone []GoneDocumentTable) (enriches, sources *model.FoundryReloadRefusal) {
	if read.enriches {
		return model.FoundryReloadEnriches(version), nil
	}
	members := read.members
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
		return nil, model.FoundryReloadFileGone(GoneFileWords(g.Name), by)
	}
	for _, id := range mapped {
		if !named[id] {
			return nil, model.FoundryReloadNotGenerated(version)
		}
	}
	return nil, nil
}
