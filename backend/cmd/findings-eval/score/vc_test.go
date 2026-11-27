package score

import (
	"slices"
	"testing"
)

// V3's round is only in a Press release: a path that reads no document is not expected to raise it, and nothing else.
func TestWithoutDocuments(t *testing.T) {
	p, err := LoadVCPlanted("../../../../tests/findings/vc/planted.json")
	if err != nil {
		t.Fatal(err)
	}
	want := p.Expected("vc.sql")
	got := p.WithoutDocuments(want)
	if !slices.Contains(want, "eskmintsampleworks.example") || slices.Contains(got, "eskmintsampleworks.example") {
		t.Errorf("V3 is expected with documents and not without: %v / %v", want, got)
	}
	if len(got) != len(want)-1 {
		t.Errorf("%d of %d leads left, want one fewer", len(got), len(want))
	}
}
