package connector

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	goora "github.com/sijms/go-ora/v2"
	"github.com/sijms/go-ora/v2/network"
)

func oracleSource(settings map[string]any, secret string) Source {
	raw, _ := json.Marshal(settings)
	return Source{Settings: raw, Secret: secret}
}

func prepareOracle(t *testing.T, settings map[string]any) OracleSettings {
	t.Helper()
	raw, err := (&oracleKind{}).Prepare(oracleSource(settings, "pw"))
	if err != nil {
		t.Fatalf("Prepare(%v): %v", settings, err)
	}
	var s OracleSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Prepare trims, defaults the port, folds names as Oracle stores them and
// keeps a certificate's settings only under TLS.
func TestOraclePrepare(t *testing.T) {
	s := prepareOracle(t, map[string]any{
		"host": " db.example.com ", "service_name": " FREEPDB1 ", "user": " foundry ",
		"schemas": []string{"sales", " sales ", `"Mixed"`, ""}, "tables": []string{"sales.orders", `"Mixed"."Line Items"`},
		"cursor_columns": map[string]string{"sales.orders": "updated_at", " ": "x"}, "server_cert_dn": " CN=db ",
	})
	want := OracleSettings{Host: "db.example.com", Port: 1521, ServiceName: "FREEPDB1", User: "foundry",
		Schemas: []string{"SALES", "Mixed"}, Tables: []string{"SALES.ORDERS", "Mixed.Line Items"},
		CursorColumns: map[string]string{"SALES.ORDERS": "UPDATED_AT"}, ServerCertDN: "CN=db"}
	if got, _ := json.Marshal(s); string(got) != string(must(json.Marshal(want))) {
		t.Fatalf("settings = %s", got)
	}
	off := prepareOracle(t, map[string]any{"host": "2001:db8::1", "port": 2484, "service_name": "x.adb.oraclecloud.com", "user": "u",
		"disable_tls": true, "ca": "not read", "server_cert_dn": "not read"})
	if off.CA != "" || off.ServerCertDN != "" || off.Port != 2484 {
		t.Fatalf("no TLS kept a certificate's settings: %+v", off)
	}

	base := map[string]any{"host": "db.example.com", "service_name": "FREEPDB1", "user": "foundry"}
	with := func(key string, v any) map[string]any {
		m := map[string]any{}
		for k, x := range base {
			m[k] = x
		}
		m[key] = v
		return m
	}
	for _, c := range []struct {
		settings map[string]any
		secret   string
		want     string
	}{
		{with("host", ""), "pw", "host name or IP address"},
		{with("host", "db.example.com:1521"), "pw", "its port has a field of its own"},
		{with("host", "(ADDRESS=(HOST=x))"), "pw", "host name or IP address"},
		{with("host", "db example.com"), "pw", "host name or IP address"},
		{with("service_name", " "), "pw", "service name, such as FREEPDB1"},
		{with("service_name", "db:1521/FREEPDB1"), "pw", "not a connect descriptor"},
		{with("service_name", "X)(HOST=evil"), "pw", "not a connect descriptor"},
		{with("user", ""), "pw", "enter the database user"},
		{with("user", "sys"), "pw", "not SYS"},
		{with("user", `"SYS"`), "pw", "not SYS"},
		{base, "", "enter the database password"},
		{with("port", 70000), "pw", "between 1 and 65535"},
		{with("port", -1), "pw", "between 1 and 65535"},
		{with("ca", "-----BEGIN CERTIFICATE-----\nnope\n-----END CERTIFICATE-----"), "pw", "not a PEM certificate"},
		{with("server_cert_dn", "db.example.com"), "pw", "CN=…,O=…"},
		{with("tables", []string{"ORDERS"}), "pw", "name table ORDERS as SCHEMA.TABLE"},
		{with("tables", []string{"SALES."}), "pw", "as SCHEMA.TABLE"},
		{with("cursor_columns", map[string]string{"ORDERS": "ID"}), "pw", "as SCHEMA.TABLE"},
		{map[string]any{"host": "h", "service_name": "s", "user": "u", "schemas": []string{"HR"}, "tables": []string{"SALES.ORDERS"}}, "pw", "not chosen"},
		{map[string]any{"host": "h", "service_name": "s", "user": "u", "tables": []string{"SALES.ORDERS"}, "cursor_columns": map[string]string{"SALES.ITEMS": "ID"}}, "pw", "not chosen"},
	} {
		_, err := (&oracleKind{}).Prepare(oracleSource(c.settings, c.secret))
		var inv *InvalidError
		if !errors.As(err, &inv) || !strings.Contains(inv.Message, c.want) {
			t.Errorf("Prepare(%v) = %v, want %q", c.settings, err, c.want)
		}
	}
	if _, err := (&oracleKind{}).Prepare(Source{Settings: json.RawMessage(`[]`), Secret: "pw"}); err == nil {
		t.Fatal("Prepare took settings that aren't an object")
	}
}

func TestOracleNames(t *testing.T) {
	for in, want := range map[string]string{
		"sales": "SALES", `"Sales"`: "Sales", "my table": "my table", "a$b#c": "A$B#C", "1abc": "1abc", `"`: `"`, `""`: "",
	} {
		if got := oracleName(in); got != want {
			t.Errorf("oracleName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := oracleTable(`sales."Order Lines"`); got != "SALES.Order Lines" {
		t.Errorf("oracleTable = %q", got)
	}
	if got := oracleTable("orders"); got != "orders" {
		t.Errorf("oracleTable kept no dot as %q", got)
	}
	if got := oracleTableName(`SALES.Or"ders`); got != `"SALES"."Or""ders"` {
		t.Errorf("oracleTableName = %s", got)
	}
}

// A password is kept only for the same server, port, TLS and trust.
func TestOracleTarget(t *testing.T) {
	k := &oracleKind{}
	target := func(s OracleSettings) string {
		raw, _ := json.Marshal(s)
		got, err := k.Target(raw)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := OracleSettings{Host: "db", Port: 1521, ServiceName: "A", User: "u", Schemas: []string{"X"}}
	same := base
	same.ServiceName, same.User, same.Schemas = "B", "v", nil
	if target(base) != target(same) {
		t.Fatal("the service, user or scope changed the target")
	}
	for _, change := range []func(*OracleSettings){
		func(s *OracleSettings) { s.Host = "other" },
		func(s *OracleSettings) { s.Port = 2484 },
		func(s *OracleSettings) { s.DisableTLS = true },
		func(s *OracleSettings) { s.CA = "pem" },
		func(s *OracleSettings) { s.ServerCertDN = "CN=x" },
	} {
		other := base
		change(&other)
		if target(other) == target(base) {
			t.Errorf("%+v has the target of %+v", other, base)
		}
	}
	if _, err := k.Target(json.RawMessage(`nope`)); err == nil {
		t.Fatal("Target read malformed settings")
	}
	if k.Hint("anything") != "password set" {
		t.Fatal("the hint shows the password")
	}
}

// go-ora reads back the URL's user, password, service and options exactly,
// whatever the password holds.
func TestOracleURL(t *testing.T) {
	password := `p@ss:w/rd?&=%#"' x`
	s := OracleSettings{Host: "2001:db8::1", Port: 2484, ServiceName: "x_low.adb.oraclecloud.com", User: "foundry"}
	cfg, err := goora.ParseConfig(oracleURL(s, password, 20))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UserID != "foundry" || cfg.Password != password || cfg.ServiceName != s.ServiceName || !cfg.SSL ||
		cfg.PrefetchRows != 20 || len(cfg.Servers) != 1 || cfg.Servers[0].Addr != "2001:db8::1" || cfg.Servers[0].Port != 2484 {
		t.Fatalf("config = %+v", cfg)
	}
	if cfg.EncServiceLevel != 0 || cfg.IntServiceLevel != 0 {
		t.Fatalf("TLS asks for network encryption too: %+v", cfg)
	}
	// Without TLS, Native Network Encryption and its checksums are requested
	// (go-ora's level 2).
	s.DisableTLS = true
	if cfg, err := goora.ParseConfig(oracleURL(s, password, 1000)); err != nil || cfg.SSL || cfg.EncServiceLevel != 2 || cfg.IntServiceLevel != 2 {
		t.Fatalf("no TLS = (%+v, %v)", cfg, err)
	}
}

// testCert is a CA and a leaf it signed for subject, with no host name.
func testCert(t *testing.T, subject pkix.Name) (ca *x509.Certificate, caPEM string, leaf *x509.Certificate) {
	t.Helper()
	key := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	caKey, leafKey := key(), key()
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"}, IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ = x509.ParseCertificate(caDER)
	leafTemplate := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: subject, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ = x509.ParseCertificate(leafDER)
	return ca, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})), leaf
}

// TCPS verifies the chain, then the host name or, given one, the DN.
func TestOracleTLS(t *testing.T) {
	if (OracleSettings{DisableTLS: true}).tlsConfig() != nil {
		t.Fatal("no TLS has a TLS configuration")
	}
	plain := OracleSettings{Host: "db"}.tlsConfig()
	if plain.InsecureSkipVerify || plain.RootCAs != nil || plain.VerifyConnection != nil || plain.MinVersion != tls.VersionTLS12 {
		t.Fatalf("host name check = %+v", plain)
	}
	subject := pkix.Name{CommonName: "db.example.com", Organization: []string{"Acme, Inc."}, Country: []string{"US"}}
	ca, caPEM, leaf := testCert(t, subject)
	byDN := OracleSettings{Host: "10.0.0.1", CA: caPEM, ServerCertDN: `c=us, CN=DB.example.com, O=Acme\, Inc.`}.tlsConfig()
	if !byDN.InsecureSkipVerify || byDN.RootCAs == nil || byDN.VerifyConnection == nil {
		t.Fatalf("DN check = %+v", byDN)
	}
	if err := byDN.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}); err != nil {
		t.Fatalf("the CA's certificate for the DN was refused: %v", err)
	}
	wrong := OracleSettings{CA: caPEM, ServerCertDN: "CN=db.example.com,O=Acme\\, Inc."}.tlsConfig()
	var mismatch *dnMismatchError
	if err := wrong.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}); !errors.As(err, &mismatch) {
		t.Fatal("a DN missing the certificate's C was taken")
	}
	untrusted := OracleSettings{ServerCertDN: "CN=db.example.com,O=Acme\\, Inc.,C=US"}.tlsConfig()
	if err := untrusted.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}); err == nil {
		t.Fatal("a certificate no root signed was taken")
	}
	if err := byDN.VerifyConnection(tls.ConnectionState{}); err == nil {
		t.Fatal("a server without a certificate was taken")
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	want, _ := parseDN("CN=db.example.com,O=Acme\\, Inc.,C=US")
	if err := verifyByDN([]*x509.Certificate{leaf, ca}, pool, want); err != nil {
		t.Fatalf("a chain with its CA was refused: %v", err)
	}
}

