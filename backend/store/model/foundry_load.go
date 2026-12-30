package model

import (
	"fmt"
	"time"
)

// FoundryLoadOrigin is what created a load.
type FoundryLoadOrigin string

const (
	FoundryLoadByUser FoundryLoadOrigin = "user"
	// FoundryLoadByRefresh is a load a changed table queued.
	FoundryLoadByRefresh FoundryLoadOrigin = "refresh"
	// FoundryLoadStaged is a load a person started beside the current load
	// that its end never makes current: it waits, written, for them to make
	// it current (when it becomes FoundryLoadByUser) or discard it. A failed
	// or deleted one keeps the origin; it is pending only while writing,
	// ready or partial.
	FoundryLoadStaged FoundryLoadOrigin = "staged"
)

// FoundryRebuildToken prefixes the client token of a rebuild's load job
// (store.QueueFoundryRebuild): a refresh load that writes again, with a
// later engine, a current load an earlier one wrote. Telling it from other
// refreshes, the graph worker doesn't measure it as apply drift, and the
// store counts the rebuilds of a load that ended without replacing it.
const FoundryRebuildToken = "rebuild:"

// FoundryLoadStatus is where a load is in its life.
type FoundryLoadStatus string

const (
	// FoundryLoadWriting is a load whose load job is live.
	FoundryLoadWriting FoundryLoadStatus = "writing"
	// FoundryLoadReady is a load whose load job succeeded.
	FoundryLoadReady FoundryLoadStatus = "ready"
	// FoundryLoadPartial is a load whose load job ran out of budget: its
	// tables are in, some documents are not.
	FoundryLoadPartial FoundryLoadStatus = "partial"
	// FoundryLoadFailed is a load whose load job failed; it may hold part of
	// its tables.
	FoundryLoadFailed FoundryLoadStatus = "failed"
	// FoundryLoadDeleting is a load a delete job removes, oldest first.
	FoundryLoadDeleting FoundryLoadStatus = "deleting"
	// FoundryLoadDeleteFailed is a load whose delete job failed for good;
	// only deleting it again retries it.
	FoundryLoadDeleteFailed FoundryLoadStatus = "delete_failed"
	// FoundryLoadDeleted is gone from the database.
	FoundryLoadDeleted FoundryLoadStatus = "deleted"
)

// Servable reports a load that may be the current one.
func (s FoundryLoadStatus) Servable() bool {
	return s == FoundryLoadReady || s == FoundryLoadPartial
}

// Retained reports a load that counts toward the loads an ontology keeps.
func (s FoundryLoadStatus) Retained() bool {
	return s.Servable() || s == FoundryLoadFailed
}

// Deletable reports a load the user may delete, unless it is current or a
// job targets it.
func (s FoundryLoadStatus) Deletable() bool {
	return s.Retained() || s == FoundryLoadDeleteFailed
}

// FoundryLoad is one write of an approved version into an ontology's
// database. Its id is the id of the load job that creates it, and every node
// and edge it writes carries that id as foundry_load.
type FoundryLoad struct {
	ID          string
	WorkspaceID string
	OntologyID  string
	// VersionID is the version the load is read at: the one its jobs, reads
	// and reviews take their definition and scope from. It is the version
	// the load was written at until a move in place: the engine's, which
	// moves the graph's marker too (a suggestion's "Add this link"), or
	// set-current's between versions that differ only in subgraph
	// membership, which leaves the marker where it was.
	VersionID string
	// Version is the number of VersionID: what people see, foundry-v<Version>
	// (VersionLabel).
	Version int
	// MarkerVersion is the number of the version the graph's load marker
	// records, which every engine call for the load names
	// (OntologyVersion). It is Version unless set-current moved the load
	// between membership-equal versions since the marker was last written
	// (a foundry_load_moves row).
	MarkerVersion int
	Status        FoundryLoadStatus
	// IngestViolations is how many violation records the load's ingest left
	// open, as its report counted them; nil when the report did not count
	// every chunk. Extraction and later sweeps change the live records, not
	// this count.
	IngestViolations *uint64
	// FinishedAt is when writing ended; nil exactly while writing.
	FinishedAt *time.Time
	CreatedAt  time.Time
	// DeletedAt is set exactly once the load is deleted.
	DeletedAt *time.Time
	Origin    FoundryLoadOrigin
	// RefreshesLoadID is the current load a refresh replaces.
	RefreshesLoadID *string
	// AppliedAt is when an apply job last brought the load's tables up to
	// date in place; nil until one has.
	AppliedAt *time.Time
}

