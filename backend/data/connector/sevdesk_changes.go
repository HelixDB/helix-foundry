package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
)

// sevdeskOverlap is how far a cursor reaches back before the read that set
// it: sevdesk's update times are whole seconds of its own clock.
const sevdeskOverlap = 5 * time.Minute

// sevdeskChangedCap bounds the documents a change read takes of one list:
// past it (an import or a bulk edit), the list and its positions are reset
// and read in full in the same sync. sevdeskPositionsCap bounds the
// documents whose positions a change read asks for one by one: past it, one
// full read of the positions asks less.
var (
	sevdeskChangedCap   = 100_000
	sevdeskPositionsCap = 2_000
)

// sevdeskFollow is a list sevdesk can filter by last update, with the table
// of its positions (child), whose rows name it by their ref field (column
// in the table) as its objectName. Contacts have no positions.
type sevdeskFollow struct {
	parent, child, ref, objectName string
}

var sevdeskFollowed = []sevdeskFollow{
	{parent: "contacts"},
	{parent: "invoices", child: "invoice_positions", ref: "invoice", objectName: "Invoice"},
	{parent: "credit_notes", child: "credit_note_positions", ref: "creditNote", objectName: "CreditNote"},
	{parent: "orders", child: "order_positions", ref: "order", objectName: "Order"},
	{parent: "vouchers", child: "voucher_positions", ref: "voucher", objectName: "Voucher"},
}

// sevdeskCursor is where each followed table's next change read begins and
// the sevdesk client (account) it was taken in.
type sevdeskCursor struct {
	Client string               `json:"client"`
	Tables map[string]time.Time `json:"tables"`
}

func sevdeskCursorAt(start time.Time) time.Time {
	return start.Add(-sevdeskOverlap).UTC().Truncate(time.Second)
}

// Capture follows the lists sevdesk filters by last update, and their
// positions through them while their documents' list is chosen too (a
// change read asks it); transactions, every other list sevdesk keeps no
// such filter for, and positions chosen without their documents are read
// in full.
func (k *sevdeskKind) Capture(src Source, table string) Capture {
	settings, _ := sevdeskSettingsOf(src.Settings) // settings it can't read are every table's, as Discover refuses them
	for _, f := range sevdeskFollowed {
		if table == f.parent || table == f.child && f.child != "" && settings.chosen(f.parent) {
			return CaptureCursor
		}
	}
	return CaptureFull
}

// Start takes the cursor before the full read lists anything.
func (k *sevdeskKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	settings, err := sevdeskSettingsOf(src.Settings)
	if err != nil {
		return Start{}, err
	}
	client, err := k.client(src).account(ctx, settings)
	if err != nil {
		return Start{}, err
	}
	raw, err := json.Marshal(sevdeskCursorFor(client, tables, sevdeskCursorAt(time.Now())))
	return Start{Cursor: raw}, err
}

func sevdeskCursorFor(client string, tables []Table, at time.Time) sevdeskCursor {
	c := sevdeskCursor{Client: client, Tables: make(map[string]time.Time, len(tables))}
	for _, t := range tables {
		c.Tables[t.Name] = at
	}
	return c
}

// Changes writes, for each followed list, the documents updated since its
// table's cursor (as the full read windows them, with updateAfter) and,
// for its positions' table, each such document's positions in place of the
// ones it held, which drops a position deleted from it. sevdesk lists no
// deletes: a deleted document, and a position changed without its document's
// update time moving, wait for the next full read (Pro and Max reconcile
// daily). A table the cursor has no time for, or whose list changed past
// sevdeskChangedCap documents, is reset, as is a positions table past
// sevdeskPositionsCap; a cursor of another account, or of an account that
// held no row when it was taken, is expired.
func (k *sevdeskKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	settings, err := sevdeskSettingsOf(src.Settings)
	if err != nil {
		return nil, err
	}
	next := sevdeskCursorAt(time.Now())
	c := k.client(src)
	client, err := c.account(ctx, settings)
	if err != nil {
		return nil, err
	}
	var prev sevdeskCursor
	if err := json.Unmarshal(cursor, &prev); err != nil || prev.Client == "" || prev.Client != client {
		return nil, fmt.Errorf("sevdesk change cursor of another account or unreadable: %w", ErrCursorExpired)
	}
	wanted := map[string]bool{}
	for _, t := range tables {
		wanted[t.Name] = true
	}
	for _, f := range sevdeskFollowed {
		var (
			follow []string
			since  time.Time
		)
		for _, name := range []string{f.parent, f.child} {
			at, ok := prev.Tables[name]
			switch {
			case name == "" || !wanted[name]:
			case !ok:
				w.Reset(name, "the table has no change cursor yet")
			default:
				follow = append(follow, name)
				if since.IsZero() || at.Before(since) {
					since = at
				}
			}
		}
		if len(follow) == 0 {
			continue
		}
		var files *sevdeskFiles
		if settings.Files {
			files = sevdeskFilesOf(f.parent)
		}
		if err := k.follow(ctx, c, f, follow, since, w, files); err != nil {
			return nil, err
		}
	}
	return json.Marshal(sevdeskCursorFor(client, tables, next))
}

// follow writes f's changes since to the tables of follow, which holds
// f's parent, its child or both.
func (k *sevdeskKind) follow(ctx context.Context, c *sevdeskClient, f sevdeskFollow, follow []string, since time.Time, w ChangeWriter, files *sevdeskFiles) error {
	parent, _ := sevdeskTableNamed(f.parent)
	query := maps.Clone(parent.query)
	if query == nil {
		query = url.Values{}
	}
	query.Set("updateAfter", strconv.FormatInt(since.Unix(), 10))
	n, err := c.count(ctx, parent, query)
	if err != nil {
		return err
	}
	if n > sevdeskChangedCap {
		for _, name := range follow {
			w.Reset(name, "too many documents changed since the last sync")
		}
		return nil
	}
	writeParent, writeChild := slices.Contains(follow, f.parent), f.child != "" && slices.Contains(follow, f.child)
	if writeChild && n > sevdeskPositionsCap {
		w.Reset(f.child, "too many documents changed since the last sync")
		writeChild = false
	}
	if !writeParent && !writeChild {
		return nil
	}
	var changed []string
	r := c.reader(parent, func(row map[string]any) error {
		if writeChild {
			changed = append(changed, fmt.Sprint(row["id"]))
		}
		if writeParent {
			if files != nil {
				files.add(row)
			}
			return w.Upsert(f.parent, row)
		}
		return nil
	})
	if err := r.windowed(ctx, query); err != nil {
		return err
	}
	if files != nil {
		downloads := 0
		for _, file := range files.files {
			if file.path != "" {
				downloads++
			}
		}
		if downloads > config.MaxDocumentsPerStream {
			w.Reset(f.parent, "too many files changed since the last sync")
		} else if err := c.offer(ctx, files, w); err != nil {
			return err
		}
	}
	child, _ := sevdeskTableNamed(f.child)
	column := snakeCase(f.ref) + "_id"
	for _, id := range changed {
		// A position the document no longer holds is gone.
		if err := w.DeleteWhere(f.child, column, id); err != nil {
			return err
		}
		positions := c.reader(child, func(row map[string]any) error { return w.Upsert(f.child, row) })
		filter := url.Values{f.ref + "[id]": {id}, f.ref + "[objectName]": {f.objectName}}
		if err := positions.paged(ctx, filter, positions.seen); err != nil {
			return err
		}
	}
	return nil
}
