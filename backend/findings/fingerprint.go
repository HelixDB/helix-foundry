package findings

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Fingerprint names a finding: the SHA-256, as lowercase hex, of length-prefixed
// fields, a port of the engine's heal `Fingerprint::of`. The same across loads,
// runs, wordings, numbers and orders, so a dismissal and a status follow the
// finding:
//
//   - an insight or a change: "f2", its kind, the sorted identities of the signals it rests
//     on, its direction (a change's), its goal id or "", its action kind (a decision's) or "";
//   - a lead: "f2", "lead", its goal, its subject's type and its identity (the normalized
//     Criteria.Identity value, else the subject's id), the only fingerprint carrying an
//     entity, so one company under one hunt is one row, twins included;
//   - an emerging finding: "f2", "emerging", sorted identities, direction, goal or "".
//
// Targets, numbers, wording, load, run, lens and order are never in it.
//
// An agent candidate without signals rests on its normalized subject
// (AgentSubject), which is lossy by design.
func Fingerprint(c Candidate) (string, error) {
	var fields []string
	identities := func() ([]string, error) {
		ids := make([]string, 0, len(c.Signals))
		for _, s := range c.Signals {
			ids = append(ids, string(s))
		}
		if len(ids) == 0 {
			if c.Subject == "" {
				return nil, fmt.Errorf("a candidate with no signals and no subject has no fingerprint")
			}
			ids = append(ids, "subject:"+c.Subject)
		}
		slices.Sort(ids)
		return ids, nil
	}
	switch b := c.Body.(type) {
	case Lead:
		if b.Goal == "" || b.Subject.Type == "" || (b.Identity == "" && b.Subject.ID == "") {
			return "", fmt.Errorf("a lead needs its goal and subject")
		}
		identity := b.Identity
		if identity == "" {
			identity = b.Subject.ID
		}
		fields = []string{"f2", "lead", string(b.Goal), b.Subject.Type, identity}
	case Emerging:
		ids, err := identities()
		if err != nil {
			return "", err
		}
		fields = append([]string{"f2", "emerging", dirOf(c), goalOf(c)}, ids...)
	case Insight, Change, Decision:
		ids, err := identities()
		if err != nil {
			return "", err
		}
		action := ""
		if d, ok := b.(Decision); ok {
			action = string(d.Action.Kind)
		}
		fields = append([]string{"f2", string(b.Kind()), dirOf(c), goalOf(c), action}, ids...)
	default:
		return "", fmt.Errorf("a candidate with body %T", c.Body)
	}
	return hashFields(fields...), nil
}

func hashFields(fields ...string) string {
	sum := sha256.Sum256([]byte(joinKey(fields...)))
	return hex.EncodeToString(sum[:])
}

func dirOf(c Candidate) string {
	if ch, ok := c.Body.(Change); ok {
		return string(ch.Dir)
	}
	return string(c.Dir)
}

func goalOf(c Candidate) string {
	if d, ok := c.Body.(Decision); ok {
		return string(d.Goal)
	}
	return string(c.Goal)
}

// NormalizeIdentity writes an identifier value (a domain, an email) one way: lowercase,
// trimmed, no scheme, no leading "www.", no trailing slash, spaces collapsed.
//
//	NormalizeIdentity(" HTTPS://www.Acme.io/ ") // acme.io
func NormalizeIdentity(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	for _, p := range []string{"https://", "http://"} {
		s = strings.TrimPrefix(s, p)
	}
	s = strings.TrimPrefix(s, "www.")
	return strings.TrimRight(s, "/")
}

// AgentSubject is what an agent candidate without signals rests on: the start type and
// the sorted conditions and filters of its queries (§3: "the start type and the sorted filters"), without limit, order or
// columns, so rewording the same claim keeps its fingerprint. Lossy: different thresholds on one prop are one subject.
// A filter (a rule a record holds, a link it has or lacks) is part of it: two decisions about different sets of one type
// are two subjects.
func AgentSubject(queries []json.RawMessage) (string, error) {
	parts := make([]string, 0, len(queries))
	for _, raw := range queries {
		var q struct {
			Start struct {
				Type  string            `json:"type"`
				Where []json.RawMessage `json:"where"`
			} `json:"start"`
			Filters []json.RawMessage `json:"filters"`
		}
		if err := json.Unmarshal(raw, &q); err != nil || q.Start.Type == "" {
			return "", fmt.Errorf("a query with no start type")
		}
		conds := make([]string, 0, len(q.Start.Where))
		for _, w := range q.Start.Where {
			c, err := Canonical(w)
			if err != nil {
				return "", err
			}
			conds = append(conds, string(c))
		}
		for _, f := range q.Filters {
			c, err := Canonical(f)
			if err != nil {
				return "", err
			}
			conds = append(conds, "filter:"+string(c))
		}
		slices.Sort(conds)
		parts = append(parts, q.Start.Type+"{"+strings.Join(conds, ",")+"}")
	}
	slices.Sort(parts)
	return strings.Join(slices.Compact(parts), ";"), nil
}
