package model

import (
	"time"

	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// FoundryAccessGrant is one source an owner or admin granted a principal.
type FoundryAccessGrant struct {
	ID              string
	WorkspaceID     string
	Principal       access.Principal
	Target          access.Target
	CreatedByUserID *string
	CreatedAt       time.Time
}

// FoundryLoadInputs is what an ontology's load holds, as far as grants go.
type FoundryLoadInputs struct {
	OntologyID string
	LoadID     string
	VersionID  string
	Inputs     access.Inputs
	// Partial says the grantee it was read for holds only some of it, which
	// handlers narrow what they answer by.
	Partial bool
}

// FoundryOntologySplits is what Settings › Access says of an ontology's
// subgraphs: whether its current load's version declares any (LoadSplit), and
// SplitVersion, its current version's number when that version declares
// subgraphs and the current load isn't at it, 0 otherwise.
type FoundryOntologySplits struct {
	LoadSplit    bool
	SplitVersion int
}

// SubgraphRef names one subgraph of one ontology. Subgraph passes
// ValidSubgraphName; whether the ontology's current load's version has it is
// decided when the grant is read, not stored.
type SubgraphRef struct {
	OntologyID string
	Subgraph   string
}

// FoundryAccessOntologyLimit limits a user or a service credential to some of
// the ontologies its grants give: those of OntologyIDs alone, and none when it
// names none. Those deleted since stay named.
type FoundryAccessOntologyLimit struct {
	Principal   access.Principal
	OntologyIDs []string
	// NarrowedAt is when the limit last took an ontology away, its first
	// setting included.
	NarrowedAt time.Time
}

// FoundryAccessSubgraphGrant is one subgraph an owner or admin granted a
// principal. It is never stored as source grants: read time expands it into
// the targets the subgraph's writers read in the version of its ontology's
// current load.
type FoundryAccessSubgraphGrant struct {
	ID              string
	WorkspaceID     string
	Principal       access.Principal
	Ref             SubgraphRef
	CreatedByUserID *string
	CreatedAt       time.Time
}
