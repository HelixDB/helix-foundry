package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// A reload brings subgraphs of an ontology's current load up to date in
// place (FoundryGraphJobReload): the tables the selection's mappings read at
// their newest snapshots, every other table the version maps at the
// snapshot the load holds, so nothing outside the selection moves. With a
// version to remap from, it also moves the load to the ontology's current
// version, when that differs from the load's only inside the selection.

// FoundryReload is a reload job's selection, and for a remap the version the
// load moves from. Only NewFoundryReload makes one, so its names are 1 to
// MaxSubgraphs valid subgraph names, distinct and sorted; the zero
// FoundryReload is no selection and is never stored.
type FoundryReload struct {
	subgraphs []string
	from      *string
}

// ErrFoundryReloadSubgraphs is NewFoundryReload's refusal of a selection of
// no names, too many, one named twice or a name no subgraph can have, in the
// API's words.
var ErrFoundryReloadSubgraphs = fmt.Errorf("subgraphs: name 1 to %d different subgraphs", MaxSubgraphs)

// NewFoundryReload is a reload of subgraphs, sorted: 1 to MaxSubgraphs of
// them, each a valid subgraph name (ValidSubgraphName) and each once. from,
// when given, is the version a remap moves the load from, the load's own.
// Whether the version declares the names is the plan's to check
// (FoundryReloadPlan).
//
//	r, _ := NewFoundryReload([]string{"usage", "billing"}, nil)
//	r.Subgraphs() // ["billing", "usage"]
//	_, err := NewFoundryReload([]string{"billing", "billing"}, nil)
//	// err: subgraphs: name 1 to 16 different subgraphs
func NewFoundryReload(subgraphs []string, from *string) (FoundryReload, error) {
	sorted := slices.Sorted(slices.Values(subgraphs))
	if len(sorted) == 0 || len(sorted) > MaxSubgraphs || len(slices.Compact(slices.Clone(sorted))) != len(sorted) ||
		slices.ContainsFunc(sorted, func(n string) bool { return !ValidSubgraphName(n) }) {
		return FoundryReload{}, ErrFoundryReloadSubgraphs
	}
	if from != nil && *from == "" {
		return FoundryReload{}, errors.New("a remap names the version the load moves from")
	}
	r := FoundryReload{subgraphs: sorted}
	if from != nil {
		version := *from
		r.from = &version
	}
	return r, nil
}

// Subgraphs is the selection's names, sorted; the caller may change what it
// gets.
func (r FoundryReload) Subgraphs() []string { return slices.Clone(r.subgraphs) }

// RemapFrom is the version a remap moves the load from, and whether the
// reload is one.
func (r FoundryReload) RemapFrom() (string, bool) {
	if r.from == nil {
		return "", false
	}
	return *r.from, true
}

// Covers reports whether subgraph is one the reload selects.
//
//	r, _ := NewFoundryReload([]string{"billing"}, nil)
//	r.Covers("billing") // true
//	r.Covers("core")    // false
func (r FoundryReload) Covers(subgraph string) bool {
	_, found := slices.BinarySearch(r.subgraphs, subgraph)
	return found
}

// Equal reports whether two reloads select the same subgraphs and remap from
// the same version, if either does: a client token replays only such a
// reload.
func (r FoundryReload) Equal(other FoundryReload) bool {
	from, remap := r.RemapFrom()
	otherFrom, otherRemap := other.RemapFrom()
	return slices.Equal(r.subgraphs, other.subgraphs) && remap == otherRemap && from == otherFrom
}

// FoundryTableRef names a connector's table.
type FoundryTableRef struct {
	ConnectorID string
	Table       string
}

// FoundryReloadRead is what a reload pins of one table its version's
// generation names.
type FoundryReloadRead int

const (
	// FoundryReloadFresh is a table a mapping of the selection reads: pinned
	// at its newest snapshot, which it must have.
	FoundryReloadFresh FoundryReloadRead = iota + 1
	// FoundryReloadHeld is a table only mappings outside the selection read:
	// pinned where the load holds it, which it must.
	FoundryReloadHeld
	// FoundryReloadCarried is a table no mapping reads: the load's pin is
	// kept when it has one, so a later version that maps it reads what the
	// load holds; it is left out otherwise.
	FoundryReloadCarried
)

// FoundryReloadTable is one table of a reload's plan.
type FoundryReloadTable struct {
	FoundryTableRef
	Read FoundryReloadRead
	// By names a subgraph that reads the table, for a refusal's words: one of
	// the selection for FoundryReloadFresh, one outside it for
	// FoundryReloadHeld, "" when none (a carried table, or one only a mapping
	// that belongs to no subgraph reads).
	By string
}

