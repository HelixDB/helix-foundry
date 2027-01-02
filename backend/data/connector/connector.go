package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/filesource"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/jackc/pgx/v5"
	"golang.org/x/time/rate"
)

// Source is one connector's settings and its decrypted credential. Settings
// are the kind's JSON config and never hold the credential.
type Source struct {
	Settings json.RawMessage
	Secret   string
	// WorkspaceID owns the connector. Prepare ignores it; the s3 kind derives
	// the external ID its customer's role must require from it.
	WorkspaceID string
	// ForSync is set by the syncer only: Discover lists what a sync reads and
	// skips the previews a test shows.
	ForSync bool
	// Stored are the tables the connector's syncs hold, set by the syncer
	// only. A database whose catalog hides a table the user may no longer
	// read is asked about each one it doesn't list, so that a lost grant is
	// told from a dropped table, whose rows go.
	Stored []string
	// ConnectorID is the stored connector's id; empty for a test of new settings.
	ConnectorID string
	// Captures are the capture methods the workspace's plan allows. A kind
	// with more than one way to follow a table takes the best one allowed.
	Captures []Capture
	// held is the transaction a PostgreSQL SourceSnapshot holds open: every
	// table read with this source is read on it, at its one snapshot.
	held pgx.Tx
	// SignIn is set when Secret is a token the host's broker vended for a
	// signed-in connector's account, not a key a person entered: Prepare
	// skips the key's format checks (and takes no Secret at all, to check
	// settings alone), and the kind sends it as the OAuth token it is.
	SignIn bool
	// Renew, for a signed-in connector, is its token through the read,
	// starting at Secret, which asks its host's broker for another once a
	// provider rejects it: a token vended for a sync may run out before a
	// long read does (HubSpot's live 30 minutes). Every copy of the Source
	// shares it, so a client made after a renewal reads with the fresh
	// token. Nil for a key a person entered, and wherever nothing vends
	// tokens.
	Renew *Renewal
	// KeepSecret stores the secret in place of the connector's stored one,
	// for a provider that answers a sign-in with the refresh token to use
	// next. Only the syncer sets it, for a key a person entered: a test of
	// settings stores nothing. It never fails a read, as the stored secret
	// still works, and never replaces one a person entered meanwhile.
	KeepSecret func(ctx context.Context, secret string)
	// SlackApp is the workspace's install of Helix's Slack app a Slack
	// connector reads through (SlackCredentialApp), set by the host for its
	// sync and Test; nil for every other source.
	SlackApp *SlackApp
	// Limits are the syncer's for this sync: what it stores of one table and
	// where it writes its files. A kind that holds a read on disk before it
	// writes it (convex) holds no more than them; zero outside a sync.
	Limits Limits
	// BeforeCount marks previously published tables for a fresh check. A
	// counting pass calls it before reading counted rows, only if it can
	// request a count. Nil outside a syncer's counting pass.
	BeforeCount func() error
	// convex is the read a Convex Start made, which the full read after it
	// writes (convexKind.Sync); nil for every other source.
	convex *convexRead
	// github is the repositories a GitHub Start resolved, which every table
	// of the full read after it reads; nil for every other source.
	github []githubRepo
}

// Limits are what a sync stores of one table (MaxRows rows, MaxBytes bytes
// uncompressed: foundry.sync.max_rows_per_table and max_table_bytes) and
// the directory of its temporary files (empty: the system's).
type Limits struct {
	MaxRows, MaxBytes int64
	TempDir           string
}

// SlackApp is a source read through a workspace's install of Helix's Slack
// app: the install, its team, its bot (whose own messages are kept without
// their text) and how its Web API calls reach Slack.
type SlackApp struct {
	InstallID, TeamID string
	// BotUserID, BotID and AppID name Helix's bot in the team: its user,
	// auth.test's bot_id and the app (foundry.slack.app_id). Each is
	// compared only when it isn't empty.
	BotUserID, BotID, AppID string
	// Caller sends the install's calls: hosted, with its bot token;
	// a standalone install, through Helix's relay.
	Caller SlackCaller
}

// SlackCaller sends one GET of a Slack Web API method for an install and
// returns Slack's answer as it came: its status, headers (X-OAuth-Scopes,
// Retry-After) and body. An error is a call that got no answer.
type SlackCaller interface {
	Call(ctx context.Context, method string, query url.Values) (status int, header http.Header, body []byte, err error)
}

// Variant is a kind whose reader depends on a connector's stored settings,
// such as a Slack connector read with a token or through Helix's Slack app.
type Variant interface {
	// For is the kind that reads a connector stored with settings; an error
	// for settings the kind can't read.
	For(settings json.RawMessage) (Kind, error)
}

func (s Source) Allows(c Capture) bool { return slices.Contains(s.Captures, c) }

// Kind is one type of data source.
type Kind interface {
	Name() string
	DisplayName() string
	// Prepare checks the settings and credential without touching the network
	// and returns the settings to store, with defaults applied.
	Prepare(src Source) (json.RawMessage, error)
	// Discover proves the credential works and lists what it can read. It is
	// given prepared settings.
	Discover(ctx context.Context, src Source) (Discovery, error)
	// Hint identifies the credential to a person without revealing it.
	Hint(secret string) string
	// Sync writes every row of table, as Discover returned it, to w. It is
	// given prepared settings. It returns the table as written: a kind that
	// learns a table's columns and key while reading it returns them; the
	// others return the table they were given.
	Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error)
}

