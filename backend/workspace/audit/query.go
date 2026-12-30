package audit

import (
	"errors"
	"fmt"

	"github.com/oklog/ulid/v2"
)

// The bounds of a read of the log.
const (
	// MaxLimit is the most events a page holds (an export's).
	MaxLimit = 1000
	// DefaultWindow is how many index entries a filtered page reads before
	// it stops short (Page.ScannedTo).
	DefaultWindow = 5000
	// MaxTextActorIDs is the most actors free text names.
	MaxTextActorIDs = 50
)

// Query is a read of one workspace's log, newest first: the events with ids
// in [Floor, Ceil) and below Before, that every filter set matches.
type Query struct {
	WorkspaceID string
	// Before is the page token's id: only events below it. "" for the
	// first page.
	Before string
	// Floor and Ceil bound the events' ids (id.Floor of a time): at or
	// above Floor and below Ceil. "" for no bound.
	Floor, Ceil string

	// ActorKind and ActorID filter by actor: a kind, or one actor of it.
	ActorKind ActorKind
	ActorID   string
	Source    Source
	Area      Area
	Action    Action
	// ResourceType and ResourceID filter by resource: a type, or one
	// resource of it.
	ResourceType ResourceType
	ResourceID   string

	// Text is free text: an event matches when its resource's name contains
	// it or its resource id is it, its action is one of TextActions, or its
	// actor (or the person it acted for) is one of TextActorIDs.
	Text         string
	TextActions  []Action
	TextActorIDs []string

	// Limit is the most events the page holds, 1 to MaxLimit.
	Limit int
	// Window is how many index entries a filtered page reads at most
	// (DefaultWindow; tests lower it).
	Window int
}

// Page is a page of the log, newest first.
type Page struct {
	Events []Event
	// Next is the id the next page starts below; "" at the end.
	Next string
	// ScannedTo is set when a filtered page stopped at its window before
	// filling: the id it searched back to, which Next resumes from.
	ScannedTo string
}

// Validate checks q is a read the store runs: a workspace, ULID bounds with
// Floor below Ceil, filters of known values (an actor id only with its
// kind, a resource id only with its type), text matches only with text, and
// a positive limit and window.
func (q Query) Validate() error {
	var errs []error
	if q.WorkspaceID == "" {
		errs = append(errs, errors.New("audit: a query needs a workspace"))
	}
	for _, b := range []struct{ name, id string }{{"before", q.Before}, {"floor", q.Floor}, {"ceil", q.Ceil}} {
		if _, err := ulid.ParseStrict(b.id); b.id != "" && err != nil {
			errs = append(errs, fmt.Errorf("audit: query %s %q: %w", b.name, b.id, err))
		}
	}
	if q.Floor != "" && q.Ceil != "" && q.Floor >= q.Ceil {
		errs = append(errs, fmt.Errorf("audit: query floor %s is not below its ceiling %s", q.Floor, q.Ceil))
	}
	switch {
	case q.ActorKind != ActorKindUnspecified && !q.ActorKind.Valid():
		errs = append(errs, fmt.Errorf("audit: query actor kind %d", q.ActorKind))
	case q.ActorID != "" && q.ActorKind == ActorKindUnspecified:
		errs = append(errs, errors.New("audit: a query's actor id needs its kind"))
	}
	switch {
	case q.ResourceType != ResourceTypeUnspecified && !q.ResourceType.Valid():
		errs = append(errs, fmt.Errorf("audit: query resource type %d", q.ResourceType))
	case q.ResourceID != "" && q.ResourceType == ResourceTypeUnspecified:
		errs = append(errs, errors.New("audit: a query's resource id needs its type"))
	}
	if q.Source != SourceUnspecified && !q.Source.Valid() {
		errs = append(errs, fmt.Errorf("audit: query source %d", q.Source))
	}
	if q.Area != AreaUnspecified && !q.Area.Valid() {
		errs = append(errs, fmt.Errorf("audit: query area %d", q.Area))
	}
	if q.Action != ActionUnspecified && !q.Action.Valid() {
		errs = append(errs, fmt.Errorf("audit: query action %d", q.Action))
	}
	if q.Text == "" && (len(q.TextActions) > 0 || len(q.TextActorIDs) > 0) {
		errs = append(errs, errors.New("audit: a query's text matches need its text"))
	}
	for _, a := range q.TextActions {
		if !a.Valid() {
			errs = append(errs, fmt.Errorf("audit: query text action %d", a))
		}
	}
	if len(q.TextActorIDs) > MaxTextActorIDs {
		errs = append(errs, fmt.Errorf("audit: %d text actor ids (at most %d)", len(q.TextActorIDs), MaxTextActorIDs))
	}
	if q.Limit < 1 || q.Limit > MaxLimit {
		errs = append(errs, fmt.Errorf("audit: a query limit of %d (1 to %d)", q.Limit, MaxLimit))
	}
	if q.Window < 1 {
		errs = append(errs, fmt.Errorf("audit: a query window of %d", q.Window))
	}
	return errors.Join(errs...)
}
