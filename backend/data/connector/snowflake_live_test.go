package connector

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/snapshot"
)

// TestSnowflakeLive runs the snowflake kind against a real account, as the
// syncer does: Prepare, Discover, Start, a full read of every table into a
// snapshot, changes made through the SQL API, a change read that sees them,
// and a full read again whose comparison sees the deletion (a cursor read
// can't: the syncer's reconcile finds deleted rows). It runs only when
// FOUNDRY_LIVE_SNOWFLAKE holds the account's credentials as JSON:
//
//	{"account": "orgname-accountname", "user": "FOUNDRY_SVC", "private_key_pem": "-----BEGIN PRIVATE KEY-----…",
//	 "role": "FOUNDRY_READER", "warehouse": "FOUNDRY_WH", "database": "FOUNDRY_TEST", "schema": "PUBLIC",
//	 "writer_role": "FOUNDRY_LIVE_WRITER"}
//
// The account is set up as the connection guide says (the reader role, its
// warehouse, USAGE and SELECT on the schema's tables and future tables, and
// the key-pair user), and once more as ACCOUNTADMIN for the changes, which
// the test makes in tables of its own and drops after:
//
//	CREATE ROLE FOUNDRY_LIVE_WRITER;
//	GRANT USAGE ON WAREHOUSE FOUNDRY_WH TO ROLE FOUNDRY_LIVE_WRITER;
//	GRANT USAGE ON DATABASE FOUNDRY_TEST TO ROLE FOUNDRY_LIVE_WRITER;
//	GRANT USAGE, CREATE TABLE ON SCHEMA FOUNDRY_TEST.PUBLIC TO ROLE FOUNDRY_LIVE_WRITER;
//	GRANT ROLE FOUNDRY_LIVE_WRITER TO USER FOUNDRY_SVC;
//	-- the reader's session holds the reader's grants only
//	ALTER USER FOUNDRY_SVC SET DEFAULT_SECONDARY_ROLES = ();
func TestSnowflakeLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_SNOWFLAKE")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_SNOWFLAKE is not set")
	}
	var creds struct {
		Account    string `json:"account"`
		User       string `json:"user"`
		Key        string `json:"private_key_pem"`
		Role       string `json:"role"`
		Warehouse  string `json:"warehouse"`
		Database   string `json:"database"`
		Schema     string `json:"schema"`
		WriterRole string `json:"writer_role"`
	}
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		t.Fatalf("FOUNDRY_LIVE_SNOWFLAKE: %v", err)
	}
	if creds.Schema == "" {
		creds.Schema = "PUBLIC"
	}
	if creds.WriterRole == "" {
		creds.WriterRole = "FOUNDRY_LIVE_WRITER"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "snowflake")
	reader := kind.(ChangeReader)

	// The writer runs the test's own statements as the same user, in the
	// writer role, through the same SQL API.
	key, err := snowflakeKey(creds.Key)
	if err != nil {
		t.Fatal(err)
	}
	writer := &snowflakeClient{kind: kind.(*snowflakeKind), key: key, settings: SnowflakeSettings{
		Account: strings.ToLower(creds.Account), User: creds.User, Role: creds.WriterRole, Warehouse: creds.Warehouse, Database: creds.Database}}
	exec := func(statement string) {
		t.Helper()
		if err := writer.query(ctx, statement, nil, func([]snowflakeColumn, []*string) error { return nil }); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	prefix := "FOUNDRY_LIVE_" + strings.ToUpper(hex.EncodeToString(suffix))
	// NTZ follows a TIMESTAMP_NTZ cursor, LTZ a TIMESTAMP_LTZ one (and holds
	// every other type the kind maps, and a foreign key to NTZ), SEQ an
	// integer one; BIG is read in full in several partitions.
	ntz, ltz, seq, big := prefix+"_NTZ", prefix+"_LTZ", prefix+"_SEQ", prefix+"_BIG"
	qualified := func(table string) string {
		return snowflakeTableName(creds.Database, creds.Schema+"."+table)
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		for _, table := range []string{ltz, ntz, seq, big} {
			if err := writer.query(stop, "DROP TABLE IF EXISTS "+qualified(table), nil, func([]snowflakeColumn, []*string) error { return nil }); err != nil {
				t.Errorf("drop %s: %v", table, err)
			}
		}
	})
	exec("CREATE TABLE " + qualified(ntz) + " (ID NUMBER PRIMARY KEY, NAME STRING, AMOUNT NUMBER(12,2), UPDATED_AT TIMESTAMP_NTZ)")
	exec("CREATE TABLE " + qualified(ltz) + ` (ID NUMBER PRIMARY KEY, PARENT_ID NUMBER REFERENCES ` + qualified(ntz) + ` (ID),
  NOTE STRING, CHANGED_AT TIMESTAMP_LTZ, PAYLOAD VARIANT, TAGS ARRAY, FLAG BOOLEAN, BORN DATE, PHOTO BINARY, OPENS TIME,
  SEEN_TZ TIMESTAMP_TZ, RATIO FLOAT, ODD FLOAT, HUGE NUMBER(38,0))`)
	exec("CREATE TABLE " + qualified(seq) + " (ID NUMBER PRIMARY KEY, SEQ NUMBER, NAME STRING)")
	exec("CREATE TABLE " + qualified(big) + " (ID NUMBER, BODY STRING)")
	// The application that writes NTZ keeps the account's local clock.
	exec("INSERT INTO " + qualified(ntz) + " (ID, NAME, AMOUNT, UPDATED_AT) SELECT column1, column2, column3, CURRENT_TIMESTAMP()::TIMESTAMP_NTZ FROM VALUES (1, 'Ada', 12.50), (2, 'Grace', 7.00), (3, 'Alan', 0.99)")
	exec("INSERT INTO " + qualified(ltz) + ` SELECT column1, 1, column2, CURRENT_TIMESTAMP(), PARSE_JSON('{"a":[1,2],"b":"x"}'), ARRAY_CONSTRUCT('x', 2),
  TRUE, '2020-01-01'::DATE, TO_BINARY('0102FF', 'HEX'), '01:02:03.5'::TIME, '2020-01-01 00:00:00 +05:30'::TIMESTAMP_TZ, 0.25, 'NaN'::FLOAT,
  12345678901234567890123456789012345678 FROM VALUES (1, 'one'), (2, 'two'), (3, 'three')`)
	exec("INSERT INTO " + qualified(seq) + " SELECT column1, column1, column2 FROM VALUES (1, 'a'), (2, 'b'), (3, 'c')")
	const bigRows = 150000
	exec("INSERT INTO " + qualified(big) + " SELECT SEQ4(), RANDSTR(100, RANDOM()) FROM TABLE(GENERATOR(ROWCOUNT => 150000))")

	// The account pasted as its URL, and names typed in lower case (the
	// role and warehouse too, which the SQL API takes exactly as sent), are
	// folded as Snowflake folds them.
	followed := map[string]string{
		"PUBLIC." + ntz: "UPDATED_AT", "PUBLIC." + ltz: "CHANGED_AT", "PUBLIC." + seq: "SEQ",
		"PUBLIC.ORDERS": "ID", "PUBLIC.CUSTOMERS": "UPDATED_AT",
	}
	cursorColumns := map[string]string{}
	for table, column := range followed {
		cursorColumns[strings.ToLower(table)] = strings.ToLower(column)
	}
	settings, err := json.Marshal(map[string]any{
		"account": "https://" + creds.Account + ".snowflakecomputing.com/", "user": strings.ToLower(creds.User), "role": strings.ToLower(creds.Role),
		"warehouse": strings.ToLower(creds.Warehouse), "database": strings.ToLower(creds.Database), "schemas": []string{strings.ToLower(creds.Schema)},
		"cursor_columns": cursorColumns,
	})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := kind.Prepare(Source{Settings: settings, Secret: creds.Key})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	src := Source{Settings: prepared, Secret: creds.Key, Captures: everyCapture}
	if host, err := kind.(Targeted).Target(prepared); err != nil || host != strings.ToLower(creds.Account)+".snowflakecomputing.com" {
		t.Fatalf("Target = %q, %v", host, err)
	}
	if hint := kind.(interface{ Hint(string) string }).Hint(creds.Key); !strings.HasPrefix(hint, "SHA256:") {
		t.Fatalf("Hint = %q", hint)
	}

	// A connection test: every table with its schema, keys and estimate,
	// and the warning for the tables read in full.
	d, err := kind.Discover(ctx, src)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	byName := map[string]Table{}
	for _, table := range d.Tables {
		byName[table.Name] = table
	}
	for name, rows := range map[string]int64{"PUBLIC.CUSTOMERS": 50, "PUBLIC.ORDERS": 200, "PUBLIC.EVENTS": 100, "PUBLIC." + ntz: 3, "PUBLIC." + big: bigRows} {
		table, ok := byName[name]
		switch {
		case !ok:
			t.Fatalf("Discover lists no %s: %+v", name, d.Tables)
		case table.EstimatedRows == nil || *table.EstimatedRows != rows:
			t.Errorf("%s estimates %v rows, want %d", name, table.EstimatedRows, rows)
		}
	}
	if pk := byName["PUBLIC.ORDERS"].PrimaryKey; !slices.Equal(pk, []string{"ID"}) {
		t.Errorf("ORDERS key %v", pk)
	}
	if pk := byName["PUBLIC.EVENTS"].PrimaryKey; len(pk) != 0 {
		t.Errorf("EVENTS key %v, want none", pk)
	}
	if fks := byName["PUBLIC."+ltz].ForeignKeys; len(fks) != 1 || fks[0].Constraint == "" ||
		fks[0] != (ForeignKey{Constraint: fks[0].Constraint, Column: "PARENT_ID", ReferencedTable: "PUBLIC." + ntz, ReferencedColumn: "ID"}) {
		t.Errorf("%s foreign keys %+v", ltz, fks)
	}
	columnTypes := func(table string) map[string]string {
		out := map[string]string{}
		for _, c := range byName[table].Columns {
			out[c.Name] = c.Type
		}
		return out
	}
	if got := columnTypes("PUBLIC.ORDERS"); got["ID"] != "NUMBER(38,0)" || got["AMOUNT"] != "NUMBER(12,2)" || got["ORDERED_AT"] != "TIMESTAMP_TZ" || got["UPDATED_AT"] != "TIMESTAMP_NTZ" {
		t.Errorf("ORDERS columns %v", got)
	}
	if got := columnTypes("PUBLIC." + ltz); got["CHANGED_AT"] != "TIMESTAMP_LTZ" || got["PAYLOAD"] != "VARIANT" || got["PHOTO"] != "BINARY" {
		t.Errorf("%s columns %v", ltz, got)
	}
	if len(d.Warnings) == 0 || !strings.Contains(d.Warnings[0], "reads them in full") {
		t.Errorf("Discover warnings %q", d.Warnings)
	}
	t.Logf("discovered %d tables, warnings %q, unavailable %+v", len(d.Tables), d.Warnings, d.Unavailable)

	// A sync: discovery as the syncer asks for it, the cursor taken before
	// the full read, and every table read into a snapshot.
	synced := src
	synced.ForSync = true
	if d, err = kind.Discover(ctx, synced); err != nil {
		t.Fatalf("Discover for a sync: %v", err)
	}
	var follow []Table
	for _, table := range d.Tables {
		if reader.Capture(src, table.Name) == CaptureCursor {
			follow = append(follow, table)
		}
	}
	if len(follow) != len(followed) {
		t.Fatalf("follows %d tables, want %d", len(follow), len(followed))
	}
	start, err := reader.Start(ctx, src, follow)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Logf("start cursor %s", start.Cursor)
	store := &eventObjects{objects: map[string][]byte{}, opens: map[string]int{}}
	full := func(table Table) (*snapshot.Writer, *snowflakeRows) {
		t.Helper()
		w, err := snapshot.NewWriter(t.TempDir(), 1_000_000, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		rows := &snowflakeRows{Writer: w}
		began := time.Now()
		if _, err := kind.Sync(ctx, synced, table, rows); err != nil {
			t.Fatalf("Sync %s: %v", table.Name, err)
		}
		if _, err := w.Hash(table.PrimaryKey); err != nil {
			t.Fatalf("hash %s: %v", table.Name, err)
		}
		t.Logf("read %s: %d rows in %s", table.Name, w.Rows(), time.Since(began).Round(time.Millisecond))
		return w, rows
	}
	read := map[string]*snowflakeRows{}
	for _, table := range d.Tables {
		if strings.HasPrefix(table.Name, "PUBLIC.FOUNDRY_LIVE_") && !strings.HasPrefix(table.Name, "PUBLIC."+prefix) {
			continue // another run's tables, still being made or dropped
		}
		w, rows := full(table)
		read[table.Name] = rows
		if err := w.Upload(ctx, store, table.Name); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]int{"PUBLIC.CUSTOMERS": 50, "PUBLIC.ORDERS": 200, "PUBLIC.EVENTS": 100, "PUBLIC." + ntz: 3, "PUBLIC." + ltz: 3, "PUBLIC." + seq: 3, "PUBLIC." + big: bigRows} {
		if got := len(read[name].rows); got != want {
			t.Errorf("%s read %d rows, want %d", name, got, want)
		}
	}

	// Each type as the kind maps it.
	wallclock := regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?$`)
	for _, row := range read["PUBLIC.ORDERS"].rows[:5] {
		amount, isText := row["AMOUNT"].(string)
		ordered, _ := row["ORDERED_AT"].(string)
		updated, _ := row["UPDATED_AT"].(string)
		_, at := time.Parse(time.RFC3339Nano, ordered)
		switch {
		case !isText || !regexp.MustCompile(`^-?\d+\.\d\d$`).MatchString(amount):
			t.Errorf("ORDERS.AMOUNT %#v, want its digits as text", row["AMOUNT"])
		case at != nil:
			t.Errorf("ORDERS.ORDERED_AT %q: %v", ordered, at)
		case !wallclock.MatchString(updated):
			t.Errorf("ORDERS.UPDATED_AT %q, want a time without an offset", updated)
		}
		if _, ok := row["ID"].(json.Number); !ok {
			t.Errorf("ORDERS.ID %#v, want a number", row["ID"])
		}
	}
	for _, row := range read["PUBLIC.EVENTS"].rows[:5] {
		if _, ok := row["PAYLOAD"].(map[string]any); !ok {
			t.Errorf("EVENTS.PAYLOAD %#v, want the JSON object it holds", row["PAYLOAD"])
		}
	}
	typed := read["PUBLIC."+ltz].byID("2")
	for column, want := range map[string]string{
		"PAYLOAD": `{"a":[1,2],"b":"x"}`, "TAGS": `["x",2]`, "FLAG": `true`, "BORN": `"2020-01-01"`, "PHOTO": `"AQL/"`,
		"OPENS": `"01:02:03.5"`, "SEEN_TZ": `"2020-01-01T00:00:00+05:30"`, "RATIO": `0.25`, "ODD": `"NaN"`,
		"HUGE": `12345678901234567890123456789012345678`, "PARENT_ID": `1`, "NOTE": `"two"`,
	} {
		if got := string(mustJSON(t, typed[column])); got != want {
			t.Errorf("%s.%s = %s, want %s", ltz, column, got, want)
		}
	}
	if changed, _ := typed["CHANGED_AT"].(string); !strings.HasSuffix(changed, "Z") {
		t.Errorf("%s.CHANGED_AT = %q, want an instant in UTC", ltz, changed)
	}
	if amount := read["PUBLIC."+ntz].byID("1")["AMOUNT"]; amount != "12.50" {
		t.Errorf("%s.AMOUNT = %#v, want \"12.50\"", ntz, amount)
	}

	// Changes, made through the SQL API: in each followed table of the
	// test's, a row inserted, one updated past the cursor and one deleted.
	exec("INSERT INTO " + qualified(ntz) + " (ID, NAME, AMOUNT, UPDATED_AT) SELECT 4, 'Katherine', 3.10, CURRENT_TIMESTAMP()::TIMESTAMP_NTZ")
	// This application writes UTC, ahead of the account's clock.
	exec("UPDATE " + qualified(ntz) + " SET NAME = 'Grace Hopper', UPDATED_AT = SYSDATE() WHERE ID = 2")
	exec("DELETE FROM " + qualified(ntz) + " WHERE ID = 3")
	exec("INSERT INTO " + qualified(ltz) + " (ID, PARENT_ID, NOTE, CHANGED_AT) SELECT 4, 4, 'four', CURRENT_TIMESTAMP()")
	exec("UPDATE " + qualified(ltz) + " SET NOTE = 'two, edited', CHANGED_AT = CURRENT_TIMESTAMP() WHERE ID = 2")
	exec("DELETE FROM " + qualified(ltz) + " WHERE ID = 3")
	exec("INSERT INTO " + qualified(seq) + " SELECT 4, 101, 'd'")
	exec("UPDATE " + qualified(seq) + " SET NAME = 'b, edited', SEQ = 100 WHERE ID = 2")
	exec("DELETE FROM " + qualified(seq) + " WHERE ID = 3")

	log := &mysqlChangeLog{}
	next, err := reader.Changes(ctx, src, follow, start.Cursor, log)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	t.Logf("next cursor %s", next)
	if len(log.resets) != 0 {
		t.Errorf("resets %v, want none", log.resets)
	}
	for _, c := range log.changes {
		if c.row == nil {
			t.Errorf("a cursor read deleted %v from %s", c.key, c.table)
		}
	}
	for table, edited := range map[string][2]string{
		ntz: {`"Katherine"`, `"Grace Hopper"`}, ltz: {`"four"`, `"two, edited"`}, seq: {`"d"`, `"b, edited"`},
	} {
		upserts := log.upserts(t, "PUBLIC."+table, "ID")
		column := map[string]string{ntz: "NAME", ltz: "NOTE", seq: "NAME"}[table]
		for id, want := range map[string]string{"[4]": edited[0], "[2]": edited[1]} {
			var row map[string]json.RawMessage
			if err := json.Unmarshal([]byte(upserts[id]), &row); err != nil || string(row[column]) != want {
				t.Errorf("%s: the change read of row %s has %s = %s, want %s (all: %v)", table, id, column, row[column], want, upserts)
			}
		}
		if _, ok := upserts["[3]"]; ok {
			t.Errorf("%s: the change read upserted the deleted row 3", table)
		}
	}
	if upserts := log.upserts(t, "PUBLIC."+seq, "ID"); len(upserts) != 2 {
		t.Errorf("%s: the integer cursor read %v, want rows 2 and 4 only", seq, upserts)
	}
	for _, table := range []string{"PUBLIC.ORDERS", "PUBLIC.CUSTOMERS"} {
		if upserts := log.upserts(t, table, "ID"); len(upserts) != 0 {
			t.Errorf("%s changed under no write: %v", table, upserts)
		}
	}
	// From the cursor the read returned, the integer cursor reads nothing more.
	again := &mysqlChangeLog{}
	if _, err := reader.Changes(ctx, src, follow, next, again); err != nil {
		t.Fatalf("Changes again: %v", err)
	}
	if upserts := again.upserts(t, "PUBLIC."+seq, "ID"); len(upserts) != 0 {
		t.Errorf("%s: a second change read read %v", seq, upserts)
	}

	// The deletion: a cursor read can't see it, so the syncer's reconcile
	// reads the table in full and compares it with the stored snapshot.
	for _, table := range []string{ntz, ltz, seq} {
		name := "PUBLIC." + table
		w, _ := full(byName[name])
		prev, err := snapshot.Download(ctx, store, name, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		batch, err := snapshot.NewBatchWriter(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		counts, err := snapshot.Compare(prev, w, false, batch)
		_ = batch.Close()
		if err != nil || counts != (snapshot.Counts{Inserts: 1, Updates: 1, Deletes: 1}) {
			t.Errorf("%s: the reconcile found %+v, %v; want an insert, an update and a delete", table, counts, err)
		}
	}

	// A key the user doesn't hold is the rejected credential.
	_, stranger := snowflakePEM(2048)
	_, err = kind.Discover(ctx, Source{Settings: prepared, Secret: stranger, Captures: everyCapture})
	var authErr *AuthError
	if !errors.As(err, &authErr) {
		t.Errorf("Discover with another key: %v, want an AuthError", err)
	}
	t.Logf("another key: %v", err)

	// A statement past the SQL API's wait (45 seconds) is answered 202 and
	// polled until it ends.
	async := &snowflakeClient{kind: writer.kind, key: key, settings: SnowflakeSettings{
		Account: strings.ToLower(creds.Account), User: creds.User, Role: creds.Role, Warehouse: creds.Warehouse, Database: creds.Database}}
	var waited string
	if err := async.query(ctx, "SELECT SYSTEM$WAIT(50)", nil, func(_ []snowflakeColumn, row []*string) error {
		waited = deref(row[0])
		return nil
	}); err != nil || waited != "waited 50 seconds" {
		t.Errorf("a long statement: %q, %v", waited, err)
	}

	// A schema the role can't read is named as unavailable.
	var missing map[string]any
	_ = json.Unmarshal(prepared, &missing)
	missing["schemas"] = []string{creds.Schema, "NO_SUCH_SCHEMA"}
	withMissing, err := kind.Prepare(Source{Settings: mustJSON(t, missing), Secret: creds.Key})
	if err != nil {
		t.Fatal(err)
	}
	if d, err := kind.Discover(ctx, Source{Settings: withMissing, Secret: creds.Key, Captures: everyCapture}); err != nil ||
		len(d.Unavailable) != 1 || d.Unavailable[0].Name != "NO_SUCH_SCHEMA" {
		t.Errorf("Discover with a missing schema: %+v, %v", d.Unavailable, err)
	}

	// Settings the account refuses are not the key: they say what to fix.
	for name, c := range map[string]struct {
		change map[string]any
		says   string
	}{
		"a role the user lacks": {map[string]any{"role": "ACCOUNTADMIN"}, "GRANT ROLE"},
		"a missing warehouse":   {map[string]any{"warehouse": "NO_SUCH_WH"}, "GRANT USAGE ON WAREHOUSE"},
		"a missing database":    {map[string]any{"database": "NO_SUCH_DB"}, "grant the role USAGE on the database"},
		"an unknown account":    {map[string]any{"account": "foundry-no-such-account"}, "no account with this identifier"},
		"an unknown user":       {map[string]any{"user": "NO_SUCH_USER"}, "rejected the key pair"},
	} {
		var s map[string]any
		_ = json.Unmarshal(prepared, &s)
		for k, v := range c.change {
			s[k] = v
		}
		changed, err := kind.Prepare(Source{Settings: mustJSON(t, s), Secret: creds.Key})
		if err != nil {
			t.Fatal(err)
		}
		_, err = kind.Discover(ctx, Source{Settings: changed, Secret: creds.Key, Captures: everyCapture})
		t.Logf("%s: %v (auth: %v)", name, err, errors.As(err, &authErr))
		var refusedErr *RefusedError
		switch {
		case !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, c.says) || strings.Contains(refusedErr.Message, "will retry"):
			t.Errorf("%s: %v, want a refusal that says %q", name, err, c.says)
		case name == "an unknown user" && !errors.As(err, &authErr):
			t.Errorf("%s: %v, want an AuthError", name, err)
		case name != "an unknown user" && errors.As(err, &authErr):
			t.Errorf("%s: %v, an AuthError for settings the key is right for", name, err)
		}
	}
}

// snowflakeRows passes a full read's rows to the snapshot and keeps them decoded.
type snowflakeRows struct {
	*snapshot.Writer
	rows []map[string]any
}

func (r *snowflakeRows) WriteJSON(row []byte) error {
	dec := json.NewDecoder(strings.NewReader(string(row)))
	dec.UseNumber()
	var fields map[string]any
	if err := dec.Decode(&fields); err != nil {
		return err
	}
	if len(r.rows) < 1000 {
		r.rows = append(r.rows, fields)
	} else {
		r.rows = append(r.rows, nil)
	}
	return r.Writer.WriteJSON(row)
}

func (r *snowflakeRows) byID(id string) map[string]any {
	for _, row := range r.rows {
		if row != nil && row["ID"] == json.Number(id) {
			return row
		}
	}
	return nil
}
