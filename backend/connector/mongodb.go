package connector

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.mongodb.org/mongo-driver/v2/tag"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/topology"
)

// The mongodb kind reads the collections of a MongoDB deployment, self-hosted
// or Atlas, with MongoDB's own Go driver: each DATABASE.COLLECTION is a
// table keyed by _id, its columns the top-level fields of a bounded sample
// of its documents (mongodbSchema), nested documents and arrays as JSON.
//
// Every connection goes through the guard. Foundry resolves a mongodb+srv
// name's SRV and TXT records itself (mongodbSeeds) and refuses a seed that
// isn't public before the driver dials it; the driver dials every seed and
// every member the deployment names through the guard (SetDialer), and its
// other HTTP (OCSP, cloud credentials) is off or the guard's. The connection
// string is parsed here and only the options mongodbURI knows are kept, so a
// customer can't make the driver read a local file, skip certificate
// checks, or sign in with Helix's own cloud credentials (MONGODB-AWS).
//
// A collection is followed by its database's change stream on a replica set
// or sharded cluster whose user may open one (mongodb_changes.go), else by a
// cursor field the customer names, else read in full on every sync.
var (
	_ Targeted     = (*mongodbKind)(nil)
	_ ChangeReader = (*mongodbKind)(nil)
)

// MongoDBSettings are a MongoDB connector's settings; the user's password is
// its secret and never part of URI.
type MongoDBSettings struct {
	// URI is the connection string as mongodbURI writes it: no password, and
	// only the options Foundry reads.
	URI string `json:"uri"`
	// Databases are read; empty reads every database the user may read.
	Databases []string `json:"databases,omitempty"`
	// Tables limits the sync to these collections, as DATABASE.COLLECTION;
	// empty reads every collection of the databases.
	Tables []string `json:"tables,omitempty"`
	// CursorFields maps a DATABASE.COLLECTION to the top-level field its
	// application sets on every write (a date, timestamp or integer): where
	// no change stream follows it, a change read reads only documents past
	// the field's last value.
	CursorFields map[string]string `json:"cursor_fields,omitempty"`
	// SampleSize is how many documents of a collection its columns are
	// inferred from: the first half and the last half by _id.
	SampleSize int `json:"sample_size,omitempty"`
	// CA is a PEM bundle trusted besides the system roots.
	CA string `json:"ca,omitempty"`
	// ChangeStreams is Discover's: the deployment is a replica set or a
	// sharded cluster, and the user may open a change stream on every
	// database read. Prepare clears it.
	ChangeStreams bool `json:"change_streams,omitempty"`
}

const (
	mongodbDefaultSample = 1000
	mongodbMinSample     = 100
	mongodbMaxSample     = 10000
	// mongodbBatch is the documents a find or change stream returns per
	// round trip, at most 16 MiB whatever it is: a read holds one batch.
	mongodbBatch = 1000
)

// mongodbKind reads MongoDB through guard; lookupSRV and lookupTXT resolve a
// mongodb+srv name (the guard's resolver unless a test replaces them).
type mongodbKind struct {
	guard     Guard
	lookupSRV func(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)
	lookupTXT func(ctx context.Context, name string) ([]string, error)
}

func newMongoDBKind(guard Guard) *mongodbKind {
	resolver := guard.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	return &mongodbKind{guard: guard, lookupSRV: resolver.LookupSRV, lookupTXT: resolver.LookupTXT}
}

func (k *mongodbKind) Name() string        { return "mongodb" }
func (k *mongodbKind) DisplayName() string { return "MongoDB" }

func (k *mongodbKind) Hint(secret string) string {
	if secret == "" {
		return "no password"
	}
	return "password set"
}

// mongodbURI is a connection string as Foundry reads it: where to connect,
// who signs in, and the options that change either. Its String is what is
// stored, without the password.
type mongodbURI struct {
	srv bool
	// hosts are host:port seeds, or for SRV the one name to look up.
	hosts    []string
	user     string
	password string
	// database is the string's path: the user's default authSource.
	database                  string
	authSource, authMechanism string
	replicaSet                string
	srvServiceName            string
	// tls, direct and loadBalanced are nil while the string leaves them out.
	tls, direct, loadBalanced *bool
	// readPreference is the members reads go to, the primary while unset
	// (zero), and readPreferenceTags its tag sets in order, each as the
	// string writes it ("nodeType:ANALYTICS,region:us"; "" for any member).
	readPreference     readpref.Mode
	readPreferenceTags []string
}

// mongodbIgnoredOptions are options a connection string may carry that only
// tune writes, pools or timeouts: Foundry reads with its own and drops them.
var mongodbIgnoredOptions = []string{
	"appname", "compressors", "connecttimeoutms", "heartbeatfrequencyms", "journal", "localthresholdms",
	"maxconnecting", "maxidletimems", "maxpoolsize", "maxstalenessseconds", "minpoolsize", "readconcernlevel",
	"retryreads", "retrywrites", "serverselectiontimeoutms",
	"sockettimeoutms", "srvmaxhosts", "timeoutms", "uuidrepresentation", "w",
	"waitqueuetimeoutms", "wtimeoutms", "zlibcompressionlevel", "servermonitoringmode",
}

// mongodbRefusedOptions are options Foundry won't follow, with why.
var mongodbRefusedOptions = map[string]string{
	"tlsinsecure":                          "Helix always verifies the server's certificate; paste its CA certificate instead of tlsInsecure",
	"tlsallowinvalidcertificates":          "Helix always verifies the server's certificate; paste its CA certificate instead of tlsAllowInvalidCertificates",
	"tlsallowinvalidhostnames":             "Helix always checks the server's certificate names its host; remove tlsAllowInvalidHostnames",
	"sslinvalidhostnameallowed":            "Helix always checks the server's certificate names its host; remove sslInvalidHostNameAllowed",
	"tlscafile":                            "Helix can't read files; paste the CA certificate in the CA field instead of tlsCAFile",
	"tlscertificatekeyfile":                "Helix signs in with a user and password, not a client certificate; remove tlsCertificateKeyFile",
	"tlscertificatekeyfilepassword":        "Helix signs in with a user and password, not a client certificate; remove tlsCertificateKeyFilePassword",
	"tlsdisableocspendpointcheck":          "Helix never asks OCSP responders; remove tlsDisableOCSPEndpointCheck",
	"tlsdisablecertificaterevocationcheck": "Helix doesn't check revocation itself; remove tlsDisableCertificateRevocationCheck",
	"authmechanismproperties":              "Helix signs in with a user and password only; remove authMechanismProperties",
	"proxyhost":                            "Helix connects directly; remove proxyHost",
	"proxyport":                            "Helix connects directly; remove proxyPort",
	"proxyusername":                        "Helix connects directly; remove proxyUsername",
	"proxypassword":                        "Helix connects directly; remove proxyPassword",
}

// mongodbMechanisms are the sign-ins Foundry makes: SCRAM, and PLAIN for an
// LDAP user. X.509, Kerberos, OIDC and MONGODB-AWS sign in with what the
// machine holds, never the connector's secret, so they are refused.
var mongodbMechanisms = []string{"SCRAM-SHA-1", "SCRAM-SHA-256", "PLAIN"}

