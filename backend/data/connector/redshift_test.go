package connector

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The kind's checks without a server: settings, names, types, values, the
// queries it builds and the words of its failures.

const (
	testCluster   = "sales.c1abc2xyz.us-west-2.redshift.amazonaws.com"
	testWorkgroup = "analytics.222222222222.eu-west-1.redshift-serverless.amazonaws.com"
)

func redshiftRoleKind(t *testing.T) (*redshiftKind, *s3Harness) {
	t.Helper()
	h := newS3Harness(t, nil)
	return &redshiftKind{guard: Guard{AllowPrivate: true}, files: h.kind}, h
}

func redshiftPrepare(t *testing.T, k *redshiftKind, settings map[string]any, secret string) (RedshiftSettings, error) {
	t.Helper()
	raw, _ := json.Marshal(settings)
	prepared, err := k.Prepare(Source{Settings: raw, Secret: secret})
	if err != nil {
		return RedshiftSettings{}, err
	}
	var s RedshiftSettings
	if err := json.Unmarshal(prepared, &s); err != nil {
		t.Fatal(err)
	}
	return s, nil
}

func redshiftInvalid(err error) string {
	var inv *InvalidError
	if errors.As(err, &inv) {
		return inv.Message
	}
	return ""
}

func TestRedshiftPrepare(t *testing.T) {
	k, _ := redshiftRoleKind(t)
	password := map[string]any{"user": "foundry_reader"}
	role := map[string]any{"arn": customerRole}

	t.Run("fills the defaults and folds names as Redshift does", func(t *testing.T) {
		s, err := redshiftPrepare(t, k, map[string]any{"host": " " + strings.ToUpper(testCluster) + " ", "database": "dev", "schema": "Sales",
			"password": password, "tables": []string{"Orders", `"Mixed"`, "orders", " "}, "cursor_columns": map[string]string{"ORDERS": "Updated_At"}}, "pw")
		if err != nil {
			t.Fatal(err)
		}
		if s.Host != testCluster || s.Port != 5439 || s.Schema != "sales" || !slices.Equal(s.Tables, []string{"orders", "Mixed"}) ||
			s.CursorColumns["orders"] != "updated_at" || s.Password.User != "foundry_reader" || s.Role != nil {
			t.Fatalf("settings = %+v", s)
		}
	})
	t.Run("takes the port and database from a pasted endpoint", func(t *testing.T) {
		for _, host := range []string{testCluster + ":5440/Dev", "jdbc:redshift://" + testCluster + ":5440/Dev?ssl=true"} {
			s, err := redshiftPrepare(t, k, map[string]any{"host": host, "password": password}, "pw")
			if err != nil {
				t.Fatal(err)
			}
			if s.Host != testCluster || s.Port != 5440 || s.Database != "Dev" || s.Schema != "public" {
				t.Fatalf("%s: settings = %+v", host, s)
			}
		}
	})
	t.Run("takes a role, which has no secret", func(t *testing.T) {
		s, err := redshiftPrepare(t, k, map[string]any{"host": testWorkgroup, "database": "dev", "role": role}, "")
		if err != nil || s.Role.ARN != customerRole || s.Password != nil {
			t.Fatalf("settings = %+v, %v", s, err)
		}
		if k.Hint("") != "IAM role" || k.Hint("pw") != "password set" {
			t.Fatal("hint")
		}
	})
	for _, tc := range []struct {
		name     string
		settings map[string]any
		secret   string
		want     string
	}{
		{"no host", map[string]any{"database": "dev", "password": password}, "pw", "enter the endpoint"},
		{"a host with a space", map[string]any{"host": "a b", "database": "dev", "password": password}, "pw", "enter the endpoint"},
		{"no database", map[string]any{"host": testCluster, "password": password}, "pw", "enter the database name"},
		{"a port that isn't one", map[string]any{"host": testCluster + ":x", "database": "dev", "password": password}, "pw", "port must be a number"},
		{"two ports", map[string]any{"host": testCluster + ":5440", "port": 5439, "database": "dev", "password": password}, "pw", "names port 5440"},
		{"two databases", map[string]any{"host": testCluster + "/a", "database": "b", "password": password}, "pw", "names database a"},
		{"a port out of range", map[string]any{"host": testCluster, "port": 70000, "database": "dev", "password": password}, "pw", "between 1 and 65535"},
		{"neither access", map[string]any{"host": testCluster, "database": "dev"}, "pw", "choose a database user"},
		{"both accesses", map[string]any{"host": testCluster, "database": "dev", "password": password, "role": role}, "pw", "choose a database user"},
		{"no user", map[string]any{"host": testCluster, "database": "dev", "password": map[string]any{"user": " "}}, "pw", "enter the database user"},
		{"no password", map[string]any{"host": testCluster, "database": "dev", "password": password}, "", "enter the database user's password"},
		{"a role with a password", map[string]any{"host": testCluster, "database": "dev", "role": role}, "pw", "without a password"},
		{"a role that isn't an ARN", map[string]any{"host": testCluster, "database": "dev", "role": map[string]any{"arn": "helix"}}, "", "role ARN"},
		{"a role on a custom domain", map[string]any{"host": "warehouse.acme.com", "database": "dev", "role": role}, "", "own endpoint"},
		{"a role in GovCloud", map[string]any{"host": "a.b.us-gov-west-1.redshift.amazonaws.com", "database": "dev", "role": role}, "", "isn't available in us-gov-west-1"},
		{"a cursor on a table not chosen", map[string]any{"host": testCluster, "database": "dev", "password": password, "tables": []string{"a"},
			"cursor_columns": map[string]string{"b": "at"}}, "pw", "which is not chosen"},
		{"malformed", nil, "pw", "malformed"},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			var raw []byte = []byte(`[]`)
			if tc.settings != nil {
				raw, _ = json.Marshal(tc.settings)
			}
			_, err := k.Prepare(Source{Settings: raw, Secret: tc.secret})
			if msg := redshiftInvalid(err); !strings.Contains(msg, tc.want) {
				t.Fatalf("Prepare = %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("refuses a role where role access is off", func(t *testing.T) {
		off := &redshiftKind{files: newS3Kind(Endpoints{}, Guard{}, S3Options{})}
		_, err := redshiftPrepare(t, off, map[string]any{"host": testCluster, "database": "dev", "role": role}, "")
		if redshiftInvalid(err) != msgRedshiftNoRole {
			t.Fatalf("Prepare = %v", err)
		}
		if _, _, on := off.Setup("ws-1"); on {
			t.Fatal("setup offered without a role")
		}
	})
	t.Run("offers the s3 kind's setup", func(t *testing.T) {
		principal, external, on := k.Setup("ws-1")
		if !on || principal != testConnectorRole || external != S3ExternalID("ws-1") {
			t.Fatalf("setup = %s %s %v", principal, external, on)
		}
	})
}

func TestRedshiftTarget(t *testing.T) {
	k := &redshiftKind{}
	a, _ := k.Target(json.RawMessage(`{"host":"a.example.com","port":5439,"password":{"user":"x"}}`))
	b, _ := k.Target(json.RawMessage(`{"host":"a.example.com","port":5439,"password":{"user":"y"},"database":"other"}`))
	c, _ := k.Target(json.RawMessage(`{"host":"b.example.com","port":5439}`))
	d, _ := k.Target(json.RawMessage(`{"host":"a.example.com","port":5440}`))
	if a != b || a == c || a == d {
		t.Fatalf("targets %s %s %s %s", a, b, c, d)
	}
	if _, err := k.Target(json.RawMessage(`[`)); err == nil {
		t.Fatal("malformed settings have a target")
	}
}

func TestRedshiftEndpoint(t *testing.T) {
	for host, want := range map[string]redshiftEndpoint{
		testCluster:   {Name: "sales", Region: "us-west-2"},
		testWorkgroup: {Serverless: true, Name: "analytics", Region: "eu-west-1", Account: "222222222222"},
	} {
		if got, ok := redshiftEndpointOf(host); !ok || got != want {
			t.Fatalf("%s = %+v %v", host, got, ok)
		}
	}
	for _, host := range []string{"warehouse.acme.com", "sales.c1.notaregion.redshift.amazonaws.com", "a.b.us-west-2.redshift.amazonaws.com.evil.com",
		"wg.12345.us-west-2.redshift-serverless.amazonaws.com", "Sales.c1.us-west-2.redshift.amazonaws.com"} {
		if got, ok := redshiftEndpointOf(host); ok {
			t.Fatalf("%s = %+v", host, got)
		}
	}
}

func TestRedshiftNames(t *testing.T) {
	for in, want := range map[string]string{"Sales": "sales", `"Sales"`: "Sales", `"a""b"`: `a"b`, "my-table": "my-table", "": "", "_x$1": "_x$1"} {
		if got := redshiftName(in); got != want {
			t.Fatalf("redshiftName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := redshiftTableName("s", `a"b`); got != `"s"."a""b"` {
		t.Fatal(got)
	}
	for in, want := range map[[4]string]string{
		{"numeric", "", "18", "2"}:               "numeric(18,2)",
		{"numeric", "", "", ""}:                  "numeric",
		{"character varying", "256", "", ""}:     "character varying(256)",
		{"character", "1", "", ""}:               "character(1)",
		{"character varying", "", "", ""}:        "character varying",
		{"timestamp with time zone", "", "", ""}: "timestamp with time zone",
		{"integer", "", "32", "0"}:               "integer",
	} {
		b := func(s string) []byte {
			if s == "" {
				return nil
			}
			return []byte(s)
		}
		got := redshiftType(in[0], b(in[1]), b(in[2]), b(in[3]))
		if got != want || !redshiftTypeRE.MatchString(got) {
			t.Fatalf("redshiftType(%v) = %q", in, got)
		}
	}
	for _, bad := range []string{"integer); DROP TABLE x; --", "", "numeric(1,2,3)", `"quoted"`} {
		if redshiftTypeRE.MatchString(bad) {
			t.Fatalf("%q reads as a type", bad)
		}
	}
	for in, want := range map[string][]string{"{1,2}": {"id", "at"}, "{2}": {"at"}} {
		got, ok := redshiftColumnNames(map[int]string{1: "id", 2: "at"}, in)
		if !ok || !slices.Equal(got, want) {
			t.Fatalf("%s = %v", in, got)
		}
	}
	for _, bad := range []string{"", "{}", "{3}", "{x}", "1,2", "{1,2"} {
		if got, ok := redshiftColumnNames(map[int]string{1: "id", 2: "at"}, bad); ok {
			t.Fatalf("%q = %v", bad, got)
		}
	}
}

func TestRedshiftValue(t *testing.T) {
	for _, tc := range []struct {
		oid  uint32
		raw  string
		null bool
		want string
	}{
		{redshiftBool, "t", false, `true`},
		{redshiftBool, "false", false, `false`},
		{redshiftBool, "maybe", false, `"maybe"`},
		{redshiftInt2, "-12", false, `-12`},
		{redshiftInt8, "9223372036854775807", false, `9223372036854775807`},
		{redshiftInt4, "", true, `null`},
		{redshiftFloat8, "1.5e+20", false, `1.5e+20`},
		{redshiftFloat4, "NaN", false, `"NaN"`},
		{redshiftFloat8, "-Infinity", false, `"-Infinity"`},
		{redshiftNumeric, "12345678901234567890.12", false, `"12345678901234567890.12"`},
		{redshiftTimestamp, "2026-01-02 03:04:05.123456", false, `"2026-01-02T03:04:05.123456"`},
		{redshiftTimestamp, "0044-03-15 00:00:00 BC", false, `"0044-03-15 00:00:00 BC"`},
		{redshiftTimestampTZ, "2026-01-02 03:04:05.5+00", false, `"2026-01-02T03:04:05.5Z"`},
		{redshiftTimestampTZ, "2026-01-02 03:04:05+05:30", false, `"2026-01-01T21:34:05Z"`},
		{redshiftTimestampTZ, "garbage", false, `"garbage"`},
		{redshiftSuper, `{"a":[1,"x"]}`, false, `{"a":[1,"x"]}`},
		{redshiftSuper, `"text"`, false, `"text"`},
		{redshiftSuper, `not json`, false, `"not json"`},
		{redshiftVarbyte, "616263", false, `"YWJj"`},
		{redshiftVarbyte, "zz", false, `"zz"`},
		{1082, "2026-01-02", false, `"2026-01-02"`},
		{3000, "0101000000", false, `"0101000000"`},
	} {
		var raw []byte
		if !tc.null {
			raw = []byte(tc.raw)
		}
		got, err := json.Marshal(redshiftValue(tc.oid, raw))
		if err != nil || string(got) != tc.want {
			t.Fatalf("redshiftValue(%d, %q) = %s, %v; want %s", tc.oid, tc.raw, got, err, tc.want)
		}
	}
	// A SUPER value is copied, never aliased to the driver's buffer.
	buf := []byte(`[1]`)
	v := redshiftValue(redshiftSuper, buf).(json.RawMessage)
	buf[1] = '2'
	if string(v) != `[1]` {
		t.Fatalf("SUPER aliases the row buffer: %s", v)
	}
}

func TestRedshiftQueries(t *testing.T) {
	q, args := redshiftPageQuery(`"s"."t"`, []string{"a"}, []string{"integer"}, nil, 10)
	if q != `SELECT * FROM "s"."t" WHERE "a" IS NOT NULL ORDER BY "a" LIMIT 10` || len(args) != 0 {
		t.Fatalf("first page = %s %v", q, args)
	}
	q, args = redshiftPageQuery(`"s"."t"`, []string{"a", "b", "c"}, []string{"integer", "date", "character varying(10)"}, []string{"1", "2026-01-02", "x"}, 10)
	want := `SELECT * FROM "s"."t" WHERE "a" IS NOT NULL AND "b" IS NOT NULL AND "c" IS NOT NULL AND (` +
		`"a" > CAST($1 AS integer) OR "a" = CAST($1 AS integer) AND "b" > CAST($2 AS date) OR ` +
		`"a" = CAST($1 AS integer) AND "b" = CAST($2 AS date) AND "c" > CAST($3 AS character varying(10))) ORDER BY "a", "b", "c" LIMIT 10`
	if q != want || !slices.Equal(args, []any{"1", "2026-01-02", "x"}) {
		t.Fatalf("next page =\n%s\nwant\n%s\n%v", q, want, args)
	}
	for _, tc := range []struct{ typ, kind, after, query, arg string }{
		{"timestamp with time zone", redshiftCursorTime, "2026-01-02 03:04:05.000000", `>= CAST($1 AS timestamptz)`, "2026-01-02 03:04:05.000000+00"},
		{"timestamp without time zone", redshiftCursorTime, "2026-01-02 03:04:05.000000", `>= CAST($1 AS timestamp)`, "2026-01-02 03:04:05.000000"},
		{"date", redshiftCursorTime, "2026-01-02 03:04:05.000000", `>= CAST(CAST($1 AS timestamp) AS date)`, "2026-01-02 03:04:05.000000"},
		{"bigint", redshiftCursorInt, "41", `> CAST($1 AS bigint)`, "41"},
		{"integer", redshiftCursorInt, "", `IS NOT NULL`, ""},
	} {
		q, args := redshiftPastCursor(`"s"."t"`, "at", tc.typ, tc.kind, tc.after)
		if !strings.HasSuffix(q, `WHERE "at" `+tc.query) || (tc.arg == "") != (len(args) == 0) || (tc.arg != "" && args[0] != tc.arg) {
			t.Fatalf("%s: %s %v", tc.typ, q, args)
		}
	}
	for typ, want := range map[string]string{"date": redshiftCursorTime, "timestamp with time zone": redshiftCursorTime,
		"timestamp without time zone": redshiftCursorTime, "smallint": redshiftCursorInt, "bigint": redshiftCursorInt,
		"numeric(10,0)": "", "character varying(10)": "", "time without time zone": ""} {
		if got := redshiftCursorKind(typ); got != want {
			t.Fatalf("redshiftCursorKind(%s) = %q", typ, got)
		}
	}
	table := &Table{Name: "orders", PrimaryKey: []string{"id"}, Columns: []Column{{Name: "id", Type: "integer"}, {Name: "at", Type: "date"},
		{Name: "note", Type: "character varying(10)"}}}
	for column, want := range map[string]string{"at": "", "missing": "has no column", "note": "choose a timestamp"} {
		if err := checkRedshiftCursorColumn(table, "orders", column); want == "" && err != nil || want != "" && !strings.Contains(redshiftInvalid(err), want) {
			t.Fatalf("%s: %v", column, err)
		}
	}
	if err := checkRedshiftCursorColumn(nil, "gone", "at"); !strings.Contains(redshiftInvalid(err), "not in this schema") {
		t.Fatal(err)
	}
	keyless := &Table{Name: "notes", Columns: []Column{{Name: "at", Type: "date"}}}
	if err := checkRedshiftCursorColumn(keyless, "notes", "at"); !strings.Contains(redshiftInvalid(err), "ADD PRIMARY KEY") {
		t.Fatal(err)
	}
}

func TestRedshiftFailure(t *testing.T) {
	pw := RedshiftSettings{Host: testCluster, Port: 5439, Database: "dev", Schema: "sales", Password: &RedshiftPassword{User: "reader"}}
	role := pw
	role.Password, role.Role = nil, &RedshiftRole{ARN: customerRole}
	pgErr := func(code string) error {
		return fmt.Errorf("failed to connect: %w", &pgconn.PgError{Code: code, Message: "SECRET-MARKER"})
	}
	for _, tc := range []struct {
		name string
		s    RedshiftSettings
		err  error
		want string
		auth bool
	}{
		{"a refused password", pw, pgErr("28P01"), "check the user and password", true},
		{"a refused login", pw, pgErr("28000"), "check the user and password", true},
		{"a refused role", role, pgErr("28000"), "role's temporary credentials", true},
		{"a database", pw, pgErr("3D000"), "database dev does not exist", false},
		{"a schema", pw, pgErr("3F000"), "schema sales does not exist", false},
		{"a permission", pw, pgErr("42501"), `"reader" may not read schema sales`, false},
		{"a full server", pw, pgErr("53300"), "no connection free", false},
		{"another refusal", pw, pgErr("XX000"), "refused a query", false},
		{"an unknown CA", pw, fmt.Errorf("tls: %w", x509.UnknownAuthorityError{}), "TLS verification failed", false},
		{"a wrong host's certificate", pw, fmt.Errorf("tls: %w", x509.HostnameError{Certificate: &x509.Certificate{}, Host: "x"}), "TLS verification failed", false},
		{"a timeout", pw, &net.OpError{Op: "dial", Err: errors.New("i/o timeout")}, "publicly accessible", false},
		{"anything else", pw, errors.New("SECRET-MARKER"), "could not read from Redshift", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := redshiftFailure(tc.err, tc.s)
			var r *RefusedError
			var a *AuthError
			if !errors.As(err, &r) || !strings.Contains(r.Message, tc.want) || strings.Contains(r.Message, "SECRET-MARKER") || errors.As(err, &a) != tc.auth {
				t.Fatalf("redshiftFailure = %v (auth %v)", err, errors.As(err, &a))
			}
		})
	}
	if err := redshiftFailure(fmt.Errorf("dial: %w", ErrPrivateAddress), pw); !strings.Contains(redshiftInvalid(err), "not on the public internet") {
		t.Fatal(err)
	}
	if err := redshiftFailure(context.Canceled, pw); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRedshiftCARoots(t *testing.T) {
	pool := redshiftRoots()
	//nolint:staticcheck // Subjects lists the bundle's roots, which is all this checks
	if n := len(pool.Subjects()); n != 4 {
		t.Fatalf("the Amazon bundle holds %d roots, want Amazon Root CA 1 to 4", n)
	}
}

// fakeRedshiftAPI answers GetClusterCredentialsWithIAM (query protocol)
// and Serverless's GetCredentials (JSON), as the role's session.
type fakeRedshiftAPI struct {
	url   string
	mu    sync.Mutex
	calls []string
	// fail is the error code to answer with, if any.
	fail string
}

func newFakeRedshiftAPI(t *testing.T) *fakeRedshiftAPI {
	f := &fakeRedshiftAPI{}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	f.url = server.URL
	return f
}

func (f *fakeRedshiftAPI) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	accessKey := ""
	if m := credentialRE.FindStringSubmatch(r.Header.Get("Authorization")); m != nil {
		accessKey = m[1]
	}
	f.mu.Lock()
	f.calls = append(f.calls, accessKey+" "+r.Header.Get("X-Amz-Target")+" "+string(body))
	fail := f.fail
	f.mu.Unlock()
	serverless := r.Header.Get("X-Amz-Target") != ""
	if fail != "" {
		if serverless {
			w.Header().Set("Content-Type", "application/x-amz-json-1.1")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"__type":"%s","message":"SECRET-MARKER"}`, fail)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `<ErrorResponse><Error><Type>Sender</Type><Code>%s</Code><Message>SECRET-MARKER</Message></Error><RequestId>r</RequestId></ErrorResponse>`, fail)
		return
	}
	if serverless {
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		fmt.Fprint(w, `{"dbUser":"IAMR:helix-foundry","dbPassword":"temporary-serverless","expiration":1.9e9}`)
		return
	}
	w.Header().Set("Content-Type", "text/xml")
	fmt.Fprint(w, `<GetClusterCredentialsWithIAMResponse xmlns="http://redshift.amazonaws.com/doc/2012-12-01/"><GetClusterCredentialsWithIAMResult>
<DbUser>IAMR:helix-foundry</DbUser><DbPassword>temporary-cluster</DbPassword><Expiration>2030-01-01T00:00:00Z</Expiration>
</GetClusterCredentialsWithIAMResult><ResponseMetadata><RequestId>r</RequestId></ResponseMetadata></GetClusterCredentialsWithIAMResponse>`)
}

func TestRedshiftIAM(t *testing.T) {
	k, h := redshiftRoleKind(t)
	api := newFakeRedshiftAPI(t)
	k.redshift, k.serverless = api.url, api.url
	settings := func(host string) RedshiftSettings {
		return RedshiftSettings{Host: host, Port: 5439, Database: "dev", Schema: "public", Role: &RedshiftRole{ARN: customerRole}}
	}
	ctx := context.Background()

	t.Run("gets a cluster's credentials as the customer's role", func(t *testing.T) {
		user, password, err := k.iamLogin(ctx, settings(testCluster), "ws-1", true)
		if err != nil || user != "IAMR:helix-foundry" || password != "temporary-cluster" {
			t.Fatalf("iamLogin = %q %q %v", user, password, err)
		}
		last := api.calls[len(api.calls)-1]
		for _, want := range []string{"ASIACUST", "Action=GetClusterCredentialsWithIAM", "ClusterIdentifier=sales", "DbName=dev", "DurationSeconds=900"} {
			if !strings.Contains(last, want) {
				t.Fatalf("request %s lacks %s", last, want)
			}
		}
		if !slices.ContainsFunc(h.sts.seen(), stsCall.isProbe) {
			t.Fatal("a test didn't probe the role's trust")
		}
	})
	t.Run("gets a workgroup's credentials", func(t *testing.T) {
		user, password, err := k.iamLogin(ctx, settings(testWorkgroup), "ws-1", false)
		if err != nil || user != "IAMR:helix-foundry" || password != "temporary-serverless" {
			t.Fatalf("iamLogin = %q %q %v", user, password, err)
		}
		last := api.calls[len(api.calls)-1]
		if !strings.Contains(last, "RedshiftServerless.GetCredentials") || !strings.Contains(last, `"workgroupName":"analytics"`) {
			t.Fatalf("request %s", last)
		}
	})
	t.Run("refuses a role whose trust doesn't require the external ID", func(t *testing.T) {
		h.sts.mu.Lock()
		h.sts.roles[customerRole] = trustOpen
		h.sts.mu.Unlock()
		defer func() {
			h.sts.mu.Lock()
			h.sts.roles[customerRole] = trustEnforced
			h.sts.mu.Unlock()
		}()
		_, _, err := k.iamLogin(ctx, settings(testCluster), "ws-1", true)
		if !strings.Contains(redshiftInvalid(err), "must require external ID") {
			t.Fatal(err)
		}
	})
	t.Run("a role that doesn't trust Helix is the credential refused", func(t *testing.T) {
		_, _, err := k.iamLogin(ctx, settings(testCluster), "ws-other", false)
		var a *AuthError
		var r *RefusedError
		if !errors.As(err, &a) || !errors.As(err, &r) || !strings.Contains(r.Message, "could not assume the role") {
			t.Fatal(err)
		}
	})
	for _, tc := range []struct {
		code, host, want string
		auth             bool
	}{
		{"AccessDenied", testCluster, "allow redshift:GetClusterCredentialsWithIAM on arn:aws:redshift:us-west-2:222222222222:dbname:sales/dev", true},
		{"AccessDeniedException", testWorkgroup, "allow redshift-serverless:GetCredentials on arn:aws:redshift-serverless:eu-west-1:222222222222:workgroup/*", true},
		{"ClusterNotFound", testCluster, "has no cluster sales in us-west-2", false},
		{"ResourceNotFoundException", testWorkgroup, "has no workgroup analytics in eu-west-1", false},
		{"ValidationException", testWorkgroup, "check the database name", false},
		{"InternalServerException", testWorkgroup, "Helix will retry", false},
	} {
		t.Run("words "+tc.code, func(t *testing.T) {
			api.mu.Lock()
			api.fail = tc.code
			api.mu.Unlock()
			defer func() {
				api.mu.Lock()
				api.fail = ""
				api.mu.Unlock()
			}()
			k.files.timeouts.retryMax = time.Millisecond
			_, _, err := k.iamLogin(ctx, settings(tc.host), "ws-1", false)
			var r *RefusedError
			var a *AuthError
			if !errors.As(err, &r) || !strings.Contains(r.Message, tc.want) || strings.Contains(r.Message, "SECRET-MARKER") || errors.As(err, &a) != tc.auth {
				t.Fatalf("iamLogin = %v", err)
			}
		})
	}
	t.Run("refuses without role access", func(t *testing.T) {
		off := &redshiftKind{files: newS3Kind(Endpoints{}, Guard{}, S3Options{})}
		if _, _, err := off.iamLogin(ctx, settings(testCluster), "ws-1", false); redshiftInvalid(err) != msgRedshiftNoRole {
			t.Fatal(err)
		}
		if _, _, err := k.iamLogin(ctx, settings("warehouse.acme.com"), "ws-1", false); !strings.Contains(redshiftInvalid(err), "own endpoint") {
			t.Fatal(err)
		}
	})
	if got := redshiftRoleUser("arn:aws:iam::123456789012:role/service/helix-foundry"); got != "IAMR:helix-foundry" {
		t.Fatal(got)
	}
}

// The kind against PostgreSQL, standing in for Redshift: a database whose
// search path finds views named as Redshift's system views first, reached
// through a TLS proxy whose certificate a test CA signs.

// redshiftFixture is a database for one test, its search path finding the
// stand-in system views, holding seed, and a kind that reaches it over TLS.
func redshiftFixture(t *testing.T, seed string) (*redshiftKind, string) {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, fmt.Sprintf("postgres://helix:helix@%s:%d/helix_connector_test?sslmode=disable", testPostgresHost, testPostgresPort))
	if err != nil {
		t.Fatalf("connect test postgres (are the test databases up? compose.test.yaml): %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	database := fmt.Sprintf("redshift_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+database); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP DATABASE "+database+" WITH (FORCE)") })
	conn, err := pgx.Connect(ctx, fmt.Sprintf("postgres://helix:helix@%s:%d/%s?sslmode=disable", testPostgresHost, testPostgresPort, database))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `CREATE SCHEMA redshift_compat;
CREATE VIEW redshift_compat.svv_tables AS SELECT table_catalog::text, table_schema::text, table_name::text, table_type::text FROM information_schema.tables;
CREATE VIEW redshift_compat.svv_columns AS SELECT table_catalog::text, table_schema::text, table_name::text, column_name::text, ordinal_position,
  data_type::text, character_maximum_length, numeric_precision, numeric_scale, is_nullable::text FROM information_schema.columns;
CREATE VIEW redshift_compat.svv_table_info AS SELECT n.nspname::text AS "schema", c.relname::text AS "table", 7::numeric(38,0) AS tbl_rows
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind = 'r';
GRANT USAGE ON SCHEMA redshift_compat TO PUBLIC;
GRANT SELECT ON ALL TABLES IN SCHEMA redshift_compat TO PUBLIC;
ALTER DATABASE `+database+` SET search_path = redshift_compat, public;
CREATE SCHEMA sales;
SET search_path = sales;`+seed); err != nil {
		t.Fatal(err)
	}
	addr, roots := redshiftTLSProxy(t, fmt.Sprintf("%s:%d", testPostgresHost, testPostgresPort))
	host, port, _ := net.SplitHostPort(addr)
	k := &redshiftKind{guard: Guard{AllowPrivate: true}, roots: roots, clock: "LOCALTIMESTAMP", pageRows: 2}
	return k, fmt.Sprintf(`{"host":%q,"port":%s,"database":%q,"schema":"sales","password":{"user":"helix"}}`, host, port, database)
}

