package connector

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/go-mysql-org/go-mysql/replication"
)

// mysqlTable names a table of any database on the server.
type mysqlTable struct{ schema, name string }

// mysqlCascade is a foreign key whose ON DELETE or ON UPDATE changes the
// child's rows along with the parent's.
type mysqlCascade struct {
	child mysqlTable
	// columns are the child's, each with the parent's column it follows.
	columns, referenced []string
	// onDelete and onUpdate are the key's actions (DELETE_RULE, UPDATE_RULE).
	onDelete, onUpdate string
}

// mysqlCascades are the server's cascading foreign keys by parent, and each
// parent's columns in order, by which the binlog names them; a parent the
// user may not read has none.
type mysqlCascades struct {
	byParent map[mysqlTable][]mysqlCascade
	columns  map[mysqlTable][]string
}

// mysqlUnloggedCascades reads the foreign keys that change rows the binlog
// says nothing of: InnoDB applies a CASCADE or a SET NULL itself, below the
// server that writes the binlog, which holds the parent's row alone. From 9.6
// the server applies them and logs each child row, unless it runs with
// innodb_native_foreign_keys, a variable older servers (and MariaDB, whose
// cascades are InnoDB's too) don't have; there is then nothing to read.
//
// Every database's keys the user can see are read, not only the connection's,
// since a cascade may pass through a table of another one. A key into or out
// of a table the user may not read is seen from a child it may read; a chain
// through two it may not is not.
func mysqlUnloggedCascades(ctx context.Context, q queryer) (mysqlCascades, error) {
	c := mysqlCascades{byParent: map[mysqlTable][]mysqlCascade{}, columns: map[mysqlTable][]string{}}
	logged := false
	if err := sqlRows(ctx, q, "SHOW GLOBAL VARIABLES WHERE Variable_name = 'innodb_native_foreign_keys'", nil, func(r *sql.Rows) error {
		var name, value string
		err := r.Scan(&name, &value)
		logged = strings.EqualFold(value, "OFF")
		return err
	}); err != nil || logged {
		return c, err
	}
	var last string
	if err := sqlRows(ctx, q, `SELECT k.TABLE_SCHEMA, k.TABLE_NAME, k.CONSTRAINT_NAME, k.COLUMN_NAME, k.REFERENCED_TABLE_SCHEMA, k.REFERENCED_TABLE_NAME,
  k.REFERENCED_COLUMN_NAME, r.DELETE_RULE, r.UPDATE_RULE
FROM information_schema.REFERENTIAL_CONSTRAINTS r
JOIN information_schema.KEY_COLUMN_USAGE k ON k.CONSTRAINT_SCHEMA = r.CONSTRAINT_SCHEMA AND k.CONSTRAINT_NAME = r.CONSTRAINT_NAME AND k.TABLE_NAME = r.TABLE_NAME
WHERE k.REFERENCED_TABLE_NAME IS NOT NULL AND (r.DELETE_RULE IN ('CASCADE', 'SET NULL') OR r.UPDATE_RULE IN ('CASCADE', 'SET NULL'))
ORDER BY k.TABLE_SCHEMA, k.TABLE_NAME, k.CONSTRAINT_NAME, k.ORDINAL_POSITION`, nil, func(r *sql.Rows) error {
		var child, parent mysqlTable
		var constraint, column, referenced, onDelete, onUpdate string
		if err := r.Scan(&child.schema, &child.name, &constraint, &column, &parent.schema, &parent.name, &referenced, &onDelete, &onUpdate); err != nil {
			return err
		}
		if key := child.schema + "\x00" + child.name + "\x00" + constraint; key != last {
			last = key
			c.byParent[parent] = append(c.byParent[parent], mysqlCascade{child: child, onDelete: onDelete, onUpdate: onUpdate})
		}
		keys := c.byParent[parent]
		k := &keys[len(keys)-1]
		k.columns, k.referenced = append(k.columns, column), append(k.referenced, referenced)
		return nil
	}); err != nil {
		return c, err
	}
	parents := map[string][]string{}
	for p := range c.byParent {
		parents[p.schema] = append(parents[p.schema], p.name)
	}
	for schema, names := range parents {
		columns, err := mysqlColumnsOf(ctx, q, schema, names)
		if err != nil {
			return c, err
		}
		for name, cols := range columns {
			for _, col := range cols {
				c.columns[mysqlTable{schema, name}] = append(c.columns[mysqlTable{schema, name}], col.Name)
			}
		}
	}
	return c, nil
}