// FoundryReloadPlan is what a reload of version VersionID reads, worked out
// from the version's files and its generation (ontologyagent.PlanReload),
// which never change: the store checks under the ontology's lock that the
// version is still the one to reload into (the load's, or for a remap the
// ontology's current), then pins its tables.
type FoundryReloadPlan struct {
	Reload FoundryReload
	// VersionID is the version the reload writes, and Version its number.
	VersionID string
	Version   int
	// Refused is why the version can't be reloaded at all: it declares no
	// subgraphs (or, for a remap, the load's version doesn't), it declares
	// none of a selected name, or it enriches people. The store says it
	// after the load's own refusals.
	Refused *FoundryReloadRefusal
	// SourcesRefused is why the version's sources can't be read as a reload
	// reads them: a file it maps is gone, or it maps a source its generation
	// doesn't name. The store says it after the load's lack of positions.
	SourcesRefused *FoundryReloadRefusal
	// Tables are the tables the version's generation names, each once.
	Tables []FoundryReloadTable
}

// FoundryReloadRefusal is a reload that can't be queued now, and why, in
// words for the person (the API shows them as they are).
type FoundryReloadRefusal struct {
	// Invalid marks a request that asks what can't be (INVALID_ARGUMENT);
	// otherwise the ontology's state refuses it now (FAILED_PRECONDITION).
	Invalid bool
	Message string
}

func (r *FoundryReloadRefusal) Error() string { return r.Message }

func refusedNow(format string, args ...any) *FoundryReloadRefusal {
	return &FoundryReloadRefusal{Message: fmt.Sprintf(format, args...)}
}

// The reload's refusals, as §5.4 of the layer's spec words them.
var (
	// FoundryReloadTokenReused is a client token a job of another kind,
	// load, selection or version holds.
	FoundryReloadTokenReused = &FoundryReloadRefusal{Invalid: true, Message: "client_token was already used for another job"}
	// FoundryReloadNotCurrent is a load other than the ontology's current one.
	FoundryReloadNotCurrent = refusedNow("only the current load can be reloaded; make this load current first")
	// FoundryReloadNoPositions is a load with no table snapshots recorded.
	FoundryReloadNoPositions = refusedNow("this load was written before Helix recorded its tables' snapshots; " +
		"load it again in full once, then reload its subgraphs")
	// FoundryReloadHealing is a load a suggestion's "Add this link" is
	// moving, or whose last such move failed after it was sent.
	FoundryReloadHealing = refusedNow("a suggested link is being added to this load; reload once it ends, or load it again in full")
)

// FoundryReloadNotServable refuses a load that is neither ready nor partial.
func FoundryReloadNotServable(status FoundryLoadStatus) *FoundryReloadRefusal {
	return refusedNow("this load is %s; a subgraph can be reloaded only into a ready or partial load", loadStatusWords(status))
}

// loadStatusWords says a load's status as a person reads it.
func loadStatusWords(status FoundryLoadStatus) string {
	switch status {
	case FoundryLoadWriting:
		return "being written"
	case FoundryLoadDeleting:
		return "being deleted"
	case FoundryLoadDeleteFailed:
		return "failing to be deleted"
	default:
		return string(status)
	}
}

// FoundryReloadWhole refuses a version that declares no subgraphs.
func FoundryReloadWhole(version int) *FoundryReloadRefusal {
	return refusedNow("v%d declares no subgraphs; load it again in full", version)
}

// FoundryReloadFromWhole refuses a remap from a load whose version, from,
// declares no subgraphs into version to.
func FoundryReloadFromWhole(from, to int) *FoundryReloadRefusal {
	return refusedNow("the current load's v%d declares no subgraphs; load v%d in full", from, to)
}

// FoundryReloadUnknown refuses a selected name the version doesn't declare.
func FoundryReloadUnknown(version int, name string) *FoundryReloadRefusal {
	return &FoundryReloadRefusal{Invalid: true, Message: fmt.Sprintf("v%d declares no subgraph `%s`", version, name)}
}

// FoundryReloadEnriches refuses a version that enriches people.
func FoundryReloadEnriches(version int) *FoundryReloadRefusal {
	return refusedNow("v%d enriches people, which only a full load applies; load it again in full", version)
}

