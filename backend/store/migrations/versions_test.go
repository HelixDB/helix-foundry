package migrations

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"
)

// Every migration in FS has a version of its own: goose refuses a sequence
// in which two files share one, so a clash (two branches picking the same
// version, which git merges without a conflict) would stop every start and
// every migration run.
func TestMigrationVersionsAreUnique(t *testing.T) {
	files, err := fs.Glob(FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]string{}
	for _, f := range files {
		prefix, _, ok := strings.Cut(f, "_")
		if !ok {
			t.Fatalf("migration %s has no <version>_ prefix", f)
		}
		v, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			t.Fatalf("migration %s: version %q: %v", f, prefix, err)
		}
		if other, ok := seen[v]; ok {
			t.Errorf("migrations %s and %s share version %d", other, f, v)
		}
		seen[v] = f
	}
	if seen[foundryAuditEvents] == "" {
		t.Errorf("no migration has the audit log's version %d", foundryAuditEvents)
	}
}

// subgraphLayers are the migrations of the subgraphs layers, in the order
// they were built: each layer appends its own. Hosted runs Foundry's
// migrations in one sequence with its own, and goose refuses a version
// below one already applied, so a later layer's migration sorts after every
// earlier layer's.
var subgraphLayers = []int64{foundrySubgraphs, foundryQuestionScope, foundrySubgraphDrafting, foundrySubgraphReloads, foundryAccessSubgraphGrants}

// Each layer's migration is in FS, and they ascend in build order.
func TestSubgraphLayerMigrationsSortInBuildOrder(t *testing.T) {
	files, err := fs.Glob(FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	versions := map[int64]bool{}
	for _, f := range files {
		prefix, _, _ := strings.Cut(f, "_")
		if v, err := strconv.ParseInt(prefix, 10, 64); err == nil {
			versions[v] = true
		}
	}
	for i, v := range subgraphLayers {
		if !versions[v] {
			t.Errorf("no migration has layer %d's version %d", i+2, v)
		}
		if i > 0 && v <= subgraphLayers[i-1] {
			t.Errorf("layer %d's version %d is not after layer %d's %d", i+2, v, i+1, subgraphLayers[i-1])
		}
	}
}
