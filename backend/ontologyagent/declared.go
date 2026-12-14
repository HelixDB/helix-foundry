package ontologyagent

import (
	"cmp"
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Declared is what a table's database declares of it, sent with the table's file (SourceDescriptor.declared,
// contract 4.36.0; unique and outside_foreign_keys from 4.39.0): its columns
// in order with their types and nullability, its primary key, its unique
// keys, its foreign keys to the request's other tables, and the tables it
// references that the request leaves out. The agent shows it beside the
// file's fields and refuses one naming a column or a source it doesn't
// hold, so DeclaredSchemas sends only what checks out.
type Declared struct {
	Columns    []DeclaredColumn `json:"columns"`
	PrimaryKey []string         `json:"primary_key,omitempty"`
	// Unique are its unique keys other than the primary key, each its
	// columns in key order.
	Unique      [][]string           `json:"unique,omitempty"`
	ForeignKeys []DeclaredForeignKey `json:"foreign_keys,omitempty"`
	// OutsideForeignKeys are its foreign keys to tables the request doesn't
	// send, each naming its table.
	OutsideForeignKeys []OutsideForeignKey `json:"outside_foreign_keys,omitempty"`
}

// DeclaredColumn is one declared column.
type DeclaredColumn struct {
	Name string `json:"name"`
	// DBType is the type in the database's words (`character varying`,
	// `varchar(40)`); empty when the connector gives none.
	DBType  string `json:"db_type,omitempty"`
	NotNull bool   `json:"not_null,omitempty"`
}

// DeclaredForeignKey is a foreign key: each (local, referenced) column pair,
// in key order, into the source References.
type DeclaredForeignKey struct {
	Columns    [][2]string `json:"columns"`
	References string      `json:"references"`
}

// OutsideForeignKey is a foreign key to a table the request leaves out: its
// local columns in key order, and the table as the database names it,
// `<schema>.<table>`.
type OutsideForeignKey struct {
	Columns []string `json:"columns"`
	Table   string   `json:"table"`
}

// DeclaringTable is one table a request sends from a database connector:
// its connector, that connector's schema (a MySQL database), and its stored
// discovery.
type DeclaringTable struct {
	ConnectorID string
	Schema      string
	Row         *model.ConnectorTable
}

// DeclaredSchemas reads each table's stored discovery (connector_tables'
// columns, primary key, unique keys and foreign keys) into what it declares,
// by its source id (TableSourceID). tables are every table the request sends
// from one database's connectors: one connector per schema (or MySQL
// database) of it, or several, so a key into another schema finds its table
// when another connector sends it.
//
// A table whose columns don't read, or that has none with a name, declares
// nothing. A column named twice keeps its first place, and a type past
// MaxDBTypeBytes is cut. A primary key naming a column the table doesn't
// declare is left out whole, and so is a unique key, or one over the primary
// key's columns in any order.
//
// A foreign key is its rows under one constraint name, into one table. One
// from a column the table doesn't declare is left out. One into a sent table
// (its own connector's first, else the first connector's in tables that
// sends that schema's table) is sent unless it names a column that table
// doesn't declare (a table that declares none is taken at its word); one into
// a table nothing sends is named in OutsideForeignKeys, `<schema>.<table>`.
// Rows stored before discovery named constraints are one key each, but rows
// without a name into one table that reference more than one of its columns
// are left out together: one composite key and several single-column keys
// read alike, and taking a composite key's columns apart would join wrong.
func DeclaredSchemas(tables []DeclaringTable) map[string]*Declared {
	out := map[string]*Declared{}
	names := map[string]map[string]bool{} // source id to its declared column names
	sent := map[[2]string]string{}        // a (schema, table) to the source id first sending it
	owned := map[[2]string]bool{}         // a (connector, table) sent
	for _, t := range tables {
		id := TableSourceID(t.ConnectorID, t.Row.TableName)
		if _, ok := sent[[2]string{t.Schema, t.Row.TableName}]; !ok {
			sent[[2]string{t.Schema, t.Row.TableName}] = id
		}
		owned[[2]string{t.ConnectorID, t.Row.TableName}] = true
		var columns []connector.Column
		if json.Unmarshal(t.Row.Columns, &columns) != nil || len(columns) == 0 {
			continue
		}
		d := &Declared{}
		seen := map[string]bool{}
		for _, c := range columns {
			if c.Name == "" || seen[c.Name] {
				continue
			}
			seen[c.Name] = true
			d.Columns = append(d.Columns, DeclaredColumn{Name: c.Name, DBType: cut(c.Type), NotNull: !c.Nullable})
		}
		if len(d.Columns) == 0 {
			continue
		}
		holds := func(key []string) bool {
			return len(key) > 0 && len(slices.Compact(slices.Sorted(slices.Values(key)))) == len(key) &&
				!slices.ContainsFunc(key, func(c string) bool { return !seen[c] })
		}
		var key []string
		_ = json.Unmarshal(t.Row.PrimaryKey, &key)
		if holds(key) {
			d.PrimaryKey = key
		}
		for _, unique := range connector.UniqueKeys(columns) {
			if holds(unique) && !connector.SameColumns(unique, d.PrimaryKey) {
				d.Unique = append(d.Unique, unique)
			}
		}
		out[id], names[id] = d, seen
	}
	for _, t := range tables {
		id := TableSourceID(t.ConnectorID, t.Row.TableName)
		d := out[id]
		if d == nil {
			continue
		}
		var pairs []connector.ForeignKey
		_ = json.Unmarshal(t.Row.ForeignKeys, &pairs)
		for _, key := range foreignKeys(pairs) {
			first := key[0]
			if slices.ContainsFunc(key, func(fk connector.ForeignKey) bool { return !names[id][fk.Column] }) {
				continue
			}
			schema := cmp.Or(first.ReferencedSchema, t.Schema)
			ref, ok := sent[[2]string{schema, first.ReferencedTable}]
			if schema == t.Schema && owned[[2]string{t.ConnectorID, first.ReferencedTable}] {
				ref, ok = TableSourceID(t.ConnectorID, first.ReferencedTable), true
			}
			if !ok {
				outside := OutsideForeignKey{Table: schema + "." + first.ReferencedTable}
				for _, fk := range key {
					outside.Columns = append(outside.Columns, fk.Column)
				}
				if !slices.ContainsFunc(d.OutsideForeignKeys, func(o OutsideForeignKey) bool {
					return o.Table == outside.Table && slices.Equal(o.Columns, outside.Columns)
				}) {
					d.OutsideForeignKeys = append(d.OutsideForeignKeys, outside)
				}
				continue
			}
			referenced, declares := names[ref]
			if declares && slices.ContainsFunc(key, func(fk connector.ForeignKey) bool { return !referenced[fk.ReferencedColumn] }) {
				continue
			}
			sending := DeclaredForeignKey{References: ref}
			for _, fk := range key {
				sending.Columns = append(sending.Columns, [2]string{fk.Column, fk.ReferencedColumn})
			}
			if !slices.ContainsFunc(d.ForeignKeys, func(f DeclaredForeignKey) bool {
				return f.References == ref && slices.Equal(f.Columns, sending.Columns)
			}) {
				d.ForeignKeys = append(d.ForeignKeys, sending)
			}
		}
	}
	return out
}

// foreignKeys groups a table's stored foreign-key rows into keys, each its
// rows in key order, in the order their first rows are stored. Named rows
// are grouped by constraint and referenced table. A row without a name is a
// key of its own, unless rows without one into the same table reference more
// than one of its columns: those are left out (see DeclaredSchemas).
func foreignKeys(pairs []connector.ForeignKey) [][]connector.ForeignKey {
	type target struct{ schema, table string }
	unnamed := map[target]map[string]bool{} // a table to the columns the rows without a name reference
	for _, fk := range pairs {
		if fk.Constraint != "" {
			continue
		}
		t := target{fk.ReferencedSchema, fk.ReferencedTable}
		if unnamed[t] == nil {
			unnamed[t] = map[string]bool{}
		}
		unnamed[t][fk.ReferencedColumn] = true
	}
	type named struct {
		target
		constraint string
	}
	var out [][]connector.ForeignKey
	at := map[named]int{} // a named key to its place in out
	for _, fk := range pairs {
		t := target{fk.ReferencedSchema, fk.ReferencedTable}
		if fk.Constraint == "" {
			if len(unnamed[t]) == 1 {
				out = append(out, []connector.ForeignKey{fk})
			}
			continue
		}
		k := named{t, fk.Constraint}
		i, ok := at[k]
		if !ok {
			i, at[k] = len(out), len(out)
			out = append(out, nil)
		}
		out[i] = append(out[i], fk)
	}
	return out
}

// MaxDBTypeBytes bounds a declared type: a MySQL COLUMN_TYPE spells out an
// enum's or a set's every value.
const MaxDBTypeBytes = 100

// cut is typ within MaxDBTypeBytes, ending in "…" when cut, never inside a
// UTF-8 sequence.
func cut(typ string) string {
	if len(typ) <= MaxDBTypeBytes {
		return typ
	}
	end := MaxDBTypeBytes
	for end > 0 && !utf8.RuneStart(typ[end]) {
		end--
	}
	return typ[:end] + "…"
}
