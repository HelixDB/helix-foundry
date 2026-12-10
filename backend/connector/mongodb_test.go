package connector

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/description"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/topology"
)

// mongoChanges is the ChangeWriter a MongoDB change read fills, rows decoded
// as a snapshot holds them and delete keys as JSON.
type mongoChanges struct {
	noDocuments
	upserts map[string][]map[string]any
	deletes map[string][]string
	resets  []string
}

func (c *mongoChanges) Upsert(table string, row map[string]any) error {
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return c.UpsertJSON(table, b)
}

func (c *mongoChanges) UpsertJSON(table string, row []byte) error {
	var m map[string]any
	if err := json.Unmarshal(row, &m); err != nil {
		return err
	}
	if c.upserts == nil {
		c.upserts = map[string][]map[string]any{}
	}
	c.upserts[table] = append(c.upserts[table], m)
	return nil
}

func (c *mongoChanges) Delete(table string, key map[string]any) error {
	b, err := json.Marshal(key)
	if err != nil {
		return err
	}
	if c.deletes == nil {
		c.deletes = map[string][]string{}
	}
	c.deletes[table] = append(c.deletes[table], string(b))
	return nil
}

func (c *mongoChanges) DeleteWhere(table, _ string, _ any) error {
	return fmt.Errorf("unexpected cascade on %s", table)
}

func (c *mongoChanges) Reset(table, _ string) { c.resets = append(c.resets, table) }

// A connection string is read into where to connect and who signs in, and
// written back without its password and with only the options Foundry
// reads, in one order. Every refusal is worded without the string, which
// may hold a password.
func TestParseMongoDBURI(t *testing.T) {
	for _, c := range []struct{ in, want, password string }{
		{"mongodb://localhost", "mongodb://localhost:27017/", ""},
		{" MongoDB://Db.Example.COM:27018/shop ", "mongodb://db.example.com:27018/shop", ""},
		{"mongodb://ada:s3cret@a.example.com,b.example.com:27019/?replicaSet=rs0&authSource=admin",
			"mongodb://ada@a.example.com:27017,b.example.com:27019/?authSource=admin&replicaSet=rs0", "s3cret"},
		{"mongodb+srv://ada:p%40ss%2Fw@cluster0.abcde.mongodb.net/?retryWrites=true&w=majority&appName=Cluster0",
			"mongodb+srv://ada@cluster0.abcde.mongodb.net/", "p@ss/w"},
		// An unencoded @ in a password still reads as meant.
		{"mongodb://ada:p@ss@db.example.com/", "mongodb://ada@db.example.com:27017/", "p@ss"},
		{"mongodb://[2001:db8::1]:27017/?tls=true&directConnection=true", "mongodb://[2001:db8::1]:27017/?directConnection=true&tls=true", ""},
		{"mongodb://ldap%40corp@db.example.com/?authMechanism=plain&ssl=true", "mongodb://ldap%40corp@db.example.com:27017/?authMechanism=PLAIN&tls=true", ""},
		{"mongodb+srv://cluster0.example.net/?srvServiceName=custom&loadBalanced=false", "mongodb+srv://cluster0.example.net/?loadBalanced=false&srvServiceName=custom", ""},
		{"mongodb://lb.example.com/?loadBalanced=true", "mongodb://lb.example.com:27017/?loadBalanced=true", ""},
		// A read preference is kept, with its tag sets in order; "" is any
		// member.
		{"mongodb+srv://ada@cluster0.example.net/?readpreference=SECONDARY&readPreferenceTags=nodeType:ANALYTICS,%20region%20:us&readPreferenceTags=",
			"mongodb+srv://ada@cluster0.example.net/?readPreference=secondary&readPreferenceTags=nodeType%3AANALYTICS%2Cregion%3Aus&readPreferenceTags=", ""},
		{"mongodb://h/?readPreference=primary", "mongodb://h:27017/?readPreference=primary", ""},
	} {
		u, err := parseMongoDBURI(c.in)
		if err != nil {
			t.Fatalf("parse %q: %v", c.in, err)
		}
		if got := u.String(); got != c.want || u.password != c.password {
			t.Fatalf("parse %q = %q (password %q), want %q (%q)", c.in, got, u.password, c.want, c.password)
		}
		again, err := parseMongoDBURI(u.String())
		if err != nil || again.String() != c.want {
			t.Fatalf("written %q reads back as (%q, %v)", u.String(), again.String(), err)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"", "enter the connection string"},
		{"postgres://u:hunter2@h/db", "must start mongodb:// or mongodb+srv://"},
		{"mongodb://u:hunter2@/db", "names no host"},
		{"mongodb://u:hunter2@%2Ftmp%2Fmongodb-27017.sock/", "not a socket file"},
		{"mongodb://u:hunter2@h:0/", "port of host h must be between 1 and 65535"},
		{"mongodb://u:hunter2@h:99999/", "between 1 and 65535"},
		{"mongodb://u:hunter2@h:port/", "between 1 and 65535"},
		{"mongodb://u:hunter2@[::1/", "is malformed"},
		{"mongodb+srv://u:hunter2@cluster0.example.net:27017/", "takes no port"},
		{"mongodb+srv://u:hunter2@a.example.net,b.example.net/", "names one host"},
		{"mongodb+srv://u:hunter2@10.0.0.1/", "a DNS name, not an IP address"},
		{"mongodb://u:hunter2@h/a.b", "is not a database name"},
		{"mongodb://u:hunter2@h/?tlsInsecure=true", "always verifies the server's certificate"},
		{"mongodb://u:hunter2@h/?tlsAllowInvalidCertificates=true", "paste its CA certificate"},
		{"mongodb://u:hunter2@h/?tlsAllowInvalidHostnames=true", "names its host"},
		{"mongodb://u:hunter2@h/?tlsCAFile=/etc/ssl/ca.pem", "can't read files"},
		{"mongodb://u:hunter2@h/?tlsCertificateKeyFile=/etc/key.pem", "not a client certificate"},
		{"mongodb://u:hunter2@h/?authMechanismProperties=AWS_SESSION_TOKEN:x", "user and password only"},
		{"mongodb://u:hunter2@h/?proxyHost=10.0.0.1", "connects directly"},
		{"mongodb://u:hunter2@h/?authMechanism=MONGODB-AWS", "authMechanism MONGODB-AWS isn't supported"},
		{"mongodb://u:hunter2@h/?authMechanism=MONGODB-X509", "isn't supported"},
		{"mongodb://u:hunter2@h/?authMechanism=GSSAPI", "isn't supported"},
		{"mongodb://u:hunter2@h/?authMechanism=MONGODB-OIDC", "isn't supported"},
		{"mongodb://h/?authMechanism=SCRAM-SHA-256", "names authMechanism but no user"},
		{"mongodb://u:hunter2@h/?frobnicate=1", "option frobnicate isn't one Helix reads"},
		{"mongodb://u:hunter2@h/?readPreference=fastest", "readPreference fastest isn't primary"},
		{"mongodb://u:hunter2@h/?readPreferenceTags=dc:ny", "readPreferenceTags choose among secondaries"},
		{"mongodb://u:hunter2@h/?readPreference=primary&readPreferenceTags=dc:ny", "readPreferenceTags choose among secondaries"},
		{"mongodb://u:hunter2@h/?readPreference=nearest&readPreferenceTags=dc", "readPreferenceTags \"dc\" is malformed"},
		{"mongodb://u:hunter2@h/?tls=yes", "tls must be true or false"},
		{"mongodb://u:hunter2@h/?tls=true&ssl=false", "tls and ssl disagree"},
		{"mongodb://u:hunter2@h/?srvServiceName=x", "needs a mongodb+srv://"},
		{"mongodb://u:hunter2@a,b/?directConnection=true", "connects to one host"},
		{"mongodb+srv://u:hunter2@cluster0.example.net/?directConnection=true", "connects to one host"},
		{"mongodb://u:hunter2@h/?loadBalanced=true&replicaSet=rs0", "loadBalanced=true takes one host"},
		{"mongodb://u:hunter2@h/?a=%zz", "options are malformed"},
		{"mongodb://u%zz:hunter2@h/", "user is malformed"},
		{"mongodb://u:hunter2%zz@h/", "password is malformed"},
	} {
		_, err := parseMongoDBURI(c.in)
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("parse %q = %v, want an InvalidError saying %q", c.in, err, c.want)
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Fatalf("parse %q repeated the password: %v", c.in, err)
		}
	}
}

