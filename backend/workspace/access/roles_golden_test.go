package access_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

var updateUses = flag.Bool("update", false, "write testdata/role-uses.json from the uses and defaults")

// usesGolden is testdata/role-uses.json: each role's default level in every
// area, and the use of every method by its REST operation id
// (FoundryService_AskFoundryQuestion). contract/role-uses.json is its copy,
// from which the site's mock refuses what the backend refuses. Write it again
// with `go test ./workspace/access -update` after a change.
const usesGolden = "testdata/role-uses.json"

type goldenUse struct {
	Need  string   `json:"need"`
	Areas []string `json:"areas,omitempty"`
}

type golden struct {
	Defaults map[string]map[string]string `json:"defaults"`
	Uses     map[string]goldenUse         `json:"uses"`
}

func TestUsesGolden(t *testing.T) {
	g := golden{Defaults: map[string]map[string]string{}, Uses: map[string]goldenUse{}}
	for _, r := range access.Roles() {
		g.Defaults[r.Key()] = map[string]string{}
		for _, a := range access.Areas() {
			g.Defaults[r.Key()][a.Key()] = access.Default(r, a).Key()
		}
	}
	for _, m := range access.UseMethods() {
		u := access.UseOf(m)
		gu := goldenUse{Need: "view"}
		switch {
		case len(u.Areas()) == 0:
			gu.Need = "free"
		case u.Edits():
			gu.Need = "edit"
		}
		for _, a := range u.Areas() {
			gu.Areas = append(gu.Areas, a.Key())
		}
		// /helix.foundry.v1.FoundryService/X is grpc-gateway's FoundryService_X.
		service, method, _ := strings.Cut(strings.TrimPrefix(m, "/helix.foundry.v1."), "/")
		g.Uses[service+"_"+method] = gu
	}
	want, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateUses {
		if err := os.WriteFile(usesGolden, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(usesGolden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the uses differ from %s: run `go test ./workspace/access -update`, then `pnpm contract:sync`", usesGolden)
	}
}
