package connector

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	gomysql "github.com/go-mysql-org/go-mysql/mysql"
	binlogdatapb "github.com/planetscale/vitess-types/gen/vitess/binlogdata/v22"
	querypb "github.com/planetscale/vitess-types/gen/vitess/query/v22"
	topodatapb "github.com/planetscale/vitess-types/gen/vitess/topodata/v22"
	vtgatepb "github.com/planetscale/vitess-types/gen/vitess/vtgate/v22"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// Vitess, which PlanetScale runs, gives clients no binlog to replicate. Its
// change stream is vtgate's VStream: a gRPC call that sends every committed
// transaction of a keyspace from a position, a VGTID of one GTID set per
// shard. A change read streams from the cursor's VGTID to the one current
// when it began, collecting changed keys as the binlog reader does, and
// fetches each changed row with the full read's query.

// vtgateTarget is where a database's VStream is read.
type vtgateTarget struct {
	// Addr is vtgate's gRPC address, host:port.
	Addr string
	// Cells are the Vitess cells to stream from; empty for vtgate's own.
	Cells string
	// Plaintext talks to a test vtgate without TLS. The password travels as a
	// basic auth header, so PlanetScale's is always TLS, whatever the
	// settings say for MySQL.
	Plaintext bool
}

// vitessKeyspace is the keyspace a database name names: PlanetScale takes a
// tablet type after an @ ("shop@replica").
func vitessKeyspace(database string) string {
	keyspace, _, _ := strings.Cut(database, "@")
	return keyspace
}

// gate is where s's VStream is read, nil for a server whose changes come from its binlog.
func (k *mysqlKind) gate(s DatabaseSettings) *vtgateTarget {
	if k.vtgate != nil {
		return k.vtgate(s)
	}
	return planetScaleVTGate(s)
}

// planetScaleVTGate finds PlanetScale's vtgate: its MySQL hosts serve the
// gRPC API on port 443 of the same name. Nil for any other server.
func planetScaleVTGate(s DatabaseSettings) *vtgateTarget {
	if !strings.HasSuffix(strings.ToLower(strings.TrimSuffix(s.Host, ".")), ".psdb.cloud") {
		return nil
	}
	return &vtgateTarget{Addr: net.JoinHostPort(s.Host, "443"), Cells: "planetscale_operator_default"}
}

const (
	// vstreamProcedure is vtgate's VStream method, the same in every Vitess release.
	vstreamProcedure = "/vtgateservice.Vitess/VStream"
	// vstreamMaxMessage bounds one VStream message; a message holds at least
	// one row, and vtgate itself sends at most 64 MiB.
	vstreamMaxMessage = 256 << 20
	// vstreamCurrent asks a shard for the position it is at.
	vstreamCurrent = "current"
)

// vstreamShard is one shard's position in a VStream cursor.
type vstreamShard struct {
	Keyspace string `json:"keyspace"`
	Shard    string `json:"shard"`
	GTID     string `json:"gtid"`
}

// mysqlVStreamCursor is a VStream-reading connector's change cursor.
type mysqlVStreamCursor struct {
	Version int            `json:"version,omitempty"`
	VGTID   []vstreamShard `json:"vgtid"`
	CDC     mysqlCDCStatus `json:"cdc"`
}

// vstreamPosition is a VGTID as the connector's CDC status shows it.
func vstreamPosition(vgtid []vstreamShard) string {
	parts := make([]string, len(vgtid))
	for i, s := range vgtid {
		parts[i] = s.Keyspace + "/" + s.Shard + "@" + s.GTID
	}
	return strings.Join(parts, " ")
}

// vstreamBasicAuth sends the database password as vtgate's basic auth, which
// PlanetScale checks as it checks a MySQL login.
type vstreamBasicAuth struct {
	header string
	secure bool
}

func (a vstreamBasicAuth) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": a.header}, nil
}

func (a vstreamBasicAuth) RequireTransportSecurity() bool { return a.secure }

