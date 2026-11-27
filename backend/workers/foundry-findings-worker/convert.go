package foundryfindingsworker

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// toRow is a measure as the store keeps it: an answer or a failure, never both.
func toRow(m findings.Measure, at time.Time) (model.FoundryFindingsMeasure, error) {
	row := model.FoundryFindingsMeasure{
		Key: m.Key, Identity: m.Identity, Family: m.Family, Read: m.Read, TimeDep: m.TimeDep, Requests: m.Requests, Basis: m.Basis,
		LoadID: m.State.LoadID, LoadRev: m.State.Rev, VersionID: m.VersionID, AskedOn: m.AskedOn.Time(), MeasuredAt: at,
	}
	switch o := m.Outcome.(type) {
	case findings.Answered:
		hash, err := findings.HashAnswer(o.Answer)
		if err != nil {
			return row, fmt.Errorf("measure %s: %w", m.Key, err)
		}
		row.Answer, row.AnswerHash, row.Unfilled = o.Answer, hash, o.Unfilled
	case findings.Failed:
		row.Failure = o.Code
	default:
		return row, fmt.Errorf("measure %s has no outcome", m.Key)
	}
	return row, nil
}

// fromRow is a stored measure read back. Types come from the plan, which the row does not keep.
func fromRow(row model.FoundryFindingsMeasure, types []string) findings.Measure {
	m := findings.Measure{
		Key: row.Key, Identity: findings.IdentityOf(row.Key), Family: row.Family, Types: types, Basis: row.Basis, Read: row.Read,
		State: findings.LoadState{LoadID: row.LoadID, Rev: row.LoadRev}, VersionID: row.VersionID, AskedOn: findings.DayOf(row.AskedOn),
		TimeDep: row.TimeDep, Requests: row.Requests,
	}
	if len(row.Answer) > 0 {
		m.Outcome = findings.Answered{Answer: row.Answer, Unfilled: row.Unfilled}
	} else {
		m.Outcome = findings.Failed{Code: row.Failure}
	}
	return m
}

// baseline is the key's newest stored measure on a load state other than state: the
// current row when it is on another state, else the one before it. Failed rows are no baseline.
func baseline(pair model.FoundryFindingsMeasurePair, state findings.LoadState, types []string) (findings.Measure, bool) {
	cur := fromRow(pair.Current, types)
	if cur.State != state {
		_, ok := cur.Answer()
		return cur, ok
	}
	if pair.Prev == nil {
		return findings.Measure{}, false
	}
	prev := fromRow(*pair.Prev, types)
	_, ok := prev.Answer()
	return prev, ok
}

// sameState reads the claim's load state.
func stateOf(s model.FoundryFindingsLoadState) findings.LoadState {
	return findings.LoadState{LoadID: s.LoadID, Rev: s.Rev}
}

// contexts are the reads of a verified finding as the store keeps them.
func jsonOf(v any) json.RawMessage {
	out, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("findings worker: %v", err)) // plain values always encode
	}
	return out
}
