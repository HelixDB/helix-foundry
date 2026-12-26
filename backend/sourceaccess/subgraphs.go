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
// that reads it is held too, and nothing of a connector or set deleted
// since, though the load still holds it. Nothing of it is stored: a new
// current load, or a table file moved, changes what a grant gives with no
// grant changed.
//
// Effective targets are a principal set's source grants and that
// expansion. Every check of what a grantee reads takes them (Targets);
// listing grants, and whether a principal holds any, read the rows raw.

// TargetStore is what effective targets are read from. A split version's
// files and its generation are read only once per version (versionCache),
// and a version that declares no subgraphs only by its stored list; the grants,
// which ontologies have a current load at which version, which connectors and
// sets are live, and where the table files are now are read at every call.
type TargetStore interface {
	ListFoundryAccessGrants(ctx context.Context, workspaceID string, principals []access.Principal) ([]model.FoundryAccessGrant, error)
	ListFoundryAccessSubgraphGrants(ctx context.Context, workspaceID string, principals []access.Principal) ([]model.FoundryAccessSubgraphGrant, error)
	ListFoundryCurrentLoadVersions(ctx context.Context, workspaceID string, ontologyIDs []string) (map[string]string, error)
	GetOntologyVersionSubgraphs(ctx context.Context, ontologyID, versionID string) ([]model.OntologyVersionSubgraph, error)
	GetOntologyVersion(ctx context.Context, ontologyID, id string) (*model.OntologyVersion, error)
	GetOntologyGeneration(ctx context.Context, ontologyID, id string) (*model.OntologyGeneration, error)
	ListFoundryDocumentsByID(ctx context.Context, workspaceID string, ids []string) (map[string]*model.FoundryDocument, error)
	ListConnectors(ctx context.Context, workspaceID string) ([]*model.Connector, error)
	ListFoundryLiveDocumentSetIDs(ctx context.Context, workspaceID string) ([]string, error)
}

// Live are a workspace's live connectors and document sets, by id: what a
// subgraph reads of any other, deleted since, it gives no one. The zero Live
// knows none, so a subgraph gives nothing under it. Read it with ReadLive.
type Live struct{ connectors, sets map[string]bool }

// ReadLive reads which of workspaceID's connectors and sets are live.
func ReadLive(ctx context.Context, db TargetStore, workspaceID string) (Live, error) {
	connectors, err := db.ListConnectors(ctx, workspaceID)
	if err != nil {
		return Live{}, fmt.Errorf("read connectors: %w", err)
	}
	sets, err := db.ListFoundryLiveDocumentSetIDs(ctx, workspaceID)
	if err != nil {
		return Live{}, fmt.Errorf("read document sets: %w", err)
	}
	out := Live{connectors: make(map[string]bool, len(connectors)), sets: make(map[string]bool, len(sets))}
	for _, c := range connectors {
		out.connectors[c.ID] = true
	}
	for _, id := range sets {
		out.sets[id] = true
	}
	return out, nil
}

