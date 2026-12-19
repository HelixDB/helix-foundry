package sourceaccess

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// subgraphs.go expands subgraph grants (access.Claims) into the targets
// they give: a grant of subgraph S of ontology O gives, of the version of
// O's current load, the tables S's mappings read, the sets its table files
// are in now and the sets its routes read, each only while every subgraph
// that reads it is held too. Nothing of it is stored: a new current load,
// or a table file moved, changes what a grant gives with no grant changed.
//
// Effective targets are a principal set's source grants and that
// expansion. Every check of what a grantee reads takes them (Targets);
// listing grants, and whether a principal holds any, read the rows raw.

// TargetStore is what effective targets are read from. A version's files and
// its generation are read only once per version (versionCache); the grants,
// which ontologies have a current load at which version, and where the table
// files are now are read at every call.
type TargetStore interface {
	ListFoundryAccessGrants(ctx context.Context, workspaceID string, principals []access.Principal) ([]model.FoundryAccessGrant, error)
	ListFoundryAccessSubgraphGrants(ctx context.Context, workspaceID string, principals []access.Principal) ([]model.FoundryAccessSubgraphGrant, error)
	ListFoundryCurrentLoadVersions(ctx context.Context, workspaceID string, ontologyIDs []string) (map[string]string, error)
	GetOntologyVersion(ctx context.Context, ontologyID, id string) (*model.OntologyVersion, error)
	GetOntologyGeneration(ctx context.Context, ontologyID, id string) (*model.OntologyGeneration, error)
	ListFoundryDocumentsByID(ctx context.Context, workspaceID string, ids []string) (map[string]*model.FoundryDocument, error)
}

// SubgraphGrantState is one subgraph grant and what it gives now.
type SubgraphGrantState struct {
	Grant model.FoundryAccessSubgraphGrant
	State access.SubgraphState
}

// ErrSubgraphsUnreadable is a version whose subgraphs can't be read: its
// files don't parse, or the engine would refuse its subgraphs. A grant of
// one of its subgraphs gives nothing (access.SubgraphUnreadable).
var ErrSubgraphsUnreadable = errors.New("the version's subgraphs can't be read")

// Version is what a version of an ontology says of its subgraphs:
// Members, nil for a version that declares none, whether it enriches people
// (People enrichment is never a subgraph's: its own grant gives it), and
// what its subgraphs read (Claims).
type Version struct {
	Members  *ontologyagent.SubgraphMembers
	Enriches bool
	Claims   access.Claims
}

// VersionClaims is what versionID of ontologyID, in workspaceID, says of
// its subgraphs, with each table file it maps in the set moves names for it
// (a move a preview asks about), else in the set it is in now. A version
// whose subgraphs can't be read, or that ontologyID doesn't have, is
// ErrSubgraphsUnreadable.
func VersionClaims(ctx context.Context, db TargetStore, workspaceID, ontologyID, versionID string, moves map[string]string) (Version, error) {
	read, err := readVersion(ctx, db, ontologyID, versionID)
	if err != nil {
		return Version{}, err
	}
	docs, err := tableFiles(ctx, db, workspaceID, read.fileSources())
	if err != nil {
		return Version{}, err
	}
	return Version{Members: read.members, Enriches: read.enriches, Claims: read.claims(docs, moves)}, nil
}