// parseMongoDBURI reads a mongodb:// or mongodb+srv:// connection string. Its
// errors never repeat the string, which may hold a password.
func parseMongoDBURI(raw string) (mongodbURI, error) {
	var u mongodbURI
	raw = strings.TrimSpace(raw)
	scheme, rest, ok := strings.Cut(raw, "://")
	switch {
	case !ok:
		return u, invalid("enter the connection string, starting mongodb:// or mongodb+srv://")
	case strings.EqualFold(scheme, "mongodb+srv"):
		u.srv = true
	case !strings.EqualFold(scheme, "mongodb"):
		return u, invalid("the connection string must start mongodb:// or mongodb+srv://")
	}
	// The user and password end at the last @ before the options, unless
	// what precedes it holds a / (a path): a password may hold @, / or ?
	// only percent-encoded, as the spec says, but an unencoded @ or / in one
	// still reads as meant.
	beforeQuery, query, _ := strings.Cut(rest, "?")
	hostPath := beforeQuery
	if at := strings.LastIndex(beforeQuery, "@"); at >= 0 {
		if user, _, _ := strings.Cut(beforeQuery[:at], ":"); !strings.Contains(user, "/") {
			userinfo := beforeQuery[:at]
			hostPath = beforeQuery[at+1:]
			user, password, hasPassword := strings.Cut(userinfo, ":")
			var err error
			if u.user, err = url.PathUnescape(user); err != nil || u.user == "" {
				return u, invalid("the connection string's user is malformed; percent-encode @, :, / and %% in it")
			}
			if hasPassword {
				if u.password, err = url.PathUnescape(password); err != nil {
					return u, invalid("the connection string's password is malformed; percent-encode @, :, / and %% in it")
				}
			}
		}
	}
	authority, path, _ := strings.Cut(hostPath, "/")
	if authority == "" {
		return u, invalid("the connection string names no host")
	}
	for _, h := range strings.Split(authority, ",") {
		host, err := mongodbHost(h, u.srv)
		if err != nil {
			return u, err
		}
		u.hosts = append(u.hosts, host)
	}
	if u.srv && len(u.hosts) != 1 {
		return u, invalid("a mongodb+srv:// connection string names one host")
	}
	if path != "" {
		db, err := url.PathUnescape(path)
		if err != nil || checkMongoDBDatabase(db) != nil {
			return u, invalid("the connection string's database %q is not a database name", path)
		}
		u.database = db
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return u, invalid("the connection string's options are malformed")
	}
	for key, vs := range values {
		if strings.EqualFold(key, "readPreferenceTags") {
			// Each occurrence is one tag set, tried in order.
			for _, v := range vs {
				if err := u.tagSet(v); err != nil {
					return u, err
				}
			}
			continue
		}
		if err := u.option(key, vs[len(vs)-1]); err != nil {
			return u, err
		}
	}
	return u, u.check()
}