// vstream opens a VStream from vgtid over the given tables. The caller
// cancels ctx to end it.
func (k *mysqlKind) vstream(ctx context.Context, gate *vtgateTarget, s DatabaseSettings, password string,
	vgtid []vstreamShard, tables []string) (grpc.ClientStream, func(), error) {
	creds := credentials.NewTLS((&DatabaseSettings{Host: s.Host, CA: s.CA}).tlsConfig())
	if gate.Plaintext {
		creds = insecure.NewCredentials()
	}
	auth := vstreamBasicAuth{header: "Basic " + base64.StdEncoding.EncodeToString([]byte(s.User+":"+password)), secure: !gate.Plaintext}
	conn, err := grpc.NewClient("passthrough:///"+gate.Addr,
		grpc.WithTransportCredentials(creds),
		grpc.WithPerRPCCredentials(auth),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return k.guard.DialContext(ctx, "tcp", addr)
		}),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(vstreamMaxMessage)))
	if err != nil {
		return nil, nil, err
	}
	req := &vtgatepb.VStreamRequest{
		// The primary: every database has one, and its positions are the SQL reads'.
		TabletType: topodatapb.TabletType_PRIMARY,
		Vgtid:      &binlogdatapb.VGtid{},
		Filter:     &binlogdatapb.Filter{},
		Flags:      &vtgatepb.VStreamFlags{StopOnReshard: true, Cells: gate.Cells},
	}
	for _, p := range vgtid {
		req.Vgtid.ShardGtids = append(req.Vgtid.ShardGtids, &binlogdatapb.ShardGtid{Keyspace: p.Keyspace, Shard: p.Shard, Gtid: p.GTID})
	}
	for _, t := range tables {
		// A regular expression (a match starting with a slash) streams whole
		// rows by itself; a table's name needs its query.
		rule := &binlogdatapb.Rule{Match: t}
		if !strings.HasPrefix(t, "/") {
			rule.Filter = "select * from " + mysqlIdentifier(t)
		}
		req.Filter.Rules = append(req.Filter.Rules, rule)
	}
	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{StreamName: "VStream", ServerStreams: true}, vstreamProcedure)
	if err == nil {
		err = stream.SendMsg(req)
	}
	if err == nil {
		err = stream.CloseSend()
	}
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return stream, func() { _ = conn.Close() }, nil
}

// vstreamCurrent reads the keyspace's position on every shard: a stream from
// "current" begins with it.
func (k *mysqlKind) vstreamCurrent(ctx context.Context, gate *vtgateTarget, s DatabaseSettings, password string) ([]vstreamShard, error) {
	ctx, cancel := context.WithTimeout(ctx, mysqlBinlogIdle)
	defer cancel()
	stream, closeConn, err := k.vstream(ctx, gate, s, password,
		[]vstreamShard{{Keyspace: vitessKeyspace(s.Database), GTID: vstreamCurrent}}, []string{"/.*/"})
	if err != nil {
		return nil, err
	}
	defer closeConn()
	for {
		var res vtgatepb.VStreamResponse
		if err := stream.RecvMsg(&res); err != nil {
			return nil, err
		}
		for _, ev := range res.Events {
			if ev.Type != binlogdatapb.VEventType_VGTID {
				continue
			}
			// vtgate fills in each shard as its stream starts; a shard still
			// at "current" hasn't reported yet.
			vgtid := vstreamShards(ev.Vgtid)
			if len(vgtid) > 0 && !slices.ContainsFunc(vgtid, func(p vstreamShard) bool { return p.GTID == vstreamCurrent || p.GTID == "" }) {
				return vgtid, nil
			}
		}
	}
}

func vstreamShards(v *binlogdatapb.VGtid) []vstreamShard {
	var out []vstreamShard
	for _, g := range v.GetShardGtids() {
		out = append(out, vstreamShard{Keyspace: g.Keyspace, Shard: g.Shard, GTID: g.Gtid})
	}
	return out
}

// vstreamReached reports a VGTID at or past target on every shard target names.
func vstreamReached(at, target []vstreamShard) bool {
	for _, t := range target {
		i := slices.IndexFunc(at, func(p vstreamShard) bool { return p.Keyspace == t.Keyspace && p.Shard == t.Shard })
		if i < 0 || !vstreamGTIDAtLeast(at[i].GTID, t.GTID) {
			return false
		}
	}
	return true
}

