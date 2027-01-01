package model

import (
	"slices"
	"time"
)

// FoundryOntology is a workspace's model of its data, bound to one Helix
// database: a tenant of one of the workspace's projects, which the user chose
// or created with the tenant routes. At most one ontology holds a tenant, so a
// database has one Foundry writer. Deleting an ontology deletes its loads
// from the database and keeps the rest; it holds the database until they are
// gone.
type FoundryOntology struct {
	ID          string
	WorkspaceID string
	Name        string
	ProjectID   string
	TenantID    string
	// CurrentVersionID is the version the ontology shows; nil before one is chosen.
	CurrentVersionID *string
	// CurrentLoadID is the load reads go to and uploads are extracted into;
	// nil before a load finished writing, and once the ontology is deleted.
	CurrentLoadID *string
	// ExtractOwed means an upload, or a change of current load, came while a
	// job was live: that job's end queues an extract of the current load.
	ExtractOwed bool
	// ClientToken makes creating an ontology idempotent per workspace.
	ClientToken     string
	CreatedByUserID *string
	CreatedAt       time.Time
	DeletedAt       *time.Time
	// AutoRefresh lets a changed table reload the current version by itself.
	AutoRefresh bool
	// RefreshDueAt is when an owed refresh may be queued; nil when none is owed.
	RefreshDueAt *time.Time
}

// MergeFoundryDocumentNames is a document's names once a later event of it
// in a load that holds it already (a resend, already_ingested) says more:
// each entry is one decision of one name, keyed by its kind, type, name and
// id; a later entry replaces the earlier one, but a later not_asked or
// not_replayed never does: not_asked says only that nothing waited on the
// decision this time (one written before reads not_asked when sent again),
// and not_replayed only that this send carried no model work to settle it
// with (a resend sends no artifact), so the word the document's commit gave
// (written, or a refusal such as two_rows) stands. A new key is added after
// the earlier ones. An event that commits the document replaces the list
// instead.
func MergeFoundryDocumentNames(earlier, later []FoundryDocumentName) []FoundryDocumentName {
	type key struct {
		decision      FoundryNameDecision
		typ, name, id string
	}
	keyOf := func(n FoundryDocumentName) key {
		k := key{decision: n.Decision, typ: n.Type, name: n.NormName}
		if n.DecisionID != nil {
			k.id = *n.DecisionID
		}
		return k
	}
	out := slices.Clone(earlier)
	at := map[key]int{}
	for i, n := range out {
		at[keyOf(n)] = i
	}
	for _, n := range later {
		k := keyOf(n)
		i, held := at[k]
		switch {
		case !held:
			at[k] = len(out)
			out = append(out, n)
		case n.Outcome != FoundryNameNotAsked && (n.Outcome != FoundryNameRefused || n.Reason != FoundryNameNotReplayed):
			out[i] = n
		}
	}
	return out
}

// Left is what work no person started may still spend this month on the
// set under a: the least of what the set's and the workspace's allowances
// have left, math.MaxInt64 with no caps. Zero or less means the month is
// spent; other sets of the kind spending after the read lower it further.
func (s FoundryDocumentSetSpend) Left(a FoundrySetAllowance) int64 {
	return min(a.SetMicros.Left(s.USDMicros), a.WorkspaceMicros.Left(s.WorkspaceUSDMicros))
}