// redshiftSource prepares settings, with extra fields merged in.
func redshiftSource(t *testing.T, k *redshiftKind, settings string, extra map[string]any, secret string) Source {
	t.Helper()
	var m map[string]any
	_ = json.Unmarshal([]byte(settings), &m)
	for key, v := range extra {
		m[key] = v
	}
	raw, _ := json.Marshal(m)
	prepared, err := k.Prepare(Source{Settings: raw, Secret: secret})
	if err != nil {
		t.Fatalf("Prepare = %v", err)
	}
	return Source{Settings: prepared, Secret: secret, WorkspaceID: "ws-1", Captures: []Capture{CaptureFull, CaptureCursor}}
}

// redshiftTLSProxy answers PostgreSQL's SSLRequest, takes TLS with a
// certificate for 127.0.0.1 that a new CA signs, and forwards the session
// in the clear to target. It returns its address and the CA.
func redshiftTLSProxy(t *testing.T, target string) (string, *x509.CertPool) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				var request [8]byte
				if _, err := io.ReadFull(client, request[:]); err != nil || binary.BigEndian.Uint32(request[4:]) != 80877103 {
					return
				}
				if _, err := client.Write([]byte{'S'}); err != nil {
					return
				}
				secure := tls.Server(client, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
				if err := secure.Handshake(); err != nil {
					return
				}
				server, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer server.Close()
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(server, secure); done <- struct{}{} }()
				go func() { _, _ = io.Copy(secure, server); done <- struct{}{} }()
				<-done
			}()
		}
	}()
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return ln.Addr().String(), roots
}

