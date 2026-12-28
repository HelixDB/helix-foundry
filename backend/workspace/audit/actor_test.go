package audit

import (
	"strings"
	"testing"
)

// Each actor maps to the kind, source and nullable columns the table's CHECK
// takes, and reads back from them as it was.
func TestColumnsRoundTrip(t *testing.T) {
	for _, c := range []struct {
		actor       Actor
		kind        ActorKind
		id          string
		source      Source
		behalf, run string
	}{
		{User{ID: "user-1", Source: UserApp}, ActorKindUser, "user-1", SourceApp, "", ""},
		{User{ID: "user-1", Source: UserMCP}, ActorKindUser, "user-1", SourceMCP, "", ""},
		{User{ID: "user-1", Source: UserFounder}, ActorKindUser, "user-1", SourceFounder, "", ""},
		{User{ID: "user-1", Source: UserSlack}, ActorKindUser, "user-1", SourceSlack, "", ""},
		{AgentKey{ID: "cred-1", Source: KeyMCP}, ActorKindAgentKey, "cred-1", SourceMCP, "", ""},
		{AgentKey{ID: "cred-1", Source: KeyAPI}, ActorKindAgentKey, "cred-1", SourceAPI, "", ""},
		{AgentKey{ID: "cred-1", Source: KeyFounder}, ActorKindAgentKey, "cred-1", SourceFounder, "", ""},
		{AgentKey{ID: "cred-1", Source: KeySlack}, ActorKindAgentKey, "cred-1", SourceSlack, "", ""},
		{Automation{ID: "auto-1", RunID: "01JF000000000000000000000R", OwnerUserID: "user-1"}, ActorKindAutomation, "auto-1",
			SourceAutomation, "user-1", "01JF000000000000000000000R"},
		{System{Worker: WorkerGraph, OnBehalfOf: "user-1"}, ActorKindSystem, "graph", SourceWorker, "user-1", ""},
		{System{Worker: WorkerScheduler}, ActorKindSystem, "scheduler", SourceWorker, "", ""},
	} {
		kind, id, source, behalf, run := Columns(c.actor)
		if kind != c.kind || id != c.id || source != c.source || deref(behalf) != c.behalf || deref(run) != c.run ||
			(behalf == nil) != (c.behalf == "") || (run == nil) != (c.run == "") {
			t.Errorf("%#v: columns %s %s %s %v %v", c.actor, kind.Key(), id, source.Key(), behalf, run)
		}
		back, err := ParseActor(kind.Key(), id, source.Key(), deref(behalf), deref(run))
		if err != nil || back != c.actor {
			t.Errorf("%#v reads back as %#v, %v", c.actor, back, err)
		}
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// A row that fits no actor is refused: an unknown kind, a source of
// another kind, an automation without its run or owner, a user or key with
// an on-behalf-of or a run, a system actor of another source. A system
// actor whose worker this release doesn't know reads as one.
func TestParseActorRefusals(t *testing.T) {
	const run = "01JF000000000000000000000R"
	for name, row := range map[string][5]string{
		"no kind":                    {"", "user-1", "app", "", ""},
		"an unknown kind":            {"robot", "user-1", "app", "", ""},
		"a user via the API":         {"user", "user-1", "api", "", ""},
		"a user via a worker":        {"user", "user-1", "worker", "", ""},
		"a user for someone":         {"user", "user-1", "app", "user-2", ""},
		"a user's run":               {"user", "user-1", "app", "", run},
		"a key from the app":         {"agent_key", "cred-1", "app", "", ""},
		"a key with no id":           {"agent_key", "", "api", "", ""},
		"an automation with no run":  {"automation", "auto-1", "automation", "user-1", ""},
		"an automation for no one":   {"automation", "auto-1", "automation", "", run},
		"an automation via the app":  {"automation", "auto-1", "app", "user-1", run},
		"a system actor via the app": {"system", "graph", "app", "", ""},
		"a system actor's run":       {"system", "graph", "worker", "", run},
	} {
		if a, err := ParseActor(row[0], row[1], row[2], row[3], row[4]); err == nil {
			t.Errorf("%s: read as %#v", name, a)
		}
	}
	a, err := ParseActor("system", "time_travel", "worker", "user-1", "")
	if err != nil || a != (System{Worker: WorkerUnspecified, OnBehalfOf: "user-1"}) {
		t.Fatalf("a newer release's worker reads as %#v, %v", a, err)
	}
}

// An actor's fields must fit: an id, a source of its kind, a known worker,
// and ids within their columns; a nil actor is none.
func TestValidActor(t *testing.T) {
	long := strings.Repeat("x", 65)
	for name, a := range map[string]Actor{
		"nil":                             nil,
		"a user with no id":               User{Source: UserApp},
		"a user with no source":           User{ID: "user-1"},
		"a user via a key's source":       User{ID: "user-1", Source: UserSource(SourceAPI)},
		"a user id past its column":       User{ID: long, Source: UserApp},
		"a key with no source":            AgentKey{ID: "cred-1"},
		"a key via the app":               AgentKey{ID: "cred-1", Source: KeySource(SourceApp)},
		"a key with no id":                AgentKey{Source: KeyAPI},
		"an automation with no id":        Automation{RunID: "r", OwnerUserID: "u"},
		"an automation with no run":       Automation{ID: "a", OwnerUserID: "u"},
		"an automation for no one":        Automation{ID: "a", RunID: "r"},
		"a run id past its column":        Automation{ID: "a", RunID: strings.Repeat("r", 27), OwnerUserID: "u"},
		"no worker":                       System{},
		"an unknown worker":               System{Worker: workerCount},
		"an on-behalf-of past its column": System{Worker: WorkerGraph, OnBehalfOf: long},
	} {
		if err := validActor(a); err == nil {
			t.Errorf("%s: valid", name)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("Columns took a nil actor")
		}
	}()
	Columns(nil)
}
