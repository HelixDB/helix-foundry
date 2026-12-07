package connector

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"
)

func sapHanaPrepare(t *testing.T, settings string, secret string) (SAPHanaSettings, error) {
	t.Helper()
	raw, err := (&sapHanaKind{}).Prepare(Source{Settings: json.RawMessage(settings), Secret: secret})
	if err != nil {
		return SAPHanaSettings{}, err
	}
	var s SAPHanaSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s, nil
}

func testCAPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: time.Now(),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// Prepare takes SAP HANA Cloud Central's SQL endpoint as the host, gives
// SAP HANA Cloud's port by default, folds names as SAP HANA does and drops
// blank cursor columns.
func TestSAPHanaPrepare(t *testing.T) {
	s, err := sapHanaPrepare(t, `{"host":" abc-123.hana.prod-eu10.hanacloud.ondemand.com:443 ","user":" foundry ",
		"schemas":["sales"," sales ","\"Mixed\"",""],"tables":["sales.orders","\"Mixed\".\"Items\"","sales.orders"],
		"cursor_columns":{"sales.orders":"updated_at"," ":"x","SALES.ORDERS ":""}}`, "pw")
	if err != nil {
		t.Fatal(err)
	}
	want := SAPHanaSettings{Host: "abc-123.hana.prod-eu10.hanacloud.ondemand.com", Port: 443, User: "foundry", Schemas: []string{"SALES", "Mixed"},
		Tables: []string{"SALES.ORDERS", "Mixed.Items"}, CursorColumns: map[string]string{"SALES.ORDERS": "UPDATED_AT"}}
	if fmt.Sprint(s) != fmt.Sprint(want) {
		t.Fatalf("settings = %+v, want %+v", s, want)
	}
	if s, err := sapHanaPrepare(t, `{"host":"hana.internal.example.com","port":30015,"user":"U","disable_tls":true,"ca":"dropped"}`, "pw"); err != nil ||
		s.Port != 30015 || s.CA != "" || !s.DisableTLS || s.Schemas != nil || s.CursorColumns != nil {
		t.Fatalf("on-premises settings = (%+v, %v)", s, err)
	}
	if s, err := sapHanaPrepare(t, `{"host":"[2001:db8::1]:39041","user":"U"}`, "pw"); err != nil || s.Host != "2001:db8::1" || s.Port != 39041 {
		t.Fatalf("IPv6 endpoint = (%+v, %v)", s, err)
	}
	if s, err := sapHanaPrepare(t, `{"host":"2001:db8::1","user":"U"}`, "pw"); err != nil || s.Host != "2001:db8::1" || s.Port != 443 {
		t.Fatalf("IPv6 host = (%+v, %v)", s, err)
	}
	ca := testCAPEM(t)
	if s, err := sapHanaPrepare(t, mustJSONString(t, map[string]any{"host": "h.example.com", "user": "U", "ca": ca}), "pw"); err != nil || s.CA != ca {
		t.Fatalf("CA settings = (%+v, %v)", s, err)
	}
}

func mustJSONString(t *testing.T, v any) string { return string(mustJSON(t, v)) }

