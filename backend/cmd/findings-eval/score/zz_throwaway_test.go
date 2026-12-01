package score

import (
	"fmt"
	"os"
	"testing"
)

func TestThrowawayHunter(t *testing.T) {
	path := os.Getenv("REC")
	if path == "" {
		t.Skip()
	}
	rec, err := LoadRecording(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := LoadVCPlanted("../../../../tests/findings/vc/planted.json")
	if err != nil {
		t.Fatal(err)
	}
	s := ScoreHunter(p, rec.Variants)
	fmt.Printf("HUNTER proposed=%d found=%v precision=%v excess=%v\n", s.Proposed, s.Found, s.Precision, s.Excess)
	for _, v := range rec.Variants {
		fmt.Printf("  variant id=%s why=%s new=%d state=%s domains=%v\n", VariantID(v), v.Why, v.New, v.State, v.NewDomains)
	}
}
