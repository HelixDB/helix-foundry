package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// A MongoDB connector follows its collections two ways (Capture):
//
//   - change streams, on a replica set or sharded cluster whose user may open
//     them (MongoDBSettings.ChangeStreams) and a plan with log capture: one
//     stream per database, resumed from the token the last read stored. The
//     token is taken before the full read, so every change the full read
//     might miss is read after it; a token the oplog no longer holds asks
//     for a full read (PositionLostError).
//   - a cursor field the customer names, on a plan with cursor capture:
//     documents whose field reached the bound the last read took before it
//     read, as the SQL kinds' cursor columns.
//
// A cursor field sees no deletes; a change stream does. Either way the
// syncer still reads every collection in full now and then (reconcile).

func (k *mongodbKind) Capture(src Source, table string) Capture {
	s, _, err := decodeMongoDBSettings(src.Settings)
	switch {
	case err != nil:
		return CaptureFull
	case s.ChangeStreams && src.Allows(CaptureLog):
		return CaptureLog
	case s.CursorFields[table] != "" && src.Allows(CaptureCursor):
		return CaptureCursor
	}
	return CaptureFull
}

// mongodbCursor is a MongoDB connector's change cursor.
type mongodbCursor struct {
	// Streams are each database's change stream: the collections it follows
	// and the resume token, as MongoDB sent it, the next read resumes after.
	Streams map[string]mongodbStream `json:"streams,omitempty"`
	// Fields are each cursor-field collection's bound.
	Fields map[string]mongodbFieldCursor `json:"fields,omitempty"`
	// CDC is what the connector's page shows while streams follow it.
	CDC *mongodbCDCStatus `json:"cdc,omitempty"`
}

type mongodbStream struct {
	Collections []string `json:"collections"`
	Token       bson.Raw `json:"token"`
}

type mongodbFieldCursor struct {
	Field string `json:"field"`
	// Type is the field's column type: date, timestamp, int or long.
	Type string `json:"type"`
	// After is where the next read starts: an RFC 3339 time for a date or
	// timestamp, read from (inclusive), or the highest integer read, read
	// past; empty while an integer field holds none.
	After string `json:"after,omitempty"`
}

// mongodbCDCStatus is KeepLastReset's and cdcStatusToProto's "cdc" object:
// the cluster time the streams have read up to.
type mongodbCDCStatus struct {
	Position    string     `json:"position,omitempty"`
	LastResetAt *time.Time `json:"last_reset_at,omitempty"`
	LastReset   string     `json:"last_reset,omitempty"`
}

// split groups followed tables: streamed ones by database, cursor-field ones.
func (k *mongodbKind) split(src Source, tables []Table) (streamed map[string][]Table, fielded []Table) {
	streamed = map[string][]Table{}
	for _, t := range tables {
		switch k.Capture(src, t.Name) {
		case CaptureLog:
			db, _, err := splitMongoDBTable(t.Name)
			if err == nil {
				streamed[db] = append(streamed[db], t)
			}
		case CaptureCursor:
			fielded = append(fielded, t)
		}
	}
	return streamed, fielded
}

// mongodbPipeline matches a database stream's events about collections, and
// the events that end it, without the parts a read never uses: an update's
// description repeats what it changed, which with the whole document looked
// up can take an event past MongoDB's 16 MB limit.
func mongodbPipeline(collections []string) mongo.Pipeline {
	return mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "$or", Value: bson.A{
			bson.D{{Key: "ns.coll", Value: bson.D{{Key: "$in", Value: collections}}}},
			bson.D{{Key: "to.coll", Value: bson.D{{Key: "$in", Value: collections}}}},
			bson.D{{Key: "operationType", Value: bson.D{{Key: "$in", Value: bson.A{"dropDatabase", "invalidate"}}}}},
		}}}}},
		{{Key: "$project", Value: bson.D{{Key: "updateDescription", Value: 0}, {Key: "fullDocumentBeforeChange", Value: 0}}}},
	}
}

func collectionsOf(tables []Table) []string {
	var out []string
	for _, t := range tables {
		_, coll, _ := splitMongoDBTable(t.Name)
		out = append(out, coll)
	}
	slices.Sort(out)
	return out
}