// Every setting a test can't use is refused before anything is dialed,
// worded for the customer.
func TestSAPHanaPrepareRefusals(t *testing.T) {
	for _, c := range []struct{ settings, secret, want string }{
		{`[`, "pw", "malformed"},
		{`{"user":"U"}`, "pw", "enter the SQL endpoint's host"},
		{`{"host":"https://h.example.com","user":"U"}`, "pw", "enter the SQL endpoint's host"},
		{`{"host":"h.example.com:https","user":"U"}`, "pw", "without a scheme or path"},
		{`{"host":"h example.com","user":"U"}`, "pw", "enter the SQL endpoint's host"},
		{`{"host":"user@h.example.com","user":"U"}`, "pw", "enter the SQL endpoint's host"},
		{`{"host":"h.example.com:443","port":30015,"user":"U"}`, "pw", "the host names port 443 but the port is 30015"},
		{`{"host":"h.example.com","user":" "}`, "pw", "enter the database user"},
		{`{"host":"h.example.com","user":"U"}`, "", "enter the database user's password"},
		{`{"host":"h.example.com","port":70000,"user":"U"}`, "pw", "between 1 and 65535"},
		{`{"host":"h.example.com","port":-1,"user":"U"}`, "pw", "between 1 and 65535"},
		{`{"host":"x.hana.prod-us10.hanacloud.ondemand.com","user":"U","disable_tls":true}`, "pw", "SAP HANA Cloud takes TLS connections only"},
		{`{"host":"X.HANA.PROD-US10.HANACLOUD.ONDEMAND.COM","user":"U","disable_tls":true}`, "pw", "SAP HANA Cloud takes TLS connections only"},
		{`{"host":"h.example.com","user":"U","ca":"not a certificate"}`, "pw", "not a PEM certificate"},
		{`{"host":"h.example.com","user":"U","tables":["ORDERS"]}`, "pw", "name table ORDERS as SCHEMA.TABLE"},
		{`{"host":"h.example.com","user":"U","tables":["SALES."]}`, "pw", "name table SALES. as SCHEMA.TABLE"},
		{`{"host":"h.example.com","user":"U","tables":[".ORDERS"]}`, "pw", "as SCHEMA.TABLE"},
		{`{"host":"h.example.com","user":"U","schemas":["HR"],"tables":["SALES.ORDERS"]}`, "pw", "table SALES.ORDERS is in schema SALES, which is not chosen"},
		{`{"host":"h.example.com","user":"U","cursor_columns":{"ORDERS":"ID"}}`, "pw", "name cursor column ID's table ORDERS as SCHEMA.TABLE"},
		{`{"host":"h.example.com","user":"U","tables":["SALES.ORDERS"],"cursor_columns":{"SALES.ITEMS":"ID"}}`, "pw", "names table SALES.ITEMS, which is not chosen"},
	} {
		_, err := sapHanaPrepare(t, c.settings, c.secret)
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, c.want) {
			t.Errorf("Prepare(%s) = %v, want %q", c.settings, err, c.want)
		}
	}
}