// mongodbHost is one host of a connection string as host:port, the port
// 27017 unless it names one; an SRV name has none.
func mongodbHost(raw string, srv bool) (string, error) {
	h, err := url.PathUnescape(strings.TrimSpace(raw))
	if err != nil || h == "" {
		return "", invalid("a host of the connection string is empty or malformed")
	}
	if strings.HasSuffix(h, ".sock") || strings.HasPrefix(h, "/") {
		return "", invalid("Helix connects over TCP; name a host, not a socket file")
	}
	host, port := h, ""
	if strings.HasPrefix(h, "[") {
		end := strings.Index(h, "]")
		if end < 0 {
			return "", invalid("the host %s is malformed", h)
		}
		host, port = h[1:end], strings.TrimPrefix(h[end+1:], ":")
		if h[end+1:] != "" && !strings.HasPrefix(h[end+1:], ":") {
			return "", invalid("the host %s is malformed", h)
		}
	} else if i := strings.LastIndex(h, ":"); i >= 0 {
		host, port = h[:i], h[i+1:]
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || strings.ContainsAny(host, " \t/\\@?#") {
		return "", invalid("the host %s is malformed", h)
	}
	if srv {
		if port != "" {
			return "", invalid("a mongodb+srv:// host takes no port; its DNS records name them")
		}
		if net.ParseIP(host) != nil {
			return "", invalid("a mongodb+srv:// host is a DNS name, not an IP address")
		}
		return host, nil
	}
	if port == "" {
		port = "27017"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", invalid("the port of host %s must be between 1 and 65535", host)
	}
	return net.JoinHostPort(host, port), nil
}

func (u *mongodbURI) option(key, value string) error {
	key = strings.ToLower(key)
	parseBool := func() (*bool, error) {
		switch strings.ToLower(value) {
		case "true":
			v := true
			return &v, nil
		case "false":
			v := false
			return &v, nil
		}
		return nil, invalid("the connection string's %s must be true or false", key)
	}
	var err error
	switch key {
	case "authsource":
		u.authSource = value
	case "authmechanism":
		u.authMechanism = strings.ToUpper(value)
		if !slices.Contains(mongodbMechanisms, u.authMechanism) {
			return invalid("Helix signs in with a user and password (SCRAM, or PLAIN for LDAP); authMechanism %s isn't supported", value)
		}
	case "replicaset":
		u.replicaSet = value
	case "tls", "ssl":
		var v *bool
		if v, err = parseBool(); err == nil {
			if u.tls != nil && *u.tls != *v {
				return invalid("the connection string's tls and ssl disagree")
			}
			u.tls = v
		}
	case "directconnection":
		u.direct, err = parseBool()
	case "loadbalanced":
		u.loadBalanced, err = parseBool()
	case "srvservicename":
		u.srvServiceName = value
	case "readpreference":
		if u.readPreference, err = readpref.ModeFromString(value); err != nil {
			return invalid("the connection string's readPreference %s isn't primary, primaryPreferred, secondary, secondaryPreferred or nearest", value)
		}
	default:
		if why, refused := mongodbRefusedOptions[key]; refused {
			return invalid("%s", why)
		}
		if !slices.Contains(mongodbIgnoredOptions, key) {
			return invalid("the connection string's option %s isn't one Helix reads; remove it", key)
		}
	}
	return err
}

// tagSet reads one readPreferenceTags value, name:value pairs joined by
// commas, as the string will write it; empty is any member.
func (u *mongodbURI) tagSet(value string) error {
	var pairs []string
	for _, pair := range strings.Split(value, ",") {
		if value == "" {
			break
		}
		name, v, ok := strings.Cut(pair, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return invalid("the connection string's readPreferenceTags %q is malformed; write name:value pairs joined by commas", value)
		}
		pairs = append(pairs, strings.TrimSpace(name)+":"+strings.TrimSpace(v))
	}
	u.readPreferenceTags = append(u.readPreferenceTags, strings.Join(pairs, ","))
	return nil
}

// readPref is where reads go: the primary unless the string chose
// otherwise.
func (u mongodbURI) readPref() *readpref.ReadPref {
	if u.readPreference == 0 || u.readPreference == readpref.PrimaryMode {
		return readpref.Primary()
	}
	sets := make([]tag.Set, len(u.readPreferenceTags))
	for i, set := range u.readPreferenceTags {
		sets[i] = tag.Set{}
		for _, pair := range strings.Split(set, ",") {
			if name, v, ok := strings.Cut(pair, ":"); ok {
				sets[i] = append(sets[i], tag.Tag{Name: name, Value: v})
			}
		}
	}
	rp, _ := readpref.New(u.readPreference, readpref.WithTagSets(sets...)) // check refuses tags on the primary
	return rp
}

// check refuses options that contradict each other, as the driver would.
func (u mongodbURI) check() error {
	on := func(b *bool) bool { return b != nil && *b }
	switch {
	case u.srvServiceName != "" && !u.srv:
		return invalid("srvServiceName needs a mongodb+srv:// connection string")
	case on(u.direct) && (u.srv || len(u.hosts) > 1):
		return invalid("directConnection=true connects to one host; name one host with mongodb://")
	case on(u.loadBalanced) && (len(u.hosts) > 1 || u.replicaSet != "" || on(u.direct)):
		return invalid("loadBalanced=true takes one host and no replicaSet or directConnection")
	case u.authMechanism != "" && u.user == "":
		return invalid("the connection string names authMechanism but no user; add it, as mongodb://user@host")
	case len(u.readPreferenceTags) > 0 && (u.readPreference == 0 || u.readPreference == readpref.PrimaryMode):
		return invalid("readPreferenceTags choose among secondaries; add readPreference=secondaryPreferred (or another mode than primary)")
	}
	return nil
}

// tlsOn is whether connections use TLS: a mongodb+srv:// string's default.
func (u mongodbURI) tlsOn() bool {
	if u.tls != nil {
		return *u.tls
	}
	return u.srv
}

// String writes the connection string without its password, with the
// options Foundry reads in a fixed order, so equal settings store equal.
func (u mongodbURI) String() string {
	var b strings.Builder
	if u.srv {
		b.WriteString("mongodb+srv://")
	} else {
		b.WriteString("mongodb://")
	}
	if u.user != "" {
		b.WriteString(mongodbEscape(u.user) + "@")
	}
	b.WriteString(strings.Join(u.hosts, ","))
	b.WriteString("/" + mongodbEscape(u.database))
	q := url.Values{}
	set := func(key, value string) {
		if value != "" {
			q.Set(key, value)
		}
	}
	flag := func(key string, v *bool) {
		if v != nil {
			q.Set(key, strconv.FormatBool(*v))
		}
	}
	set("authSource", u.authSource)
	set("authMechanism", u.authMechanism)
	set("replicaSet", u.replicaSet)
	set("srvServiceName", u.srvServiceName)
	if u.readPreference != 0 {
		q.Set("readPreference", u.readPreference.String())
	}
	for _, set := range u.readPreferenceTags {
		q.Add("readPreferenceTags", set)
	}
	flag("tls", u.tls)
	flag("directConnection", u.direct)
	flag("loadBalanced", u.loadBalanced)
	if len(q) > 0 {
		b.WriteString("?" + q.Encode())
	}
	return b.String()
}

// mongodbEscape percent-encodes all but the URI's unreserved characters,
// so a user or database name reads back as itself.
func mongodbEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// mongodbPlaceholderRE is the password placeholder Atlas's connection
// strings carry until it is replaced.
var mongodbPlaceholderRE = regexp.MustCompile(`^<[^<>]*password[^<>]*>$`)

// MongoDBPassword takes the password out of a connection string: the string
// to store and the password it held, empty for none. A string it can't read
// comes back as it is, for Prepare to refuse in words that don't repeat it.
func MongoDBPassword(raw string) (uri, password string, err error) {
	u, perr := parseMongoDBURI(raw)
	if perr != nil {
		return raw, "", nil
	}
	if mongodbPlaceholderRE.MatchString(u.password) {
		return "", "", invalid("replace %s in the connection string with the user's password, or take it out and enter the password below", u.password)
	}
	return u.String(), u.password, nil
}

// mongodbDatabaseForbidden are the characters a database name may not hold, on any
// server: MongoDB refuses /\. "$*<>:|? everywhere Windows can host it.
var mongodbDatabaseForbidden = "/\\. \"$*<>:|?\x00"

func checkMongoDBDatabase(name string) error {
	if name == "" || len(name) >= 64 || strings.ContainsAny(name, mongodbDatabaseForbidden) {
		return invalid("%q is not a MongoDB database name", name)
	}
	return nil
}

// splitMongoDBTable is a table's database and collection: the database ends
// at the first dot, as database names hold none.
func splitMongoDBTable(table string) (db, coll string, err error) {
	db, coll, ok := strings.Cut(table, ".")
	switch {
	case !ok || coll == "":
		return "", "", invalid("name collection %s as DATABASE.COLLECTION", table)
	case checkMongoDBDatabase(db) != nil:
		return "", "", invalid("collection %s: %q is not a MongoDB database name", table, db)
	case strings.ContainsAny(coll, "$\x00") || strings.HasPrefix(coll, "system."):
		return "", "", invalid("collection %s: %q is not a collection Helix reads", table, coll)
	}
	return db, coll, nil
}

// Prepare checks the settings and password without dialing. The connection
// string must hold no password (the API takes it out, MongoDBPassword): a
// user in it needs the password as the secret, and without a user there is
// none to sign in with.
func (k *mongodbKind) Prepare(src Source) (json.RawMessage, error) {
	var s MongoDBSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil {
		return nil, invalid("MongoDB settings are malformed")
	}
	u, err := parseMongoDBURI(s.URI)
	switch {
	case err != nil:
		return nil, err
	case u.password != "":
		return nil, invalid("take the password out of the connection string and enter it as the password")
	case u.user != "" && src.Secret == "":
		return nil, invalid("enter the password of user %s", u.user)
	case u.user == "" && src.Secret != "":
		return nil, invalid("add the user to the connection string, as mongodb://user@host, or leave the password blank for a server without sign-in")
	case s.CA != "" && !u.tlsOn():
		return nil, invalid("a CA certificate needs TLS; add tls=true to the connection string")
	case u.authMechanism == "PLAIN" && !u.tlsOn():
		// SASL PLAIN sends the password itself to the server.
		return nil, invalid("authMechanism=PLAIN sends the password in clear text; add tls=true to the connection string")
	case s.CA != "" && !x509.NewCertPool().AppendCertsFromPEM([]byte(s.CA)):
		return nil, invalid("the CA certificate is not a PEM certificate")
	}
	s.URI, s.ChangeStreams = u.String(), false
	s.Databases = trimmedSet(s.Databases, func(n string) string { return n })
	if len(s.Databases) == 0 && u.database != "" {
		s.Databases = []string{u.database}
	}
	for _, db := range s.Databases {
		if err := checkMongoDBDatabase(db); err != nil {
			return nil, err
		}
	}
	s.Tables = trimmedSet(s.Tables, func(n string) string { return n })
	for _, t := range s.Tables {
		db, _, err := splitMongoDBTable(t)
		if err != nil {
			return nil, err
		}
		if len(s.Databases) > 0 && !slices.Contains(s.Databases, db) {
			return nil, invalid("collection %s is in database %s, which is not chosen", t, db)
		}
	}
	fields := map[string]string{}
	for table, field := range s.CursorFields {
		table, field = strings.TrimSpace(table), strings.TrimSpace(field)
		switch {
		case table == "" || field == "":
			continue
		case len(s.Tables) > 0 && !slices.Contains(s.Tables, table):
			return nil, invalid("cursor field %s names collection %s, which is not chosen", field, table)
		case strings.ContainsAny(field, ".$\x00"):
			return nil, invalid("cursor field %s of %s: name a top-level field", field, table)
		}
		if _, _, err := splitMongoDBTable(table); err != nil {
			return nil, err
		}
		fields[table] = field
	}
	s.CursorFields = nil
	if len(fields) > 0 {
		s.CursorFields = fields
	}
	switch {
	case s.SampleSize == 0:
		s.SampleSize = mongodbDefaultSample
	case s.SampleSize < mongodbMinSample || s.SampleSize > mongodbMaxSample:
		return nil, invalid("the sample size must be between %d and %d documents", mongodbMinSample, mongodbMaxSample)
	}
	return json.Marshal(s)
}

// Target is the deployment a password goes to: its hosts (or SRV name),
// what the connection trusts as them, and whether it is sent whole (PLAIN)
// rather than proved (SCRAM).
func (k *mongodbKind) Target(settings json.RawMessage) (string, error) {
	var s MongoDBSettings
	if err := json.Unmarshal(settings, &s); err != nil {
		return "", err
	}
	u, err := parseMongoDBURI(s.URI)
	if err != nil {
		return "", err
	}
	target, err := json.Marshal([]any{u.srv, slices.Sorted(slices.Values(u.hosts)), u.srvServiceName, u.tlsOn(), s.CA,
		u.authMechanism == "PLAIN"})
	return string(target), err
}

func decodeMongoDBSettings(raw json.RawMessage) (MongoDBSettings, mongodbURI, error) {
	var s MongoDBSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, mongodbURI{}, invalid("MongoDB settings are malformed")
	}
	u, err := parseMongoDBURI(s.URI)
	return s, u, err
}