const redshiftSeed = `
CREATE TABLE customers (id INT PRIMARY KEY, email VARCHAR(200) NOT NULL, balance NUMERIC(12,2), vip BOOLEAN, score DOUBLE PRECISION,
  joined DATE, seen TIMESTAMP, paid TIMESTAMPTZ, updated_at TIMESTAMP);
CREATE TABLE orders (region TEXT, id BIGINT, customer_id INT REFERENCES customers (id), total NUMERIC(10,2), PRIMARY KEY (region, id));
CREATE TABLE notes (body TEXT);
CREATE TABLE secrets (id INT PRIMARY KEY);
INSERT INTO customers VALUES
  (1, 'a@example.com', 10.50, true, 'NaN', '2026-01-02', '2026-01-02 03:04:05.123456', '2026-01-02 03:04:05+02', now()),
  (2, 'b@example.com', NULL, false, 1.5, NULL, NULL, NULL, now()),
  (3, 'c@example.com', 0, NULL, NULL, NULL, NULL, NULL, now());
INSERT INTO orders VALUES ('eu', 1, 1, 1.00), ('eu', 2, 2, 2.00), ('us', 1, 1, 3.00), ('us', 2, 3, 4.00), ('us', 10, 3, 5.00);
INSERT INTO notes VALUES ('one'), ('two'), ('three');`

