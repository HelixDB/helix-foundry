package connector

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

// TestRedshiftLive runs the redshift kind against a real Redshift
// Serverless workgroup, as the syncer does, through the hosted guard and
// with TLS verified against Amazon's CAs: Prepare (from a pasted JDBC URL),
// Discover, a full read of every table (a keyed one in pages), every type
// the kind maps, Start, writes as the admin, a change read by each kind of
// cursor column, the same through the customer's IAM role, and the
// refusals a customer meets (a wrong password, a database that isn't there,
// a role without the right to credentials, a workspace the role doesn't
// trust, a host the certificate doesn't name). It runs only when
// FOUNDRY_LIVE_REDSHIFT holds the workgroup's details as JSON:
//
//	{"host": "<workgroup>.<account>.<region>.redshift-serverless.amazonaws.com",
//	 "database": "dev", "admin_user": "…", "admin_password": "…",
//	 "connector_role_arn": "arn:aws:iam::…:role/…", "role_arn": "…",
//	 "nocreds_role_arn": "…", "workspace_id": "…"}
//
// connector_role_arn stands for Helix's foundry-connector role, which the
// AWS credentials in the environment (AWS_ACCESS_KEY_ID,
// AWS_SECRET_ACCESS_KEY, AWS_SESSION_TOKEN) may assume; role_arn is a
// customer's role, trusting it with workspace_id's external ID, that may
// call redshift-serverless:GetCredentials on the workgroup; nocreds_role_arn
// trusts it the same way but may not. The workgroup is publicly accessible
// to the test machine. The test makes what it reads as the admin: a schema
// of its own, a reader with a password, and the role's database user, all
// dropped after.
func TestRedshiftLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_REDSHIFT")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_REDSHIFT is not set")
	}
	var live struct {
		Host             string `json:"host"`
		Database         string `json:"database"`
		AdminUser        string `json:"admin_user"`
		AdminPassword    string `json:"admin_password"`
		ConnectorRoleARN string `json:"connector_role_arn"`
		RoleARN          string `json:"role_arn"`
		NoCredsRoleARN   string `json:"nocreds_role_arn"`
		WorkspaceID      string `json:"workspace_id"`
	}
	if err := json.Unmarshal([]byte(raw), &live); err != nil {
		t.Fatalf("FOUNDRY_LIVE_REDSHIFT: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	base := aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider(
		os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"), os.Getenv("AWS_SESSION_TOKEN"))}
	// Inside the workgroup's own VPC, AWS's resolver answers its private
	// address, which the guard refuses: ask a public one, as Helix's
	// network does.
	public := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, "1.1.1.1:53")
	}}
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{Resolver: public}, S3Options{Base: base, RoleARN: live.ConnectorRoleARN},
		EventsOptions{}), "redshift").(*redshiftKind)

	// The admin writes over the kind's own connection: TLS verified
	// against Amazon's CAs, as every connection's.
	adminSettings := RedshiftSettings{Host: live.Host, Port: redshiftPort, Database: live.Database, Schema: "public",
		Password: &RedshiftPassword{User: live.AdminUser}}
	admin, err := k.connect(ctx, Source{Secret: live.AdminPassword}, adminSettings, false)
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	exec := func(statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := admin.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	var version, conforming string
	_ = admin.QueryRow(ctx, "SELECT version()").Scan(&version)
	_ = admin.QueryRow(ctx, "SHOW standard_conforming_strings").Scan(&conforming)
	t.Logf("server: %s; standard_conforming_strings %q", version, conforming)

	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	schema, reader := "live_"+hex.EncodeToString(suffix), "live_reader_"+hex.EncodeToString(suffix)
	readerPassword := "Live-" + hex.EncodeToString(suffix) + "-Pw1"
	roleUser := redshiftRoleUser(live.RoleARN)
	q := func(table string) string { return redshiftTableName(schema, table) }
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		for _, statement := range []string{
			"DROP SCHEMA IF EXISTS " + redshiftIdentifier(schema) + " CASCADE",
			"DROP USER IF EXISTS " + redshiftIdentifier(reader),
			"DROP USER IF EXISTS " + redshiftIdentifier(roleUser),
		} {
			if _, err := admin.Exec(stop, statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	long := strings.Repeat("k", 300)
	exec("CREATE SCHEMA "+redshiftIdentifier(schema),
		`CREATE TABLE `+q("kinds")+` (id INT PRIMARY KEY, b BOOLEAN, si SMALLINT, bi BIGINT, n NUMERIC(38,10), r REAL, d DOUBLE PRECISION,
  c CHAR(3), v VARCHAR(1000), dt DATE, ts TIMESTAMP, tstz TIMESTAMPTZ, tm TIME, sup SUPER, vb VARBYTE(16), g GEOMETRY, nul VARCHAR(10))`,
		`INSERT INTO `+q("kinds")+` VALUES (1, true, -32768, 9223372036854775807, -1234567890123456789012345678.0123456789, 2.5, 1.5e300,
  'ab', 'héllo ☃ 𝄞 ''quoted'' \\ back', '2024-01-02', '2024-01-02 03:04:05.123456', '2024-01-02 03:04:05.5+05:30', '03:04:05',
  JSON_PARSE('{"a":[1,"x"],"b":null}'), FROM_HEX('00ff10'), ST_GeomFromText('POINT(1 2)'), NULL)`,
		// A composite key whose text columns share 300 characters, past
		// the 256 a TEXT parameter would keep, read in pages of three.
		`CREATE TABLE `+q("pages")+` (k1 VARCHAR(400) NOT NULL, k2 INT NOT NULL, note VARCHAR(20), PRIMARY KEY (k1, k2))`,
		`INSERT INTO `+q("pages")+` VALUES ('`+long+`a', 2, 'a2'), ('`+long+`a', 1, 'a1'), ('`+long+`b', 1, 'b1'), ('`+long+`c', 1, 'c1'),
  ('`+long+`c', 10, 'c10'), ('`+long+`c', 3, 'c3'), ('a', 1, 'short')`,
		`CREATE TABLE `+q("parent")+` (id INT PRIMARY KEY, name VARCHAR(20))`,
		`CREATE TABLE `+q("child")+` (id INT PRIMARY KEY, parent_id INT REFERENCES `+q("parent")+` (id))`,
		`CREATE TABLE `+q("by_time")+` (id INT PRIMARY KEY, name VARCHAR(20), updated_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE `+q("by_tz")+` (id INT PRIMARY KEY, name VARCHAR(20), changed_at TIMESTAMPTZ NOT NULL)`,
		`CREATE TABLE `+q("by_int")+` (id BIGINT PRIMARY KEY, name VARCHAR(20))`,
		`CREATE TABLE `+q("by_date")+` (id INT PRIMARY KEY, day DATE NOT NULL)`,
		`CREATE TABLE `+q("keyless")+` (body VARCHAR(20))`,
		`CREATE TABLE `+q("hidden")+` (id INT PRIMARY KEY)`,
		"INSERT INTO "+q("parent")+" VALUES (1, 'one')",
		"INSERT INTO "+q("child")+" VALUES (1, 1)",
		// A day old, so a time cursor's overlap doesn't reach them.
		"INSERT INTO "+q("by_time")+" VALUES (1, 'a', DATEADD(day, -1, SYSDATE)), (2, 'b', DATEADD(day, -1, SYSDATE))",
		"INSERT INTO "+q("by_tz")+" VALUES (1, 'a', DATEADD(day, -1, SYSDATE)), (2, 'b', DATEADD(day, -1, SYSDATE))",
		"INSERT INTO "+q("by_int")+" VALUES (1, 'a'), (2, 'b')",
		"INSERT INTO "+q("by_date")+" VALUES (1, DATEADD(day, -3, SYSDATE)::date)",
		"INSERT INTO "+q("keyless")+" VALUES ('one'), ('two')",
		"INSERT INTO "+q("hidden")+" VALUES (1)",
		// The reader and the role's user, as the guide makes them.
		"CREATE USER "+redshiftIdentifier(reader)+" PASSWORD '"+readerPassword+"'",
		"CREATE USER "+redshiftIdentifier(roleUser)+" PASSWORD DISABLE",
	)
	for _, user := range []string{redshiftIdentifier(reader), redshiftIdentifier(roleUser)} {
		exec("GRANT USAGE ON SCHEMA "+redshiftIdentifier(schema)+" TO "+user,
			"GRANT SELECT ON "+strings.Join([]string{q("kinds"), q("pages"), q("parent"), q("child"), q("by_time"), q("by_tz"),
				q("by_int"), q("by_date"), q("keyless")}, ", ")+" TO "+user)
	}
	// The reader may see hidden but not read it.
	exec("GRANT INSERT ON " + q("hidden") + " TO " + redshiftIdentifier(reader))

	followed := map[string]string{"by_time": "updated_at", "by_tz": "changed_at", "by_int": "id", "by_date": "day"}
	settings := map[string]any{"host": "jdbc:redshift://" + strings.ToUpper(live.Host) + ":5439/" + live.Database, "schema": schema,
		"password": map[string]any{"user": reader}, "cursor_columns": followed}
	prepare := func(settings map[string]any, secret string) Source {
		t.Helper()
		raw, _ := json.Marshal(settings)
		prepared, err := k.Prepare(Source{Settings: raw, Secret: secret})
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		return Source{Settings: prepared, Secret: secret, WorkspaceID: live.WorkspaceID, Captures: []Capture{CaptureFull, CaptureCursor}}
	}
	src := prepare(settings, readerPassword)

	d, err := k.Discover(ctx, src)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if names := tableNames(d); !slices.Equal(names, []string{"by_date", "by_int", "by_time", "by_tz", "child", "keyless", "kinds", "pages", "parent"}) {
		t.Fatalf("tables = %v", names)
	}
	if len(d.Unavailable) != 1 || d.Unavailable[0].Name != "hidden" {
		t.Fatalf("unavailable = %v", d.Unavailable)
	}
	kinds := findTable(t, d, "kinds")
	types := map[string]string{}
	for _, c := range kinds.Columns {
		types[c.Name] = c.Type
	}
	t.Logf("kinds' types: %v", types)
	if types["n"] != "numeric(38,10)" || types["v"] != "character varying(1000)" || types["tstz"] != "timestamp with time zone" {
		t.Fatalf("types = %v", types)
	}
	if pages := findTable(t, d, "pages"); !slices.Equal(pages.PrimaryKey, []string{"k1", "k2"}) {
		t.Fatalf("pages' key = %v", pages.PrimaryKey)
	}
	if child := findTable(t, d, "child"); len(child.ForeignKeys) != 1 ||
		child.ForeignKeys[0] != (ForeignKey{Column: "parent_id", ReferencedTable: "parent", ReferencedColumn: "id"}) {
		t.Fatalf("child's foreign keys = %v", child.ForeignKeys)
	}

	read := func(src Source, table string) []map[string]any {
		t.Helper()
		var sink rowSink
		if _, err := k.Sync(ctx, src, findTable(t, d, table), &sink); err != nil {
			t.Fatalf("Sync %s: %v", table, err)
		}
		return sink.rows
	}
	t.Run("maps every type", func(t *testing.T) {
		var rows redshiftRawRows
		if _, err := k.Sync(ctx, src, kinds, &rows); err != nil || len(rows.rows) != 1 {
			t.Fatalf("Sync kinds = %v, %v", rows.rows, err)
		}
		row := rows.rows[0]
		t.Logf("kinds' row: %s", row)
		for _, want := range []string{`"id":1`, `"b":true`, `"si":-32768`, `"bi":9223372036854775807`,
			`"n":"-1234567890123456789012345678.0123456789"`, `"r":2.5`, `"d":1.5e+300`, `"c":"ab "`,
			`"v":"héllo ☃ 𝄞 'quoted' \\ back"`, `"dt":"2024-01-02"`, `"ts":"2024-01-02T03:04:05.123456"`,
			`"tstz":"2024-01-01T21:34:05.5Z"`, `"tm":"03:04:05"`, `"sup":{"a":[1,"x"],"b":null}`, `"vb":"AP8Q"`, `"g":"0101000000000000000000F03F0000000000000040"`, `"nul":null`} {
			if !strings.Contains(row, want) {
				t.Errorf("row lacks %s", want)
			}
		}
	})
	t.Run("pages through a key past 256 characters, missing nothing", func(t *testing.T) {
		paged := *k
		paged.pageRows = 3
		var sink rowSink
		if _, err := paged.Sync(ctx, src, findTable(t, d, "pages"), &sink); err != nil {
			t.Fatal(err)
		}
		var notes []string
		for _, r := range sink.rows {
			notes = append(notes, fmt.Sprint(r["note"]))
		}
		if !slices.Equal(notes, []string{"short", "a1", "a2", "b1", "c1", "c3", "c10"}) {
			t.Fatalf("notes = %v", notes)
		}
	})
	if rows := read(src, "keyless"); len(rows) != 2 {
		t.Fatalf("keyless = %v", rows)
	}

	t.Run("follows each kind of cursor column", func(t *testing.T) {
		start, err := k.Start(ctx, src, d.Tables)
		if err != nil {
			t.Fatal(err)
		}
		exec("UPDATE "+q("by_time")+" SET name = 'a2', updated_at = SYSDATE WHERE id = 1",
			"UPDATE "+q("by_tz")+" SET name = 'b2', changed_at = SYSDATE WHERE id = 2",
			"INSERT INTO "+q("by_int")+" VALUES (3, 'c')",
			"INSERT INTO "+q("by_date")+" VALUES (2, SYSDATE::date)",
			// Unfollowed, so not in a change read.
			"INSERT INTO "+q("keyless")+" VALUES ('three')")
		w := newRedshiftChanges()
		next, err := k.Changes(ctx, src, d.Tables, start.Cursor, w)
		if err != nil {
			t.Fatal(err)
		}
		for table, want := range map[string]string{"by_time": "1", "by_tz": "2", "by_int": "3", "by_date": "2"} {
			if ids := w.ids(table, "id"); !slices.Equal(ids, []string{want}) {
				t.Errorf("%s changed %v, want [%s]", table, ids, want)
			}
		}
		if len(w.resets) != 0 || w.upserts["keyless"] != nil {
			t.Errorf("resets = %v, keyless = %v", w.resets, w.upserts["keyless"])
		}
		// Nothing written since: only rows within the overlap come again.
		w = newRedshiftChanges()
		if _, err := k.Changes(ctx, src, d.Tables, next, w); err != nil {
			t.Fatal(err)
		}
		if ids := w.ids("by_int", "id"); len(ids) != 0 {
			t.Errorf("by_int read again: %v", ids)
		}
	})

	t.Run("signs in through the customer's IAM role", func(t *testing.T) {
		role := prepare(map[string]any{"host": live.Host, "database": live.Database, "schema": schema,
			"role": map[string]any{"arn": live.RoleARN}}, "")
		d, err := k.Discover(ctx, role)
		if err != nil {
			t.Fatalf("Discover through the role: %v", err)
		}
		if len(d.Tables) != 9 {
			t.Fatalf("tables = %v", tableNames(d))
		}
		var user string
		user, _, err = k.iamLogin(ctx, decodeRole(t, role), live.WorkspaceID, false)
		if err != nil || user != strings.Trim(roleUser, `"`) {
			t.Fatalf("the role signs in as %q (%v), want %s", user, err, roleUser)
		}
		if rows := read(role, "by_int"); len(rows) != 3 {
			t.Fatalf("by_int through the role = %v", rows)
		}
		var rejected *AuthError
		var r *RefusedError
		nocreds := prepare(map[string]any{"host": live.Host, "database": live.Database, "schema": schema,
			"role": map[string]any{"arn": live.NoCredsRoleARN}}, "")
		_, err = k.Discover(ctx, nocreds)
		if !errors.As(err, &rejected) || !errors.As(err, &r) || !strings.Contains(r.Message, "allow redshift-serverless:GetCredentials") {
			t.Fatalf("a role without the right = %v", err)
		}
		t.Logf("a role without the right: %s", r.Message)
		other := role
		other.WorkspaceID = "another-workspace"
		_, err = k.Discover(ctx, other)
		if !errors.As(err, &rejected) || !errors.As(err, &r) || !strings.Contains(r.Message, "could not assume the role") {
			t.Fatalf("another workspace = %v", err)
		}
		t.Logf("another workspace: %s", r.Message)
	})

	t.Run("words what a customer gets wrong", func(t *testing.T) {
		var rejected *AuthError
		var r *RefusedError
		_, err := k.Discover(ctx, prepare(settings, "Wrong-password1"))
		if !errors.As(err, &rejected) || !errors.As(err, &r) || strings.Contains(err.Error(), "Wrong-password1") {
			t.Fatalf("a wrong password = %v", err)
		}
		t.Logf("a wrong password: %s (%v)", r.Message, r.Err)
		missing := map[string]any{"host": live.Host, "database": "missing_db", "schema": schema, "password": map[string]any{"user": reader}}
		_, err = k.Discover(ctx, prepare(missing, readerPassword))
		if !errors.As(err, &r) {
			t.Fatalf("a missing database = %v", err)
		}
		t.Logf("a missing database: %s (%v)", r.Message, r.Err)
		addrs, err := public.LookupHost(ctx, live.Host)
		if err != nil {
			t.Fatal(err)
		}
		byIP := map[string]any{"host": addrs[0], "database": live.Database, "schema": schema, "password": map[string]any{"user": reader}}
		_, err = k.Discover(ctx, prepare(byIP, readerPassword))
		if !errors.As(err, &r) || !strings.HasPrefix(r.Message, "TLS verification failed") {
			t.Fatalf("a host the certificate doesn't name = %v", err)
		}
		_, err = k.Discover(ctx, prepare(map[string]any{"host": live.Host, "database": live.Database, "schema": "no_such_schema",
			"password": map[string]any{"user": reader}}, readerPassword))
		if !errors.As(err, &r) || !strings.Contains(r.Message, "GRANT USAGE ON SCHEMA") {
			t.Fatalf("a schema it can't see = %v", err)
		}
		_, err = k.Sync(ctx, prepare(settings, readerPassword), Table{Name: "hidden", PrimaryKey: []string{"id"}, Columns: []Column{{Name: "id", Type: "integer"}}}, &rowSink{})
		if !errors.As(err, &r) || !strings.Contains(r.Message, "may not read schema") {
			t.Fatalf("a table it may not read = %v", err)
		}
	})
}

func decodeRole(t *testing.T, src Source) RedshiftSettings {
	t.Helper()
	s, err := decodeRedshiftSettings(src.Settings)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// redshiftRawRows keeps a full read's rows as the kind wrote them.
type redshiftRawRows struct{ rows []string }

func (r *redshiftRawRows) Write(row map[string]any) error {
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return r.WriteJSON(b)
}

func (r *redshiftRawRows) WriteJSON(row []byte) error {
	r.rows = append(r.rows, string(row))
	return nil
}