// Targeted is a kind whose settings choose the server its credential is sent
// to. An edit keeps the stored credential only while the target is the same,
// so new settings cannot send it to a server it was never entered for.
type Targeted interface {
	// Target names where prepared settings send the credential; two settings
	// with equal targets send it to the same server.
	Target(settings json.RawMessage) (string, error)
}

// SnapshotKind is a kind that can read every table of a full read at one
// snapshot of its source, so the tables agree with each other: a change
// committed while they are read shows in all of them or in none.
type SnapshotKind interface {
	Kind
	// SourceSnapshot holds one snapshot of the source open for the tables
	// read with the returned Source, one at a time, until its Close. It
	// takes no more of the source's connections than reading a table at a
	// time does. A source Start already bound to a snapshot keeps it. An
	// error holds nothing open: each table is then read at a moment of its
	// own, as by any other kind.
	SourceSnapshot(ctx context.Context, src Source) (SourceSnapshot, error)
}

// SourceSnapshot is the one moment of a source a full read's tables are read at.
type SourceSnapshot struct {
	// Source is what every table's Sync reads with, one table at a time.
	Source Source
	// Close releases the snapshot once the tables are read, on every path.
	// Never nil.
	Close func()
}

// Identifier is a kind that says who its credential reads as: for a person
// to recognise the account a signed-in connector reads with, and to tell
// whether signing in again changed it.
type Identifier interface {
	// Identity is the provider's name for the credential's identity, its
	// label (a GitHub login; a Linear user and their workspace), and a
	// stable id that tells one identity from another where labels repeat
	// (a GitHub user's number). An empty id is an identity unknown. Its
	// errors are the kind's, an *AuthError among them.
	Identity(ctx context.Context, src Source) (label, id string, err error)
}

// SecretContext binds a sealed credential to its connector row, so a
// ciphertext copied to another row does not open.
func SecretContext(connectorID string) string { return "connector:" + connectorID }

// RowWriter receives one table's rows.
type RowWriter interface {
	// Write appends a row; its keys become the table's columns.
	Write(row map[string]any) error
	// WriteJSON appends a row the source already encoded as one JSON object.
	WriteJSON(row []byte) error
}

// RowKeeper is the RowWriter of a table read in full, which a kind tells
// that part of its source can't be read this time (a drive an admin
// locked): a row the read leaves out is otherwise a delete, and so is the
// document it carries.
type RowKeeper interface {
	// KeepWhere keeps each row of the table's last snapshot whose column
	// holds value, as stored, and the documents of its streams those rows
	// carry. The read writes none of those rows itself. A table with no
	// snapshot keeps none.
	KeepWhere(column string, value any) error
}

// keepWhere keeps w's stored rows whose column holds value where w can keep
// them (RowKeeper): a writer that discards the table keeps nothing.
func keepWhere(w RowWriter, column string, value any) error {
	if k, ok := w.(RowKeeper); ok {
		return k.KeepWhere(column, value)
	}
	return nil
}

// StoredReader is the RowWriter of a table read in full that can give the
// rows of the table's last snapshot.
type StoredReader interface {
	// EachStored calls fn with each row of the last snapshot, as stored; with
	// none, it calls it never.
	EachStored(fn func(row []byte) error) error
}

// PartKeeper is the RowWriter of a table read in full that lets a retry of
// the same sync go on inside the table. When a read fails, the rows it wrote
// are kept with its last note, and the next attempt's writer gives both. What
// a note says is the kind's own: the rows may go on past it, as those of a
// page after it do, so the kind takes only the ones its note covers.
type PartKeeper interface {
	// Part is the note an earlier attempt left, nil when it left none.
	Part() json.RawMessage
	// EachPartRow calls fn with each row that attempt wrote. An error of
	// reading them (they are deleted after a while) means there is no part.
	EachPartRow(fn func(row []byte) error) error
	// NotePart notes how far the rows written so far go, in place of the last note.
	NotePart(note json.RawMessage)
}

// TableFailer is the RowWriter of a table a PassKind reads beside others,
// which the kind tells that this table alone can't be read this time: the
// rows written are dropped, the table keeps its last snapshot, and the pass
// goes on with the others.
type TableFailer interface {
	// FailTable fails the table with why. It returns the writer's own
	// failure, which is every table's, when that is what stopped the read.
	FailTable(why *TableLimitError) error
}

// Shortfaller is the RowWriter of a table read in full, which a PassKind
// tells that the source counts more than the read gave. The table is
// published all the same, the sync then fails saying why (once, however many
// tables are told the same), and the next one reads the table in full again,
// unless this one already did for that.
type Shortfaller interface {
	// Short says why the read is short, in words for the owner, and which
	// periods the source counts more of.
	Short(why string, missing []model.TableShortfall)
	// Uncounted says the source's count could not be read, so nothing says
	// whether the read is short. It fails a retry, since an earlier attempt
	// may have found the table short and been lost before it said so, but
	// never a sync's first attempt. If the count is unavailable by design
	// (for example, without a scope), only a known shortfall needs it.
	Uncounted(unavailable bool)
}

// Counter is a PassKind that holds tables' rows against its source's count,
// and so may tell their writers Short or Uncounted (Shortfaller).
type Counter interface {
	Counts(table string) bool
}

// UnwrittenKeeper is the RowWriter of a keyed table read in full, which a
// kind tells that the source shows only some of its rows this time while
// the rest still stand (a Shopify app without read_all_orders sees the last
// 60 days of orders): a row the read leaves out is otherwise a delete.
type UnwrittenKeeper interface {
	// KeepUnwritten keeps each row of the table's last snapshot whose key no
	// row of the read holds, as stored, and the documents those rows carry,
	// whatever KeepWhere asked for besides. A row the source deleted stays
	// too, until a read that sees the whole source. A table with no
	// snapshot keeps none.
	KeepUnwritten() error
}

