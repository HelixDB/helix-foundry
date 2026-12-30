package access

import "time"

// OntologyLimit is which ontologies a grantee may read, of those its grants
// give: it takes some away and never gives one. The zero OntologyLimit limits
// nothing; one LimitTo made of no id gives none.
type OntologyLimit struct {
	// only is nil where nothing is limited.
	only       map[string]bool
	narrowedAt time.Time
}

// LimitTo limits a grantee to ontologyIDs, none of them for none, by a limit
// that last took an ontology away at narrowedAt.
//
//	access.LimitTo(nil, time.Now()).Allows("ont_1") // false: a limit that names none allows none
func LimitTo(ontologyIDs []string, narrowedAt time.Time) OntologyLimit {
	only := make(map[string]bool, len(ontologyIDs))
	for _, id := range ontologyIDs {
		only[id] = true
	}
	return OntologyLimit{only: only, narrowedAt: narrowedAt}
}

// Limits reports whether l limits its grantee at all.
func (l OntologyLimit) Limits() bool { return l.only != nil }

// Allows reports whether l lets its grantee read ontologyID.
//
//	access.OntologyLimit{}.Allows("ont_1") // true: no limit
func (l OntologyLimit) Allows(ontologyID string) bool { return l.only == nil || l.only[ontologyID] }

// Keeps reports whether what the grantee has read since begun is of
// ontologies l still allows: the limit has taken none away since. A Founder
// conversation begun before may hold what the grantee may no longer read.
func (l OntologyLimit) Keeps(begun time.Time) bool { return !l.Limits() || !begun.Before(l.narrowedAt) }

// WithOntologies is g limited to the ontologies l allows.
//
//	g := access.NewGrants([]access.Target{access.WorkspaceTarget()}).WithOntologies(access.LimitTo([]string{"ont_1"}, time.Now()))
//	g.ReadsOntology("ont_2") // false, whatever its load holds
func (g Grants) WithOntologies(l OntologyLimit) Grants {
	g.ontologies = l
	return g
}

// ReadsOntology reports whether g's limit lets its holder read ontologyID.
// What the grants give of its load is Covers's and Reaches's to say, which
// know no ontology: a caller asks both.
func (g Grants) ReadsOntology(ontologyID string) bool { return g.ontologies.Allows(ontologyID) }

// KeepsSince is OntologyLimit.Keeps of g's limit.
func (g Grants) KeepsSince(begun time.Time) bool { return g.ontologies.Keeps(begun) }
