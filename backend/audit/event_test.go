package audit

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
)

// valid is an event the table takes, for each case to break one way.
func valid() Event {
	return Event{
		WorkspaceID: "01JF0000000000000000000WS1",
		ID:          id.New(),
		Action:      ActionConnectorCreated,
		Actor:       User{ID: "user-1", Source: UserApp},
		Resource:    Resource{Type: ResourceTypeConnector, ID: "conn-1", Name: "Shop database"},
		OntologyID:  "01JF0000000000000000000ON1",
		Details: Details{
			Fields:  map[string]string{"connector.kind": "postgres"},
			Changed: []string{"name"},
			Count:   2,
			IDs:     []string{"a", "b"},
		},
	}
}

// An event the table takes validates; one broken in any way doesn't, and
// says why.
func TestEventValidate(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatal(err)
	}
	system := valid()
	system.Action, system.Actor = ActionLoadEnded, System{Worker: WorkerGraph, OnBehalfOf: "user-1"}
	if err := system.Validate(); err != nil {
		t.Fatalf("a system event: %v", err)
	}
	bare := Event{WorkspaceID: "ws", ID: id.New(), Action: ActionPlanCancelled, Actor: User{ID: "u", Source: UserApp},
		Resource: Resource{Type: ResourceTypeWorkspace, ID: "ws"}}
	if err := bare.Validate(); err != nil {
		t.Fatalf("an event with no name, ontology or details: %v", err)
	}
	full := map[string]string{}
	for i := range 8 {
		full[strings.Repeat(string(rune('a'+i)), 10)] = strings.Repeat("v", MaxValueRunes)
	}
	for name, break_ := range map[string]func(*Event){
		"no workspace":                  func(e *Event) { e.WorkspaceID = "" },
		"a workspace past its column":   func(e *Event) { e.WorkspaceID = strings.Repeat("w", 27) },
		"no id":                         func(e *Event) { e.ID = "" },
		"an id that isn't a ULID":       func(e *Event) { e.ID = "conn-1" },
		"no action":                     func(e *Event) { e.Action = ActionUnspecified },
		"an action past the set":        func(e *Event) { e.Action = actionCount },
		"no actor":                      func(e *Event) { e.Actor = nil },
		"an actor with no id":           func(e *Event) { e.Actor = User{Source: UserApp} },
		"a system actor's change":       func(e *Event) { e.Actor = System{Worker: WorkerGraph} },
		"a user's system action":        func(e *Event) { e.Action = ActionLoadEnded },
		"no resource type":              func(e *Event) { e.Resource.Type = ResourceTypeUnspecified },
		"no resource id":                func(e *Event) { e.Resource.ID = "" },
		"a resource id past its column": func(e *Event) { e.Resource.ID = strings.Repeat("r", 129) },
		"a name past its column":        func(e *Event) { e.Resource.Name = strings.Repeat("é", MaxNameRunes+1) },
		"a name that isn't UTF-8":       func(e *Event) { e.Resource.Name = "\xff" },
		"an ontology past its column":   func(e *Event) { e.OntologyID = strings.Repeat("o", 27) },
		"a value past its limit":        func(e *Event) { e.Details.Fields["x"] = strings.Repeat("v", MaxValueRunes+1) },
		"a value that isn't UTF-8":      func(e *Event) { e.Details.Fields["x"] = "\xc3" },
		"a field with no name":          func(e *Event) { e.Details.Fields[""] = "v" },
		"a field name past 64 bytes":    func(e *Event) { e.Details.Fields[strings.Repeat("k", 65)] = "v" },
		"a changed field with no name":  func(e *Event) { e.Details.Changed = []string{""} },
		"a changed name past 64 bytes":  func(e *Event) { e.Details.Changed = []string{strings.Repeat("c", 65)} },
		"a negative count":              func(e *Event) { e.Details.Count = -1 },
		"too many ids":                  func(e *Event) { e.Details.IDs = make([]string, MaxIDs+1) },
		"an empty id":                   func(e *Event) { e.Details.IDs = []string{""} },
		"details past 2 KiB":            func(e *Event) { e.Details.Fields = full },
	} {
		e := valid()
		break_(&e)
		if err := e.Validate(); err == nil {
			t.Errorf("%s: valid", name)
		}
	}
}

