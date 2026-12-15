package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
)

// The limits an event is held to (Event.Validate), which keep a row small
// and inside its columns. Clip cuts a name and values to theirs.
const (
	// MaxIDs is the most ids an event lists (Details.IDs).
	MaxIDs = 50
	// MaxValueRunes is the longest kept value (Details.Fields).
	MaxValueRunes = 256
	// MaxNameRunes is the longest resource name.
	MaxNameRunes = 255
	// MaxDetailsBytes is the longest details JSON (Details.Encode).
	MaxDetailsBytes = 2048

	maxWorkspaceIDBytes  = 26
	maxResourceIDBytes   = 128
	maxOntologyIDBytes   = 26
	maxDetailKeyBytes    = 64
	maxChangedFieldBytes = 64
)

// Event is one change: who made it (Actor), to what (Resource), and the
// allowlisted values and names of the fields it set (Details). It never
// holds a request's body, content or secret. Its ID is a ULID minted when
// the event is first written, whose time is the event's (Time).
type Event struct {
	WorkspaceID string
	ID          string
	Action      Action
	Actor       Actor
	Resource    Resource
	// OntologyID is the ontology the resource belongs to, for links to its
	// pages; "" for none.
	OntologyID string
	Details    Details
}

// Resource is what a change was made to. A workspace-wide setting's is the
// workspace (ResourceTypeWorkspace, its id).
type Resource struct {
	Type ResourceType
	ID   string
	// Name is its name when the change was made; "" where it has none.
	Name string
}

// Details are what an event keeps of its change besides its resource:
// allowlisted values by field path, the names of the fields it set (never
// their values), how many things it covered, and up to MaxIDs of their ids.
type Details struct {
	Fields  map[string]string `json:"fields,omitempty"`
	Changed []string          `json:"changed,omitempty"`
	Count   int               `json:"count,omitempty"`
	IDs     []string          `json:"ids,omitempty"`
}

// Empty reports whether d keeps nothing.
func (d Details) Empty() bool {
	return len(d.Fields) == 0 && len(d.Changed) == 0 && d.Count == 0 && len(d.IDs) == 0
}

// Encode is d as the details column stores it: nil when d is empty, else
// its JSON, with fields in key order.
func (d Details) Encode() ([]byte, error) {
	if d.Empty() {
		return nil, nil
	}
	return json.Marshal(d)
}

// ParseDetails reads a details column; empty details for NULL.
func ParseDetails(raw []byte) (Details, error) {
	var d Details
	if len(raw) == 0 {
		return d, nil
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return Details{}, fmt.Errorf("audit: details: %w", err)
	}
	return d, nil
}

// clone is d with maps and slices of its own.
func (d Details) clone() Details {
	return Details{Fields: maps.Clone(d.Fields), Changed: slices.Clone(d.Changed), Count: d.Count, IDs: slices.Clone(d.IDs)}
}

// Clip is e with its resource's name cut to MaxNameRunes and each kept
// value to MaxValueRunes, on rune boundaries, and any invalid UTF-8 in them
// replaced, so a long or malformed user-chosen name still records. It
// shares nothing with e.
func (e Event) Clip() Event {
	e.Details = e.Details.clone()
	e.Resource.Name = clip(e.Resource.Name, MaxNameRunes)
	for k, v := range e.Details.Fields {
		e.Details.Fields[k] = clip(v, MaxValueRunes)
	}
	return e
}

// clip is s, valid UTF-8, cut to at most n runes.
func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// Validate checks e is a row the table takes: a workspace, a ULID, a known
// action, an actor of its kind (a system action's is System, and only a
// system action's), a known resource type with an id, and every field
// within its limit (see Clip). The store writes no event that fails it.
func (e Event) Validate() error {
	var errs []error
	if err := validID("workspace", e.WorkspaceID, maxWorkspaceIDBytes); err != nil {
		errs = append(errs, err)
	}
	if _, err := ulid.ParseStrict(e.ID); err != nil {
		errs = append(errs, fmt.Errorf("audit: event id %q: %w", e.ID, err))
	}
	if !e.Action.Valid() {
		errs = append(errs, fmt.Errorf("audit: action %d is none of the set", e.Action))
	}
	if err := validActor(e.Actor); err != nil {
		errs = append(errs, err)
	} else if _, system := e.Actor.(System); system != e.Action.System() {
		errs = append(errs, fmt.Errorf("audit: action %q with a %T actor: system actions are a System actor's alone", e.Action.Key(), e.Actor))
	}
	if !e.Resource.Type.Valid() {
		errs = append(errs, fmt.Errorf("audit: resource type %d is none of the set", e.Resource.Type))
	}
	if err := validID("resource", e.Resource.ID, maxResourceIDBytes); err != nil {
		errs = append(errs, err)
	}
	if err := validText("resource name", e.Resource.Name, MaxNameRunes); err != nil {
		errs = append(errs, err)
	}
	if len(e.OntologyID) > maxOntologyIDBytes {
		errs = append(errs, fmt.Errorf("audit: an ontology id of %d bytes", len(e.OntologyID)))
	}
	errs = append(errs, e.Details.validate())
	return errors.Join(errs...)
}

// validate checks d's limits.
func (d Details) validate() error {
	var errs []error
	for k, v := range d.Fields {
		if k == "" || len(k) > maxDetailKeyBytes {
			errs = append(errs, fmt.Errorf("audit: a kept field named %q", k))
		}
		if err := validText("kept value "+k, v, MaxValueRunes); err != nil {
			errs = append(errs, err)
		}
	}
	for _, c := range d.Changed {
		if c == "" || len(c) > maxChangedFieldBytes {
			errs = append(errs, fmt.Errorf("audit: a changed field named %q", c))
		}
	}
	if d.Count < 0 {
		errs = append(errs, fmt.Errorf("audit: a count of %d", d.Count))
	}
	if len(d.IDs) > MaxIDs {
		errs = append(errs, fmt.Errorf("audit: %d ids (at most %d)", len(d.IDs), MaxIDs))
	}
	for _, id := range d.IDs {
		if err := validID("listed", id, maxResourceIDBytes); err != nil {
			errs = append(errs, err)
		}
	}
	if raw, err := d.Encode(); err != nil {
		errs = append(errs, fmt.Errorf("audit: details: %w", err))
	} else if len(raw) > MaxDetailsBytes {
		errs = append(errs, fmt.Errorf("audit: details of %d bytes (at most %d)", len(raw), MaxDetailsBytes))
	}
	return errors.Join(errs...)
}

// validText refuses invalid UTF-8, or text longer than n runes.
func validText(what, s string, n int) error {
	switch {
	case !utf8.ValidString(s):
		return fmt.Errorf("audit: a %s that isn't UTF-8", what)
	case utf8.RuneCountInString(s) > n:
		return fmt.Errorf("audit: a %s of %d runes (at most %d)", what, utf8.RuneCountInString(s), n)
	}
	return nil
}

// Time is when the event with id happened: its ULID's time, to the
// millisecond, in UTC. The zero time for an id that isn't a ULID.
func Time(id string) time.Time {
	u, err := ulid.ParseStrict(id)
	if err != nil {
		return time.Time{}
	}
	return ulid.Time(u.Time()).UTC()
}
