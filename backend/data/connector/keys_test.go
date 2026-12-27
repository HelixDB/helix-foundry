package connector

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

// A table's unique keys are kept on their columns and read back in key order.
func ExampleUniqueKeys() {
	columns := []Column{
		{Name: "id"},
		{Name: "code", Unique: []KeyPart{{Key: "orders_region_code_key", Position: 2}}},
		{Name: "region", Unique: []KeyPart{{Key: "orders_region_code_key", Position: 1}}},
	}
	fmt.Println(UniqueKeys(columns))
	// Output: [[region code]]
}

func TestUniqueKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		columns []Column
		want    [][]string
	}{
		"none": {[]Column{{Name: "id"}}, nil},
		"ordered by key name, each in key order": {[]Column{
			{Name: "a", Unique: []KeyPart{{Key: "z_key", Position: 1}, {Key: "a_key", Position: 2}}},
			{Name: "b", Unique: []KeyPart{{Key: "a_key", Position: 1}}},
		}, [][]string{{"b", "a"}, {"a"}}},
		"a key with a gap is none": {[]Column{
			{Name: "a", Unique: []KeyPart{{Key: "k", Position: 1}}},
			{Name: "b", Unique: []KeyPart{{Key: "k", Position: 3}}},
		}, nil},
		"a key with a position twice is none": {[]Column{
			{Name: "a", Unique: []KeyPart{{Key: "k", Position: 1}}},
			{Name: "b", Unique: []KeyPart{{Key: "k", Position: 1}}},
		}, nil},
		"a key starting past 1 is none": {[]Column{{Name: "a", Unique: []KeyPart{{Key: "k", Position: 2}}}}, nil},
		"the same columns under two names are one key": {[]Column{
			{Name: "a", Unique: []KeyPart{{Key: "k_constraint", Position: 1}, {Key: "k_index", Position: 1}}},
		}, [][]string{{"a"}}},
		"the same columns in another order are one key, the first by name": {[]Column{
			{Name: "a", Unique: []KeyPart{{Key: "k_ab", Position: 1}, {Key: "k_ba", Position: 2}}},
			{Name: "b", Unique: []KeyPart{{Key: "k_ab", Position: 2}, {Key: "k_ba", Position: 1}}},
		}, [][]string{{"a", "b"}}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := UniqueKeys(tc.columns); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("UniqueKeys = %v, want %v", got, tc.want)
			}
		})
	}
}

// Discovery places each unique key read on its columns in key order, and
// leaves out a key over a column the table doesn't list (one the user may
// not read, or a part that is no column).
func TestTableSetUniqueKeys(t *testing.T) {
	tables := newTableSet()
	orders := tables.table("orders")
	orders.Columns = []Column{{Name: "id"}, {Name: "code"}, {Name: "region"}}
	tables.unique("orders", "orders_region_code_key", "region")
	tables.unique("orders", "orders_region_code_key", "code")
	tables.unique("orders", "orders_hidden_key", "code")
	tables.unique("orders", "orders_hidden_key", "secret")
	tables.unique("orders", "orders_lower_key", "")
	tables.unique("gone", "gone_key", "id") // a table discovery doesn't list
	d, err := tables.discovery(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Tables) != 1 {
		t.Fatalf("tables = %v", tableNames(d))
	}
	if got := UniqueKeys(d.Tables[0].Columns); !reflect.DeepEqual(got, [][]string{{"region", "code"}}) {
		t.Fatalf("unique keys = %v", got)
	}
	// Stored, a column carries its places, and a column in none carries nothing.
	stored, _ := json.Marshal(d.Tables[0].Columns)
	want := `[{"name":"id"},{"name":"code","unique":[{"key":"orders_region_code_key","position":2}]},{"name":"region","unique":[{"key":"orders_region_code_key","position":1}]}]`
	if string(stored) != want {
		t.Fatalf("stored columns = %s\nwant %s", stored, want)
	}
}
