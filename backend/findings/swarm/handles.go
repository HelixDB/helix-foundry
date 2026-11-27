package swarm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// What a model is shown of an answer (§6): entities as handles (n1 …), every other graph string wrapped
// {"untrusted": …}, and at most MaxResult bytes. The shape of the answer is kept, so a pointer into the copy
// a model reads (/result/groups/0/count) is the pointer into the recorded answer.
const (
	// MaxResult is the most bytes of one tool result.
	MaxResult = 6 << 10
	// MaxHandles is how many entities a run names; later ones are shown by name only and cannot be targets.
	MaxHandles = 500
	// maxString is the most runes of a string shown.
	maxString = 200
)

// Entity is what a handle stands for.
type Entity struct {
	Ref  findings.EntityRef
	Name string
}

// Handles names the entities of a run's answers: n1, n2 …, the same entity always the same handle. A model
// can aim a decision only at a handle; code turns it back into the entity the answer named.
type Handles struct {
	byRef map[findings.EntityRef]string
	ents  map[string]Entity
}

// NewHandles is an empty table.
func NewHandles() *Handles {
	return &Handles{byRef: map[findings.EntityRef]string{}, ents: map[string]Entity{}}
}

// Lookup is the entity of a handle.
func (h *Handles) Lookup(handle string) (Entity, bool) {
	e, ok := h.ents[handle]
	return e, ok
}

// resolve is a model's tool input with every entity handle written as an `id` (or in an `ids` list) replaced by the
// stored id it stands for, and an entity's `type` set to the handle's: a read can only be aimed at an entity an
// answer showed. A string that is not a handle stays as written.
func (h *Handles) resolve(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			switch id := e.(type) {
			case string:
				if ent, ok := h.Lookup(id); ok && k == "id" {
					v[k], v["type"] = ent.Ref.ID, ent.Ref.Type
				}
			case []any:
				if k == "ids" {
					for i, s := range id {
						if ent, ok := h.Lookup(fmt.Sprint(s)); ok {
							id[i] = ent.Ref.ID
						}
					}
					continue
				}
				v[k] = h.resolve(id)
			default:
				v[k] = h.resolve(e)
			}
		}
	case []any:
		for i, e := range v {
			v[i] = h.resolve(e)
		}
	}
	return v
}

// Len is how many entities are named.
func (h *Handles) Len() int { return len(h.ents) }

// name returns ref's handle, making one while there is room ("" when the table is full).
func (h *Handles) name(ref findings.EntityRef, label string) string {
	if n, ok := h.byRef[ref]; ok {
		return n
	}
	if len(h.ents) >= MaxHandles {
		return ""
	}
	n := "n" + strconv.Itoa(len(h.ents)+1)
	h.byRef[ref], h.ents[n] = n, Entity{Ref: ref, Name: label}
	return n
}

// plain are the keys whose string values are the engine's own words (a kind, a function, a code) or the
// version's names: shown as they are. Every other string is graph data and shown wrapped.
var plain = map[string]bool{
	"kind": true, "fn": true, "op": true, "code": true, "grain": true, "terminal": true, "dir": true,
	"type": true, "via": true, "to": true, "prop": true, "pred": true, "stopped": true,
}

// Rewritten is an answer made safe and short for a model.
type Rewritten struct {
	JSON json.RawMessage
	// Entities are the handles the answer names, in order of first appearance.
	Entities []string
	// Cut is where an array was shortened (a JSON pointer) and how long it was: the model sees a prefix.
	Cut map[string]int
}

// Rewrite is the copy of answer a model reads. An object naming an entity (a string `type` and `id`) becomes
// {"handle", "type", "name"} with its id gone; every other string outside plain keys is wrapped
// {"untrusted": …} and cut to maxString runes; numbers are untouched; arrays are shortened, longest first,
// until the result fits MaxResult.
func (h *Handles) Rewrite(answer json.RawMessage) (Rewritten, error) {
	return h.RewriteTo(answer, MaxResult)
}