// mongodbSeeds are the hosts the driver starts from, and the TXT record's
// options for a mongodb+srv name, resolved as MongoDB's seedlist discovery
// says: _mongodb._tcp.<name> (or srvServiceName), each target within the
// name's parent domain, and at most one TXT record, holding only authSource,
// replicaSet and loadBalanced. Options in the string win over the TXT's.
func (k *mongodbKind) mongodbSeeds(ctx context.Context, u mongodbURI) ([]string, mongodbURI, error) {
	if !u.srv {
		return u.hosts, u, nil
	}
	name, service := u.hosts[0], cmp.Or(u.srvServiceName, "mongodb")
	_, records, err := k.lookupSRV(ctx, service, "tcp", name)
	if err != nil || len(records) == 0 {
		return nil, u, refused(err, "found no SRV record _%s._tcp.%s; check the host in the connection string (Atlas: Connect › Drivers)", service, name)
	}
	var seeds []string
	for _, r := range records {
		target := strings.ToLower(strings.TrimSuffix(r.Target, "."))
		if !mongodbSRVTargetOK(name, target) {
			return nil, u, refused(nil, "the SRV record of %s names %s, outside its domain; MongoDB drivers refuse that too", name, target)
		}
		seeds = append(seeds, net.JoinHostPort(target, strconv.Itoa(int(r.Port))))
	}
	txts, err := k.lookupTXT(ctx, name)
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		txts = nil
	case err != nil:
		return nil, u, refused(err, "could not read the TXT record of %s; try again", name)
	case len(txts) > 1:
		return nil, u, refused(nil, "%s has several TXT records; MongoDB reads its options from one", name)
	}
	if len(txts) == 1 {
		values, err := url.ParseQuery(txts[0])
		if err != nil {
			return nil, u, refused(err, "the TXT record of %s is malformed", name)
		}
		for key, vs := range values {
			value := vs[len(vs)-1]
			switch strings.ToLower(key) {
			case "authsource":
				u.authSource = cmp.Or(u.authSource, value)
			case "replicaset":
				u.replicaSet = cmp.Or(u.replicaSet, value)
			case "loadbalanced":
				if u.loadBalanced == nil {
					if err := u.option(key, value); err != nil {
						return nil, u, err
					}
				}
			default:
				return nil, u, refused(nil, "the TXT record of %s sets %s; MongoDB allows only authSource, replicaSet and loadBalanced there", name, key)
			}
		}
	}
	return seeds, u, nil
}

// mongodbSRVTargetOK is whether an SRV record of name may point at target:
// within name's parent domain when name has three or more labels, else
// under name itself.
func mongodbSRVTargetOK(name, target string) bool {
	labels := strings.Split(name, ".")
	if len(labels) >= 3 {
		return strings.HasSuffix(target, "."+strings.Join(labels[1:], "."))
	}
	return strings.HasSuffix(target, "."+name)
}

// connect opens a client for s and pings the primary, and the members its
// read preference chooses, so a failure is worded before any read. Only
// those pings, the clock and mongodbReadContext's ping go to the primary;
// reads and change streams follow the read preference (a secondary's
// resume token is only ever earlier). The seeds are checked against the
// guard first, for a clear refusal; the driver's dials go through it too,
// members the deployment names included.
func (k *mongodbKind) connect(ctx context.Context, s MongoDBSettings, u mongodbURI, password string) (*mongo.Client, error) {
	seeds, u, err := k.mongodbSeeds(ctx, u)
	if err != nil {
		return nil, err
	}
	for _, seed := range seeds {
		host, _, _ := net.SplitHostPort(seed)
		if _, err := k.guard.Resolve(ctx, host); err != nil {
			return nil, mongodbFailure(err, "")
		}
	}
	opts := options.Client().SetHosts(seeds).SetDialer(k.guard).SetHTTPClient(k.guard.HTTPClient()).
		SetDisableOCSPEndpointCheck(true).SetAppName("helix-foundry").SetReadPreference(u.readPref()).
		SetRetryWrites(false).SetRetryReads(true).SetServerSelectionTimeout(20 * time.Second).
		SetConnectTimeout(10 * time.Second).SetMaxPoolSize(4)
	if u.user != "" {
		opts.SetAuth(options.Credential{Username: u.user, Password: password, PasswordSet: true,
			AuthSource: cmp.Or(u.authSource, u.database, defaultAuthSource(u.authMechanism)), AuthMechanism: u.authMechanism})
	}
	if u.replicaSet != "" {
		opts.SetReplicaSet(u.replicaSet)
	}
	if u.direct != nil {
		opts.SetDirect(*u.direct)
	}
	if u.loadBalanced != nil {
		opts.SetLoadBalanced(*u.loadBalanced)
	}
	if u.tlsOn() {
		// The driver names each seed it dials as the server.
		opts.SetTLSConfig(DatabaseSettings{CA: s.CA}.tlsConfig())
	}
	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, mongodbFailure(err, "")
	}
	for _, rp := range []*readpref.ReadPref{readpref.Primary(), u.readPref()} {
		if err := client.Ping(ctx, rp); err != nil {
			_ = client.Disconnect(context.Background()) // nothing was read
			return nil, mongodbFailure(err, "")
		}
	}
	return client, nil
}