// vstreamGTIDAtLeast compares two Vitess positions, "MySQL56/" and a GTID
// set; a position in another flavor is at least another only when equal.
func vstreamGTIDAtLeast(at, target string) bool {
	if at == target {
		return true
	}
	a, okA := strings.CutPrefix(at, "MySQL56/")
	t, okT := strings.CutPrefix(target, "MySQL56/")
	if !okA || !okT {
		return false
	}
	aSet, errA := gomysql.ParseMysqlGTIDSet(a)
	tSet, errT := gomysql.ParseMysqlGTIDSet(t)
	return errA == nil && errT == nil && aSet.Contain(tSet)
}

// sameShards reports two VGTIDs over the same shards: a keyspace resharded
// since the cursor can't continue from it.
func sameShards(a, b []vstreamShard) bool {
	key := func(p vstreamShard) string { return p.Keyspace + "/" + p.Shard }
	ak, bk := make([]string, len(a)), make([]string, len(b))
	for i, p := range a {
		ak[i] = key(p)
	}
	for i, p := range b {
		bk[i] = key(p)
	}
	slices.Sort(ak)
	slices.Sort(bk)
	return slices.Equal(ak, bk)
}

func (k *mysqlKind) startVStream(ctx context.Context, gate *vtgateTarget, s DatabaseSettings, src Source) (Start, error) {
	vgtid, err := k.vstreamCurrent(ctx, gate, s, src.Secret)
	if err != nil {
		return Start{}, vstreamFailure(err)
	}
	cursor, err := json.Marshal(mysqlVStreamCursor{Version: mysqlCursorVersion, VGTID: vgtid, CDC: mysqlCDCStatus{Position: vstreamPosition(vgtid)}})
	return Start{Cursor: cursor}, err
}

// vstreamChanges reads the VStream from the cursor to the position current
// when it began, as binlogChanges reads the binlog:
//  1. Read the selected tables' columns, then the target position, so a DDL
//     after the column read is in the stream and resets its table.
//  2. Stream from the cursor, collecting changed keys and resets, until every
//     shard reaches the target. vtgate sends a position for every committed
//     transaction, whatever tables it touched, so the stream always gets there.
//  3. Fetch the remaining keys and return the position reached.
func (k *mysqlKind) vstreamChanges(ctx context.Context, gate *vtgateTarget, s DatabaseSettings, src Source, tables []Table,
	raw json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev mysqlVStreamCursor
	if err := json.Unmarshal(raw, &prev); err != nil || len(prev.VGTID) == 0 {
		return nil, ErrCursorExpired
	}
	db := k.open(s, src.Secret)
	defer db.Close()
	keyspace := vitessKeyspace(s.Database)
	columns, err := mysqlColumnsOf(ctx, db, keyspace, mysqlTableNames(tables))
	if err != nil {
		return nil, connectFailure(err)
	}
	r := newMySQLKeyRead(db, keyspace, w, tables, columns, prev.Version)
	target, err := k.vstreamCurrent(ctx, gate, s, src.Secret)
	if err != nil {
		return nil, vstreamFailure(err)
	}
	if !sameShards(prev.VGTID, target) {
		cdcResets.WithLabelValues("mysql", "resharded").Inc()
		return nil, &PositionLostError{Reason: "every table was read in full: the keyspace's shards changed"}
	}
	at := prev.VGTID
	switch {
	case vstreamReached(at, target):
		// Nothing committed since the cursor.
	case !r.following():
		// Every table is read in full this sync; their changes so far are in it.
		at = target
	default:
		if at, err = k.readVStream(ctx, gate, s, src.Secret, r, prev.VGTID, target); err != nil {
			return nil, err
		}
		for _, f := range r.tables {
			if err := r.flush(ctx, f); err != nil {
				return nil, err
			}
		}
	}
	next := mysqlVStreamCursor{Version: mysqlCursorVersion, VGTID: at, CDC: prev.CDC}
	next.CDC.Position = vstreamPosition(at)
	if r.lastReset != "" {
		now := time.Now().UTC()
		next.CDC.LastResetAt, next.CDC.LastReset = &now, r.lastReset
	}
	return json.Marshal(next)
}

