package connector

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// mysqlPageRows is how many rows one page of a read asks for. Vitess
// (PlanetScale) refuses any result over 64 MiB, its vttablet's gRPC cap, and
// a transaction's reads are never streamed, so a table is read in pages by a
// unique key. A page refused as too large is read again at half the size.
// A var so tests can page small tables.
var mysqlPageRows = 1000

// mysqlTooLargeRE matches the refusals a smaller page avoids: Vitess's
// message cap and row limit, and MySQL's max_allowed_packet.
var mysqlTooLargeRE = regexp.MustCompile(`(?i)larger than max|resourceexhausted|row count exceeded|packet bigger than`)

// mysqlTooLarge reports a result the server would not send in one piece.
func mysqlTooLarge(err error) bool {
	const erNetPacketTooLarge = 1153
	return err != nil && (mysqlErrorNumber(err) == erNetPacketTooLarge || mysqlTooLargeRE.MatchString(err.Error()))
}

// pageable reports a column whose values come back as text that, bound as an
// argument, compares exactly as the column does: integers, strings in their
// collation, bytes, dates and DATETIMEs. A DECIMAL bound as text would
// compare as a double, and a TIMESTAMP's text is in the session's zone, a
// server's own behind a vtgate (open), which may repeat an hour when daylight
// saving ends, so neither pages a full read.
func (c mysqlColumn) pageable() bool {
	switch c.DataType {
	case "tinyint", "smallint", "mediumint", "int", "bigint",
		"char", "varchar", "binary", "varbinary", "date", "datetime":
		return true
	}
	return false
}

// pageArg turns a column's value, as the text protocol returned it, into the
// argument a page's bound compares with.
func (c mysqlColumn) pageArg(raw []byte) (any, error) {
	switch c.DataType {
	case "tinyint", "smallint", "mediumint", "int", "bigint":
		if c.Unsigned {
			return strconv.ParseUint(string(raw), 10, 64)
		}
		return strconv.ParseInt(string(raw), 10, 64)
	case "binary", "varbinary":
		return slices.Clone(raw), nil
	}
	return string(raw), nil
}

// mysqlPageKey is the unique key a table is paged by: its primary key, else
// its first unique index over NOT NULL columns, every column pageable and
// indexed whole. Nil when it has none: the table is read in one query.
func mysqlPageKey(ctx context.Context, q queryer, database, table string, columns []mysqlColumn) ([]mysqlColumn, error) {
	type index struct {
		name    string
		columns []mysqlColumn
		usable  bool
	}
	var indexes []*index
	err := sqlRows(ctx, q, `SELECT INDEX_NAME, COLUMN_NAME, NULLABLE, SUB_PART FROM information_schema.STATISTICS
WHERE TABLE_SCHEMA=? AND TABLE_NAME=? AND NON_UNIQUE=0
ORDER BY INDEX_NAME='PRIMARY' DESC, INDEX_NAME, SEQ_IN_INDEX`, []any{database, table}, func(r *sql.Rows) error {
		var name, nullable string
		var column, subPart sql.NullString
		if err := r.Scan(&name, &column, &nullable, &subPart); err != nil {
			return err
		}
		if len(indexes) == 0 || indexes[len(indexes)-1].name != name {
			indexes = append(indexes, &index{name: name, usable: true})
		}
		at := indexes[len(indexes)-1]
		i := slices.IndexFunc(columns, func(c mysqlColumn) bool { return c.Name == column.String })
		// A functional key part has no column; a prefix or a NULL compares unlike the column.
		if !column.Valid || i < 0 || nullable == "YES" || subPart.Valid || !columns[i].pageable() {
			at.usable = false
			return nil
		}
		at.columns = append(at.columns, columns[i])
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, ix := range indexes {
		if ix.usable {
			return ix.columns, nil
		}
	}
	return nil, nil
}

// mysqlRowObject is the expression that encodes a row of columns as MySQL's
// JSON object. MySQL would write a BIT as base64 of its bytes, so a BIT(1) is
// compared, which gives true or false, and a wider one read as its number.
func mysqlRowObject(columns []mysqlColumn) string {
	pairs := make([]string, len(columns))
	for i, c := range columns {
		value := mysqlIdentifier(c.Name)
		switch {
		case c.Bool:
			value += " = 1"
		case c.DataType == "bit":
			value += " + 0"
		}
		pairs[i] = "'" + strings.ReplaceAll(strings.ReplaceAll(c.Name, `\`, `\\`), "'", `\'`) + "', " + value
	}
	return "JSON_OBJECT(" + strings.Join(pairs, ", ") + ")"
}

// mysqlPages reads table's rows that match where, a page at a time in the
// order of by, a key that is unique among those rows, and hands each to each
// as its full read encodes it. Each page starts past the last row handed on,
// so a page refused part way, or as too large, is read again from there at
// half the size, and no row is handed on twice. One row too large to send
// alone is an error.
func mysqlPages(ctx context.Context, q queryer, table string, columns, by []mysqlColumn,
	where string, args []any, each func(row []byte) error) error {
	if len(by) == 0 {
		return errors.New("mysql: a paged read needs a key")
	}
	order := make([]string, len(by))
	for i, c := range by {
		order[i] = mysqlIdentifier(c.Name)
	}
	keys, marks := strings.Join(order, ", "), "?"+strings.Repeat(", ?", len(by)-1)
	past := keys + " > " + marks
	if len(by) > 1 {
		past = "(" + keys + ") > (" + marks + ")"
	}
	head := "SELECT " + mysqlRowObject(columns) + ", " + keys + " FROM " + mysqlIdentifier(table)
	var after []any
	for size := mysqlPageRows; ; {
		var conditions []string
		pageArgs := slices.Clone(args)
		if where != "" {
			conditions = append(conditions, "("+where+")")
		}
		if after != nil {
			conditions = append(conditions, past)
			pageArgs = append(pageArgs, after...)
		}
		query := head
		if len(conditions) > 0 {
			query += " WHERE " + strings.Join(conditions, " AND ")
		}
		query += " ORDER BY " + keys + " LIMIT " + strconv.Itoa(size)
		read := 0
		err := sqlRows(ctx, q, query, pageArgs, func(r *sql.Rows) error {
			var row []byte
			raw := make([][]byte, len(by))
			dest := []any{&row}
			for i := range raw {
				dest = append(dest, &raw[i])
			}
			if err := r.Scan(dest...); err != nil {
				return err
			}
			next := make([]any, len(by))
			for i, c := range by {
				arg, err := c.pageArg(raw[i])
				if err != nil {
					return fmt.Errorf("read key %s of %s: %w", c.Name, table, err)
				}
				next[i] = arg
			}
			if err := each(row); err != nil {
				return err
			}
			after, read = next, read+1
			return nil
		})
		switch {
		case mysqlTooLarge(err) && size > 1:
			size = max(size/2, 1)
		case err != nil:
			return err
		case read < size:
			return nil
		default:
			// Back toward the full size: one large row halves only its own pages.
			size = min(size*2, mysqlPageRows)
		}
	}
}