// readContext is ctx for reads that must see every write the primary had
// made when it was called: on a read preference other than the primary, a
// causally consistent session that has asked the primary for its operation
// time, so a secondary serves its reads only once it has applied that far.
// A full read then holds every change before the stream token or cursor
// bound taken before it. end ends the session.
func mongodbReadContext(ctx context.Context, client *mongo.Client, u mongodbURI) (_ context.Context, end func(), err error) {
	if u.readPref().Mode() == readpref.PrimaryMode {
		return ctx, func() {}, nil
	}
	sess, err := client.StartSession(options.Session().SetCausalConsistency(true))
	if err != nil {
		return nil, nil, mongodbFailure(err, "")
	}
	sctx := mongo.NewSessionContext(ctx, sess)
	if err := client.Database("admin").RunCommand(sctx, bson.D{{Key: "ping", Value: 1}},
		options.RunCmd().SetReadPreference(readpref.Primary())).Err(); err != nil {
		sess.EndSession(context.Background())
		return nil, nil, mongodbFailure(err, "")
	}
	if sess.OperationTime() == nil {
		// A standalone server keeps no operation time; it has no secondaries.
		sess.EndSession(context.Background())
		return ctx, func() {}, nil
	}
	return sctx, func() { sess.EndSession(context.Background()) }, nil
}

// defaultAuthSource is where a user signs in when the string names no
// authSource or database: $external for PLAIN (LDAP), else admin.
func defaultAuthSource(mechanism string) string {
	if mechanism == "PLAIN" {
		return "$external"
	}
	return "admin"
}

// MongoDB's error codes Foundry words.
const (
	mongodbUnauthorized         = 13
	mongodbAuthenticationFailed = 18
	mongodbAtlasError           = 8000
	// A change stream's resume point is gone: the oplog rolled past it
	// (ChangeStreamHistoryLost), or the token no longer names one.
	mongodbHistoryLost       = 286
	mongodbChangeStreamFatal = 280
	mongodbInvalidResume     = 260
	// A stored token MongoDB can't read at all: its _data isn't a string,
	// or isn't a key string.
	mongodbBadResumeToken = 40647
	mongodbKeyStringError = 50811
	// mongodbObjectTooLarge is a change event over 16 MB (BSONObjectTooLarge):
	// every read resumes before it and fails the same way.
	mongodbObjectTooLarge = 10334
	// mongodbNotReplicated is $changeStream on a standalone server.
	mongodbNotReplicated = 40573
)

// mongodbErrors are err and the last error of each server a failed server
// selection knew, where a refused dial or TLS handshake waits.
func mongodbErrors(err error) []error {
	errs := []error{err}
	var sel topology.ServerSelectionError
	if errors.As(err, &sel) {
		for _, s := range sel.Desc.Servers {
			if s.LastError != nil {
				errs = append(errs, s.LastError)
			}
		}
	}
	return errs
}

// mongodbAuthFailed is MongoDB refusing the user and password: its
// AuthenticationFailed, or Atlas's own words for it.
func mongodbAuthFailed(err error) bool {
	codes := mongo.ErrorCodes(err)
	return slices.Contains(codes, mongodbAuthenticationFailed) ||
		slices.Contains(codes, mongodbAtlasError) && strings.Contains(strings.ToLower(err.Error()), "auth")
}

// mongodbUnauthorizedErr is the user lacking a privilege: MongoDB's
// Unauthorized, or Atlas's own words for it.
func mongodbUnauthorizedErr(err error) bool {
	codes := mongo.ErrorCodes(err)
	return slices.Contains(codes, mongodbUnauthorized) ||
		slices.Contains(codes, mongodbAtlasError) && strings.Contains(err.Error(), "not allowed to do action")
}

// mongodbFailure words a driver error for the customer. what is what a
// refused read was doing ("read collection shop.orders"); driver text can
// name hosts, so it stays in the wrapped error, for the log.
func mongodbFailure(err error, what string) error {
	var invalidErr *InvalidError
	var refusedErr *RefusedError
	if errors.As(err, &invalidErr) || errors.As(err, &refusedErr) {
		return err
	}
	if what == "" {
		what = "connect"
	}
	errs := mongodbErrors(err)
	for _, e := range errs {
		var dnsErr *net.DNSError
		switch {
		case errors.Is(e, ErrPrivateAddress):
			return invalid("a host of this deployment is not on the public internet; Helix can only reach public hosts (Atlas: use the public connection string, not a private endpoint's)")
		case mongodbAuthFailed(e):
			return rejectedCredential("MongoDB", err, "MongoDB refused the sign-in; check the user, the password and the authSource (the database the user was made in, usually admin), then test again")
		case mongodbUnauthorizedErr(e):
			return refused(err, "the user may not %s; grant it the read role on the databases to read, then test again", what)
		case errors.As(e, &dnsErr) && dnsErr.IsNotFound:
			return refused(err, "found no host %s; check the hosts in the connection string", dnsErr.Name)
		case tlsFailureRE.MatchString(e.Error()):
			return refused(err, "TLS verification failed; check the CA certificate, that the hosts match the server's certificate, and tls in the connection string, then test again")
		}
	}
	var sel topology.ServerSelectionError
	if errors.As(err, &sel) || mongo.IsTimeout(err) || mongo.IsNetworkError(err) {
		return refused(err, "could not reach the deployment's primary; check the hosts, ports and replicaSet, and that its firewall (Atlas: Network Access › IP Access List) allows Helix's address, then test again")
	}
	return refused(err, "MongoDB refused to %s; check the connection string, then test again", what)
}

