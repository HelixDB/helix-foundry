package audit

import (
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
)

// A query the store runs validates; one with a missing workspace, bad
// bounds, a filter of an unknown value, an id without its kind or type,
// text matches without text, or a bad limit or window doesn't.
func TestQueryValidate(t *testing.T) {
	now := time.Now()
	ok := func() Query {
		return Query{WorkspaceID: "ws-1", Floor: id.Floor(now.Add(-time.Hour)), Ceil: id.Floor(now), Before: id.New(),
			ActorKind: ActorKindUser, ActorID: "user-1", Source: SourceApp, Area: AreaAccess, Action: ActionTeamCreated,
			ResourceType: ResourceTypeTeam, ResourceID: "team-1", Text: "sales", TextActions: []Action{ActionTeamCreated},
			TextActorIDs: []string{"user-2"}, Limit: 50, Window: DefaultWindow}
	}
	if err := ok().Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (Query{WorkspaceID: "ws-1", Limit: 1, Window: 1}).Validate(); err != nil {
		t.Fatalf("a query with no filter: %v", err)
	}
	if err := (Query{WorkspaceID: "ws-1", ActorKind: ActorKindSystem, ResourceType: ResourceTypeLoad, Limit: MaxLimit, Window: 1}).Validate(); err != nil {
		t.Fatalf("a kind and a type alone: %v", err)
	}
	for name, break_ := range map[string]func(*Query){
		"no workspace":                   func(q *Query) { q.WorkspaceID = "" },
		"a malformed before":             func(q *Query) { q.Before = "x" },
		"a malformed floor":              func(q *Query) { q.Floor = "x" },
		"a malformed ceiling":            func(q *Query) { q.Ceil = "x" },
		"a floor at its ceiling":         func(q *Query) { q.Floor = q.Ceil },
		"an actor id without its kind":   func(q *Query) { q.ActorKind = ActorKindUnspecified },
		"an unknown actor kind":          func(q *Query) { q.ActorKind = actorKindCount },
		"a resource id without its type": func(q *Query) { q.ResourceType = ResourceTypeUnspecified },
		"an unknown resource type":       func(q *Query) { q.ResourceType = resourceTypeCount },
		"an unknown source":              func(q *Query) { q.Source = sourceCount },
		"an unknown area":                func(q *Query) { q.Area = areaCount },
		"an unknown action":              func(q *Query) { q.Action = actionCount },
		"text matches with no text":      func(q *Query) { q.Text = "" },
		"an unknown text action":         func(q *Query) { q.TextActions = []Action{ActionUnspecified} },
		"too many text actors":           func(q *Query) { q.TextActorIDs = make([]string, MaxTextActorIDs+1) },
		"no limit":                       func(q *Query) { q.Limit = 0 },
		"a limit past the most":          func(q *Query) { q.Limit = MaxLimit + 1 },
		"no window":                      func(q *Query) { q.Window = 0 },
	} {
		q := ok()
		break_(&q)
		if err := q.Validate(); err == nil {
			t.Errorf("%s: valid", name)
		}
	}
}
