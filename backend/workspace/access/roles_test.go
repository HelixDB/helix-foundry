package access_test

import (
	"slices"
	"strings"
	"testing"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// Every method Foundry serves has a use written for it, and the table names
// nothing else: a method added later fails here until someone decides which
// area it is.
func TestUsesNameEveryMethod(t *testing.T) {
	served := methods()
	named := access.UseMethods()
	for _, m := range served {
		if !slices.Contains(named, m) {
			t.Errorf("%s has no use", m)
		}
	}
	for _, m := range named {
		if !slices.Contains(served, m) {
			t.Errorf("the use of %s names no method Foundry serves", m)
		}
	}
	if u := access.UseOf("/helix.foundry.v1.FoundryService/Nope"); u.Edits() || len(u.Areas()) != 0 {
		t.Fatalf("an unknown method needs %v", u.Areas())
	}
}

// A method whose name says it changes something needs Edit of its area,
// but for those that change only the caller's own (their Slack link and
// search sign-in), the door's, recording a use case's run (using it), and
// drawing spot checks (the same for everyone, once). Nothing that reads
// needs Edit.
func TestWritesNeedEdit(t *testing.T) {
	writes := []string{"Create", "Update", "Delete", "Set", "Settle", "Put", "Move", "Revise", "Generate", "Sync", "Test", "Complete",
		"Revoke", "Stop", "Resume", "Detect", "Send", "Start", "Finish", "Assess", "Execute", "Refresh", "Dismiss", "Ask", "Cancel", "Close",
		"Rate", "Pin", "Publish", "Unpublish", "Approve", "Pause", "Run", "Answer", "Edit", "Authorize", "Unlink", "Disconnect", "Add",
		"BatchSettle", "Research", "Draft", "Propose", "Verify", "Advise", "Reload", "Retry"}
	exempt := map[string]bool{
		foundryv1.FoundryService_CreateFoundrySlackLink_FullMethodName:       true,
		foundryv1.FoundryService_DeleteFoundrySlackLink_FullMethodName:       true,
		foundryv1.FoundryService_StartFoundrySlackUserSearch_FullMethodName:  true,
		foundryv1.FoundryService_FinishFoundrySlackUserSearch_FullMethodName: true,
		foundryv1.FoundryService_DeleteFoundrySlackUserSearch_FullMethodName: true,
		foundryv1.FoundryService_StartFoundryGmail_FullMethodName:            true,
		foundryv1.FoundryService_FinishFoundryGmail_FullMethodName:           true,
		foundryv1.FoundryService_DeleteFoundryGmail_FullMethodName:           true,
		foundryv1.FoundryService_StartFoundryWorkflowRun_FullMethodName:      true,
		foundryv1.FoundryService_FinishFoundryWorkflowRun_FullMethodName:     true,
		foundryv1.FoundryService_DrawFoundryReviewSpotChecks_FullMethodName:  true,
	}
	for _, m := range methods() {
		name := m[strings.LastIndex(m, "/")+1:]
		door := strings.Contains(m, ".FoundryEventsService/")
		writesName := slices.ContainsFunc(writes, func(w string) bool { return strings.HasPrefix(name, w) })
		u := access.UseOf(m)
		switch {
		case door && (u.Edits() || len(u.Areas()) > 0):
			t.Errorf("%s is the door's, of no member, yet needs %v", m, u.Areas())
		case !door && writesName && !exempt[m] && !u.Edits():
			t.Errorf("%s changes something, yet needs no Edit", m)
		case !writesName && u.Edits():
			t.Errorf("%s reads, yet needs Edit", m)
		}
	}
}

// With nothing set, every role is at its default: an admin edits every
// area; a member edits the Analyst, Founder, dashboards and agents, and only
// views the rest.
func TestDefaults(t *testing.T) {
	var none access.RolePermissions
	for _, a := range access.Areas() {
		if got := none.Level(access.RoleAdmin, a); got != access.LevelEdit {
			t.Errorf("admin's %s: %s", a.Key(), got.Key())
		}
	}
	want := map[access.Area]access.Level{
		access.AreaAnalyst: access.LevelEdit, access.AreaFounder: access.LevelEdit, access.AreaDashboards: access.LevelEdit,
		access.AreaAgents: access.LevelEdit, access.AreaOntologies: access.LevelView, access.AreaConnectors: access.LevelView,
		access.AreaUsage: access.LevelView, access.AreaSettings: access.LevelView,
	}
	for a, l := range want {
		if got := none.Level(access.RoleMember, a); got != l {
			t.Errorf("member's %s: %s, want %s", a.Key(), got.Key(), l.Key())
		}
	}
	if len(want) != len(access.Areas()) {
		t.Fatal("an area has no member default")
	}
	// That a default refuses nothing today's permissions allow is held in
	// package local, whose table mirrors hosted's (TestRoleDefaultsAreToday).
}

// Hidden refuses an area's reads and writes, View its writes only, Edit
// neither; a read shared by several areas needs any one of them.
func TestAdmits(t *testing.T) {
	view := access.ViewOf(access.AreaDashboards)
	edit := access.EditOf(access.AreaDashboards)
	shared := access.ViewOf(access.AreaOntologies, access.AreaDashboards)
	for _, c := range []struct {
		level            access.Level
		view, edit, read bool
	}{
		{access.LevelHidden, false, false, false},
		{access.LevelView, true, false, true},
		{access.LevelEdit, true, true, true},
	} {
		p := access.RolePermissions{
			{Role: access.RoleMember, Area: access.AreaDashboards}: c.level,
			{Role: access.RoleMember, Area: access.AreaOntologies}: access.LevelHidden,
		}
		if got := p.Admits(access.RoleMember, view); got != c.view {
			t.Errorf("%s: view %v", c.level.Key(), got)
		}
		if got := p.Admits(access.RoleMember, edit); got != c.edit {
			t.Errorf("%s: edit %v", c.level.Key(), got)
		}
		if got := p.Admits(access.RoleMember, shared); got != c.read {
			t.Errorf("%s: shared read %v", c.level.Key(), got)
		}
		if !p.Admits(access.RoleMember, access.Free()) {
			t.Errorf("%s refuses a free call", c.level.Key())
		}
		// Another role's levels are its own.
		if !p.Admits(access.RoleAdmin, edit) {
			t.Errorf("%s of members narrows admins", c.level.Key())
		}
	}
}

// A level is never above its default, and names nothing outside the sets;
// what the store keeps is only what differs from the defaults.
func TestCheckAndChanged(t *testing.T) {
	ok := access.RolePermissions{
		{Role: access.RoleAdmin, Area: access.AreaConnectors}:  access.LevelView,
		{Role: access.RoleMember, Area: access.AreaDashboards}: access.LevelHidden,
		{Role: access.RoleMember, Area: access.AreaAnalyst}:    access.LevelEdit,
	}
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	changed := ok.Changed()
	if len(changed) != 2 || changed[access.RoleArea{Role: access.RoleMember, Area: access.AreaAnalyst}] != 0 {
		t.Fatalf("changed %v", changed)
	}
	if !ok.Equal(changed) || ok.Equal(access.RolePermissions{}) {
		t.Fatal("Equal reads the levels, not the entries")
	}
	if !(access.RolePermissions{{Role: access.RoleAdmin, Area: access.AreaUsage}: access.LevelEdit}).Equal(nil) {
		t.Fatal("a default entry differs from none")
	}
	for name, bad := range map[string]access.RolePermissions{
		"wider than today":  {{Role: access.RoleMember, Area: access.AreaConnectors}: access.LevelEdit},
		"no role":           {{Role: 0, Area: access.AreaConnectors}: access.LevelView},
		"an owner":          {{Role: 9, Area: access.AreaConnectors}: access.LevelView},
		"no area":           {{Role: access.RoleAdmin, Area: 0}: access.LevelView},
		"no level":          {{Role: access.RoleAdmin, Area: access.AreaUsage}: 0},
		"a level past edit": {{Role: access.RoleAdmin, Area: access.AreaUsage}: 4},
	} {
		if err := bad.Check(); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	if err := (access.RolePermissions{{Role: access.RoleMember, Area: access.AreaSettings}: access.LevelEdit}).Check(); err == nil ||
		!strings.Contains(err.Error(), "at most view in settings") {
		t.Fatalf("refusal %v", err)
	}
}

func TestRoleKeysRoundTrip(t *testing.T) {
	for _, a := range access.Areas() {
		if got, err := access.ParseArea(a.Key()); err != nil || got != a {
			t.Fatalf("%v: %v, %v", a, got, err)
		}
	}
	for _, l := range []access.Level{access.LevelHidden, access.LevelView, access.LevelEdit} {
		if got, err := access.ParseLevel(l.Key()); err != nil || got != l {
			t.Fatalf("%v: %v, %v", l, got, err)
		}
	}
	for _, r := range access.Roles() {
		if got, err := access.ParseRole(r.Key()); err != nil || got != r {
			t.Fatalf("%v: %v, %v", r, got, err)
		}
	}
	for _, s := range []string{"", "Owner", "owner", "Edit", "everything"} {
		if _, err := access.ParseRole(s); err == nil {
			t.Errorf("role %q parsed", s)
		}
		if _, err := access.ParseLevel(s); err == nil {
			t.Errorf("level %q parsed", s)
		}
		if _, err := access.ParseArea(s); err == nil {
			t.Errorf("area %q parsed", s)
		}
	}
	if access.Area(0).Key() != "" || access.Level(0).Key() != "" || access.Role(0).Key() != "" {
		t.Fatal("a zero value has a name")
	}
}

func TestViewOfNeedsAnArea(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("ViewOf() didn't panic")
		}
	}()
	access.ViewOf()
}

