package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// The workspace audit log (foundry_audit_events): one row per change, keyed
// by (workspace_id, id), where id is a ULID whose time is the event's.
//
// Every statement pins one workspace and is single-table, with no CTE or
// UNION, so it runs unchanged on an unsharded Vitess keyspace, and would on
// one sharded by workspace.

// errAuditOutsideTx is a pending event staged outside a transaction: its
// row would commit even if the change it records rolled back.
var errAuditOutsideTx = errors.New("store: an audit event is staged only inside a transaction")

// auditColumns is what a read of the log selects (its workspace is the
// query's), as scanAuditEvent reads it.
const auditColumns = `id, action, actor_kind, actor_id, source, on_behalf_of_user_id, automation_run_id,
  resource_type, resource_id, resource_name, ontology_id, details`

// insertAudit writes ev, clipped (audit.Event.Clip) and valid, once by its
// id. A repeat of the id (a retried transaction staging it again, or the
// call's write after it succeeded, of an event its transaction staged)
// keeps the row's workspace, action and actor, and takes the repeat's
// resource, ontology and details: the same event, finished from the call's
// response (audit.Pending.Update never changes what a stage wrote). Not
// INSERT IGNORE, which would turn a refused CHECK into a warning.
func insertAudit(ctx context.Context, q Executor, ev audit.Event) error {
	ev = ev.Clip()
	if err := ev.Validate(); err != nil {
		return fmt.Errorf("audit event: %w", err)
	}
	ev.ID = ulid.MustParseStrict(ev.ID).String() // ids order by byte: upper case only
	kind, actorID, source, behalf, run := audit.Columns(ev.Actor)
	details, err := ev.Details.Encode()
	if err != nil {
		return fmt.Errorf("audit event %s details: %w", ev.ID, err)
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO foundry_audit_events
  (workspace_id, id, action, area, actor_kind, actor_id, source, on_behalf_of_user_id, automation_run_id,
   resource_type, resource_id, resource_name, ontology_id, details)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE resource_id=VALUES(resource_id), resource_name=VALUES(resource_name),
  ontology_id=VALUES(ontology_id), details=VALUES(details)`,
		ev.WorkspaceID, ev.ID, ev.Action.Key(), ev.Action.Area().Key(), kind.Key(), actorID, source.Key(), behalf, run,
		ev.Resource.Type.Key(), ev.Resource.ID, nullString(ev.Resource.Name), nullString(ev.OntologyID), nullString(string(details))); err != nil {
		return fmt.Errorf("write audit event %s (%s): %w", ev.ID, ev.Action.Key(), err)
	}
	return nil
}

// stageAuditOn writes the call's pending event (audit.PendingFrom) on q, a
// transaction's executor, filling what ref knows; nothing without one.
func stageAuditOn(ctx context.Context, q Executor, ref audit.Ref) error {
	p, ok := audit.PendingFrom(ctx)
	if !ok {
		return nil
	}
	ev, err := p.Stage(ref)
	if err != nil {
		return err
	}
	return insertAudit(ctx, q, ev)
}

// stageAudit writes the call's pending event in s's transaction, filling
// what ref knows of the change, so the row commits or rolls back with it. A
// no-op without one (workers, a host's InTx callers, tests). It refuses a
// store outside a transaction: s.root is nil only on WithTx's and InTx's.
func (s *mysqlDB) stageAudit(ctx context.Context, ref audit.Ref) error {
	if _, ok := audit.PendingFrom(ctx); !ok {
		return nil
	}
	if s.root != nil {
		return errAuditOutsideTx
	}
	return stageAuditOn(ctx, s.db, ref)
}

// StageAudit is stageAudit for a local install's directory, whose changes
// run in transactions of its own: it writes the call's pending event in tx,
// filling what ref knows. A no-op without a pending event; tx must be a
// transaction, never the pool.
func StageAudit(ctx context.Context, tx Executor, ref audit.Ref) error {
	if _, ok := audit.PendingFrom(ctx); !ok {
		return nil
	}
	if _, pool := tx.(*sql.DB); pool {
		return errAuditOutsideTx
	}
	return stageAuditOn(ctx, tx, ref)
}

// AppendSystemAudit is appendSystemAudit for a local install's directory: it
// writes a change the install made on its own (ev, with a System actor and
// no id) on q, the change's transaction, under a new id.
func AppendSystemAudit(ctx context.Context, q Executor, ev audit.Event) error {
	return appendSystemAudit(ctx, q, ev)
}

// appendSystemAudit writes a worker's own change on q, the worker's
// transaction, under a new id: ev has a System actor and no id.
func appendSystemAudit(ctx context.Context, q Executor, ev audit.Event) error {
	if _, ok := ev.Actor.(audit.System); !ok {
		return fmt.Errorf("store: a system audit event's actor is a %T", ev.Actor)
	}
	if ev.ID != "" {
		return fmt.Errorf("store: a system audit event's id is minted when it is written, not %q", ev.ID)
	}
	ev.ID = id.New()
	return insertAudit(ctx, q, ev)
}

// AppendFoundryAuditEvent writes ev once, by its id: the call's event once
// it has succeeded. A repeat of the id finishes the row (see insertAudit).
func (s *mysqlDB) AppendFoundryAuditEvent(ctx context.Context, ev audit.Event) error {
	return insertAudit(ctx, s.db, ev)
}

// auditIndex is an index of foundry_audit_events a read is forced onto.
// Each ends in id, so a read's equalities and its id range are one ordered
// range of it, read newest first without a sort.
type auditIndex string

// The table's indexes.
const (
	auditPrimary  auditIndex = "PRIMARY"
	auditActor    auditIndex = "foundry_audit_events_actor_idx"
	auditResource auditIndex = "foundry_audit_events_resource_idx"
	auditAction   auditIndex = "foundry_audit_events_action_idx"
	auditArea     auditIndex = "foundry_audit_events_area_idx"
)

// auditRead is a query of the log as statements: the index it is forced
// onto, the equalities that index serves, and every other filter
// (residual), which a page checks inside a window of the index.
type auditRead struct {
	index auditIndex
	// eq is workspace_id and the index's other equalities; eqArgs theirs.
	eq     []string
	eqArgs []any
	// upper is the read's exclusive id bound (Before or Ceil, the lower);
	// floor its inclusive one (Floor). "" for none.
	upper, floor string
	// residual is every filter the index doesn't serve, ANDed; "" for
	// none, when a page is the index's next rows.
	residual     string
	residualArgs []any
}

// planAuditRead is q as statements. The first equality q sets, in the order
// resource, actor, action, area, picks the index; FORCE INDEX keeps the
// planner off a plan that sorts. q is valid (audit.Query.Validate).
func planAuditRead(q audit.Query) auditRead {
	r := auditRead{eq: []string{"workspace_id = ?"}, eqArgs: []any{q.WorkspaceID}, floor: canonicalULID(q.Floor)}
	r.upper = canonicalULID(q.Before)
	if c := canonicalULID(q.Ceil); c != "" && (r.upper == "" || c < r.upper) {
		r.upper = c
	}
	var res []string
	var resArgs []any
	add := func(into *[]string, args *[]any, cond string, arg any) {
		*into = append(*into, cond)
		*args = append(*args, arg)
	}
	resource := q.ResourceType != audit.ResourceTypeUnspecified
	actor := q.ActorKind != audit.ActorKindUnspecified
	switch {
	case q.ResourceID != "":
		r.index = auditResource
		add(&r.eq, &r.eqArgs, "resource_type = ?", q.ResourceType.Key())
		add(&r.eq, &r.eqArgs, "resource_id = ?", q.ResourceID)
		resource = false
	case q.ActorID != "":
		r.index = auditActor
		add(&r.eq, &r.eqArgs, "actor_kind = ?", q.ActorKind.Key())
		add(&r.eq, &r.eqArgs, "actor_id = ?", q.ActorID)
		actor = false
	case q.Action != audit.ActionUnspecified:
		r.index = auditAction
	case q.Area != audit.AreaUnspecified:
		r.index = auditArea
	default:
		r.index = auditPrimary
	}
	if resource { // a type alone: a resource id always picks its index
		add(&res, &resArgs, "resource_type = ?", q.ResourceType.Key())
	}
	if actor {
		add(&res, &resArgs, "actor_kind = ?", q.ActorKind.Key())
		if q.ActorID != "" {
			add(&res, &resArgs, "actor_id = ?", q.ActorID)
		}
	}
	if q.Action != audit.ActionUnspecified {
		if r.index == auditAction {
			add(&r.eq, &r.eqArgs, "action = ?", q.Action.Key())
		} else {
			add(&res, &resArgs, "action = ?", q.Action.Key())
		}
	}
	if q.Area != audit.AreaUnspecified {
		if r.index == auditArea {
			add(&r.eq, &r.eqArgs, "area = ?", q.Area.Key())
		} else {
			add(&res, &resArgs, "area = ?", q.Area.Key())
		}
	}
	if q.Source != audit.SourceUnspecified {
		add(&res, &resArgs, "source = ?", q.Source.Key())
	}
	if q.Text != "" {
		text := []string{"resource_name LIKE ? ESCAPE '!'", "resource_id = ?"}
		resArgs = append(resArgs, "%"+likeEscaper.Replace(q.Text)+"%", q.Text)
		if len(q.TextActions) > 0 {
			text = append(text, "action IN ("+idPlaceholders(len(q.TextActions))+")")
			for _, a := range q.TextActions {
				resArgs = append(resArgs, a.Key())
			}
		}
		if len(q.TextActorIDs) > 0 {
			in := idPlaceholders(len(q.TextActorIDs))
			text = append(text, "actor_id IN ("+in+")", "on_behalf_of_user_id IN ("+in+")")
			resArgs = append(append(resArgs, toAnySlice(q.TextActorIDs)...), toAnySlice(q.TextActorIDs)...)
		}
		res = append(res, "("+strings.Join(text, " OR ")+")")
	}
	r.residual, r.residualArgs = strings.Join(res, " AND "), resArgs
	return r
}

// likeEscaper escapes LIKE's wildcards, and its escape '!', in free text.
var likeEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

// canonicalULID is a valid ULID (or "") in upper case, as ids are stored, so
// bounds compare by byte as the column does.
func canonicalULID(s string) string {
	if s == "" {
		return ""
	}
	return ulid.MustParseStrict(s).String()
}

// rangeWhere is the read's equalities and its id range, at or above floor
// ("" for none) and below its upper bound.
func (r auditRead) rangeWhere(floor string) (string, []any) {
	where, args := slices.Clone(r.eq), slices.Clone(r.eqArgs) // never append into the plan's arrays
	if r.upper != "" {
		where, args = append(where, "id < ?"), append(args, r.upper)
	}
	if floor != "" {
		where, args = append(where, "id >= ?"), append(args, floor)
	}
	return strings.Join(where, " AND "), args
}

// windowSQL reads the id window entries into the read's range, from its
// upper bound down, through the index alone: the floor of the window a
// filtered page searches. No row when the range holds fewer.
func (r auditRead) windowSQL(window int) (string, []any) {
	where, args := r.rangeWhere(r.floor)
	return `SELECT id FROM foundry_audit_events FORCE INDEX (` + string(r.index) + `)
WHERE ` + where + `
ORDER BY id DESC LIMIT 1 OFFSET ?`, append(args, window-1)
}

// pageSQL reads up to limit events of the read's range at or above floor,
// newest first, that its residual filters match.
func (r auditRead) pageSQL(floor string, limit int) (string, []any) {
	where, args := r.rangeWhere(floor)
	if r.residual != "" {
		where, args = where+" AND "+r.residual, append(args, r.residualArgs...)
	}
	return `SELECT ` + auditColumns + ` FROM foundry_audit_events FORCE INDEX (` + string(r.index) + `)
WHERE ` + where + `
ORDER BY id DESC LIMIT ?`, append(args, limit)
}

// ListFoundryAuditEvents reads a page of a workspace's log, newest first:
// one ordered range of the index planAuditRead picks. A page without
// residual filters is the range's next Limit rows. A filtered one first
// finds the floor of its window (Window index entries down from its upper
// bound) and reads inside it alone, so its cost never grows with the
// workspace's history: a full page's Next is its last id; a short one,
// after a full window, resumes below the window (Next = ScannedTo); a short
// one in a partial window is the end. A page that fills its limit exactly
// at its window's floor resumes below the window too, without ScannedTo. Paging is keyset on a unique key, so
// no event is skipped or repeated. A row of an action or resource type this
// release doesn't know reads as Unspecified, never hidden.
func (s *mysqlDB) ListFoundryAuditEvents(ctx context.Context, q audit.Query) (audit.Page, error) {
	if err := q.Validate(); err != nil {
		return audit.Page{}, fmt.Errorf("list audit events: %w", err)
	}
	r := planAuditRead(q)
	floor, windowFloor := r.floor, ""
	if r.residual != "" {
		query, args := r.windowSQL(q.Window)
		switch err := s.db.QueryRowContext(ctx, query, args...).Scan(&windowFloor); {
		case errors.Is(err, sql.ErrNoRows): // the range is narrower than a window
		case err != nil:
			return audit.Page{}, fmt.Errorf("audit events window: %w", err)
		case windowFloor > floor:
			floor = windowFloor
		}
	}
	query, args := r.pageSQL(floor, q.Limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return audit.Page{}, fmt.Errorf("list audit events: %w", err)
	}
	events, err := scanAll(rows, func(row rowScanner) (audit.Event, error) { return scanAuditEvent(q.WorkspaceID, row) })
	if err != nil {
		return audit.Page{}, fmt.Errorf("list audit events: %w", err)
	}
	switch {
	case len(events) > q.Limit:
		events = events[:q.Limit]
		return audit.Page{Events: events, Next: events[q.Limit-1].ID}, nil
	case windowFloor == "" || windowFloor == r.floor:
		return audit.Page{Events: events}, nil
	case len(events) == q.Limit:
		return audit.Page{Events: events, Next: windowFloor}, nil
	default:
		return audit.Page{Events: events, Next: windowFloor, ScannedTo: windowFloor}, nil
	}
}

// scanAuditEvent reads a row of auditColumns of workspace ws.
func scanAuditEvent(ws string, row rowScanner) (audit.Event, error) {
	var ev audit.Event
	var action, kind, actorID, source, resourceType string
	var behalf, run, name, ontology sql.NullString
	var details []byte
	if err := row.Scan(&ev.ID, &action, &kind, &actorID, &source, &behalf, &run,
		&resourceType, &ev.Resource.ID, &name, &ontology, &details); err != nil {
		return audit.Event{}, err
	}
	actor, err := audit.ParseActor(kind, actorID, source, behalf.String, run.String)
	if err != nil {
		return audit.Event{}, fmt.Errorf("audit event %s: %w", ev.ID, err)
	}
	if ev.Details, err = audit.ParseDetails(details); err != nil {
		return audit.Event{}, fmt.Errorf("audit event %s: %w", ev.ID, err)
	}
	ev.WorkspaceID, ev.Action, ev.Actor = ws, audit.ParseAction(action), actor
	ev.Resource.Type, ev.Resource.Name, ev.OntologyID = audit.ParseResourceType(resourceType), name.String, ontology.String
	return ev, nil
}

// The sweep's and purge's pace: workspaces found a read, rows deleted a
// statement, and the pause between deletes, so each is a short write on a
// contiguous range of one workspace's primary key.
const (
	auditSweepWorkspaces = 100
	auditSweepBatch      = 500
	auditSweepPause      = 50 * time.Millisecond
)

// SweepFoundryAuditEvents deletes the events older than before (by their
// ids' time), at most perWorkspace of each workspace's a call, oldest first,
// and returns how many it deleted.
func (s *mysqlDB) SweepFoundryAuditEvents(ctx context.Context, before time.Time, perWorkspace int) (int, error) {
	if perWorkspace < 1 {
		return 0, fmt.Errorf("sweep audit events: %d a workspace", perWorkspace)
	}
	below := id.Floor(before)
	return s.eachAuditWorkspace(ctx, func(batch []string) (int, error) {
		swept := 0
		for _, ws := range batch {
			n, err := s.deleteAuditEvents(ctx, ws, below, perWorkspace)
			swept += n
			if err != nil {
				return swept, fmt.Errorf("sweep audit events of %s: %w", ws, err)
			}
		}
		return swept, nil
	})
}

// PurgeDeletedWorkspacesAudit deletes the events of workspaces that are
// deleted, being deleted, or gone from the host's table, at most batch of
// each one's a call, and returns how many it deleted. Live workspaces'
// events stay.
func (s *mysqlDB) PurgeDeletedWorkspacesAudit(ctx context.Context, batch int) (int, error) {
	if batch < 1 {
		return 0, fmt.Errorf("purge audit events: %d a workspace", batch)
	}
	return s.eachAuditWorkspace(ctx, func(workspaces []string) (int, error) {
		rows, err := s.db.QueryContext(ctx, `SELECT w.id FROM `+s.workspaces.Table()+` w
WHERE w.id IN (`+idPlaceholders(len(workspaces))+`) AND w.deleted_at IS NULL AND w.status NOT IN ('deleting', 'deleted')`,
			toAnySlice(workspaces)...)
		if err != nil {
			return 0, fmt.Errorf("read audit workspaces' state: %w", err)
		}
		live, err := scanAll(rows, func(row rowScanner) (string, error) {
			var ws string
			return ws, row.Scan(&ws)
		})
		if err != nil {
			return 0, fmt.Errorf("read audit workspaces' state: %w", err)
		}
		purged := 0
		for _, ws := range workspaces {
			if containsFold(live, ws) {
				continue
			}
			n, err := s.deleteAuditEvents(ctx, ws, "", batch)
			purged += n
			if err != nil {
				return purged, fmt.Errorf("purge audit events of %s: %w", ws, err)
			}
		}
		return purged, nil
	})
}

// containsFold reports whether ids holds ws, as the workspace columns'
// case-insensitive collation compares them.
func containsFold(ids []string, ws string) bool {
	for _, v := range ids {
		if strings.EqualFold(v, ws) {
			return true
		}
	}
	return false
}

// auditNextWorkspaceSQL reads the first workspace with events after an id:
// one dive into the primary key, however many events each holds. (A
// DISTINCT over the key is a loose scan only when the planner's statistics
// say so; otherwise it reads every row of each workspace.)
const auditNextWorkspaceSQL = `SELECT workspace_id FROM foundry_audit_events
WHERE workspace_id > ? ORDER BY workspace_id LIMIT 1`

// eachAuditWorkspace runs fn on every workspace with events, in pages of
// auditSweepWorkspaces by id, and sums what it deleted.
func (s *mysqlDB) eachAuditWorkspace(ctx context.Context, fn func([]string) (int, error)) (int, error) {
	total, after := 0, ""
	for {
		page := make([]string, 0, auditSweepWorkspaces)
		for len(page) < auditSweepWorkspaces {
			var ws string
			err := s.db.QueryRowContext(ctx, auditNextWorkspaceSQL, after).Scan(&ws)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return total, fmt.Errorf("list audit workspaces: %w", err)
			}
			page, after = append(page, ws), ws
		}
		if len(page) == 0 {
			return total, nil
		}
		n, err := fn(page)
		total += n
		if err != nil || len(page) < auditSweepWorkspaces {
			return total, err
		}
	}
}

// deleteAuditEvents deletes up to most of ws's oldest events with ids below
// below ("" for every one), auditSweepBatch a statement with a pause between
// statements, and returns how many it deleted.
func (s *mysqlDB) deleteAuditEvents(ctx context.Context, ws, below string, most int) (int, error) {
	bound, args := "", []any{ws}
	if below != "" {
		bound, args = " AND id < ?", append(args, below)
	}
	deleted := 0
	for first := true; deleted < most; first = false {
		if !first {
			pause := time.NewTimer(auditSweepPause)
			select {
			case <-ctx.Done():
				pause.Stop()
				return deleted, ctx.Err()
			case <-pause.C:
			}
		}
		want := min(auditSweepBatch, most-deleted)
		rows, err := s.db.QueryContext(ctx, `SELECT id FROM foundry_audit_events
WHERE workspace_id = ?`+bound+` ORDER BY id LIMIT ?`, append(slices.Clone(args), want)...)
		if err != nil {
			return deleted, err
		}
		ids, err := scanAll(rows, func(row rowScanner) (string, error) {
			var v string
			return v, row.Scan(&v)
		})
		if err != nil || len(ids) == 0 {
			return deleted, err
		}
		res, err := s.db.ExecContext(ctx, `DELETE FROM foundry_audit_events
WHERE workspace_id = ?`+bound+` AND id IN (`+idPlaceholders(len(ids))+`)`, append(slices.Clone(args), toAnySlice(ids)...)...)
		if err != nil {
			return deleted, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return deleted, err
		}
		deleted += int(n)
		if len(ids) < want {
			return deleted, nil
		}
	}
	return deleted, nil
}