// FoundryReloadNotCurrentVersion refuses a remap into a version that isn't
// the ontology's current one, version current.
func FoundryReloadNotCurrentVersion(current int) *FoundryReloadRefusal {
	return refusedNow("only the ontology's current version, v%d, can be reloaded into its current load", current)
}

// FoundryReloadNeverSynced refuses a table the selection reads that has no
// synced snapshot: table names it as people do ("<connector> / <table>"),
// subgraph the selected subgraph that reads it.
func FoundryReloadNeverSynced(table, subgraph string) *FoundryReloadRefusal {
	return refusedNow("%s has no synced data yet; sync it, then reload `%s`", table, subgraph)
}

// FoundryReloadPinMissing refuses a table the reload must read as the load
// holds it when the load holds no snapshot of it, or its connector was
// deleted; subgraph reads it ("" when only a mapping of no subgraph does).
func FoundryReloadPinMissing(table, subgraph string) *FoundryReloadRefusal {
	if subgraph == "" {
		return refusedNow("the load holds no snapshot of %s; load it again in full", table)
	}
	return refusedNow("the load holds no snapshot of %s, which `%s` reads; load it again in full", table, subgraph)
}

// FoundryReloadFileGone refuses a version that maps a file that is gone:
// words are the graph worker's for it, subgraph the one whose mapping reads
// it ("" when none).
func FoundryReloadFileGone(words, subgraph string) *FoundryReloadRefusal {
	if subgraph == "" {
		return refusedNow("%s", words)
	}
	return refusedNow("%s (subgraph `%s`)", words, subgraph)
}

// FoundryReloadNotGenerated refuses a version whose mappings read a source
// its generation doesn't name.
func FoundryReloadNotGenerated(version int) *FoundryReloadRefusal {
	return refusedNow("v%d maps a table its generation doesn't name; load it in full", version)
}

// FoundryLoadSubgraphStatus is where one subgraph of the current load stands:
// SubgraphReady, SubgraphPartial, SubgraphFailed or SubgraphReloading.
type FoundryLoadSubgraphStatus interface{ subgraphStatus() }

// SubgraphReady is a subgraph the newest job that covers it wrote, with no
// document of its routes left waiting.
type SubgraphReady struct {
	JobID    string
	Kind     FoundryGraphJobKind
	LoadedAt time.Time
}

// SubgraphPartial is a subgraph whose routes still wait for Waiting
// documents, read again or never read, after the newest job that covers it.
type SubgraphPartial struct {
	JobID    string
	Kind     FoundryGraphJobKind
	LoadedAt time.Time
	Waiting  int
}

// SubgraphFailed is a subgraph the newest job that covers it failed:
// RefreshLoadID is the full load Helix queued after a reload that may have
// written, nil when it queued none.
type SubgraphFailed struct {
	JobID         string
	Kind          FoundryGraphJobKind
	EndedAt       time.Time
	Error         string
	RefreshLoadID *string
}

// SubgraphReloading is a subgraph a live job of the load covers.
type SubgraphReloading struct {
	JobID string
	Kind  FoundryGraphJobKind
}

func (SubgraphReady) subgraphStatus()     {}
func (SubgraphPartial) subgraphStatus()   {}
func (SubgraphFailed) subgraphStatus()    {}
func (SubgraphReloading) subgraphStatus() {}

// FoundryLoadSubgraph is one subgraph of the current load, as its status row
// shows it.
type FoundryLoadSubgraph struct {
	Name   string
	Status FoundryLoadSubgraphStatus
	// Tables are how many connector tables its mappings read, TablesBehind
	// how many of them have a newer snapshot than the load holds.
	Tables, TablesBehind int
	// DocumentsWaiting are its routes' documents the load waits for: never
	// read, or owed a read again by a remap.
	DocumentsWaiting int
	// SharedWith are the other subgraphs whose mappings read one of its
	// sources, sorted: a reload of it diffs their streams of those too.
	SharedWith []string
	// Blocked is why Reload can't run, in words; nil when it can.
	Blocked *string
	// Unsettled is how many rows the covering job's Ingest left waiting for
	// entities another subgraph removed (contract 4.50.0's settled).
	Unsettled uint64
}

// FoundrySubgraphReads is what one subgraph of a version reads, as the
// status rows count it.
type FoundrySubgraphReads struct {
	Name string
	// Tables are the connector tables of the version's generation its
	// mappings read, sorted.
	Tables []FoundryTableRef
	// Sets are the document sets its routes read; AllSets, every set of the
	// version's scope.
	Sets    []string
	AllSets bool
	// SharedWith are the other subgraphs whose mappings read one of its
	// sources, sorted.
	SharedWith []string
}