// keepUnwritten keeps w's stored rows the read doesn't write where w can
// keep them (UnwrittenKeeper): a writer that discards the table keeps
// nothing.
func keepUnwritten(w RowWriter) error {
	if k, ok := w.(UnwrittenKeeper); ok {
		return k.KeepUnwritten()
	}
	return nil
}

// ReadGap is a period of a table a read asked its source for and got nothing
// about, neither rows nor that there are none, and why, in words for the
// owner. It runs from Start to before End; both are zero for a table asked for as
// it stands.
type ReadGap struct {
	Reason string    `json:"reason"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
}

// UnreadKeeper is the RowWriter of a keyed table read in full in parts, any
// of which its source may give nothing about: the others are published, and
// the sync says which periods stay unread.
type UnreadKeeper interface {
	// KeepUnread, called before the read writes a row, keeps each row of the
	// table's last snapshot that the read leaves out and unread says may be
	// of such a part, beside those an UnwrittenKeeper keeps. unread is called
	// once the read is over, and only if it told of one.
	KeepUnread(unread func(row map[string]json.RawMessage) bool) error
	// Unread tells of one.
	Unread(gap ReadGap)
}

// WindowKeeper is an UnwrittenKeeper that keeps only the stored rows the
// source no longer shows: those of a window it showed before (a Shopify
// app without read_all_orders sees orders of the last 60 days). A row the
// read leaves out that the source still shows was deleted, and goes.
type WindowKeeper interface {
	UnwrittenKeeper
	// KeepUnwrittenBefore keeps each row of the table's last snapshot whose
	// key no row of the read holds and one of whose columns holds a time
	// before at (RFC 3339, or a date, as its midnight UTC); every other row
	// the read leaves out goes.
	KeepUnwrittenBefore(at time.Time, columns ...string) error
	// KeepUnwrittenOf keeps each row of the table's last snapshot whose key
	// no row of the read holds and whose column holds the key of a row
	// parent keeps (parent is another table's writer of the same read, keyed
	// by one column): an order's lines stay with their order, and those of
	// an order the read showed go unless it wrote them again. A parent that
	// keeps nothing of its own (its table isn't read) keeps every row the
	// read leaves out, as KeepUnwritten does.
	KeepUnwrittenOf(parent RowWriter, column string) error
}

// keepUnwrittenBefore keeps w's stored rows the read doesn't write whose
// columns hold a time before at, where w can tell (WindowKeeper), else
// every one it doesn't write (UnwrittenKeeper).
func keepUnwrittenBefore(w RowWriter, at time.Time, columns ...string) error {
	if k, ok := w.(WindowKeeper); ok {
		return k.KeepUnwrittenBefore(at, columns...)
	}
	return keepUnwritten(w)
}

// keepUnwrittenOf keeps w's stored rows the read doesn't write whose column
// holds the key of a row parent keeps, where w can tell (WindowKeeper),
// else every one it doesn't write (UnwrittenKeeper).
func keepUnwrittenOf(w, parent RowWriter, column string) error {
	if k, ok := w.(WindowKeeper); ok {
		return k.KeepUnwrittenOf(parent, column)
	}
	return keepUnwritten(w)
}

// CoverageWriter is the RowWriter of a table read in full whose rows the
// kind asked its source for by date: a report, or a list with a window.
type CoverageWriter interface {
	// Covers says the read asked for every row dated from from through
	// through, both included, as days of their own locations. through is the
	// end of what the read asked for, whatever the source gave: a kind never
	// works it out from the rows, and says nothing of a table it asked for
	// without a date. kept is the first day before from whose stored rows the
	// read leaves in place (RowKeeper, WindowKeeper): zero for every earlier
	// day, from for none.
	Covers(from, through, kept time.Time)
}

// covers tells w the days its read asked for, and kept no earlier ones,
// where w takes them (CoverageWriter).
func covers(w RowWriter, from, through time.Time) { coversKeeping(w, from, through, from) }

// coversKeeping is covers for a read that left the stored rows of the days
// from kept to before from in place.
func coversKeeping(w RowWriter, from, through, kept time.Time) {
	if c, ok := w.(CoverageWriter); ok {
		c.Covers(from, through, kept)
	}
}

// Discovery is what a source exposes to the credential.
type Discovery struct {
	Tables []Table
	// Unavailable are objects the source has but the connector cannot read.
	Unavailable []Unavailable
	// Passing names the Unavailable tables whose source gave no answer about
	// them this time (oneTables): the next discovery may well list them.
	Passing []string
	// PassingFails has a sync fail a Passing table that never synced too, so
	// a first sync names what it couldn't read. A kind leaves it unset for
	// tables the connection can do without until their source answers.
	PassingFails bool
	// Settings replaces the stored settings when discovery decided a value,
	// such as the PostHog project; nil keeps them.
	Settings json.RawMessage
	// MaxBytes is a file source's limit on the stored bytes of the tables
	// one sync reads; 0 for other sources.
	MaxBytes int64
	// Warnings are settings that work but cost the customer, worded with the
	// fix. Only a test, not a sync, looks for them.
	Warnings []string
}

// Unavailable is an object the connector cannot read, and why when the source
// says; an empty Reason is a credential that may not read it.
type Unavailable struct {
	Name, Reason string
}

type Table struct {
	Name        string
	Columns     []Column
	PrimaryKey  []string
	ForeignKeys []ForeignKey
	// Files are a file source's objects; Sync reads exactly these. Like
	// Preview and Problem, they are never stored.
	Files []Object
	// Preview is up to five sample rows, each one JSON object, for a test.
	Preview []json.RawMessage
	// Problem is why a sample could not be read; the sync fails until it is fixed.
	Problem string
	// EstimatedRows is a database's own estimate of the table's rows, a hint
	// for a test that may be well off; nil when it keeps none. Never stored.
	EstimatedRows *int64
	// Windowed is a table that holds only a recent window of the source's
	// rows: a row leaving the window is not a delete.
	Windowed bool
	// Version names the column whose larger value marks the newer row: a
	// change read never replaces or deletes a stored row with an older one.
	Version string
	// Learned is a table whose columns are known only from the rows read: its
	// kind returns those of the rows it wrote, and the columns of the stored
	// rows the read kept (WindowKeeper) are added to them. A row may leave
	// out a field: the snapshot starts with rows that hold the fields its
	// first ones would leave out, since the ontology engine learns a file's
	// columns from those (engine.CatalogRows).
	Learned bool
	// Dense is a table whose every row carries every column, null when
	// absent: a change read's merge pads the stored rows to the columns the
	// read declares (ColumnWriter), and stores those columns.
	Dense bool
}

// WindowedTable reports whether a kind's table holds only a recent window
// of its source's rows (Table.Windowed): its change batches never delete a
// row that left the window.
func WindowedTable(kind, table string) bool {
	switch kind {
	case "posthog":
		return table == "events" || table == "daily_event_counts"
	case "github":
		return table == "pull_request_reviews"
	case "slack", "microsoft365":
		return table == "messages" || table == "channel_days"
	case "google":
		return table == "calendar_events" || table == "event_attendees"
	case "amazon_seller":
		t, ok := amazonTableOf(table)
		return ok && t.windowed
	case "google_ads":
		t, ok := googleAdsTableOf(table)
		return ok && t.recent
	case "databuddy":
		return table == "daily_metrics" || table == "custom_events_daily" || table == "custom_event_occurrences" || table == "sessions" || table == "profiles"
	}
	return false
}

// Object is one file of a file source's table.
type Object struct {
	Key    string
	Size   int64
	ETag   string
	Format filesource.Format
}

// Column and ForeignKey are also stored as JSON in connector_tables.
type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type,omitempty"`
	Nullable bool   `json:"nullable,omitempty"`
	// Unique places the column in each unique key its database declares
	// (a UNIQUE constraint or a unique index other than the primary key):
	// connector_tables has no column of its own for them, so a table's
	// unique keys are kept on their columns and read back by UniqueKeys.
	Unique []KeyPart `json:"unique,omitempty"`
}

