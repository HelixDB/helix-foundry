package connector

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// snowflakeTestKey is the user's key pair: its PEM is the connector's secret.
var snowflakeTestKey = sync.OnceValues(func() (*rsa.PrivateKey, string) {
	return snowflakePEM(2048)
})

func snowflakePEM(bits int) (*rsa.PrivateKey, string) {
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		panic(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		panic(err)
	}
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// sfTable is a table of the fake account: its columns as rowType and
// INFORMATION_SCHEMA describe them, and its rows as the SQL API encodes them.
type sfTable struct {
	columns []sfColumn
	rows    [][]*string
	key     []string
	// cursor reads a row's cursor value for a change read's WHERE: an
	// integer, or a time as Unix nanoseconds.
	cursor func(row []*string) int64
}

type sfColumn struct {
	name, dataType, apiType string
	scale                   int
}

func sv(s string) *string { return &s }

// snowflakeFake is an account's SQL API: it checks each request's JWT
// against the user's public key, runs the statements the kind sends over
// its tables, and can answer asynchronously, in partitions, or with errors.
type snowflakeFake struct {
	t        *testing.T
	key      *rsa.PublicKey
	subject  string
	tables   map[string]*sfTable // by SCHEMA.TABLE
	imported [][]string          // pk schema, table, column, fk schema, table, column, fk name, key sequence
	unique   [][]string          // schema, table, column, key sequence, constraint name
	// partition is the rows of each partition; 0 is all in one.
	partition int
	// async answers each POST with 202 and that many polls of 202 more.
	async int
	// limited answers this many requests with 429 first.
	limited int
	// refuse answers a statement on these tables with 422 002003.
	refuse map[string]bool
	// status, when set, answers every request with it.
	status int
	// garble replaces every answer's body.
	garble string

	mu         sync.Mutex
	statements []string
	requests   []string // method path?query
	bodies     []map[string]any
	handles    map[string]*snowflakeAnswerJSON
	polls      map[string]int
	cancelled  []string
}

type snowflakeAnswerJSON struct {
	meta       map[string]any
	partitions [][][]*string
}

func newSnowflakeFake(t *testing.T) *snowflakeFake {
	key, _ := snowflakeTestKey()
	return &snowflakeFake{t: t, key: &key.PublicKey, subject: "MYORG-MYACCOUNT.FOUNDRY", tables: map[string]*sfTable{},
		handles: map[string]*snowflakeAnswerJSON{}, polls: map[string]int{}}
}

func (f *snowflakeFake) serve() string {
	server := httptest.NewServer(http.HandlerFunc(f.handle))
	f.t.Cleanup(server.Close)
	return server.URL
}

func (f *snowflakeFake) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	reply := func(status int, v any) {
		w.WriteHeader(status)
		if f.garble != "" {
			_, _ = w.Write([]byte(f.garble))
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	}
	if f.limited > 0 {
		f.limited--
		w.Header().Set("Retry-After", "7")
		reply(http.StatusTooManyRequests, map[string]string{"message": "too many requests"})
		return
	}
	if f.status != 0 {
		reply(f.status, map[string]string{"code": "390101", "message": "User access disabled."})
		return
	}
	if err := f.verify(r); err != nil {
		reply(http.StatusUnauthorized, map[string]string{"code": "390144", "message": "JWT token is invalid. " + err.Error()})
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v2/statements":
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			reply(http.StatusBadRequest, map[string]string{"message": err.Error()})
			return
		}
		if r.URL.Query().Get("requestId") == "" {
			f.t.Errorf("a statement without a requestId")
		}
		f.bodies = append(f.bodies, body)
		// The request's role and warehouse name them exactly, as Snowflake
		// takes them: FOUNDRY_XS, never foundry_xs.
		if role, ok := body["role"].(string); ok && role != "FOUNDRY_READER" {
			reply(http.StatusBadRequest, map[string]string{"code": "390189", "message": "Role '" + role +
				"' specified in the connect string does not exist or not authorized. Contact your local system administrator, or attempt to login with another role, e.g. PUBLIC."})
			return
		}
		if warehouse, _ := body["warehouse"].(string); !slices.Contains([]string{"FOUNDRY_XS", "W"}, warehouse) {
			reply(http.StatusUnprocessableEntity, map[string]string{"code": "391920", "sqlState": "57P03", "message": "Unable to run the command. " +
				"You must specify the warehouse to use by either setting the warehouse field in the body of the request or by setting the DEFAULT_NAMESPACE property for the current user."})
			return
		}
		statement, _ := body["statement"].(string)
		f.statements = append(f.statements, statement)
		answer, status, failure := f.run(statement, body["bindings"])
		if failure != nil {
			reply(status, failure)
			return
		}
		handle := fmt.Sprintf("01b-%d", len(f.statements))
		f.handles[handle] = answer
		if f.async > 0 {
			f.polls[handle] = f.async
			reply(http.StatusAccepted, map[string]string{"code": "333334", "statementHandle": handle,
				"statementStatusUrl": "/api/v2/statements/" + handle, "message": "Asynchronous execution in progress."})
			return
		}
		reply(http.StatusOK, f.first(handle, answer))
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
		f.cancelled = append(f.cancelled, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v2/statements/"), "/cancel"))
		reply(http.StatusOK, map[string]string{"code": "000604", "message": "SQL execution canceled."})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/statements/"):
		handle := strings.TrimPrefix(r.URL.Path, "/api/v2/statements/")
		answer, ok := f.handles[handle]
		if !ok {
			reply(http.StatusNotFound, map[string]string{"message": "no such statement"})
			return
		}
		if f.polls[handle] > 0 {
			f.polls[handle]--
			reply(http.StatusAccepted, map[string]string{"code": "333334", "statementHandle": handle})
			return
		}
		if p := r.URL.Query().Get("partition"); p != "" {
			i, _ := strconv.Atoi(p)
			reply(http.StatusOK, map[string]any{"data": answer.partitions[i]})
			return
		}
		reply(http.StatusOK, f.first(handle, answer))
	default:
		reply(http.StatusNotFound, map[string]string{"message": "unexpected " + r.URL.Path})
	}
}

func (f *snowflakeFake) first(handle string, a *snowflakeAnswerJSON) map[string]any {
	return map[string]any{"code": "090001", "statementHandle": handle, "message": "Statement executed successfully.",
		"resultSetMetaData": a.meta, "data": a.partitions[0]}
}

// verify checks the token as Snowflake does: RS256 by the user's key, for
// ACCOUNT.USER, issued by ACCOUNT.USER.<fingerprint>, for at most an hour.
func (f *snowflakeFake) verify(r *http.Request) error {
	if r.Header.Get("X-Snowflake-Authorization-Token-Type") != "KEYPAIR_JWT" {
		return errors.New("token type")
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(token, ".")
	if !ok || len(parts) != 3 {
		return errors.New("no bearer JWT")
	}
	header, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if string(header) != `{"alg":"RS256","typ":"JWT"}` {
		return fmt.Errorf("header %s", header)
	}
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(f.key, crypto.SHA256, digest[:], signature); err != nil {
		return err
	}
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Iss, Sub string
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return err
	}
	der, _ := x509.MarshalPKIXPublicKey(f.key)
	sum := sha256.Sum256(der)
	fingerprint := "SHA256:" + base64.StdEncoding.EncodeToString(sum[:])
	now := time.Now().Unix()
	switch {
	case claims.Sub != f.subject || claims.Iss != f.subject+"."+fingerprint:
		return fmt.Errorf("claims %s, %s", claims.Iss, claims.Sub)
	case claims.Exp-claims.Iat > 3600 || claims.Exp < now || claims.Iat > now+60:
		return errors.New("lifetime")
	}
	return nil
}

var (
	sfQualified = regexp.MustCompile(`FROM "DB"\."([^"]+)"\."([^"]+)"`)
	sfWhere     = regexp.MustCompile(`WHERE "([^"]+)" (>=|>|IS NOT NULL)`)
)

// run answers one statement, or says why not.
func (f *snowflakeFake) run(statement string, rawBindings any) (*snowflakeAnswerJSON, int, map[string]string) {
	var bindings []string
	if b, ok := rawBindings.(map[string]any); ok {
		for i := 1; i <= len(b); i++ {
			bindings = append(bindings, b[strconv.Itoa(i)].(map[string]any)["value"].(string))
		}
	}
	text := func(names ...string) []sfColumn {
		out := make([]sfColumn, len(names))
		for i, n := range names {
			out[i] = sfColumn{name: n, apiType: "text"}
		}
		return out
	}
	tables := slices.Sorted(func(yield func(string) bool) {
		for name := range f.tables {
			if !yield(name) {
				return
			}
		}
	})
	inScope := func(name string) bool {
		schema, _, _ := strings.Cut(name, ".")
		return len(bindings) == 0 || slices.Contains(bindings, schema)
	}
	switch {
	case strings.Contains(statement, "INFORMATION_SCHEMA.TABLES"):
		var rows [][]*string
		for _, name := range tables {
			if schema, table, _ := strings.Cut(name, "."); inScope(name) {
				rows = append(rows, []*string{sv(schema), sv(table), sv(strconv.Itoa(len(f.tables[name].rows)))})
			}
		}
		return f.answer(text("TABLE_SCHEMA", "TABLE_NAME", "ROW_COUNT"), rows), 0, nil
	case strings.Contains(statement, "INFORMATION_SCHEMA.COLUMNS"):
		var rows [][]*string
		for _, name := range tables {
			schema, table, _ := strings.Cut(name, ".")
			for _, c := range f.tables[name].columns {
				if !inScope(name) {
					continue
				}
				var precision, scale *string
				if c.dataType == "NUMBER" {
					precision, scale = sv("38"), sv(strconv.Itoa(c.scale))
				}
				rows = append(rows, []*string{sv(schema), sv(table), sv(c.name), sv(c.dataType), sv("YES"), precision, scale})
			}
		}
		return f.answer(text("TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME", "DATA_TYPE", "IS_NULLABLE", "NUMERIC_PRECISION", "NUMERIC_SCALE"), rows), 0, nil
	case strings.HasPrefix(statement, "SHOW PRIMARY KEYS"):
		var rows [][]*string
		for _, name := range tables {
			schema, table, _ := strings.Cut(name, ".")
			for i, k := range f.tables[name].key {
				rows = append(rows, []*string{sv("2026-01-01"), sv("DB"), sv(schema), sv(table), sv(k), sv(strconv.Itoa(i + 1)), sv("PK")})
			}
		}
		return f.answer(text("created_on", "database_name", "schema_name", "table_name", "column_name", "key_sequence", "constraint_name"), rows), 0, nil
	case strings.HasPrefix(statement, "SHOW IMPORTED KEYS"):
		var rows [][]*string
		for _, k := range f.imported {
			rows = append(rows, []*string{sv("DB"), sv(k[0]), sv(k[1]), sv(k[2]), sv("DB"), sv(k[3]), sv(k[4]), sv(k[5]), sv(k[7]), sv(k[6])})
		}
		return f.answer(text("pk_database_name", "pk_schema_name", "pk_table_name", "pk_column_name",
			"fk_database_name", "fk_schema_name", "fk_table_name", "fk_column_name", "key_sequence", "fk_name"), rows), 0, nil
	case strings.HasPrefix(statement, "SHOW UNIQUE KEYS"):
		var rows [][]*string
		for _, k := range f.unique {
			rows = append(rows, []*string{sv("2026-01-01"), sv("DB"), sv(k[0]), sv(k[1]), sv(k[2]), sv(k[3]), sv(k[4])})
		}
		return f.answer(text("created_on", "database_name", "schema_name", "table_name", "column_name", "key_sequence", "constraint_name"), rows), 0, nil
	case strings.Contains(statement, "CURRENT_TIMESTAMP()"):
		return f.answer(text("A", "B"), [][]*string{{sv("2026-12-04T10:00:00.000000000+00:00"), sv("2026-12-04T02:00:00.000000000")}}), 0, nil
	}
	m := sfQualified.FindStringSubmatch(statement)
	if m == nil {
		return nil, http.StatusUnprocessableEntity, map[string]string{"code": "001003", "message": "SQL compilation error: syntax error"}
	}
	name := m[1] + "." + m[2]
	t, ok := f.tables[name]
	if !ok || f.refuse[name] {
		return nil, http.StatusUnprocessableEntity, map[string]string{"code": "002003", "sqlState": "02000",
			"message": "SQL compilation error:\nObject 'DB." + name + "' does not exist or not authorized."}
	}
	if strings.HasPrefix(statement, "SELECT TO_VARCHAR(MAX(") {
		var highest *string
		for _, row := range t.rows {
			if v := t.cursor(row); highest == nil || v > mustInt(*highest) {
				highest = sv(strconv.FormatInt(v, 10))
			}
		}
		return f.answer(text("MAX"), [][]*string{{highest}}), 0, nil
	}
	rows := t.rows
	if w := sfWhere.FindStringSubmatch(statement); w != nil {
		rows = nil
		for _, row := range t.rows {
			v := t.cursor(row)
			switch {
			case w[2] == "IS NOT NULL":
				rows = append(rows, row)
			case w[2] == ">" && v > mustInt(bindings[0]):
				rows = append(rows, row)
			case w[2] == ">=":
				bound, err := time.Parse("2006-01-02T15:04:05.000000000-07:00", bindings[0])
				if err != nil {
					bound, err = time.Parse("2006-01-02T15:04:05.000000000", bindings[0])
				}
				if err != nil {
					f.t.Errorf("bound %q: %v", bindings[0], err)
				}
				if v >= bound.UnixNano() {
					rows = append(rows, row)
				}
			}
		}
	}
	return f.answer(t.columns, rows), 0, nil
}

func mustInt(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		panic(err)
	}
	return n
}

