package model

import (
	"slices"
	"testing"
)

func TestMappedSources(t *testing.T) {
	// A load reads the sources its mappings name: a nested mapping reads its
	// parent's, so it names none; each source once, sorted.
	t.Run("lists the sources mappings read", func(t *testing.T) {
		got, err := MappedSources(`
[mappings.offices]
source = "doc_b"
records = "/offices"
[mappings.office_visits]
parent = "offices"
records = "/visits"
[mappings.customers]
source = "src_1"
[mappings.orders]
source = "doc_b"
records = "/orders"
[extractions.docs]
documents = "all"
`)
		if err != nil || !slices.Equal(got, []string{"doc_b", "src_1"}) {
			t.Fatalf("MappedSources = (%v, %v)", got, err)
		}
		none, err := MappedSources(`[extractions.docs]` + "\n" + `documents = "all"`)
		if err != nil || len(none) != 0 {
			t.Fatalf("routes alone = (%v, %v)", none, err)
		}
	})
	// Mappings it can't read are an error, never "reads nothing".
	t.Run("refuses mappings it can't read", func(t *testing.T) {
		for name, toml := range map[string]string{
			"not TOML":              "[mappings",
			"mappings not a table":  `mappings = 1`,
			"a mapping not a table": "[mappings]\norders = 1",
			"a source not a string": "[mappings.orders]\nsource = 1",
		} {
			if _, err := MappedSources(toml); err == nil {
				t.Errorf("%s: no error", name)
			}
		}
	})
}
