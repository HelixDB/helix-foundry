package audit

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write testdata/actions.json from the actions")

// golden is testdata/actions.json: every action's key, area and label, in
// order.
const golden = "testdata/actions.json"

// The actions' keys and areas are pinned: a key is stored for the retention
// period, and the site's labels and the proto's values are checked against
// this file, so renaming, reordering or removing an action fails here. The
// labels are in it too, since free-text search matches them: the site shows
// these very words.
// Write it again with `go test ./workspace/audit -update` after adding one.
func TestActionsGolden(t *testing.T) {
	type row struct {
		Key   string `json:"key"`
		Area  string `json:"area"`
		Label string `json:"label"`
	}
	rows := make([]row, 0, len(Actions()))
	for _, a := range Actions() {
		rows = append(rows, row{a.Key(), a.Area().Key(), a.Label()})
	}
	got, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the actions differ from %s; if the change only adds actions at the end, run `go test ./workspace/audit -update`", golden)
	}
}

// Every action has a unique snake_case key that parses back to it, an area,
// and a label; the system actions are the last ten, the changes workers make
// on their own.
func TestActionSpecs(t *testing.T) {
	seen := map[string]bool{}
	for _, a := range Actions() {
		key := a.Key()
		switch {
		case !a.Valid():
			t.Errorf("%d is listed and not valid", a)
		case key == "" || strings.Trim(key, "abcdefghijklmnopqrstuvwxyz_") != "" || len(key) > 48:
			t.Errorf("%d has key %q: snake_case of at most 48 bytes (the column)", a, key)
		case seen[key]:
			t.Errorf("%q is two actions' key", key)
		case ParseAction(key) != a:
			t.Errorf("%q parses as %d, not %d", key, ParseAction(key), a)
		case !a.Area().Valid():
			t.Errorf("%q has no area", key)
		case a.Label() == "":
			t.Errorf("%q has no label", key)
		}
		seen[key] = true
	}
	system := slices.DeleteFunc(Actions(), func(a Action) bool { return !a.System() })
	if want := []Action{ActionConnectorSyncsScheduled, ActionConnectorAccountBroken, ActionOntologyRefreshQueued, ActionLoadEnded,
		ActionGenerationEnded, ActionLoadRetentionDeleted, ActionAutomationRunTriggered, ActionAutomationsPausedOwnerLeft,
		ActionSlackUninstalled, ActionAgentHostPaired}; !slices.Equal(system, want) {
		t.Fatalf("system actions are %v, want %v", system, want)
	}
	host := slices.DeleteFunc(Actions(), func(a Action) bool { return !a.Host() })
	if want := []Action{ActionAgentKeyUpdated}; !slices.Equal(host, want) {
		t.Fatalf("host actions are %v, want %v", host, want)
	}
	if got := Actions(); len(got) != int(actionCount)-1 || got[0] != ActionPlanCheckoutStarted || got[len(got)-1] != ActionGmailDisconnected {
		t.Fatalf("Actions() = %d actions from %d to %d", len(got), got[0], got[len(got)-1])
	}
}

// A key this release doesn't know, or none, parses as Unspecified, and a
// value outside the set has no key, area, label or system flag.
func TestActionOutsideTheSet(t *testing.T) {
	for _, key := range []string{"", "connector_exploded", "CONNECTOR_CREATED", " connector_created"} {
		if got := ParseAction(key); got != ActionUnspecified {
			t.Errorf("ParseAction(%q) = %d", key, got)
		}
	}
	for _, a := range []Action{ActionUnspecified, actionCount, actionCount + 7} {
		if a.Valid() || a.Key() != "" || a.Area() != AreaUnspecified || a.Label() != "" || a.System() || a.Host() {
			t.Errorf("%d reads as an action", a)
		}
	}
}

// Free text matches an action by its key, with or without underscores, or
// its English label, ignoring case and the apostrophe's form (the label as
// the site shows it, ’, and as a keyboard types it, ' or ‘); blank text
// matches none.
func TestMatchActions(t *testing.T) {
	for text, want := range map[string][]Action{
		"Changed a member’s role": {ActionMemberRoleChanged},
		"changed a member's role": {ActionMemberRoleChanged},
		"member‘s role":           {ActionMemberRoleChanged},
		"answers read":            {ActionAnswerSettingsUpdated},
		"connector_deleted":       {ActionConnectorDeleted},
		"Connector Deleted":       {ActionConnectorDeleted},
		"deleted a connection":    {ActionConnectorDeleted},
		"exported":                {ActionAuditLogExported},
		"  ":                      nil,
		"zzz":                     nil,
	} {
		if got := MatchActions(text); !slices.Equal(got, want) {
			t.Errorf("MatchActions(%q) = %v, want %v", text, got, want)
		}
	}
	teams := MatchActions("team")
	for _, a := range []Action{ActionTeamCreated, ActionTeamUpdated, ActionTeamDeleted} {
		if !slices.Contains(teams, a) {
			t.Errorf("%q doesn't match %q", "team", a.Key())
		}
	}
}