// KeyPart is a column's place in one unique key: the key's name and the
// column's 1-based position in it.
type KeyPart struct {
	Key      string `json:"key"`
	Position int    `json:"position"`
}

// ForeignKey is one column pair of a foreign key. A key over several columns
// is several pairs under one Constraint, in key order.
type ForeignKey struct {
	// Constraint names the key the pair belongs to. A connector's own keys
	// (the SaaS kinds') are mostly one column each and have none, as have
	// database rows stored before discovery named constraints; one over
	// several columns (Google Ads' to ads and keywords) names its table.
	Constraint       string `json:"constraint,omitempty"`
	Column           string `json:"column"`
	ReferencedTable  string `json:"referenced_table"`
	ReferencedColumn string `json:"referenced_column"`
	// ReferencedSchema is the referenced table's schema (MySQL's database)
	// when it is not the connection's own; empty for the connection's own.
	ReferencedSchema string `json:"referenced_schema,omitempty"`
}

// UniqueKeys reads the unique keys columns are placed in (Column.Unique) back
// into each key's column names in key order, ordered by key name. A key
// whose positions are not exactly 1 to its column count is left out, as is
// one over the same columns as a key before it, in any order: it holds the
// same rows unique.
func UniqueKeys(columns []Column) [][]string {
	type part struct {
		position int
		column   string
	}
	byKey := map[string][]part{}
	for _, c := range columns {
		for _, p := range c.Unique {
			byKey[p.Key] = append(byKey[p.Key], part{p.Position, c.Name})
		}
	}
	var out [][]string
	for _, key := range slices.Sorted(maps.Keys(byKey)) {
		parts := byKey[key]
		slices.SortFunc(parts, func(a, b part) int { return a.position - b.position })
		names := make([]string, len(parts))
		for i, p := range parts {
			if p.position != i+1 {
				names = nil
				break
			}
			names[i] = p.column
		}
		if names != nil && !slices.ContainsFunc(out, func(k []string) bool { return SameColumns(k, names) }) {
			out = append(out, names)
		}
	}
	return out
}

