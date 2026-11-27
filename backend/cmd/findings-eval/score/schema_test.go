package score

import "testing"

func TestSamplePredsAreTheOntologysRules(t *testing.T) {
	got, err := SamplePreds("../../../sample/acme.json")
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := got["renewal_due"]; !ok || p.Kind != "derived" || p.Name != "renewal_due" {
		t.Fatalf("%+v", got)
	}
	if _, err := SamplePreds("../../../sample/nothing.json"); err == nil {
		t.Fatal("a missing bundle is read")
	}
}