// The API takes a password out of a connection string before it is stored,
// and refuses Atlas's placeholder left in.
func TestMongoDBPassword(t *testing.T) {
	uri, password, err := MongoDBPassword("mongodb+srv://ada:s%3Acret@cluster0.abcde.mongodb.net/?retryWrites=true")
	if err != nil || uri != "mongodb+srv://ada@cluster0.abcde.mongodb.net/" || password != "s:cret" {
		t.Fatalf("MongoDBPassword = (%q, %q, %v)", uri, password, err)
	}
	if uri, password, err := MongoDBPassword("mongodb://ada@db.example.com"); err != nil || uri != "mongodb://ada@db.example.com:27017/" || password != "" {
		t.Fatalf("no password = (%q, %q, %v)", uri, password, err)
	}
	for _, placeholder := range []string{"<db_password>", "<password>"} {
		if _, _, err := MongoDBPassword("mongodb+srv://ada:" + placeholder + "@cluster0.abcde.mongodb.net/"); err == nil ||
			!strings.Contains(err.Error(), "replace "+placeholder) {
			t.Fatalf("placeholder %s = %v", placeholder, err)
		}
	}
	// A string it can't read comes back for Prepare to refuse.
	if uri, password, err := MongoDBPassword("not a uri"); uri != "not a uri" || password != "" || err != nil {
		t.Fatalf("unreadable = (%q, %q, %v)", uri, password, err)
	}
}

func prepareMongoDB(t *testing.T, settings string, secret string) (MongoDBSettings, error) {
	t.Helper()
	raw, err := newMongoDBKind(Guard{}).Prepare(Source{Settings: json.RawMessage(settings), Secret: secret})
	if err != nil {
		return MongoDBSettings{}, err
	}
	var s MongoDBSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s, nil
}