// readVStream streams from the cursor until every shard reaches target and
// returns the position it reached. A stream that sends nothing for a minute
// is an outage, retried at the next attempt; the minute counts only the wait
// for the stream, not the fetches of changed rows, which use the caller's ctx.
func (k *mysqlKind) readVStream(parent context.Context, gate *vtgateTarget, s DatabaseSettings, password string,
	r *mysqlBinlogRead, from, target []vstreamShard) ([]vstreamShard, error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	idle := time.AfterFunc(mysqlBinlogIdle, func() { cancel(errVStreamIdle) })
	defer idle.Stop()
	var followed []string
	for name, f := range r.tables {
		if !f.reset {
			followed = append(followed, name)
		}
	}
	slices.Sort(followed)
	stream, closeConn, err := k.vstream(ctx, gate, s, password, from, followed)
	if err != nil {
		return nil, vstreamFailure(err)
	}
	defer closeConn()
	fields := map[string]*vstreamFields{}
	at := from
	for {
		var res vtgatepb.VStreamResponse
		if err := stream.RecvMsg(&res); err != nil {
			if cause := context.Cause(ctx); errors.Is(cause, errVStreamIdle) {
				err = cause
			}
			return nil, vstreamFailure(err)
		}
		idle.Stop()
		for _, ev := range res.Events {
			switch ev.Type {
			case binlogdatapb.VEventType_FIELD:
				r.vstreamFields(fields, ev.FieldEvent)
			case binlogdatapb.VEventType_ROW:
				if err := r.vstreamRows(parent, fields, ev.RowEvent); err != nil {
					return nil, err
				}
			case binlogdatapb.VEventType_DDL:
				r.statement(r.database, ev.Statement)
			case binlogdatapb.VEventType_JOURNAL:
				cdcResets.WithLabelValues("mysql", "resharded").Inc()
				return nil, &PositionLostError{Reason: "every table was read in full: the keyspace was resharded"}
			case binlogdatapb.VEventType_VGTID:
				at = vstreamShards(ev.Vgtid)
			}
		}
		// A response ends on a transaction's commit, so every row before the position is in hand.
		if vstreamReached(at, target) {
			return at, nil
		}
		idle.Reset(mysqlBinlogIdle)
	}
}

var errVStreamIdle = errors.New("the VStream sent nothing for a minute")

// vstreamFields is a table's columns as its stream sends them, with the
// ordinal of each key column.
type vstreamFields struct {
	keyAt []int
}

// vstreamTable is the table a stream event names: vtgate prefixes the keyspace.
func vstreamTable(name, keyspace string) string {
	return strings.TrimPrefix(name, keyspace+".")
}

// vstreamFields binds a followed table's key columns to their ordinals in the
// rows that follow. A key column the stream doesn't carry reads the table in full.
func (r *mysqlBinlogRead) vstreamFields(fields map[string]*vstreamFields, ev *binlogdatapb.FieldEvent) {
	f := r.tables[vstreamTable(ev.TableName, r.database)]
	if f == nil || f.reset {
		return
	}
	m := &vstreamFields{}
	for _, k := range f.key {
		at := slices.IndexFunc(ev.Fields, func(field *querypb.Field) bool { return field.Name == k.Name })
		if at < 0 {
			r.reset(f, "columns", "its key columns changed")
			return
		}
		m.keyAt = append(m.keyAt, at)
	}
	fields[f.name] = m
}