// Discover lists the collections the user may read, each a table whose
// columns are inferred from a sample of its documents, and decides whether
// change streams follow them (ChangeStreams in the settings it returns).
func (k *mongodbKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	s, u, err := decodeMongoDBSettings(src.Settings)
	if err != nil {
		return Discovery{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	client, err := k.connect(ctx, s, u, src.Secret)
	if err != nil {
		return Discovery{}, err
	}
	defer func() { _ = client.Disconnect(context.Background()) }() // the reads are done
	var hello struct {
		SetName string `bson:"setName"`
		Msg     string `bson:"msg"`
	}
	if err := client.Database("admin").RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err != nil {
		return Discovery{}, mongodbFailure(err, "")
	}
	replicated := hello.SetName != "" || hello.Msg == "isdbgrid"

	databases := s.Databases
	if len(databases) == 0 {
		names, err := client.ListDatabaseNames(ctx, bson.D{}, options.ListDatabases().SetAuthorizedDatabases(true))
		if err != nil {
			return Discovery{}, mongodbFailure(err, "list the databases; name the databases to read instead")
		}
		for _, name := range names {
			if name != "admin" && name != "local" && name != "config" {
				databases = append(databases, name)
			}
		}
		if len(databases) == 0 {
			return Discovery{}, invalid("the user can read no database; name the databases to read, or grant it the read role on them")
		}
	}
	slices.Sort(databases)

	var d Discovery
	byDatabase := map[string][]string{}
	for _, db := range databases {
		specs, err := client.Database(db).ListCollectionSpecifications(ctx, bson.D{},
			options.ListCollections().SetNameOnly(true).SetAuthorizedCollections(true))
		// A sync never reads a chosen database it can't list as empty: the
		// user losing its role would otherwise drop every table it held.
		if err != nil && mongodbUnauthorizedErr(err) && !src.ForSync {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: db, Reason: "the user may not list its collections; grant it the read role on " + db})
			continue
		}
		if err != nil {
			return Discovery{}, mongodbFailure(err, "list the collections of "+db)
		}
		slices.SortFunc(specs, func(a, b mongo.CollectionSpecification) int { return strings.Compare(a.Name, b.Name) })
		readable := 0
		for _, spec := range specs {
			name := db + "." + spec.Name
			switch {
			case strings.HasPrefix(spec.Name, "system.") || len(s.Tables) > 0 && !slices.Contains(s.Tables, name):
				continue
			case spec.Type == "view":
				d.Unavailable = append(d.Unavailable, Unavailable{Name: name, Reason: "a view; Helix reads collections, so choose the ones it is built on"})
				continue
			case spec.Type == "timeseries":
				d.Unavailable = append(d.Unavailable, Unavailable{Name: name, Reason: "a time series collection, which Helix doesn't read"})
				continue
			}
			readable++
			byDatabase[db] = append(byDatabase[db], spec.Name)
		}
		if readable == 0 && len(s.Databases) > 0 && len(s.Tables) == 0 && !slices.ContainsFunc(d.Unavailable, func(x Unavailable) bool { return strings.HasPrefix(x.Name, db+".") }) {
			const why = "no collection the user can read; check the database's name and that the user has the read role on it"
			if src.ForSync {
				return Discovery{}, refused(nil, "database %s holds %s", db, why)
			}
			d.Unavailable = append(d.Unavailable, Unavailable{Name: db, Reason: why})
		}
	}

	var widened []string
	for _, db := range databases {
		for _, coll := range byDatabase[db] {
			name := db + "." + coll
			t, wide, err := mongodbSample(ctx, client.Database(db).Collection(coll), name, s.SampleSize, !src.ForSync)
			if err != nil {
				if mongodbUnauthorizedErr(err) {
					d.Unavailable = append(d.Unavailable, Unavailable{Name: name, Reason: "the user may not read it; grant it the read role on " + db})
					continue
				}
				return Discovery{}, mongodbFailure(err, "read collection "+name)
			}
			widened = append(widened, wide...)
			d.Tables = append(d.Tables, t)
		}
	}
	for _, t := range s.Tables {
		if !slices.ContainsFunc(d.Tables, func(x Table) bool { return x.Name == t }) &&
			!slices.ContainsFunc(d.Unavailable, func(x Unavailable) bool { return x.Name == t }) {
			return Discovery{}, invalid("collection %q is not in this deployment, or the user cannot read it", t)
		}
	}
	for _, table := range slices.Sorted(maps.Keys(s.CursorFields)) {
		i := slices.IndexFunc(d.Tables, func(x Table) bool { return x.Name == table })
		if i < 0 {
			if slices.ContainsFunc(d.Unavailable, func(x Unavailable) bool { return x.Name == table }) {
				continue
			}
			return Discovery{}, invalid("cursor field %s names collection %s, which is not in this deployment", s.CursorFields[table], table)
		}
		if err := checkMongoDBCursorField(d.Tables[i], s.CursorFields[table]); err != nil {
			return Discovery{}, err
		}
	}

	streams, why := false, ""
	if replicated && len(d.Tables) > 0 {
		streams = true
		for _, db := range databases {
			if len(byDatabase[db]) == 0 {
				continue
			}
			cs, err := client.Database(db).Watch(ctx, mongo.Pipeline{}, options.ChangeStream().SetBatchSize(1))
			if err != nil {
				streams = false
				switch {
				case mongodbUnauthorizedErr(err):
					why = fmt.Sprintf("the user may not open change streams on database %s (the read role allows it)", db)
				case slices.Contains(mongo.ErrorCodes(err), mongodbNotReplicated):
					why = "the deployment has no change streams"
				default:
					return Discovery{}, mongodbFailure(err, "open a change stream on "+db)
				}
				break
			}
			_ = cs.Close(ctx) // only opened to check the user may
		}
	}
	s.ChangeStreams = streams
	if d.Settings, err = json.Marshal(s); err != nil {
		return Discovery{}, err
	}
	if src.ForSync {
		return d, nil
	}
	if len(widened) > 0 {
		d.Warnings = append(d.Warnings, fmt.Sprintf("in the %d documents sampled per collection, %s; such a field is read as text", s.SampleSize, strings.Join(widened, "; ")))
	}
	var unfollowed []string
	for _, t := range d.Tables {
		if !streams && s.CursorFields[t.Name] == "" {
			unfollowed = append(unfollowed, t.Name)
		}
	}
	switch {
	case len(unfollowed) == 0:
	case why != "":
		d.Warnings = append(d.Warnings, fmt.Sprintf("%s, so %d collections without a cursor field are read in full on every sync", why, len(unfollowed)))
	case !replicated:
		d.Warnings = append(d.Warnings, fmt.Sprintf("this is a standalone server, which has no change streams, so %d collections without a cursor field are read in full on every sync: run it as a replica set, or give large collections a cursor field", len(unfollowed)))
	}
	indexed := map[string]bool{}
	for table := range s.CursorFields {
		db, coll, _ := splitMongoDBTable(table)
		specs, err := client.Database(db).Collection(coll).Indexes().ListSpecifications(ctx)
		if err != nil {
			continue // the user may not list indexes; the reads still work
		}
		for _, spec := range specs {
			if first, err := spec.KeysDocument.IndexErr(0); err == nil {
				indexed[table+"."+first.Key()] = true
			}
		}
	}
	d.Warnings = append(d.Warnings, unindexedCursorColumns(s.CursorFields, indexed, func(table, field string) string {
		db, coll, _ := splitMongoDBTable(table)
		return fmt.Sprintf("db.getSiblingDB(%q).getCollection(%q).createIndex({%q: 1})", db, coll, field)
	})...)
	return d, nil
}

// mongodbCursorTypes are the column types a cursor field may have.
var mongodbCursorTypes = []string{"date", "timestamp", "int", "long"}

// checkMongoDBCursorField refuses a cursor field the sample didn't see, or
// whose values a change read can't compare.
func checkMongoDBCursorField(t Table, field string) error {
	typ := cursorColumnType(t, field)
	switch {
	case typ == "":
		return invalid("collection %s has no field %s in its sample to use as its cursor", t.Name, field)
	case !slices.Contains(mongodbCursorTypes, typ):
		return invalid("cursor field %s of %s holds %s; choose a field holding dates, timestamps or integers", field, t.Name, typ)
	}
	return nil
}

