package foundryfindingsworker

import (
	"encoding/json"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// maxSkipNotes bounds the named skips a run's coverage keeps (the counts are exact).
const maxSkipNotes = 50

// coverage is what a run did and did not do (foundry_finding_runs.coverage):
// every measure skipped with its reason, what detection saw and did not
// publish, each hunt's outcome, and the model half's state. Whole-load numbers
// in it reach owners, admins and full-grant viewers only (the API's rule).
type coverage struct {
	// SkipCounts are the skips by code; Skips names the first of them.
	SkipCounts map[string]int `json:"skip_counts,omitempty"`
	Skips      []skipNote     `json:"skips,omitempty"`
	// Notes are what detection saw and did not publish.
	Notes []noteOut `json:"notes,omitempty"`
	// LeftOut counts catalogue entries the engine's cap of 1,000 dropped.
	LeftOut uint32 `json:"left_out,omitempty"`
	// Hunts are each hunt goal's pass.
	Hunts []huntOut `json:"hunts,omitempty"`
	// Agent is what the swarm did.
	Agent *agentOut `json:"agent,omitempty"`
	// Notebook counts the hypotheses registered, promoted, dropped and refused.
	Notebook map[string]int `json:"notebook,omitempty"`
	// Rejected counts candidates the gate rejected, by reason.
	Rejected map[string]int `json:"rejected,omitempty"`
	// Rechecked is how many open findings phase A re-checked.
	Rechecked int `json:"rechecked,omitempty"`
}

type skipNote struct {
	Key    string `json:"key"`
	Family string `json:"family,omitempty"`
	Code   string `json:"code"`
	// Count is a too_broad read's matches.
	Count uint64 `json:"count,omitempty"`
	// ReadCode is a failed read's engine code.
	ReadCode string `json:"read_code,omitempty"`
}

type noteOut struct {
	Family   string `json:"family"`
	Identity string `json:"identity"`
	Why      string `json:"why"`
}

type agentOut struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Starved names the part and the cap a run stopped at.
	Starved string `json:"starved,omitempty"`
	Lenses  int    `json:"lenses,omitempty"`
	// Ended is how each lens ended.
	Ended []LensEnd `json:"ended,omitempty"`
}

type huntOut struct {
	Goal            string  `json:"goal"`
	Outcome         string  `json:"outcome"`
	Reason          string  `json:"reason,omitempty"`
	Reached         uint32  `json:"reached"`
	Of              uint32  `json:"of"`
	SuccessCoverage float64 `json:"success_coverage"`
	// MissTests is how many groups the pass's miss pattern tested, the m its level is held to.
	MissTests uint32 `json:"miss_tests,omitempty"`
	// MissSkipped says why the pass did not test the miss pattern, when it reached every anchor row but left survivors
	// unproven (Unproven of them), so its leads were not the whole set.
	MissSkipped string         `json:"miss_skipped,omitempty"`
	Unproven    uint32         `json:"unproven,omitempty"`
	Verified    uint32         `json:"verified"`
	Published   uint32         `json:"published"`
	Rejected    map[string]int `json:"rejected,omitempty"`
	Variants    uint32         `json:"variants,omitempty"`
	// Requests are the Helix requests the criteria pass made, by stage (bulk, seed, screen, recheck, proof, miss).
	Requests map[string]uint32 `json:"requests,omitempty"`
	// Items are the read items of those stages.
	Items map[string]uint32 `json:"items,omitempty"`
	// Hunter is how the weekly hunter's conversation ended, when it ran.
	Hunter *HunterEnd `json:"hunter,omitempty"`
}

func (c *coverage) skip(m findings.Planned, s model.FindingSkip) {
	if c.SkipCounts == nil {
		c.SkipCounts = map[string]int{}
	}
	c.SkipCounts[s.Code()]++
	skippedTotal.WithLabelValues(s.Code()).Inc()
	switch s.(type) {
	case model.SkipUnchanged, model.SkipIdle:
		return // counted, never named: most of a catalogue is unchanged
	}
	if len(c.Skips) >= maxSkipNotes {
		return
	}
	n := skipNote{Key: m.Key, Family: string(m.Family), Code: s.Code()}
	switch s := s.(type) {
	case model.SkipTooBroad:
		n.Count = s.Count
	case model.SkipFailed:
		n.ReadCode = s.ReadCode
	}
	c.Skips = append(c.Skips, n)
}

func (c *coverage) reject(reason findings.Reason) {
	if c.Rejected == nil {
		c.Rejected = map[string]int{}
	}
	c.Rejected[string(reason)]++
}

func (c *coverage) nb(event string) {
	if c.Notebook == nil {
		c.Notebook = map[string]int{}
	}
	c.Notebook[event]++
	hypothesesTotal.WithLabelValues(event).Inc()
}

func (c *coverage) JSON() json.RawMessage { return jsonOf(c) }

// counts are a run's numbers (foundry_finding_runs.counts).
type counts struct {
	Planned   int `json:"planned"`
	Selected  int `json:"selected"`
	Answered  int `json:"answered"`
	Skipped   int `json:"skipped"`
	Signals   int `json:"signals"`
	Verified  int `json:"verified"`
	Rejected  int `json:"rejected"`
	Opened    int `json:"opened"`
	Written   int `json:"written"`
	Lost      int `json:"lost"`
	Refused   int `json:"refused"`
	Crowded   int `json:"crowded_out"`
	Leads     int `json:"leads"`
	Emerging  int `json:"emerging"`
	Decisions int `json:"decisions"`
}

func (c counts) JSON() json.RawMessage { return jsonOf(c) }
