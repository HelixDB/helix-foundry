package workers

import (
	"os"
	"reflect"
	"slices"
	"testing"
)

// Every worker's folder is listed once, under its own name, so a new worker
// can't be left out of the hosts that install All.
func TestAllListsEveryWorker(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != "kit" { // kit is what every worker is built from, not a worker
			want = append(want, e.Name())
		}
	}
	var got []string
	for _, w := range All() {
		if w.Name == "" || reflect.TypeOf(w.New).Kind() != reflect.Func {
			t.Errorf("worker %q: a name and a constructor are both needed", w.Name)
		}
		got = append(got, w.Name)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("All() lists %v; the worker folders are %v", got, want)
	}
}
