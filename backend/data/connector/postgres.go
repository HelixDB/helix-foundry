package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type postgresKind struct {
	guard Guard
}

func (k *postgresKind) Name() string        { return "postgres" }
func (k *postgresKind) DisplayName() string { return "PostgreSQL" }

func (k *postgresKind) Prepare(src Source) (json.RawMessage, error) {
	s, err := prepareDatabase(src, 5432, "public")
	if err != nil {
		return nil, err
	}
	return json.Marshal(s)
}

// postgresSettings are the stored settings plus what Discover and Start work
// out for one sync. Discover recomputes Keyless and Unpublished every time,
// and Snapshot only ever travels from Start to the full read.
type postgresSettings struct {
	DatabaseSettings
	// Keyless are the tables without a primary key; they are always read in full.
	Keyless []string `json:"keyless,omitempty"`
	// Unpublished are, with CDC on, the keyed tables the publication leaves
	// out; they keep the cursor-column method.
	Unpublished []string `json:"unpublished,omitempty"`
	// Snapshot is the replication slot's exported snapshot, which the full read imports.
	Snapshot string `json:"snapshot,omitempty"`
}

func decodePostgresSettings(raw json.RawMessage) (postgresSettings, error) {
	var s postgresSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, invalid("database settings are malformed")
	}
	return s, nil
}

// config dials through the guard: pgx resolves the host with the guard's
// lookup, then dials the vetted address.
func (k *postgresKind) config(s DatabaseSettings, password string) (*pgx.ConnConfig, error) {
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return nil, err
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password = s.Host, uint16(s.Port), s.Database, s.User, password
	cfg.TLSConfig = s.tlsConfig()
	cfg.Fallbacks = nil
	cfg.ConnectTimeout = 10 * time.Second
	cfg.RuntimeParams = map[string]string{"application_name": "helix-foundry"}
	cfg.LookupFunc = func(ctx context.Context, host string) ([]string, error) {
		addrs, err := k.guard.Resolve(ctx, host)
		if err != nil {
			return nil, err
		}
		out := make([]string, len(addrs))
		for i, a := range addrs {
			out[i] = a.String()
		}
		return out, nil
	}
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return k.guard.DialContext(ctx, network, addr)
	}
	return cfg, nil
}

func (k *postgresKind) connect(ctx context.Context, s DatabaseSettings, password string) (*pgx.Conn, error) {
	cfg, err := k.config(s, password)
	if err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(ctx, cfg)
}

