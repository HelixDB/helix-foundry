package score

import (
	"os"
	"slices"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
)

const (
	vcDir    = "../../../../tests/findings/vc/"
	vcBundle = "../../../sample/vc.json"
)

// The engine over the tables answers the confirmed hunt as the generator's predicate does: the same leads, the
// press-only one (V3) apart, since a table has no press release in it. Twins are one lead.
func TestEngineAnswersTheConfirmedHuntAsThePredicateDoes(t *testing.T) {
	e, err := LoadVCEngine(vcDir+"vc.sql", vcBundle)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(vcDir + "hunt.json")
	if err != nil {
		t.Fatal(err)
	}
	crit, err := findings.ParseCriteria(raw)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := SampleSchema(vcBundle)
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.Leads(crit, schema.Fills)
	if err != nil {
		t.Fatal(err)
	}
	planted, err := LoadVCPlanted(vcDir + "planted.json")
	if err != nil {
		t.Fatal(err)
	}
	want := planted.WithoutDocuments(planted.Snapshots["vc.sql"].Leads)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the engine finds %d leads, the predicate %d:\nengine %v\npredicate %v", len(got), len(want), got, want)
	}
}

func TestParseInsertsReadsTextNumbersAndNull(t *testing.T) {
	got, err := parseInserts("INSERT INTO t (a, b, c, d) VALUES\n  ('it''s', 1.5, NULL, '2022-11-03 09:10:00+00'),\n  ('x, (y)', 2, 'z', NULL);\n")
	if err != nil {
		t.Fatal(err)
	}
	rows := got["t"]
	if len(rows) != 2 || rows[0]["a"] != "it's" || rows[0]["b"] != 1.5 || rows[0]["c"] != nil || rows[0]["d"] != "2022-11-03T09:10:00Z" ||
		rows[1]["a"] != "x, (y)" || rows[1]["b"] != 2.0 || rows[1]["c"] != "z" || rows[1]["d"] != nil {
		t.Fatalf("%v", rows)
	}
}

func TestCompare(t *testing.T) {
	for _, tc := range []struct {
		have any
		op   string
		want any
		ok   bool
	}{
		{"devtools", "=", "devtools", true}, {"Developer Tools", "contains", "Tools", true}, {"Developer Tools", "contains", "tools", false},
		{"dev tools", "starts_with", "dev", true}, {nil, "=", "x", false}, {nil, "!=", "x", true}, {nil, "is_null", nil, true},
		{"2023-04-11", ">=", "2023-04-01", true}, {6e6, ">=", 5e6, true}, {4e6, ">", 5e6, false}, {"x", ">", 5.0, false},
		{"2023-04", "<", "2023-04-11", true}, {1.0, "not_null", nil, true},
	} {
		if got := vcCompare(tc.have, tc.op, tc.want); got != tc.ok {
			t.Errorf("%v %s %v = %v", tc.have, tc.op, tc.want, got)
		}
	}
}

func TestSetScore(t *testing.T) {
	for _, tc := range []struct {
		name      string
		got, want []string
		r, p      float64
	}{
		{"all", []string{"a", "b"}, []string{"a", "b"}, 1, 1},
		{"half found, all right", []string{"a"}, []string{"a", "b"}, 0.5, 1},
		{"found all, half wrong", []string{"a", "b"}, []string{"a"}, 1, 0.5},
		{"nothing meant, nothing found", nil, nil, 1, 1},
		{"nothing meant, something found", []string{"a"}, nil, 1, 0},
		{"something meant, nothing found", nil, []string{"a"}, 0, 1},
	} {
		if r, p := SetScore(tc.got, tc.want); r != tc.r || p != tc.p {
			t.Errorf("%s: recall %v precision %v", tc.name, r, p)
		}
	}
}
