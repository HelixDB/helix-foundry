package audit

import (
	"context"
	"sync"
	"testing"
)

// pendingCreate is a create's event before its store staged it: the
// resource's id comes from the transaction.
func pendingCreate(fill Fill) *Pending {
	return NewPending(Event{
		WorkspaceID: "ws-1",
		Action:      ActionTeamCreated,
		Actor:       User{ID: "user-1", Source: UserApp},
		Resource:    Resource{Type: ResourceTypeTeam},
		Details:     Details{Count: 2},
	}, fill)
}

// Stage fills what the store knows, mints the id once, and gives a repeat
// (another method of the same call, or a retried transaction) the same id.
func TestPendingStageMintsOnce(t *testing.T) {
	p := pendingCreate(FillID | FillName)
	if p.Staged() {
		t.Fatal("staged before any stage")
	}
	first, err := p.Stage(Ref{WorkspaceID: "ws-other", ID: "team-1", Name: "Sales"})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Validate(); err != nil {
		t.Fatalf("the staged event: %v", err)
	}
	if first.Resource.ID != "team-1" || first.Resource.Name != "Sales" || first.WorkspaceID != "ws-1" {
		t.Fatalf("staged %+v: the store fills only what Fill names", first)
	}
	again, err := p.Stage(Ref{ID: "team-1", Name: "Sales"})
	if err != nil || again.ID != first.ID {
		t.Fatalf("a second stage: %s, %v; want the id %s", again.ID, err, first.ID)
	}
	if blank, err := p.Stage(Ref{}); err != nil || blank.Resource.ID != "team-1" {
		t.Fatalf("a stage that knows nothing more keeps what was staged: %+v, %v", blank.Resource, err)
	}
	if !p.Staged() || p.Event().ID != first.ID {
		t.Fatal("the event after success isn't the staged one")
	}
}

// Stage refuses a field Fill names that nothing supplied, and a second
// stage that would change one; a refused stage changes nothing.
func TestPendingStageRefusals(t *testing.T) {
	if _, err := pendingCreate(FillID).Stage(Ref{Name: "Sales"}); err == nil {
		t.Fatal("a stage with no resource id was taken")
	}
	p := pendingCreate(FillWorkspace | FillID)
	if _, err := p.Stage(Ref{WorkspaceID: "ws-1", ID: "team-1"}); err != nil {
		t.Fatal(err)
	}
	for name, ref := range map[string]Ref{
		"another resource":  {ID: "team-2"},
		"another workspace": {WorkspaceID: "ws-2"},
	} {
		if _, err := p.Stage(ref); err == nil {
			t.Errorf("%s: a second stage changed a staged field", name)
		}
	}
	if ev := p.Event(); ev.Resource.ID != "team-1" || ev.WorkspaceID != "ws-1" {
		t.Fatalf("a refused stage changed the event: %+v", ev)
	}
}

// With nothing to fill, a stage only mints the id: a call whose several
// store methods each stage writes one row.
func TestPendingStageWithNothingToFill(t *testing.T) {
	p := NewPending(Event{WorkspaceID: "ws-1", Action: ActionAccessGrantsSet, Actor: User{ID: "u", Source: UserApp},
		Resource: Resource{Type: ResourceTypePrincipal, ID: "cred-1", Name: "kept"}}, 0)
	a, err := p.Stage(Ref{ID: "ignored", Name: "ignored"})
	if err != nil || a.Resource.ID != "cred-1" || a.Resource.Name != "kept" {
		t.Fatalf("staged %+v, %v", a.Resource, err)
	}
	b, err := p.Stage(Ref{})
	if err != nil || b.ID != a.ID {
		t.Fatalf("second stage %s, %v", b.ID, err)
	}
}

// An event no store staged gets its id after the call, once: a second read
// is the same event.
func TestPendingEventWithoutStage(t *testing.T) {
	p := pendingCreate(0)
	ev := p.Event()
	if ev.ID == "" || p.Event().ID != ev.ID || p.Staged() {
		t.Fatalf("event %+v, staged %v", ev, p.Staged())
	}
}

// Update finishes the event from the response, but never changes its id or
// a field the store staged; a refused update changes nothing.
func TestPendingUpdate(t *testing.T) {
	p := pendingCreate(FillID)
	if err := p.Update(func(e *Event) { e.Resource.ID = "from-response" }); err != nil {
		t.Fatalf("before a stage, the response may set the id: %v", err)
	}
	if _, err := p.Stage(Ref{ID: "team-1"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Update(func(e *Event) {
		e.Resource.ID = "team-1"
		e.Resource.Name = "Sales"
		e.Details.Fields = map[string]string{"team.kind": "x"}
	}); err != nil {
		t.Fatalf("an update that keeps what was staged: %v", err)
	}
	before := p.Event()
	for name, f := range map[string]func(*Event){
		"the id":         func(e *Event) { e.ID = "01JF0000000000000000000000" },
		"a staged field": func(e *Event) { e.Resource.ID = "team-2"; e.Details.Fields["team.kind"] = "leaked" },
	} {
		if err := p.Update(f); err == nil {
			t.Errorf("an update changed %s", name)
		}
	}
	after := p.Event()
	if after.ID != before.ID || after.Resource.ID != "team-1" || after.Details.Fields["team.kind"] != "x" || after.Resource.Name != "Sales" {
		t.Fatalf("a refused update changed the event: %+v", after)
	}
	q := pendingCreate(FillWorkspace | FillName)
	if _, err := q.Stage(Ref{WorkspaceID: "ws-1", Name: "Sales"}); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(*Event){
		"the workspace": func(e *Event) { e.WorkspaceID = "ws-2" },
		"the name":      func(e *Event) { e.Resource.Name = "Ops" },
	} {
		if err := q.Update(f); err == nil {
			t.Errorf("an update changed the staged %s", name)
		}
	}
}

// A pending event is built without an id and with fills Stage knows.
func TestNewPendingRefusals(t *testing.T) {
	for name, f := range map[string]func(){
		"an id":           func() { NewPending(Event{ID: "01JF0000000000000000000000"}, 0) },
		"an unknown fill": func() { NewPending(Event{}, Fill(8)) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			f()
		}()
	}
}

// A context carries the call's pending event, and nil clears what an outer
// call put there.
func TestPendingContext(t *testing.T) {
	if _, ok := PendingFrom(context.Background()); ok {
		t.Fatal("a bare context carries an event")
	}
	p := pendingCreate(0)
	ctx := WithPending(context.Background(), p)
	if got, ok := PendingFrom(ctx); !ok || got != p {
		t.Fatal("the context lost its event")
	}
	if _, ok := PendingFrom(WithPending(ctx, nil)); ok {
		t.Fatal("nil didn't clear the outer call's event")
	}
}

// Stages racing in one call mint one id.
func TestPendingConcurrentStages(t *testing.T) {
	p := pendingCreate(0)
	ids := make([]string, 16)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ev, err := p.Stage(Ref{})
			if err != nil {
				t.Error(err)
			}
			ids[i] = ev.ID
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("racing stages minted %s and %s", ids[0], id)
		}
	}
}