// Prepare stores the string as written without a password, the string's
// database as the one to read when none is chosen, the sample's default,
// and every name it can check; Discover decides change streams.
func TestMongoDBPrepare(t *testing.T) {
	s, err := prepareMongoDB(t, `{"uri":"mongodb://ada@DB.example.com/shop?retryWrites=true","tables":[" shop.orders ","shop.orders","shop.users"],
"cursor_fields":{"shop.orders":" updatedAt ","":"x","shop.users":""},"change_streams":true}`, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	want := MongoDBSettings{URI: "mongodb://ada@db.example.com:27017/shop", Databases: []string{"shop"}, Tables: []string{"shop.orders", "shop.users"},
		CursorFields: map[string]string{"shop.orders": "updatedAt"}, SampleSize: mongodbDefaultSample}
	if got, _ := json.Marshal(s); string(got) != string(must(json.Marshal(want))) {
		t.Fatalf("prepared = %s", got)
	}
	// PLAIN over TLS (an SRV string's default) is an LDAP sign-in.
	for _, uri := range []string{"mongodb://ada@h/?authMechanism=PLAIN&tls=true", "mongodb+srv://ada@h.example.com/?authMechanism=PLAIN"} {
		if _, err := prepareMongoDB(t, `{"uri":"`+uri+`"}`, "p"); err != nil {
			t.Fatalf("Prepare(%s) = %v", uri, err)
		}
	}
	// No user and no password: a server without sign-in.
	if s, err := prepareMongoDB(t, `{"uri":"mongodb://10.0.0.5","databases":["a","b","a"],"sample_size":250}`, ""); err != nil ||
		!slices.Equal(s.Databases, []string{"a", "b"}) || s.SampleSize != 250 || s.CursorFields != nil {
		t.Fatalf("no sign-in = (%+v, %v)", s, err)
	}
	for _, c := range []struct{ settings, secret, want string }{
		{`[`, "p", "settings are malformed"},
		{`{"uri":"mongodb://ada:pw@h/"}`, "p", "take the password out of the connection string"},
		{`{"uri":"mongodb://ada@h/"}`, "", "enter the password of user ada"},
		{`{"uri":"mongodb://h/"}`, "p", "add the user to the connection string"},
		{`{"uri":"mongodb://ada@h/","ca":"x"}`, "p", "a CA certificate needs TLS"},
		{`{"uri":"mongodb://ada@h/?tls=true","ca":"not pem"}`, "p", "not a PEM certificate"},
		{`{"uri":"mongodb://ada@h/?authMechanism=PLAIN"}`, "p", "authMechanism=PLAIN sends the password in clear text; add tls=true"},
		{`{"uri":"mongodb+srv://ada@h.example.com/?authMechanism=PLAIN&tls=false"}`, "p", "sends the password in clear text"},
		{`{"uri":"mongodb://ada@h/","databases":["bad.name"]}`, "p", `"bad.name" is not a MongoDB database name`},
		{`{"uri":"mongodb://ada@h/","databases":["` + strings.Repeat("d", 64) + `"]}`, "p", "is not a MongoDB database name"},
		{`{"uri":"mongodb://ada@h/","tables":["orders"]}`, "p", "name collection orders as DATABASE.COLLECTION"},
		{`{"uri":"mongodb://ada@h/","tables":["shop."]}`, "p", "as DATABASE.COLLECTION"},
		{`{"uri":"mongodb://ada@h/","tables":["shop.system.users"]}`, "p", "not a collection Helix reads"},
		{`{"uri":"mongodb://ada@h/","tables":["shop.a$b"]}`, "p", "not a collection Helix reads"},
		{`{"uri":"mongodb://ada@h/","tables":["sh/op.orders"]}`, "p", "is not a MongoDB database name"},
		{`{"uri":"mongodb://ada@h/","databases":["shop"],"tables":["crm.people"]}`, "p", "collection crm.people is in database crm, which is not chosen"},
		{`{"uri":"mongodb://ada@h/","tables":["shop.orders"],"cursor_fields":{"shop.users":"updatedAt"}}`, "p", "names collection shop.users, which is not chosen"},
		{`{"uri":"mongodb://ada@h/","cursor_fields":{"shop.orders":"meta.updatedAt"}}`, "p", "name a top-level field"},
		{`{"uri":"mongodb://ada@h/","cursor_fields":{"orders":"updatedAt"}}`, "p", "as DATABASE.COLLECTION"},
		{`{"uri":"mongodb://ada@h/","sample_size":99}`, "p", "between 100 and 10000"},
		{`{"uri":"mongodb://ada@h/","sample_size":10001}`, "p", "between 100 and 10000"},
	} {
		if _, err := prepareMongoDB(t, c.settings, c.secret); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("Prepare(%s) = %v, want %q", c.settings, err, c.want)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// A password kept on an edit goes only to the deployment it was entered
// for: the same hosts in any order, the same SRV name and service, TLS, CA
// and way of sending it (PLAIN sends it whole). Another user, database or
// option is the same target.
func TestMongoDBTarget(t *testing.T) {
	k := newMongoDBKind(Guard{})
	target := func(settings string) string {
		t.Helper()
		got, err := k.Target(json.RawMessage(settings))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := target(`{"uri":"mongodb://ada@a.example.com:27017,b.example.com:27017/?tls=true","ca":"CA"}`)
	if got := target(`{"uri":"mongodb://grace@b.example.com:27017,a.example.com:27017/shop?tls=true&replicaSet=rs0","ca":"CA","databases":["x"]}`); got != base {
		t.Fatalf("same deployment: %s != %s", got, base)
	}
	for _, other := range []string{
		`{"uri":"mongodb://ada@a.example.com:27017,c.example.com:27017/?tls=true","ca":"CA"}`,
		`{"uri":"mongodb://ada@a.example.com:27017,b.example.com:27017/?tls=false","ca":"CA"}`,
		`{"uri":"mongodb://ada@a.example.com:27017,b.example.com:27017/?tls=true","ca":"OTHER"}`,
		`{"uri":"mongodb+srv://ada@a.example.com/"}`,
		`{"uri":"mongodb://ada@a.example.com:27017,b.example.com:27017/?tls=true&authMechanism=PLAIN","ca":"CA"}`,
	} {
		if target(other) == base {
			t.Fatalf("%s is the same target", other)
		}
	}
	if target(`{"uri":"mongodb+srv://ada@c.example.com/"}`) == target(`{"uri":"mongodb+srv://ada@c.example.com/?srvServiceName=other"}`) {
		t.Fatal("another SRV service is the same target")
	}
	if _, err := k.Target(json.RawMessage(`{"uri":"nope"}`)); err == nil {
		t.Fatal("Target took an unreadable string")
	}
}

type srvStub struct {
	srv     map[string][]*net.SRV
	txt     map[string][]string
	txtErr  error
	srvErr  error
	queried []string
}

func (s *srvStub) kind() *mongodbKind {
	k := newMongoDBKind(Guard{})
	k.lookupSRV = func(_ context.Context, service, proto, name string) (string, []*net.SRV, error) {
		s.queried = append(s.queried, "_"+service+"._"+proto+"."+name)
		return "", s.srv[name], s.srvErr
	}
	k.lookupTXT = func(_ context.Context, name string) ([]string, error) {
		if s.txtErr != nil {
			return nil, s.txtErr
		}
		if txt, ok := s.txt[name]; ok {
			return txt, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
	return k
}

// A mongodb+srv name is resolved as the seedlist discovery spec says: its
// SRV targets within its parent domain, and its one TXT record's
// authSource, replicaSet and loadBalanced under the string's own.
func TestMongoDBSeeds(t *testing.T) {
	stub := &srvStub{
		srv: map[string][]*net.SRV{"cluster0.abcde.mongodb.net": {
			{Target: "ac-1-shard-00-00.abcde.mongodb.net.", Port: 27017}, {Target: "AC-1-shard-00-01.abcde.mongodb.net.", Port: 27017},
		}},
		txt: map[string][]string{"cluster0.abcde.mongodb.net": {"authSource=admin&replicaSet=atlas-xyz-shard-0"}},
	}
	u := must(parseMongoDBURI("mongodb+srv://ada@cluster0.abcde.mongodb.net/?replicaSet=mine"))
	seeds, u, err := stub.kind().mongodbSeeds(t.Context(), u)
	if err != nil || !slices.Equal(seeds, []string{"ac-1-shard-00-00.abcde.mongodb.net:27017", "ac-1-shard-00-01.abcde.mongodb.net:27017"}) {
		t.Fatalf("seeds = (%v, %v)", seeds, err)
	}
	if u.authSource != "admin" || u.replicaSet != "mine" || !u.tlsOn() || stub.queried[0] != "_mongodb._tcp.cluster0.abcde.mongodb.net" {
		t.Fatalf("options = %+v, queried %v", u, stub.queried)
	}
	// srvServiceName names the service looked up; no TXT record is no options.
	stub = &srvStub{srv: map[string][]*net.SRV{"db.example.com": {{Target: "a.db.example.com", Port: 30000}}}}
	u = must(parseMongoDBURI("mongodb+srv://db.example.com/?srvServiceName=custom"))
	if seeds, _, err := stub.kind().mongodbSeeds(t.Context(), u); err != nil || !slices.Equal(seeds, []string{"a.db.example.com:30000"}) ||
		stub.queried[0] != "_custom._tcp.db.example.com" {
		t.Fatalf("custom service = (%v, %v, %v)", seeds, err, stub.queried)
	}
	// A plain string's hosts are its seeds, untouched.
	u = must(parseMongoDBURI("mongodb://a.example.com,b.example.com:27018"))
	if seeds, _, err := (&srvStub{}).kind().mongodbSeeds(t.Context(), u); err != nil || !slices.Equal(seeds, []string{"a.example.com:27017", "b.example.com:27018"}) {
		t.Fatalf("plain = (%v, %v)", seeds, err)
	}
	for _, c := range []struct {
		stub *srvStub
		uri  string
		want string
	}{
		{&srvStub{}, "mongodb+srv://cluster0.example.net/", "found no SRV record _mongodb._tcp.cluster0.example.net"},
		{&srvStub{srvErr: errors.New("timeout")}, "mongodb+srv://cluster0.example.net/", "found no SRV record"},
		{&srvStub{srv: map[string][]*net.SRV{"cluster0.example.net": {{Target: "evil.attacker.com", Port: 27017}}}}, "mongodb+srv://cluster0.example.net/",
			"names evil.attacker.com, outside its domain"},
		{&srvStub{srv: map[string][]*net.SRV{"cluster0.example.net": {{Target: "a.example.net", Port: 27017}}},
			txt: map[string][]string{"cluster0.example.net": {"authSource=admin", "replicaSet=rs0"}}}, "mongodb+srv://cluster0.example.net/", "several TXT records"},
		{&srvStub{srv: map[string][]*net.SRV{"cluster0.example.net": {{Target: "a.example.net", Port: 27017}}},
			txt: map[string][]string{"cluster0.example.net": {"tlsInsecure=true"}}}, "mongodb+srv://cluster0.example.net/", "sets tlsInsecure"},
		{&srvStub{srv: map[string][]*net.SRV{"cluster0.example.net": {{Target: "a.example.net", Port: 27017}}},
			txt: map[string][]string{"cluster0.example.net": {"loadBalanced=maybe"}}}, "mongodb+srv://cluster0.example.net/", "must be true or false"},
		{&srvStub{srv: map[string][]*net.SRV{"cluster0.example.net": {{Target: "a.example.net", Port: 27017}}},
			txtErr: errors.New("server misbehaving")}, "mongodb+srv://cluster0.example.net/", "could not read the TXT record"},
	} {
		_, _, err := c.stub.kind().mongodbSeeds(t.Context(), must(parseMongoDBURI(c.uri)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s = %v, want %q", c.uri, err, c.want)
		}
	}
	// TXT loadBalanced applies unless the string sets it.
	stub = &srvStub{srv: map[string][]*net.SRV{"lb.example.net": {{Target: "x.example.net", Port: 27017}}},
		txt: map[string][]string{"lb.example.net": {"loadBalanced=true"}}}
	if _, u, err := stub.kind().mongodbSeeds(t.Context(), must(parseMongoDBURI("mongodb+srv://lb.example.net/"))); err != nil || u.loadBalanced == nil || !*u.loadBalanced {
		t.Fatalf("TXT loadBalanced = (%+v, %v)", u, err)
	}
	if _, u, err := stub.kind().mongodbSeeds(t.Context(), must(parseMongoDBURI("mongodb+srv://lb.example.net/?loadBalanced=false"))); err != nil || *u.loadBalanced {
		t.Fatalf("string's loadBalanced = (%+v, %v)", u, err)
	}
}

func TestMongoDBSRVTargetOK(t *testing.T) {
	for _, c := range []struct {
		name, target string
		ok           bool
	}{
		{"cluster0.abcde.mongodb.net", "ac-1.abcde.mongodb.net", true},
		{"cluster0.abcde.mongodb.net", "abcde.mongodb.net", false},
		{"cluster0.abcde.mongodb.net", "x.mongodb.net", false},
		{"cluster0.abcde.mongodb.net", "x.evilabcde.mongodb.net", false},
		{"example.com", "db.example.com", true},
		{"example.com", "example.com", false},
		{"example.com", "dbexample.com", false},
		{"localhost", "db.localhost", true},
	} {
		if got := mongodbSRVTargetOK(c.name, c.target); got != c.ok {
			t.Fatalf("mongodbSRVTargetOK(%s, %s) = %v", c.name, c.target, got)
		}
	}
}

// A seed that isn't on the public internet is refused before the driver
// dials anything, in words the customer can act on.
func TestMongoDBRefusesPrivateHosts(t *testing.T) {
	k := newMongoDBKind(Guard{})
	for _, uri := range []string{"mongodb://127.0.0.1:27017/", "mongodb://10.1.2.3/", "mongodb://[::1]/", "mongodb://169.254.169.254/"} {
		_, err := k.Discover(t.Context(), Source{Settings: json.RawMessage(`{"uri":"` + uri + `","sample_size":1000}`)})
		var invalidErr *InvalidError
		if !errors.As(err, &invalidErr) || !strings.Contains(err.Error(), "not on the public internet") {
			t.Fatalf("%s = %v", uri, err)
		}
	}
}

// A driver error is worded for the customer: a refused sign-in is the
// credential rejected (AuthError, so a sync pauses rather than publish
// nothing), a missing privilege names what was being done, a member the
// deployment names on a private address is refused as a seed is, and the
// driver's own text, which may name hosts, stays out of the message.
func TestMongoDBFailure(t *testing.T) {
	selection := func(last error) error {
		return topology.ServerSelectionError{Wrapped: context.DeadlineExceeded,
			Desc: description.Topology{Servers: []description.Server{{LastError: errors.New("connection refused")}, {LastError: last}}}}
	}
	for _, c := range []struct {
		err  error
		what string
		want string
		auth bool
	}{
		{mongo.CommandError{Code: 18, Name: "AuthenticationFailed", Message: "Authentication failed."}, "", "MongoDB refused the sign-in", true},
		{mongo.CommandError{Code: 8000, Name: "AtlasError", Message: "bad auth : authentication failed"}, "", "MongoDB refused the sign-in", true},
		{fmt.Errorf("handshake: %w", mongo.CommandError{Code: 18}), "", "check the user, the password and the authSource", true},
		{mongo.CommandError{Code: 13, Name: "Unauthorized", Message: "not authorized on shop to execute command { find: \"orders\" }"},
			"read collection shop.orders", "the user may not read collection shop.orders; grant it the read role", false},
		{mongo.CommandError{Code: 8000, Name: "AtlasError", Message: "user is not allowed to do action [find] on [shop.orders]"}, "read collection shop.orders",
			"the user may not read collection shop.orders", false},
		{mongo.CommandError{Code: 8000, Name: "AtlasError", Message: "something else"}, "", "MongoDB refused to connect", false},
		{selection(fmt.Errorf("dial: %w", ErrPrivateAddress)), "", "not on the public internet", false},
		{selection(x509.UnknownAuthorityError{}), "", "TLS verification failed", false},
		{selection(errors.New("connection reset by peer")), "", "could not reach the deployment's primary", false},
		{&net.DNSError{Err: "no such host", Name: "db.example.com", IsNotFound: true}, "", "found no host db.example.com", false},
		{context.DeadlineExceeded, "", "could not reach the deployment's primary", false},
		{invalid("already worded"), "", "already worded", false},
	} {
		err := mongodbFailure(c.err, c.what)
		if !strings.Contains(err.Error(), c.want) {
			t.Fatalf("mongodbFailure(%v) = %v, want %q", c.err, err, c.want)
		}
		var authErr *AuthError
		if errors.As(err, &authErr) != c.auth {
			t.Fatalf("mongodbFailure(%v) AuthError = %v, want %v", c.err, !c.auth, c.auth)
		}
		var refusedErr *RefusedError
		if errors.As(err, &refusedErr) && strings.Contains(refusedErr.Message, "execute command") {
			t.Fatalf("the driver's text reached the customer: %s", refusedErr.Message)
		}
	}
}

// Change stream failures: a resume point the oplog dropped asks for a full
// read, with why on the connector's page; others are the connection's.
func TestMongoDBStreamFailure(t *testing.T) {
	for _, code := range []int32{mongodbHistoryLost, mongodbChangeStreamFatal, mongodbInvalidResume, mongodbBadResumeToken, mongodbKeyStringError} {
		err := mongodbStreamFailure(mongo.CommandError{Code: code}, "shop")
		var lost *PositionLostError
		if !errors.Is(err, ErrCursorExpired) || !errors.As(err, &lost) || !strings.Contains(lost.Reason, "resume point for shop") {
			t.Fatalf("code %d = %v", code, err)
		}
	}
	// An event over 16 MB fails every read that resumes before it: a full
	// read starts a new stream after it.
	var lost *PositionLostError
	if err := mongodbStreamFailure(mongo.CommandError{Code: mongodbObjectTooLarge, Name: "BSONObjectTooLarge"}, "shop"); !errors.As(err, &lost) ||
		!strings.Contains(lost.Reason, "change event of shop is over MongoDB's 16 MB limit") {
		t.Fatalf("too large = %v", err)
	}
	if err := mongodbStreamFailure(mongo.CommandError{Code: 13}, "shop"); errors.Is(err, ErrCursorExpired) ||
		!strings.Contains(err.Error(), "read the change stream of shop") {
		t.Fatalf("unauthorized = %v", err)
	}
}

func doc(t *testing.T, d bson.D) bson.Raw {
	t.Helper()
	raw, err := bson.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A sample's columns: _id first, then fields in the order first seen; a
// field missing from a document or null in one is nullable; numbers widen
// to the widest number seen; other mixes are read as text and said so.
func TestMongoDBSchema(t *testing.T) {
	sc := newMongoDBSchema()
	id := bson.NewObjectID()
	for _, d := range []bson.D{
		{{Key: "name", Value: "Ada"}, {Key: "_id", Value: id}, {Key: "n", Value: int32(1)}, {Key: "price", Value: int32(1)}, {Key: "status", Value: "open"},
			{Key: "gone", Value: nil}, {Key: "uid", Value: bson.Binary{Subtype: bson.TypeBinaryUUID, Data: make([]byte, 16)}}},
		{{Key: "_id", Value: bson.NewObjectID()}, {Key: "name", Value: "Grace"}, {Key: "n", Value: int64(2)}, {Key: "price", Value: 2.5},
			{Key: "status", Value: int32(3)}, {Key: "gone", Value: nil}, {Key: "uid", Value: bson.Binary{Subtype: bson.TypeBinaryUUID, Data: make([]byte, 16)}},
			{Key: "total", Value: must(bson.ParseDecimal128("1.10"))}},
		{{Key: "_id", Value: bson.NewObjectID()}, {Key: "name", Value: "Alan"}, {Key: "n", Value: int32(3)}, {Key: "price", Value: int64(3)},
			{Key: "status", Value: bson.D{{Key: "code", Value: 1}}}, {Key: "uid", Value: bson.Binary{Subtype: 0, Data: []byte{1}}},
			{Key: "total", Value: int32(4)}},
	} {
		if err := sc.add(doc(t, d)); err != nil {
			t.Fatal(err)
		}
	}
	cols, widened := sc.columns("shop.people")
	want := []Column{{Name: "_id", Type: "objectId"}, {Name: "name", Type: "string"}, {Name: "n", Type: "long"}, {Name: "price", Type: "double"},
		{Name: "status", Type: "string"}, {Name: "gone", Type: "null", Nullable: true}, {Name: "uid", Type: "string"},
		{Name: "total", Type: "decimal", Nullable: true}}
	if !reflect.DeepEqual(cols, want) {
		t.Fatalf("columns = %+v", cols)
	}
	if !slices.Equal(widened, []string{"shop.people.status holds string, int, object", "shop.people.uid holds uuid, binData"}) {
		t.Fatalf("widened = %q", widened)
	}
	for _, c := range []struct {
		types []string
		want  string
		wide  bool
	}{
		{nil, "null", false}, {[]string{"date"}, "date", false}, {[]string{"int", "long"}, "long", false},
		{[]string{"long", "int", "double"}, "double", false}, {[]string{"decimal", "int"}, "decimal", false},
		{[]string{"int", "string"}, "string", true}, {[]string{"date", "timestamp"}, "string", true},
	} {
		if typ, wide := mongodbColumnType(c.types); typ != c.want || wide != c.wide {
			t.Fatalf("mongodbColumnType(%v) = (%s, %v)", c.types, typ, wide)
		}
	}
	if err := newMongoDBSchema().add(bson.Raw{1, 2}); err == nil {
		t.Fatal("a malformed document was sampled")
	}
}

// Every BSON type has one JSON form, the same in full and change reads:
// exact decimals and 64-bit integers, UTC dates with milliseconds, ObjectId
// hex, UUIDs as text, other binary as base64, documents in their order.
func TestMongoDBRow(t *testing.T) {
	id := must(bson.ObjectIDFromHex("65f0c0ffee0000000000abcd"))
	when := time.Date(2026, 12, 7, 9, 30, 15, 123_000_000, time.FixedZone("CET", 3600))
	d := doc(t, bson.D{
		{Key: "_id", Value: id},
		{Key: "s", Value: "text <&>"},
		{Key: "i32", Value: int32(-7)},
		{Key: "i64", Value: int64(math.MaxInt64)},
		{Key: "f", Value: 0.1},
		{Key: "nan", Value: math.NaN()},
		{Key: "inf", Value: math.Inf(1)},
		{Key: "ninf", Value: math.Inf(-1)},
		{Key: "dec", Value: must(bson.ParseDecimal128("12345678901234567890.123456789"))},
		{Key: "date", Value: bson.NewDateTimeFromTime(when)},
		{Key: "ts", Value: bson.Timestamp{T: 1_765_100_000, I: 3}},
		{Key: "yes", Value: true},
		{Key: "nil", Value: nil},
		{Key: "undef", Value: bson.Undefined{}},
		{Key: "uuid", Value: bson.Binary{Subtype: bson.TypeBinaryUUID, Data: []byte{0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0}}},
		{Key: "olduuid", Value: bson.Binary{Subtype: bson.TypeBinaryUUIDOld, Data: make([]byte, 16)}},
		{Key: "bin", Value: bson.Binary{Data: []byte("hi")}},
		{Key: "doc", Value: bson.D{{Key: "z", Value: 1}, {Key: "a", Value: bson.A{"x", int64(2), bson.D{{Key: "k", Value: nil}}}}}},
		{Key: "re", Value: bson.Regex{Pattern: "^a.*", Options: "i"}},
		{Key: "js", Value: bson.JavaScript("function(){}")},
		{Key: "sym", Value: bson.Symbol("sym")},
		{Key: "cws", Value: bson.CodeWithScope{Code: "x", Scope: bson.D{{Key: "y", Value: 1}}}},
		{Key: "ptr", Value: bson.DBPointer{DB: "shop.users", Pointer: id}},
		{Key: "min", Value: bson.MinKey{}},
		{Key: "max", Value: bson.MaxKey{}},
	})
	row, extra, err := mongodbRow(d, nil)
	if err != nil || extra != nil {
		t.Fatal(err, extra)
	}
	want := `{"_id":"65f0c0ffee0000000000abcd","s":"text \u003c\u0026\u003e","i32":-7,"i64":9223372036854775807,"f":0.1,"nan":"NaN","inf":"Infinity",` +
		`"ninf":"-Infinity","dec":"12345678901234567890.123456789","date":"2026-12-07T08:30:15.123Z","ts":"2025-12-07T09:33:20Z","yes":true,"nil":null,` +
		`"undef":null,"uuid":"12345678-9abc-def0-1234-56789abcdef0","olduuid":"AAAAAAAAAAAAAAAAAAAAAA==","bin":"aGk=",` +
		`"doc":{"z":1,"a":["x",2,{"k":null}]},"re":"/^a.*/i","js":"function(){}","sym":"sym","cws":"x",` +
		`"ptr":{"$ref":"shop.users","$id":"65f0c0ffee0000000000abcd"},"min":"MinKey","max":"MaxKey"}`
	if string(row) != want {
		t.Fatalf("row =\n%s\nwant\n%s", row, want)
	}
	if !json.Valid(row) {
		t.Fatal("the row is not JSON")
	}
	var typeNames []string
	for _, e := range must(d.Elements()) {
		typeNames = append(typeNames, mongodbTypeName(e.Value()))
	}
	if strings.Join(typeNames, ",") != "objectId,string,int,long,double,double,double,double,decimal,date,timestamp,bool,null,null,uuid,binData,binData,"+
		"object,regex,javascript,symbol,javascriptWithScope,dbPointer,minKey,maxKey" {
		t.Fatalf("types = %v", typeNames)
	}
	if defaultAuthSource("PLAIN") != "$external" || defaultAuthSource("") != "admin" {
		t.Fatal("default authSource")
	}

	// A widened ("string") column's values are text, a decimal column's
	// numbers its digits, and a field without a column is text, said in extra.
	d = doc(t, bson.D{{Key: "_id", Value: int32(5)}, {Key: "status", Value: int32(3)}, {Key: "label", Value: "open"},
		{Key: "meta", Value: bson.D{{Key: "a", Value: true}}}, {Key: "when", Value: bson.NewDateTimeFromTime(when)}, {Key: "total", Value: 1.5},
		{Key: "count", Value: int64(9)}, {Key: "none", Value: nil}, {Key: "late", Value: int32(1)}})
	types := map[string]string{"_id": "string", "status": "string", "label": "string", "meta": "string", "when": "string", "total": "decimal",
		"count": "decimal", "none": "string"}
	row, extra, err = mongodbRow(d, types)
	if err != nil {
		t.Fatal(err)
	}
	want = `{"_id":"5","status":"3","label":"open","meta":"{\"a\":true}","when":"2026-12-07T08:30:15.123Z","total":"1.5","count":"9","none":null,"late":"1"}`
	if string(row) != want || !slices.Equal(extra, []string{"late"}) {
		t.Fatalf("coerced row = %s, extra %v", row, extra)
	}
	if _, _, err := mongodbRow(bson.Raw{1, 2}, nil); err == nil {
		t.Fatal("a malformed document encoded")
	}
}

// A change event becomes the change of the table it is about, keyed as the
// full read keys it; events about collections not followed are ignored,
// and a dropped database asks for a full read.
func TestMongoDBApply(t *testing.T) {
	orders := Table{Name: "shop.orders", Columns: []Column{{Name: "_id", Type: "objectId"}, {Name: "total", Type: "decimal"}}, PrimaryKey: []string{"_id"}}
	mixed := Table{Name: "shop.mixed", Columns: []Column{{Name: "_id", Type: "string"}}, PrimaryKey: []string{"_id"}}
	byCollection := map[string]Table{"orders": orders, "mixed": mixed}
	id := must(bson.ObjectIDFromHex("65f0c0ffee0000000000abcd"))
	event := func(op, coll string, d bson.D) mongodbEvent {
		e := mongodbEvent{OperationType: op}
		e.NS.Coll = coll
		e.DocumentKey = doc(t, bson.D{{Key: "_id", Value: id}})
		if d != nil {
			e.FullDocument = doc(t, d)
		}
		return e
	}
	w := &mongoChanges{}
	for _, e := range []mongodbEvent{
		event("insert", "orders", bson.D{{Key: "_id", Value: id}, {Key: "total", Value: int32(5)}}),
		event("update", "orders", nil), // deleted since: its delete comes after
		event("replace", "orders", bson.D{{Key: "_id", Value: id}, {Key: "total", Value: must(bson.ParseDecimal128("5.50"))}}),
		event("delete", "orders", nil),
		event("insert", "unfollowed", bson.D{{Key: "_id", Value: 1}}),
		event("delete", "unfollowed", nil),
		event("createIndexes", "orders", nil),
	} {
		if err := mongodbApply(e, "shop", byCollection, w); err != nil {
			t.Fatal(err)
		}
	}
	mixedDelete := event("delete", "mixed", nil)
	mixedDelete.DocumentKey = doc(t, bson.D{{Key: "_id", Value: int32(7)}})
	if err := mongodbApply(mixedDelete, "shop", byCollection, w); err != nil {
		t.Fatal(err)
	}
	if got := w.upserts["shop.orders"]; len(got) != 2 || got[0]["total"] != "5" || got[1]["total"] != "5.50" || got[1]["_id"] != "65f0c0ffee0000000000abcd" {
		t.Fatalf("upserts = %v", w.upserts)
	}
	if !slices.Equal(w.deletes["shop.orders"], []string{`{"_id":"65f0c0ffee0000000000abcd"}`}) || !slices.Equal(w.deletes["shop.mixed"], []string{`{"_id":"7"}`}) ||
		len(w.upserts) != 1 {
		t.Fatalf("deletes = %v", w.deletes)
	}
	drop := event("drop", "orders", nil)
	rename := event("rename", "orders", nil)
	rename.To.Coll = "mixed"
	renameIn := event("rename", "elsewhere", nil)
	renameIn.To.Coll = "orders"
	for _, e := range []mongodbEvent{drop, rename, renameIn, event("drop", "unfollowed", nil)} {
		if err := mongodbApply(e, "shop", byCollection, w); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(w.resets, []string{"shop.orders", "shop.orders", "shop.mixed", "shop.orders"}) {
		t.Fatalf("resets = %v", w.resets)
	}
	for _, op := range []string{"dropDatabase", "invalidate"} {
		err := mongodbApply(event(op, "", nil), "shop", byCollection, w)
		var lost *PositionLostError
		if !errors.Is(err, ErrCursorExpired) || !errors.As(err, &lost) || lost.Reason != "database shop was dropped" {
			t.Fatalf("%s = %v", op, err)
		}
	}
	noKey := event("delete", "orders", nil)
	noKey.DocumentKey = doc(t, bson.D{{Key: "x", Value: 1}})
	if err := mongodbApply(noKey, "shop", byCollection, w); err == nil {
		t.Fatal("a delete without _id applied")
	}
}

// A table is followed by change streams where Discover found them and the
// plan has log capture, else by its cursor field on a plan with cursor
// capture, else read in full.
func TestMongoDBCapture(t *testing.T) {
	k := newMongoDBKind(Guard{})
	src := func(settings string, captures ...Capture) Source {
		return Source{Settings: json.RawMessage(settings), Captures: captures}
	}
	streams := `{"uri":"mongodb://h/","change_streams":true,"cursor_fields":{"shop.orders":"updatedAt"}}`
	for _, c := range []struct {
		src   Source
		table string
		want  Capture
	}{
		{src(streams, CaptureFull, CaptureCursor, CaptureLog), "shop.orders", CaptureLog},
		{src(streams, CaptureFull, CaptureCursor, CaptureLog), "shop.users", CaptureLog},
		{src(streams, CaptureFull, CaptureCursor), "shop.orders", CaptureCursor},
		{src(streams, CaptureFull, CaptureCursor), "shop.users", CaptureFull},
		{src(streams, CaptureFull), "shop.orders", CaptureFull},
		{src(`{"uri":"mongodb://h/","cursor_fields":{"shop.orders":"updatedAt"}}`, CaptureFull, CaptureCursor, CaptureLog), "shop.orders", CaptureCursor},
		{src(`{"uri":"nope","change_streams":true}`, CaptureLog), "shop.orders", CaptureFull},
	} {
		if got := k.Capture(c.src, c.table); got != c.want {
			t.Fatalf("Capture(%s, %v, %s) = %s", c.src.Settings, c.src.Captures, c.table, got)
		}
	}
	streamed, fielded := k.split(src(streams, CaptureFull, CaptureCursor), []Table{{Name: "shop.orders"}, {Name: "shop.users"}})
	if len(streamed) != 0 || len(fielded) != 1 || fielded[0].Name != "shop.orders" {
		t.Fatalf("split = %v, %v", streamed, fielded)
	}
}

// A cursor field must be one the sample saw, holding values a change read
// can compare: dates, timestamps or integers.
func TestMongoDBCursorField(t *testing.T) {
	tbl := Table{Name: "shop.orders", Columns: []Column{{Name: "updatedAt", Type: "date"}, {Name: "v", Type: "long"}, {Name: "s", Type: "string"}}}
	for field, want := range map[string]string{
		"updatedAt": "", "v": "", "s": "holds string; choose a field holding dates, timestamps or integers", "gone": "has no field gone in its sample",
	} {
		err := checkMongoDBCursorField(tbl, field)
		if (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), want) {
			t.Fatalf("checkMongoDBCursorField(%s) = %v", field, err)
		}
	}
}

// A cursor written by one read is read back by the next: its tokens are
// MongoDB's bytes, and an unreadable cursor asks for a full read.
func TestMongoDBCursorRoundTrip(t *testing.T) {
	token := doc(t, bson.D{{Key: "_data", Value: "8263F0C0FF000000012B022C0100296E5A1004"}})
	in := mongodbCursor{Streams: map[string]mongodbStream{"shop": {Collections: []string{"orders"}, Token: token}},
		Fields: map[string]mongodbFieldCursor{"crm.people": {Field: "updatedAt", Type: "date", After: "2026-12-07T09:00:00Z"}}}
	raw := must(json.Marshal(in))
	var out mongodbCursor
	if err := json.Unmarshal(raw, &out); err != nil || !slices.Equal(out.Streams["shop"].Token, token) || out.Fields["crm.people"] != in.Fields["crm.people"] {
		t.Fatalf("round trip = %+v, %v", out, err)
	}
	k := newMongoDBKind(Guard{})
	_, err := k.Changes(t.Context(), Source{Settings: json.RawMessage(`{"uri":"mongodb://h/"}`)}, nil, json.RawMessage(`[`), &mongoChanges{})
	if !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("unreadable cursor = %v", err)
	}
	// Streams turned on since the cursor was taken: a full read opens them.
	_, err = k.Changes(t.Context(), Source{Settings: json.RawMessage(`{"uri":"mongodb://h/","change_streams":true}`), Captures: []Capture{CaptureLog}},
		[]Table{{Name: "shop.orders", PrimaryKey: []string{"_id"}}}, json.RawMessage(`{}`), &mongoChanges{})
	if !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("no stream in the cursor = %v", err)
	}
	// Nothing followed: Start dials nothing.
	start, err := k.Start(t.Context(), Source{Settings: json.RawMessage(`{"uri":"mongodb://10.0.0.1/"}`), Captures: []Capture{CaptureFull}}, []Table{{Name: "shop.orders"}})
	if err != nil || string(start.Cursor) != `{}` {
		t.Fatalf("Start = (%s, %v)", start.Cursor, err)
	}
}

// The kind is in the catalog, names itself, and hints at a password
// without showing it.
func TestMongoDBKind(t *testing.T) {
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "mongodb")
	if k.DisplayName() != "MongoDB" || k.Hint("s3cret") != "password set" || k.Hint("") != "no password" {
		t.Fatalf("kind = %s, %q, %q", k.DisplayName(), k.Hint("s3cret"), k.Hint(""))
	}
	if !slices.Contains(KindNames(), "mongodb") {
		t.Fatal("KindNames lacks mongodb")
	}
}