func TestParseDN(t *testing.T) {
	got, err := parseDN(` CN = db.example.com ; o=Acme\, Inc.,OU=a\\b `)
	if err != nil || !slices.Equal(got, []dnAttribute{{"CN", "db.example.com"}, {"O", "Acme, Inc."}, {"OU", `a\b`}}) {
		t.Fatalf("parseDN = (%v, %v)", got, err)
	}
	for _, bad := range []string{"", "CN", "CN=", "=x", "CN=x,", `CN=x\`, "CN=x,,O=y"} {
		if _, err := parseDN(bad); err == nil {
			t.Errorf("parseDN(%q) took it", bad)
		}
	}
	a, _ := parseDN("CN=x,O=y")
	b, _ := parseDN("o=Y,cn=X")
	c, _ := parseDN("CN=x")
	if !sameDN(a, b) || sameDN(a, c) {
		t.Fatal("sameDN compares in order, or by a subset")
	}
}

func TestOracleTypes(t *testing.T) {
	type want struct {
		t   oracleType
		lob bool
	}
	for typ, w := range map[string]want{
		"VARCHAR2": {oracleText, false}, "NVARCHAR2": {oracleText, false}, "CHAR": {oracleText, false}, "NCHAR": {oracleText, false},
		"CLOB": {oracleText, true}, "NCLOB": {oracleText, true}, "LONG": {oracleText, true},
		"RAW": {oracleBinary, false}, "BLOB": {oracleBinary, true}, "LONG RAW": {oracleBinary, true},
		"NUMBER": {oracleNumber, false}, "NUMBER(10,0)": {oracleNumber, false}, "NUMBER(*,0)": {oracleNumber, false},
		"NUMBER(5,-2)": {oracleNumber, false}, "NUMBER(12,2)": {oracleDecimal, false}, "NUMBER(*,2)": {oracleDecimal, false},
		"FLOAT(126)": {oracleNumber, false}, "BINARY_FLOAT": {oracleBinaryFloat, false}, "BINARY_DOUBLE": {oracleBinaryFloat, false},
		"DATE": {oracleDate, false}, "TIMESTAMP(6)": {oracleTimestamp, false}, "TIMESTAMP(0)": {oracleTimestamp, false},
		"TIMESTAMP(6) WITH TIME ZONE": {oracleTimestampTZ, false}, "TIMESTAMP(9) WITH LOCAL TIME ZONE": {oracleTimestampLTZ, false},
		"INTERVAL YEAR(2) TO MONTH": {oracleIntervalYM, false}, "INTERVAL DAY(2) TO SECOND(6)": {oracleIntervalDS, false},
		"ROWID": {oracleRowID, false}, "UROWID": {oracleRowID, false}, "JSON": {oracleJSON, true}, "VECTOR": {oracleJSON, true},
		"XMLTYPE": {oracleXML, true}, "BOOLEAN": {oracleBoolean, false},
		"BFILE": {oracleUnsupported, false}, "MDSYS.SDO_GEOMETRY": {oracleUnsupported, false}, "APP.ADDRESS_T": {oracleUnsupported, false},
		"NUMBER(10)": {oracleUnsupported, false}, "TIMESTAMP(10)": {oracleUnsupported, false},
	} {
		if got, lob := oracleTypeOf(typ); got != w.t || lob != w.lob {
			t.Errorf("oracleTypeOf(%q) = (%v, %v), want %+v", typ, got, lob, w)
		}
	}
	n := func(v int64) sql.NullInt64 { return sql.NullInt64{Int64: v, Valid: true} }
	none := sql.NullInt64{}
	for _, c := range []struct {
		dataType        string
		precision, scal sql.NullInt64
		owner, want     string
	}{
		{"NUMBER", n(10), n(0), "", "NUMBER(10,0)"},
		{"NUMBER", none, n(0), "", "NUMBER(*,0)"},
		{"NUMBER", none, none, "", "NUMBER"},
		{"NUMBER", n(12), n(2), "", "NUMBER(12,2)"},
		{"FLOAT", n(126), none, "", "FLOAT(126)"},
		{"TIMESTAMP(6)", none, n(6), "", "TIMESTAMP(6)"},
		{"XMLTYPE", none, none, "PUBLIC", "XMLTYPE"},
		{"XMLTYPE", none, none, "SYS", "XMLTYPE"},
		{"XMLTYPE", none, none, "APP", "APP.XMLTYPE"},
		{"SDO_GEOMETRY", none, none, "MDSYS", "MDSYS.SDO_GEOMETRY"},
	} {
		if got := oracleColumnType(c.dataType, c.precision, c.scal, c.owner); got != c.want {
			t.Errorf("oracleColumnType(%s, %v, %v, %s) = %s, want %s", c.dataType, c.precision, c.scal, c.owner, got, c.want)
		}
	}
	if prefetchFor(Table{Columns: []Column{{Name: "A", Type: "NUMBER"}, {Name: "B", Type: "VARCHAR2"}}}) != oraclePrefetch ||
		prefetchFor(Table{Columns: []Column{{Name: "A", Type: "NUMBER"}, {Name: "B", Type: "CLOB"}}}) != oracleLOBPrefetch {
		t.Fatal("prefetch doesn't follow LOB columns")
	}
}

// Each column is selected as oracleValue reads it.
func TestOracleSelect(t *testing.T) {
	columns := []Column{{"ID", "NUMBER(10,0)", false, nil}, {"TZ", "TIMESTAMP(6) WITH TIME ZONE", true, nil},
		{"LTZ", "TIMESTAMP(6) WITH LOCAL TIME ZONE", true, nil}, {"YM", "INTERVAL YEAR(2) TO MONTH", true, nil},
		{"DS", "INTERVAL DAY(2) TO SECOND(6)", true, nil}, {"RID", "UROWID", true, nil}, {"J", "JSON", true, nil}, {"V", "VECTOR", true, nil},
		{"X", "XMLTYPE", true, nil}, {`Odd"Name`, "VARCHAR2", true, nil}}
	got, err := oracleSelect(Table{Name: "SALES.ORDERS", Columns: columns})
	want := `SELECT t."ID" AS "ID", ` +
		`TO_CHAR(t."TZ", 'YYYY-MM-DD"T"HH24:MI:SS.FF9TZH:TZM') AS "TZ", ` +
		`TO_CHAR(CAST(t."LTZ" AS TIMESTAMP WITH TIME ZONE), 'YYYY-MM-DD"T"HH24:MI:SS.FF9TZH:TZM') AS "LTZ", ` +
		`TO_CHAR(t."YM") AS "YM", TO_CHAR(t."DS") AS "DS", CAST(t."RID" AS VARCHAR2(4000)) AS "RID", ` +
		`JSON_SERIALIZE(t."J" RETURNING CLOB) AS "J", FROM_VECTOR(t."V" RETURNING CLOB) AS "V", ` +
		`XMLSERIALIZE(CONTENT t."X" AS CLOB) AS "X", t."Odd""Name" AS "Odd""Name" FROM "SALES"."ORDERS" t`
	if err != nil || got != want {
		t.Fatalf("oracleSelect =\n%s\nwant\n%s (%v)", got, want, err)
	}
	if _, err := oracleSelect(Table{Name: "S.T"}); err == nil {
		t.Fatal("selected a table without columns")
	}
	if _, err := oracleSelect(Table{Name: "S.T", Columns: []Column{{Name: "G", Type: "MDSYS.SDO_GEOMETRY"}}}); err == nil {
		t.Fatal("selected a column of a type it can't read")
	}
}

func TestOracleValue(t *testing.T) {
	at := time.Date(2024, 1, 2, 3, 4, 5, 123456000, time.UTC)
	for _, c := range []struct {
		t    oracleType
		in   any
		want string
	}{
		{oracleText, nil, `null`},
		{oracleText, "héllo ☃", `"héllo ☃"`},
		{oracleText, []byte("clob"), `"clob"`},
		{oracleRowID, "AAASAAAAYAAAAANAAA", `"AAASAAAAYAAAAANAAA"`},
		{oracleXML, "<a/>\n", `"\u003ca/\u003e\n"`},
		{oracleNumber, "12345678901234567890123456789012345678", `12345678901234567890123456789012345678`},
		{oracleNumber, ".5", `0.5`},
		{oracleNumber, "-.25", `-0.25`},
		{oracleNumber, "~", `"~"`},
		{oracleDecimal, "1234567890.12", `"1234567890.12"`},
		{oracleDecimal, "-.25", `"-0.25"`},
		{oracleBinaryFloat, float32(1.5), `1.5`},
		{oracleBinaryFloat, float32(0.1), `0.1`},
		{oracleBinaryFloat, 2.25, `2.25`},
		{oracleBinaryFloat, math.NaN(), `"NaN"`},
		{oracleBinaryFloat, float32(math.Inf(-1)), `"-Inf"`},
		{oracleDate, at, `"2024-01-02T03:04:05"`},
		{oracleTimestamp, at, `"2024-01-02T03:04:05.123456"`},
		{oracleTimestamp, at.Truncate(time.Second), `"2024-01-02T03:04:05"`},
		{oracleTimestampTZ, "2024-01-02T03:04:05.123456000+05:30", `"2024-01-02T03:04:05.123456+05:30"`},
		{oracleTimestampTZ, "2024-06-01T00:00:00.000000000+00:00", `"2024-06-01T00:00:00Z"`},
		{oracleTimestampLTZ, "2024-01-02T08:04:05.500000000+05:00", `"2024-01-02T03:04:05.5Z"`},
		{oracleIntervalYM, "+02-03", `"P2Y3M"`},
		{oracleIntervalDS, "+01 02:03:04.500000", `"P1DT2H3M4.5S"`},
		{oracleBinary, []byte{1, 2, 255}, `"AQL/"`},
		{oracleBinary, []byte{}, `""`},
		{oracleJSON, `{"a":[1,2]}`, `{"a":[1,2]}`},
		{oracleJSON, []byte(`[1.0E+000,2.0E+000]`), `[1.0E+000,2.0E+000]`},
		{oracleJSON, "not json", `"not json"`},
		{oracleBoolean, "1", `true`},
		{oracleBoolean, "0", `false`},
		{oracleBoolean, true, `true`},
	} {
		v, err := oracleValue(c.t, c.in)
		if err != nil {
			t.Errorf("oracleValue(%v, %#v): %v", c.t, c.in, err)
			continue
		}
		if got := string(must(json.Marshal(v))); got != c.want {
			t.Errorf("oracleValue(%v, %#v) = %s, want %s", c.t, c.in, got, c.want)
		}
	}
	for _, c := range []struct {
		t  oracleType
		in any
	}{
		{oracleText, 1}, {oracleNumber, 1.5}, {oracleBinaryFloat, "1"}, {oracleDate, "2024"}, {oracleTimestampTZ, at},
		{oracleTimestampTZ, "2024-01-02"}, {oracleIntervalYM, 3}, {oracleIntervalDS, "3 days"}, {oracleBinary, "AQ=="},
		{oracleJSON, 1}, {oracleBoolean, "2"}, {oracleUnsupported, "x"},
	} {
		if _, err := oracleValue(c.t, c.in); err == nil {
			t.Errorf("oracleValue(%v, %#v) took it", c.t, c.in)
		}
	}
}

func TestOracleDuration(t *testing.T) {
	for in, want := range map[string]string{
		"+02-03": "P2Y3M", "+000000002-00": "P2Y", "+00-07": "P7M", "+00-00": "P0M", "-01-06": "-P1Y6M", "-00-00": "P0M",
		"+01 02:03:04.500000": "P1DT2H3M4.5S", "+00 00:00:00.000000": "PT0S", "-00 00:00:01.000000": "-PT1S",
		"+03 00:00:00": "P3D", "+00 00:05:00.000000000": "PT5M", "+000000010 12:00:00.000001": "P10DT12H0.000001S",
	} {
		if got, err := oracleDuration(in); err != nil || got != want {
			t.Errorf("oracleDuration(%q) = (%q, %v), want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "2-3", "+1 2:3", "P1D"} {
		if _, err := oracleDuration(bad); err == nil {
			t.Errorf("oracleDuration(%q) took it", bad)
		}
	}
}

// Each refusal says what to fix, and a refused credential is an *AuthError,
// so a sync stops rather than reading nothing.
func TestOracleConnectFailure(t *testing.T) {
	s := OracleSettings{Host: "db", Port: 1521, ServiceName: "FREEPDB1", User: "FOUNDRY"}
	ora := func(code int) error {
		return &network.OracleError{ErrCode: code, ErrMsg: "ORA-" + strings.Repeat("0", 5) + ": driver words"}
	}
	for _, c := range []struct {
		err  error
		auth bool
		want string
	}{
		{ora(1017), true, "refused the user name or password"},
		{ora(28000), true, "ALTER USER FOUNDRY ACCOUNT UNLOCK"},
		{ora(28001), true, "has expired"},
		{ora(1045), false, "GRANT CREATE SESSION TO FOUNDRY"},
		{ora(12514), false, "doesn't know service FREEPDB1 (ORA-12514)"},
		{ora(12505), false, "(ORA-12505)"},
		{ora(12506), false, "access control list"},
		{ora(12519), false, "no free connection"},
		{ora(28040), false, "ALLOWED_LOGON_VERSION_SERVER"},
		{tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}, false, "didn't answer TLS on port 1521"},
		{errors.New("x509: certificate signed by unknown authority"), false, "TLS verification failed"},
		{&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, false, "isn't signed by a CA Helix trusts"},
		{&tls.CertificateVerificationError{Err: x509.HostnameError{Certificate: &x509.Certificate{}, Host: "10.0.0.1"}}, false, "isn't for host 10.0.0.1"},
		{&dnMismatchError{subject: "CN=x"}, false, "is for CN=x, not the DN given"},
		{fmt.Errorf("connect: %w", io.EOF), false, "closed the connection as TLS began; port 1521"},
		{ora(3113), false, "could not connect"},
	} {
		err := oracleConnectFailure(c.err, s)
		var refusal *RefusedError
		var auth *AuthError
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, c.want) || errors.As(err, &auth) != c.auth {
			t.Errorf("oracleConnectFailure(%v) = %v (auth %v), want %q (auth %v)", c.err, err, errors.As(err, &auth), c.want, c.auth)
		}
	}
	s.DisableTLS = true
	if err := oracleConnectFailure(io.EOF, s); !strings.Contains(err.Error(), "if port 1521 is the listener's TCPS port, choose TLS") {
		t.Fatalf("EOF without TLS = %v", err)
	}
	var inv *InvalidError
	if err := oracleConnectFailure(ErrPrivateAddress, s); !errors.As(err, &inv) {
		t.Fatalf("a private address = %v", err)
	}
	for code, want := range map[int]string{942: "no longer exists", 1031: "GRANT SELECT ON SALES.ORDERS", 1555: "UNDO_RETENTION"} {
		var refusal *RefusedError
		if err := oracleReadFailure(ora(code), "SALES.ORDERS"); !errors.As(err, &refusal) || !strings.Contains(refusal.Message, want) {
			t.Errorf("oracleReadFailure(%d) = %v", code, err)
		}
	}
	if err := oracleReadFailure(errors.New("boom"), "SALES.ORDERS"); err.Error() != "read rows of SALES.ORDERS: boom" {
		t.Fatalf("other read failure = %v", err)
	}
}

// The guard refuses a private host before anything is sent, and a server
// that doesn't speak TLS on the port is told apart from a certificate
// that fails verification.
func TestOracleDial(t *testing.T) {
	src := func(host string, port int) Source {
		raw, _ := json.Marshal(OracleSettings{Host: host, Port: port, ServiceName: "FREEPDB1", User: "u"})
		return Source{Settings: raw, Secret: "pw"}
	}
	var inv *InvalidError
	if _, err := (&oracleKind{guard: Guard{}}).Discover(t.Context(), src("127.0.0.1", 1521)); !errors.As(err, &inv) ||
		!strings.Contains(inv.Message, "not on the public internet") {
		t.Fatalf("a private host = %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte("plain text, no TLS here\n"))
			_ = conn.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, err = (&oracleKind{guard: Guard{AllowPrivate: true}}).Discover(ctx, src("127.0.0.1", listener.Addr().(*net.TCPAddr).Port))
	var refusal *RefusedError
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "didn't answer TLS") {
		t.Fatalf("a plain-text server = %v", err)
	}
}

func TestOracleScope(t *testing.T) {
	if cond, args := oracleScope("t.owner", nil, 1); cond != "t.owner NOT IN (SELECT username FROM all_users WHERE oracle_maintained = 'Y')" || args != nil {
		t.Fatalf("every schema = (%s, %v)", cond, args)
	}
	if cond, args := oracleScope("c.owner", []string{"A", "B"}, 3); cond != "c.owner IN (:3, :4)" || !slices.Equal(args, []any{"A", "B"}) {
		t.Fatalf("named schemas = (%s, %v)", cond, args)
	}
}

func TestOracleCursorColumns(t *testing.T) {
	for typ, want := range map[string]oracleCursorKind{
		"DATE": oracleCursorWallclock, "TIMESTAMP(6)": oracleCursorWallclock, "TIMESTAMP(6) WITH TIME ZONE": oracleCursorInstant,
		"TIMESTAMP(3) WITH LOCAL TIME ZONE": oracleCursorInstant, "NUMBER": oracleCursorNumber, "NUMBER(10,0)": oracleCursorNumber,
		"NUMBER(12,2)": oracleCursorNumber, "FLOAT(126)": oracleCursorNumber, "BINARY_DOUBLE": oracleCursorNone,
		"VARCHAR2": oracleCursorNone, "RAW": oracleCursorNone, "INTERVAL DAY(2) TO SECOND(6)": oracleCursorNone,
	} {
		if got := oracleCursorKindOf(typ); got != want {
			t.Errorf("oracleCursorKindOf(%q) = %v, want %v", typ, got, want)
		}
	}
	keyed := &Table{Name: "S.T", PrimaryKey: []string{"ID"}, Columns: []Column{{Name: "ID", Type: "NUMBER(10,0)"}, {Name: "NAME", Type: "VARCHAR2"}}}
	keyless := &Table{Name: "S.L", Columns: keyed.Columns}
	for _, c := range []struct {
		t      *Table
		column string
		keyed  bool
		want   string
	}{
		{nil, "ID", true, "not in the schemas read"},
		{keyed, "MISSING", true, "has no column MISSING"},
		{keyed, "NAME", true, "is VARCHAR2; choose a DATE, TIMESTAMP or NUMBER column"},
		{keyless, "ID", true, "has no primary key"},
	} {
		if err := checkOracleCursorColumn(c.t, "S.T", c.column, c.keyed); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("checkOracleCursorColumn(%s) = %v, want %q", c.column, err, c.want)
		}
	}
	if checkOracleCursorColumn(keyed, "S.T", "ID", true) != nil || checkOracleCursorColumn(keyless, "S.L", "ID", false) != nil {
		t.Fatal("refused a cursor a sync can follow")
	}
	for _, c := range []struct {
		typ   string
		after string
		want  string
	}{
		{"DATE", "x", `c >= CAST(TO_TIMESTAMP(:1, 'YYYY-MM-DD"T"HH24:MI:SS.FF9') AS DATE)`},
		{"TIMESTAMP(6)", "x", `c >= TO_TIMESTAMP(:1, 'YYYY-MM-DD"T"HH24:MI:SS.FF9')`},
		{"TIMESTAMP(6) WITH TIME ZONE", "x", `c >= FROM_TZ(TO_TIMESTAMP(:1, 'YYYY-MM-DD"T"HH24:MI:SS.FF9'), '+00:00')`},
		{"TIMESTAMP(6) WITH LOCAL TIME ZONE", "x", `c >= CAST(FROM_TZ(TO_TIMESTAMP(:1, 'YYYY-MM-DD"T"HH24:MI:SS.FF9'), '+00:00') AS TIMESTAMP WITH LOCAL TIME ZONE)`},
		{"NUMBER", "", `c IS NOT NULL`},
		{"NUMBER", "42", `c > TO_NUMBER(:1)`},
	} {
		if got := oraclePastCursor("c", c.typ, oracleCursorKindOf(c.typ), c.after); got != c.want {
			t.Errorf("oraclePastCursor(%s) = %s", c.typ, got)
		}
	}
	for v, ok := range map[string]bool{"42": true, "-42": true, ".5": true, "-.5": true, "1.5E+125": true, "1E-130": true,
		"12.": true, "": false, "x": false, "1,5": false, "1 2": false} {
		if oracleNumberValueRE.MatchString(v) != ok {
			t.Errorf("oracleNumberValueRE(%q) != %v", v, ok)
		}
	}
	k := &oracleKind{}
	settings, _ := json.Marshal(OracleSettings{CursorColumns: map[string]string{"S.T": "ID"}})
	if k.Capture(Source{Settings: settings, Captures: []Capture{CaptureFull, CaptureCursor}}, "S.T") != CaptureCursor ||
		k.Capture(Source{Settings: settings, Captures: []Capture{CaptureFull}}, "S.T") != CaptureFull ||
		k.Capture(Source{Settings: settings, Captures: []Capture{CaptureCursor}}, "S.OTHER") != CaptureFull {
		t.Fatal("Capture doesn't follow the cursor columns and the plan")
	}
	if _, err := k.Changes(t.Context(), Source{Settings: settings}, nil, json.RawMessage(`nope`), nil); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("an unreadable cursor = %v", err)
	}
	if !slices.Contains(KindNames(), "oracle") {
		t.Fatal("the catalog has no oracle kind")
	}
}