// FoundryReloadReads is what each subgraph of version VersionID reads
// (ontologyagent.SubgraphReads), in name order, and Blocked, why none of
// them can be reloaded by the version's files alone ("" when they can).
type FoundryReloadReads struct {
	VersionID string
	Subgraphs []FoundrySubgraphReads
	Blocked   string
}

// FoundryLoadSubgraphFacts is what the store reads to say where each
// subgraph of the current load stands (SubgraphStatuses).
type FoundryLoadSubgraphFacts struct {
	Load *FoundryLoad
	// Whole is the load's newest ended load or apply job, which covers every
	// subgraph; nil when none ended (or none is left).
	Whole *FoundryGraphJob
	// Reloads are the load's reload jobs created after Whole, newest first,
	// live ones included: enough of them that each subgraph's newest ended
	// one is among them, if it has one.
	Reloads []*FoundryGraphJob
	// Live is the ontology's live job, nil when none.
	Live *FoundryGraphJob
	// Pins are the snapshots the load holds, and Newest each table's newest
	// synced snapshot, of the connector tables the subgraphs read.
	Pins   map[FoundryTableRef]FoundryLoadSource
	Newest map[FoundryTableRef]FoundryLoadSource
	// Waiting are the documents the load waits for, never read or owed a
	// read again by a remap, by the set they joined it with.
	Waiting map[string]int
	// Refreshes are the full loads queued after failed reloads, by the
	// reload's job id.
	Refreshes map[string]string
	// Positions says the load records the snapshots of its tables.
	Positions bool
}

// SubgraphStatuses says where each subgraph reads names stands in the
// current load facts describe, in reads' order:
//   - reloading, while a live job of the load covers it: a reload selecting
//     it, or a load or apply job of the load;
//   - else as the newest ended job that covers it ended (Whole, or a reload
//     selecting it created after it; a cancelled reload covers nothing):
//     failed when it failed; else partial while documents of its routes
//     wait, ready once none does, so an extract that reads them later turns
//     partial into ready.
//
// Blocked says why Reload can't run: the version's own reason
// (reads.Blocked), else a load that records no table snapshots, else one
// that is neither ready nor partial.
func SubgraphStatuses(reads FoundryReloadReads, facts FoundryLoadSubgraphFacts) []FoundryLoadSubgraph {
	var blocked *string
	switch {
	case reads.Blocked != "":
		blocked = &reads.Blocked
	case !facts.Positions:
		blocked = &FoundryReloadNoPositions.Message
	case !facts.Load.Status.Servable():
		blocked = &FoundryReloadNotServable(facts.Load.Status).Message
	}
	allWaiting := 0
	for _, n := range facts.Waiting {
		allWaiting += n
	}
	out := make([]FoundryLoadSubgraph, 0, len(reads.Subgraphs))
	for _, s := range reads.Subgraphs {
		row := FoundryLoadSubgraph{Name: s.Name, Tables: len(s.Tables), SharedWith: slices.Clone(s.SharedWith), Blocked: blocked}
		for _, t := range s.Tables {
			newest, synced := facts.Newest[t]
			pin, pinned := facts.Pins[t]
			if synced && (!pinned || newest.S3Key != pin.S3Key || newest.ChangeSeq != pin.ChangeSeq) {
				row.TablesBehind++
			}
		}
		if s.AllSets {
			row.DocumentsWaiting = allWaiting
		} else {
			for _, set := range s.Sets {
				row.DocumentsWaiting += facts.Waiting[set]
			}
		}
		covering := facts.covering(s.Name)
		switch live := facts.Live; {
		case live != nil && live.LoadID == facts.Load.ID && covers(live, s.Name):
			row.Status = SubgraphReloading{JobID: live.ID, Kind: live.Kind}
		case covering == nil:
			// A load whose load job is gone reads as its row says.
			row.Status = subgraphSettled(facts.Load.ID, FoundryGraphJobLoad, facts.Load.FinishedAt, row.DocumentsWaiting)
		case covering.Status == FoundryGraphJobFailed:
			failed := SubgraphFailed{JobID: covering.ID, Kind: covering.Kind, Error: deref(covering.Error)}
			if covering.FinishedAt != nil {
				failed.EndedAt = *covering.FinishedAt
			}
			if refresh, ok := facts.Refreshes[covering.ID]; ok {
				failed.RefreshLoadID = &refresh
			}
			row.Status = failed
		default:
			row.Status = subgraphSettled(covering.ID, covering.Kind, covering.FinishedAt, row.DocumentsWaiting)
		}
		if covering != nil {
			row.Unsettled = ReportUnsettled(covering.Report)
		}
		out = append(out, row)
	}
	return out
}