// vstreamRows records the key of every row image, before and after, as rows does for the binlog.
func (r *mysqlBinlogRead) vstreamRows(ctx context.Context, fields map[string]*vstreamFields, ev *binlogdatapb.RowEvent) error {
	f := r.tables[vstreamTable(ev.TableName, r.database)]
	if f == nil || f.reset {
		return nil
	}
	m := fields[f.name]
	if m == nil {
		r.reset(f, "columns", "its rows arrived before its columns")
		return nil
	}
	for _, change := range ev.RowChanges {
		for _, row := range []*querypb.Row{change.Before, change.After} {
			if row == nil {
				continue
			}
			values := vstreamValues(row)
			changed := mysqlChangedKey{args: make([]any, len(f.key)), key: map[string]any{}}
			keys := make([]any, len(f.key))
			complete := true
			for i, at := range m.keyAt {
				if at >= len(values) || values[at] == nil {
					complete = false
					break
				}
				arg, value, ok := f.key[i].keyValue(vstreamKeyValue(f.key[i], values[at]))
				if !ok {
					r.reset(f, "key type", "")
					return nil
				}
				changed.args[i], changed.key[f.key[i].Name], keys[i] = arg, value, value
			}
			// An image without its key is a partial after image; its before image carries the key.
			if !complete {
				continue
			}
			id, err := json.Marshal(keys)
			if err != nil {
				return fmt.Errorf("encode key of %s: %w", f.name, err)
			}
			f.pending[string(id)] = changed
		}
	}
	if len(f.pending) >= mysqlPendingKeys {
		return r.flush(ctx, f)
	}
	return nil
}

// vstreamValues splits a row into its values; a NULL is nil.
func vstreamValues(row *querypb.Row) [][]byte {
	out := make([][]byte, len(row.Lengths))
	offset := int64(0)
	for i, n := range row.Lengths {
		if n < 0 || offset+n > int64(len(row.Values)) {
			continue
		}
		// An empty value is not NULL, even when proto3 left Values out because every value is empty.
		out[i] = append([]byte{}, row.Values[offset:offset+n]...)
		offset += n
	}
	return out
}

// vstreamKeyValue turns a key value, which a stream sends as MySQL's text
// protocol would, into what the binlog reader gets for it.
func vstreamKeyValue(c mysqlColumn, raw []byte) any {
	switch c.DataType {
	case "tinyint", "smallint", "mediumint", "int", "bigint":
		if u, err := strconv.ParseUint(string(raw), 10, 64); err == nil && c.Unsigned {
			return u
		}
		if n, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
			return n
		}
		return nil
	case "decimal":
		return string(raw)
	}
	return raw
}

// vstreamFailure turns a VStream error into one the customer can act on.
func vstreamFailure(err error) error {
	switch st, _ := status.FromError(err); {
	case errors.Is(err, ErrCursorExpired):
		return err
	case errors.Is(err, ErrPrivateAddress):
		return connectFailure(err)
	case errors.Is(err, errVStreamIdle), errors.Is(err, io.EOF):
		return fmt.Errorf("read the change stream: %w", err)
	case strings.Contains(strings.ToLower(st.Message()), "purged"):
		cdcResets.WithLabelValues("mysql", "purged").Inc()
		return &PositionLostError{Reason: "every table was read in full: the binlog after the cursor was purged"}
	case strings.Contains(st.Message(), "GTIDSet Mismatch"):
		// The cursor is not in the server's history: a restored branch, or a
		// primary that lost transactions. Waiting never brings it back.
		cdcResets.WithLabelValues("mysql", "history").Inc()
		return &PositionLostError{Reason: "every table was read in full: the database's history no longer holds the cursor"}
	case st.Code() == codes.Unauthenticated || st.Code() == codes.PermissionDenied:
		return refused(err, "the change stream refused the password; check it can read this database, then test again")
	case st.Code() == codes.Unavailable || st.Code() == codes.DeadlineExceeded || st.Code() == codes.Canceled:
		return refused(err, "could not reach the database's change stream; Helix will retry")
	}
	return refused(err, "the database's change stream failed; Helix will retry")
}

// checkVStream proves a change read can follow the database: its position can be read.
func (k *mysqlKind) checkVStream(ctx context.Context, gate *vtgateTarget, s DatabaseSettings, src Source) error {
	if _, err := k.vstreamCurrent(ctx, gate, s, src.Secret); err != nil {
		return vstreamFailure(err)
	}
	return nil
}

func mysqlTableNames(tables []Table) []string {
	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = t.Name
	}
	return names
}