func TestRedshiftDatabase(t *testing.T) {
	k, settings := redshiftFixture(t, redshiftSeed+`
DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'redshift_reader') THEN CREATE ROLE redshift_reader LOGIN PASSWORD 'reader-pw'; END IF; END $$;
GRANT USAGE ON SCHEMA sales TO redshift_reader;
GRANT SELECT ON customers, orders, notes TO redshift_reader;
GRANT INSERT ON secrets TO redshift_reader;`)
	ctx := context.Background()
	src := redshiftSource(t, k, settings, nil, "helix")

	t.Run("discovers the schema's tables, types and keys", func(t *testing.T) {
		d, err := k.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		if names := tableNames(d); !slices.Equal(names, []string{"customers", "notes", "orders", "secrets"}) {
			t.Fatalf("tables = %v", names)
		}
		customers := findTable(t, d, "customers")
		if !slices.Equal(customers.PrimaryKey, []string{"id"}) || customers.EstimatedRows == nil || *customers.EstimatedRows != 7 {
			t.Fatalf("customers = %+v", customers)
		}
		types := map[string]string{}
		for _, c := range customers.Columns {
			types[c.Name] = c.Type
		}
		if types["email"] != "character varying(200)" || types["balance"] != "numeric(12,2)" || types["paid"] != "timestamp with time zone" {
			t.Fatalf("types = %v", types)
		}
		orders := findTable(t, d, "orders")
		if !slices.Equal(orders.PrimaryKey, []string{"region", "id"}) || len(orders.ForeignKeys) != 1 ||
			orders.ForeignKeys[0] != (ForeignKey{Column: "customer_id", ReferencedTable: "customers", ReferencedColumn: "id"}) {
			t.Fatalf("orders = %+v", orders)
		}
	})
	t.Run("lists a table the user may not SELECT from as unavailable", func(t *testing.T) {
		reader := redshiftSource(t, k, settings, map[string]any{"password": map[string]any{"user": "redshift_reader"}}, "reader-pw")
		d, err := k.Discover(ctx, reader)
		if err != nil {
			t.Fatal(err)
		}
		if names := tableNames(d); !slices.Equal(names, []string{"customers", "notes", "orders"}) ||
			len(d.Unavailable) != 1 || d.Unavailable[0].Name != "secrets" {
			t.Fatalf("tables = %v, unavailable = %v", names, d.Unavailable)
		}
	})
	t.Run("refuses a schema it can see nothing in, never an empty source", func(t *testing.T) {
		_, err := k.Discover(ctx, redshiftSource(t, k, settings, map[string]any{"schema": "nothing_here"}, "helix"))
		var r *RefusedError
		if !errors.As(err, &r) || !strings.Contains(r.Message, `GRANT USAGE ON SCHEMA "nothing_here" TO "helix"`) {
			t.Fatal(err)
		}
	})
	t.Run("refuses a wrong password as the credential", func(t *testing.T) {
		_, err := k.Discover(ctx, redshiftSource(t, k, settings, nil, "wrong"))
		var a *AuthError
		if !errors.As(err, &a) || strings.Contains(err.Error(), "wrong") {
			t.Fatal(err)
		}
	})
	t.Run("names a database that isn't there", func(t *testing.T) {
		_, err := k.Discover(ctx, redshiftSource(t, k, settings, map[string]any{"database": "missing_db"}, "helix"))
		var r *RefusedError
		if !errors.As(err, &r) || !strings.Contains(r.Message, "database missing_db does not exist") {
			t.Fatal(err)
		}
	})
	t.Run("refuses a server whose certificate Amazon didn't sign", func(t *testing.T) {
		amazon := *k
		amazon.roots = nil
		_, err := amazon.Discover(ctx, src)
		var r *RefusedError
		if !errors.As(err, &r) || !strings.HasPrefix(r.Message, "TLS verification failed") {
			t.Fatal(err)
		}
	})
	t.Run("refuses a table it can't find", func(t *testing.T) {
		_, err := k.Discover(ctx, redshiftSource(t, k, settings, map[string]any{"tables": []string{"gone"}}, "helix"))
		if !strings.Contains(redshiftInvalid(err), `"gone" is not in this database`) {
			t.Fatal(err)
		}
	})
	t.Run("refuses a cursor column on a keyless table", func(t *testing.T) {
		_, err := k.Discover(ctx, redshiftSource(t, k, settings, map[string]any{"cursor_columns": map[string]string{"notes": "body"}}, "helix"))
		if !strings.Contains(redshiftInvalid(err), "choose a timestamp") {
			t.Fatal(err)
		}
	})

	d, err := k.Discover(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("reads every row by key in pages, each value by its type", func(t *testing.T) {
		var sink rowSink
		if _, err := k.Sync(ctx, src, findTable(t, d, "orders"), &sink); err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, r := range sink.rows {
			keys = append(keys, fmt.Sprintf("%v/%v/%v", r["region"], r["id"], r["total"]))
		}
		if !slices.Equal(keys, []string{"eu/1/1.00", "eu/2/2.00", "us/1/3.00", "us/2/4.00", "us/10/5.00"}) {
			t.Fatalf("rows = %v", keys)
		}
		sink = rowSink{}
		if _, err := k.Sync(ctx, src, findTable(t, d, "customers"), &sink); err != nil {
			t.Fatal(err)
		}
		first, _ := json.Marshal(sink.rows[0])
		for _, want := range []string{`"balance":"10.50"`, `"vip":true`, `"score":"NaN"`, `"joined":"2026-01-02"`,
			`"seen":"2026-01-02T03:04:05.123456"`, `"paid":"2026-01-02T01:04:05Z"`, `"id":1`} {
			if !strings.Contains(string(first), want) {
				t.Fatalf("row %s lacks %s", first, want)
			}
		}
		if len(sink.rows) != 3 {
			t.Fatalf("rows = %d", len(sink.rows))
		}
	})
	t.Run("reads a keyless table whole", func(t *testing.T) {
		var sink rowSink
		if _, err := k.Sync(ctx, src, findTable(t, d, "notes"), &sink); err != nil || len(sink.rows) != 3 {
			t.Fatalf("rows = %v, %v", sink.rows, err)
		}
	})
	t.Run("reads the rows whose key holds a null last, once each", func(t *testing.T) {
		// Redshift doesn't enforce a key: a nullable key column may hold nulls.
		notes := Table{Name: "notes", PrimaryKey: []string{"body"}, Columns: []Column{{Name: "body", Type: "text", Nullable: true}}}
		seedPostgresDatabase(t, src, "INSERT INTO sales.notes VALUES (NULL), (NULL)")
		var sink rowSink
		if _, err := k.Sync(ctx, src, notes, &sink); err != nil {
			t.Fatal(err)
		}
		var bodies []string
		for _, r := range sink.rows {
			bodies = append(bodies, fmt.Sprint(r["body"]))
		}
		if !slices.Equal(bodies, []string{"one", "three", "two", "<nil>", "<nil>"}) {
			t.Fatalf("bodies = %v", bodies)
		}
	})
	t.Run("refuses a key type it can't cast to", func(t *testing.T) {
		bad := Table{Name: "notes", PrimaryKey: []string{"body"}, Columns: []Column{{Name: "body", Type: "text); DROP TABLE x; --"}}}
		if _, err := k.Sync(ctx, src, bad, &rowSink{}); err == nil || !strings.Contains(err.Error(), "can't cast to") {
			t.Fatal(err)
		}
	})
	t.Run("fails a table the user may not read, never reading it as empty", func(t *testing.T) {
		reader := redshiftSource(t, k, settings, map[string]any{"password": map[string]any{"user": "redshift_reader"}}, "reader-pw")
		var sink rowSink
		_, err := k.Sync(ctx, reader, Table{Name: "secrets", PrimaryKey: []string{"id"}, Columns: []Column{{Name: "id", Type: "integer"}}}, &sink)
		var r *RefusedError
		if !errors.As(err, &r) || !strings.Contains(r.Message, "may not read schema sales") || len(sink.rows) != 0 {
			t.Fatal(err)
		}
	})
}

// seedPostgresDatabase runs statements in the fixture's database as helix.
func seedPostgresDatabase(t *testing.T, src Source, statements string) {
	t.Helper()
	s, _ := decodeRedshiftSettings(src.Settings)
	conn, err := pgx.Connect(context.Background(), fmt.Sprintf("postgres://helix:helix@%s:%d/%s?sslmode=disable", testPostgresHost, testPostgresPort, s.Database))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), statements); err != nil {
		t.Fatal(err)
	}
}