func (k *mongodbKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	s, u, err := decodeMongoDBSettings(src.Settings)
	if err != nil {
		return Start{}, err
	}
	streamed, fielded := k.split(src, tables)
	if len(streamed) == 0 && len(fielded) == 0 {
		return Start{Cursor: json.RawMessage(`{}`)}, nil
	}
	client, err := k.connect(ctx, s, u, src.Secret)
	if err != nil {
		return Start{}, err
	}
	defer func() { _ = client.Disconnect(context.Background()) }() // nothing stays open
	var cur mongodbCursor
	if len(streamed) > 0 {
		cur.Streams = map[string]mongodbStream{}
		for _, db := range slices.Sorted(maps.Keys(streamed)) {
			collections := collectionsOf(streamed[db])
			cs, err := client.Database(db).Watch(ctx, mongodbPipeline(collections), options.ChangeStream().SetBatchSize(1))
			if err != nil {
				return Start{}, mongodbFailure(err, "open a change stream on "+db)
			}
			token := cs.ResumeToken()
			_ = cs.Close(ctx) // only its starting token is kept
			if token == nil {
				return Start{}, fmt.Errorf("the change stream of %s returned no resume token", db)
			}
			cur.Streams[db] = mongodbStream{Collections: collections, Token: token}
		}
		cur.CDC = &mongodbCDCStatus{Position: time.Now().UTC().Format(time.RFC3339)}
	}
	if len(fielded) > 0 {
		bound, err := mongodbClock(ctx, client)
		if err != nil {
			return Start{}, err
		}
		if cur.Fields, err = k.fieldBounds(ctx, client, s, fielded, bound, nil); err != nil {
			return Start{}, err
		}
	}
	raw, err := json.Marshal(cur)
	return Start{Cursor: raw}, err
}

// mongodbClock is the server's clock less ChangeOverlap: a date or
// timestamp cursor's next bound, taken before the rows are read.
func mongodbClock(ctx context.Context, client *mongo.Client) (time.Time, error) {
	var hello struct {
		LocalTime time.Time `bson:"localTime"`
	}
	if err := client.Database("admin").RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err != nil {
		return time.Time{}, mongodbFailure(err, "")
	}
	if hello.LocalTime.IsZero() {
		hello.LocalTime = time.Now()
	}
	return hello.LocalTime.Add(-ChangeOverlap).UTC(), nil
}

// fieldBounds are the bounds the next change read starts from: the clock
// for a date or timestamp field, the highest value for an integer one
// (prev's while the collection holds none).
func (k *mongodbKind) fieldBounds(ctx context.Context, client *mongo.Client, s MongoDBSettings, tables []Table, clock time.Time,
	prev map[string]mongodbFieldCursor) (map[string]mongodbFieldCursor, error) {
	out := map[string]mongodbFieldCursor{}
	for _, t := range tables {
		field := s.CursorFields[t.Name]
		if err := checkMongoDBCursorField(t, field); err != nil {
			return nil, err
		}
		typ := cursorColumnType(t, field)
		next := mongodbFieldCursor{Field: field, Type: typ, After: clock.Format(time.RFC3339Nano)}
		if typ == "int" || typ == "long" {
			next.After = prev[t.Name].After
			db, coll, _ := splitMongoDBTable(t.Name)
			var top bson.Raw
			err := k.collection(client, s, db, coll).FindOne(ctx, bson.D{{Key: field, Value: bson.D{{Key: "$type", Value: "number"}}}},
				options.FindOne().SetSort(bson.D{{Key: field, Value: -1}}).SetProjection(bson.D{{Key: field, Value: 1}})).Decode(&top)
			switch {
			case errors.Is(err, mongo.ErrNoDocuments):
			case err != nil:
				return nil, mongodbFailure(err, "read collection "+t.Name)
			default:
				v := top.Lookup(field)
				switch v.Type {
				case bson.TypeInt32:
					next.After = strconv.FormatInt(int64(v.Int32()), 10)
				case bson.TypeInt64:
					next.After = strconv.FormatInt(v.Int64(), 10)
				case bson.TypeDouble:
					next.After = strconv.FormatInt(int64(v.Double()), 10)
				}
			}
		}
		out[t.Name] = next
	}
	return out, nil
}