// Names fold as SAP HANA reads them typed.
func TestSAPHanaName(t *testing.T) {
	for in, want := range map[string]string{
		"sales": "SALES", `"Sales"`: "Sales", `"a""b"`: `a"b`, "my-schema": "my-schema", "_x#1$": "_X#1$", "1abc": "1abc", `"`: `"`,
	} {
		if got := sapHanaName(in); got != want {
			t.Errorf("sapHanaName(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"sales.orders": "SALES.ORDERS", `"Sales".items`: "Sales.ITEMS", "orders": "orders"} {
		if got := sapHanaTable(in); got != want {
			t.Errorf("sapHanaTable(%q) = %q, want %q", in, got, want)
		}
	}
	if got := sapHanaTableName(`S"Q.T`); got != `"S""Q"."T"` {
		t.Errorf("sapHanaTableName = %s", got)
	}
}

// A password is kept only for the server and trust it was entered for.
func TestSAPHanaTarget(t *testing.T) {
	k := &sapHanaKind{}
	target := func(s string) string {
		got, err := k.Target(json.RawMessage(s))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := target(`{"host":"h.example.com","port":443,"user":"A","schemas":["S"]}`)
	if target(`{"host":"H.Example.com","port":443,"user":"B","schemas":["T"]}`) != base {
		t.Error("the user, schemas or the host's case changed the target")
	}
	for _, other := range []string{
		`{"host":"i.example.com","port":443}`, `{"host":"h.example.com","port":30015}`,
		`{"host":"h.example.com","port":443,"disable_tls":true}`, `{"host":"h.example.com","port":443,"ca":"x"}`,
	} {
		if target(other) == base {
			t.Errorf("%s has the same target", other)
		}
	}
	if _, err := k.Target(json.RawMessage(`[`)); err == nil {
		t.Error("Target read malformed settings")
	}
	if k.Hint("secret") != "password set" || k.Name() != "sap_hana" || k.DisplayName() != "SAP HANA" {
		t.Error("the kind names itself wrongly")
	}
}

// sapHanaError is an error SAP HANA sent, as go-hdb's DBError reads it.
type sapHanaError struct {
	code int
	text string
}

func (e sapHanaError) Error() string { return fmt.Sprintf("SQL Error %d - %s", e.code, e.text) }
func (e sapHanaError) Code() int     { return e.code }

// A refused login is worded by SAP HANA's code; only a rejected or locked
// credential is an AuthError. Nothing echoes the password.
func TestSAPHanaConnectFailure(t *testing.T) {
	for _, c := range []struct {
		err  error
		host string
		auth bool
		want string
	}{
		{sapHanaError{10, "authentication failed"}, "h.example.com", true, "SAP HANA refused the login; check the user and password"},
		{fmt.Errorf("connect: %w", sapHanaError{416, "user is locked"}), "h.example.com", true, "SAP HANA has locked the user"},
		{sapHanaError{414, "user is forced to change password"}, "h.example.com", true, "SAP HANA wants the user's password changed first"},
		{sapHanaError{663, "user not allowed to connect from client"}, "h.example.com", false, "connect restrictions"},
		{sapHanaError{4321, "only secure connections are allowed"}, "h.example.com", false, "choose Require TLS"},
		{sapHanaError{591, "internal error"}, "h.example.com", false, "could not connect; check the host and the tenant database's SQL port"},
		{errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"), "x.hanacloud.ondemand.com", false, "TLS verification failed"},
		{errors.New("read tcp: connection reset by peer"), "x.hana.prod-eu10.hanacloud.ondemand.com", false, "its allowed connections include Helix's outbound address"},
		{errors.New("dial tcp: i/o timeout"), "h.example.com", false, "could not connect; check the host"},
	} {
		err := sapHanaConnectFailure(c.err, c.host)
		var refusedErr *RefusedError
		var authErr *AuthError
		if !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, c.want) || errors.As(err, &authErr) != c.auth {
			t.Errorf("sapHanaConnectFailure(%v) = %v (auth %v), want %q (auth %v)", c.err, err, errors.As(err, &authErr), c.want, c.auth)
		}
		if !errors.Is(err, c.err) {
			t.Errorf("sapHanaConnectFailure(%v) dropped the cause", c.err)
		}
	}
	var invalidErr *InvalidError
	if err := sapHanaConnectFailure(fmt.Errorf("dial: %w", ErrPrivateAddress), "10.0.0.1"); !errors.As(err, &invalidErr) {
		t.Errorf("a private address = %v, want it refused as a setting", err)
	}
}

func TestSAPHanaReadFailure(t *testing.T) {
	for code, want := range map[int]string{
		258: "SAP HANA refused to read S.T: the user lacks a privilege; GRANT SELECT ON SCHEMA",
		259: "SAP HANA has no S.T any more", 362: "SAP HANA has no S.T any more", 1: "could not read S.T from SAP HANA",
	} {
		var refusedErr *RefusedError
		if err := sapHanaReadFailure(sapHanaError{code, "x"}, "S.T"); !errors.As(err, &refusedErr) || !strings.HasPrefix(refusedErr.Message, want) {
			t.Errorf("code %d = %v, want %q", code, err, want)
		}
	}
}

// A private address is refused through the hosted guard before anything
// is sent.
func TestSAPHanaRefusesPrivateHosts(t *testing.T) {
	k := &sapHanaKind{}
	src := Source{Settings: json.RawMessage(`{"host":"127.0.0.1","port":39041,"user":"U","disable_tls":true}`), Secret: "pw"}
	_, err := k.Discover(context.Background(), src)
	var invalidErr *InvalidError
	if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, "not on the public internet") {
		t.Fatalf("Discover = %v, want the private address refused", err)
	}
	if _, err := k.Sync(context.Background(), src, Table{Name: "S.T"}, &mysqlRawRows{}); !errors.As(err, &invalidErr) {
		t.Fatalf("Sync = %v, want the private address refused", err)
	}
	if _, err := k.Start(context.Background(), src, nil); !errors.As(err, &invalidErr) {
		t.Fatalf("Start = %v, want the private address refused", err)
	}
	malformed := Source{Settings: json.RawMessage(`[`)}
	_, discoverErr := k.Discover(context.Background(), malformed)
	_, syncErr := k.Sync(context.Background(), malformed, Table{}, &mysqlRawRows{})
	_, startErr := k.Start(context.Background(), malformed, nil)
	for _, err := range []error{discoverErr, syncErr, startErr} {
		if !errors.As(err, &invalidErr) {
			t.Errorf("malformed settings = %v", err)
		}
	}
}

// sapHanaTestDecimal stands in for go-hdb's decimal.
type sapHanaTestDecimal struct {
	negative    bool
	coefficient int64
	exponent    int32
}

func (d sapHanaTestDecimal) Decompose([]byte) (byte, bool, []byte, int32) {
	return 0, d.negative, big.NewInt(d.coefficient).Bytes(), d.exponent
}

// Each type maps to its JSON value: exact decimals, times without an
// offset, binary as base64, LOBs read whole.
func TestSAPHanaCell(t *testing.T) {
	ts := time.Date(2024, 1, 2, 3, 4, 5, 123456700, time.UTC)
	for _, c := range []struct {
		typ  string
		src  any
		want any
	}{
		{"INTEGER", nil, nil},
		{"BIGINT", int64(math.MaxInt64), int64(math.MaxInt64)},
		{"BOOLEAN", true, true},
		{"NVARCHAR", "s", "s"},
		{"DOUBLE", 1.5, 1.5},
		{"DOUBLE", math.NaN(), "NaN"},
		{"DOUBLE", math.Inf(-1), "-Inf"},
		{"DECIMAL", sapHanaTestDecimal{false, 112500, -4}, "11.2500"},
		{"DECIMAL", sapHanaTestDecimal{true, 15, -8}, "-0.00000015"},
		{"VARCHAR", []byte("plain"), "plain"},
		{"ALPHANUM", []byte("AB12"), "AB12"},
		{"VARBINARY", []byte{1, 2, 0xff}, "AQL/"},
		{"BINARY", []byte{}, ""},
		{"DATE", ts, "2024-01-02"},
		{"DAYDATE", ts, "2024-01-02"},
		{"TIME", ts, "03:04:05"},
		{"SECONDDATE", ts, "2024-01-02T03:04:05"},
		{"TIMESTAMP", ts, "2024-01-02T03:04:05.1234567"},
		{"LONGDATE", ts.Truncate(time.Second), "2024-01-02T03:04:05"},
		{"NCLOB", strings.NewReader("lob ☃"), "lob ☃"},
		{"BLOB", strings.NewReader("\xde\xad"), "3q0="},
	} {
		cell := sapHanaCell{typ: c.typ, value: "stale"}
		if err := cell.Scan(c.src); err != nil || fmt.Sprint(cell.value) != fmt.Sprint(c.want) || fmt.Sprintf("%T", cell.value) != fmt.Sprintf("%T", c.want) {
			t.Errorf("%s %v = (%#v, %v), want %#v", c.typ, c.src, cell.value, err, c.want)
		}
	}
	cell := sapHanaCell{typ: "UNKNOWN"}
	if err := cell.Scan(struct{}{}); err == nil || !strings.Contains(err.Error(), "read a UNKNOWN value") {
		t.Errorf("an unknown value = %v", err)
	}
}

func TestDecimalDigits(t *testing.T) {
	for _, c := range []struct {
		form        byte
		negative    bool
		coefficient int64
		exponent    int32
		want        string
	}{
		{0, false, 1125, -4, "0.1125"},
		{0, false, 12, 2, "1200"},
		{0, false, 7, 0, "7"},
		{0, true, 125, -4, "-0.0125"},
		{0, false, 0, -2, "0.00"},
		{0, true, 0, -2, "0.00"},
		{0, false, 0, 0, "0"},
		{0, true, 123, -1, "-12.3"},
		{1, false, 0, 0, "Infinity"},
		{1, true, 0, 0, "-Infinity"},
		{2, false, 0, 0, "NaN"},
	} {
		if got := decimalDigits(c.form, c.negative, big.NewInt(c.coefficient).Bytes(), c.exponent); got != c.want {
			t.Errorf("decimalDigits(%d, %v, %d, %d) = %s, want %s", c.form, c.negative, c.coefficient, c.exponent, got, c.want)
		}
	}
	huge, _ := new(big.Int).SetString("12345678901234567890123456789012345678", 10)
	if got := decimalDigits(0, true, huge.Bytes(), -10); got != "-1234567890123456789012345678.9012345678" {
		t.Errorf("38 digits = %s", got)
	}
}

// A spatial column reads as its well-known text; every name is quoted.
func TestSAPHanaSelectList(t *testing.T) {
	table := Table{Name: "S.T", Columns: []Column{{Name: "ID", Type: "INTEGER"}, {Name: `odd "name"`, Type: "NVARCHAR"},
		{Name: "GEO", Type: "ST_GEOMETRY"}, {Name: "PT", Type: "ST_POINT"}}}
	if got := sapHanaSelectList(table); got != `"ID", "odd ""name""", "GEO".ST_AsWKT() AS "GEO", "PT".ST_AsWKT() AS "PT"` {
		t.Errorf("select list %s", got)
	}
	if got := sapHanaSelectList(Table{Name: "S.T"}); got != "*" {
		t.Errorf("select list of no columns %s", got)
	}
}

// With no schemas the catalog reads every schema but SAP's own; with some,
// exactly those, bound.
func TestSAPHanaScope(t *testing.T) {
	if where, args := sapHanaScope(nil); args != nil || !strings.Contains(where, `SCHEMA_NAME NOT LIKE '\_SYS%' ESCAPE '\'`) ||
		!strings.Contains(where, "SCHEMA_OWNER <> 'SYS'") {
		t.Errorf("every schema = %s, %v", where, args)
	}
	if where, args := sapHanaScope([]string{"A", "B"}); where != "SCHEMA_NAME IN (?, ?)" || !slices.Equal(args, []any{"A", "B"}) {
		t.Errorf("two schemas = %s, %v", where, args)
	}
}