// Superseded reports a load that current, the ontology's current load (nil
// while it has none), took the place of: written to its end now, it would put
// older data in place of current's. A person's load is superseded by a
// current load created after it, a refresh once the load it refreshes is no
// longer current. A staged load never is: its end replaces nothing.
func (l *FoundryLoad) Superseded(current *FoundryLoad) bool {
	switch l.Origin {
	case FoundryLoadStaged:
		return false
	case FoundryLoadByRefresh:
		return current == nil || l.RefreshesLoadID == nil || *l.RefreshesLoadID != current.ID
	case FoundryLoadByUser:
		return current != nil && current.CreatedAt.After(l.CreatedAt)
	}
	return true
}

// Continuable reports whether the load, with jobs its newest jobs and current
// the ontology's current load (nil while it has none), may be continued
// (store.RetryFoundryLoad, which checks the rest under the ontology's lock):
// it failed for a reason that may pass and isn't superseded, or is partial
// with no job of its own live.
func (l *FoundryLoad) Continuable(jobs FoundryLoadJobs, current *FoundryLoad) bool {
	switch l.Status {
	case FoundryLoadFailed:
		for _, job := range jobs.Newest {
			if job.Kind == FoundryGraphJobLoad {
				return job.Continuable && !l.Superseded(current)
			}
		}
	case FoundryLoadPartial:
		return len(jobs.Newest) > 0 && jobs.Newest[0].Status != FoundryGraphJobQueued && jobs.Newest[0].Status != FoundryGraphJobRunning
	}
	return false
}

// FoundryLoadDocumentSet is what a load made of the documents of one document
// set: its uploaded documents that joined the load, by how extracting each
// into the load ended, and what those extractions wrote. A document counts
// under the set it joined with. Documents is
// Read + Duplicate + Failed + NotRead + Waiting.
type FoundryLoadDocumentSet struct {
	SetID     string
	Documents int
	// Read are those a model read for names and facts (extracted).
	Read      int
	Duplicate int
	Failed    int
	// NotRead are those no extraction route of the load's version reads
	// (out_of_scope): stored with their sections, and read by no model.
	NotRead int
	// Waiting are those the load has not extracted yet.
	Waiting int
	// Facts are its documents' fact writes: each document counts the facts
	// it created and those it added its evidence to, so a fact two documents
	// state counts twice.
	Facts int64
	// Attributes are its documents' values written: property values each
	// stated that were written as evidence, counted by document as Facts are.
	Attributes int64
	// Reviews are the reviews its documents left when the load last wrote
	// each, of every kind; one a person settled since stays counted until
	// the load writes the decision.
	Reviews int64
	// Unresolved are the names the load matched to no one record (none,
	// several, or identifiers that disagree). Nearly every one left a
	// review too, so it overlaps Reviews.
	Unresolved int64
}

// LoadLabel is the version label the graph's load marker records, which
// an engine call must name or the engine refuses it (load_mismatch): the
// engine compares it with the marker, never with the ontology.toml it is
// sent. Only FoundryLoad.OntologyVersion and OntologyVersion.LoadLabel make
// one, so no caller builds it from a version number that the marker may not
// hold.
type LoadLabel string

// OntologyVersion is the label the graph records the load under, for every
// engine call that reads or writes the load: that of its marker's version,
// which is not the version it is read at after set-current moved it in
// place.
//
//	(&FoundryLoad{Version: 3, MarkerVersion: 2}).OntologyVersion() // "foundry-v2"
func (l *FoundryLoad) OntologyVersion() LoadLabel {
	return LoadLabel(fmt.Sprintf("foundry-v%d", l.MarkerVersion))
}

