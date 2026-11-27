package findings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/shopspring/decimal"
)

// ReadAt says what an evidence's answer was read from. Closed: AtLive, AtRecorded
// and AtHistory.
type ReadAt interface{ readAt() }

// Stamp is the load an answer was read on, and the day it was asked.
type Stamp struct {
	LoadID    string
	VersionID string
	State     LoadState
	AskedOn   Day
}

type (
	// AtLive is an answer read in this run, which the gate replays.
	AtLive struct{ Stamp }
	// AtRecorded is a stored measure's answer from an earlier load, which a change
	// holds against ("as recorded <date>, load vN"). Only NewRecorded makes one, and
	// the gate checks it against the stored measure.
	AtRecorded struct{ Stamp }
	// AtHistory is a stored series' points between From and To. Only NewHistory
	// makes one, and the gate checks it against the stored series.
	AtHistory struct {
		SeriesID string
		From, To Day
	}
)

func (AtLive) readAt()     {}
func (AtRecorded) readAt() {}
func (AtHistory) readAt()  {}

// Evidence is one read a proof rests on: the read as sent, the answer as
// recorded, and the values claims take from it.
type Evidence struct {
	ID   EvidenceID
	Read json.RawMessage
	At   ReadAt
	// Answer is the read's `ok` answer, as the engine wrote it.
	Answer json.RawMessage
	// Resolved holds the answer's number or date at each pointer a claim or a slot
	// names; Verify checks each against Answer.
	Resolved map[string]Value
	// Hash is HashAnswer(Answer): an attestation, never the check (replay is).
	Hash string
	// Unfilled says a rule the answer depends on reads a property few or none of
	// its type's entities have: the answer holds because that is empty, so no
	// claim may rest on it.
	Unfilled bool
}

// NewEvidence records an answer and resolves the values at pointers.
//
//	ev, _ := NewEvidence("e1", read, AtLive{stamp}, answer, "/result/count")
//	ev.Resolved["/result/count"] // 412
func NewEvidence(id EvidenceID, read json.RawMessage, at ReadAt, answer json.RawMessage, pointers ...string) (Evidence, error) {
	hash, err := HashAnswer(answer)
	if err != nil {
		return Evidence{}, fmt.Errorf("evidence %s: %w", id, err)
	}
	ev := Evidence{ID: id, Read: read, At: at, Answer: answer, Resolved: make(map[string]Value, len(pointers)), Hash: hash}
	for _, p := range pointers {
		v, err := valueAt(answer, p)
		if err != nil {
			return Evidence{}, fmt.Errorf("evidence %s: %w", id, err)
		}
		ev.Resolved[p] = v
	}
	return ev, nil
}

// valueAt reads the number or date a pointer names in an answer.
func valueAt(answer []byte, pointer string) (Value, error) {
	raw, err := Lookup(answer, pointer)
	if err != nil {
		return nil, err
	}
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) > 0 && raw[0] == '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		if p, err := ParsePeriod(s); err == nil {
			return p, nil
		}
		return Label{s}, nil
	case string(raw) == "null":
		return nil, fmt.Errorf("%s holds no value", pointer)
	default:
		d, err := decimal.NewFromString(string(raw))
		if err != nil {
			return nil, fmt.Errorf("%s holds %s, not a number or a date", pointer, raw)
		}
		return Num{d}, nil
	}
}

func sameValue(a, b Value) bool {
	switch a := a.(type) {
	case Num:
		b, ok := b.(Num)
		return ok && a.D.Equal(b.D)
	case Period:
		b, ok := b.(Period)
		return ok && a == b
	case Label:
		b, ok := b.(Label)
		return ok && a == b
	}
	return false
}

// Verify checks the evidence is what it says: its hash is its answer's, and
// every resolved value is the answer's at its pointer.
func (ev Evidence) Verify() error {
	hash, err := HashAnswer(ev.Answer)
	if err != nil {
		return fmt.Errorf("evidence %s: %w", ev.ID, err)
	}
	if hash != ev.Hash {
		return fmt.Errorf("evidence %s: the answer does not hash to its recorded hash", ev.ID)
	}
	for p, v := range ev.Resolved {
		got, err := valueAt(ev.Answer, p)
		if err != nil {
			return fmt.Errorf("evidence %s: %w", ev.ID, err)
		}
		if !sameValue(got, v) {
			return fmt.Errorf("evidence %s: %s resolves to %s, but the answer holds %s", ev.ID, p, show(v), show(got))
		}
	}
	return nil
}

