package foundryfindingsworker

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"

	"github.com/shopspring/decimal"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// answerNames is findings.Names for a run: type, property, rule and link names as the version
// spells them, and an entity's name only as an answer of this run gave it (an entity group's
// {type, id, name}), else its id. A name is data a read returned: it reaches a finding's text
// only through a slot that cites its evidence, never as model text.
type answerNames struct {
	findings.PlainNames
	mu     sync.Mutex
	entity map[string]string
}

func newAnswerNames() *answerNames { return &answerNames{entity: map[string]string{}} }

// learn takes every {type, id, name} object of an answer.
func (n *answerNames) learn(answer json.RawMessage) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(answer))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			ty, _ := v["type"].(string)
			id, _ := v["id"].(string)
			name, _ := v["name"].(string)
			if ty != "" && id != "" && strings.TrimSpace(name) != "" {
				n.entity[ty+":"+id] = name
			}
			for _, x := range v {
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(v)
}

func (n *answerNames) Entity(ty, id string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if name, ok := n.entity[ty+":"+id]; ok {
		return name
	}
	return id
}

func (n *answerNames) Type(ty string, c decimal.Decimal) string { return n.PlainNames.Type(ty, c) }

// openIdentities are the identities with an open detector finding, found by fingerprint: a
// finding does not store the identity its signal had, so each catalogue identity is fingerprinted
// as the kinds, directions and goals a stored finding has (and the suffixes the detectors add),
// and a stored finding's fingerprint names the identity it matches. A finding whose identity is
// not in the catalogue is not found (it is unplanned, which the re-check says).
func openIdentities(states []model.FoundryFindingsState, identities []string, goals []findings.GoalID) map[string]string {
	open := map[string]model.FoundryFindingsState{}
	for _, s := range states {
		if _, ok := s.Status.(model.FindingOpen); ok && (s.Kind == model.FindingInsight || s.Kind == model.FindingChange) {
			open[s.Fingerprint] = s
		}
	}
	out := map[string]string{}
	if len(open) == 0 {
		return out
	}
	suffixes := []string{"", "|seasonal", "|top5", "|off_track"}
	goalSet := append([]findings.GoalID{""}, goals...)
	for _, id := range identities {
		for _, suffix := range suffixes {
			ident := id + suffix
			for _, goal := range goalSet {
				for _, probe := range []findings.Candidate{
					{Body: findings.Insight{}, Signals: []findings.SignalID{findings.SignalID(ident)}, Goal: goal},
					{Body: findings.Change{Dir: model.DirUp}, Signals: []findings.SignalID{findings.SignalID(ident)}, Dir: model.DirUp, Goal: goal},
					{Body: findings.Change{Dir: model.DirDown}, Signals: []findings.SignalID{findings.SignalID(ident)}, Dir: model.DirDown, Goal: goal},
				} {
					if fp, err := findings.Fingerprint(probe); err == nil {
						if _, ok := open[fp]; ok {
							out[fp] = ident
						}
					}
				}
			}
		}
	}
	return out
}