// redshiftChanges records a change read.
type redshiftChanges struct {
	noDocuments
	upserts map[string][]map[string]any
	resets  map[string]string
}

func newRedshiftChanges() *redshiftChanges {
	return &redshiftChanges{upserts: map[string][]map[string]any{}, resets: map[string]string{}}
}

func (c *redshiftChanges) Upsert(table string, row map[string]any) error {
	c.upserts[table] = append(c.upserts[table], row)
	return nil
}

func (c *redshiftChanges) UpsertJSON(table string, row []byte) error {
	var m map[string]any
	if err := json.Unmarshal(row, &m); err != nil {
		return err
	}
	return c.Upsert(table, m)
}
func (c *redshiftChanges) Delete(string, map[string]any) error   { return nil }
func (c *redshiftChanges) DeleteWhere(string, string, any) error { return nil }
func (c *redshiftChanges) Reset(table, reason string)            { c.resets[table] = reason }
func (c *redshiftChanges) ids(table, column string) []string {
	var out []string
	for _, r := range c.upserts[table] {
		out = append(out, fmt.Sprint(r[column]))
	}
	slices.Sort(out)
	return out
}

func TestRedshiftChanges(t *testing.T) {
	k, settings := redshiftFixture(t, redshiftSeed+`
CREATE TABLE events (id INT PRIMARY KEY, day DATE, at TIMESTAMPTZ);
INSERT INTO events VALUES (1, '2020-01-01', '2020-01-01 00:00:00+00');`)
	ctx := context.Background()
	src := redshiftSource(t, k, settings, map[string]any{"tables": []string{"customers", "orders", "events", "notes"},
		"cursor_columns": map[string]string{"customers": "updated_at", "orders": "id", "events": "day"}}, "helix")
	if k.Capture(src, "customers") != CaptureCursor || k.Capture(src, "notes") != CaptureFull {
		t.Fatal("capture")
	}
	pro := src
	pro.Captures = []Capture{CaptureFull}
	if k.Capture(pro, "customers") != CaptureFull {
		t.Fatal("a plan without cursors follows a table")
	}
	d, err := k.Discover(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	start, err := k.Start(ctx, src, d.Tables)
	if err != nil {
		t.Fatal(err)
	}
	var cursor redshiftCursors
	if err := json.Unmarshal(start.Cursor, &cursor); err != nil || cursor.Tables["orders"].After != "10" || !redshiftTimeRE.MatchString(cursor.Tables["customers"].After) {
		t.Fatalf("start = %s, %v", start.Cursor, err)
	}

	// Rows written after the start: an update past the time bound, a new
	// order past the highest id, an event on today's date.
	seedPostgresDatabase(t, src, `UPDATE sales.customers SET email = 'new@example.com', updated_at = now() AT TIME ZONE 'UTC' WHERE id = 2;
INSERT INTO sales.orders VALUES ('eu', 11, 1, 9.00);
INSERT INTO sales.events VALUES (2, (now() AT TIME ZONE 'UTC')::date, now());`)
	w := newRedshiftChanges()
	next, err := k.Changes(ctx, src, d.Tables, start.Cursor, w)
	if err != nil {
		t.Fatal(err)
	}
	// The seed's customers were written at its now(), within the overlap,
	// so they are read again; a row read twice changes nothing.
	if ids := w.ids("orders", "id"); !slices.Equal(ids, []string{"11"}) {
		t.Fatalf("orders = %v", ids)
	}
	if ids := w.ids("events", "id"); !slices.Equal(ids, []string{"2"}) {
		t.Fatalf("events = %v", ids)
	}
	if !slices.Contains(w.ids("customers", "email"), "new@example.com") {
		t.Fatalf("customers = %v", w.upserts["customers"])
	}
	if len(w.resets) != 0 || w.upserts["notes"] != nil {
		t.Fatalf("resets = %v, notes = %v", w.resets, w.upserts["notes"])
	}
	if err := json.Unmarshal(next, &cursor); err != nil || cursor.Tables["orders"].After != "11" {
		t.Fatalf("next = %s", next)
	}

	// A table the sync then reads in full is asked nothing, and its next read
	// starts where this one's does.
	var full redshiftCursors
	if err := json.Unmarshal([]byte(nextReadInFull(t, k, src, slices.DeleteFunc(slices.Clone(d.Tables), func(t Table) bool { return t.Name == "notes" }), start.Cursor)), &full); err != nil ||
		full.Tables["orders"] != cursor.Tables["orders"] || len(full.Tables) != 3 {
		t.Fatalf("read in full: next = %+v, %v", full, err)
	}

	t.Run("reads a table new to the cursor, or whose column changed, in full", func(t *testing.T) {
		var stale redshiftCursors
		_ = json.Unmarshal(next, &stale)
		delete(stale.Tables, "orders")
		c := stale.Tables["events"]
		c.Column = "at"
		stale.Tables["events"] = c
		raw, _ := json.Marshal(stale)
		w := newRedshiftChanges()
		if _, err := k.Changes(ctx, src, d.Tables, raw, w); err != nil {
			t.Fatal(err)
		}
		if w.resets["orders"] != "cursor column changed" || w.resets["events"] != "cursor column changed" || w.upserts["orders"] != nil {
			t.Fatalf("resets = %v", w.resets)
		}
	})
	t.Run("reads a table whose cursor is unreadable in full", func(t *testing.T) {
		var bad redshiftCursors
		_ = json.Unmarshal(next, &bad)
		bad.Tables["orders"] = redshiftColumnCursor{Column: "id", After: "1; DROP TABLE x"}
		bad.Tables["customers"] = redshiftColumnCursor{Column: "updated_at", After: "yesterday"}
		raw, _ := json.Marshal(bad)
		w := newRedshiftChanges()
		if _, err := k.Changes(ctx, src, d.Tables, raw, w); err != nil {
			t.Fatal(err)
		}
		if w.resets["orders"] != "cursor unreadable" || w.resets["customers"] != "cursor unreadable" {
			t.Fatalf("resets = %v", w.resets)
		}
	})
	t.Run("reads a table without a key in full", func(t *testing.T) {
		keyless := slices.Clone(d.Tables)
		for i := range keyless {
			if keyless[i].Name == "orders" {
				keyless[i].PrimaryKey = nil
			}
		}
		w := newRedshiftChanges()
		if _, err := k.Changes(ctx, src, keyless, next, w); err != nil || w.resets["orders"] != "no primary key" {
			t.Fatalf("resets = %v, %v", w.resets, err)
		}
	})
	t.Run("expires a cursor it can't read", func(t *testing.T) {
		if _, err := k.Changes(ctx, src, d.Tables, json.RawMessage(`[`), newRedshiftChanges()); !errors.Is(err, ErrCursorExpired) {
			t.Fatal(err)
		}
	})
}
