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

// openIdentities are the identities with an open detector finding, from those it stores (the signals it
// rests on), and each planned identity such an identity is a variant of (a suffixed one: "|seasonal",
// "|top5") or the group of (a trend finding's `window|T|P` is every window `window|T|P|back` of it), which
// selection puts first and hysteresis keeps.
func openIdentities(states []model.FoundryFindingsState, planned []string) map[string]bool {
	out := map[string]bool{}
	for _, s := range states {
		if _, ok := s.Status.(model.FindingOpen); !ok || (s.Kind != model.FindingInsight && s.Kind != model.FindingChange) {
			continue
		}
		for _, id := range s.Identities {
			out[id] = true
			for _, p := range planned {
				if id == p || strings.HasPrefix(id, p+"|") || strings.HasPrefix(p, id+"|") {
					out[p] = true
				}
			}
		}
	}
	return out
}