// decodes reports a parent whose updated rows must be read, to tell whether
// a referenced column changed; that a row was deleted is the event itself.
func (c mysqlCascades) decodes(t mysqlTable) bool {
	return slices.ContainsFunc(c.byParent[t], func(k mysqlCascade) bool { return k.updates() })
}

func (k mysqlCascade) updates() bool { return k.onUpdate == "CASCADE" || k.onUpdate == "SET NULL" }

// reach adds to out the tables whose rows a change to rows of t may have
// changed with them: deleted rows, or changed columns of theirs. It follows
// each key by what it does to the child, whose own children follow in turn;
// seen ends a cycle, as of a table that references itself.
func (c mysqlCascades) reach(t mysqlTable, deleted bool, changed []string, out map[mysqlTable]bool, seen map[string]bool) {
	at := fmt.Sprintf("%q %t %q", []string{t.schema, t.name}, deleted, changed)
	if seen[at] {
		return
	}
	seen[at] = true
	for _, k := range c.byParent[t] {
		if deleted && k.onDelete == "CASCADE" {
			out[k.child] = true
			c.reach(k.child, true, nil, out, seen)
		}
		moved := slices.ContainsFunc(k.referenced, func(column string) bool { return slices.Contains(changed, column) })
		if deleted && k.onDelete == "SET NULL" || moved && k.updates() {
			out[k.child] = true
			c.reach(k.child, false, k.columns, out, seen)
		}
	}
}

// cascade reads in full each followed table whose rows a logged change to
// its parent's may have changed: nothing says which of them, and the rows
// stored here are out of the connector's reach. So a sync that saw a parent's
// row deleted, or its referenced key changed, costs one full read of each
// table below it, and any other change to a parent costs nothing.
func (r *mysqlBinlogRead) cascade(e *replication.RowsEvent) {
	parent := mysqlTable{string(e.Table.Schema), string(e.Table.Table)}
	keys := r.cascades.byParent[parent]
	if len(keys) == 0 {
		return
	}
	reached := map[mysqlTable]bool{}
	switch e.Type() {
	case replication.EnumRowsEventTypeInsert:
		return
	case replication.EnumRowsEventTypeDelete:
		r.cascades.reach(parent, true, nil, reached, map[string]bool{})
	default: // an update, one that logs part of a JSON value among them
		r.cascades.reach(parent, false, r.cascades.changed(parent, e), reached, map[string]bool{})
	}
	for _, name := range slices.Sorted(maps.Keys(r.tables)) {
		if reached[mysqlTable{r.database, name}] {
			r.reset(r.tables[name], "cascade", fmt.Sprintf("a change to %s may have cascaded to its rows, which MySQL doesn't log", parent.name))
		}
	}
}

// changed is the parent's referenced columns an update changed the value of
// in any row, compared as the binlog holds them: one written in another case
// counts, where the column's collation may not. Every one counts when the
// event's columns aren't the ones known: a parent the user may not read, or
// one altered since.
func (c mysqlCascades) changed(parent mysqlTable, e *replication.RowsEvent) []string {
	var referenced []string
	for _, k := range c.byParent[parent] {
		for _, column := range k.referenced {
			if k.updates() && !slices.Contains(referenced, column) {
				referenced = append(referenced, column)
			}
		}
	}
	columns := c.columns[parent]
	if len(columns) != int(e.ColumnCount) {
		return referenced
	}
	return slices.DeleteFunc(referenced, func(column string) bool {
		at := slices.Index(columns, column)
		for i := 0; i+1 < len(e.Rows); i += 2 {
			before, after := e.Rows[i], e.Rows[i+1]
			if at < 0 || at >= len(before) || at >= len(after) || !reflect.DeepEqual(before[at], after[at]) {
				return false
			}
		}
		return true
	})
}
