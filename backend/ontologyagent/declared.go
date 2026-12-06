package ontologyagent

import (
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Declared is what a table's database declares of it, sent with the table's file (SourceDescriptor.declared,
// contract 4.36.0): its columns in order with their types and nullability,
// its primary key, and its foreign keys to the request's other tables. The
// agent shows it beside the file's fields and refuses one naming a column or
// a source it doesn't hold, so DeclaredSchemas sends only what checks out.
type Declared struct {
	Columns     []DeclaredColumn     `json:"columns"`
	PrimaryKey  []string             `json:"primary_key,omitempty"`
	ForeignKeys []DeclaredForeignKey `json:"foreign_keys,omitempty"`
	// ForeignKeysOutside counts the foreign keys to tables the request
	// doesn't send.
	ForeignKeysOutside int `json:"foreign_keys_outside,omitempty"`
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
// in key order, into the source References. connector_tables keeps one row
// per column and no constraint name, so DeclaredSchemas sends single-column
// keys only.
type DeclaredForeignKey struct {
	Columns    [][2]string `json:"columns"`
	References string      `json:"references"`
}

// DeclaredSchemas reads each table's stored discovery (connector_tables'
// columns, primary key and foreign keys) into what it declares, by its
// source id (TableSourceID). A table whose columns don't read, or that has
// none with a name, declares nothing. A column named twice keeps its first
// place, and a type past MaxDBTypeBytes is cut. A primary key naming a column
// the table doesn't declare is left out whole. A foreign key from an
// undeclared column, or to a column its table doesn't declare, is left out;
// one to a table not in rows is counted in ForeignKeysOutside. Rows into one
// table that reference more than one of its columns are left out together:
// with no constraint name, one composite key and several single-column keys
// read alike, and taking a composite key's columns apart would join wrong.
// rows are the tables the request sends, all of connectorID.
func DeclaredSchemas(connectorID string, rows []*model.ConnectorTable) map[string]*Declared {
	out := map[string]*Declared{}
	names := map[string]map[string]bool{} // source id to its declared column names
	for _, row := range rows {
		var columns []connector.Column
		if json.Unmarshal(row.Columns, &columns) != nil || len(columns) == 0 {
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
		var key []string
		_ = json.Unmarshal(row.PrimaryKey, &key)
		distinct := slices.Compact(slices.Sorted(slices.Values(key)))
		if len(key) > 0 && len(distinct) == len(key) && !slices.ContainsFunc(key, func(c string) bool { return !seen[c] }) {
			d.PrimaryKey = key
		}
		id := TableSourceID(connectorID, row.TableName)
		out[id], names[id] = d, seen
	}
	sent := map[string]bool{}
	for _, row := range rows {
		sent[TableSourceID(connectorID, row.TableName)] = true
	}
	for _, row := range rows {
		id := TableSourceID(connectorID, row.TableName)
		d := out[id]
		if d == nil {
			continue
		}
		var keys []connector.ForeignKey
		_ = json.Unmarshal(row.ForeignKeys, &keys)
		referencedColumns := map[string]map[string]bool{} // referenced table to the columns its rows name
		for _, fk := range keys {
			if referencedColumns[fk.ReferencedTable] == nil {
				referencedColumns[fk.ReferencedTable] = map[string]bool{}
			}
			referencedColumns[fk.ReferencedTable][fk.ReferencedColumn] = true
		}
		for _, fk := range keys {
			if len(referencedColumns[fk.ReferencedTable]) > 1 {
				continue
			}
			ref := TableSourceID(connectorID, fk.ReferencedTable)
			// A referenced table that declares no columns is taken at its word.
			referenced, declares := names[ref]
			switch {
			case !names[id][fk.Column]:
			case !sent[ref]:
				d.ForeignKeysOutside++
			case !declares || referenced[fk.ReferencedColumn]:
				d.ForeignKeys = append(d.ForeignKeys, DeclaredForeignKey{Columns: [][2]string{{fk.Column, fk.ReferencedColumn}}, References: ref})
			}
		}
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