// without is l once connectorID, which owns sets, is deleted with them; l is
// left as it is.
func (l Live) without(connectorID string, sets []string) Live {
	out := Live{connectors: maps.Clone(l.connectors), sets: maps.Clone(l.sets)}
	delete(out.connectors, connectorID)
	for _, id := range sets {
		delete(out.sets, id)
	}
	return out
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
// Members, nil for a version that declares none, Subgraphs, its subgraphs as
// stored (their descriptions and type counts), whether it enriches people
// (People enrichment is never a subgraph's: its own grant gives it), and
// what its subgraphs read (Claims).
type Version struct {
	Members   *ontologyagent.SubgraphMembers
	Subgraphs []model.OntologyVersionSubgraph
	Enriches  bool
	Claims    access.Claims
}

// VersionClaims is what versionID of ontologyID, in workspaceID, whose live
// connectors and sets are live, says of its subgraphs, with each table file
// it maps in the set it is in now. A version whose subgraphs can't be read,
// or that ontologyID doesn't have, is ErrSubgraphsUnreadable.
func VersionClaims(ctx context.Context, db TargetStore, live Live, workspaceID, ontologyID, versionID string) (Version, error) {
	read, err := readVersion(ctx, db, ontologyID, versionID)
	if err != nil {
		return Version{}, err
	}
	docs, err := tableFiles(ctx, db, workspaceID, read.fileSources())
	if err != nil {
		return Version{}, err
	}
	return Version{Members: read.members, Subgraphs: slices.Clone(read.subgraphs), Enriches: read.enriches,
		Claims: read.claims(live, docs, nil)}, nil
}

// Targets are what principals, in workspaceID, read: their source grants,
// then what their subgraph grants give (expanded at each ontology's
// current load, the principals' rows of an ontology held together), each
// target once; and every subgraph grant of theirs with what it gives now,
// as stored. A grant that can't be expanded gives nothing.
func Targets(ctx context.Context, db TargetStore, workspaceID string, principals []access.Principal) ([]access.Target, []SubgraphGrantState, error) {
	snap, err := ReadSnapshot(ctx, db, workspaceID, principals)
	if err != nil {
		return nil, nil, err
	}
	return snap.All(), snap.States(), nil
}

// Snapshot is grants as one read sees them: the source grants and subgraph
// grants of the principals read, and, for each ontology a subgraph grant
// names, what the version of its current load says of its subgraphs, with
// its table files where they are now and the connectors and sets live now.
// Read one with ReadSnapshot; WithVersion,
// WithMove and WithoutConnector are it as a change would leave it, for a
// preview. A Snapshot is never changed once made.
type Snapshot struct {
	workspaceID string
	grants      []model.FoundryAccessGrant
	rows        []model.FoundryAccessSubgraphGrant
	// current is each ontology's current load's version, for those rows
	// name that have one.
	current map[string]string
	// reads are the versions read, by ontology; one that has a current load
	// and no read is unreadable.
	reads map[string]versionReads
	// docs are the table files the versions read, as they are now; moves
	// the sets a change puts some of them in.
	docs  map[string]*model.FoundryDocument
	moves map[string]string
	// live are the workspace's live connectors and sets, less those a change
	// deletes.
	live Live
	// claims are what each ontology of reads gives, worked out once as the
	// snapshot is made (withClaims): every row's state, every principal's
	// targets and every loss or gain reads them, and a version's claims are
	// rebuilt from its files' sources each time otherwise.
	claims map[string]access.Claims
}

// ReadSnapshot reads principals' grants in workspaceID, every principal's
// for none, and what each ontology their subgraph grants name says of its
// subgraphs at its current load: a version is read once (versionCache),
// which load is current, what is live and where the table files are at every
// call.
func ReadSnapshot(ctx context.Context, db TargetStore, workspaceID string, principals []access.Principal) (*Snapshot, error) {
	grants, err := db.ListFoundryAccessGrants(ctx, workspaceID, principals)
	if err != nil {
		return nil, fmt.Errorf("read grants: %w", err)
	}
	rows, err := db.ListFoundryAccessSubgraphGrants(ctx, workspaceID, principals)
	if err != nil {
		return nil, fmt.Errorf("read subgraph grants: %w", err)
	}
	snap := &Snapshot{workspaceID: workspaceID, grants: grants, rows: rows, current: map[string]string{}, reads: map[string]versionReads{}}
	if len(rows) == 0 {
		return snap.withClaims(), nil
	}
	ontologies := snap.ontologies()
	if snap.current, err = db.ListFoundryCurrentLoadVersions(ctx, workspaceID, ontologies); err != nil {
		return nil, fmt.Errorf("read current loads: %w", err)
	}
	var files []string
	for _, o := range ontologies {
		versionID, ok := snap.current[o]
		if !ok {
			continue
		}
		switch r, err := readVersion(ctx, db, o, versionID); {
		case errors.Is(err, ErrSubgraphsUnreadable):
		case err != nil:
			return nil, err
		default:
			snap.reads[o] = r
			files = append(files, r.fileSources()...)
		}
	}
	if snap.live, err = ReadLive(ctx, db, workspaceID); err != nil {
		return nil, err
	}
	if snap.docs, err = tableFiles(ctx, db, workspaceID, files); err != nil {
		return nil, err
	}
	return snap.withClaims(), nil
}

// ontologies are those the snapshot's subgraph grants name, sorted.
func (s *Snapshot) ontologies() []string {
	names := make([]string, len(s.rows))
	for i, row := range s.rows {
		names[i] = row.Ref.OntologyID
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// WithVersion is the snapshot with versionID the version of ontologyID's
// current load, as making it current would leave it: a version whose
// subgraphs can't be read gives its ontology's grants nothing. The other
// ontologies are as they are.
func (s *Snapshot) WithVersion(ctx context.Context, db TargetStore, ontologyID, versionID string) (*Snapshot, error) {
	next := s.clone()
	next.current[ontologyID] = versionID
	delete(next.reads, ontologyID)
	if !slices.Contains(s.ontologies(), ontologyID) {
		return next.withClaims(), nil
	}
	switch r, err := readVersion(ctx, db, ontologyID, versionID); {
	case errors.Is(err, ErrSubgraphsUnreadable):
		return next.withClaims(), nil
	case err != nil:
		return nil, err
	default:
		next.reads[ontologyID] = r
		docs, err := tableFiles(ctx, db, s.workspaceID, r.fileSources())
		if err != nil {
			return nil, err
		}
		maps.Copy(next.docs, docs)
		return next.withClaims(), nil
	}
}

// WithMove is the snapshot with table file documentID in setID, as moving
// it would leave it.
func (s *Snapshot) WithMove(documentID, setID string) *Snapshot {
	next := s.clone()
	next.moves[documentID] = setID
	return next.withClaims()
}

// WithoutConnector is the snapshot as deleting connectorID, which owns
// sets, would leave it: the connector's grants and its tables', and the
// grants of its sets, are gone, and no subgraph gives any of them, as a
// snapshot read after the deletion says.
func (s *Snapshot) WithoutConnector(connectorID string, sets []string) *Snapshot {
	next := s.clone()
	next.live = s.live.without(connectorID, sets)
	next.grants = slices.DeleteFunc(next.grants, func(g model.FoundryAccessGrant) bool {
		return g.Target.ConnectorID() == connectorID || slices.Contains(sets, g.Target.DocumentSetID())
	})
	return next.withClaims()
}

// withClaims is s with each read ontology's claims worked out, as its
// reads, docs, moves and live leave them: the last step of making a
// snapshot, which is never changed after.
func (s *Snapshot) withClaims() *Snapshot {
	s.claims = make(map[string]access.Claims, len(s.reads))
	for o, r := range s.reads {
		if r.members != nil {
			s.claims[o] = r.claims(s.live, s.docs, s.moves)
		}
	}
	return s
}

func (s *Snapshot) clone() *Snapshot {
	next := *s
	next.grants = slices.Clone(s.grants)
	next.current, next.reads, next.moves = maps.Clone(s.current), maps.Clone(s.reads), maps.Clone(s.moves)
	next.docs = maps.Clone(s.docs)
	if next.moves == nil {
		next.moves = map[string]string{}
	}
	if next.docs == nil {
		next.docs = map[string]*model.FoundryDocument{}
	}
	return &next
}

// Live is what was live as ReadSnapshot read s, itself read only for
// subgraph grants: with none in s it is read from db now. For a snapshot as
// read, not one a change leaves (With*).
func (s *Snapshot) Live(ctx context.Context, db TargetStore) (Live, error) {
	if len(s.rows) == 0 {
		return ReadLive(ctx, db, s.workspaceID)
	}
	return s.live, nil
}

// Grants are the snapshot's source grants, as stored.
func (s *Snapshot) Grants() []model.FoundryAccessGrant { return slices.Clone(s.grants) }

// Principals are every principal holding a grant of either kind, each once,
// in the order of their first source grant, then of their first subgraph
// grant.
func (s *Snapshot) Principals() []access.Principal {
	var out []access.Principal
	for _, g := range s.grants {
		out = append(out, g.Principal)
	}
	for _, row := range s.rows {
		out = append(out, row.Principal)
	}
	seen := map[access.Principal]bool{}
	return slices.DeleteFunc(out, func(p access.Principal) bool {
		if seen[p] {
			return true
		}
		seen[p] = true
		return false
	})
}

// All is what every principal of the snapshot reads together: their source
// grants, then what their subgraph grants give, each ontology's held
// together, each target once.
func (s *Snapshot) All() []access.Target {
	return s.targets(func(access.Principal) bool { return true })
}

// Of is what p reads by its own grants alone (a user's teams' not
// included): its source grants and what its subgraph grants give.
func (s *Snapshot) Of(p access.Principal) []access.Target {
	return s.targets(func(q access.Principal) bool { return q == p })
}

func (s *Snapshot) targets(keep func(access.Principal) bool) []access.Target {
	var out []access.Target
	for _, g := range s.grants {
		if keep(g.Principal) {
			out = append(out, g.Target)
		}
	}
	held := map[string]access.SubgraphSet{}
	for _, row := range s.rows {
		if !keep(row.Principal) {
			continue
		}
		if held[row.Ref.OntologyID] == nil {
			held[row.Ref.OntologyID] = access.SubgraphSet{}
		}
		held[row.Ref.OntologyID][row.Ref.Subgraph] = struct{}{}
	}
	for _, o := range slices.Sorted(maps.Keys(held)) {
		out = append(out, s.Claims(o).Expand(held[o])...)
	}
	return compactTargets(out)
}

// Claims are what ontologyID's subgraphs read at its current load in the
// snapshot; none when it has no current load, or its version declares no
// subgraphs or can't be read. They are the snapshot's own, worked out once:
// read them, never change them.
func (s *Snapshot) Claims(ontologyID string) access.Claims {
	return s.claims[ontologyID]
}

// States are every subgraph grant of the snapshot, as stored, with what it
// gives.
func (s *Snapshot) States() []SubgraphGrantState {
	out := make([]SubgraphGrantState, len(s.rows))
	for i, row := range s.rows {
		out[i] = SubgraphGrantState{Grant: row, State: s.stateOf(row.Ref)}
	}
	return out
}

// Stops are the subgraph grants that give something in s and nothing in
// next because next's version of their ontology's current load lacks their
// subgraph or can't be read: what a change of version takes away by
// subgraph. next is s as a change leaves it (With*).
func (s *Snapshot) Stops(next *Snapshot) []model.FoundryAccessSubgraphGrant {
	var out []model.FoundryAccessSubgraphGrant
	for _, row := range s.rows {
		if !access.Gives(s.stateOf(row.Ref)) {
			continue
		}
		switch next.stateOf(row.Ref).(type) {
		case access.SubgraphNotInVersion, access.SubgraphUnreadable:
			out = append(out, row)
		}
	}
	return out
}

// Gain is a subgraph grant that gives more after a change: Added, the
// targets its principal reads through it after and reads by none of its
// own grants now, sorted.
type Gain struct {
	Grant model.FoundryAccessSubgraphGrant
	Added []access.Target
}

// Gains are the subgraph grants that give more in next, s as a change
// leaves it (With*), than in s, each with what its principal newly reads
// through it: a version made current that moves a table into a subgraph
// gives that table to every holder of the subgraph, workspace-wide.
func (s *Snapshot) Gains(next *Snapshot) []Gain {
	then := map[access.Principal]map[access.Target]bool{}
	later := map[access.Principal][]access.Target{}
	var out []Gain
	for _, row := range next.rows {
		p := row.Principal
		if then[p] == nil {
			then[p] = map[access.Target]bool{}
			for _, t := range s.Of(p) {
				then[p][t] = true
			}
			later[p] = next.Of(p)
		}
		claims := next.Claims(row.Ref.OntologyID)
		var added []access.Target
		for _, t := range later[p] {
			if !then[p][t] && claims.By[t].Has(row.Ref.Subgraph) {
				added = append(added, t)
			}
		}
		if len(added) > 0 {
			slices.SortFunc(added, access.CompareTargets)
			out = append(out, Gain{Grant: row, Added: added})
		}
	}
	return out
}

func (s *Snapshot) stateOf(ref model.SubgraphRef) access.SubgraphState {
	if _, loaded := s.current[ref.OntologyID]; !loaded {
		return access.SubgraphNoCurrentLoad{}
	}
	r, read := s.reads[ref.OntologyID]
	if !read {
		return access.SubgraphUnreadable{}
	}
	if _, declared := r.member(ref.Subgraph); !declared {
		return access.SubgraphNotInVersion{}
	}
	return s.Claims(ref.OntologyID).StateOf(ref.Subgraph)
}

// HeldSubgraphs are the subgraphs of ontologyID that states, a grantee's
// own and its teams' subgraph grants as they read now, give anything of: the
// subgraphs a grantee holding part of the ontology's load is told of, and
// may pick among. A grant that gives nothing (its subgraph gone from the
// version, or the version unreadable) holds none.
func HeldSubgraphs(ontologyID string, states []SubgraphGrantState) access.SubgraphSet {
	held := access.SubgraphSet{}
	for _, st := range states {
		if access.Gives(st.State) && st.Grant.Ref.OntologyID == ontologyID {
			held[st.Grant.Ref.Subgraph] = struct{}{}
		}
	}
	return held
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
	targets, states, err := Targets(ctx, callStore{Store: r.db, reads: r}, workspaceID, principals)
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
// read it: its subgraphs (nil when it declares none) and their stored list
// (descriptions, type counts), whether it enriches people, its generation's tables by source id, the table files it was
// drafted from (whose source id is their document id) and its scope.
type versionReads struct {
	members   *ontologyagent.SubgraphMembers
	subgraphs []model.OntologyVersionSubgraph
	enriches  bool
	tables    map[string]access.TableRef
	files     map[string]bool
	scope     []string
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

// claims are what the version's subgraphs read, in a workspace whose live
// connectors and sets are live: a mapping's table, the set a table file is
// in (as moves has it, else docs, the files as they are now), a route's
// sets, every live set of the scope for a route reading all. A source that
// resolves to nothing (no generation table, a connector, table file or set
// gone) is counted unresolved for its subgraph, and gives nothing. The set
// of a deleted table file stays its subgraph's all the same
// (access.Claims.ClaimDeleted): the load still holds the file's rows, which
// whoever is given the set reads. People enrichment, a connector whole and
// the workspace are never claimed.
func (v versionReads) claims(live Live, docs map[string]*model.FoundryDocument, moves map[string]string) access.Claims {
	var c access.Claims
	if v.members == nil {
		return c
	}
	for _, m := range v.members.Members() {
		for _, src := range m.Sources {
			ref, table := v.tables[src]
			file := docs[src]
			if !v.files[src] {
				file = nil
			}
			switch {
			case table && live.connectors[ref.ConnectorID]:
				c.Claim(access.TableTarget(ref.ConnectorID, ref.Table), m.Name)
			case table || file == nil:
				c.Unresolve(m.Name)
			case file.DeletedAt != nil:
				// It is in the set it was deleted in: nothing moves it.
				c.ClaimDeleted(access.DocumentSetTarget(file.SetID), m.Name)
			default:
				set, moved := moves[src]
				if !moved {
					set = file.SetID
				}
				if live.sets[set] {
					c.Claim(access.DocumentSetTarget(set), m.Name)
				} else {
					c.Unresolve(m.Name)
				}
			}
		}
		for _, set := range m.Sets {
			if live.sets[set] {
				c.Claim(access.DocumentSetTarget(set), m.Name)
			} else {
				c.Unresolve(m.Name)
			}
		}
		if m.AllSets {
			for _, set := range v.scope {
				if live.sets[set] {
					c.Claim(access.DocumentSetTarget(set), m.Name)
				}
			}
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
// versionCache, else from db (none, uncached, for one whose stored list
// declares no subgraphs): ErrSubgraphsUnreadable for one whose
// subgraphs can't be read or that ontologyID doesn't have (the second is
// not kept: a read racing the version's insert reads it next time).
func readVersion(ctx context.Context, db TargetStore, ontologyID, versionID string) (versionReads, error) {
	key := ontologyID + "/" + versionID
	if read, ok := versionCache.get(key); ok {
		return read.versionReads, read.err
	}
	// A version that declares no subgraphs says nothing of them: its stored
	// list says so without its files (agent drafts run to megabytes), and it
	// isn't kept, so whole versions never push split ones out of the cache.
	switch declared, err := db.GetOntologyVersionSubgraphs(ctx, ontologyID, versionID); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return versionReads{}, fmt.Errorf("version %s: %w", versionID, ErrSubgraphsUnreadable)
	case err != nil:
		return versionReads{}, fmt.Errorf("read version %s's subgraphs: %w", versionID, err)
	case len(declared) == 0:
		return versionReads{}, nil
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
	read := versionReads{members: members, subgraphs: slices.Clone(version.Subgraphs), enriches: enriches, tables: map[string]access.TableRef{},
		files: map[string]bool{}}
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
