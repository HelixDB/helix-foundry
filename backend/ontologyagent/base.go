package ontologyagent

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Base is the approved bundle a start builds on (turn_request.json
// $defs/ApprovedBundle): a stored agent draft, so the turn seeds its draft
// with every item of that version and changes only what the brief needs.
// The engine seeds it (bundle::seed) by reading ReviewJSON's items and
// left_out, and refuses it (invalid_input) unless those items, rendered at
// Version, are OntologyTOML and MappingsTOML byte for byte. It checks
// neither SHA256 nor AgentVersion on a start.
type Base struct {
	// Version is the version the files were rendered at: the top-level
	// version of OntologyTOML, "draft" for every stored draft.
	Version string `json:"version"`
	// Parent is always nil (JSON null): a stored draft names no approved
	// parent the engine knows.
	Parent       *string `json:"parent"`
	SHA256       string  `json:"sha256"`
	OntologyTOML string  `json:"ontology_toml"`
	MappingsTOML string  `json:"mappings_toml"`
	// ReviewJSON is {"version", "items", "left_out", "questions"} as a
	// string, the items as the engine's ItemView.
	ReviewJSON string `json:"review_json"`
	// Impact is always empty, never null: a start doesn't read it.
	Impact []json.RawMessage `json:"impact"`
	// AgentVersion is all empty strings: the engine doesn't read it on a
	// start, and Foundry stores no record of what built a draft.
	AgentVersion BaseAgentVersion `json:"agent_version"`
}

// BaseAgentVersion is what built a bundle ($defs/AgentVersion).
type BaseAgentVersion struct {
	Prompt string `json:"prompt"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Tools  string `json:"tools"`
}

// storedDraft is the part of a Definition's Draft (the agent's DraftView,
// without its questions) a base reads: its items by id, and what it left out.
type storedDraft struct {
	Draft struct {
		Items   map[string]storedItem `json:"items"`
		LeftOut json.RawMessage       `json:"left_out"`
	} `json:"draft"`
}

// storedItem is an item as a stored draft holds it. Its verdict, card and
// clues are left out of a base: the engine drops them, and a card holds
// source values.
type storedItem struct {
	TOML      *string         `json:"toml"`
	Status    *string         `json:"status"`
	Rationale string          `json:"rationale"`
	Serves    json.RawMessage `json:"serves"`
	Basis     json.RawMessage `json:"basis"`
}

// itemView is an item as the engine reads it in a bundle's review_json
// (ItemView): approved again when seeded, its evidence, gates and lint
// measured again in the turn.
type itemView struct {
	ID          string            `json:"id"`
	TOML        string            `json:"toml"`
	Status      string            `json:"status"`
	Rationale   string            `json:"rationale"`
	Serves      json.RawMessage   `json:"serves"`
	EvidenceIDs []string          `json:"evidence_ids"`
	Basis       json.RawMessage   `json:"basis"`
	Pending     json.RawMessage   `json:"pending"`
	Lint        []json.RawMessage `json:"lint"`
}

// draftItems reads def's stored draft: its items by id and its left_out
// (an empty array when it has none). A draft that doesn't read, or an item
// without its toml or status, is an error.
func draftItems(def Definition) (map[string]storedItem, json.RawMessage, error) {
	var stored storedDraft
	if err := json.Unmarshal(def.Draft, &stored); err != nil {
		return nil, nil, fmt.Errorf("its draft doesn't read: %w", err)
	}
	for id, item := range stored.Draft.Items {
		if item.TOML == nil || item.Status == nil {
			return nil, nil, fmt.Errorf("its draft's item %s has no toml or status", id)
		}
	}
	leftOut := stored.Draft.LeftOut
	if len(bytes.TrimSpace(leftOut)) == 0 || string(bytes.TrimSpace(leftOut)) == "null" {
		leftOut = json.RawMessage(`[]`)
	}
	return stored.Draft.Items, leftOut, nil
}

// BaseOf is the bundle a start builds on to extend the stored agent draft
// def: every item of its draft by id, as stored, and its files as they are.
// The same definition gives the same bytes every attempt. A draft that
// doesn't read, or files that name no version, is an error.
func BaseOf(def Definition) (*Base, error) {
	items, leftOut, err := draftItems(def)
	if err != nil {
		return nil, err
	}
	var file struct {
		Version string `toml:"version"`
	}
	if _, err := toml.Decode(def.OntologyTOML, &file); err != nil {
		return nil, fmt.Errorf("its ontology.toml doesn't read: %w", err)
	}
	if file.Version == "" {
		return nil, errors.New("its ontology.toml names no version")
	}
	ids := make([]string, 0, len(items))
	for id := range items {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	views := make([]itemView, 0, len(ids))
	for _, id := range ids {
		item := items[id]
		serves := item.Serves
		if len(bytes.TrimSpace(serves)) == 0 || string(bytes.TrimSpace(serves)) == "null" {
			serves = json.RawMessage(`[]`)
		}
		basis := item.Basis
		if len(bytes.TrimSpace(basis)) == 0 {
			basis = json.RawMessage(`null`)
		}
		views = append(views, itemView{
			ID: id, TOML: *item.TOML, Status: *item.Status, Rationale: item.Rationale, Serves: serves,
			EvidenceIDs: []string{}, Basis: basis, Pending: json.RawMessage(`null`), Lint: []json.RawMessage{},
		})
	}
	review, err := compactJSON(struct {
		Version   string            `json:"version"`
		Items     []itemView        `json:"items"`
		LeftOut   json.RawMessage   `json:"left_out"`
		Questions []json.RawMessage `json:"questions"`
	}{file.Version, views, leftOut, []json.RawMessage{}})
	if err != nil {
		return nil, fmt.Errorf("its review doesn't encode: %w", err)
	}
	return &Base{
		Version: file.Version, SHA256: bundleHash(def.OntologyTOML, def.MappingsTOML, review),
		OntologyTOML: def.OntologyTOML, MappingsTOML: def.MappingsTOML, ReviewJSON: review, Impact: []json.RawMessage{},
	}, nil
}

// compactJSON is v as JSON, without HTML escaping or a trailing newline.
func compactJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return string(bytes.TrimSuffix(buf.Bytes(), []byte("\n"))), nil
}

// bundleHash is a bundle's sha256 as the engine computes it: for each part
// in order, its length as 8 big-endian bytes, then its bytes; in hex.
func bundleHash(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		h.Write(n[:])
		h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// FinishedDraft reads v as a finished ontology agent draft: its
// Definition, or why it isn't one, written for a person ("" when it is),
// with the error of a definition that didn't read. A finished draft is an
// agent_bundle whose turn ended done, with a draft and questions that are
// valid JSON: what Revise revises and a generation may build on.
func FinishedDraft(v *model.OntologyVersion) (Definition, string, error) {
	if v.Format != model.OntologyFormatAgentBundle {
		return Definition{}, "it is a hand-written definition, not an ontology agent draft", nil
	}
	var def Definition
	if err := json.Unmarshal(v.Definition, &def); err != nil {
		return Definition{}, "its definition doesn't read", err
	}
	switch {
	case def.Status != StatusDone:
		return def, fmt.Sprintf("its draft ended as %s, not finished", def.Status), nil
	case !json.Valid(def.Draft) || !json.Valid(def.Questions):
		return def, "its draft doesn't read", nil
	}
	return def, "", nil
}

// Extendable says whether a generation may build on v (FinishedDraft), and
// why not when it may not.
func Extendable(v *model.OntologyVersion) (bool, string) {
	_, why, _ := FinishedDraft(v)
	return why == "", why
}

// ItemChanges are how one draft's items differ from another's, by item id
// (type.Customer, mapping.customers…), each list sorted and never nil. A
// renamed item is one removed and one added.
type ItemChanges struct {
	// Added are the items next has and base doesn't.
	Added []string `json:"added"`
	// Changed are the items both have, with other toml.
	Changed []string `json:"changed"`
	// Removed are the items base has and next doesn't.
	Removed []string `json:"removed"`
}

// Changes compares the agent drafts base and next item by item. A draft
// that doesn't read is an error.
func Changes(base, next Definition) (ItemChanges, error) {
	before, _, err := draftItems(base)
	if err != nil {
		return ItemChanges{}, fmt.Errorf("the base: %w", err)
	}
	after, _, err := draftItems(next)
	if err != nil {
		return ItemChanges{}, fmt.Errorf("the next: %w", err)
	}
	out := ItemChanges{Added: []string{}, Changed: []string{}, Removed: []string{}}
	for id, item := range after {
		switch was, ok := before[id]; {
		case !ok:
			out.Added = append(out.Added, id)
		case *was.TOML != *item.TOML:
			out.Changed = append(out.Changed, id)
		}
	}
	for id := range before {
		if _, ok := after[id]; !ok {
			out.Removed = append(out.Removed, id)
		}
	}
	slices.Sort(out.Added)
	slices.Sort(out.Changed)
	slices.Sort(out.Removed)
	return out, nil
}

// VersionChanges compares the stored versions base and next item by item
// (Changes): ok is false unless both are ontology agent drafts whose drafts
// read, as a hand-written definition, or one projected for a restricted
// reader, has no items to compare.
func VersionChanges(base, next *model.OntologyVersion) (ItemChanges, bool) {
	if base == nil || next == nil || base.Format != model.OntologyFormatAgentBundle || next.Format != model.OntologyFormatAgentBundle {
		return ItemChanges{}, false
	}
	var before, after Definition
	if json.Unmarshal(base.Definition, &before) != nil || json.Unmarshal(next.Definition, &after) != nil ||
		len(before.Draft) == 0 || len(after.Draft) == 0 {
		return ItemChanges{}, false
	}
	changes, err := Changes(before, after)
	return changes, err == nil
}

// itemKinds are the kinds of item, by the prefix of their id, in the words
// Foundry's pages use.
var itemKinds = map[string]string{
	"type":       "type",
	"link":       "link",
	"relation":   "relation",
	"mapping":    "table mapping",
	"extraction": "document route",
	"enrichment": "People enrichment",
	"rule":       "rule",
	"constraint": "constraint",
	"cq":         "competency question",
}

// DescribeItem is an item id (type.Customer, link.contact_at.cardinality)
// in words: its kind ("type", "link", "document route"…) and its name
// (Customer, "contact_at (cardinality)"). An id of a kind Foundry doesn't
// know is the kind "item" and the id as its name.
func DescribeItem(id string) (kind, name string) {
	prefix, rest, ok := strings.Cut(id, ".")
	kind, known := itemKinds[prefix]
	if !ok || !known || rest == "" {
		return "item", id
	}
	if head, tail, nested := strings.Cut(rest, "."); nested && head != "" && tail != "" {
		return kind, head + " (" + tail + ")"
	}
	return kind, rest
}
