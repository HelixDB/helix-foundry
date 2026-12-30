package audit

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
)

// Fill names the fields of a pending event that the store supplies when it
// stages it, because only the change's transaction knows them: a created
// resource's id, a deleted one's name, the workspace a Slack install landed
// in.
type Fill uint8

// The fields a store may fill.
const (
	// FillWorkspace is the event's workspace.
	FillWorkspace Fill = 1 << iota
	// FillID is its resource's id.
	FillID
	// FillName is its resource's name.
	FillName

	fillAll = FillWorkspace | FillID | FillName
)

// Ref is what a store knows of a pending event's change: its workspace,
// resource id and name. Stage takes from it only the fields the event's
// Fill names.
type Ref struct {
	WorkspaceID, ID, Name string
}

// Pending is a call's event while the call runs: built from its request,
// staged by the store inside the change's transaction (Stage), finished
// from its response (Update), and written once more after the call
// succeeds (Event), under the same id, which a repeat leaves as it is. It
// is safe for concurrent use.
type Pending struct {
	mu     sync.Mutex
	ev     Event
	fill   Fill // the fields Stage supplies
	filled Fill // the fields a Stage supplied, which nothing changes after
	staged bool
}

// NewPending is a pending event for ev, whose fill fields the store
// supplies (Stage). ev has no id of its own: its first write mints it. It
// panics on an id or an unknown fill: a caller's mistake.
func NewPending(ev Event, fill Fill) *Pending {
	if ev.ID != "" {
		panic("audit: a pending event's id is minted at its first write")
	}
	if fill&^fillAll != 0 {
		panic(fmt.Sprintf("audit: unknown fill %b", fill))
	}
	ev.Details = ev.Details.clone()
	return &Pending{ev: ev, fill: fill}
}

// Stage fills the fields the event's Fill names from ref, mints its id on
// the first call only, and returns the event to write in the change's
// transaction. A second call (another store method of the same call, or a
// store's retried transaction) gets the same id. It refuses a field Fill
// names that neither ref nor an earlier Stage supplied, and a ref that
// would change one an earlier Stage did; it never changes a field Fill
// doesn't name.
func (p *Pending) Stage(ref Ref) (Event, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := p.ev
	for _, f := range []struct {
		bit  Fill
		name string
		from string
		into *string
	}{
		{FillWorkspace, "workspace", ref.WorkspaceID, &next.WorkspaceID},
		{FillID, "resource id", ref.ID, &next.Resource.ID},
		{FillName, "resource name", ref.Name, &next.Resource.Name},
	} {
		if p.fill&f.bit == 0 {
			continue
		}
		switch {
		case f.from == "" && p.filled&f.bit == 0:
			return Event{}, fmt.Errorf("audit: the store staged no %s", f.name)
		case f.from == "":
		case p.filled&f.bit != 0 && *f.into != f.from:
			return Event{}, fmt.Errorf("audit: a second stage changed the %s from %q to %q", f.name, *f.into, f.from)
		default:
			*f.into = f.from
		}
	}
	if next.ID == "" {
		next.ID = id.New()
	}
	p.ev, p.filled, p.staged = next, p.fill, true
	return p.ev.Clip(), nil
}

// Staged reports whether a store staged the event in its transaction.
func (p *Pending) Staged() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.staged
}

// errUpdateIdentity is an Update that would change what a Stage wrote.
var errUpdateIdentity = errors.New("audit: an update may not change the event's id or a field the store staged")

// Update applies f to the event, as the call's response finishes it. It
// refuses, changing nothing, an f that changes the event's id or a field a
// Stage supplied: the store's are the change's own.
func (p *Pending) Update(f func(*Event)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := p.ev
	next.Details = next.Details.clone()
	f(&next)
	changed := next.ID != p.ev.ID ||
		(p.filled&FillWorkspace != 0 && next.WorkspaceID != p.ev.WorkspaceID) ||
		(p.filled&FillID != 0 && next.Resource.ID != p.ev.Resource.ID) ||
		(p.filled&FillName != 0 && next.Resource.Name != p.ev.Resource.Name)
	if changed {
		return errUpdateIdentity
	}
	p.ev = next
	return nil
}

// Event is the event as it stands, to write after the call succeeded: the
// id a Stage minted, else one minted now and kept for the next call.
func (p *Pending) Event() Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ev.ID == "" {
		p.ev.ID = id.New()
	}
	return p.ev.Clip()
}

type pendingKey struct{}

// WithPending is ctx carrying p, the event a store stages in the call's
// transaction; nil clears what ctx carried, so a call never stages another
// call's event.
func WithPending(ctx context.Context, p *Pending) context.Context {
	return context.WithValue(ctx, pendingKey{}, p)
}

// PendingFrom is the pending event ctx carries, if any.
func PendingFrom(ctx context.Context) (*Pending, bool) {
	p, _ := ctx.Value(pendingKey{}).(*Pending)
	return p, p != nil
}
