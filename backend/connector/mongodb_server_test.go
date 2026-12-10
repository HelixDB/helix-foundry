package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// mongoServer is compose.test.yaml's replica set (HELIX_TEST_MONGODB, signed
// in as root) with a fresh database the test drops after; it skips without
// it.
func mongoServer(t *testing.T) (*mongo.Client, *mongo.Database, string) {
	t.Helper()
	uri := os.Getenv("HELIX_TEST_MONGODB")
	if uri == "" {
		t.Skip("HELIX_TEST_MONGODB is not set (compose.test.yaml's mongodb: mongodb://helix:helix@127.0.0.1:27018/)")
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	name := fmt.Sprintf("connector_test_%d", time.Now().UnixNano())
	db := client.Database(name)
	t.Cleanup(func() {
		// Users and roles live in admin: a dropped database keeps them.
		_ = db.RunCommand(context.Background(), bson.D{{Key: "dropAllUsersFromDatabase", Value: 1}}).Err()
		_ = db.RunCommand(context.Background(), bson.D{{Key: "dropAllRolesFromDatabase", Value: 1}}).Err()
		_ = db.Drop(context.Background())
	})
	host := strings.SplitN(strings.SplitN(uri, "@", 2)[1], "/", 2)[0]
	return client, db, host
}

func mongoExec(t *testing.T, db *mongo.Database, cmd bson.D) {
	t.Helper()
	if err := db.RunCommand(t.Context(), cmd).Err(); err != nil {
		t.Fatalf("%v: %v", cmd, err)
	}
}

func mongoInsert(t *testing.T, coll *mongo.Collection, docs ...any) {
	t.Helper()
	if _, err := coll.InsertMany(t.Context(), docs); err != nil {
		t.Fatal(err)
	}
}

// discoverMongoDB prepares settings for user and discovers with them, as a
// test of new settings does.
func discoverMongoDB(t *testing.T, k *mongodbKind, settings, secret string) (Source, Discovery, error) {
	t.Helper()
	prepared, err := k.Prepare(Source{Settings: json.RawMessage(settings), Secret: secret})
	if err != nil {
		t.Fatalf("Prepare(%s): %v", settings, err)
	}
	src := Source{Settings: prepared, Secret: secret, Captures: []Capture{CaptureFull, CaptureCursor, CaptureEvents, CaptureLog}}
	d, err := k.Discover(t.Context(), src)
	if err == nil {
		src.Settings = d.Settings
	}
	return src, d, err
}

func tableOf(t *testing.T, d Discovery, name string) Table {
	t.Helper()
	i := slices.IndexFunc(d.Tables, func(x Table) bool { return x.Name == name })
	if i < 0 {
		t.Fatalf("no table %s in %v", name, tableNames(d))
	}
	return d.Tables[i]
}

// TestMongoDBServer runs the kind against a real replica set: Discover's
// tables, columns and refusals, a full read's rows, and change reads by
// change stream and by cursor field, through to a dropped database.
func TestMongoDBServer(t *testing.T) {
	_, db, host := mongoServer(t)
	ctx := t.Context()
	name := db.Name()
	past := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ids := []bson.ObjectID{bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()}
	uid := bson.Binary{Subtype: bson.TypeBinaryUUID, Data: []byte("0123456789abcdef")}
	mongoInsert(t, db.Collection("customers"),
		bson.D{{Key: "_id", Value: ids[0]}, {Key: "name", Value: "Acme"}, {Key: "status", Value: "active"}, {Key: "balance", Value: must(bson.ParseDecimal128("1200.50"))},
			{Key: "address", Value: bson.D{{Key: "city", Value: "Leeds"}, {Key: "zip", Value: "LS1"}}}, {Key: "tags", Value: bson.A{"b2b", "eu"}},
			{Key: "uid", Value: uid}, {Key: "updatedAt", Value: past}},
		bson.D{{Key: "_id", Value: ids[1]}, {Key: "name", Value: "Globex"}, {Key: "status", Value: int32(2)}, {Key: "balance", Value: int32(7)},
			{Key: "updatedAt", Value: past}},
		bson.D{{Key: "_id", Value: ids[2]}, {Key: "name", Value: "Initech"}, {Key: "updatedAt", Value: past}})
	mongoInsert(t, db.Collection("orders"),
		bson.D{{Key: "_id", Value: int32(1)}, {Key: "total", Value: 10.5}, {Key: "version", Value: int64(1)}, {Key: "updatedAt", Value: past}},
		bson.D{{Key: "_id", Value: int32(2)}, {Key: "total", Value: int32(20)}, {Key: "version", Value: int64(3)}, {Key: "updatedAt", Value: past}})
	mongoExec(t, db, bson.D{{Key: "create", Value: "big_customers"}, {Key: "viewOn", Value: "customers"}, {Key: "pipeline", Value: bson.A{}}})
	mongoExec(t, db, bson.D{{Key: "create", Value: "metrics"}, {Key: "timeseries", Value: bson.D{{Key: "timeField", Value: "at"}}}})
	mongoExec(t, db, bson.D{{Key: "createUser", Value: "reader"}, {Key: "pwd", Value: "reader-pw"}, {Key: "roles", Value: bson.A{"read"}}})
	mongoExec(t, db, bson.D{{Key: "createRole", Value: "nostream"}, {Key: "roles", Value: bson.A{}}, {Key: "privileges", Value: bson.A{
		bson.D{{Key: "resource", Value: bson.D{{Key: "db", Value: name}, {Key: "collection", Value: ""}}},
			{Key: "actions", Value: bson.A{"find", "listCollections", "listIndexes"}}}}}})
	mongoExec(t, db, bson.D{{Key: "createUser", Value: "nostream"}, {Key: "pwd", Value: "nostream-pw"}, {Key: "roles", Value: bson.A{"nostream"}}})
	mongoExec(t, db, bson.D{{Key: "createUser", Value: "nobody"}, {Key: "pwd", Value: "nobody-pw"}, {Key: "roles", Value: bson.A{}}})
	mongoExec(t, db, bson.D{{Key: "createUser", Value: "empty"}, {Key: "pwd", Value: "empty-pw"},
		{Key: "roles", Value: bson.A{bson.D{{Key: "role", Value: "read"}, {Key: "db", Value: name + "_empty"}}}}})
	k := newMongoDBKind(Guard{AllowPrivate: true})
	settings := func(user, extra string) string {
		return fmt.Sprintf(`{"uri":"mongodb://%s@%s/?authSource=%s","databases":[%q]%s}`, user, host, name, name, extra)
	}

	src, d, err := discoverMongoDB(t, k, settings("reader", ""), "reader-pw")
	if err != nil {
		t.Fatal(err)
	}
	if got := tableNames(d); !slices.Equal(got, []string{name + ".customers", name + ".orders"}) {
		t.Fatalf("tables = %v", got)
	}
	if !slices.Equal(d.Unavailable, []Unavailable{
		{Name: name + ".big_customers", Reason: "a view; Helix reads collections, so choose the ones it is built on"},
		{Name: name + ".metrics", Reason: "a time series collection, which Helix doesn't read"},
	}) {
		t.Fatalf("unavailable = %+v", d.Unavailable)
	}
	customers := tableOf(t, d, name+".customers")
	if !reflect.DeepEqual(customers.Columns, []Column{{Name: "_id", Type: "objectId"}, {Name: "name", Type: "string"}, {Name: "status", Type: "string", Nullable: true},
		{Name: "balance", Type: "decimal", Nullable: true}, {Name: "address", Type: "object", Nullable: true}, {Name: "tags", Type: "array", Nullable: true},
		{Name: "uid", Type: "uuid", Nullable: true}, {Name: "updatedAt", Type: "date"}}) || !slices.Equal(customers.PrimaryKey, []string{"_id"}) ||
		customers.EstimatedRows == nil || *customers.EstimatedRows != 3 || len(customers.Preview) != 3 {
		t.Fatalf("customers = %+v", customers)
	}
	var settled MongoDBSettings
	if err := json.Unmarshal(d.Settings, &settled); err != nil || !settled.ChangeStreams {
		t.Fatalf("settings = %s, %v", d.Settings, err)
	}
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "in the 1000 documents sampled per collection, "+name+".customers.status holds string, int") {
		t.Fatalf("warnings = %q", d.Warnings)
	}

	// The refusals a test meets.
	_, _, err = discoverMongoDB(t, k, settings("reader", ""), "wrong")
	var authErr *AuthError
	if !errors.As(err, &authErr) || !strings.Contains(err.Error(), "MongoDB refused the sign-in") {
		t.Fatalf("wrong password = %v", err)
	}
	if _, d, err := discoverMongoDB(t, k, settings("nostream", ""), "nostream-pw"); err != nil || len(d.Tables) != 2 ||
		!strings.Contains(strings.Join(d.Warnings, "\n"), "the user may not open change streams on database "+name+" (the read role allows it), so 2 collections") {
		t.Fatalf("no change streams = (%q, %v)", d.Warnings, err)
	} else if fresh := (MongoDBSettings{}); json.Unmarshal(d.Settings, &fresh) != nil || fresh.ChangeStreams {
		t.Fatalf("no change streams settings = %s", d.Settings)
	}
	if _, d, err := discoverMongoDB(t, k, settings("nobody", ""), "nobody-pw"); err != nil || len(d.Tables) != 0 ||
		!slices.ContainsFunc(d.Unavailable, func(u Unavailable) bool { return u.Name == name && strings.Contains(u.Reason, "the read role") }) {
		t.Fatalf("no privileges = (%+v, %v)", d, err)
	}
	// A sync refuses rather than read the database as empty: the user losing
	// its role would drop every table.
	if nobody, _, err := discoverMongoDB(t, k, settings("nobody", ""), "nobody-pw"); err == nil {
		nobody.ForSync = true
		var refusedErr *RefusedError
		if _, err := k.Discover(ctx, nobody); !errors.As(err, &refusedErr) || !strings.Contains(err.Error(), "the user may not list the collections of "+name) {
			t.Fatalf("a sync without privileges = %v", err)
		}
	}
	// A database the user may read that holds nothing: listed for a test,
	// refused for a sync.
	emptySettings := fmt.Sprintf(`{"uri":"mongodb://empty@%s/?authSource=%s","databases":[%q]}`, host, name, name+"_empty")
	if empty, d, err := discoverMongoDB(t, k, emptySettings, "empty-pw"); err != nil || len(d.Tables) != 0 ||
		!slices.Equal(d.Unavailable, []Unavailable{{Name: name + "_empty", Reason: "no collection the user can read; check the database's name and that the user has the read role on it"}}) {
		t.Fatalf("empty database = (%+v, %v)", d, err)
	} else if empty.ForSync = true; true {
		if _, err := k.Discover(ctx, empty); err == nil || !strings.Contains(err.Error(), "database "+name+"_empty holds no collection the user can read") {
			t.Fatalf("a sync of an empty database = %v", err)
		}
	}
	if _, _, err := discoverMongoDB(t, k, settings("reader", fmt.Sprintf(`,"tables":[%q]`, name+".nope")), "reader-pw"); err == nil ||
		!strings.Contains(err.Error(), "is not in this deployment") {
		t.Fatalf("missing collection = %v", err)
	}
	if _, _, err := discoverMongoDB(t, k, settings("reader", fmt.Sprintf(`,"cursor_fields":{%q:"name"}`, name+".orders")), "reader-pw"); err == nil ||
		!strings.Contains(err.Error(), "has no field name in its sample") {
		t.Fatalf("missing cursor field = %v", err)
	}
	if _, _, err := discoverMongoDB(t, k, settings("reader", fmt.Sprintf(`,"cursor_fields":{%q:"name"}`, name+".customers")), "reader-pw"); err == nil ||
		!strings.Contains(err.Error(), "holds string") {
		t.Fatalf("text cursor field = %v", err)
	}
	if _, err := newMongoDBKind(Guard{}).Discover(ctx, src); err == nil || !strings.Contains(err.Error(), "not on the public internet") {
		t.Fatalf("private host through the hosted guard = %v", err)
	}

	// A full read writes every document as its row.
	var sink rowSink
	written, err := k.Sync(ctx, src, customers, &sink)
	if err != nil || len(sink.rows) != 3 || len(written.Columns) != len(customers.Columns) {
		t.Fatalf("sync = (%d rows, %+v, %v)", len(sink.rows), written.Columns, err)
	}
	acme := sink.rows[slices.IndexFunc(sink.rows, func(r map[string]any) bool { return r["name"] == "Acme" })]
	if acme["_id"] != ids[0].Hex() || acme["balance"] != "1200.50" || acme["status"] != "active" || acme["updatedAt"] != "2026-01-02T03:04:05.000Z" ||
		acme["uid"] != "30313233-3435-3637-3839-616263646566" || fmt.Sprint(acme["address"]) != "map[city:Leeds zip:LS1]" || fmt.Sprint(acme["tags"]) != "[b2b eu]" {
		t.Fatalf("acme = %v", acme)
	}
	if globex := sink.rows[slices.IndexFunc(sink.rows, func(r map[string]any) bool { return r["name"] == "Globex" })]; globex["status"] != "2" || globex["balance"] != "7" {
		t.Fatalf("globex = %v", globex)
	}
	// A field the sample didn't see is read as text and added to the columns.
	mongoInsert(t, db.Collection("customers"), bson.D{{Key: "_id", Value: bson.NewObjectID()}, {Key: "name", Value: "Hooli"}, {Key: "late", Value: int32(9)}})
	sink = rowSink{}
	if written, err = k.Sync(ctx, src, customers, &sink); err != nil || !reflect.DeepEqual(written.Columns[len(written.Columns)-1], Column{Name: "late", Type: "string", Nullable: true}) ||
		len(customers.Columns) != 8 {
		t.Fatalf("late field = (%+v, %v)", written.Columns, err)
	}

	// Change streams: the token is taken before the full read, and the next
	// read writes what changed after it.
	reader := ChangeReader(k)
	tables := d.Tables
	for _, tbl := range tables {
		if c := reader.Capture(src, tbl.Name); c != CaptureLog {
			t.Fatalf("Capture(%s) = %s", tbl.Name, c)
		}
	}
	start, err := reader.Start(ctx, src, tables)
	if err != nil {
		t.Fatal(err)
	}
	var cur mongodbCursor
	if err := json.Unmarshal(start.Cursor, &cur); err != nil || cur.Streams[name].Token == nil ||
		!slices.Equal(cur.Streams[name].Collections, []string{"customers", "orders"}) || cur.CDC == nil {
		t.Fatalf("start = %s, %v", start.Cursor, err)
	}
	newID := bson.NewObjectID()
	mongoInsert(t, db.Collection("customers"), bson.D{{Key: "_id", Value: newID}, {Key: "name", Value: "Umbrella"}, {Key: "updatedAt", Value: time.Now()}})
	if _, err := db.Collection("customers").UpdateOne(ctx, bson.D{{Key: "_id", Value: ids[1]}}, bson.D{{Key: "$set", Value: bson.D{{Key: "name", Value: "Globex Corp"}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("customers").DeleteOne(ctx, bson.D{{Key: "_id", Value: ids[2]}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("orders").ReplaceOne(ctx, bson.D{{Key: "_id", Value: int32(1)}}, bson.D{{Key: "total", Value: 11.5}, {Key: "version", Value: int64(2)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("unread").InsertOne(ctx, bson.D{{Key: "x", Value: 1}}); err != nil {
		t.Fatal(err)
	}
	w := &mongoChanges{}
	next, err := reader.Changes(ctx, src, tables, start.Cursor, w)
	if err != nil {
		t.Fatal(err)
	}
	upserted := func(table string) []string {
		var names []string
		for _, r := range w.upserts[table] {
			names = append(names, fmt.Sprintf("%v:%v:%v", r["_id"], r["name"], r["total"]))
		}
		return names
	}
	if got := upserted(name + ".customers"); !slices.Equal(got, []string{newID.Hex() + ":Umbrella:<nil>", ids[1].Hex() + ":Globex Corp:<nil>"}) {
		t.Fatalf("customers upserts = %v", got)
	}
	if got := upserted(name + ".orders"); !slices.Equal(got, []string{"1:<nil>:11.5"}) {
		t.Fatalf("orders upserts = %v", got)
	}
	if !slices.Equal(w.deletes[name+".customers"], []string{`{"_id":"` + ids[2].Hex() + `"}`}) || len(w.resets) != 0 || len(w.upserts) != 2 {
		t.Fatalf("deletes = %v, resets = %v", w.deletes, w.resets)
	}
	// Nothing new: the next read writes nothing, and resumes later still.
	w = &mongoChanges{}
	again, err := reader.Changes(ctx, src, tables, next, w)
	if err != nil || len(w.upserts) != 0 || len(w.deletes) != 0 {
		t.Fatalf("idle read = (%v, %v, %v)", w.upserts, w.deletes, err)
	}
	// A dropped collection is read in full; a collection newly followed too.
	if err := db.Collection("orders").Drop(ctx); err != nil {
		t.Fatal(err)
	}
	w = &mongoChanges{}
	withUnread := append(slices.Clone(tables), Table{Name: name + ".unread", PrimaryKey: []string{"_id"}, Columns: []Column{{Name: "_id", Type: "objectId"}}})
	if _, err := reader.Changes(ctx, src, withUnread, again, w); err != nil || !slices.Equal(w.resets, []string{name + ".unread", name + ".orders"}) {
		t.Fatalf("dropped = (%v, %v)", w.resets, err)
	}
	// A token MongoDB can't read asks for a full read. (A token the oplog
	// rolled past can't be made here: a set whose oplog still starts at its
	// initiation resumes from any time; TestMongoDBStreamFailure has it.)
	var stale mongodbCursor
	_ = json.Unmarshal(again, &stale)
	stale.Streams[name] = mongodbStream{Collections: stale.Streams[name].Collections, Token: must(bson.Marshal(bson.D{{Key: "_data", Value: "00"}}))}
	if _, err := reader.Changes(ctx, src, tables, must(json.Marshal(stale)), &mongoChanges{}); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("unknown token = %v", err)
	}

	// Cursor fields, on a plan without log capture: a date field reads what
	// changed since the bound; an integer field what passed its highest.
	cursorSrc := func(field string) (Source, []Table) {
		mongoInsert(t, db.Collection("orders"),
			bson.D{{Key: "_id", Value: int32(1)}, {Key: "total", Value: 10.5}, {Key: "version", Value: int64(1)}, {Key: "updatedAt", Value: past}},
			bson.D{{Key: "_id", Value: int32(2)}, {Key: "total", Value: int32(20)}, {Key: "version", Value: int64(3)}, {Key: "updatedAt", Value: past}})
		src, d, err := discoverMongoDB(t, k, settings("reader", fmt.Sprintf(`,"tables":[%q],"cursor_fields":{%q:%q}`, name+".orders", name+".orders", field)), "reader-pw")
		if err != nil {
			t.Fatal(err)
		}
		src.Captures = []Capture{CaptureFull, CaptureCursor}
		if c := reader.Capture(src, name+".orders"); c != CaptureCursor {
			t.Fatalf("Capture = %s", c)
		}
		return src, d.Tables
	}
	src, tables = cursorSrc("updatedAt")
	start, err = reader.Start(ctx, src, tables)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("orders").UpdateOne(ctx, bson.D{{Key: "_id", Value: int32(2)}}, bson.D{{Key: "$set", Value: bson.D{{Key: "total", Value: int32(21)}, {Key: "updatedAt", Value: time.Now()}}}}); err != nil {
		t.Fatal(err)
	}
	w = &mongoChanges{}
	if _, err := reader.Changes(ctx, src, tables, start.Cursor, w); err != nil || !slices.Equal(upserted(name+".orders"), []string{"2:<nil>:21"}) {
		t.Fatalf("date cursor = (%v, %v)", w.upserts, err)
	}
	if err := db.Collection("orders").Drop(ctx); err != nil {
		t.Fatal(err)
	}
	src, tables = cursorSrc("version")
	start, err = reader.Start(ctx, src, tables)
	if err != nil || !strings.Contains(string(start.Cursor), `"after":"3"`) {
		t.Fatalf("int start = (%s, %v)", start.Cursor, err)
	}
	mongoInsert(t, db.Collection("orders"), bson.D{{Key: "_id", Value: int32(3)}, {Key: "total", Value: int32(30)}, {Key: "version", Value: int64(4)}, {Key: "updatedAt", Value: past}})
	w = &mongoChanges{}
	next, err = reader.Changes(ctx, src, tables, start.Cursor, w)
	if err != nil || !slices.Equal(upserted(name+".orders"), []string{"3:<nil>:30"}) || !strings.Contains(string(next), `"after":"4"`) {
		t.Fatalf("int cursor = (%v, %s, %v)", w.upserts, next, err)
	}
	// Its field changed since the cursor: the table is read in full.
	src.Settings = json.RawMessage(strings.Replace(string(src.Settings), `"version"`, `"updatedAt"`, 1))
	w = &mongoChanges{}
	if _, err := reader.Changes(ctx, src, tables, next, w); err != nil || !slices.Equal(w.resets, []string{name + ".orders"}) {
		t.Fatalf("changed field = (%v, %v)", w.resets, err)
	}

	// A dropped database ends the stream: a full read starts again.
	src, d, err = discoverMongoDB(t, k, settings("reader", ""), "reader-pw")
	if err != nil {
		t.Fatal(err)
	}
	start, err = reader.Start(ctx, src, d.Tables)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Drop(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = reader.Changes(ctx, src, d.Tables, start.Cursor, &mongoChanges{})
	var lost *PositionLostError
	if !errors.As(err, &lost) || lost.Reason != "database "+name+" was dropped" {
		t.Fatalf("dropped database = %v", err)
	}
}

// An update whose event would be over 16 MB with its update description
// (the document looked up, plus what changed) is read: the stream leaves
// the description out.
func TestMongoDBServerLargeEvent(t *testing.T) {
	_, db, host := mongoServer(t)
	ctx := t.Context()
	name := db.Name()
	big := strings.Repeat("x", 6<<20)
	mongoInsert(t, db.Collection("files"), bson.D{{Key: "_id", Value: int32(1)}, {Key: "a", Value: big}})
	k := newMongoDBKind(Guard{AllowPrivate: true})
	src, d, err := discoverMongoDB(t, k, fmt.Sprintf(`{"uri":"mongodb://helix@%s/?authSource=admin","databases":[%q]}`, host, name), "helix")
	if err != nil {
		t.Fatal(err)
	}
	var s MongoDBSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil || !s.ChangeStreams {
		t.Fatalf("the replica set has no change streams: %s", src.Settings)
	}
	start, err := k.Start(ctx, src, d.Tables)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("files").UpdateOne(ctx, bson.D{{Key: "_id", Value: int32(1)}}, bson.D{{Key: "$set", Value: bson.D{{Key: "b", Value: big}}}}); err != nil {
		t.Fatal(err)
	}
	w := &mongoChanges{}
	if _, err := k.Changes(ctx, src, d.Tables, start.Cursor, w); err != nil {
		t.Fatalf("Changes = %v", err)
	}
	if rows := w.upserts[name+".files"]; len(rows) != 1 || rows[0]["b"] != big {
		t.Fatalf("upserts = %d rows", len(rows))
	}
}

// A read preference other than the primary is kept and read through: full
// and cursor-field reads wait, in a causally consistent session, for the
// member to apply what the primary had (here, the one member). The
// profiler shows each find carrying the primary's operation time as
// afterClusterTime, which a lagging secondary waits for.
func TestMongoDBServerReadPreference(t *testing.T) {
	_, db, host := mongoServer(t)
	ctx := t.Context()
	name := db.Name()
	mongoExec(t, db, bson.D{{Key: "profile", Value: 2}})
	t.Cleanup(func() { _ = db.RunCommand(context.Background(), bson.D{{Key: "profile", Value: 0}}).Err() })
	past := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	mongoInsert(t, db.Collection("orders"),
		bson.D{{Key: "_id", Value: int32(1)}, {Key: "total", Value: int32(10)}, {Key: "updatedAt", Value: past}})
	k := newMongoDBKind(Guard{AllowPrivate: true})
	src, d, err := discoverMongoDB(t, k, fmt.Sprintf(`{"uri":"mongodb://helix@%s/?authSource=admin&readPreference=secondaryPreferred&readPreferenceTags=nodeType:ANALYTICS&readPreferenceTags=","databases":[%q],"cursor_fields":{%q:"updatedAt"}}`,
		host, name, name+".orders"), "helix")
	if err != nil {
		t.Fatal(err)
	}
	var s MongoDBSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil || !strings.Contains(s.URI, "readPreference=secondaryPreferred&readPreferenceTags=nodeType%3AANALYTICS&readPreferenceTags=") {
		t.Fatalf("stored %s (%v)", s.URI, err)
	}
	orders := tableOf(t, d, name+".orders")
	var sink rowSink
	if _, err := k.Sync(ctx, src, orders, &sink); err != nil || len(sink.rows) != 1 {
		t.Fatalf("Sync = (%v, %v)", sink.rows, err)
	}
	src.Captures = []Capture{CaptureFull, CaptureCursor}
	start, err := k.Start(ctx, src, []Table{orders})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("orders").UpdateOne(ctx, bson.D{{Key: "_id", Value: int32(1)}}, bson.D{{Key: "$set", Value: bson.D{{Key: "total", Value: int32(11)}, {Key: "updatedAt", Value: time.Now()}}}}); err != nil {
		t.Fatal(err)
	}
	w := &mongoChanges{}
	if _, err := k.Changes(ctx, src, []Table{orders}, start.Cursor, w); err != nil || len(w.upserts[name+".orders"]) != 1 {
		t.Fatalf("Changes = (%v, %v)", w.upserts, err)
	}
	// Discover's samples (a limit) are no read a change could slip past.
	cur, err := db.Collection("system.profile").Find(ctx, bson.D{{Key: "ns", Value: name + ".orders"},
		{Key: "command.find", Value: "orders"}, {Key: "command.limit", Value: bson.D{{Key: "$exists", Value: false}}},
		{Key: "appName", Value: "helix-foundry"}})
	if err != nil {
		t.Fatal(err)
	}
	var finds []struct {
		Command struct {
			ReadConcern struct {
				AfterClusterTime *bson.Timestamp `bson:"afterClusterTime"`
			} `bson:"readConcern"`
		} `bson:"command"`
	}
	if err := cur.All(ctx, &finds); err != nil {
		t.Fatal(err)
	}
	if len(finds) < 2 {
		t.Fatalf("profiled %d finds of orders, want the full read's and the change read's", len(finds))
	}
	for i, f := range finds {
		if f.Command.ReadConcern.AfterClusterTime == nil {
			t.Fatalf("find %d of %d ran outside a causally consistent session", i+1, len(finds))
		}
	}
}