func TestEditOfNeedsAnArea(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("EditOf() didn't panic")
		}
	}()
	access.EditOf()
}

// Founder (its helix_foundry_ask tool) and agents' runs ask the Analyst's
// questions through the same calls, so a role that keeps either at Edit
// asks, reads its questions and their graph reads with the Analyst Hidden;
// one with all three Hidden asks nothing.
func TestFounderAndAgentsAskWithoutTheAnalyst(t *testing.T) {
	ask := access.UseOf(foundryv1.FoundryService_AskFoundryQuestion_FullMethodName)
	reads := []access.Use{
		access.UseOf(foundryv1.FoundryService_GetFoundryQuestion_FullMethodName),
		access.UseOf(foundryv1.FoundryService_ListFoundryQuestionEvents_FullMethodName),
		access.UseOf(foundryv1.FoundryService_ReadFoundryGraph_FullMethodName),
	}
	cell := func(a access.Area) access.RoleArea { return access.RoleArea{Role: access.RoleMember, Area: a} }
	for _, keep := range []access.Area{access.AreaFounder, access.AreaAgents} {
		p := access.RolePermissions{cell(access.AreaAnalyst): access.LevelHidden, cell(access.AreaFounder): access.LevelHidden,
			cell(access.AreaAgents): access.LevelHidden, cell(access.AreaOntologies): access.LevelHidden,
			cell(access.AreaDashboards): access.LevelHidden}
		p[cell(keep)] = access.LevelEdit
		if !p.Admits(access.RoleMember, ask) {
			t.Errorf("%s at Edit can't ask", keep.Key())
		}
		for _, r := range reads {
			if !p.Admits(access.RoleMember, r) {
				t.Errorf("%s at Edit can't read %v", keep.Key(), r.Areas())
			}
		}
		p[cell(keep)] = access.LevelView
		if p.Admits(access.RoleMember, ask) {
			t.Errorf("%s at View asks", keep.Key())
		}
	}
	if (access.RolePermissions{cell(access.AreaAnalyst): access.LevelView}).Admits(access.RoleMember,
		access.UseOf(foundryv1.FoundryService_CancelFoundryQuestion_FullMethodName)) {
		t.Fatal("the Analyst at View cancels a question")
	}
}