// covering is the newest ended job of the load that covers subgraph, nil
// when none does.
func (f FoundryLoadSubgraphFacts) covering(subgraph string) *FoundryGraphJob {
	for _, job := range f.Reloads {
		if !job.Status.Live() && job.Status != FoundryGraphJobCancelled && covers(job, subgraph) {
			return job
		}
	}
	return f.Whole
}

// covers reports whether job writes subgraph: a reload that selects it, or a
// load or apply job, which writes them all.
func covers(job *FoundryGraphJob, subgraph string) bool {
	switch job.Kind {
	case FoundryGraphJobLoad, FoundryGraphJobApply:
		return true
	case FoundryGraphJobReload:
		return job.Reload != nil && job.Reload.Covers(subgraph)
	default:
		return false
	}
}

// subgraphSettled is a subgraph a job ended writing: partial while waiting
// documents remain, ready otherwise.
func subgraphSettled(jobID string, kind FoundryGraphJobKind, finished *time.Time, waiting int) FoundryLoadSubgraphStatus {
	var at time.Time
	if finished != nil {
		at = *finished
	}
	if waiting > 0 {
		return SubgraphPartial{JobID: jobID, Kind: kind, LoadedAt: at, Waiting: waiting}
	}
	return SubgraphReady{JobID: jobID, Kind: kind, LoadedAt: at}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ReportUnsettled reads, from a graph job's report, how many rows its
// Ingest left waiting for entities another subgraph removed: the ingest
// result's settled.unsettled (contract 4.50.0). A report without it, or one
// that doesn't read, says none.
//
//	ReportUnsettled(json.RawMessage(`{"ingest": {"status": "done", "settled": {"unsettled": 3}}}`)) // 3
func ReportUnsettled(report json.RawMessage) uint64 {
	var r struct {
		Ingest struct {
			Settled struct {
				Unsettled uint64 `json:"unsettled"`
			} `json:"settled"`
		} `json:"ingest"`
	}
	if len(report) == 0 || json.Unmarshal(report, &r) != nil {
		return 0
	}
	return r.Ingest.Settled.Unsettled
}

// FoundryReloadRefreshToken is the client token of the full refresh load a
// failed reload's end queues, from the reload job's id: the status rows find
// that load by it.
//
//	FoundryReloadRefreshToken("01J") // "reload-refresh:01J"
func FoundryReloadRefreshToken(reloadJobID string) string {
	return foundryReloadRefreshPrefix + reloadJobID
}

const foundryReloadRefreshPrefix = "reload-refresh:"

// FoundryReloadOfRefresh is the reload job a refresh load's client token
// names, and whether it names one.
func FoundryReloadOfRefresh(token string) (string, bool) {
	return strings.CutPrefix(token, foundryReloadRefreshPrefix)
}

// FoundryRemapReread is which of a load's documents a remap reads again, as
// the engine's marker_moved names routes (contract 4.50.0) and the worker
// works out the sets they read in either version: every document of the
// load (a route reads every set), or those of Sets. Only
// FoundryRemapRereadAll and FoundryRemapRereadSets make one, so it is never
// both.
type FoundryRemapReread struct {
	all  bool
	sets []string
}

// FoundryRemapRereadAll reads again every document the load holds.
func FoundryRemapRereadAll() FoundryRemapReread { return FoundryRemapReread{all: true} }

// FoundryRemapRereadSets reads again the documents the load holds of sets,
// sorted and once each; none reads nothing again.
//
//	FoundryRemapRereadSets([]string{"b", "a", "b"}).Sets() // [a b]
func FoundryRemapRereadSets(sets []string) FoundryRemapReread {
	sorted := slices.Clone(sets)
	slices.Sort(sorted)
	return FoundryRemapReread{sets: slices.Compact(sorted)}
}

// All reports whether every document of the load is read again.
func (r FoundryRemapReread) All() bool { return r.all }

// Sets are the sets whose documents are read again, sorted; none when All.
func (r FoundryRemapReread) Sets() []string { return slices.Clone(r.sets) }

// None reports whether nothing is read again.
func (r FoundryRemapReread) None() bool { return !r.all && len(r.sets) == 0 }