// Targets are what principals, in workspaceID, read: their source grants,
// then what their subgraph grants give (expanded at each ontology's
// current load, the principals' rows of an ontology held together), each
// target once; and every subgraph grant of theirs with what it gives now,
// as stored. A grant that can't be expanded gives nothing.
func Targets(ctx context.Context, db TargetStore, workspaceID string, principals []access.Principal) ([]access.Target, []SubgraphGrantState, error) {
	grants, err := db.ListFoundryAccessGrants(ctx, workspaceID, principals)
	if err != nil {
		return nil, nil, fmt.Errorf("read grants: %w", err)
	}
	targets := make([]access.Target, len(grants))
	for i, g := range grants {
		targets[i] = g.Target
	}
	rows, err := db.ListFoundryAccessSubgraphGrants(ctx, workspaceID, principals)
	if err != nil {
		return nil, nil, fmt.Errorf("read subgraph grants: %w", err)
	}
	if len(rows) == 0 {
		return targets, nil, nil
	}
	held := map[string]access.SubgraphSet{}
	for _, row := range rows {
		if held[row.Ref.OntologyID] == nil {
			held[row.Ref.OntologyID] = access.SubgraphSet{}
		}
		held[row.Ref.OntologyID][row.Ref.Subgraph] = struct{}{}
	}
	ontologies := slices.Sorted(maps.Keys(held))
	current, err := db.ListFoundryCurrentLoadVersions(ctx, workspaceID, ontologies)
	if err != nil {
		return nil, nil, fmt.Errorf("read current loads: %w", err)
	}
	// Each ontology's state, until its claims are read: absent from read
	// and from states, it has no current load.
	read := map[string]versionReads{}
	unreadable := map[string]bool{}
	var files []string
	for _, o := range ontologies {
		versionID, ok := current[o]
		if !ok {
			continue
		}
		switch r, err := readVersion(ctx, db, o, versionID); {
		case errors.Is(err, ErrSubgraphsUnreadable):
			unreadable[o] = true
		case err != nil:
			return nil, nil, err
		default:
			read[o] = r
			files = append(files, r.fileSources()...)
		}
	}
	docs, err := tableFiles(ctx, db, workspaceID, files)
	if err != nil {
		return nil, nil, err
	}
	claims := map[string]access.Claims{}
	for _, o := range ontologies {
		if r, ok := read[o]; ok && r.members != nil {
			claims[o] = r.claims(docs, nil)
			targets = append(targets, claims[o].Expand(held[o])...)
		}
	}
	states := make([]SubgraphGrantState, len(rows))
	for i, row := range rows {
		o, name := row.Ref.OntologyID, row.Ref.Subgraph
		var state access.SubgraphState
		_, loaded := current[o]
		r := read[o]
		switch _, declared := r.member(name); {
		case !loaded:
			state = access.SubgraphNoCurrentLoad{}
		case unreadable[o]:
			state = access.SubgraphUnreadable{}
		case !declared:
			state = access.SubgraphNotInVersion{}
		default:
			state = claims[o].StateOf(name)
		}
		states[i] = SubgraphGrantState{Grant: row, State: state}
	}
	return compactTargets(targets), states, nil
}

// compactTargets is targets with each one kept the first time it appears.
func compactTargets(targets []access.Target) []access.Target {
	seen := make(map[access.Target]bool, len(targets))
	return slices.DeleteFunc(targets, func(t access.Target) bool {
		if seen[t] {
			return true
		}
		seen[t] = true
		return false
	})
}

// Targets are principals' effective targets in workspaceID (the package's
// Targets), read once per principal set for the call: a call checks what a
// grantee reads several times, and each must see one moment of it.
func (r *Reads) Targets(ctx context.Context, workspaceID string, principals []access.Principal) ([]access.Target, []SubgraphGrantState, error) {
	key := targetsKey(workspaceID, principals)
	r.mu.Lock()
	memo, ok := r.targets[key]
	r.mu.Unlock()
	if ok {
		return slices.Clone(memo.targets), slices.Clone(memo.states), nil
	}
	targets, states, err := Targets(ctx, r.db, workspaceID, principals)
	if err != nil {
		return nil, nil, err
	}
	r.mu.Lock()
	r.targets[key] = targetsMemo{targets: targets, states: states}
	r.mu.Unlock()
	return slices.Clone(targets), slices.Clone(states), nil
}

type targetsMemo struct {
	targets []access.Target
	states  []SubgraphGrantState
}

// targetsKey names a principal set in a workspace, whatever their order.
func targetsKey(workspaceID string, principals []access.Principal) string {
	names := make([]string, len(principals))
	for i, p := range principals {
		names[i] = p.Kind.String() + ":" + p.ID
	}
	slices.Sort(names)
	return workspaceID + "\x00" + strings.Join(slices.Compact(names), "\x00")
}

// versionReads is what never changes of a version, as subgraph grants
// read it: its subgraphs (nil when it declares none), whether it enriches
// people, its generation's tables by source id, the table files it was
// drafted from (whose source id is their document id) and its scope.
type versionReads struct {
	members  *ontologyagent.SubgraphMembers
	enriches bool
	tables   map[string]access.TableRef
	files    map[string]bool
	scope    []string
}

// member is the subgraph name of the version, and whether it declares it.
func (v versionReads) member(name string) (ontologyagent.SubgraphMember, bool) {
	if v.members == nil {
		return ontologyagent.SubgraphMember{}, false
	}
	return v.members.Member(name)
}

