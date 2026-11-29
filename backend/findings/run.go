package findings

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// ReadKey names a read by the SHA-256 of its canonical form: the key the gate looks
// recorded answers up by, and what `read_keys` holds for `admit`'s verdict cache.
func ReadKey(read json.RawMessage) (string, error) {
	c, err := Canonical(read)
	if err != nil {
		return "", fmt.Errorf("read: %w", err)
	}
	sum := sha256.Sum256(c)
	return hex.EncodeToString(sum[:]), nil
}

// Replayer re-issues a read on the run's load, at the current version, as of asked: the
// worker's foundry-read call. A failure is an error, never a different answer.
type Replayer func(read json.RawMessage, asked Day) (json.RawMessage, error)

// Run is what the gate and the re-check know of the run they are in: the load, the
// answers its code-made reads recorded, the stored baselines, the goals, the
// syncs and the findings already dismissed. All state arrives here; the package reads nothing.
type Run struct {
	LoadID, VersionID string
	State             LoadState
	AskedOn           Day
	// Tests is how many tests this run makes (m): the family-wise z and alpha.
	Tests int
	// MissTests is how many groups the hunt's miss pattern tested (columns × groups): the m a hunt finding's z is
	// held to, where a run's own Tests does not apply.
	MissTests int
	// Answers are this run's code-made reads, by ReadKey: what detector and criteria-pass
	// candidates' Live evidence is compared with (no replay: they were made just now).
	Answers map[string]json.RawMessage
	// Replay re-issues a read, for agent candidates and refuters' reads.
	Replay Replayer
	// Stored are the stored measures of earlier loads by ReadKey: what a Recorded
	// baseline must equal. History holds stored series' answers by series id.
	Stored  map[string]Measure
	History map[string]json.RawMessage
	Goals   map[GoalID]Goal
	// Fills says which sources fill each type, Syncs when each last synced (a source
	// with no entry never has).
	Fills map[string][]string
	Syncs map[string]Day
	// Bulk are the import days of date columns, by criterion name: dates a share of
	// rows hold (5% and at least 20), which no lead date claim may rest on.
	Bulk map[string][]Day
	// Forbidden are the tokens of every string in the model's input.
	Forbidden Forbidden
	// Dismissed are dismissed findings by fingerprint; Priors the last seen magnitudes.
	Dismissed map[string]model.FindingDismissed
	Priors    map[string]Prior
	Names     Names
	// Goals' criteria are read from Goals; the schema is what Check needs.
	Schema Schema
}

func (r Run) names() Names {
	if r.Names == nil {
		return PlainNames{}
	}
	return r.Names
}

// Reason is why the gate rejected a candidate (a closed set).
type Reason string

const (
	BadShape        Reason = "bad_shape"
	Inadmissible    Reason = "inadmissible"
	NotReproducible Reason = "not_reproducible"
	Unfilled        Reason = "unfilled"
	BulkDate        Reason = "bulk_date"
	SmallSample     Reason = "small_sample"
	Overlapped      Reason = "overlapped"
	ClaimFalse      Reason = "claim_false"
	BadConst        Reason = "bad_const"
	OffCriteria     Reason = "off_criteria"
	UntiedNumber    Reason = "untied_number"
	BadText         Reason = "bad_text"
	Unaimed         Reason = "unaimed"
	RefutedBy       Reason = "refuted"
	Excluded        Reason = "excluded"
	Unflippable     Reason = "unflippable"
)

// Verdict is the gate's answer. Closed: Verified and Rejected.
type Verdict interface{ verdict() }

// Verified is a candidate that passed: the finding to publish.
type Verified struct {
	Fingerprint string
	// Candidate is as published: its challenge set, its flips computed.
	Candidate Candidate
	Scores    Scores
	// Context is every read that shaped it, deduplicated, and ReadKeys their keys, sorted:
	// what a viewer's `admit` is asked about.
	Context  []json.RawMessage
	ReadKeys []string
}

// Rejected is a candidate that failed a step, with what failed.
type Rejected struct {
	Reason Reason
	Detail string
}

func (Verified) verdict() {}
func (Rejected) verdict() {}

func reject(reason Reason, format string, args ...any) *Rejected {
	return &Rejected{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// contextOf is every distinct read a candidate shows or rests on: its context, its evidence
// and its refuter's reads, with their sorted keys.
func contextOf(c Candidate) ([]json.RawMessage, []string, error) {
	reads := slices.Clone(c.Context)
	for _, ev := range c.Proof.Evidence {
		reads = append(reads, ev.Read)
	}
	if r, ok := c.Refute.(Refuted); ok {
		for _, ev := range r.Evidence {
			reads = append(reads, ev.Read)
		}
	}
	seen := map[string]bool{}
	var out []json.RawMessage
	var keys []string
	for _, r := range reads {
		k, err := ReadKey(r)
		if err != nil {
			return nil, nil, err
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, r)
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return out, keys, nil
}