// answer splits rows into the fake's partitions.
func (f *snowflakeFake) answer(columns []sfColumn, rows [][]*string) *snowflakeAnswerJSON {
	rowType := make([]map[string]any, len(columns))
	for i, c := range columns {
		rowType[i] = map[string]any{"name": c.name, "type": c.apiType, "scale": c.scale, "nullable": true}
	}
	size := f.partition
	if size == 0 {
		size = max(len(rows), 1)
	}
	partitions := [][][]*string{{}}
	var info []map[string]any
	for i, row := range rows {
		if i > 0 && i%size == 0 {
			partitions = append(partitions, nil)
		}
		partitions[len(partitions)-1] = append(partitions[len(partitions)-1], row)
	}
	for _, p := range partitions {
		info = append(info, map[string]any{"rowCount": len(p), "uncompressedSize": 100})
	}
	return &snowflakeAnswerJSON{meta: map[string]any{"numRows": len(rows), "format": "jsonv2", "rowType": rowType, "partitionInfo": info},
		partitions: partitions}
}

// snowflakeShop is the fake account's SALES schema: customers keyed by ID
// with every type the kind maps, and orders referencing them.
func snowflakeShop(f *snowflakeFake) {
	f.tables["SALES.CUSTOMERS"] = &sfTable{
		columns: []sfColumn{{"ID", "NUMBER", "fixed", 0}, {"BALANCE", "NUMBER", "fixed", 2}, {"BIG", "NUMBER", "fixed", 0},
			{"RATIO", "FLOAT", "real", 0}, {"ODD", "FLOAT", "real", 0}, {"NAME", "TEXT", "text", 0}, {"ACTIVE", "BOOLEAN", "boolean", 0},
			{"BORN", "DATE", "date", 0}, {"SEEN_NTZ", "TIMESTAMP_NTZ", "timestamp_ntz", 0}, {"UPDATED_AT", "TIMESTAMP_LTZ", "timestamp_ltz", 9},
			{"SEEN_TZ", "TIMESTAMP_TZ", "timestamp_tz", 9}, {"OPENS", "TIME", "time", 9}, {"PROFILE", "VARIANT", "variant", 0},
			{"TAGS", "ARRAY", "array", 0}, {"PHOTO", "BINARY", "binary", 0}, {"NOTE", "TEXT", "text", 0}},
		key: []string{"ID"},
		rows: [][]*string{
			{sv("1"), sv("12.50"), sv("12345678901234567890123"), sv("0.25"), sv("NaN"), sv("Ada"), sv("true"), sv("18262"),
				sv("1577836800.123456789"), sv("1577836800.000000000"), sv("1577836800.000000000 1770"), sv("3723.500000000"),
				sv(`{"a":[1,2]}`), sv(`["x"]`), sv("0102ff"), nil},
		},
		cursor: func(row []*string) int64 { s, _ := snowflakeSeconds(*row[9]); return s.UnixNano() },
	}
	f.tables["SALES.ORDERS"] = &sfTable{
		columns: []sfColumn{{"ID", "NUMBER", "fixed", 0}, {"CUSTOMER_ID", "NUMBER", "fixed", 0}, {"TOTAL", "NUMBER", "fixed", 2}},
		key:     []string{"ID"},
		rows:    [][]*string{{sv("1"), sv("1"), sv("5.10")}, {sv("2"), sv("1"), sv("7.00")}, {sv("3"), sv("1"), sv("9.99")}},
		cursor:  func(row []*string) int64 { return mustInt(*row[0]) },
	}
	f.tables["SALES.AUDIT"] = &sfTable{
		columns: []sfColumn{{"AT", "TIMESTAMP_LTZ", "timestamp_ltz", 9}, {"BODY", "TEXT", "text", 0}},
		rows:    [][]*string{{sv("1577836800"), sv("started")}},
		cursor:  func(row []*string) int64 { s, _ := snowflakeSeconds(*row[0]); return s.UnixNano() },
	}
	f.imported = [][]string{{"SALES", "CUSTOMERS", "ID", "SALES", "ORDERS", "CUSTOMER_ID", "ORDERS_CUSTOMER_FK", "1"}, {"OTHER", "X", "ID", "SALES", "ORDERS", "X_ID", "ORDERS_X_FK", "1"}}
}