// fileSources are the table files the version's subgraphs' mappings read,
// sorted.
func (v versionReads) fileSources() []string {
	if v.members == nil {
		return nil
	}
	var out []string
	for _, m := range v.members.Members() {
		out = append(out, slices.DeleteFunc(m.Sources, func(id string) bool { return !v.files[id] })...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// claims are what the version's subgraphs read: a mapping's table, the set
// a table file is in (as moves has it, else docs, the files as they are
// now), a route's sets, every set of the scope for a route reading all. A
// source that resolves to nothing (no generation table, a table file gone)
// is counted unresolved for its subgraph, and its mapping reads nothing.
// People enrichment, a connector whole and the workspace are never claimed.
func (v versionReads) claims(docs map[string]*model.FoundryDocument, moves map[string]string) access.Claims {
	var c access.Claims
	if v.members == nil {
		return c
	}
	for _, m := range v.members.Members() {
		for _, src := range m.Sources {
			ref, table := v.tables[src]
			set, moved := moves[src]
			if d := docs[src]; !moved && d != nil && d.DeletedAt == nil {
				set = d.SetID
			}
			switch {
			case table:
				c.Claim(access.TableTarget(ref.ConnectorID, ref.Table), m.Name)
			case v.files[src] && set != "":
				c.Claim(access.DocumentSetTarget(set), m.Name)
			default:
				c.Unresolve(m.Name)
			}
		}
		sets := m.Sets
		if m.AllSets {
			sets = append(sets, v.scope...)
		}
		for _, set := range sets {
			c.Claim(access.DocumentSetTarget(set), m.Name)
		}
	}
	return c
}

// tableFiles are the documents of ids, deleted or not; none for no ids.
func tableFiles(ctx context.Context, db TargetStore, workspaceID string, ids []string) (map[string]*model.FoundryDocument, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	docs, err := db.ListFoundryDocumentsByID(ctx, workspaceID, ids)
	if err != nil {
		return nil, fmt.Errorf("read table files: %w", err)
	}
	return docs, nil
}

// readVersion is versionID of ontologyID as subgraph grants read it, from
// versionCache, else from db: ErrSubgraphsUnreadable for one whose
// subgraphs can't be read or that ontologyID doesn't have (the second is
// not kept: a read racing the version's insert reads it next time).
func readVersion(ctx context.Context, db TargetStore, ontologyID, versionID string) (versionReads, error) {
	key := ontologyID + "/" + versionID
	if read, ok := versionCache.get(key); ok {
		return read.versionReads, read.err
	}
	version, err := db.GetOntologyVersion(ctx, ontologyID, versionID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return versionReads{}, fmt.Errorf("version %s: %w", versionID, ErrSubgraphsUnreadable)
	case err != nil:
		return versionReads{}, fmt.Errorf("read version %s: %w", versionID, err)
	}
	members, enriches, err := ontologyagent.VersionSubgraphs(version)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrSubgraphsUnreadable, err)
		versionCache.put(key, cachedVersion{err: err})
		return versionReads{}, err
	}
	read := versionReads{members: members, enriches: enriches, tables: map[string]access.TableRef{}, files: map[string]bool{}}
	if version.DocumentSetIDs != nil {
		read.scope = slices.Clone(*version.DocumentSetIDs)
	}
	if members != nil && version.GenerationID != nil {
		gen, err := db.GetOntologyGeneration(ctx, ontologyID, *version.GenerationID)
		switch {
		case errors.Is(err, foundrystore.ErrNotFound):
			// A version outlives its generation's row only by hand: its
			// mappings' sources then resolve to nothing.
		case err != nil:
			return versionReads{}, fmt.Errorf("read version %s's generation: %w", versionID, err)
		default:
			for _, t := range gen.Input.Tables {
				read.tables[ontologyagent.TableSourceID(t.ConnectorID, t.Table)] = access.TableRef{ConnectorID: t.ConnectorID, Table: t.Table}
			}
			for _, d := range gen.Input.Documents {
				read.files[d.ID] = true
			}
		}
	}
	versionCache.put(key, cachedVersion{versionReads: read})
	return read, nil
}

// cachedVersion is a version's reads, or why its subgraphs can't be read.
type cachedVersion struct {
	versionReads
	err error
}

// versionCacheCap is how many versions versionCache keeps.
const versionCacheCap = 512

// versionCache keeps the newest versionCacheCap versions read, by
// ontology and version id. Only what never changes is kept: a version's files, generation and
// scope are fixed once it is stored. Which load is current, the grants and
// where each table file is now are read at every call, never kept. Package
// level, as a Reads lasts one call.
var versionCache = lru{byID: map[string]*list.Element{}, order: list.New()}

// lru is a least-recently-used cache of cachedVersions by id.
type lru struct {
	mu    sync.Mutex
	order *list.List // of *lruEntry, the most recently used first
	byID  map[string]*list.Element
}

type lruEntry struct {
	id   string
	read cachedVersion
}

func (c *lru) get(id string) (cachedVersion, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.byID[id]
	if !ok {
		return cachedVersion{}, false
	}
	c.order.MoveToFront(e)
	return e.Value.(*lruEntry).read, true
}

func (c *lru) put(id string, read cachedVersion) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.byID[id]; ok {
		e.Value = &lruEntry{id: id, read: read}
		c.order.MoveToFront(e)
		return
	}
	c.byID[id] = c.order.PushFront(&lruEntry{id: id, read: read})
	for c.order.Len() > versionCacheCap {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.byID, oldest.Value.(*lruEntry).id)
	}
}