// Clip cuts a name and values to their limits on rune boundaries and mends
// invalid UTF-8, so the result validates, and leaves the event it was
// called on as it was.
func TestEventClip(t *testing.T) {
	e := valid()
	e.Resource.Name = strings.Repeat("名", MaxNameRunes+10)
	e.Details.Fields["note"] = strings.Repeat("ü", MaxValueRunes+1)
	e.Details.Fields["bad"] = "ok\xff"
	clipped := e.Clip()
	if err := clipped.Validate(); err != nil {
		t.Fatal(err)
	}
	if n := utf8.RuneCountInString(clipped.Resource.Name); n != MaxNameRunes {
		t.Fatalf("the name kept %d runes", n)
	}
	if n := utf8.RuneCountInString(clipped.Details.Fields["note"]); n != MaxValueRunes {
		t.Fatalf("the value kept %d runes", n)
	}
	if got := clipped.Details.Fields["bad"]; got != "ok�" {
		t.Fatalf("invalid UTF-8 clipped to %q", got)
	}
	if e.Details.Fields["bad"] != "ok\xff" || utf8.RuneCountInString(e.Resource.Name) != MaxNameRunes+10 {
		t.Fatal("Clip changed the event it was called on")
	}
	clipped.Details.IDs[0] = "changed"
	if e.Details.IDs[0] != "a" {
		t.Fatal("Clip shares the event's ids")
	}
	if short := valid(); short.Clip().Resource.Name != short.Resource.Name {
		t.Fatal("Clip changed a name within its limit")
	}
}

// Details encode as the column stores them (NULL when empty, keys in
// order) and parse back.
func TestDetailsEncoding(t *testing.T) {
	raw, err := Details{}.Encode()
	if err != nil || raw != nil {
		t.Fatalf("empty details encode as %q, %v", raw, err)
	}
	if d, err := ParseDetails(nil); err != nil || !d.Empty() {
		t.Fatalf("NULL parses as %+v, %v", d, err)
	}
	d := Details{Fields: map[string]string{"z": "1", "a": "2"}, Changed: []string{"name"}, Count: 3, IDs: []string{"x"}}
	raw, err = d.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"fields":{"a":"2","z":"1"},"changed":["name"],"count":3,"ids":["x"]}`; string(raw) != want {
		t.Fatalf("encoded %s, want %s", raw, want)
	}
	back, err := ParseDetails(raw)
	if err != nil || back.Fields["a"] != "2" || back.Count != 3 || back.Changed[0] != "name" || back.IDs[0] != "x" {
		t.Fatalf("parsed back %+v, %v", back, err)
	}
	if _, err := ParseDetails([]byte("{")); err == nil {
		t.Fatal("malformed details parsed")
	}
	for _, d := range []Details{{Fields: map[string]string{"a": ""}}, {Changed: []string{"x"}}, {Count: 1}, {IDs: []string{"x"}}} {
		if d.Empty() {
			t.Errorf("%+v reads as empty", d)
		}
	}
}

// An event's time is its id's, to the millisecond, in UTC; an id that
// isn't a ULID has none.
func TestTime(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 30, 1, 999_000_000, time.FixedZone("x", 3600))
	if got := Time(id.Floor(at)); !got.Equal(at) || got.Location() != time.UTC {
		t.Fatalf("Time = %v, want %v in UTC", got, at)
	}
	if got := Time("conn-1"); !got.IsZero() {
		t.Fatalf("a non-ULID's time is %v", got)
	}
}
