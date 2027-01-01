package access_test

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// Every method Foundry serves says whether it needs the workspace's plan, and
// the table names nothing else: a method added later fails here until someone
// decides whether it starts work.
func TestPlanNeedsNameEveryMethod(t *testing.T) {
	served := methods()
	slices.Sort(served)
	if named := access.PlanNeedMethods(); !slices.Equal(named, served) {
		for _, m := range served {
			if !slices.Contains(named, m) {
				t.Errorf("%s doesn't say whether it needs the plan", m)
			}
		}
		for _, m := range named {
			if !slices.Contains(served, m) {
				t.Errorf("the plan need of %s names no method Foundry serves", m)
			}
		}
	}
	if access.NeedsPlan("/helix.foundry.v1.FoundryService/Nope") {
		t.Fatal("an unknown method needs the plan")
	}
}

// A method that needs the plan names the workspace whose plan it is.
func TestWorkNamesItsWorkspace(t *testing.T) {
	for _, m := range access.PlanNeedMethods() {
		if !access.NeedsPlan(m) {
			continue
		}
		name := protoreflect.FullName(strings.ReplaceAll(strings.TrimPrefix(m, "/"), "/", "."))
		d, err := protoregistry.GlobalFiles.FindDescriptorByName(name)
		if err != nil {
			t.Fatal(err)
		}
		if d.(protoreflect.MethodDescriptor).Input().Fields().ByName("workspace_id") == nil {
			t.Errorf("%s needs the plan of a workspace it doesn't name", m)
		}
	}
}

// Once a plan has ended a workspace still reads everything and gets out of
// everything: no read, and nothing that stops, removes, leaves or pays, needs
// the plan. Deleting a review decision is the one exception: it sends the
// decision's document to be read again.
func TestReadingAndLeavingNeedNoPlan(t *testing.T) {
	free := []string{"Get", "List", "Read", "Preview", "Export", "Cancel", "Delete", "Dismiss", "Stop", "Pause", "Disconnect", "Unlink",
		"Revoke", "Unpublish", "Validate"}
	for _, m := range methods() {
		name := m[strings.LastIndex(m, "/")+1:]
		if m == foundryv1.FoundryService_DeleteFoundryReviewDecision_FullMethodName {
			continue
		}
		if access.NeedsPlan(m) && slices.ContainsFunc(free, func(p string) bool { return strings.HasPrefix(name, p) }) {
			t.Errorf("%s needs the plan", name)
		}
	}
	for _, m := range []string{
		foundryv1.FoundryService_CreateFoundryProCheckout_FullMethodName, foundryv1.FoundryService_ResumeFoundryPro_FullMethodName,
		foundryv1.FoundryService_UpdateFoundryEnrichment_FullMethodName,
	} {
		if access.NeedsPlan(m) {
			t.Errorf("%s needs the plan", m)
		}
	}
}

// workGolden is testdata/plan-work.json: the REST operation ids of the methods
// that need the plan. contract/plan-work.json is its copy, from which the
// site's mock refuses what the backend refuses. Write it again with
// `go test ./workspace/access -update` after a change.
const workGolden = "testdata/plan-work.json"

func TestWorkGolden(t *testing.T) {
	var work []string
	for _, m := range access.PlanNeedMethods() {
		if access.NeedsPlan(m) {
			service, method, _ := strings.Cut(strings.TrimPrefix(m, "/helix.foundry.v1."), "/")
			work = append(work, service+"_"+method)
		}
	}
	want, err := json.MarshalIndent(work, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateUses {
		if err := os.WriteFile(workGolden, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(workGolden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the methods that need the plan differ from %s: run `go test ./workspace/access -update`, then `pnpm contract:sync`", workGolden)
	}
}