func snowflakeKindFor(t *testing.T, base string, guard Guard) Kind {
	t.Helper()
	return kindOf(t, NewCatalog(Endpoints{Snowflake: base}, guard, S3Options{}, EventsOptions{}), "snowflake")
}

// snowflakeSource prepares settings for the fake account with the user's key.
func snowflakeSource(t *testing.T, kind Kind, settings string) Source {
	t.Helper()
	_, secret := snowflakeTestKey()
	prepared, err := kind.Prepare(Source{Settings: json.RawMessage(settings), Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return Source{Settings: prepared, Secret: secret, Captures: everyCapture}
}

const snowflakeSettings = `{"account":"myorg-myaccount","user":"foundry","role":"FOUNDRY_READER","warehouse":"FOUNDRY_XS","database":"DB"`

func noSnowflakeWaits(t *testing.T) *[]string {
	t.Helper()
	savedRetry, savedPoll := retryBackoff, snowflakePoll
	var waited []string
	retryBackoff = func(_ int, retryAfter string) time.Duration { waited = append(waited, retryAfter); return 0 }
	snowflakePoll = func(int) time.Duration { return 0 }
	t.Cleanup(func() { retryBackoff, snowflakePoll = savedRetry, savedPoll })
	return &waited
}

func TestSnowflakeDiscover(t *testing.T) {
	ctx := context.Background()
	noSnowflakeWaits(t)

	t.Run("lists tables with columns, keys, references and counts", func(t *testing.T) {
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		d, err := kind.Discover(ctx, snowflakeSource(t, kind, snowflakeSettings+`,"schemas":["SALES"]}`))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(tableNames(d), []string{"SALES.AUDIT", "SALES.CUSTOMERS", "SALES.ORDERS"}) {
			t.Fatalf("tables = %v", tableNames(d))
		}
		orders := findTable(t, d, "SALES.ORDERS")
		if !slices.Equal(orders.PrimaryKey, []string{"ID"}) || orders.EstimatedRows == nil || *orders.EstimatedRows != 3 ||
			!slices.Equal(orders.ForeignKeys, []ForeignKey{{Constraint: "ORDERS_CUSTOMER_FK", Column: "CUSTOMER_ID", ReferencedTable: "SALES.CUSTOMERS", ReferencedColumn: "ID"}}) {
			t.Fatalf("orders = %+v", orders)
		}
		if c := orders.Columns; len(c) != 3 || c[0].Type != "NUMBER(38,0)" || c[2].Type != "NUMBER(38,2)" || !c[0].Nullable {
			t.Fatalf("orders columns = %+v", c)
		}
		if audit := findTable(t, d, "SALES.AUDIT"); len(audit.PrimaryKey) != 0 {
			t.Fatalf("audit key = %v", audit.PrimaryKey)
		}
		// Each statement names the warehouse, database and role, Snowflake's
		// limit, and the binary format the kind decodes.
		body := f.bodies[0]
		if body["warehouse"] != "FOUNDRY_XS" || body["database"] != "DB" || body["role"] != "FOUNDRY_READER" ||
			body["timeout"] != float64(7200) || fmt.Sprint(body["parameters"]) != "map[binary_output_format:HEX query_tag:helix-foundry]" {
			t.Fatalf("statement body = %v", body)
		}
		if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "3 tables have no cursor column, so every sync reads them in full on the warehouse, at most every 6 hours:") {
			t.Fatalf("warnings = %v", d.Warnings)
		}
	})

	// SHOW lists a key's columns in no promised order: each key comes in key
	// order under its name, beside another into the same table, and unique
	// keys over the tables read.
	t.Run("puts composite and unique keys in key order", func(t *testing.T) {
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		f.tables["SALES.CUSTOMERS"].columns = append(f.tables["SALES.CUSTOMERS"].columns, sfColumn{"REGION", "TEXT", "text", 0})
		f.tables["SALES.ORDERS"].columns = append(f.tables["SALES.ORDERS"].columns, sfColumn{"REGION", "TEXT", "text", 0}, sfColumn{"NAME", "TEXT", "text", 0})
		f.imported = [][]string{
			{"SALES", "CUSTOMERS", "NAME", "SALES", "ORDERS", "NAME", "ORDERS_CUSTOMER_FK", "2"},
			{"SALES", "CUSTOMERS", "ID", "SALES", "ORDERS", "CUSTOMER_ID", "ORDERS_BY_ID_FK", "1"},
			{"SALES", "CUSTOMERS", "REGION", "SALES", "ORDERS", "REGION", "ORDERS_CUSTOMER_FK", "1"},
		}
		f.unique = [][]string{
			{"SALES", "CUSTOMERS", "NAME", "2", "CUSTOMERS_NAME_UQ"},
			{"SALES", "CUSTOMERS", "REGION", "1", "CUSTOMERS_NAME_UQ"},
			{"OTHER", "X", "ID", "1", "X_UQ"},
		}
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		d, err := kind.Discover(ctx, snowflakeSource(t, kind, snowflakeSettings+`,"schemas":["SALES"]}`))
		if err != nil {
			t.Fatal(err)
		}
		want := []ForeignKey{
			{Constraint: "ORDERS_BY_ID_FK", Column: "CUSTOMER_ID", ReferencedTable: "SALES.CUSTOMERS", ReferencedColumn: "ID"},
			{Constraint: "ORDERS_CUSTOMER_FK", Column: "REGION", ReferencedTable: "SALES.CUSTOMERS", ReferencedColumn: "REGION"},
			{Constraint: "ORDERS_CUSTOMER_FK", Column: "NAME", ReferencedTable: "SALES.CUSTOMERS", ReferencedColumn: "NAME"},
		}
		if fks := findTable(t, d, "SALES.ORDERS").ForeignKeys; !slices.Equal(fks, want) {
			t.Fatalf("orders foreign keys = %+v", fks)
		}
		if got := UniqueKeys(findTable(t, d, "SALES.CUSTOMERS").Columns); !reflect.DeepEqual(got, [][]string{{"REGION", "NAME"}}) {
			t.Fatalf("customers unique keys = %v", got)
		}
	})

	t.Run("names the one table read in full", func(t *testing.T) {
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		d, err := kind.Discover(ctx, snowflakeSource(t, kind, snowflakeSettings+`,"tables":["SALES.CUSTOMERS"]}`))
		want := "table SALES.CUSTOMERS has no cursor column, so every sync reads it in full on the warehouse, at most every 6 hours: " +
			"give it a cursor column (a timestamp the application sets on every write) to read only its changes"
		if err != nil || len(d.Warnings) != 1 || d.Warnings[0] != want {
			t.Fatalf("Discover = (%v, %v)", d.Warnings, err)
		}
	})

	t.Run("names a schema the role can't read as unavailable", func(t *testing.T) {
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		d, err := kind.Discover(ctx, snowflakeSource(t, kind, snowflakeSettings+`,"schemas":["SALES","FINANCE"]}`))
		if err != nil || !slices.Equal(d.Unavailable, []Unavailable{{Name: "FINANCE",
			Reason: "no table the role can read; grant it USAGE on the schema and SELECT on its tables"}}) {
			t.Fatalf("Discover = (%v, %v)", d.Unavailable, err)
		}
	})

	// Objects made unquoted are stored in upper case: a role, warehouse,
	// database and schema typed in lower case name them, not a quoted
	// lower-case one.
	t.Run("reads names typed in lower case as Snowflake stores them", func(t *testing.T) {
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		d, err := kind.Discover(ctx, snowflakeSource(t, kind, `{"account":"myorg-myaccount","user":"foundry","role":"foundry_reader","warehouse":"foundry_xs","database":"db","schemas":["sales"]}`))
		if err != nil || len(d.Unavailable) != 0 || !slices.Equal(tableNames(d), []string{"SALES.AUDIT", "SALES.CUSTOMERS", "SALES.ORDERS"}) {
			t.Fatalf("Discover = (%v, %v, %v)", tableNames(d), d.Unavailable, err)
		}
		if !strings.Contains(f.statements[0], `FROM "DB".INFORMATION_SCHEMA.TABLES`) {
			t.Fatalf("statement = %s", f.statements[0])
		}
	})

	t.Run("reads an empty account", func(t *testing.T) {
		f := newSnowflakeFake(t)
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		d, err := kind.Discover(ctx, snowflakeSource(t, kind, snowflakeSettings+`}`))
		if err != nil || len(d.Tables) != 0 || len(d.Warnings) != 0 || len(d.Unavailable) != 0 {
			t.Fatalf("Discover = (%+v, %v)", d, err)
		}
	})

	t.Run("a sync's discovery gives no warnings", func(t *testing.T) {
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		src := snowflakeSource(t, kind, snowflakeSettings+`}`)
		src.ForSync = true
		if d, err := kind.Discover(ctx, src); err != nil || len(d.Warnings) != 0 {
			t.Fatalf("Discover = (%v, %v)", d.Warnings, err)
		}
	})

	t.Run("refuses a chosen table the role can't see", func(t *testing.T) {
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		var invalidErr *InvalidError
		if _, err := kind.Discover(ctx, snowflakeSource(t, kind, snowflakeSettings+`,"tables":["SALES.NOPE"]}`)); !errors.As(err, &invalidErr) {
			t.Fatalf("Discover = %v", err)
		}
	})

	// A test checks the cursor column, so a typo or a text column fails at setup.
	for settings, says := range map[string]string{
		`"cursor_columns":{"SALES.ORDERS":"TOTAL"}`: "is NUMBER(38,2); choose a timestamp",
		`"cursor_columns":{"SALES.ORDERS":"NOPE"}`:  "has no column NOPE",
		`"cursor_columns":{"SALES.GONE":"ID"}`:      "not in the schemas read",
		// A keyless table can't be followed, so its cursor column would lift
		// the six-hour floor while every sync still scanned it in full.
		`"tables":["SALES.AUDIT"],"cursor_columns":{"SALES.AUDIT":"AT"}`: "has no primary key",
	} {
		t.Run("rejects "+settings, func(t *testing.T) {
			f := newSnowflakeFake(t)
			snowflakeShop(f)
			kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
			var invalidErr *InvalidError
			if _, err := kind.Discover(ctx, snowflakeSource(t, kind, snowflakeSettings+","+settings+"}")); !errors.As(err, &invalidErr) ||
				!strings.Contains(invalidErr.Message, says) {
				t.Fatalf("Discover = %v, want it to say %q", err, says)
			}
		})
	}

	// The key pair is the credential itself: Snowflake's 401 pauses the
	// connector until someone enters another key.
	t.Run("words a rejected key pair as a rejected credential", func(t *testing.T) {
		f := newSnowflakeFake(t)
		other, _ := snowflakePEM(2048)
		f.key = &other.PublicKey
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		_, err := kind.Discover(ctx, snowflakeSource(t, kind, snowflakeSettings+`}`))
		var rejected *AuthError
		if !errors.As(err, &rejected) || !strings.Contains(err.Error(), "RSA_PUBLIC_KEY") {
			t.Fatalf("Discover = %v", err)
		}
	})

	t.Run("signs for an account locator without its region", func(t *testing.T) {
		f := newSnowflakeFake(t)
		f.subject = "XY12345.FOUNDRY"
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		src := snowflakeSource(t, kind, `{"account":"https://XY12345.us-east-2.aws.snowflakecomputing.com/","user":"foundry","warehouse":"W","database":"DB"}`)
		if _, err := kind.Discover(ctx, src); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("refuses a forbidden request without pausing", func(t *testing.T) {
		f := newSnowflakeFake(t)
		f.status = http.StatusForbidden
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		_, err := kind.Discover(ctx, snowflakeSource(t, kind, snowflakeSettings+`}`))
		var rejected *AuthError
		var refusedErr *RefusedError
		if errors.As(err, &rejected) || !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, "User access disabled") {
			t.Fatalf("Discover = %v", err)
		}
	})

	// Settings Snowflake refuses while the key is right say what to fix,
	// and never pause the connector as a rejected key would.
	for name, c := range map[string]struct{ settings, says string }{
		"a role the user lacks": {`{"account":"myorg-myaccount","user":"foundry","role":"ACCOUNTADMIN","warehouse":"W","database":"DB"}`,
			"Snowflake refused the role: Role 'ACCOUNTADMIN' specified in the connect string does not exist or not authorized; grant it to the user"},
		"a warehouse that isn't there": {`{"account":"myorg-myaccount","user":"foundry","warehouse":"NOPE","database":"DB"}`,
			"no warehouse to run on: check the warehouse's name, and grant the role USAGE on it"},
	} {
		t.Run("says what to fix for "+name, func(t *testing.T) {
			f := newSnowflakeFake(t)
			kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
			_, err := kind.Discover(ctx, snowflakeSource(t, kind, c.settings))
			var rejected *AuthError
			var refusedErr *RefusedError
			if errors.As(err, &rejected) || !errors.As(err, &refusedErr) || !strings.Contains(refusedErr.Message, c.says) ||
				strings.Contains(refusedErr.Message, "will retry") {
				t.Fatalf("Discover = %v", err)
			}
		})
	}

	// A host without the account answers with a page, not JSON.
	t.Run("says an account the host doesn't have is the identifier", func(t *testing.T) {
		f := newSnowflakeFake(t)
		f.status, f.garble = http.StatusNotFound, "<!DOCTYPE html>\n<html lang=\"en-US\">\n<head>\n<title>File not Found</title>"
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		_, err := kind.Discover(ctx, snowflakeSource(t, kind, snowflakeSettings+`}`))
		var refusedErr *RefusedError
		if !errors.As(err, &refusedErr) || refusedErr.Message != "Snowflake has no account with this identifier; check the account identifier (Admin › Accounts in Snowsight)" {
			t.Fatalf("Discover = %v", err)
		}
	})

	t.Run("refuses a private host in hosted", func(t *testing.T) {
		f := newSnowflakeFake(t)
		kind := snowflakeKindFor(t, f.serve(), Guard{})
		var invalidErr *InvalidError
		if _, err := kind.Discover(ctx, snowflakeSource(t, kind, snowflakeSettings+`}`)); !errors.As(err, &invalidErr) ||
			!strings.Contains(invalidErr.Message, "public internet") {
			t.Fatalf("Discover = %v", err)
		}
	})
}

func TestSnowflakeSync(t *testing.T) {
	ctx := context.Background()

	// Every type is read without loss: exact numbers as their digits,
	// times in ISO 8601 with the offset the column keeps, binary as base64,
	// semi-structured values as their JSON, in the table's column order.
	t.Run("maps every column type", func(t *testing.T) {
		noSnowflakeWaits(t)
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		rows := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, snowflakeSource(t, kind, snowflakeSettings+`}`), Table{Name: "SALES.CUSTOMERS"}, rows); err != nil {
			t.Fatal(err)
		}
		want := `{"ID":1,"BALANCE":"12.50","BIG":12345678901234567890123,"RATIO":0.25,"ODD":"NaN","NAME":"Ada","ACTIVE":true,` +
			`"BORN":"2020-01-01","SEEN_NTZ":"2020-01-01T00:00:00.123456789","UPDATED_AT":"2020-01-01T00:00:00Z",` +
			`"SEEN_TZ":"2020-01-01T05:30:00+05:30","OPENS":"01:02:03.5","PROFILE":{"a":[1,2]},"TAGS":["x"],"PHOTO":"AQL/","NOTE":null}`
		if len(rows.rows) != 1 || string(rows.rows[0]) != want {
			t.Fatalf("rows = %s", rows.rows)
		}
		if !strings.HasPrefix(f.statements[0], `SELECT * FROM "DB"."SALES"."CUSTOMERS"`) {
			t.Fatalf("statement = %s", f.statements[0])
		}
	})

	// A statement past the request's wait is polled until it ends, and a
	// large result is read partition by partition, in order.
	t.Run("polls a running statement and reads every partition", func(t *testing.T) {
		noSnowflakeWaits(t)
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		f.async, f.partition = 2, 2
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		rows := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, snowflakeSource(t, kind, snowflakeSettings+`}`), Table{Name: "SALES.ORDERS"}, rows); err != nil {
			t.Fatal(err)
		}
		got := make([]string, len(rows.rows))
		for i, r := range rows.rows {
			got[i] = string(r)
		}
		if !slices.Equal(got, []string{`{"ID":1,"CUSTOMER_ID":1,"TOTAL":"5.10"}`, `{"ID":2,"CUSTOMER_ID":1,"TOTAL":"7.00"}`,
			`{"ID":3,"CUSTOMER_ID":1,"TOTAL":"9.99"}`}) {
			t.Fatalf("rows = %v", got)
		}
		if want := []string{"GET /api/v2/statements/01b-1?", "GET /api/v2/statements/01b-1?", "GET /api/v2/statements/01b-1?",
			"GET /api/v2/statements/01b-1?partition=1"}; !slices.Equal(f.requests[1:], want) {
			t.Fatalf("requests = %v", f.requests)
		}
	})

	t.Run("cancels a running statement when the sync stops", func(t *testing.T) {
		noSnowflakeWaits(t)
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		f.async = 1_000_000
		snowflakePoll = func(int) time.Duration { return 10 * time.Millisecond }
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		stop, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if _, err := kind.Sync(stop, snowflakeSource(t, kind, snowflakeSettings+`}`), Table{Name: "SALES.ORDERS"}, &mysqlRawRows{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Sync = %v", err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if !slices.Equal(f.cancelled, []string{"01b-1"}) {
			t.Fatalf("cancelled = %v", f.cancelled)
		}
	})

	// A rate limit waits as long as Snowflake asks, then the read goes on;
	// a retried statement says it is one, so Snowflake runs it once.
	t.Run("waits out a rate limit as Snowflake asks", func(t *testing.T) {
		waited := noSnowflakeWaits(t)
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		f.limited = 2
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		rows := &mysqlRawRows{}
		if _, err := kind.Sync(ctx, snowflakeSource(t, kind, snowflakeSettings+`}`), Table{Name: "SALES.ORDERS"}, rows); err != nil || len(rows.rows) != 3 {
			t.Fatalf("Sync = (%d rows, %v)", len(rows.rows), err)
		}
		if !slices.Equal(*waited, []string{"7", "7"}) || !strings.Contains(f.requests[2], "retry=true") || strings.Contains(f.requests[0], "retry=true") {
			t.Fatalf("waited %v, requests %v", *waited, f.requests)
		}
	})

	t.Run("gives up on a rate limit that doesn't lift", func(t *testing.T) {
		noSnowflakeWaits(t)
		f := newSnowflakeFake(t)
		f.limited = 100
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		var refusedErr *RefusedError
		if _, err := kind.Sync(ctx, snowflakeSource(t, kind, snowflakeSettings+`}`), Table{Name: "SALES.ORDERS"}, &mysqlRawRows{}); !errors.As(err, &refusedErr) ||
			!strings.Contains(refusedErr.Message, "limiting requests") {
			t.Fatalf("Sync = %v", err)
		}
	})

	// A table whose grant was taken away says what to grant.
	t.Run("says what to grant for a table the role can't read", func(t *testing.T) {
		noSnowflakeWaits(t)
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		f.refuse = map[string]bool{"SALES.ORDERS": true}
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		var refusedErr *RefusedError
		var rejected *AuthError
		_, err := kind.Sync(ctx, snowflakeSource(t, kind, snowflakeSettings+`}`), Table{Name: "SALES.ORDERS"}, &mysqlRawRows{})
		if !errors.As(err, &refusedErr) || errors.As(err, &rejected) || !strings.Contains(refusedErr.Message, "does not exist or not authorized") ||
			!strings.Contains(refusedErr.Message, "SELECT on the tables") {
			t.Fatalf("Sync = %v", err)
		}
	})

	for name, garble := range map[string]string{"an answer that isn't JSON": "<html>", "a row of the wrong width": ""} {
		t.Run("fails on "+name, func(t *testing.T) {
			noSnowflakeWaits(t)
			f := newSnowflakeFake(t)
			snowflakeShop(f)
			f.garble = garble
			if garble == "" {
				f.tables["SALES.ORDERS"].rows[1] = f.tables["SALES.ORDERS"].rows[1][:2]
			}
			kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
			if _, err := kind.Sync(ctx, snowflakeSource(t, kind, snowflakeSettings+`}`), Table{Name: "SALES.ORDERS"}, &mysqlRawRows{}); err == nil {
				t.Fatal("Sync took a malformed answer")
			}
		})
	}
}

// Each malformed value is an error naming its column, never a guess.
func TestSnowflakeValue(t *testing.T) {
	for _, c := range []struct {
		typ   string
		scale int
		in    string
		want  string
	}{
		{"fixed", 0, "-42", "-42"},
		{"fixed", 3, "-0.500", `"-0.500"`},
		{"real", 0, "1e300", "1e+300"},
		{"real", 0, "inf", `"inf"`},
		{"boolean", 0, "false", "false"},
		{"date", 0, "-1", `"1969-12-31"`},
		{"timestamp_ntz", 9, "-1.5", `"1969-12-31T23:59:58.5"`},
		{"timestamp_tz", 9, "0 1380", `"1969-12-31T23:00:00-01:00"`},
		{"variant", 0, `"text"`, `"text"`},
		{"object", 0, `not json`, `"not json"`},
		{"geography", 0, `POINT(1 2)`, `"POINT(1 2)"`},
	} {
		v, err := snowflakeValue(snowflakeColumn{Type: c.typ, Scale: c.scale}, sv(c.in))
		got, _ := json.Marshal(v)
		if err != nil || string(got) != c.want {
			t.Errorf("snowflakeValue(%s, %q) = (%s, %v), want %s", c.typ, c.in, got, err, c.want)
		}
	}
	for _, c := range []struct{ typ, in string }{
		{"fixed", "12x"}, {"boolean", "yes"}, {"date", "2020-01-01"}, {"time", "1.1234567890"}, {"timestamp_ltz", "x"},
		{"timestamp_tz", "0"}, {"timestamp_tz", "0 x"}, {"binary", "zz"},
	} {
		if _, err := snowflakeValue(snowflakeColumn{Type: c.typ}, sv(c.in)); err == nil {
			t.Errorf("snowflakeValue(%s, %q) took it", c.typ, c.in)
		}
	}
}

func TestSnowflakePrepare(t *testing.T) {
	kind := snowflakeKindFor(t, "", Guard{})
	_, secret := snowflakeTestKey()
	got, err := kind.Prepare(Source{Secret: secret, Settings: json.RawMessage(
		`{"account":" https://MyOrg-My_Account.snowflakecomputing.com/ ","user":" foundry ","warehouse":"W","database":"DB",` +
			`"schemas":["SALES"," SALES",""],"tables":["SALES.ORDERS"],"cursor_columns":{"SALES.ORDERS":"UPDATED_AT"," ":"x"}}`)})
	want := `{"account":"myorg-my_account","user":"foundry","warehouse":"W","database":"DB","schemas":["SALES"],"tables":["SALES.ORDERS"],` +
		`"cursor_columns":{"SALES.ORDERS":"UPDATED_AT"}}`
	if err != nil || string(got) != want {
		t.Fatalf("Prepare = (%s, %v)", got, err)
	}
	// Names fold as Snowflake folds them typed in SQL: unquoted in upper
	// case, quoted exactly, anything SQL would have to quote as typed.
	got, err = kind.Prepare(Source{Secret: secret, Settings: json.RawMessage(
		`{"account":"a","user":"u","role":"reader","warehouse":"w","database":"analytics","schemas":["sales","\"Mixed\"","my-schema"],` +
			`"tables":["sales.orders","\"Mixed\".\"Say \"\"hi\"\"\""],"cursor_columns":{"sales.orders":"updated_at"}}`)})
	want = `{"account":"a","user":"u","role":"READER","warehouse":"W","database":"ANALYTICS","schemas":["SALES","Mixed","my-schema"],` +
		`"tables":["SALES.ORDERS","Mixed.Say \"hi\""],"cursor_columns":{"SALES.ORDERS":"UPDATED_AT"}}`
	if err != nil || string(got) != want {
		t.Fatalf("Prepare = (%s, %v)", got, err)
	}
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecDER, _ := x509.MarshalPKCS8PrivateKey(ec)
	_, short := snowflakePEM(1024)
	rsaKey, _ := snowflakeTestKey()
	pkcs1 := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)}))
	good := `{"account":"myorg-myaccount","user":"u","warehouse":"W","database":"DB"`
	for _, c := range []struct{ settings, secret, says string }{
		{`{"user":"u","warehouse":"W","database":"DB"}`, secret, "account identifier"},
		{`{"account":"my org","user":"u","warehouse":"W","database":"DB"}`, secret, "account identifier"},
		{`{"account":"a..b","user":"u","warehouse":"W","database":"DB"}`, secret, "account identifier"},
		{`{"account":"a","warehouse":"W","database":"DB"}`, secret, "user"},
		{`{"account":"a","user":"u","database":"DB"}`, secret, "warehouse"},
		{`{"account":"a","user":"u","warehouse":"W"}`, secret, "database"},
		{good + `}`, "", "PEM"},
		{good + `}`, "-----BEGIN ENCRYPTED PRIVATE KEY-----\nAAAA\n-----END ENCRYPTED PRIVATE KEY-----", "encrypted"},
		{good + `}`, pkcs1, "PKCS#8"},
		{good + `}`, "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----", "can't be read"},
		{good + `}`, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecDER})), "RSA"},
		{good + `}`, short, "2048"},
		{good + `,"tables":["ORDERS"]}`, secret, "SCHEMA.TABLE"},
		{good + `,"tables":["SALES."]}`, secret, "SCHEMA.TABLE"},
		{good + `,"schemas":["SALES"],"tables":["HR.PEOPLE"]}`, secret, "not chosen"},
		{good + `,"tables":["SALES.A"],"cursor_columns":{"SALES.B":"X"}}`, secret, "not chosen"},
		{`[]`, secret, "malformed"},
	} {
		_, err := kind.Prepare(Source{Settings: json.RawMessage(c.settings), Secret: c.secret})
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(invalidErr.Message, c.says) {
			t.Errorf("Prepare(%s) = %v, want it to say %q", c.settings, err, c.says)
		}
	}
	// The hint is the public key's fingerprint, as DESC USER shows it.
	if hint := kind.Hint(secret); !strings.HasPrefix(hint, "SHA256:") || strings.Contains(secret, strings.TrimPrefix(hint, "SHA256:")) || kind.Hint("x") != "…" {
		t.Fatalf("hint = %q", hint)
	}
	targeted := kind.(Targeted)
	a, _ := targeted.Target(json.RawMessage(`{"account":"myorg-my_account"}`))
	b, _ := targeted.Target(json.RawMessage(`{"account":"myorg-other"}`))
	if a != "myorg-my-account.snowflakecomputing.com" || a == b {
		t.Fatalf("targets = %q, %q", a, b)
	}
}

