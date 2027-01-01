package connector

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	binlogdatapb "github.com/planetscale/vitess-types/gen/vitess/binlogdata/v22"
	querypb "github.com/planetscale/vitess-types/gen/vitess/query/v22"
	vtgatepb "github.com/planetscale/vitess-types/gen/vitess/vtgate/v22"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The VStream tests run against compose.test.yaml's vttestserver, a whole
// Vitess in one container, at the host HELIX_TEST_VITESS names (127.0.0.1),
// and skip without it.
const (
	testVitessKeyspace  = "foundry_vt"
	testVitessMySQLPort = 33577
	testVitessGRPCPort  = 33575
)

func vitessHost(t *testing.T) string {
	t.Helper()
	host := os.Getenv("HELIX_TEST_VITESS")
	if host == "" {
		t.Skip("HELIX_TEST_VITESS is not set (compose.test.yaml's vitess: 127.0.0.1)")
	}
	return host
}

// vitessKind is the MySQL kind with its VStream pointed at the test Vitess.
func vitessKind(t *testing.T, host string) *mysqlKind {
	t.Helper()
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql").(*mysqlKind)
	k.vtgate = func(DatabaseSettings) *vtgateTarget {
		return &vtgateTarget{Addr: fmt.Sprintf("%s:%d", host, testVitessGRPCPort), Plaintext: true}
	}
	return k
}

// stillVTGate is a vtgate of database, one shard to which nothing commits:
// each VStream sends the position the last one did.
func stillVTGate(t *testing.T, database string) func(DatabaseSettings) *vtgateTarget {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
		return stream.SendMsg(&vtgatepb.VStreamResponse{Events: []*binlogdatapb.VEvent{{Type: binlogdatapb.VEventType_VGTID,
			Vgtid: &binlogdatapb.VGtid{ShardGtids: []*binlogdatapb.ShardGtid{{Keyspace: database, Shard: "-", Gtid: "MySQL56/3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5"}}}}}})
	}))
	go func() { _ = server.Serve(listener) }() // ends with Stop
	t.Cleanup(server.Stop)
	return func(DatabaseSettings) *vtgateTarget {
		return &vtgateTarget{Addr: listener.Addr().String(), Plaintext: true}
	}
}

// vitessSource is a CDC source over the test keyspace.
func vitessSource(t *testing.T, kind Kind, host string) Source {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"host": host, "port": testVitessMySQLPort, "database": testVitessKeyspace,
		"user": "root", "disable_tls": true, "cdc": map[string]any{"enabled": true}})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := kind.Prepare(Source{Settings: raw, Secret: "vitess"})
	if err != nil {
		t.Fatal(err)
	}
	return Source{Settings: prepared, Secret: "vitess", ConnectorID: "conn_vstream", Captures: everyCapture}
}

// vitessTable creates a table of its own in the shared test keyspace, named
// for the test, and returns its name.
func vitessTable(t *testing.T, host, columns string) string {
	t.Helper()
	name := fmt.Sprintf("t_%d", time.Now().UnixNano())
	vitessExec(t, host, "CREATE TABLE "+name+" ("+columns+")")
	t.Cleanup(func() { vitessExec(t, host, "DROP TABLE IF EXISTS "+name) })
	return name
}

