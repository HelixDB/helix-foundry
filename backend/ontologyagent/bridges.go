package ontologyagent

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// database is a database connector's database, as a key into another of its
// schemas reaches it: a Postgres database's schemas, or a MySQL server's
// databases.
type database struct {
	kind, host string
	port       int
	name       string
}

// place is a declaring connector's database and schema (a MySQL database).
type place struct {
	db     database
	schema string
}

// declaringPlace is where conn's tables declare their keys: its database and
// schema. Only PostgreSQL and MySQL connectors declare keys (ok false for
// any other kind).
func declaringPlace(conn *model.Connector) (place, bool) {
	if conn.Kind != "postgres" && conn.Kind != "mysql" {
		return place{}, false
	}
	var settings connector.DatabaseSettings
	_ = json.Unmarshal(conn.Config, &settings) // prepared settings: a Postgres schema is set, and MySQL has its database only
	db := database{conn.Kind, strings.ToLower(settings.Host), settings.Port, settings.Database}
	if conn.Kind == "mysql" {
		db.name = "" // a MySQL database is a schema of its server
	}
	return place{db, cmp.Or(settings.Schema, settings.Database)}, true
}

// SentTable is a connector table a request sends, with its stored discovery.
type SentTable struct {
	ConnectorID string
	Row         *model.ConnectorTable
}

// ForeignKeyEdge is a foreign key between two tables a request sends, by
// their source ids (TableSourceID): Columns are each pair of a From column
// and the To column it references, in key order, and Constraint the key's
// name in its database, "" when its rows carry none.
type ForeignKeyEdge struct {
	From, To   string
	Columns    [][2]string
	Constraint string
}

// ForeignKeyEdges are the foreign keys among tables as a generation's
// request declares them to the agent (DeclaredSchemas over each database's
// tables together, so a key into another schema of the same database finds
// its table), each with its constraint's name, in the order of tables and
// then of each table's keys. Only PostgreSQL and MySQL connectors' tables
// declare keys; a table whose connector isn't in connectors declares none,
// and a table sent twice counts once.
//
//	ForeignKeyEdges(connectors, []SentTable{{"conn-1", orders}, {"conn-1", customers}})
//	// [{From: src(orders), To: src(customers), Columns: [[customer_id id]], Constraint: "orders_customer_id_fkey"}]
func ForeignKeyEdges(connectors []*model.Connector, tables []SentTable) []ForeignKeyEdge {
	places := map[string]place{}
	for _, c := range connectors {
		if at, ok := declaringPlace(c); ok {
			places[c.ID] = at
		}
	}
	var order []database
	discovered := map[database][]DeclaringTable{}
	names := map[string]string{} // a sent table's source id to its name
	for _, t := range tables {
		at, ok := places[t.ConnectorID]
		id := TableSourceID(t.ConnectorID, t.Row.TableName)
		if _, sent := names[id]; !ok || sent {
			continue
		}
		names[id] = t.Row.TableName
		if _, seen := discovered[at.db]; !seen {
			order = append(order, at.db)
		}
		discovered[at.db] = append(discovered[at.db], DeclaringTable{ConnectorID: t.ConnectorID, Schema: at.schema, Row: t.Row})
	}
	var out []ForeignKeyEdge
	for _, db := range order {
		sending := discovered[db]
		declared := DeclaredSchemas(sending)
		for _, t := range sending {
			from := TableSourceID(t.ConnectorID, t.Row.TableName)
			d := declared[from]
			if d == nil {
				continue
			}
			var pairs []connector.ForeignKey
			_ = json.Unmarshal(t.Row.ForeignKeys, &pairs)
			keys := foreignKeys(pairs)
			for _, fk := range d.ForeignKeys {
				edge := ForeignKeyEdge{From: from, To: fk.References, Columns: fk.Columns}
				// The key's rows: those into its table, pair for pair.
				if i := slices.IndexFunc(keys, func(key []connector.ForeignKey) bool {
					return key[0].ReferencedTable == names[fk.References] && slices.EqualFunc(key, fk.Columns, func(row connector.ForeignKey, pair [2]string) bool {
						return row.Column == pair[0] && row.ReferencedColumn == pair[1]
					})
				}); i >= 0 {
					edge.Constraint = keys[i][0].Constraint
				}
				out = append(out, edge)
			}
		}
	}
	return out
}