func (k *postgresKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	var s DatabaseSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return Discovery{}, invalid("database settings are malformed")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := k.connect(ctx, s, src.Secret)
	if err != nil {
		return Discovery{}, connectFailure(err)
	}
	defer conn.Close(context.Background())

	// reltuples is what the planner last counted, a hint, never a count: -1
	// for a table never vacuumed or analyzed, and before PostgreSQL 14 0 with
	// no pages, so 0 over no pages is unknown too. A partitioned table counts
	// nothing itself (autovacuum never analyzes one): its estimate is its leaf
	// partitions' known ones summed, at any depth, unknown when none is known.
	// A partition is listed only when the settings name it (a chosen table
	// or a cursor column's): its parent reads its rows already, so every
	// table read would copy each row twice. A test of every table names the
	// ones left out, since a connection that read one before no longer does.
	//
	// pg_class lists the schema's tables whatever the user may read
	// (information_schema would leave out those it holds no grant on, as if
	// they were dropped), so one that can't be read whole is unavailable: a
	// sync keeps the rows it stored of it. Row-level security in force for
	// the user is the same unless its policies plainly show every row
	// (pgPoliciesOpen). They leave rows out without a word, and a sync would
	// take those for deleted. Only the table's own counts: a partitioned
	// table's partitions are read through it, under its policies.
	tables := newTableSet()
	var partitions []string
	var unavailable []Unavailable
	var hidden, denied int
	var user, schema string // as SQL spells them
	if err := conn.QueryRow(ctx, "SELECT quote_ident(current_user), quote_ident($1)", s.Schema).Scan(&user, &schema); err != nil {
		return Discovery{}, connectFailure(err)
	}
	if err := pgRows(ctx, conn, `SELECT c.relname, c.relispartition, (CASE
  WHEN c.relkind = 'p' THEN (
    WITH RECURSIVE tree(relid) AS (
      SELECT i.inhrelid FROM pg_inherits i WHERE i.inhparent = c.oid
      UNION ALL SELECT i.inhrelid FROM tree JOIN pg_inherits i ON i.inhparent = tree.relid)
    SELECT SUM(p.reltuples) FROM tree JOIN pg_class p ON p.oid = tree.relid
    WHERE p.relkind <> 'p' AND p.reltuples >= 0 AND NOT (p.reltuples = 0 AND p.relpages = 0))
  WHEN c.reltuples < 0 OR c.reltuples = 0 AND c.relpages = 0 THEN NULL
  ELSE c.reltuples END)::bigint,
  has_schema_privilege(n.oid, 'USAGE') AND (has_table_privilege(c.oid, 'SELECT') OR has_any_column_privilege(c.oid, 'SELECT')
    AND NOT EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
      AND NOT has_column_privilege(c.oid, a.attnum, 'SELECT'))),
  row_security_active(c.oid) AND NOT (`+pgPoliciesOpen+`)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = $1 AND c.relkind IN ('r', 'p')
ORDER BY c.relname`, []any{s.Schema}, func(r pgx.Rows) error {
		var name string
		var partition, readable, filtered bool
		var estimate *int64
		if err := r.Scan(&name, &partition, &estimate, &readable, &filtered); err != nil {
			return err
		}
		switch {
		case partition && !slices.Contains(s.Tables, name) && s.CursorColumns[name] == "":
			partitions = append(partitions, name)
		case !readable:
			denied++
			unavailable = append(unavailable, Unavailable{Name: name, Reason: "the user may not SELECT from it, or not from all its columns"})
		case filtered:
			hidden++
			unavailable = append(unavailable, Unavailable{Name: name, Reason: fmt.Sprintf("row-level security may hide some of its rows from %[1]s, "+
				"and Helix can't tell which; run ALTER ROLE %[1]s WITH BYPASSRLS, give it a SELECT policy USING (true), "+
				"or choose the tables to sync without it", user)})
		default:
			tables.table(name).EstimatedRows = estimate
		}
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	// Never an empty source: a revoked grant, a renamed schema or row-level
	// security on every table would otherwise read as every table gone. A
	// schema of partitions alone, of another schema's tables, has its warning.
	if len(tables.byName) == 0 && (len(partitions) == 0 || len(unavailable) > 0) {
		switch {
		case hidden > 0:
			return Discovery{}, refused(nil, "row-level security may hide rows of every table %[1]s may SELECT from in schema %[2]s, and Helix can't tell which; "+
				"run ALTER ROLE %[1]s WITH BYPASSRLS, or give it a SELECT policy USING (true) on each, then test again", user, schema)
		case denied > 0:
			return Discovery{}, refused(nil, "%[1]s may not SELECT from any table in schema %[2]s; "+
				"GRANT USAGE ON SCHEMA %[2]s TO %[1]s and GRANT SELECT ON ALL TABLES IN SCHEMA %[2]s TO %[1]s, then test again", user, schema)
		}
		return Discovery{}, refused(nil, "schema %s has no tables; check the schema's name, then test again", schema)
	}
	// A test refuses a table its settings name and it can't read. A sync
	// fails that table alone and reads the others.
	chosen, cursorColumns := slices.Clone(s.Tables), maps.Clone(s.CursorColumns)
	for _, u := range unavailable {
		if !src.ForSync && (slices.Contains(chosen, u.Name) || cursorColumns[u.Name] != "") {
			return Discovery{}, invalid("table %s can't be synced: %s", u.Name, u.Reason)
		}
		chosen = slices.DeleteFunc(chosen, func(name string) bool { return name == u.Name })
		delete(cursorColumns, u.Name)
	}
	s.CursorColumns = cursorColumns
	if err := pgRows(ctx, conn, `SELECT table_name, column_name, data_type, is_nullable FROM information_schema.columns
WHERE table_schema=$1 ORDER BY table_name, ordinal_position`, []any{s.Schema}, func(r pgx.Rows) error {
		var table, column, typ, nullable string
		if err := r.Scan(&table, &column, &typ, &nullable); err != nil {
			return err
		}
		if t, ok := tables.byName[table]; ok {
			t.Columns = append(t.Columns, Column{Name: column, Type: typ, Nullable: nullable == "YES"})
		}
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	// Keys come from pg_catalog: information_schema shows constraints only to a
	// table's owner or a user with more than SELECT, and customers connect readers.
	if err := pgRows(ctx, conn, `SELECT c.relname, a.attname
FROM pg_constraint con
JOIN pg_class c ON c.oid=con.conrelid
JOIN pg_namespace n ON n.oid=c.relnamespace
CROSS JOIN LATERAL unnest(con.conkey) WITH ORDINALITY AS k(attnum, ord)
JOIN pg_attribute a ON a.attrelid=con.conrelid AND a.attnum=k.attnum
WHERE con.contype='p' AND n.nspname=$1
ORDER BY c.relname, k.ord`, []any{s.Schema}, func(r pgx.Rows) error {
		var table, column string
		if err := r.Scan(&table, &column); err != nil {
			return err
		}
		if t, ok := tables.byName[table]; ok {
			t.PrimaryKey = append(t.PrimaryKey, column)
		}
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	// A foreign key's pairs in key order under its name. A key cloned onto a
	// partition, or into each partition of a partitioned table it references,
	// has a parent (conparentid) and is the parent's; a NOT VALID one holds
	// nothing of the rows already there. A key into another schema names it.
	if err := pgRows(ctx, conn, `SELECT c.relname, con.conname, a.attname, rn.nspname, rc.relname, ra.attname
FROM pg_constraint con
JOIN pg_class c ON c.oid=con.conrelid
JOIN pg_namespace n ON n.oid=c.relnamespace
JOIN pg_class rc ON rc.oid=con.confrelid
JOIN pg_namespace rn ON rn.oid=rc.relnamespace
CROSS JOIN LATERAL unnest(con.conkey, con.confkey) WITH ORDINALITY AS k(attnum, refattnum, ord)
JOIN pg_attribute a ON a.attrelid=con.conrelid AND a.attnum=k.attnum
JOIN pg_attribute ra ON ra.attrelid=con.confrelid AND ra.attnum=k.refattnum
WHERE con.contype='f' AND con.conparentid=0 AND con.convalidated AND NOT c.relispartition AND n.nspname=$1
ORDER BY c.relname, con.conname, k.ord`, []any{s.Schema}, func(r pgx.Rows) error {
		var table, constraint, column, refSchema, refTable, refColumn string
		if err := r.Scan(&table, &constraint, &column, &refSchema, &refTable, &refColumn); err != nil {
			return err
		}
		if t, ok := tables.byName[table]; ok {
			fk := ForeignKey{Constraint: constraint, Column: column, ReferencedTable: refTable, ReferencedColumn: refColumn}
			if refSchema != s.Schema {
				fk.ReferencedSchema = refSchema
			}
			t.ForeignKeys = append(t.ForeignKeys, fk)
		}
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	// Unique keys: a UNIQUE constraint's index or a unique index of its own,
	// valid, over whole columns (no expression) and every row (no predicate),
	// without its INCLUDE columns, which are no part of the key.
	if err := pgRows(ctx, conn, `SELECT c.relname, ic.relname, a.attname
FROM pg_index i
JOIN pg_class c ON c.oid=i.indrelid
JOIN pg_namespace n ON n.oid=c.relnamespace
JOIN pg_class ic ON ic.oid=i.indexrelid
CROSS JOIN LATERAL unnest(i.indkey::int2[]) WITH ORDINALITY AS k(attnum, ord)
JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=k.attnum
WHERE i.indisunique AND NOT i.indisprimary AND i.indisvalid AND i.indpred IS NULL AND i.indexprs IS NULL
  AND k.ord <= i.indnkeyatts AND n.nspname=$1
ORDER BY c.relname, ic.relname, k.ord`, []any{s.Schema}, func(r pgx.Rows) error {
		var table, key, column string
		if err := r.Scan(&table, &key, &column); err != nil {
			return err
		}
		tables.unique(table, key, column)
		return nil
	}); err != nil {
		return Discovery{}, connectFailure(err)
	}
	d, err := tables.discovery(chosen)
	d.Unavailable = unavailable
	if err == nil && (s.CDC != nil || len(s.CursorColumns) > 0) {
		d, err = k.discoverFollowing(ctx, conn, src, s, d)
	}
	if err == nil && !src.ForSync && len(s.Tables) == 0 && len(partitions) > 0 {
		slices.Sort(partitions)
		named := partitions
		if len(named) > 5 {
			named = append(slices.Clone(named[:5]), fmt.Sprintf("and %d more", len(partitions)-5))
		}
		d.Warnings = append(d.Warnings, "partitions aren't read as tables of their own, since their partitioned tables read their rows: "+
			strings.Join(named, ", ")+". One a connection read before is read no longer; choose it by name to keep it")
	}
	return d, err
}

// discoverFollowing checks what a change read needs and records, in the
// settings this sync runs with, the tables that can't be followed.
func (k *postgresKind) discoverFollowing(ctx context.Context, conn *pgx.Conn, src Source, s DatabaseSettings, d Discovery) (Discovery, error) {
	if err := checkCursorColumns(d, s.CursorColumns); err != nil {
		return Discovery{}, err
	}
	if len(s.CursorColumns) > 0 && !src.ForSync {
		indexed := map[string]bool{}
		if err := pgRows(ctx, conn, `SELECT c.relname, a.attname FROM pg_index i
JOIN pg_class c ON c.oid = i.indrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
WHERE n.nspname = $1`, []any{s.Schema}, func(r pgx.Rows) error {
			var table, column string
			err := r.Scan(&table, &column)
			indexed[table+"."+column] = true
			return err
		}); err != nil {
			return Discovery{}, connectFailure(err)
		}
		d.Warnings = unindexedCursorColumns(s.CursorColumns, indexed, func(table, column string) string {
			return fmt.Sprintf("CREATE INDEX ON %s (%s)", pgx.Identifier{s.Schema, table}.Sanitize(), pgx.Identifier{column}.Sanitize())
		})
	}
	ps := postgresSettings{DatabaseSettings: s}
	var keyed []string
	for _, t := range d.Tables {
		switch {
		case len(t.PrimaryKey) == 0:
			ps.Keyless = append(ps.Keyless, t.Name)
		case len(s.Tables) == 0 || slices.Contains(s.Tables, t.Name):
			keyed = append(keyed, t.Name)
		}
	}
	// A sync on a plan without the log reads no log, so a dropped publication
	// or a revoked grant there must not stop it.
	if s.CDC != nil && (!src.ForSync || src.Allows(CaptureLog)) {
		var warnings []string
		var err error
		if ps.Unpublished, warnings, err = k.checkLog(ctx, conn, src, s, keyed); err != nil {
			return Discovery{}, err
		}
		if !src.ForSync {
			d.Warnings = append(d.Warnings, warnings...)
		}
	}
	settings, err := json.Marshal(ps)
	if err != nil {
		return Discovery{}, fmt.Errorf("encode postgres settings: %w", err)
	}
	d.Settings = settings
	return d, nil
}

func pgRows(ctx context.Context, conn *pgx.Conn, query string, args []any, each func(pgx.Rows) error) error {
	rows, err := conn.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := each(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (k *postgresKind) Hint(string) string { return "password set" }

func (k *postgresKind) Target(settings json.RawMessage) (string, error) {
	return databaseTarget(settings)
}

// Sync copies one table from a consistent snapshot: the full read's, when
// src holds one (SourceSnapshot) or carries the replication slot's, else
// its own. PostgreSQL encodes each row as JSON itself, so no column type
// needs mapping here.
func (k *postgresKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	return table, k.copyRows(ctx, src, table.Name, w)
}

var _ SnapshotKind = (*postgresKind)(nil)

// SourceSnapshot opens a connection, dialed through the guard with the
// read's settings, and holds a read-only repeatable-read transaction on it
// until Close: every table of the full read is read on that transaction
// (copyRows), so all at its one snapshot, over the one connection. A role
// limited to one connection, a pooler with one server connection, or a
// load-balanced reader endpoint reads exactly as it would a table at a time,
// and a server that exports no snapshots needs none. The transaction sits
// idle while each table is published, so its first statement turns off
// idle_in_transaction_session_timeout, a server's setting that would end
// it, for the transaction alone (SET LOCAL), never for a pooler's server
// connection after it. A source the replication slot bound (Start) keeps
// the slot's snapshot, which the slot's position matches, and holds nothing.
// A role's statement_timeout, which would cancel a large table's one read,
// is lifted the same way (pgWholeReads).
//
// What it costs the source: the row versions the snapshot sees, which
// vacuum keeps until the full read ends.
func (k *postgresKind) SourceSnapshot(ctx context.Context, src Source) (SourceSnapshot, error) {
	s, err := decodePostgresSettings(src.Settings)
	if err != nil {
		return SourceSnapshot{}, err
	}
	if s.Snapshot != "" {
		return SourceSnapshot{Source: src, Close: func() {}}, nil
	}
	conn, err := k.connect(ctx, s.DatabaseSettings, src.Secret)
	if err != nil {
		return SourceSnapshot{}, connectFailure(err)
	}
	// Closing the connection ends the transaction, and the snapshot with it.
	end := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = conn.Close(ctx) // best-effort: the server ends the transaction with the connection
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		end()
		return SourceSnapshot{}, connectFailure(err)
	}
	if err := pgWholeReads(ctx, tx); err != nil {
		end()
		return SourceSnapshot{}, err
	}
	read := src
	read.held = tx
	return SourceSnapshot{Source: read, Close: end}, nil
}

// pgWholeReads has tx read each table whole or fail, for tx alone (SET
// LOCAL, so never for a pooler's server connection after it). It lifts the
// server's timeouts that would end a long read: statement_timeout, which a
// role or database often sets and which would cancel one large table's read
// on every sync, and idle_in_transaction_session_timeout, which would end a
// transaction held while each table is published. And it turns row_security
// off, under which PostgreSQL refuses a read whose rows a policy would
// filter: Discover leaves such a table out, and one whose row-level security
// was turned on since fails the read, rather than lose the rows a policy
// hides. pgWholeRead turns it on again for a table whose policies hide none.
func pgWholeReads(ctx context.Context, tx pgx.Tx) error {
	for _, setting := range []string{"statement_timeout = 0", "idle_in_transaction_session_timeout = 0", "row_security = off"} {
		if _, err := tx.Exec(ctx, "SET LOCAL "+setting); err != nil {
			return fmt.Errorf("set %s for the read: %w", setting, err)
		}
	}
	return nil
}

// pgPoliciesOpen is the SQL of row-level security on the table c (pg_class)
// that shows the user every row: a policy for SELECT whose USING is true
// applies to it, and no restrictive one says otherwise. Anything else a
// policy says can't be judged here, so it counts as hiding rows.
const pgPoliciesOpen = `COALESCE((SELECT bool_or(p.polpermissive AND pg_get_expr(p.polqual, p.polrelid) = 'true')
    AND bool_and(p.polpermissive OR p.polqual IS NULL OR pg_get_expr(p.polqual, p.polrelid) = 'true')
  FROM pg_policy p WHERE p.polrelid = c.oid AND p.polcmd IN ('r', '*')
    AND EXISTS (SELECT 1 FROM unnest(p.polroles) role WHERE CASE WHEN role = 0 THEN true ELSE pg_has_role(role, 'USAGE') END)), false)`

// pgWholeRead readies a transaction of pgWholeReads for a read of one table:
// row_security, off for it, would refuse policies that show every row too.
func pgWholeRead(ctx context.Context, q pgExecer, schema, table string) error {
	if _, err := q.Exec(ctx, `SELECT set_config('row_security', CASE WHEN row_security_active(c.oid) AND `+pgPoliciesOpen+` THEN 'on' ELSE 'off' END, true)
FROM pg_class c WHERE c.oid = $1::regclass`, pgx.Identifier{schema, table}.Sanitize()); err != nil {
		return fmt.Errorf("read the policies of %s.%s: %w", schema, table, err)
	}
	return nil
}

// pgExecer is a *pgx.Conn or a pgx.Tx.
type pgExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// pgRowJSON is how every read encodes a row of the table aliased t, so a row
// a change read writes has the bytes a full read gives it.
const pgRowJSON = "row_to_json(t.*)::text"

// pgSnapshotRE is the shape of an exported snapshot's name, which SET
// TRANSACTION SNAPSHOT takes only as a literal.
var pgSnapshotRE = regexp.MustCompile(`^[0-9A-Fa-f-]+$`)

func (k *postgresKind) copyRows(ctx context.Context, src Source, table string, w RowWriter) error {
	s, err := decodePostgresSettings(src.Settings)
	if err != nil {
		return err
	}
	if s.Snapshot != "" && !pgSnapshotRE.MatchString(s.Snapshot) {
		return fmt.Errorf("snapshot name %q is malformed", s.Snapshot)
	}
	if src.held != nil {
		return pgCopyRows(ctx, src.held, s.Schema, table, w)
	}
	conn, err := k.connect(ctx, s.DatabaseSettings, src.Secret)
	if err != nil {
		return connectFailure(err)
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return connectFailure(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }() // a no-op after Commit
	if s.Snapshot != "" {
		if _, err := tx.Exec(ctx, "SET TRANSACTION SNAPSHOT '"+s.Snapshot+"'"); err != nil {
			return fmt.Errorf("import snapshot %s: %w", s.Snapshot, err)
		}
	}
	if err := pgWholeReads(ctx, tx); err != nil {
		return err
	}
	if err := pgCopyRows(ctx, tx, s.Schema, table, w); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// pgCopyRows writes every row of schema.table, read on tx, to w.
func pgCopyRows(ctx context.Context, tx pgx.Tx, schema, table string, w RowWriter) error {
	if err := pgWholeRead(ctx, tx, schema, table); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, "SELECT "+pgRowJSON+" FROM "+pgx.Identifier{schema, table}.Sanitize()+" t")
	if err != nil {
		return fmt.Errorf("read %s.%s: %w", schema, table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var row []byte
		if err := rows.Scan(&row); err != nil {
			return fmt.Errorf("read %s.%s: %w", schema, table, err)
		}
		if err := w.WriteJSON(row); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read %s.%s: %w", schema, table, err)
	}
	return nil
}