// WhyChain names the explain read behind a derived-fact, flag or violation claim.
type WhyChain struct {
	Claim    ClaimID
	Evidence EvidenceID
}

// MaxProvenance is how many targets' provenance a proof carries.
const MaxProvenance = 3

// Proof is everything a finding shows and rests on.
type Proof struct {
	Evidence []Evidence
	Claims   []Named[Claim]
	Why      []WhyChain
	// Provenance are the evidence reads (stored evidence rows and quotes) of up to
	// MaxProvenance targets.
	Provenance []EvidenceID
	Text       Rendered
}

// ClaimByID finds a claim.
func (p Proof) ClaimByID(id ClaimID) (Claim, bool) {
	i := slices.IndexFunc(p.Claims, func(c Named[Claim]) bool { return c.ID == id })
	if i < 0 {
		return nil, false
	}
	return p.Claims[i].V, true
}

// EvidenceByID finds an evidence.
func (p Proof) EvidenceByID(id EvidenceID) (Evidence, bool) {
	i := slices.IndexFunc(p.Evidence, func(e Evidence) bool { return e.ID == id })
	if i < 0 {
		return Evidence{}, false
	}
	return p.Evidence[i], true
}

// Check refuses a proof that is not well formed: duplicate or empty ids,
// a claim, a slot, a why chain or a provenance entry that names evidence the
// proof lacks, evidence that isn't what it says, text with slots unbound, and a
// statistic with no MinSupport on the evidence it reads. It does not
// evaluate the claims (Gate does) and does not know a lead's criteria (CheckLead).
//
//	Proof{Claims: []Named[Claim]{{"c1", NonEmpty{E: "e9"}}}}.Check() // error: e9 is not in the proof
func (p Proof) Check() error {
	ids := map[EvidenceID]bool{}
	for _, ev := range p.Evidence {
		switch {
		case ev.ID == "":
			return errors.New("evidence with no id")
		case ids[ev.ID]:
			return fmt.Errorf("evidence %s twice", ev.ID)
		}
		ids[ev.ID] = true
		if err := ev.Verify(); err != nil {
			return err
		}
	}
	claims := map[ClaimID]bool{}
	supported := map[EvidenceID]bool{}
	for _, c := range p.Claims {
		switch {
		case c.ID == "":
			return errors.New("claim with no id")
		case claims[c.ID]:
			return fmt.Errorf("claim %s twice", c.ID)
		case c.V == nil:
			return fmt.Errorf("claim %s has no body", c.ID)
		}
		claims[c.ID] = true
		for _, r := range ClaimRefs(c.V) {
			if !ids[r] {
				return fmt.Errorf("claim %s reads %s, which is not in the proof", c.ID, r)
			}
		}
		if ms, ok := c.V.(MinSupport); ok {
			for _, r := range Refs(ms.N) {
				supported[r] = true
			}
		}
	}
	for _, c := range p.Claims {
		if !isStatistic(c.V) {
			continue
		}
		// the sample behind a statistic is one of the reads it rests on
		if refs := ClaimRefs(c.V); !slices.ContainsFunc(refs, func(r EvidenceID) bool { return supported[r] }) {
			return fmt.Errorf("claim %s is a statistic over %v with no minimum support on any of them", c.ID, refs)
		}
	}
	for _, w := range p.Why {
		if !claims[w.Claim] || !ids[w.Evidence] {
			return fmt.Errorf("why chain of %s on %s names what is not in the proof", w.Claim, w.Evidence)
		}
	}
	if len(p.Provenance) > MaxProvenance {
		return fmt.Errorf("provenance of %d targets; at most %d", len(p.Provenance), MaxProvenance)
	}
	for _, r := range p.Provenance {
		if !ids[r] {
			return fmt.Errorf("provenance %s is not in the proof", r)
		}
	}
	return p.Text.check(ids)
}
