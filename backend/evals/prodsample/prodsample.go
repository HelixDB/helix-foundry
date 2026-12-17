// Package prodsample draws eval cases from how people use Foundry: it reads
// a Foundry database (hosted's prod, through a read-only role) and writes
// cases in the evals' own format, so a climb is measured against real
// messages, questions and versions beside the hand-written cases.
//
// What it reads is customer data. It writes only to the sink it is given
// (an encrypted S3 prefix in practice, never the repository), reads in a
// read-only transaction, and leaves out people of the excluded email domains
// (Helix's own staff). What was asked of the sample company's ontology is
// kept and tagged "sample": its load never changes, so its cases stay
// answerable.
//
// A flow's sample is a Set: Cases whose gold came by construction or needs
// none, which the eval loads as they are, and ToLabel, real inputs whose gold
// a person writes (see MergeLabels). Neither ever takes what production's
// model answered as gold: a row's Context may carry it for the labeller,
// and Load refuses a case without gold.
package prodsample

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// SampleOntologyName is the sample company's ontology, as the tour names it.
const SampleOntologyName = "Acme Corp customers"

// Options bound what a flow reads and how it picks.
type Options struct {
	// Since is the earliest row read, by its creation.
	Since time.Time
	// Limit is the most cases a flow writes, both lists together.
	Limit int
	// PerWorkspace is the most one workspace gives, so a heavy user doesn't
	// make the sample theirs.
	PerWorkspace int
	// Seed orders the pick: the same seed over the same rows picks the same.
	Seed string
	// ExcludeDomains are email domains whose people are left out ("helix-db.com").
	ExcludeDomains []string
}

// Check refuses options that would read without bounds or pick nothing.
func (o Options) Check() error {
	switch {
	case o.Limit < 1:
		return errors.New("limit must be at least 1")
	case o.PerWorkspace < 1:
		return errors.New("per-workspace must be at least 1")
	case o.Seed == "":
		return errors.New("no seed")
	case o.Since.IsZero():
		return errors.New("no since")
	}
	for _, d := range o.ExcludeDomains {
		if d == "" || strings.ContainsAny(d, "@%_ ") {
			return fmt.Errorf("exclude domain %q: a bare domain such as helix-db.com", d)
		}
	}
	return nil
}

// Case is one case in the evals' cases.json shape (evals.Load reads it).
type Case struct {
	ID     string          `json:"id"`
	Prompt string          `json:"prompt"`
	Tags   []string        `json:"tags"`
	Input  json.RawMessage `json:"input"`
	Gold   json.RawMessage `json:"gold"`
}

// Row is a real input a person labels: a Case without gold, and what the
// labeller may read beside it.
type Row struct {
	ID     string          `json:"id"`
	Prompt string          `json:"prompt"`
	Tags   []string        `json:"tags"`
	Input  json.RawMessage `json:"input"`
	// Context is for the labeller only and never becomes gold: what
	// production did with this input, where it came from.
	Context map[string]any `json:"context,omitempty"`
}

// Set is one flow's sample.
type Set struct {
	Flow    string `json:"flow"`
	Cases   []Case `json:"-"`
	ToLabel []Row  `json:"-"`
	// Read is how many rows the flow read before picking.
	Read int `json:"read"`
	// Skipped counts rows left out, by why.
	Skipped map[string]int `json:"skipped,omitempty"`
}

func (s *Set) skip(why string) {
	if s.Skipped == nil {
		s.Skipped = map[string]int{}
	}
	s.Skipped[why]++
}

// candidate is a read row before the pick.
type candidate struct {
	id, workspace string
	make          func(*Set) error
}

// pick keeps at most perWorkspace candidates a workspace and limit in all,
// each workspace's and then the whole in the order of the seed's hash of
// their ids, so a pick is the same for the same seed and rows and an id's
// place doesn't depend on the others.
func pick(cs []candidate, seed string, perWorkspace, limit int) []candidate {
	rank := func(id string) string {
		h := sha256.Sum256([]byte(seed + "\x00" + id))
		return hex.EncodeToString(h[:])
	}
	byWorkspace := map[string][]candidate{}
	for _, c := range cs {
		byWorkspace[c.workspace] = append(byWorkspace[c.workspace], c)
	}
	var kept []candidate
	for _, group := range byWorkspace {
		slices.SortFunc(group, func(a, b candidate) int { return cmp.Compare(rank(a.id), rank(b.id)) })
		kept = append(kept, group[:min(len(group), perWorkspace)]...)
	}
	slices.SortFunc(kept, func(a, b candidate) int { return cmp.Compare(rank(a.id), rank(b.id)) })
	return kept[:min(len(kept), limit)]
}

// collect picks among cs and makes each picked one into the set.
func collect(flow string, cs []candidate, o Options, skipped map[string]int) (Set, error) {
	set := Set{Flow: flow, Read: len(cs), Skipped: skipped}
	for _, c := range pick(cs, o.Seed, o.PerWorkspace, o.Limit) {
		if err := c.make(&set); err != nil {
			return Set{}, fmt.Errorf("%s %s: %w", flow, c.id, err)
		}
	}
	slices.SortFunc(set.Cases, func(a, b Case) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(set.ToLabel, func(a, b Row) int { return cmp.Compare(a.ID, b.ID) })
	return set, nil
}

// external is the SQL condition that user column col's person is outside the
// excluded domains and their subdomains, with its arguments: a user who is
// gone or deleted counts as excluded (no email to tell by, and nothing of
// theirs is kept).
func external(col string, domains []string) (string, []any) {
	return outside("ux", "ux.id = "+col, domains)
}

// externalOrKey is external, or, for a row col leaves empty (an agent key's:
// no person), that its workspace wsCol has a live member outside the domains,
// so a key of Helix's own workspace is left out with its people.
func externalOrKey(col, wsCol string, domains []string) (string, []any) {
	ext, args := external(col, domains)
	member, margs := outside("uy", "uy.id IN (SELECT mx.user_id FROM workspace_members mx WHERE mx.workspace_id = "+wsCol+
		" AND mx.deleted_at IS NULL)", domains)
	return "((" + col + " IS NULL AND " + member + ") OR " + ext + ")", append(margs, args...)
}

// outside is that a live user alias, matched by where, has an email outside
// every domain and its subdomains.
func outside(alias, where string, domains []string) (string, []any) {
	cond := []string{"EXISTS (SELECT 1 FROM users " + alias + " WHERE " + where, alias + ".deleted_at IS NULL"}
	args := []any{}
	for _, d := range domains {
		d = strings.ToLower(d)
		cond = append(cond, "LOWER("+alias+".email) NOT LIKE ?", "LOWER("+alias+".email) NOT LIKE ?")
		args = append(args, "%@"+d, "%."+d)
	}
	return strings.Join(cond, " AND ") + ")", args
}

// readOnly runs f in a read-only transaction, so a sample never writes
// whatever role it was given.
func readOnly(ctx context.Context, db *sql.DB, f func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return f(tx)
}

// caseID is a case's id: its flow and the row's own id, which the repository
// may keep (ids, never text).
func caseID(flow, id string) string { return "prod-" + flow + "-" + strings.ToLower(id) }

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err) // every value marshalled here is plain data
	}
	return raw
}

// Flows are the flows Sample knows, by name.
var Flows = map[string]func(context.Context, *sql.DB, Options) (Set, error){
	"titles":          Titles,
	"founder-routing": FounderRouting,
	"suggestions":     Suggestions,
	"ask-questions":   AskQuestions,
}

// FlowNames are Flows' names in order.
func FlowNames() []string {
	names := make([]string, 0, len(Flows))
	for n := range Flows {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}
