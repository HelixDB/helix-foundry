package audit

import (
	"slices"
	"strings"
	"testing"
)

// set is one of the closed sets, by its methods.
type set struct {
	name   string
	count  int
	values func() []int
	key    func(int) string
	valid  func(int) bool
	parse  func(string) int
	width  int // the stored column's width, in bytes
}

func setOf[T ~uint8 | ~uint16](name string, count T, all func() []T, key func(T) string, valid func(T) bool, parse func(string) T, width int) set {
	return set{
		name: name, count: int(count), width: width,
		values: func() []int {
			var out []int
			for _, v := range all() {
				out = append(out, int(v))
			}
			return out
		},
		key:   func(v int) string { return key(T(v)) },
		valid: func(v int) bool { return valid(T(v)) },
		parse: func(k string) int { return int(parse(k)) },
	}
}

var sets = []set{
	setOf("area", areaCount, Areas, Area.Key, Area.Valid, ParseArea, 16),
	setOf("resource type", resourceTypeCount, ResourceTypes, ResourceType.Key, ResourceType.Valid, ParseResourceType, 32),
	setOf("actor kind", actorKindCount, ActorKinds, ActorKind.Key, ActorKind.Valid, ParseActorKind, 12),
	setOf("source", sourceCount, Sources, Source.Key, Source.Valid, ParseSource, 12),
	setOf("worker", workerCount, Workers, Worker.Key, Worker.Valid, ParseWorker, 64),
	setOf("action", actionCount, Actions, Action.Key, Action.Valid, ParseAction, 48),
}

// Every closed set lists each of its values once, in order, each with a
// unique snake_case key that fits its column and parses back to it; the
// zero value and anything past the set have no key and parse from nothing
// but an unknown key.
func TestClosedSets(t *testing.T) {
	for _, s := range sets {
		values := s.values()
		if len(values) != s.count-1 || values[0] != 1 || values[len(values)-1] != s.count-1 {
			t.Errorf("%s: values %v, want 1 to %d", s.name, values, s.count-1)
		}
		seen := map[string]bool{}
		for _, v := range values {
			k := s.key(v)
			switch {
			case !s.valid(v):
				t.Errorf("%s %d is listed and not valid", s.name, v)
			case k == "" || strings.Trim(k, "abcdefghijklmnopqrstuvwxyz_") != "" || len(k) > s.width:
				t.Errorf("%s %d has key %q", s.name, v, k)
			case seen[k]:
				t.Errorf("%s key %q is used twice", s.name, k)
			case s.parse(k) != v:
				t.Errorf("%s key %q parses as %d, not %d", s.name, k, s.parse(k), v)
			}
			seen[k] = true
		}
		for _, v := range []int{0, s.count, s.count + 1} {
			if s.valid(v) || s.key(v) != "" {
				t.Errorf("%s %d reads as a member", s.name, v)
			}
		}
		for _, k := range []string{"", "nothing_like_it", strings.ToUpper(s.key(1))} {
			if s.parse(k) != 0 {
				t.Errorf("%s: %q parses as %d", s.name, k, s.parse(k))
			}
		}
	}
}

// Every area holds an action, so none is dead weight.
func TestEveryAreaHasActions(t *testing.T) {
	held := map[Area]int{}
	for _, a := range Actions() {
		held[a.Area()]++
	}
	for _, area := range Areas() {
		if held[area] == 0 {
			t.Errorf("area %q has no action", area.Key())
		}
	}
}

// Free text matches a worker by its key, with or without underscores, or by
// the label the site shows it with ("System · Founder helpers").
func TestMatchWorkers(t *testing.T) {
	for text, want := range map[string][]Worker{
		"Founder helpers": {WorkerAgentHosts},
		"helpers":         {WorkerAgentHosts},
		"agent hosts":     {WorkerAgentHosts},
		"AGENT_HOSTS":     {WorkerAgentHosts},
		"sched":           {WorkerScheduler},
		"":                nil,
		"nobody":          nil,
	} {
		if got := MatchWorkers(text); !slices.Equal(got, want) {
			t.Errorf("MatchWorkers(%q) = %v, want %v", text, got, want)
		}
	}
}