// mongodbSample reads a collection's first and last half of sample by _id,
// an index every collection has, so a sample of a big collection reads only
// those documents and two syncs infer the same columns while its ends don't
// change. It returns the table, its columns as mongodbSchema infers them,
// and a line per widened field. preview keeps five documents as rows.
func mongodbSample(ctx context.Context, coll *mongo.Collection, name string, sample int, preview bool) (Table, []string, error) {
	schema := newMongoDBSchema()
	seen := map[string]bool{}
	t := Table{Name: name, PrimaryKey: []string{"_id"}}
	for _, order := range []int{1, -1} {
		limit := int64(sample / 2)
		if order < 0 {
			limit = int64(sample) - limit
		}
		cur, err := coll.Find(ctx, bson.D{}, options.Find().SetSort(bson.D{{Key: "_id", Value: order}}).SetLimit(limit).SetBatchSize(mongodbBatch))
		if err != nil {
			return t, nil, err
		}
		for cur.Next(ctx) {
			id := string(cur.Current.Lookup("_id").Value)
			if seen[id] {
				continue
			}
			seen[id] = true
			if err := schema.add(cur.Current); err != nil {
				_ = cur.Close(ctx)
				return t, nil, err
			}
			if preview && len(t.Preview) < 5 {
				row, _, err := mongodbRow(cur.Current, nil)
				if err != nil {
					_ = cur.Close(ctx)
					return t, nil, err
				}
				t.Preview = append(t.Preview, row)
			}
		}
		err = cur.Err()
		_ = cur.Close(ctx)
		if err != nil {
			return t, nil, err
		}
	}
	var widened []string
	t.Columns, widened = schema.columns(name)
	if n, err := coll.EstimatedDocumentCount(ctx); err == nil && n > 0 {
		t.EstimatedRows = &n
	}
	return t, widened, nil
}

// mongodbSchema gathers the types of a sample's top-level fields.
type mongodbSchema struct {
	order  []string
	fields map[string]*mongodbFieldTypes
	docs   int
}

type mongodbFieldTypes struct {
	types []string // non-null types, in the order seen
	null  bool
	seen  int
}

func newMongoDBSchema() *mongodbSchema {
	return &mongodbSchema{fields: map[string]*mongodbFieldTypes{}}
}

func (sc *mongodbSchema) add(doc bson.Raw) error {
	elements, err := doc.Elements()
	if err != nil {
		return err
	}
	sc.docs++
	for _, e := range elements {
		key := e.Key()
		f := sc.fields[key]
		if f == nil {
			f = &mongodbFieldTypes{}
			sc.fields[key] = f
			sc.order = append(sc.order, key)
		}
		f.seen++
		typ := mongodbTypeName(e.Value())
		switch {
		case typ == "null":
			f.null = true
		case !slices.Contains(f.types, typ):
			f.types = append(f.types, typ)
		}
	}
	return nil
}

// columns are the sample's fields in the order first seen, _id first, each
// typed by mongodbColumnType; a field missing from a document or null in one
// is nullable. widened says, per field read as text, the types it holds.
func (sc *mongodbSchema) columns(table string) (cols []Column, widened []string) {
	order := slices.Clone(sc.order)
	if i := slices.Index(order, "_id"); i > 0 {
		order = append([]string{"_id"}, slices.Delete(order, i, i+1)...)
	}
	for _, name := range order {
		f := sc.fields[name]
		typ, wide := mongodbColumnType(f.types)
		if wide {
			widened = append(widened, fmt.Sprintf("%s.%s holds %s", table, name, strings.Join(f.types, ", ")))
		}
		cols = append(cols, Column{Name: name, Type: typ, Nullable: name != "_id" && (f.null || f.seen < sc.docs)})
	}
	return cols, widened
}

// mongodbColumnType is the one type a field's values are read as: its own
// when the sample saw one; the widest number when it saw numbers only (int
// and long are long; with double, double; with decimal, decimal, written as
// text so no digit is lost); null when it saw only nulls; else text
// ("string"), widened.
func mongodbColumnType(types []string) (typ string, widened bool) {
	switch {
	case len(types) == 0:
		return "null", false
	case len(types) == 1:
		return types[0], false
	}
	rank := map[string]int{"int": 1, "long": 2, "double": 3, "decimal": 4}
	widest := ""
	for _, t := range types {
		if rank[t] == 0 {
			return "string", true
		}
		if rank[t] > rank[widest] {
			widest = t
		}
	}
	return widest, false
}

// mongodbTypeName is a value's type by MongoDB's $type alias, "uuid" for a
// standard UUID binary.
func mongodbTypeName(v bson.RawValue) string {
	switch v.Type {
	case bson.TypeDouble:
		return "double"
	case bson.TypeString:
		return "string"
	case bson.TypeEmbeddedDocument:
		return "object"
	case bson.TypeArray:
		return "array"
	case bson.TypeBinary:
		if subtype, data := v.Binary(); subtype == bson.TypeBinaryUUID && len(data) == 16 {
			return "uuid"
		}
		return "binData"
	case bson.TypeUndefined, bson.TypeNull:
		return "null"
	case bson.TypeObjectID:
		return "objectId"
	case bson.TypeBoolean:
		return "bool"
	case bson.TypeDateTime:
		return "date"
	case bson.TypeRegex:
		return "regex"
	case bson.TypeDBPointer:
		return "dbPointer"
	case bson.TypeJavaScript:
		return "javascript"
	case bson.TypeSymbol:
		return "symbol"
	case bson.TypeCodeWithScope:
		return "javascriptWithScope"
	case bson.TypeInt32:
		return "int"
	case bson.TypeTimestamp:
		return "timestamp"
	case bson.TypeInt64:
		return "long"
	case bson.TypeDecimal128:
		return "decimal"
	case bson.TypeMinKey:
		return "minKey"
	case bson.TypeMaxKey:
		return "maxKey"
	}
	return "unknown"
}

// mongodbRow encodes one document as one JSON object, its fields in the
// document's order. types are the table's column types: a field of a
// "string" column (one the sample widened), or one the table has no column
// for, is written as text, and a number in a "decimal" column as its digits,
// so every value of a column has its column's JSON type. Full and change
// reads both encode here, so a row's bytes match. extra are the fields the
// table has no column for; a nil types writes every value as it is.
func mongodbRow(doc bson.Raw, types map[string]string) (row json.RawMessage, extra []string, err error) {
	elements, err := doc.Elements()
	if err != nil {
		return nil, nil, err
	}
	out := []byte{'{'}
	for i, e := range elements {
		if i > 0 {
			out = append(out, ',')
		}
		key, _ := json.Marshal(e.Key()) // a string always encodes
		out = append(append(out, key...), ':')
		typ := ""
		if types != nil {
			var ok bool
			if typ, ok = types[e.Key()]; !ok {
				typ, extra = "string", append(extra, e.Key())
			}
		}
		if out, err = appendMongoDBCell(out, e.Value(), typ); err != nil {
			return nil, nil, fmt.Errorf("field %s: %w", e.Key(), err)
		}
	}
	return append(out, '}'), extra, nil
}

