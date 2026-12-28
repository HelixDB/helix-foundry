package connector

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// TestMongoDBLive runs the mongodb kind against a real deployment through
// the hosted guard, as the syncer does: a connection string with its
// password taken out, Prepare, Discover, a full read of each collection, a
// change stream's and a cursor field's change reads after writes made as
// the admin, and the refusals a customer meets (a wrong password, a server
// certificate another CA signed, a member the deployment names on a private
// address, a host and an SRV name that don't exist). It runs only when
// FOUNDRY_LIVE_MONGODB holds the deployment as JSON:
//
//	{"uri": "mongodb://foundry_live@<host>:27017/?tls=true&authSource=admin&replicaSet=rs0",
//	 "password": "…", "admin_uri": "mongodb://admin:…@<host>:27017/?tls=true&authSource=admin",
//	 "ca": "<PEM of a private CA, or empty>", "other_ca": "<PEM of another CA, or empty>",
//	 "private_member_uri": "<a seed whose deployment names a private member, or empty>",
//	 "reader_exists": false}
//
// The test makes what it reads as the admin: a database of its own, dropped
// after, and, unless reader_exists (an Atlas user made in its UI), the
// reader with the read role on it.
func TestMongoDBLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_MONGODB")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_MONGODB is not set")
	}
	var creds struct {
		URI              string `json:"uri"`
		Password         string `json:"password"`
		AdminURI         string `json:"admin_uri"`
		CA               string `json:"ca"`
		OtherCA          string `json:"other_ca"`
		PrivateMemberURI string `json:"private_member_uri"`
		ReaderExists     bool   `json:"reader_exists"`
	}
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		t.Fatalf("FOUNDRY_LIVE_MONGODB: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "mongodb").(*mongodbKind)

	// The admin writes through the driver's own TLS, verified.
	adminOpts := options.Client().ApplyURI(creds.AdminURI).SetAppName("helix-foundry-live-test")
	if creds.CA != "" {
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM([]byte(creds.CA))
		adminOpts.SetTLSConfig(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	}
	admin, err := mongo.Connect(adminOpts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Disconnect(context.Background()) })
	name := fmt.Sprintf("foundry_live_%d", time.Now().UnixNano())
	db := admin.Database(name)
	t.Cleanup(func() { _ = db.Drop(context.Background()) })
	reader := must(parseMongoDBURI(creds.URI)).user
	if !creds.ReaderExists {
		users := admin.Database("admin")
		_ = users.RunCommand(ctx, bson.D{{Key: "dropUser", Value: reader}}).Err() // left by an earlier run
		if err := users.RunCommand(ctx, bson.D{{Key: "createUser", Value: reader}, {Key: "pwd", Value: creds.Password},
			{Key: "roles", Value: bson.A{bson.D{{Key: "role", Value: "read"}, {Key: "db", Value: name}}}}}).Err(); err != nil {
			t.Fatalf("create the reader: %v", err)
		}
		t.Cleanup(func() { _ = users.RunCommand(context.Background(), bson.D{{Key: "dropUser", Value: reader}}).Err() })
	}
	past := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ids := []bson.ObjectID{bson.NewObjectID(), bson.NewObjectID()}
	insert := func(coll string, docs ...any) {
		t.Helper()
		if _, err := db.Collection(coll).InsertMany(ctx, docs); err != nil {
			t.Fatal(err)
		}
	}
	insert("customers",
		bson.D{{Key: "_id", Value: ids[0]}, {Key: "name", Value: "Acme"}, {Key: "balance", Value: must(bson.ParseDecimal128("1200.50"))},
			{Key: "address", Value: bson.D{{Key: "city", Value: "Leeds"}}}, {Key: "since", Value: past}, {Key: "status", Value: "active"}},
		bson.D{{Key: "_id", Value: ids[1]}, {Key: "name", Value: "Globex"}, {Key: "balance", Value: int64(7)}, {Key: "since", Value: past},
			{Key: "status", Value: int32(2)}})
	insert("orders",
		bson.D{{Key: "_id", Value: int32(1)}, {Key: "total", Value: 10.5}, {Key: "updatedAt", Value: past}},
		bson.D{{Key: "_id", Value: int32(2)}, {Key: "total", Value: 20.0}, {Key: "updatedAt", Value: past}})

	// The connection string as a customer pastes it: the API takes the
	// password out, and neither the settings nor a response hold it.
	pasted, err := url.Parse(creds.URI)
	if err != nil {
		t.Fatal(err)
	}
	pasted.User = url.UserPassword(reader, creds.Password)
	stored, password, err := MongoDBPassword(pasted.String())
	if err != nil || password != creds.Password || strings.Contains(stored, creds.Password) {
		t.Fatalf("MongoDBPassword = (%q, %v)", stored, err)
	}
	settings := func(extra string) json.RawMessage {
		ca, _ := json.Marshal(creds.CA)
		return json.RawMessage(fmt.Sprintf(`{"uri":%q,"databases":[%q],"ca":%s%s}`, stored, name, ca, extra))
	}
	discover := func(settings json.RawMessage, secret string, captures ...Capture) (Source, Discovery, error) {
		t.Helper()
		prepared, err := k.Prepare(Source{Settings: settings, Secret: secret})
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		src := Source{Settings: prepared, Secret: secret, Captures: captures}
		d, err := k.Discover(ctx, src)
		if err == nil {
			src.Settings = d.Settings
		}
		return src, d, err
	}
	src, d, err := discover(settings(""), password, CaptureFull, CaptureCursor, CaptureEvents, CaptureLog)
	if err != nil {
		t.Fatal(err)
	}
	if got := tableNames(d); !slices.Equal(got, []string{name + ".customers", name + ".orders"}) {
		t.Fatalf("tables = %v", got)
	}
	var settled MongoDBSettings
	if json.Unmarshal(d.Settings, &settled) != nil || !settled.ChangeStreams {
		t.Fatalf("change streams not found: %s", d.Settings)
	}
	if !strings.Contains(strings.Join(d.Warnings, "\n"), name+".customers.status holds string, int") {
		t.Fatalf("warnings = %q", d.Warnings)
	}
	t.Logf("discovered %v, change streams %v, warnings %q", tableNames(d), settled.ChangeStreams, d.Warnings)

	// A full read of each collection.
	customers := tableOf(t, d, name+".customers")
	var sink rowSink
	if _, err := k.Sync(ctx, src, customers, &sink); err != nil || len(sink.rows) != 2 {
		t.Fatalf("sync = (%v, %v)", sink.rows, err)
	}
	acme := sink.rows[slices.IndexFunc(sink.rows, func(r map[string]any) bool { return r["name"] == "Acme" })]
	if acme["_id"] != ids[0].Hex() || acme["balance"] != "1200.50" || acme["since"] != "2026-01-02T03:04:05.000Z" || fmt.Sprint(acme["address"]) != "map[city:Leeds]" {
		t.Fatalf("acme = %v", acme)
	}

	// Change streams: a token taken before the full read, then the writes.
	start, err := k.Start(ctx, src, d.Tables)
	if err != nil {
		t.Fatal(err)
	}
	newID := bson.NewObjectID()
	insert("customers", bson.D{{Key: "_id", Value: newID}, {Key: "name", Value: "Initech"}})
	if _, err := db.Collection("customers").UpdateOne(ctx, bson.D{{Key: "_id", Value: ids[1]}}, bson.D{{Key: "$set", Value: bson.D{{Key: "name", Value: "Globex Corp"}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("orders").DeleteOne(ctx, bson.D{{Key: "_id", Value: int32(2)}}); err != nil {
		t.Fatal(err)
	}
	w := &mongoChanges{}
	next, err := k.Changes(ctx, src, d.Tables, start.Cursor, w)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range w.upserts[name+".customers"] {
		names = append(names, fmt.Sprint(r["name"]))
	}
	if !slices.Equal(names, []string{"Initech", "Globex Corp"}) || !slices.Equal(w.deletes[name+".orders"], []string{`{"_id":2}`}) {
		t.Fatalf("stream changes = %v, %v", w.upserts, w.deletes)
	}
	w = &mongoChanges{}
	if _, err := k.Changes(ctx, src, d.Tables, next, w); err != nil || len(w.upserts)+len(w.deletes) != 0 {
		t.Fatalf("idle stream = (%v, %v, %v)", w.upserts, w.deletes, err)
	}
	t.Logf("change stream read %d upserts and %d deletes", len(names), 1)

	// A cursor field, on a plan without log capture.
	src, d, err = discover(settings(fmt.Sprintf(`,"tables":[%q],"cursor_fields":{%q:"updatedAt"}`, name+".orders", name+".orders")), password, CaptureFull, CaptureCursor)
	if err != nil {
		t.Fatal(err)
	}
	if c := k.Capture(src, name+".orders"); c != CaptureCursor {
		t.Fatalf("Capture = %s", c)
	}
	start, err = k.Start(ctx, src, d.Tables)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Collection("orders").UpdateOne(ctx, bson.D{{Key: "_id", Value: int32(1)}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "total", Value: 11.5}}}, {Key: "$currentDate", Value: bson.D{{Key: "updatedAt", Value: true}}}}); err != nil {
		t.Fatal(err)
	}
	w = &mongoChanges{}
	if _, err := k.Changes(ctx, src, d.Tables, start.Cursor, w); err != nil || len(w.upserts[name+".orders"]) != 1 || w.upserts[name+".orders"][0]["total"] != 11.5 {
		t.Fatalf("cursor changes = (%v, %v)", w.upserts, err)
	}

	// The refusals a customer meets.
	_, _, err = discover(settings(""), "not-the-password")
	var authErr *AuthError
	if !errors.As(err, &authErr) || !strings.Contains(err.Error(), "MongoDB refused the sign-in") {
		t.Fatalf("wrong password = %v", err)
	}
	if creds.OtherCA != "" {
		other, _ := json.Marshal(creds.OtherCA)
		wrongCA := json.RawMessage(strings.Replace(string(settings("")), `"ca":`+string(must(json.Marshal(creds.CA))), `"ca":`+string(other), 1))
		if _, _, err := discover(wrongCA, password); err == nil || !strings.Contains(err.Error(), "TLS verification failed") {
			t.Fatalf("another CA = %v", err)
		}
	}
	if creds.PrivateMemberURI != "" {
		_, _, err := discover(json.RawMessage(fmt.Sprintf(`{"uri":%q}`, creds.PrivateMemberURI)), "")
		if err == nil || !strings.Contains(err.Error(), "not on the public internet") {
			t.Fatalf("private member = %v", err)
		}
	}
	if _, _, err := discover(json.RawMessage(`{"uri":"mongodb://foundry@no-such-host.invalid/"}`), "p"); err == nil || !strings.Contains(err.Error(), "found no host no-such-host.invalid") {
		t.Fatalf("missing host = %v", err)
	}
	if _, _, err := discover(json.RawMessage(`{"uri":"mongodb+srv://foundry@cluster0.no-such-cluster.invalid/"}`), "p"); err == nil ||
		!strings.Contains(err.Error(), "found no SRV record _mongodb._tcp.cluster0.no-such-cluster.invalid") {
		t.Fatalf("missing SRV = %v", err)
	}
}
