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