// appendMongoDBCell appends v as its column's JSON type (mongodbRow).
func appendMongoDBCell(out []byte, v bson.RawValue, typ string) ([]byte, error) {
	switch {
	case v.Type == bson.TypeNull || v.Type == bson.TypeUndefined:
		return append(out, "null"...), nil
	case typ == "string" && v.Type != bson.TypeString,
		typ == "decimal" && (v.Type == bson.TypeInt32 || v.Type == bson.TypeInt64 || v.Type == bson.TypeDouble):
		natural, err := appendMongoDBValue(nil, v)
		if err != nil {
			return nil, err
		}
		text := string(natural)
		if strings.HasPrefix(text, `"`) {
			if err := json.Unmarshal(natural, &text); err != nil {
				return nil, err
			}
		}
		quoted, _ := json.Marshal(text) // a string always encodes
		return append(out, quoted...), nil
	}
	return appendMongoDBValue(out, v)
}

// appendMongoDBValue appends v as JSON: numbers as numbers (NaN and the
// infinities as text), Decimal128 as its exact digits in a string, ObjectId
// as hex, dates as UTC ISO 8601 with milliseconds, timestamps as the UTC
// second they hold, a standard UUID binary as its canonical text and other
// binary as base64, documents and arrays as JSON with their fields in order.
func appendMongoDBValue(out []byte, v bson.RawValue) ([]byte, error) {
	str := func(s string) []byte {
		b, _ := json.Marshal(s) // a string always encodes
		return append(out, b...)
	}
	switch v.Type {
	case bson.TypeDouble:
		f := v.Double()
		switch {
		case math.IsNaN(f):
			return str("NaN"), nil
		case math.IsInf(f, 1):
			return str("Infinity"), nil
		case math.IsInf(f, -1):
			return str("-Infinity"), nil
		}
		b, err := json.Marshal(f)
		return append(out, b...), err
	case bson.TypeString:
		return str(v.StringValue()), nil
	case bson.TypeSymbol:
		return str(v.Symbol()), nil
	case bson.TypeJavaScript:
		return str(v.JavaScript()), nil
	case bson.TypeCodeWithScope:
		code, _ := v.CodeWithScope()
		return str(code), nil
	case bson.TypeEmbeddedDocument:
		elements, err := v.Document().Elements()
		if err != nil {
			return nil, err
		}
		out = append(out, '{')
		for i, e := range elements {
			if i > 0 {
				out = append(out, ',')
			}
			key, _ := json.Marshal(e.Key())
			if out, err = appendMongoDBValue(append(append(out, key...), ':'), e.Value()); err != nil {
				return nil, err
			}
		}
		return append(out, '}'), nil
	case bson.TypeArray:
		values, err := v.Array().Values()
		if err != nil {
			return nil, err
		}
		out = append(out, '[')
		for i, item := range values {
			if i > 0 {
				out = append(out, ',')
			}
			if out, err = appendMongoDBValue(out, item); err != nil {
				return nil, err
			}
		}
		return append(out, ']'), nil
	case bson.TypeBinary:
		subtype, data := v.Binary()
		if subtype == bson.TypeBinaryUUID && len(data) == 16 {
			h := hex.EncodeToString(data)
			return str(h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]), nil
		}
		return str(base64.StdEncoding.EncodeToString(data)), nil
	case bson.TypeUndefined, bson.TypeNull:
		return append(out, "null"...), nil
	case bson.TypeObjectID:
		return str(v.ObjectID().Hex()), nil
	case bson.TypeBoolean:
		return strconv.AppendBool(out, v.Boolean()), nil
	case bson.TypeDateTime:
		return str(time.UnixMilli(v.DateTime()).UTC().Format("2006-01-02T15:04:05.000Z")), nil
	case bson.TypeRegex:
		pattern, opts := v.Regex()
		return str("/" + pattern + "/" + opts), nil
	case bson.TypeDBPointer:
		ns, id := v.DBPointer()
		ref, _ := json.Marshal(ns)
		return append(append(append(append(out, `{"$ref":`...), ref...), `,"$id":"`+id.Hex()...), `"}`...), nil
	case bson.TypeInt32:
		return strconv.AppendInt(out, int64(v.Int32()), 10), nil
	case bson.TypeInt64:
		return strconv.AppendInt(out, v.Int64(), 10), nil
	case bson.TypeTimestamp:
		t, _ := v.Timestamp()
		return str(time.Unix(int64(t), 0).UTC().Format(time.RFC3339)), nil
	case bson.TypeDecimal128:
		return str(v.Decimal128().String()), nil
	case bson.TypeMinKey:
		return str("MinKey"), nil
	case bson.TypeMaxKey:
		return str("MaxKey"), nil
	}
	return nil, fmt.Errorf("unknown BSON type %#x", byte(v.Type))
}

// mongodbColumnTypes are a table's columns by name, as mongodbRow reads them.
func mongodbColumnTypes(t Table) map[string]string {
	types := make(map[string]string, len(t.Columns))
	for _, c := range t.Columns {
		types[c.Name] = c.Type
	}
	return types
}

// Sync streams every document of one collection, a batch at a time, primary
// reads at majority on a replicated deployment, so a full read that a change
// stream started before sees every change the stream's start had. A field
// the sample didn't see is read as text and added to the columns returned.
func (k *mongodbKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	s, u, err := decodeMongoDBSettings(src.Settings)
	if err != nil {
		return table, err
	}
	db, coll, err := splitMongoDBTable(table.Name)
	if err != nil {
		return table, err
	}
	client, err := k.connect(ctx, s, u, src.Secret)
	if err != nil {
		return table, err
	}
	defer func() { _ = client.Disconnect(context.Background()) }() // the read is done
	ctx, end, err := mongodbReadContext(ctx, client, u)
	if err != nil {
		return table, err
	}
	defer end()
	cur, err := k.collection(client, s, db, coll).Find(ctx, bson.D{}, options.Find().SetBatchSize(mongodbBatch))
	if err != nil {
		return table, mongodbFailure(err, "read collection "+table.Name)
	}
	defer func() { _ = cur.Close(context.Background()) }() // the read is done
	types := mongodbColumnTypes(table)
	table.Columns = slices.Clone(table.Columns)
	for cur.Next(ctx) {
		row, extra, err := mongodbRow(cur.Current, types)
		if err != nil {
			return table, fmt.Errorf("encode a document of %s: %w", table.Name, err)
		}
		for _, name := range extra {
			types[name] = "string"
			table.Columns = append(table.Columns, Column{Name: name, Type: "string", Nullable: true})
		}
		if err := w.WriteJSON(row); err != nil {
			return table, err
		}
	}
	if err := cur.Err(); err != nil {
		return table, mongodbFailure(err, "read collection "+table.Name)
	}
	return table, nil
}

// collection reads at majority where the deployment replicates, so nothing
// read can be rolled back.
func (k *mongodbKind) collection(client *mongo.Client, s MongoDBSettings, db, coll string) *mongo.Collection {
	opts := options.Collection()
	if s.ChangeStreams {
		opts.SetReadConcern(readconcern.Majority())
	}
	return client.Database(db).Collection(coll, opts)
}