// VersionLabel names the version the load is read at, as answers show it
// to people: foundry-v<Version>.
//
//	(&FoundryLoad{Version: 3, MarkerVersion: 2}).VersionLabel() // "foundry-v3"
func (l *FoundryLoad) VersionLabel() string {
	return fmt.Sprintf("foundry-v%d", l.Version)
}

// FoundryLoadMove is what making a version current did with the ontology's
// current load, when the version or the load's version declares subgraphs
// (store.SetCurrentOntologyVersion): a version that differs from the load's
// only in subgraph membership reads the load as it is, so the load moves to
// it in place, with nothing written to its graph; any other leaves the load
// at its version, to be loaded again.
type FoundryLoadMove struct {
	LoadID string
	// FromVersionID and FromVersion are the version the load was read at
	// before the call, and its number.
	FromVersionID string
	FromVersion   int
	Outcome       FoundryLoadMoveOutcome
}

// FoundryLoadMoveOutcome is FoundryLoadMoved or FoundryLoadKept.
type FoundryLoadMoveOutcome interface{ foundryLoadMoveOutcome() }

// FoundryLoadMoved is a load now read at the version made current.
type FoundryLoadMoved struct {
	// MarkerVersion is the number of the version the load's graph still
	// records, which the move left as it was.
	MarkerVersion int
	// Back says the load moved back to that version, so nothing records the
	// move any more: for the log and the metric only.
	Back bool
}

// FoundryLoadKept is a load left at its version: the version made current
// is read once it is loaded, or (FoundryLoadKeptMoving) once it is made
// current again.
type FoundryLoadKept struct {
	Why FoundryLoadKeptWhy
	// LoadStatus is the load's status, which FoundryLoadKeptNotServable is about.
	LoadStatus FoundryLoadStatus
}

func (FoundryLoadMoved) foundryLoadMoveOutcome() {}

func (FoundryLoadKept) foundryLoadMoveOutcome() {}

// FoundryLoadKeptWhy is why set-current left the current load at its version.
type FoundryLoadKeptWhy string

const (
	// FoundryLoadKeptNotServable is a load that is not ready or partial.
	FoundryLoadKeptNotServable FoundryLoadKeptWhy = "not_servable"
	// FoundryLoadKeptMoving is a load a suggestion's "Add this link" is
	// moving in place: the engine is moving its marker.
	FoundryLoadKeptMoving FoundryLoadKeptWhy = "moving"
	// FoundryLoadKeptMoveFailed is a load whose last such move was given up
	// after it was sent: its marker may be ahead of its row, which is put
	// right only while the load stays at the version that move started from.
	FoundryLoadKeptMoveFailed FoundryLoadKeptWhy = "move_failed"
	// FoundryLoadKeptDiffers is a load whose version differs from the one
	// made current in more than subgraph membership.
	FoundryLoadKeptDiffers FoundryLoadKeptWhy = "differs"
	// FoundryLoadKeptSources is a version that reads other document sets,
	// tables or table files than the load's.
	FoundryLoadKeptSources FoundryLoadKeptWhy = "sources"
	// FoundryLoadKeptReloading is a load a subgraph reload is writing: the
	// reload holds the versions it was queued with, so nothing moves the
	// load until it ends.
	FoundryLoadKeptReloading FoundryLoadKeptWhy = "reloading"
)

// FoundryLoadJobs is what a load's jobs show: the newest few, and the count
// and spend of them all. A current load gains an extract per upload for as
// long as it is current, so its jobs are not bounded and only the newest are
// read.
type FoundryLoadJobs struct {
	// Newest are its newest jobs, newest first.
	Newest []*FoundryGraphJob
	// Count is how many jobs it has had, at least len(Newest).
	Count int
	// USDMicros is what all of them spent.
	USDMicros int64
}