// RewriteTo is Rewrite within limit bytes: a tool result of several reads shares MaxResult between them.
func (h *Handles) RewriteTo(answer json.RawMessage, limit int) (Rewritten, error) {
	dec := json.NewDecoder(bytes.NewReader(answer))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return Rewritten{}, fmt.Errorf("answer: %w", err)
	}
	out := Rewritten{Cut: map[string]int{}}
	seen := map[string]bool{}
	var walk func(v any, key string) any
	walk = func(v any, key string) any {
		switch v := v.(type) {
		case string:
			if plain[key] {
				return v
			}
			return wrap(v)
		case []any:
			r := make([]any, len(v))
			for i, e := range v {
				r[i] = walk(e, key)
			}
			return r
		case map[string]any:
			ty, _ := v["type"].(string)
			id, _ := v["id"].(string)
			r := make(map[string]any, len(v))
			isEntity := ty != "" && id != ""
			if isEntity {
				label, _ := v["name"].(string)
				if n := h.name(findings.EntityRef{Type: ty, ID: id}, label); n != "" {
					r["handle"] = n
					if !seen[n] {
						seen[n] = true
						out.Entities = append(out.Entities, n)
					}
				}
			}
			for k, e := range v {
				if isEntity && k == "id" {
					continue
				}
				r[k] = walk(e, k)
			}
			return r
		}
		return v
	}
	shown := walk(doc, "")
	for {
		raw, err := json.Marshal(shown)
		if err != nil {
			return Rewritten{}, err
		}
		if len(raw) <= limit {
			out.JSON = raw
			return out, nil
		}
		path, ok := longest(shown)
		if !ok {
			// nothing left to shorten: the answer is wide, not long
			out.JSON = json.RawMessage(`{"untrusted":"answer too large to show"}`)
			return out, nil
		}
		shown = shorten(shown, path, out.Cut)
	}
}

func wrap(s string) map[string]string {
	if utf8.RuneCountInString(s) > maxString {
		s = string([]rune(s)[:maxString]) + "…"
	}
	return map[string]string{"untrusted": s}
}

// longest finds the longest array of more than one element, by JSON pointer.
func longest(v any) (string, bool) {
	best, bestLen := "", 1
	var visit func(v any, at string)
	visit = func(v any, at string) {
		switch v := v.(type) {
		case []any:
			if len(v) > bestLen {
				best, bestLen = at, len(v)
			}
			for i, e := range v {
				visit(e, at+"/"+strconv.Itoa(i))
			}
		case map[string]any:
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				visit(v[k], at+"/"+escape(k))
			}
		}
	}
	visit(v, "")
	return best, bestLen > 1
}

func escape(k string) string {
	out := bytes.ReplaceAll([]byte(k), []byte("~"), []byte("~0"))
	return string(bytes.ReplaceAll(out, []byte("/"), []byte("~1")))
}

// shorten halves the array at path, keeping its prefix, and records its first length in cut.
func shorten(v any, path string, cut map[string]int) any {
	if path == "" {
		a := v.([]any)
		if _, ok := cut[path]; !ok {
			cut[path] = len(a)
		}
		return a[:len(a)/2]
	}
	var step func(v any, rest string) any
	step = func(v any, rest string) any {
		head, tail := rest[1:], ""
		if i := bytes.IndexByte([]byte(head), '/'); i >= 0 {
			head, tail = head[:i], head[i:]
		}
		halve := func(sub []any) []any {
			if _, ok := cut[path]; !ok {
				cut[path] = len(sub)
			}
			return sub[:len(sub)/2]
		}
		switch v := v.(type) {
		case []any:
			i, _ := strconv.Atoi(head)
			if tail == "" {
				v[i] = halve(v[i].([]any))
				return v
			}
			v[i] = step(v[i], tail)
			return v
		case map[string]any:
			key := string(bytes.ReplaceAll(bytes.ReplaceAll([]byte(head), []byte("~1"), []byte("/")), []byte("~0"), []byte("~")))
			if tail == "" {
				v[key] = halve(v[key].([]any))
				return v
			}
			v[key] = step(v[key], tail)
			return v
		}
		return v
	}
	return step(v, path)
}