// A connector that reads any table in full syncs at most every six hours;
// one that names its tables and follows each by a cursor column takes the
// plan's interval.
func TestSnowflakeIntervalFloor(t *testing.T) {
	floor := snowflakeKindFor(t, "", Guard{}).(IntervalFloor)
	for settings, want := range map[string]time.Duration{
		`{}`:                              snowflakeMinInterval,
		`{"cursor_columns":{"S.A":"AT"}}`: snowflakeMinInterval,
		`{"tables":["S.A","S.B"],"cursor_columns":{"S.A":"AT"}}`:                 snowflakeMinInterval,
		`{"tables":["S.A","S.B"],"cursor_columns":{"S.A":"AT","S.B":"VERSION"}}`: 0,
		`[]`: snowflakeMinInterval,
	} {
		if got := floor.MinInterval(Source{Settings: json.RawMessage(settings)}); got != want {
			t.Errorf("MinInterval(%s) = %s, want %s", settings, got, want)
		}
	}
}

func TestSnowflakeChanges(t *testing.T) {
	ctx := context.Background()
	noSnowflakeWaits(t)
	reader := func(t *testing.T, f *snowflakeFake) (Kind, ChangeReader) {
		kind := snowflakeKindFor(t, f.serve(), Guard{AllowPrivate: true})
		return kind, kind.(ChangeReader)
	}
	discover := func(t *testing.T, kind Kind, src Source) []Table {
		t.Helper()
		d, err := kind.Discover(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		return d.Tables
	}

	t.Run("follows a table by its cursor column only where the plan allows", func(t *testing.T) {
		_, r := reader(t, newSnowflakeFake(t))
		settings := json.RawMessage(`{"cursor_columns":{"SALES.ORDERS":"ID"}}`)
		if r.Capture(Source{Settings: settings, Captures: everyCapture}, "SALES.ORDERS") != CaptureCursor ||
			r.Capture(Source{Settings: settings, Captures: everyCapture}, "SALES.CUSTOMERS") != CaptureFull ||
			r.Capture(Source{Settings: settings, Captures: []Capture{CaptureFull}}, "SALES.ORDERS") != CaptureFull {
			t.Fatal("Capture follows the wrong tables")
		}
	})

	// An integer cursor reads past the highest value it saw, and a second
	// read from there finds nothing; a row read twice changes nothing.
	t.Run("reads rows past an integer cursor", func(t *testing.T) {
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		kind, r := reader(t, f)
		src := snowflakeSource(t, kind, snowflakeSettings+`,"tables":["SALES.ORDERS"],"cursor_columns":{"SALES.ORDERS":"ID"}}`)
		tables := discover(t, kind, src)
		start, err := r.Start(ctx, src, tables)
		if err != nil || string(start.Cursor) != `{"tables":{"SALES.ORDERS":{"column":"ID","after":"3"}}}` {
			t.Fatalf("Start = (%s, %v)", start.Cursor, err)
		}
		f.mu.Lock()
		f.tables["SALES.ORDERS"].rows = append(f.tables["SALES.ORDERS"].rows, []*string{sv("4"), sv("1"), sv("1.00")})
		f.mu.Unlock()
		log := &mysqlChangeLog{}
		next, err := r.Changes(ctx, src, tables, start.Cursor, log)
		if err != nil || string(next) != `{"tables":{"SALES.ORDERS":{"column":"ID","after":"4"}}}` {
			t.Fatalf("Changes = (%s, %v)", next, err)
		}
		if got := log.upserts(t, "SALES.ORDERS", "ID"); len(got) != 1 || got["[4]"] != `{"ID":4,"CUSTOMER_ID":1,"TOTAL":"1.00"}` {
			t.Fatalf("upserts = %v", got)
		}
		// A table the sync then reads in full is asked nothing, and its next read
		// starts where this one's does.
		if got := nextReadInFull(t, r, src, tables, start.Cursor); got != string(next) {
			t.Fatalf("read in full: next = %s", got)
		}
		again := &mysqlChangeLog{}
		if _, err := r.Changes(ctx, src, tables, next, again); err != nil || len(again.changes) != 0 {
			t.Fatalf("a second read = (%d changes, %v)", len(again.changes), err)
		}
	})

	// A time cursor starts ChangeOverlap before the read: rows changed since
	// arrive, older ones don't.
	t.Run("reads rows past a time cursor", func(t *testing.T) {
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		kind, r := reader(t, f)
		src := snowflakeSource(t, kind, snowflakeSettings+`,"cursor_columns":{"SALES.CUSTOMERS":"UPDATED_AT"}}`)
		tables := discover(t, kind, src)
		start, err := r.Start(ctx, src, tables)
		if err != nil || !strings.Contains(string(start.Cursor), `"after":"2026-12-04T10:00:00.000000000+00:00"`) {
			t.Fatalf("Start = (%s, %v)", start.Cursor, err)
		}
		f.mu.Lock()
		changed := slices.Clone(f.tables["SALES.CUSTOMERS"].rows[0])
		changed[0], changed[5], changed[9] = sv("2"), sv("Grace"), sv(strconv.FormatInt(time.Date(2026, 12, 4, 10, 30, 0, 0, time.UTC).Unix(), 10))
		f.tables["SALES.CUSTOMERS"].rows = append(f.tables["SALES.CUSTOMERS"].rows, changed)
		f.mu.Unlock()
		log := &mysqlChangeLog{}
		if _, err := r.Changes(ctx, src, tables, start.Cursor, log); err != nil {
			t.Fatal(err)
		}
		if got := log.upserts(t, "SALES.CUSTOMERS", "ID"); len(got) != 1 || !strings.Contains(got["[2]"], `"NAME":"Grace"`) {
			t.Fatalf("upserts = %v", got)
		}
	})

	t.Run("reads a table in full when its cursor is new, changed or unreadable, or it has no key", func(t *testing.T) {
		f := newSnowflakeFake(t)
		snowflakeShop(f)
		kind, r := reader(t, f)
		src := snowflakeSource(t, kind, snowflakeSettings+`,"cursor_columns":{"SALES.ORDERS":"ID","SALES.AUDIT":"AT"}}`)
		// Discover refuses AUDIT's cursor, as it has no key; a key dropped
		// after setup still reads it in full.
		tables := discover(t, kind, snowflakeSource(t, kind, snowflakeSettings+`,"cursor_columns":{"SALES.ORDERS":"ID"}}`))
		for name, cursor := range map[string]string{
			"new":        `{"tables":{}}`,
			"changed":    `{"tables":{"SALES.ORDERS":{"column":"CUSTOMER_ID","after":"1"},"SALES.AUDIT":{"column":"BODY"}}}`,
			"unreadable": `{"tables":{"SALES.ORDERS":{"column":"ID","after":"x"},"SALES.AUDIT":{"column":"AT","after":"2026-12-04T10:00:00.000000000+00:00"}}}`,
		} {
			log := &mysqlChangeLog{}
			if _, err := r.Changes(ctx, src, tables, json.RawMessage(cursor), log); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if log.resets["SALES.ORDERS"] == "" || log.resets["SALES.AUDIT"] == "" || len(log.changes) != 0 {
				t.Fatalf("%s: resets = %v, changes = %d", name, log.resets, len(log.changes))
			}
		}
		if _, err := r.Changes(ctx, src, tables, json.RawMessage(`[`), &mysqlChangeLog{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("Changes of an unreadable cursor = %v", err)
		}
	})
}