func (k *mongodbKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	s, u, err := decodeMongoDBSettings(src.Settings)
	if err != nil {
		return nil, err
	}
	var prev mongodbCursor
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("%w: unreadable cursor: %v", ErrCursorExpired, err)
	}
	streamed, fielded := k.split(src, tables)
	for db := range streamed {
		// Streams turned on since the cursor was taken, or a database newly
		// read: the full read's Start opens its stream.
		if prev.Streams[db].Token == nil {
			return nil, ErrCursorExpired
		}
	}
	client, err := k.connect(ctx, s, u, src.Secret)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Disconnect(context.Background()) }() // nothing stays open
	// The clock is read before any document, so a write meanwhile is read
	// again next time rather than missed.
	clock, err := mongodbClock(ctx, client)
	if err != nil {
		return nil, err
	}
	reads, end, err := mongodbReadContext(ctx, client, u)
	if err != nil {
		return nil, err
	}
	defer end()
	next := mongodbCursor{CDC: prev.CDC}
	if len(streamed) > 0 {
		next.Streams = map[string]mongodbStream{}
		for _, db := range slices.Sorted(maps.Keys(streamed)) {
			stream, err := k.readStream(ctx, client, s, db, streamed[db], prev.Streams[db], w)
			if err != nil {
				return nil, err
			}
			next.Streams[db] = stream
		}
		if next.CDC == nil {
			next.CDC = &mongodbCDCStatus{}
		}
		next.CDC.Position = time.Now().UTC().Format(time.RFC3339)
	} else {
		next.CDC = nil
	}
	if len(fielded) > 0 {
		if next.Fields, err = k.fieldBounds(reads, client, s, fielded, clock, prev.Fields); err != nil {
			return nil, err
		}
		for _, t := range fielded {
			old, seen := prev.Fields[t.Name]
			now := next.Fields[t.Name]
			switch {
			case len(t.PrimaryKey) == 0:
				w.Reset(t.Name, "no primary key")
			case !seen || old.Field != now.Field || old.Type != now.Type:
				w.Reset(t.Name, "cursor field changed")
			default:
				if err := k.readPastField(reads, client, s, t, old, w); err != nil {
					return nil, err
				}
			}
		}
	}
	return json.Marshal(next)
}

// readPastField upserts the documents of t whose cursor field reached the
// bound old holds: from a time, inclusive; past an integer.
func (k *mongodbKind) readPastField(ctx context.Context, client *mongo.Client, s MongoDBSettings, t Table, old mongodbFieldCursor, w ChangeWriter) error {
	var filter bson.D
	switch old.Type {
	case "date", "timestamp":
		after, err := time.Parse(time.RFC3339Nano, old.After)
		if err != nil {
			w.Reset(t.Name, "cursor unreadable")
			return nil
		}
		var bound any = after
		if old.Type == "timestamp" {
			bound = bson.Timestamp{T: uint32(after.Unix())}
		}
		filter = bson.D{{Key: old.Field, Value: bson.D{{Key: "$gte", Value: bound}}}}
	default:
		if old.After == "" {
			filter = bson.D{{Key: old.Field, Value: bson.D{{Key: "$type", Value: "number"}}}}
			break
		}
		after, err := strconv.ParseInt(old.After, 10, 64)
		if err != nil {
			w.Reset(t.Name, "cursor unreadable")
			return nil
		}
		filter = bson.D{{Key: old.Field, Value: bson.D{{Key: "$gt", Value: after}}}}
	}
	db, coll, _ := splitMongoDBTable(t.Name)
	cur, err := k.collection(client, s, db, coll).Find(ctx, filter, options.Find().SetBatchSize(mongodbBatch))
	if err != nil {
		return mongodbFailure(err, "read collection "+t.Name)
	}
	defer func() { _ = cur.Close(context.Background()) }() // the read is done
	types := mongodbColumnTypes(t)
	for cur.Next(ctx) {
		row, _, err := mongodbRow(cur.Current, types)
		if err != nil {
			return fmt.Errorf("encode a document of %s: %w", t.Name, err)
		}
		if err := w.UpsertJSON(t.Name, row); err != nil {
			return err
		}
	}
	if err := cur.Err(); err != nil {
		return mongodbFailure(err, "read collection "+t.Name)
	}
	return nil
}

// mongodbEvent is the part of a change event a read uses.
type mongodbEvent struct {
	ID            bson.Raw       `bson:"_id"`
	OperationType string         `bson:"operationType"`
	ClusterTime   bson.Timestamp `bson:"clusterTime"`
	NS            struct {
		Coll string `bson:"coll"`
	} `bson:"ns"`
	To struct {
		Coll string `bson:"coll"`
	} `bson:"to"`
	DocumentKey  bson.Raw `bson:"documentKey"`
	FullDocument bson.Raw `bson:"fullDocument"`
}

// mongodbStreamLimit bounds the events one read takes from one database,
// so a busy deployment's sync ends; the rest are the next read's.
const mongodbStreamLimit = 1_000_000

