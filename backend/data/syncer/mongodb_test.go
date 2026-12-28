package syncer

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// mongodbFixture is a syncer over a MongoDB connector reading a fresh
// database of compose.test.yaml's replica set (HELIX_TEST_MONGODB), as a
// user with the read role whose password is the fixture's sealed secret.
// extra is more of the connector's settings JSON.
func mongodbFixture(t *testing.T, code, extra string) (fixture, *mongo.Database) {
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
	name := fmt.Sprintf("syncer_test_%d", time.Now().UnixNano())
	db := client.Database(name)
	t.Cleanup(func() {
		_ = db.RunCommand(context.Background(), bson.D{{Key: "dropAllUsersFromDatabase", Value: 1}}).Err()
		_ = db.Drop(context.Background())
	})
	if err := db.RunCommand(t.Context(), bson.D{{Key: "createUser", Value: "reader"}, {Key: "pwd", Value: "sk_test_abc"},
		{Key: "roles", Value: bson.A{"read"}}}).Err(); err != nil {
		t.Fatalf("create the reader (is compose.test.yaml's mongodb up?): %v", err)
	}
	host := strings.SplitN(strings.SplitN(uri, "@", 2)[1], "/", 2)[0]
	settings := fmt.Sprintf(`{"uri":"mongodb://reader@%s/?authSource=%s","databases":[%q],"sample_size":1000%s}`, host, name, name, extra)
	return newFixture(t, "http://unused", "mongodb", settings, plan{code: code}), db
}

func insertMongo(t *testing.T, coll *mongo.Collection, docs ...any) {
	t.Helper()
	if _, err := coll.InsertMany(t.Context(), docs); err != nil {
		t.Fatal(err)
	}
}

// TestMongoDBSyncs runs MongoDB through the syncer on Max: the first sync
// reads every collection in full and takes the change streams' tokens; the
// next merges what they report, a delete included.
func TestMongoDBSyncs(t *testing.T) {
	f, db := mongodbFixture(t, "max", "")
	orders := db.Name() + ".orders"
	insertMongo(t, db.Collection("orders"),
		bson.D{{Key: "_id", Value: int32(1)}, {Key: "total", Value: must(bson.ParseDecimal128("10.50"))}},
		bson.D{{Key: "_id", Value: int32(2)}, {Key: "total", Value: must(bson.ParseDecimal128("20.00"))}},
		bson.D{{Key: "_id", Value: int32(3)}, {Key: "total", Value: must(bson.ParseDecimal128("30.00"))}})
	// What Test stores: Discover decides the deployment has change streams.
	f.store.connectors["conn-1"].Config = discovered(t, f)
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || f.store.tables[orders] == nil || f.store.connectors["conn-1"].ChangeCursor == nil {
		t.Fatalf("mode = %s, tables = %v", res.Mode, f.store.tables)
	}
	if rows := f.snapshotRows(t, orders); !slices.Equal(rows, []string{`{"_id":1,"total":"10.50"}`, `{"_id":2,"total":"20.00"}`, `{"_id":3,"total":"30.00"}`}) {
		t.Fatalf("orders = %v", rows)
	}
	ctx := t.Context()
	if _, err := db.Collection("orders").UpdateOne(ctx, bson.D{{Key: "_id", Value: int32(1)}}, bson.D{{Key: "$set", Value: bson.D{{Key: "total", Value: must(bson.ParseDecimal128("11.25"))}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("orders").DeleteOne(ctx, bson.D{{Key: "_id", Value: int32(2)}}); err != nil {
		t.Fatal(err)
	}
	insertMongo(t, db.Collection("orders"), bson.D{{Key: "_id", Value: int32(4)}, {Key: "total", Value: int32(40)}})
	res = f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	if rows := f.snapshotRows(t, orders); !slices.Equal(rows, []string{`{"_id":1,"total":"11.25"}`, `{"_id":3,"total":"30.00"}`, `{"_id":4,"total":"40"}`}) {
		t.Fatalf("orders after changes = %v", rows)
	}
}

// discovered is the fixture connector's settings as a test would store
// them, ChangeStreams decided.
func discovered(t *testing.T, f fixture) []byte {
	t.Helper()
	c := f.store.connectors["conn-1"]
	kind, err := f.syncer.Catalog.Kind("mongodb")
	if err != nil {
		t.Fatal(err)
	}
	d, err := kind.Discover(t.Context(), connector.Source{Settings: c.Config, Secret: "sk_test_abc"})
	if err != nil {
		t.Fatal(err)
	}
	return d.Settings
}

// On Pro, without log capture, a collection with a cursor field is followed
// by it; one without is read in full every time.
func TestMongoDBSyncsByCursorField(t *testing.T) {
	f, db := mongodbFixture(t, "pro", "")
	orders := db.Name() + ".orders"
	f.store.connectors["conn-1"].Config = []byte(strings.Replace(string(f.store.connectors["conn-1"].Config), `"sample_size"`,
		fmt.Sprintf(`"cursor_fields":{%q:"updatedAt"},"sample_size"`, orders), 1))
	past := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	insertMongo(t, db.Collection("orders"),
		bson.D{{Key: "_id", Value: "a"}, {Key: "total", Value: 1.5}, {Key: "updatedAt", Value: past}},
		bson.D{{Key: "_id", Value: "b"}, {Key: "total", Value: 2.5}, {Key: "updatedAt", Value: past}})
	if res := f.run(t, "sync-1"); res.Mode != model.ConnectorSyncFull {
		t.Fatalf("mode = %s", res.Mode)
	}
	if _, err := db.Collection("orders").UpdateOne(t.Context(), bson.D{{Key: "_id", Value: "b"}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "total", Value: 3.5}, {Key: "updatedAt", Value: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("orders").UpdateOne(t.Context(), bson.D{{Key: "_id", Value: "b"}},
		bson.D{{Key: "$currentDate", Value: bson.D{{Key: "updatedAt", Value: true}}}}); err != nil {
		t.Fatal(err)
	}
	if res := f.run(t, "sync-2"); res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	rows := f.snapshotRows(t, orders)
	if len(rows) != 2 || !strings.Contains(rows[1], `"_id":"b","total":3.5`) || rows[0] != `{"_id":"a","total":1.5,"updatedAt":"2026-01-01T00:00:00.000Z"}` {
		t.Fatalf("orders = %v", rows)
	}
}

// MongoDB is a Pro kind: a Free workspace's sync is refused.
func TestMongoDBNeedsPro(t *testing.T) {
	f, _ := mongodbFixture(t, "free", "")
	if _, err := f.syncer.Run(t.Context(), f.sync); err == nil {
		t.Fatal("a Free workspace synced MongoDB")
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