func vitessExec(t *testing.T, host string, statements ...string) {
	t.Helper()
	db, err := sql.Open("mysql", fmt.Sprintf("root@tcp(%s:%d)/%s", host, testVitessMySQLPort, testVitessKeyspace))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range statements {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func TestMySQLVStream(t *testing.T) {
	host := vitessHost(t)
	ctx := context.Background()
	kind := vitessKind(t, host)
	src := vitessSource(t, kind, host)

	// The copy starts after the position with no lock, so a write in between
	// is in both; the change read must leave the copy equal to the database.
	t.Run("converges on a write between the position and the copy", func(t *testing.T) {
		name := vitessTable(t, host, "id INT PRIMARY KEY, email VARCHAR(200) NOT NULL")
		table := Table{Name: name, PrimaryKey: []string{"id"}}
		vitessExec(t, host, "INSERT INTO "+name+" VALUES (1, 'a@example.com'), (2, 'b@example.com')")
		start, err := kind.Start(ctx, src, []Table{table})
		if err != nil {
			t.Fatal(err)
		}
		vitessExec(t, host, "INSERT INTO "+name+" VALUES (3, 'c@example.com')", "UPDATE "+name+" SET email = 'a2@example.com' WHERE id = 1")
		copied := mysqlFullRead(t, kind, src, name, "id")
		if len(copied) != 3 {
			t.Fatalf("copy has %d rows, want the write after the position in it", len(copied))
		}
		log := &mysqlChangeLog{}
		if _, err := kind.Changes(ctx, src, []Table{table}, start.Cursor, log); err != nil {
			t.Fatal(err)
		}
		if got, want := log.merge(t, name, copied, "id"), mysqlFullRead(t, kind, src, name, "id"); !maps.Equal(got, want) {
			t.Fatalf("merged = %v, want %v", got, want)
		}
	})

	// The merge compares rows by their bytes, so every change must arrive as
	// a full read encodes it, and a delete must carry the key the copy holds.
	t.Run("delivers inserts, updates, key changes and deletes as a full read encodes them", func(t *testing.T) {
		name := vitessTable(t, host, "id BIGINT UNSIGNED NOT NULL, code VARBINARY(8) NOT NULL, note TEXT, amount DECIMAL(10,2), PRIMARY KEY (id, code)")
		table := Table{Name: name, PrimaryKey: []string{"id", "code"}}
		vitessExec(t, host, "INSERT INTO "+name+" VALUES (1, 'a', 'one', 1.50), (18446744073709551615, 0x00ff, 'max', NULL), (3, 'c', NULL, 3.00)")
		start, err := kind.Start(ctx, src, []Table{table})
		if err != nil {
			t.Fatal(err)
		}
		copied := mysqlFullRead(t, kind, src, name, "id", "code")
		vitessExec(t, host,
			"INSERT INTO "+name+" VALUES (4, 'd', 'four', 4.00)",
			"UPDATE "+name+" SET note = 'max!' WHERE id = 18446744073709551615",
			"UPDATE "+name+" SET code = 'cc' WHERE id = 3",
			"DELETE FROM "+name+" WHERE id = 1")
		log := &mysqlChangeLog{}
		next, err := kind.Changes(ctx, src, []Table{table}, start.Cursor, log)
		if err != nil {
			t.Fatal(err)
		}
		if len(log.resets) != 0 {
			t.Fatalf("resets = %v, want the table followed", log.resets)
		}
		want := mysqlFullRead(t, kind, src, name, "id", "code")
		if got := log.merge(t, name, copied, "id", "code"); !maps.Equal(got, want) {
			t.Fatalf("merged = %v\nwant %v\ncopied %v\nupserts %v deletes %v", got, want, copied, log.upserts(t, name, "id", "code"), log.deletes(t, name, "id", "code"))
		}
		for key, row := range log.upserts(t, name, "id", "code") {
			if row != want[key] {
				t.Fatalf("upsert %s = %s, full read has %s", key, row, want[key])
			}
		}
		if got := log.deletes(t, name, "id", "code"); len(got) != 2 {
			t.Fatalf("deletes = %v, want id 1 and id 3's old key", got)
		}
		var cursor mysqlVStreamCursor
		if err := json.Unmarshal(next, &cursor); err != nil || len(cursor.VGTID) != 1 || !strings.Contains(cursor.CDC.Position, testVitessKeyspace+"/") {
			t.Fatalf("next cursor = %s (%v)", next, err)
		}

		// From the returned cursor, a read with nothing new changes nothing,
		// even past other tables' writes.
		other := vitessTable(t, host, "id INT PRIMARY KEY")
		vitessExec(t, host, "INSERT INTO "+other+" VALUES (1)")
		again := &mysqlChangeLog{}
		if _, err := kind.Changes(ctx, src, []Table{table}, next, again); err != nil {
			t.Fatal(err)
		}
		if len(again.changes) != 0 || len(again.resets) != 0 {
			t.Fatalf("second read wrote %d changes and %v resets, want none", len(again.changes), again.resets)
		}
	})

	t.Run("flushes keys part way through a long stream", func(t *testing.T) {
		name := vitessTable(t, host, "id INT PRIMARY KEY, v INT")
		table := Table{Name: name, PrimaryKey: []string{"id"}}
		start, err := kind.Start(ctx, src, []Table{table})
		if err != nil {
			t.Fatal(err)
		}
		rows := make([]string, mysqlPendingKeys+7)
		for i := range rows {
			rows[i] = fmt.Sprintf("(%d, %d)", i+1, i)
		}
		vitessExec(t, host, "INSERT INTO "+name+" VALUES "+strings.Join(rows, ", "))
		log := &mysqlChangeLog{}
		if _, err := kind.Changes(ctx, src, []Table{table}, start.Cursor, log); err != nil {
			t.Fatal(err)
		}
		if got := len(log.upserts(t, name, "id")); got != mysqlPendingKeys+7 {
			t.Fatalf("upserted %d rows, want %d", got, mysqlPendingKeys+7)
		}
	})

	// A DDL can change the columns a fetch reads, so its table is read in full.
	t.Run("reads a table in full after a DDL names it", func(t *testing.T) {
		name := vitessTable(t, host, "id INT PRIMARY KEY")
		table := Table{Name: name, PrimaryKey: []string{"id"}}
		start, err := kind.Start(ctx, src, []Table{table})
		if err != nil {
			t.Fatal(err)
		}
		vitessExec(t, host, "INSERT INTO "+name+" VALUES (1)", "ALTER TABLE "+name+" ADD COLUMN note TEXT")
		log := &mysqlChangeLog{}
		next, err := kind.Changes(ctx, src, []Table{table}, start.Cursor, log)
		if err != nil {
			t.Fatal(err)
		}
		if log.resets[name] != "schema" {
			t.Fatalf("resets = %v, want %s read in full", log.resets, name)
		}
		var cursor mysqlVStreamCursor
		if json.Unmarshal(next, &cursor) != nil || !strings.Contains(cursor.CDC.LastReset, name) {
			t.Fatalf("cdc status = %+v, want the reset named", cursor.CDC)
		}
	})

	t.Run("reads a table without a primary key in full and moves the cursor on", func(t *testing.T) {
		name := vitessTable(t, host, "v INT")
		table := Table{Name: name}
		start, err := kind.Start(ctx, src, []Table{table})
		if err != nil {
			t.Fatal(err)
		}
		vitessExec(t, host, "INSERT INTO "+name+" VALUES (1)")
		log := &mysqlChangeLog{}
		next, err := kind.Changes(ctx, src, []Table{table}, start.Cursor, log)
		if err != nil {
			t.Fatal(err)
		}
		if log.resets[name] != "no primary key" || len(log.changes) != 0 {
			t.Fatalf("resets = %v, changes = %d", log.resets, len(log.changes))
		}
		if string(next) == string(start.Cursor) {
			t.Fatal("cursor stayed put while every table was read in full")
		}
	})

	// A "current" stream sends its position at once, so a database nobody
	// writes to still starts and tests.
	t.Run("reads the position of a database nobody is writing to", func(t *testing.T) {
		s := DatabaseSettings{Host: host, Port: testVitessMySQLPort, Database: testVitessKeyspace, User: "root", DisableTLS: true}
		gate := kind.gate(s)
		started := time.Now()
		first, err := kind.vstreamCurrent(ctx, gate, s, src.Secret)
		if err != nil {
			t.Fatal(err)
		}
		second, err := kind.vstreamCurrent(ctx, gate, s, src.Secret)
		if err != nil {
			t.Fatal(err)
		}
		if vstreamPosition(first) != vstreamPosition(second) || time.Since(started) > 10*time.Second {
			t.Fatalf("positions %v then %v in %s, want the same one at once", first, second, time.Since(started))
		}
	})

	t.Run("asks for a full read when the cursor is not a VStream's", func(t *testing.T) {
		for _, cursor := range []string{`{"file":"binlog.000003","offset":4}`, `not json`, `{"vgtid":[]}`} {
			if _, err := kind.Changes(ctx, src, nil, json.RawMessage(cursor), &mysqlChangeLog{}); !errors.Is(err, ErrCursorExpired) {
				t.Fatalf("Changes(%s) = %v, want the cursor expired", cursor, err)
			}
		}
	})

	t.Run("reads in full when the keyspace's shards changed", func(t *testing.T) {
		cursor := `{"vgtid":[{"keyspace":"foundry_vt","shard":"-80","gtid":"MySQL56/x:1"},{"keyspace":"foundry_vt","shard":"80-","gtid":"MySQL56/x:1"}]}`
		_, err := kind.Changes(ctx, src, []Table{{Name: "t", PrimaryKey: []string{"id"}}}, json.RawMessage(cursor), &mysqlChangeLog{})
		var lost *PositionLostError
		if !errors.As(err, &lost) || !strings.Contains(lost.Reason, "shards") {
			t.Fatalf("err = %v, want the position lost to a reshard", err)
		}
	})

	t.Run("a customer's test proves the stream", func(t *testing.T) {
		vitessTable(t, host, "id INT PRIMARY KEY") // a database with no table is refused first
		if _, err := kind.Discover(ctx, Source{Settings: src.Settings, Secret: src.Secret}); err != nil {
			t.Fatalf("Discover = %v", err)
		}
		closed := vitessKind(t, host)
		closed.vtgate = func(DatabaseSettings) *vtgateTarget { return &vtgateTarget{Addr: host + ":1", Plaintext: true} }
		var refusal *RefusedError
		if _, err := closed.Discover(ctx, Source{Settings: src.Settings, Secret: src.Secret}); !errors.As(err, &refusal) {
			t.Fatalf("Discover = %v, want the stream refused", err)
		}
	})

	// The VStream is where Vitess's 64 MiB cap bit: its full read pages.
	t.Run("pages a full read through vtgate", func(t *testing.T) {
		smallPages(t, 3)
		name := vitessTable(t, host, "id INT PRIMARY KEY, v VARCHAR(10)")
		vitessExec(t, host, "INSERT INTO "+name+" VALUES (1, 'a'), (2, 'b'), (3, 'c'), (4, 'd'), (5, 'e'), (6, 'f'), (7, 'g'), (8, 'h'), (9, 'i'), (10, 'j')")
		if got := mysqlPagedRead(t, kind, src, name, "id"); len(got) != 10 {
			t.Fatalf("read %d rows, want 10", len(got))
		}
	})
	// Vitess reads a bound unsigned integer over 2^63 as negative, so a page
	// past such a key would start again from the first row.
	t.Run("pages past unsigned keys over 2^63 through vtgate", func(t *testing.T) {
		smallPages(t, 2)
		name := vitessTable(t, host, "id BIGINT UNSIGNED PRIMARY KEY")
		vitessExec(t, host, "INSERT INTO "+name+" VALUES (1), (9223372036854775807), (9223372036854775808), (18446744073709551614), (18446744073709551615)")
		if got := mysqlPagedRead(t, kind, src, name, "id"); len(got) != 5 {
			t.Fatalf("read %v, want the 5 rows once each", got)
		}
	})
}

func TestMySQLVStreamCapture(t *testing.T) {
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "mysql").(*mysqlKind)
	for host, want := range map[string]bool{
		"aws.connect.psdb.cloud":      true,
		"US-EAST.CONNECT.PSDB.CLOUD.": true,
		"psdb.cloud.example.com":      false,
		"notpsdb.cloud":               false,
		"db.example.com":              false,
	} {
		gate := kind.gate(DatabaseSettings{Host: host})
		if (gate != nil) != want {
			t.Errorf("gate(%s) = %+v, want PlanetScale %v", host, gate, want)
		}
		if gate != nil && (gate.Addr != host+":443" || gate.Cells == "" || gate.Plaintext) {
			t.Errorf("gate(%s) = %+v, want port 443 of the same host", host, gate)
		}
	}
	// The VStream is log capture: the plan decides, as for the binlog.
	settings := json.RawMessage(`{"host":"aws.connect.psdb.cloud","cdc":{"enabled":true}}`)
	if got := kind.Capture(Source{Settings: settings, Captures: everyCapture}, "t"); got != CaptureLog {
		t.Fatalf("Capture = %s, want log", got)
	}
	if got := kind.Capture(Source{Settings: settings, Captures: []Capture{CaptureFull, CaptureCursor}}, "t"); got != CaptureFull {
		t.Fatalf("Capture without the plan's log = %s, want full", got)
	}
}

func TestVStreamPositions(t *testing.T) {
	const a, b = "0e5f2a7c-1111-11ee-8000-000000000001", "0e5f2a7c-2222-11ee-8000-000000000002"
	for _, c := range []struct {
		at, target string
		want       bool
	}{
		{"MySQL56/" + a + ":1-10", "MySQL56/" + a + ":1-10", true},
		{"MySQL56/" + a + ":1-11", "MySQL56/" + a + ":1-10", true},
		{"MySQL56/" + a + ":1-9", "MySQL56/" + a + ":1-10", false},
		{"MySQL56/" + a + ":1-10," + b + ":1-3", "MySQL56/" + a + ":1-10", true},
		{"MySQL56/" + a + ":1-10", "MySQL56/" + a + ":1-10," + b + ":1", false},
		{"FilePos/binlog.000001:4", "FilePos/binlog.000001:4", true},
		{"FilePos/binlog.000001:9", "FilePos/binlog.000001:4", false},
		{"MySQL56/not-a-set", "MySQL56/" + a + ":1", false},
	} {
		if got := vstreamGTIDAtLeast(c.at, c.target); got != c.want {
			t.Errorf("vstreamGTIDAtLeast(%s, %s) = %v, want %v", c.at, c.target, got, c.want)
		}
	}
	at := []vstreamShard{{Keyspace: "k", Shard: "-80", GTID: "MySQL56/" + a + ":1-5"}, {Keyspace: "k", Shard: "80-", GTID: "MySQL56/" + b + ":1-5"}}
	if !vstreamReached(at, at[:1]) || vstreamReached(at[:1], at) {
		t.Error("vstreamReached must require every shard the target names")
	}
	if !sameShards(at, []vstreamShard{at[1], at[0]}) || sameShards(at, at[:1]) {
		t.Error("sameShards must compare shard sets in any order")
	}
	if got := vstreamPosition(at); got != "k/-80@MySQL56/"+a+":1-5 k/80-@MySQL56/"+b+":1-5" {
		t.Errorf("vstreamPosition = %q", got)
	}
	if vgtid := vstreamShards(&binlogdatapb.VGtid{ShardGtids: []*binlogdatapb.ShardGtid{{Keyspace: "k", Shard: "0", Gtid: "g"}}}); len(vgtid) != 1 || vgtid[0].GTID != "g" {
		t.Errorf("vstreamShards = %+v", vgtid)
	}
}

func TestVStreamValues(t *testing.T) {
	values := vstreamValues(&querypb.Row{Lengths: []int64{1, -1, 3, 0, 9}, Values: []byte("7abc")})
	if string(values[0]) != "7" || values[1] != nil || string(values[2]) != "abc" || values[3] == nil || len(values[3]) != 0 || values[4] != nil {
		t.Fatalf("values = %q, want 7, NULL, abc, empty and a length past the row dropped", values)
	}
	for _, c := range []struct {
		column mysqlColumn
		raw    string
		want   any
	}{
		{mysqlColumn{DataType: "bigint", Unsigned: true}, "18446744073709551615", uint64(18446744073709551615)},
		{mysqlColumn{DataType: "int"}, "-5", int64(-5)},
		{mysqlColumn{DataType: "int"}, "x", nil},
		{mysqlColumn{DataType: "decimal"}, "1.50", "1.50"},
	} {
		if got := vstreamKeyValue(c.column, []byte(c.raw)); got != c.want {
			t.Errorf("vstreamKeyValue(%+v, %s) = %#v, want %#v", c.column, c.raw, got, c.want)
		}
	}
	if got, ok := vstreamKeyValue(mysqlColumn{DataType: "varbinary"}, []byte{0, 1}).([]byte); !ok || len(got) != 2 {
		t.Errorf("vstreamKeyValue(varbinary) = %v, want the bytes", got)
	}
	if vitessKeyspace("shop@replica") != "shop" || vitessKeyspace("shop") != "shop" {
		t.Error("vitessKeyspace must drop a tablet type")
	}
	if vstreamTable("ks.orders", "ks") != "orders" || vstreamTable("orders", "ks") != "orders" {
		t.Error("vstreamTable must drop vtgate's keyspace prefix")
	}
}

func TestVStreamFailure(t *testing.T) {
	var refusal *RefusedError
	var lost *PositionLostError
	for _, c := range []struct {
		err   error
		check func(error) bool
	}{
		{status.Error(codes.Unknown, "Cannot replicate because the source purged required binary logs"), func(err error) bool { return errors.As(err, &lost) }},
		{status.Error(codes.Unauthenticated, "bad password"), func(err error) bool {
			return errors.As(err, &refusal) && strings.Contains(refusal.Message, "password")
		}},
		{status.Error(codes.Unavailable, "connection refused"), func(err error) bool {
			return errors.As(err, &refusal) && strings.Contains(refusal.Message, "could not reach")
		}},
		{status.Error(codes.Internal, "boom"), func(err error) bool { return errors.As(err, &refusal) }},
		{status.Error(codes.InvalidArgument, "GTIDSet Mismatch: requested source position:x, current target vrep position: y"), func(err error) bool {
			return errors.As(err, &lost) && strings.Contains(lost.Reason, "history")
		}},
		{errVStreamIdle, func(err error) bool { return errors.Is(err, errVStreamIdle) && !errors.As(err, &refusal) }},
		{ErrCursorExpired, func(err error) bool { return errors.Is(err, ErrCursorExpired) }},
		{fmt.Errorf("dial: %w", ErrPrivateAddress), func(err error) bool { return errors.As(err, new(*InvalidError)) }},
	} {
		if got := vstreamFailure(c.err); !c.check(got) {
			t.Errorf("vstreamFailure(%v) = %v", c.err, got)
		}
	}
	auth := vstreamBasicAuth{header: "Basic x", secure: true}
	if md, _ := auth.GetRequestMetadata(context.Background()); md["authorization"] != "Basic x" || !auth.RequireTransportSecurity() {
		t.Error("basic auth must send its header and ask for TLS")
	}
}

// Events a healthy vtgate doesn't send still leave the read safe: a table
// whose key can't be read from its rows is read in full.
func TestVStreamEvents(t *testing.T) {
	ctx := context.Background()
	columns := []mysqlColumn{{Name: "id", DataType: "int"}, {Name: "v", DataType: "text"}}
	read := func() (*mysqlBinlogRead, *mysqlChangeLog) {
		log := &mysqlChangeLog{}
		return newMySQLKeyRead(nil, "ks", log, []Table{{Name: "t", PrimaryKey: []string{"id"}}}, map[string][]mysqlColumn{"t": columns}, mysqlCursorVersion), log
	}
	row := func(values ...string) *querypb.Row {
		r := &querypb.Row{}
		for _, v := range values {
			if v == "NULL" {
				r.Lengths = append(r.Lengths, -1)
				continue
			}
			r.Lengths, r.Values = append(r.Lengths, int64(len(v))), append(r.Values, v...)
		}
		return r
	}
	fieldsOf := func(names ...string) *binlogdatapb.FieldEvent {
		ev := &binlogdatapb.FieldEvent{TableName: "ks.t"}
		for _, n := range names {
			ev.Fields = append(ev.Fields, &querypb.Field{Name: n})
		}
		return ev
	}

	t.Run("records the key of each image, skipping one without it", func(t *testing.T) {
		r, log := read()
		fields := map[string]*vstreamFields{}
		r.vstreamFields(fields, fieldsOf("v", "id"))
		r.vstreamFields(fields, &binlogdatapb.FieldEvent{TableName: "ks.other"})
		err := r.vstreamRows(ctx, fields, &binlogdatapb.RowEvent{TableName: "ks.t", RowChanges: []*binlogdatapb.RowChange{
			{Before: row("x", "1"), After: row("y", "NULL")},
			{After: row("z", "2")},
		}})
		if err != nil || len(log.resets) != 0 {
			t.Fatalf("err = %v, resets = %v", err, log.resets)
		}
		if got := r.tables["t"].pending; len(got) != 2 || got["[1]"].args[0] != int64(1) || got["[2]"].args[0] != int64(2) {
			t.Fatalf("pending = %+v, want keys 1 and 2", got)
		}
		if err := r.vstreamRows(ctx, fields, &binlogdatapb.RowEvent{TableName: "ks.other"}); err != nil {
			t.Fatal(err)
		}
	})
	// proto3 leaves Values out when every value is empty: an empty key is still a key.
	t.Run("follows an empty string key", func(t *testing.T) {
		log := &mysqlChangeLog{}
		r := newMySQLKeyRead(nil, "ks", log, []Table{{Name: "tags", PrimaryKey: []string{"name"}}},
			map[string][]mysqlColumn{"tags": {{Name: "name", DataType: "varchar", Charset: "utf8mb4"}}}, mysqlCursorVersion)
		fields := map[string]*vstreamFields{}
		r.vstreamFields(fields, &binlogdatapb.FieldEvent{TableName: "ks.tags", Fields: []*querypb.Field{{Name: "name"}}})
		err := r.vstreamRows(ctx, fields, &binlogdatapb.RowEvent{TableName: "ks.tags",
			RowChanges: []*binlogdatapb.RowChange{{After: &querypb.Row{Lengths: []int64{0}}}}})
		if err != nil || len(log.resets) != 0 {
			t.Fatalf("err = %v, resets = %v", err, log.resets)
		}
		if _, ok := r.tables["tags"].pending[`[""]`]; !ok {
			t.Fatalf("pending = %v, want the empty key", r.tables["tags"].pending)
		}
	})
	t.Run("reads in full when the stream drops a key column", func(t *testing.T) {
		r, log := read()
		r.vstreamFields(map[string]*vstreamFields{}, fieldsOf("v"))
		if log.resets["t"] != "columns" {
			t.Fatalf("resets = %v", log.resets)
		}
	})
	t.Run("reads in full when rows arrive before their columns", func(t *testing.T) {
		r, log := read()
		if err := r.vstreamRows(ctx, map[string]*vstreamFields{}, &binlogdatapb.RowEvent{TableName: "ks.t"}); err != nil || log.resets["t"] != "columns" {
			t.Fatalf("err = %v, resets = %v", err, log.resets)
		}
	})
	t.Run("reads in full when a key value isn't an integer", func(t *testing.T) {
		r, log := read()
		fields := map[string]*vstreamFields{}
		r.vstreamFields(fields, fieldsOf("id", "v"))
		err := r.vstreamRows(ctx, fields, &binlogdatapb.RowEvent{TableName: "ks.t", RowChanges: []*binlogdatapb.RowChange{{After: row("one", "v")}}})
		if err != nil || log.resets["t"] != "key type" {
			t.Fatalf("err = %v, resets = %v", err, log.resets)
		}
	})
}

// A table with no key to page by is read in one statement, which Vitess
// refuses past its row limit (PlanetScale's 100,000; vttestserver's 10,000)
// inside a transaction: outside one, in its OLAP workload, it streams.
func TestMySQLVitessKeylessFullRead(t *testing.T) {
	host := vitessHost(t)
	kind := vitessKind(t, host)
	name := vitessTable(t, host, "n INT NOT NULL, note VARCHAR(20)")
	const rows = 12000
	values := make([]string, rows)
	for i := range values {
		values[i] = fmt.Sprintf("(%d, 'row')", i)
	}
	vitessExec(t, host, "INSERT INTO "+name+" VALUES "+strings.Join(values, ", "))
	raw, err := json.Marshal(map[string]any{"host": host, "port": testVitessMySQLPort, "database": testVitessKeyspace,
		"user": "root", "disable_tls": true})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := kind.Prepare(Source{Settings: raw, Secret: "vitess"})
	if err != nil {
		t.Fatal(err)
	}
	src := Source{Settings: prepared, Secret: "vitess", Captures: everyCapture}
	if got := mysqlFullRead(t, kind, src, name, "n"); len(got) != rows {
		t.Fatalf("read %d rows, want %d", len(got), rows)
	}
}