// readStream reads one database's change stream from where prev left it,
// writes its tables' changes, and returns where the next read resumes. It
// stops once the stream has nothing newer (its post-batch token then covers
// all it saw), at the first event after the read's start, or at
// mongodbStreamLimit events. An insert, update or replace upserts the
// document as it is now (updateLookup): a document deleted since is left to
// its delete, which comes after. A dropped or renamed collection is read in
// full; a dropped database, or a stream MongoDB ends, asks for a full read.
func (k *mongodbKind) readStream(ctx context.Context, client *mongo.Client, s MongoDBSettings, db string, tables []Table,
	prev mongodbStream, w ChangeWriter) (mongodbStream, error) {
	collections := collectionsOf(tables)
	byCollection := map[string]Table{}
	for _, t := range tables {
		_, coll, _ := splitMongoDBTable(t.Name)
		byCollection[coll] = t
	}
	// A collection the stream didn't follow had no events read: the full
	// read in this sync fills it.
	for _, coll := range collections {
		if !slices.Contains(prev.Collections, coll) {
			w.Reset(db+"."+coll, "not followed yet")
		}
	}
	// The newest event the read takes: the cluster's time now.
	var hello struct {
		OperationTime *bson.Timestamp `bson:"operationTime"`
	}
	if err := client.Database("admin").RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err != nil {
		return prev, mongodbFailure(err, "")
	}
	opts := options.ChangeStream().SetResumeAfter(prev.Token).SetFullDocument(options.UpdateLookup).
		SetMaxAwaitTime(time.Second).SetBatchSize(mongodbBatch)
	cs, err := client.Database(db).Watch(ctx, mongodbPipeline(collections), opts)
	if err != nil {
		return prev, mongodbStreamFailure(err, db)
	}
	defer func() { _ = cs.Close(context.Background()) }() // the read is done
	token := prev.Token
	for read := 0; read < mongodbStreamLimit; read++ {
		if !cs.TryNext(ctx) {
			if err := cs.Err(); err != nil {
				return prev, mongodbStreamFailure(err, db)
			}
			// Caught up: the post-batch token is past every event seen.
			if t := cs.ResumeToken(); t != nil {
				token = t
			}
			break
		}
		var e mongodbEvent
		if err := bson.Unmarshal(cs.Current, &e); err != nil {
			return prev, fmt.Errorf("decode a change event of %s: %w", db, err)
		}
		if hello.OperationTime != nil && e.ClusterTime.After(*hello.OperationTime) {
			break
		}
		if err := mongodbApply(e, db, byCollection, w); err != nil {
			return prev, err
		}
		token = slices.Clone(e.ID)
	}
	return mongodbStream{Collections: collections, Token: token}, nil
}

// mongodbApply writes one change event to the table it is about.
func mongodbApply(e mongodbEvent, db string, byCollection map[string]Table, w ChangeWriter) error {
	t, followed := byCollection[e.NS.Coll]
	switch e.OperationType {
	case "insert", "update", "replace":
		if !followed || len(e.FullDocument) == 0 {
			return nil
		}
		row, _, err := mongodbRow(e.FullDocument, mongodbColumnTypes(t))
		if err != nil {
			return fmt.Errorf("encode a document of %s: %w", t.Name, err)
		}
		return w.UpsertJSON(t.Name, row)
	case "delete":
		if !followed {
			return nil
		}
		id, err := e.DocumentKey.LookupErr("_id")
		if err != nil {
			return fmt.Errorf("a delete event of %s has no _id", t.Name)
		}
		key, err := appendMongoDBCell(nil, id, mongodbColumnTypes(t)["_id"])
		if err != nil {
			return err
		}
		return w.Delete(t.Name, map[string]any{"_id": json.RawMessage(key)})
	case "drop":
		if followed {
			w.Reset(t.Name, "collection dropped")
		}
	case "rename":
		if followed {
			w.Reset(t.Name, "collection renamed")
		}
		if to, ok := byCollection[e.To.Coll]; ok {
			w.Reset(to.Name, "collection renamed")
		}
	case "dropDatabase", "invalidate":
		return &PositionLostError{Reason: "database " + db + " was dropped"}
	}
	return nil
}

// mongodbStreamFailure words a failed change stream: a resume point the
// oplog no longer holds, or an event too large to read past, asks for a
// full read, whose new token starts after it; anything else is the
// connection's.
func mongodbStreamFailure(err error, db string) error {
	codes := mongo.ErrorCodes(err)
	if slices.Contains(codes, mongodbObjectTooLarge) {
		return &PositionLostError{Reason: "a change event of " + db + " is over MongoDB's 16 MB limit; a sync read every collection again"}
	}
	if slices.ContainsFunc(codes, func(c int) bool {
		return slices.Contains([]int{mongodbHistoryLost, mongodbChangeStreamFatal, mongodbInvalidResume, mongodbBadResumeToken, mongodbKeyStringError}, c)
	}) {
		return &PositionLostError{Reason: "the oplog no longer holds the change stream's resume point for " + db + "; a sync read every collection again"}
	}
	return mongodbFailure(err, "read the change stream of "+db)
}