// SameColumns reports whether two keys are over the same columns, in any
// order.
func SameColumns(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// InvalidError is a setting the customer must fix; nothing was dialed.
type InvalidError struct{ Message string }

func (e *InvalidError) Error() string { return e.Message }

func invalid(format string, args ...any) error {
	return &InvalidError{Message: fmt.Sprintf(format, args...)}
}

// RefusedError is the source refusing or failing the connection. Message is
// written for the customer and never carries the credential.
type RefusedError struct {
	Message string
	Err     error
}

func (e *RefusedError) Error() string {
	if e.Err == nil {
		return e.Message
	}
	return e.Message + ": " + e.Err.Error()
}

func (e *RefusedError) Unwrap() error { return e.Err }

func refused(err error, format string, args ...any) error {
	return &RefusedError{Message: fmt.Sprintf(format, args...), Err: err}
}

// TableLimitError is one table that a source's own limit keeps from being
// read whole: the source would leave rows out (Meta's catalog products past
// an ad's product_id_limit), or reading it would take more than one sync
// spends on it, so the read can't store the table as complete. A kind also
// words so a table it gives up on by itself (tableAlone, TableFailer).
// The syncer fails that table alone, as it fails one over Foundry's row
// limit: it keeps its snapshot, the other tables go on, and a followed
// table is read in full again no sooner than a reconcile interval. Message
// is written for the customer and names the table.
type TableLimitError struct {
	Message string
	Err     error
	// Passing says the source may well give the table the next time it is
	// asked (an outage, a rate limit, too little time left): what failed is
	// this read, not the table. A limit isn't, and comes back until the
	// source or the connection changes.
	Passing bool
}

func (e *TableLimitError) Error() string {
	if e.Err == nil {
		return e.Message
	}
	return e.Message + ": " + e.Err.Error()
}

func (e *TableLimitError) Unwrap() error { return e.Err }

func tableLimit(err error, format string, args ...any) error {
	return &TableLimitError{Message: fmt.Sprintf(format, args...), Err: err}
}

// tableAlone makes err, which stopped the read of table, that table's
// alone (a TableLimitError): for a table the connection can do without, so
// one the source won't give, or gives too slowly, never stops the others.
// What is every table's (oneTables) comes back as it is.
func tableAlone(ctx context.Context, table string, err error) error {
	var (
		limit      *TableLimitError
		invalidErr *InvalidError
	)
	why, alone := oneTables(ctx, err)
	if !alone || errors.As(err, &limit) {
		return err
	}
	return &TableLimitError{Message: fmt.Sprintf("table %s can't be synced: %s", table, strings.TrimSuffix(why, "; try again")), Err: err,
		Passing: !errors.As(err, &invalidErr)}
}

// oneTables says whether err, met reading or probing one table, is that
// table's and no other's, and why in the customer's words. An attempt that
// ended (ctx), or whose next request would come after its end, and a
// credential the source rejected are every table's.
func oneTables(ctx context.Context, err error) (why string, alone bool) {
	var (
		auth       *AuthError
		refusal    *RefusedError
		invalidErr *InvalidError
	)
	switch {
	case err == nil || ctx.Err() != nil || errors.Is(err, errOutOfTime) || errors.As(err, &auth):
		return "", false
	case errors.As(err, &refusal):
		return refusal.Message, true
	case errors.As(err, &invalidErr):
		return invalidErr.Message, true
	}
	return "its source gave no answer Helix could read; Helix will read it again", true
}

// errOutOfTime is a request whose turn (awaitTurn) comes after the read's
// deadline: the time ran out, whatever the source would have answered.
var errOutOfTime = fmt.Errorf("the next request's turn comes after the read must end: %w", context.DeadlineExceeded)

// awaitTurn waits for one request's turn under pace. A limiter refuses a
// turn past ctx's deadline as soon as it is asked, while ctx still stands
// and in words of its own: that is errOutOfTime here, so no caller takes it
// for the source being out of reach.
func awaitTurn(ctx context.Context, pace *rate.Limiter) error {
	if err := pace.Wait(ctx); err != nil {
		return cmp.Or(ctx.Err(), errOutOfTime)
	}
	return nil
}

// AuthError is the provider rejecting the credential itself, not one
// request: GitHub's HTTP 401, Linear's AUTHENTICATION_ERROR. It rides in the
// RefusedError that words it for a key, so a caller that doesn't look for it
// reads a refusal; one that does (errors.As) asks a signed-in connector's
// broker for a fresh token, or says to sign it in again.
type AuthError struct {
	// Provider is the kind's display name.
	Provider string
}

func (e *AuthError) Error() string { return e.Provider + " rejected the credential" }

// rejectedCredential is the refusal of a credential provider rejected
// outright, worded for a key: an *AuthError, beside cause when the kind
// keeps one, so a signed-in connector's callers ask its broker for a fresh
// token or say to sign it in again.
func rejectedCredential(provider string, cause error, format string, args ...any) error {
	var err error = &AuthError{Provider: provider}
	if cause != nil {
		err = errors.Join(cause, err)
	}
	return refused(err, format, args...)
}

// Endpoints are the SaaS API roots; tests point them at local servers.
type Endpoints struct {
	Stripe string
	Mollie string
	WorkOS string
	// PostHogUS and PostHogEU are the cloud regions; a custom host comes from settings.
	PostHogUS string
	PostHogEU string
	GitHub    string
	Linear    string
	Calcom    string
	Granola   string
	Slack     string
	Notion    string
	// Google serves Drive, Calendar and the Directory; GoogleToken is the
	// OAuth token endpoint a service account's assertion is exchanged at.
	Google      string
	GoogleToken string
	Databuddy   string
	Attio       string
	HubSpot     string
	// S3 and STS replace AWS's own endpoints in tests; empty uses AWS's.
	S3  string
	STS string
	// GitHubAppInstall is where a signed-in GitHub connector's messages send
	// people to install Helix Foundry's GitHub App
	// (foundry.connectors.github_app_install_url); empty names no link.
	GitHubAppInstall string
	// Snowflake replaces an account's own https://<account>.snowflakecomputing.com
	// in tests; empty uses the account's.
	Snowflake string
	// BigQuery is BigQuery's API root (its token endpoint is GoogleToken);
	// tests point it at a fake or the BigQuery emulator.
	BigQuery string
	// Salesforce replaces every Salesforce org's My Domain in tests; empty
	// sends each connector's requests to its own org.
	Salesforce string
	// Atlassian is a Cloud site's root, with "{site}" where the site's name
	// goes; tests give one without it, which every site's requests reach.
	Atlassian string
	// MicrosoftGraph is Microsoft Graph's root with the version read
	// (v1.0); MicrosoftLogin is Entra's, where an app's client secret is
	// exchanged for a token.
	MicrosoftGraph string
	MicrosoftLogin string
	// Redshift and RedshiftServerless replace AWS's Redshift API endpoints
	// in tests; empty uses AWS's.
	Redshift           string
	RedshiftServerless string
	// Databricks replaces a workspace's own https://<host> in tests; empty
	// sends each connector's requests to its workspace.
	Databricks string
	// PowerBI is the Power BI REST API's root for the caller's organization,
	// and Fabric the Fabric REST API's; both sign in at MicrosoftLogin.
	PowerBI string
	Fabric  string
	// Convex replaces every Convex deployment's URL in tests; empty sends
	// each connector's requests to its own deployment.
	Convex string
	// Shopify is a store's root, with "{shop}" where the store's name goes;
	// tests give one without it, which every store's requests reach.
	Shopify string
	Klaviyo string
	// Meta is the Graph API's root, which the Marketing API is part of.
	Meta string
	// GoogleAds is the Google Ads API's root (its token endpoint is GoogleToken).
	GoogleAds string
	// MicrosoftAds is the Reporting API root; delegated tokens use MicrosoftLogin.
	MicrosoftAds string
	// AmazonSeller is the Selling Partner API's root, "{region}" where the
	// region goes (na, eu, fe); tests give one without it, which every
	// region's requests reach. AmazonLWA is Login with Amazon's token
	// endpoint, where a refresh token is exchanged.
	AmazonSeller string
	AmazonLWA    string
	// Sevdesk is sevdesk's API root, for German and Austrian accounts alike.
	Sevdesk string
	// TripleWhale is Triple Whale's API root.
	TripleWhale string
	// PayPal is the merchant reporting and token API root.
	PayPal string
	// Dealhub is a DealHub instance's root, "{host}" where its host goes;
	// tests give one without it, which every host's requests reach.
	Dealhub string
	// Apollo is Apollo.io's API root; the kind adds /api/v1 paths.
	Apollo string
	// Ebay is api.ebay.com's root (Fulfillment, Feedback, OAuth), EbayZ
	// apiz.ebay.com's (Identity, Finances, Fulfillment's payment disputes),
	// and EbayGraphQL eBay's GraphQL endpoint; tests may point all three at
	// one server.
	Ebay        string
	EbayZ       string
	EbayGraphQL string
}

func DefaultEndpoints() Endpoints {
	return Endpoints{
		Stripe:      "https://api.stripe.com",
		Mollie:      "https://api.mollie.com/v2",
		WorkOS:      "https://api.workos.com",
		PostHogUS:   "https://us.posthog.com",
		PostHogEU:   "https://eu.posthog.com",
		GitHub:      "https://api.github.com",
		Linear:      "https://api.linear.app",
		Calcom:      "https://api.cal.com",
		Granola:     "https://public-api.granola.ai",
		Slack:       "https://slack.com/api",
		Notion:      "https://api.notion.com",
		Google:      "https://www.googleapis.com",
		GoogleToken: "https://oauth2.googleapis.com/token",
		Databuddy:   "https://api.databuddy.cc",
		Attio:       "https://api.attio.com",
		HubSpot:     "https://api.hubapi.com",
		Klaviyo:     "https://a.klaviyo.com",
		Atlassian:   "https://{site}.atlassian.net",
		Shopify:     "https://{shop}.myshopify.com",
		BigQuery:    "https://bigquery.googleapis.com",
		GoogleAds:   "https://googleads.googleapis.com",

		MicrosoftAds:   "https://reporting.api.bingads.microsoft.com",
		MicrosoftGraph: "https://graph.microsoft.com/v1.0",
		MicrosoftLogin: "https://login.microsoftonline.com",
		PowerBI:        "https://api.powerbi.com/v1.0/myorg",
		Fabric:         "https://api.fabric.microsoft.com/v1",
		Meta:           "https://graph.facebook.com",
		AmazonSeller:   "https://sellingpartnerapi-{region}.amazon.com",
		AmazonLWA:      "https://api.amazon.com/auth/o2/token",
		TripleWhale:    "https://api.triplewhale.com",
		PayPal:         "https://api-m.paypal.com",
		Sevdesk:        "https://my.sevdesk.de/api/v1",
		Dealhub:        "https://{host}",
		Apollo:         "https://api.apollo.io",
		Ebay:           "https://api.ebay.com",
		EbayZ:          "https://apiz.ebay.com",
		EbayGraphQL:    "https://graphqlapi.ebay.com/graphql",
	}
}

// Catalog holds every kind Foundry can connect, in display order.
type Catalog struct {
	kinds []Kind
	// off are the names of the kinds the deployment doesn't offer.
	off []string
}

// NewCatalog wires the kinds to the network: fixed SaaS hosts through http,
// customer-chosen hosts through guard, and event sources to what Helix holds
// of them through pushed. The events kind comes last, so the display order
// of every other kind stays as it was.
func NewCatalog(endpoints Endpoints, guard Guard, s3 S3Options, pushed EventsOptions) *Catalog {
	saas := &http.Client{Timeout: 30 * time.Second, CheckRedirect: noRedirects}
	// PostHog's export mode reads the customer's bucket the way the s3 kind does.
	files := newS3Kind(endpoints, guard, s3)
	slack := &slackKind{base: endpoints.Slack, http: saas}
	slack.app = &slackAppKind{poll: slack}
	return &Catalog{kinds: []Kind{
		&stripeKind{base: endpoints.Stripe, http: saas},
		&workosKind{base: endpoints.WorkOS, http: saas},
		&posthogKind{us: endpoints.PostHogUS, eu: endpoints.PostHogEU, http: guard.HTTPClient(), files: files},
		&githubKind{base: endpoints.GitHub, http: &http.Client{Timeout: 30 * time.Second, CheckRedirect: withinHost}, install: endpoints.GitHubAppInstall},
		&linearKind{base: endpoints.Linear, http: saas},
		&calcomKind{base: endpoints.Calcom, http: saas},
		&granolaKind{base: endpoints.Granola, http: saas},
		slack,
		&notionKind{base: endpoints.Notion, http: saas},
		&googleKind{base: endpoints.Google, tokenURL: endpoints.GoogleToken, http: saas},
		&databuddyKind{base: endpoints.Databuddy, http: saas},
		&attioKind{base: endpoints.Attio, http: saas},
		&postgresKind{guard: guard},
		&mysqlKind{guard: guard},
		files,
		&sqlserverKind{guard: guard},
		// A statement waits up to 45 seconds for its result before it is polled.
		&snowflakeKind{base: endpoints.Snowflake, http: &http.Client{Transport: guard.Transport(), Timeout: 2 * time.Minute, CheckRedirect: noRedirects}},
		// A query waits up to 20 seconds for its result before it is polled,
		// and a page of its result is at most 10 MB.
		&bigqueryKind{base: endpoints.BigQuery, tokenURL: endpoints.GoogleToken,
			http: &http.Client{Transport: guard.Transport(), Timeout: 2 * time.Minute, CheckRedirect: noRedirects}},
		// A ClickHouse server is the customer's, dialed through guard.
		&clickhouseKind{guard: guard},
		newMongoDBKind(guard),
		&oracleKind{guard: guard},
		// Its role connections take the s3 kind's chain into the customer's role.
		&redshiftKind{guard: guard, files: files, redshift: endpoints.Redshift, serverless: endpoints.RedshiftServerless},
		newDatabricksKind(endpoints.Databricks, guard),
		&sapHanaKind{guard: guard},
		// Salesforce runs a query for up to 120 seconds before it answers.
		&salesforceKind{org: endpoints.Salesforce,
			http: &http.Client{Transport: guard.Transport(), Timeout: salesforceTimeout, CheckRedirect: noRedirects}},
		// A site is the customer's, so its requests go through guard.
		&atlassianKind{sites: endpoints.Atlassian, http: guard.HTTPClient()},
		&m365Kind{graph: endpoints.MicrosoftGraph, login: endpoints.MicrosoftLogin, http: saas, files: m365Files(guard)},
		// A page of a model's rows may take a while to answer.
		&powerbiKind{api: endpoints.PowerBI, fabric: endpoints.Fabric, login: endpoints.MicrosoftLogin,
			http: &http.Client{Transport: guard.Transport(), Timeout: 2 * time.Minute, CheckRedirect: noRedirects}},
		&hubspotKind{base: endpoints.HubSpot, http: saas},
		// A deployment is the customer's; a page of its data sync may hold
		// 64 MiB or more.
		&convexKind{origin: endpoints.Convex,
			http: &http.Client{Transport: guard.Transport(), Timeout: 5 * time.Minute, CheckRedirect: noRedirects}},
		// A store is the customer's, so its requests, and its bulk reads'
		// files, go through guard.
		newShopifyKind(endpoints.Shopify, guard),
		&klaviyoKind{base: endpoints.Klaviyo, http: saas},
		&metaAdsKind{base: endpoints.Meta, http: &http.Client{Timeout: 2 * time.Minute, CheckRedirect: noRedirects}},
		// A search stream of a quarter's search terms may take minutes to send.
		&googleAdsKind{base: endpoints.GoogleAds, tokenURL: endpoints.GoogleToken,
			http: &http.Client{Transport: guard.Transport(), Timeout: 10 * time.Minute, CheckRedirect: noRedirects}},
		&microsoftAdsKind{base: endpoints.MicrosoftAds, login: endpoints.MicrosoftLogin, http: saas, files: guard.HTTPClient(), pollEvery: 10 * time.Second},
		newAmazonSellerKind(endpoints.AmazonSeller, endpoints.AmazonLWA, saas),
		// A month's attribution report may take longer than 30 seconds to send.
		&tripleWhaleKind{base: endpoints.TripleWhale, http: &http.Client{Timeout: 2 * time.Minute, CheckRedirect: noRedirects}},
		&paypalKind{base: endpoints.PayPal, http: saas},
		&mollieKind{base: endpoints.Mollie, http: guard.HTTPClient()},
		&sevdeskKind{base: endpoints.Sevdesk, http: saas},
		// An instance's host is the customer's choice, so its requests go
		// through guard; DealHub may generate a quote's PDF as it is asked.
		&dealhubKind{base: endpoints.Dealhub,
			http: &http.Client{Transport: guard.Transport(), Timeout: 2 * time.Minute, CheckRedirect: noRedirects}},
		&apolloKind{base: endpoints.Apollo, http: saas},
		&restKind{http: (Guard{Resolver: guard.Resolver}).HTTPClient()},
		newEbayKind(endpoints.Ebay, endpoints.EbayZ, endpoints.EbayGraphQL, saas),
		// Clay's rows arrive as an API source's pieces do, under its own name.
		&eventsKind{EventsOptions: pushed, clay: true},
		&eventsKind{EventsOptions: pushed},
		&sharepointServerKind{},
	}}
}

// NewCatalogOf holds exactly kinds, so tests can stand in for one.
func NewCatalogOf(kinds ...Kind) *Catalog { return &Catalog{kinds: kinds} }

func (c *Catalog) Kinds() []Kind { return slices.Clone(c.kinds) }

// Offering is the catalog with only the kinds named offered
// (config.ConnectorsConfig.Kinds). It still holds the rest, so a connector of
// one switched off is described and deleted as any is, but none is made or
// synced (Offers). c is unchanged, and offers every kind it holds until this
// says otherwise.
func (c *Catalog) Offering(names []string) *Catalog {
	out := *c
	out.off = nil
	for _, k := range c.kinds {
		if !slices.Contains(names, k.Name()) {
			out.off = append(out.off, k.Name())
		}
	}
	return &out
}

// Offers reports whether the deployment offers the kind named, on every plan
// alike.
func (c *Catalog) Offers(name string) bool { return !slices.Contains(c.off, name) }

// WithSlackFeed is the catalog with its Slack kind wired to Helix's Slack
// app: the app connectors' feeds and mirror (opts), and Helix's own app,
// whose bot's messages either credential keeps without their text. c is
// unchanged.
func (c *Catalog) WithSlackFeed(opts SlackFeedOptions) *Catalog {
	kinds := slices.Clone(c.kinds)
	for i, k := range kinds {
		if old, ok := k.(*slackKind); ok {
			slack := &slackKind{base: old.base, http: old.http, helixAppID: opts.HelixAppID}
			slack.app = &slackAppKind{poll: slack, SlackFeedOptions: opts}
			kinds[i] = slack
		}
	}
	return &Catalog{kinds: kinds, off: c.off}
}

// WithGatewayPushes is the catalog with its sharepoint_server kind reading
// what connections' Helix Gateways pushed from pushes, Foundry's store, so
// it syncs; c is unchanged.
func (c *Catalog) WithGatewayPushes(pushes GatewayPushes) *Catalog {
	kinds := slices.Clone(c.kinds)
	for i, k := range kinds {
		if _, ok := k.(*sharepointServerKind); ok {
			kinds[i] = &sharepointServerKind{pushes: pushes}
		}
	}
	return &Catalog{kinds: kinds, off: c.off}
}

// ErrUnknownKind is a kind the catalog does not hold.
var ErrUnknownKind = errors.New("connector: unknown kind")

// Kind is the kind named name, as the kind list shows it. A connector is
// read by KindFor its settings.
func (c *Catalog) Kind(name string) (Kind, error) {
	for _, k := range c.kinds {
		if k.Name() == name {
			return k, nil
		}
	}
	return nil, fmt.Errorf("%w %q", ErrUnknownKind, name)
}

// KindFor is the kind that reads a connector of kind name stored with
// settings: a Variant's choice, else the named kind itself. Everything that
// syncs, tests, schedules or describes a stored connector resolves its kind
// here, since a variant may be Pushed where its kind is not.
func (c *Catalog) KindFor(name string, settings json.RawMessage) (Kind, error) {
	k, err := c.Kind(name)
	if err != nil {
		return nil, err
	}
	if v, ok := k.(Variant); ok {
		return v.For(settings)
	}
	return k, nil
}

// saasTable is a fixed API object exposed as a table keyed by key.
type saasTable struct {
	name string
	key  string
}

// saasDiscovery lists the readable objects with their keys and the foreign
// keys whose both ends are readable.
func saasDiscovery(objects []saasTable, readable func(name string) bool, foreignKeys map[string][]ForeignKey) Discovery {
	var d Discovery
	for _, o := range objects {
		if !readable(o.name) {
			d.Unavailable = append(d.Unavailable, Unavailable{Name: o.name})
			continue
		}
		t := Table{Name: o.name, PrimaryKey: []string{o.key}}
		for _, fk := range foreignKeys[o.name] {
			if readable(fk.ReferencedTable) {
				t.ForeignKeys = append(t.ForeignKeys, fk)
			}
		}
		d.Tables = append(d.Tables, t)
	}
	return d
}

// keyHint keeps a key's type prefix and last four characters, e.g. sk_live…4f2a.
func keyHint(key string, prefixParts int) string {
	if len(key) < 12 {
		return "…"
	}
	prefix, rest := "", key
	for i := 0; i < prefixParts; i++ {
		j := strings.IndexByte(rest, '_')
		if j < 0 {
			break
		}
		prefix += rest[:j+1]
		rest = rest[j+1:]
	}
	if len(prefix) > 0 {
		prefix = prefix[:len(prefix)-1]
	}
	return prefix + "…" + key[len(key)-4:]
}

// FormatBytes writes a size for a person: binary units named KB, MB, GB and
// TB as people expect, with at most one decimal.
func FormatBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d bytes", n)
	}
	value, unit := float64(n), ""
	for _, u := range []string{"KB", "MB", "GB", "TB"} {
		if value < 1024 && unit != "" {
			break
		}
		value, unit = value/1024, u
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", value), ".0") + " " + unit
}
