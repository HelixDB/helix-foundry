package store_test

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/migrations"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// auditID is the ULID of at's millisecond with n as its entropy, so tests
// choose both an event's time and its order within the millisecond.
func auditID(at time.Time, n uint64) string {
	var u ulid.ULID
	if err := u.SetTime(ulid.Timestamp(at)); err != nil {
		panic(err)
	}
	var entropy [10]byte
	binary.BigEndian.PutUint64(entropy[2:], n)
	if err := u.SetEntropy(entropy[:]); err != nil {
		panic(err)
	}
	return u.String()
}

// auditEvent is a person's connector_created event in ws at at.
func auditEvent(ws string, at time.Time, n uint64) audit.Event {
	return audit.Event{
		WorkspaceID: ws, ID: auditID(at, n), Action: audit.ActionConnectorCreated,
		Actor:    audit.User{ID: "user-ada", Source: audit.UserApp},
		Resource: audit.Resource{Type: audit.ResourceTypeConnector, ID: fmt.Sprintf("conn-%d", n), Name: "Shop"},
	}
}

// listAll pages q to its end, checking each page's contract, and returns
// every event's id in order.
func listAll(t *testing.T, ctx context.Context, st store.ReadStore, q audit.Query) []string {
	t.Helper()
	var ids []string
	for range 100_000 {
		page, err := st.ListFoundryAuditEvents(ctx, q)
		require.NoError(t, err)
		require.LessOrEqual(t, len(page.Events), q.Limit, "a page holds at most its limit")
		for _, ev := range page.Events {
			require.Equal(t, q.WorkspaceID, ev.WorkspaceID)
			ids = append(ids, ev.ID)
		}
		if page.ScannedTo != "" {
			require.Equal(t, page.ScannedTo, page.Next, "a short page resumes below its window")
			require.Less(t, len(page.Events), q.Limit, "only a short page stops at its window")
		}
		if page.Next == "" {
			return ids
		}
		if len(page.Events) > 0 {
			require.Less(t, page.Next, page.Events[len(page.Events)-1].ID+"\x00", "the next page starts below this one")
		}
		q.Before = page.Next
	}
	t.Fatal("pages never ended")
	return nil
}

// The call's event is written once by its id: a repeat finishes the row
// with its resource, ontology and details, never its workspace, action or
// actor; a long name is clipped; an id in lower case is stored in upper
// case, so ids order by byte; an event the table wouldn't take (here a
// person "via the API") is refused before it reaches the CHECK, which
// refuses it too.
func TestAppendFoundryAuditEvent(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	ws := id26("WSAPPEND")
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	first := auditEvent(ws, at, 1)
	first.Resource.Name = ""
	require.NoError(t, st.AppendFoundryAuditEvent(ctx, first))
	finished := first
	finished.Resource.Name = "Shop " + strings.Repeat("é", 300)
	finished.OntologyID = id26("ONT")
	finished.Details = audit.Details{Fields: map[string]string{"kind": "postgres"}, Changed: []string{"name"}, Count: 2, IDs: []string{"a", "b"}}
	require.NoError(t, st.AppendFoundryAuditEvent(ctx, finished))
	other := finished
	other.Action, other.Actor = audit.ActionConnectorDeleted, audit.AgentKey{ID: "key-1", Source: audit.KeyAPI}
	require.NoError(t, st.AppendFoundryAuditEvent(ctx, other), "a repeat")

	lower := auditEvent(ws, at.Add(time.Second), 2)
	lower.ID = strings.ToLower(lower.ID)
	require.NoError(t, st.AppendFoundryAuditEvent(ctx, lower))

	page, err := st.ListFoundryAuditEvents(ctx, audit.Query{WorkspaceID: ws, Limit: 10, Window: audit.DefaultWindow})
	require.NoError(t, err)
	require.Len(t, page.Events, 2)
	assert.Equal(t, strings.ToUpper(lower.ID), page.Events[0].ID, "stored in upper case")
	got := page.Events[1]
	assert.Equal(t, first.ID, got.ID)
	assert.Equal(t, audit.ActionConnectorCreated, got.Action, "the first write's action")
	assert.Equal(t, first.Actor, got.Actor, "the first write's actor")
	assert.Equal(t, 255, len([]rune(got.Resource.Name)), "clipped")
	assert.Equal(t, finished.OntologyID, got.OntologyID)
	assert.Equal(t, finished.Details, got.Details)
	assert.Empty(t, page.Next)

	bad := auditEvent(ws, at, 3)
	bad.Actor = audit.User{ID: "user-ada", Source: audit.UserSource(audit.SourceAPI)}
	require.Error(t, st.AppendFoundryAuditEvent(ctx, bad), "a person's source is never the API")
	noID := auditEvent(ws, at, 4)
	noID.ID = ""
	require.Error(t, st.AppendFoundryAuditEvent(ctx, noID))

	_, err = testDB.Exec(`INSERT INTO foundry_audit_events
  (workspace_id, id, action, area, actor_kind, actor_id, source, resource_type, resource_id)
VALUES (?, ?, 'connector_created', 'connectors', 'user', 'user-ada', 'api', 'connector', 'c')`, ws, auditID(at, 5))
	var me *gomysql.MySQLError
	require.ErrorAs(t, err, &me)
	assert.EqualValues(t, 3819, me.Number, "the CHECK refuses it: %v", err)
}

// A store stages the call's pending event inside the change's transaction:
// nothing without one; refused outside a transaction; committed and rolled
// back with the change; a retried transaction, and the call's write after
// it succeeded, keep one row under the id its first stage minted; a host's
// transaction (InTx) stages it too. StageAudit is the same for a
// directory's transaction, and refuses the pool.
func TestStageAudit(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	ws := id26("WSSTAGE")
	pending := func() (*audit.Pending, context.Context) {
		p := audit.NewPending(audit.Event{
			WorkspaceID: ws, Action: audit.ActionTeamCreated,
			Actor: audit.User{ID: "user-ada", Source: audit.UserApp}, Resource: audit.Resource{Type: audit.ResourceTypeTeam},
		}, audit.FillID|audit.FillName)
		return p, audit.WithPending(ctx, p)
	}
	count := func() int {
		var n int
		require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_audit_events WHERE workspace_id=?`, ws).Scan(&n))
		return n
	}
	ref := audit.Ref{ID: "team-1", Name: "Sales"}

	require.NoError(t, store.StageAuditIn(ctx, st, ref), "no pending event: nothing to stage")
	require.NoError(t, st.WithTx(ctx, func(tx store.Store) error { return store.StageAuditIn(ctx, tx, ref) }))
	assert.Zero(t, count())

	_, pctx := pending()
	require.ErrorIs(t, store.StageAuditIn(pctx, st, ref), store.ErrAuditOutsideTx)

	p, pctx := pending()
	errChange := errors.New("the change failed")
	require.ErrorIs(t, st.WithTx(pctx, func(tx store.Store) error {
		require.NoError(t, store.StageAuditIn(pctx, tx, ref))
		return errChange
	}), errChange)
	assert.Zero(t, count(), "rolled back with the change")
	require.True(t, p.Staged())
	require.NoError(t, st.WithTx(pctx, func(tx store.Store) error { return store.StageAuditIn(pctx, tx, ref) }), "the retry")
	require.NoError(t, st.WithTx(pctx, func(tx store.Store) error { return store.StageAuditIn(pctx, tx, audit.Ref{}) }),
		"a second method of the same call")
	require.NoError(t, st.AppendFoundryAuditEvent(ctx, p.Event()), "the call's write after it succeeded")
	assert.Equal(t, 1, count())
	page, err := st.ListFoundryAuditEvents(ctx, audit.Query{WorkspaceID: ws, Limit: 5, Window: 5})
	require.NoError(t, err)
	require.Len(t, page.Events, 1)
	assert.Equal(t, p.Event().ID, page.Events[0].ID)
	assert.Equal(t, audit.Resource{Type: audit.ResourceTypeTeam, ID: "team-1", Name: "Sales"}, page.Events[0].Resource)

	// A stage that rolled back while the call succeeded is repaired by the
	// write after.
	p, pctx = pending()
	_ = st.WithTx(pctx, func(tx store.Store) error {
		require.NoError(t, store.StageAuditIn(pctx, tx, audit.Ref{ID: "team-2", Name: "Ops"}))
		return errChange
	})
	require.NoError(t, st.AppendFoundryAuditEvent(ctx, p.Event()))
	assert.Equal(t, 2, count())

	// A stage missing what the store must fill fails the change.
	_, pctx = pending()
	require.Error(t, st.WithTx(pctx, func(tx store.Store) error { return store.StageAuditIn(pctx, tx, audit.Ref{Name: "No id"}) }))
	assert.Equal(t, 2, count())

	// A host's transaction.
	_, pctx = pending()
	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, store.StageAuditIn(pctx, store.InTx(tx, hostWorkspaces{}), audit.Ref{ID: "team-3", Name: "Host"}))
	require.NoError(t, tx.Rollback())
	assert.Equal(t, 2, count(), "rolled back with the host's")
	tx, err = testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, store.StageAuditIn(ctx, store.InTx(tx, hostWorkspaces{}), ref), "a host's call without one")
	require.NoError(t, store.StageAuditIn(pctx, store.InTx(tx, hostWorkspaces{}), audit.Ref{ID: "team-3", Name: "Host"}))
	require.NoError(t, tx.Commit())
	assert.Equal(t, 3, count())

	// A directory's transaction.
	_, pctx = pending()
	require.NoError(t, store.StageAudit(ctx, testDB, ref), "no pending event")
	require.ErrorIs(t, store.StageAudit(pctx, testDB, ref), store.ErrAuditOutsideTx)
	tx, err = testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, store.StageAudit(pctx, tx, audit.Ref{ID: "team-4", Name: "Directory"}))
	require.NoError(t, tx.Commit())
	assert.Equal(t, 4, count())
}

// A worker's own change is written under a new id in its transaction, with
// a System actor only.
func TestAppendSystemAudit(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	ws := id26("WSSYSTEM")
	ev := audit.Event{
		WorkspaceID: ws, Action: audit.ActionConnectorSyncsScheduled,
		Actor:    audit.System{Worker: audit.WorkerScheduler},
		Resource: audit.Resource{Type: audit.ResourceTypeWorkspace, ID: ws},
		Details:  audit.Details{Count: 2, IDs: []string{"conn-1", "conn-2"}},
	}
	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, store.AppendSystemAudit(ctx, tx, ev))
	require.NoError(t, store.AppendSystemAudit(ctx, tx, ev), "each its own id")
	require.NoError(t, tx.Commit())

	user := ev
	user.Action, user.Actor = audit.ActionConnectorCreated, audit.User{ID: "user-ada", Source: audit.UserApp}
	require.Error(t, store.AppendSystemAudit(ctx, testDB, user))
	withID := ev
	withID.ID = id.New()
	require.Error(t, store.AppendSystemAudit(ctx, testDB, withID))

	page, err := st.ListFoundryAuditEvents(ctx, audit.Query{WorkspaceID: ws, Limit: 10, Window: 10})
	require.NoError(t, err)
	require.Len(t, page.Events, 2)
	assert.NotEqual(t, page.Events[0].ID, page.Events[1].ID)
	for _, got := range page.Events {
		assert.Equal(t, ev.Actor, got.Actor)
		assert.Equal(t, ev.Details, got.Details)
		assert.WithinDuration(t, time.Now(), audit.Time(got.ID), time.Minute)
	}
}

// auditFixture is a workspace's log of every actor kind, source and filter
// the reads tell apart, and a second workspace's that no read of the first
// returns.
type auditFixture struct {
	ws     string
	events []audit.Event // oldest first
}

func newAuditFixture(t *testing.T, st store.Store) auditFixture {
	t.Helper()
	ctx := context.Background()
	ws, other := id26("WSFILTER"), id26("WSOTHER")
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	run := auditID(at, 999)
	type row struct {
		action   audit.Action
		actor    audit.Actor
		resource audit.Resource
	}
	rows := []row{
		{audit.ActionConnectorCreated, audit.User{ID: "user-ada", Source: audit.UserApp}, audit.Resource{Type: audit.ResourceTypeConnector, ID: "conn-1", Name: "Shop database"}},
		{audit.ActionConnectorUpdated, audit.User{ID: "user-ada", Source: audit.UserMCP}, audit.Resource{Type: audit.ResourceTypeConnector, ID: "conn-1", Name: "Shop DB"}},
		{audit.ActionConnectorDeleted, audit.AgentKey{ID: "key-1", Source: audit.KeyAPI}, audit.Resource{Type: audit.ResourceTypeConnector, ID: "conn-2", Name: "100% orders"}},
		{audit.ActionDocumentUploaded, audit.User{ID: "user-alan", Source: audit.UserFounder}, audit.Resource{Type: audit.ResourceTypeDocument, ID: "doc-1", Name: "a_b.md"}},
		{audit.ActionDocumentSetCreated, audit.Automation{ID: "auto-1", RunID: run, OwnerUserID: "user-ada"}, audit.Resource{Type: audit.ResourceTypeDocumentSet, ID: "set-1", Name: "axb"}},
		{audit.ActionTeamCreated, audit.User{ID: "user-alan", Source: audit.UserSlack}, audit.Resource{Type: audit.ResourceTypeTeam, ID: "team-1", Name: "x!y"}},
		{audit.ActionConnectorSyncsScheduled, audit.System{Worker: audit.WorkerScheduler}, audit.Resource{Type: audit.ResourceTypeWorkspace, ID: ws}},
		{audit.ActionLoadEnded, audit.System{Worker: audit.WorkerGraph, OnBehalfOf: "user-alan"}, audit.Resource{Type: audit.ResourceTypeLoad, ID: "load-1"}},
		{audit.ActionDocumentDeleted, audit.AgentKey{ID: "key-1", Source: audit.KeyFounder}, audit.Resource{Type: audit.ResourceTypeDocument, ID: "doc-1", Name: "a_b.md"}},
		{audit.ActionDashboardPublished, audit.User{ID: "user-ada", Source: audit.UserApp}, audit.Resource{Type: audit.ResourceTypeDashboard, ID: "dash-1", Name: "Ünïcode Revenue"}},
	}
	f := auditFixture{ws: ws}
	for i, r := range rows {
		ev := audit.Event{WorkspaceID: ws, ID: auditID(at.Add(time.Duration(i)*24*time.Hour), uint64(i)), Action: r.action, Actor: r.actor, Resource: r.resource}
		if r.resource.Type == audit.ResourceTypeWorkspace {
			ev.Details = audit.Details{Count: 1, IDs: []string{"conn-1"}}
		}
		require.NoError(t, st.AppendFoundryAuditEvent(ctx, ev))
		f.events = append(f.events, ev)
		mirror := ev
		mirror.WorkspaceID, mirror.ID = other, auditID(at.Add(time.Duration(i)*24*time.Hour), uint64(100+i))
		if mirror.Resource.Type == audit.ResourceTypeWorkspace {
			mirror.Resource.ID = other
		}
		require.NoError(t, st.AppendFoundryAuditEvent(ctx, mirror))
	}
	return f
}

// ids is the fixture's events at positions, newest first.
func (f auditFixture) ids(at ...int) []string {
	out := make([]string, 0, len(at))
	for _, i := range slices.Backward(slices.Sorted(slices.Values(at))) {
		out = append(out, f.events[i].ID)
	}
	return out
}

// Each filter alone and with others, free text (a name, an id, actions, and
// actors or the person they acted for), and date bounds: each read returns
// what it names of one workspace's log, newest first, as one page or many.
func TestListFoundryAuditEventsFilters(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	f := newAuditFixture(t, st)
	day := func(i int) string { return id.Floor(audit.Time(f.events[i].ID)) }
	for name, c := range map[string]struct {
		q    audit.Query
		want []int
	}{
		"everything":                  {audit.Query{}, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}},
		"an actor kind":               {audit.Query{ActorKind: audit.ActorKindAgentKey}, []int{2, 8}},
		"an actor":                    {audit.Query{ActorKind: audit.ActorKindUser, ActorID: "user-alan"}, []int{3, 5}},
		"a system worker":             {audit.Query{ActorKind: audit.ActorKindSystem, ActorID: "graph"}, []int{7}},
		"a source":                    {audit.Query{Source: audit.SourceApp}, []int{0, 9}},
		"an automation":               {audit.Query{Source: audit.SourceAutomation}, []int{4}},
		"an area":                     {audit.Query{Area: audit.AreaDocuments}, []int{3, 4, 8}},
		"an action":                   {audit.Query{Action: audit.ActionConnectorUpdated}, []int{1}},
		"a resource type":             {audit.Query{ResourceType: audit.ResourceTypeConnector}, []int{0, 1, 2}},
		"a resource":                  {audit.Query{ResourceType: audit.ResourceTypeDocument, ResourceID: "doc-1"}, []int{3, 8}},
		"a resource and an actor":     {audit.Query{ResourceType: audit.ResourceTypeConnector, ResourceID: "conn-1", ActorKind: audit.ActorKindUser, ActorID: "user-ada"}, []int{0, 1}},
		"a resource and a source":     {audit.Query{ResourceType: audit.ResourceTypeConnector, ResourceID: "conn-1", Source: audit.SourceMCP}, []int{1}},
		"an actor and an area":        {audit.Query{ActorKind: audit.ActorKindAgentKey, ActorID: "key-1", Area: audit.AreaDocuments}, []int{8}},
		"an action and an area":       {audit.Query{Action: audit.ActionTeamCreated, Area: audit.AreaAccess}, []int{5}},
		"an action of another area":   {audit.Query{Action: audit.ActionTeamCreated, Area: audit.AreaDocuments}, nil},
		"an area and an actor kind":   {audit.Query{Area: audit.AreaConnectors, ActorKind: audit.ActorKindUser}, []int{0, 1}},
		"a name":                      {audit.Query{Text: "shop"}, []int{0, 1}},
		"a name, ignoring accents":    {audit.Query{Text: "unicode"}, []int{9}},
		"a resource id":               {audit.Query{Text: "DASH-1"}, []int{9}},
		"actions":                     {audit.Query{Text: "zz", TextActions: []audit.Action{audit.ActionLoadEnded, audit.ActionTeamCreated}}, []int{5, 7}},
		"an actor named":              {audit.Query{Text: "zz", TextActorIDs: []string{"key-1"}}, []int{2, 8}},
		"a person acted for":          {audit.Query{Text: "zz", TextActorIDs: []string{"user-alan"}}, []int{3, 5, 7}},
		"an automation's owner":       {audit.Query{Text: "zz", TextActorIDs: []string{"user-ada"}, Area: audit.AreaDocuments}, []int{4}},
		"text and a filter":           {audit.Query{Text: "shop", Source: audit.SourceMCP}, []int{1}},
		"from a day":                  {audit.Query{Floor: day(7)}, []int{7, 8, 9}},
		"before a day":                {audit.Query{Ceil: day(2)}, []int{0, 1}},
		"between days":                {audit.Query{Floor: day(2), Ceil: day(5)}, []int{2, 3, 4}},
		"between days, filtered":      {audit.Query{Floor: day(2), Ceil: day(9), ActorKind: audit.ActorKindAgentKey}, []int{2, 8}},
		"below a page token and ceil": {audit.Query{Before: f.events[4].ID, Ceil: f.events[6].ID}, []int{0, 1, 2, 3}},
		"below a ceil and page token": {audit.Query{Before: f.events[6].ID, Ceil: f.events[4].ID}, []int{0, 1, 2, 3}},
		"nothing":                     {audit.Query{ActorKind: audit.ActorKindAutomation, Source: audit.SourceApp}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			q := c.q
			q.WorkspaceID = f.ws
			for _, limit := range []int{1, 3, 100} {
				for _, window := range []int{1, 2, audit.DefaultWindow} {
					q.Limit, q.Window = limit, window
					assert.Equal(t, f.ids(c.want...), nilIfEmpty(listAll(t, ctx, st, q)), "limit %d, window %d", limit, window)
				}
			}
		})
	}

	_, err := st.ListFoundryAuditEvents(ctx, audit.Query{WorkspaceID: f.ws, ActorID: "user-ada", Limit: 5, Window: 5})
	require.Error(t, err, "an actor id needs its kind")
}

func nilIfEmpty(ids []string) []string {
	if len(ids) == 0 {
		return []string{}
	}
	return ids
}

// Free text is a substring of the name: LIKE's wildcards and its escape are
// text like any other.
func TestListFoundryAuditEventsLikeEscaping(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	f := newAuditFixture(t, st)
	for text, want := range map[string][]int{
		"%":    {2},
		"0%":   {2},
		"_":    {3, 8},
		"a_b":  {3, 8},
		"!":    {5},
		"x!y":  {5},
		"!y":   {5},
		"100%": {2},
	} {
		got := listAll(t, ctx, st, audit.Query{WorkspaceID: f.ws, Text: text, Limit: 50, Window: 50})
		assert.Equal(t, f.ids(want...), nilIfEmpty(got), "%q", text)
	}
}

// A row a newer release wrote, of an action or resource type this one
// doesn't know, reads as Unspecified and is never hidden; a filter by its
// area still finds it.
func TestListFoundryAuditEventsUnknownKeys(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	ws := id26("WSFUTURE")
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	future := auditID(at, 1)
	_, err := testDB.Exec(`INSERT INTO foundry_audit_events
  (workspace_id, id, action, area, actor_kind, actor_id, source, resource_type, resource_id, resource_name)
VALUES (?, ?, 'connector_teleported', 'connectors', 'user', 'user-ada', 'app', 'hologram', 'h-1', 'Beam')`, ws, future)
	require.NoError(t, err)
	require.NoError(t, st.AppendFoundryAuditEvent(ctx, auditEvent(ws, at, 0)))

	for _, q := range []audit.Query{{}, {Area: audit.AreaConnectors}, {Text: "beam"}} {
		q.WorkspaceID, q.Limit, q.Window = ws, 10, 10
		page, err := st.ListFoundryAuditEvents(ctx, q)
		require.NoError(t, err)
		require.NotEmpty(t, page.Events)
		got := page.Events[0]
		assert.Equal(t, future, got.ID)
		assert.Equal(t, audit.ActionUnspecified, got.Action)
		assert.Equal(t, audit.Resource{Type: audit.ResourceTypeUnspecified, ID: "h-1", Name: "Beam"}, got.Resource)
		assert.Equal(t, audit.User{ID: "user-ada", Source: audit.UserApp}, got.Actor)
	}
}

// Paging is exact: over 2,000 events, 500 of them in one millisecond, and
// another workspace's, every read (random filters, text, bounds, limits,
// and a window of 50 index entries) pages to exactly what a filter of every
// event in id order returns, with no gap or repeat, across full pages and
// windows alike.
func TestListFoundryAuditEventsPagingProperty(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	events, ws := seedAuditEvents(t, ctx, st, seed, 2000, 500)
	rng := rand.New(rand.NewPCG(seed, 2))
	for i := range 80 {
		q := randomAuditQuery(rng, ws, events)
		want := bruteAudit(events, q)
		got := listAll(t, ctx, st, q)
		require.Equal(t, nilIfEmpty(want), nilIfEmpty(got), "query %d: %+v", i, q)
	}
}

// seedAuditEvents writes n events of ws (same of them in one millisecond)
// and n/10 of another workspace's, of random actors, actions, resources
// and names, and returns ws's.
func seedAuditEvents(t *testing.T, ctx context.Context, st store.Store, seed uint64, n, same int) ([]audit.Event, string) {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 1))
	ws, other := id26("WSPROP"), id26("WSPROPOTHER")
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	busy := start.Add(15 * 24 * time.Hour)
	run := auditID(start, 7)
	people := []string{"user-1", "user-2", "user-3", "user-4"}
	actors := []func() audit.Actor{
		func() audit.Actor {
			return audit.User{ID: people[rng.IntN(4)], Source: []audit.UserSource{audit.UserApp, audit.UserMCP, audit.UserFounder, audit.UserSlack}[rng.IntN(4)]}
		},
		func() audit.Actor {
			return audit.AgentKey{ID: fmt.Sprintf("key-%d", rng.IntN(2)), Source: []audit.KeySource{audit.KeyMCP, audit.KeyAPI, audit.KeyFounder, audit.KeySlack}[rng.IntN(4)]}
		},
		func() audit.Actor {
			return audit.Automation{ID: "auto-1", RunID: run, OwnerUserID: people[rng.IntN(2)]}
		},
	}
	actions := []audit.Action{audit.ActionConnectorCreated, audit.ActionConnectorDeleted, audit.ActionDocumentUploaded,
		audit.ActionDocumentSetCreated, audit.ActionDashboardPublished, audit.ActionTeamCreated, audit.ActionAccessGrantsSet}
	types := []audit.ResourceType{audit.ResourceTypeConnector, audit.ResourceTypeDocument, audit.ResourceTypeDocumentSet, audit.ResourceTypeLoad}
	names := []string{"", "Shop", "shop orders", "Orders 100%", "a_b", "Revenue", "x!y"}
	seen := map[string]bool{}
	var out []audit.Event
	for i := range n + n/10 {
		in := ws
		if i >= n {
			in = other
		}
		at := start.Add(time.Duration(rng.Int64N(int64(30 * 24 * time.Hour))))
		if i < same {
			at = busy
		}
		ev := audit.Event{WorkspaceID: in, ID: auditID(at, rng.Uint64()), Resource: audit.Resource{
			Type: types[rng.IntN(len(types))], ID: fmt.Sprintf("r-%d", rng.IntN(10)), Name: names[rng.IntN(len(names))]}}
		if seen[ev.ID] {
			continue
		}
		seen[ev.ID] = true
		if rng.IntN(8) == 0 {
			ev.Action = []audit.Action{audit.ActionConnectorSyncsScheduled, audit.ActionLoadEnded}[rng.IntN(2)]
			ev.Actor = audit.System{Worker: []audit.Worker{audit.WorkerScheduler, audit.WorkerGraph}[rng.IntN(2)], OnBehalfOf: []string{"", "user-3"}[rng.IntN(2)]}
		} else {
			ev.Action, ev.Actor = actions[rng.IntN(len(actions))], actors[rng.IntN(len(actors))]()
		}
		require.NoError(t, st.AppendFoundryAuditEvent(ctx, ev))
		if in == ws {
			out = append(out, ev)
		}
	}
	return out, ws
}

// randomAuditQuery is a read of ws with each filter set at random from the
// values events hold.
func randomAuditQuery(rng *rand.Rand, ws string, events []audit.Event) audit.Query {
	q := audit.Query{WorkspaceID: ws, Limit: 1 + rng.IntN(60), Window: 50}
	pick := func() audit.Event { return events[rng.IntN(len(events))] }
	maybe := func() bool { return rng.IntN(4) == 0 }
	if maybe() {
		kind, actorID, _, _, _ := audit.Columns(pick().Actor)
		q.ActorKind = kind
		if rng.IntN(2) == 0 {
			q.ActorID = actorID
		}
	}
	if maybe() {
		_, _, q.Source, _, _ = audit.Columns(pick().Actor)
	}
	if maybe() {
		q.Area = pick().Action.Area()
	}
	if maybe() {
		q.Action = pick().Action
	}
	if maybe() {
		r := pick().Resource
		q.ResourceType = r.Type
		if rng.IntN(2) == 0 {
			q.ResourceID = r.ID
		}
	}
	if maybe() {
		q.Text = []string{"shop", "%", "_", "ORDERS", "r-3", "x!", "zz"}[rng.IntN(7)]
		if rng.IntN(2) == 0 {
			q.TextActions = []audit.Action{pick().Action}
		}
		if rng.IntN(2) == 0 {
			_, actorID, _, _, _ := audit.Columns(pick().Actor)
			q.TextActorIDs = []string{actorID, "user-3"}
		}
	}
	if maybe() {
		a, b := pick().ID, pick().ID
		if a > b {
			a, b = b, a
		}
		if a != b {
			q.Floor, q.Ceil = a, b
		}
	}
	if maybe() {
		q.Floor = id.Floor(audit.Time(pick().ID))
		q.Ceil = ""
	}
	return q
}

// bruteAudit is q over events by a filter of each, newest first: what the
// store's reads must equal.
func bruteAudit(events []audit.Event, q audit.Query) []string {
	var out []string
	for _, ev := range events {
		kind, actorID, source, behalf, _ := audit.Columns(ev.Actor)
		ok := (q.Floor == "" || ev.ID >= q.Floor) && (q.Ceil == "" || ev.ID < q.Ceil) && (q.Before == "" || ev.ID < q.Before) &&
			(q.ActorKind == audit.ActorKindUnspecified || kind == q.ActorKind) && (q.ActorID == "" || actorID == q.ActorID) &&
			(q.Source == audit.SourceUnspecified || source == q.Source) && (q.Area == audit.AreaUnspecified || ev.Action.Area() == q.Area) &&
			(q.Action == audit.ActionUnspecified || ev.Action == q.Action) &&
			(q.ResourceType == audit.ResourceTypeUnspecified || ev.Resource.Type == q.ResourceType) && (q.ResourceID == "" || ev.Resource.ID == q.ResourceID)
		if ok && q.Text != "" {
			ok = strings.Contains(strings.ToLower(ev.Resource.Name), strings.ToLower(q.Text)) || strings.EqualFold(ev.Resource.ID, q.Text) ||
				slices.Contains(q.TextActions, ev.Action) || slices.Contains(q.TextActorIDs, actorID) ||
				(behalf != nil && slices.Contains(q.TextActorIDs, *behalf))
		}
		if ok {
			out = append(out, ev.ID)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Compare(b, a) })
	return out
}

// Every read is one ordered range of the index it is forced onto, read
// newest first without a sort; a filtered read's window is read from that
// index alone.
func TestListFoundryAuditEventsPlans(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	_, ws := seedAuditEvents(t, ctx, st, 1, 600, 100)
	at := id.Floor(time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC))
	explain := func(query string, args []any) string {
		var plan string
		require.NoError(t, testDB.QueryRow("EXPLAIN FORMAT=JSON "+query, args...).Scan(&plan))
		return plan
	}
	for index, q := range map[string]audit.Query{
		"PRIMARY":                           {},
		"foundry_audit_events_resource_idx": {ResourceType: audit.ResourceTypeConnector, ResourceID: "r-1"},
		"foundry_audit_events_actor_idx":    {ActorKind: audit.ActorKindUser, ActorID: "user-1"},
		"foundry_audit_events_action_idx":   {Action: audit.ActionTeamCreated},
		"foundry_audit_events_area_idx":     {Area: audit.AreaDocuments},
	} {
		for _, residual := range []bool{false, true} {
			q := q
			q.WorkspaceID, q.Limit, q.Window, q.Before, q.Floor = ws, 50, audit.DefaultWindow, id.New(), at
			if residual {
				q.Source, q.Text, q.TextActorIDs = audit.SourceMCP, "shop", []string{"user-2"}
			}
			got, window, windowArgs, page, pageArgs := store.AuditReadSQL(q, at)
			require.Equal(t, index, got)
			plan := explain(page, pageArgs)
			assert.Contains(t, plan, `"key": "`+index+`"`, "%s page (residual %v): %s", index, residual, plan)
			assert.NotContains(t, plan, `"using_filesort": true`, "%s page (residual %v): %s", index, residual, plan)
			plan = explain(window, windowArgs)
			assert.Contains(t, plan, `"key": "`+index+`"`, "%s window: %s", index, plan)
			assert.NotContains(t, plan, `"using_filesort": true`, "%s window: %s", index, plan)
			assert.Contains(t, plan, `"using_index": true`, "%s window reads the index alone: %s", index, plan)
		}
	}
	plan := explain(store.AuditNextWorkspaceSQL, []any{""})
	assert.Contains(t, plan, `"key": "PRIMARY"`, "one dive into the primary key: %s", plan)
	assert.Contains(t, plan, `"using_index": true`, plan)
	assert.NotContains(t, plan, `"using_filesort": true`, plan)
}

// The sweep deletes events older than its bound, oldest first, at most its
// cap of each workspace's a call, in batches; newer events stay.
func TestSweepFoundryAuditEvents(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	a, b := id26("WSSWEEPA"), id26("WSSWEEPB")
	old := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	cut := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	for i := range 1200 {
		require.NoError(t, st.AppendFoundryAuditEvent(ctx, auditEvent(a, old.Add(time.Duration(i)*time.Minute), uint64(i))))
	}
	for i := range 3 {
		require.NoError(t, st.AppendFoundryAuditEvent(ctx, auditEvent(b, old, uint64(i))))
		require.NoError(t, st.AppendFoundryAuditEvent(ctx, auditEvent(a, cut.Add(time.Duration(i)*time.Millisecond), uint64(i))))
		require.NoError(t, st.AppendFoundryAuditEvent(ctx, auditEvent(b, cut, uint64(10+i))))
	}
	_, err := st.SweepFoundryAuditEvents(ctx, cut, 0)
	require.Error(t, err)

	n, err := st.SweepFoundryAuditEvents(ctx, cut, 1000)
	require.NoError(t, err)
	assert.Equal(t, 1003, n, "1,000 of a's, all 3 of b's")
	left := listAll(t, ctx, st, audit.Query{WorkspaceID: a, Limit: 1000, Window: 1})
	require.Len(t, left, 203)
	assert.Equal(t, auditID(old.Add(1000*time.Minute), 1000), left[len(left)-1], "the oldest went first")

	n, err = st.SweepFoundryAuditEvents(ctx, cut, 1000)
	require.NoError(t, err)
	assert.Equal(t, 200, n)
	n, err = st.SweepFoundryAuditEvents(ctx, cut, 1000)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Len(t, listAll(t, ctx, st, audit.Query{WorkspaceID: a, Limit: 10, Window: 10}), 3, "from the bound on, kept")
	assert.Len(t, listAll(t, ctx, st, audit.Query{WorkspaceID: b, Limit: 10, Window: 10}), 3)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = st.SweepFoundryAuditEvents(cancelled, cut.Add(time.Hour), 1000)
	require.Error(t, err)
}

// The purge deletes every event of a workspace deleted, being deleted, or
// gone from the host's table, a cap of each a call, and none of a live
// one's; workspaces with events are found a page at a time.
func TestPurgeDeletedWorkspacesAudit(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	live, deleting, deleted, absent := id26("WSLIVE"), id26("WSDELETING"), id26("WSDELETED"), id26("WSABSENT")
	for _, ws := range []string{live, deleting, deleted} {
		createWorkspace(t, ws)
	}
	setWorkspaceStatus(t, deleting, "deleting")
	deleteWorkspace(t, deleted)
	for _, ws := range []string{live, deleting, deleted, absent} {
		for i := range 700 {
			require.NoError(t, st.AppendFoundryAuditEvent(ctx, auditEvent(ws, at.Add(time.Duration(i)*time.Second), uint64(i))))
		}
	}
	// More live workspaces than a page of the scan.
	for i := range 120 {
		ws := id26(fmt.Sprintf("WSMANY%03d", i))
		createWorkspace(t, ws)
		require.NoError(t, st.AppendFoundryAuditEvent(ctx, auditEvent(ws, at, 1)))
	}
	late := id26("WSZZLATE")
	require.NoError(t, st.AppendFoundryAuditEvent(ctx, auditEvent(late, at, 1)))
	_, err := st.PurgeDeletedWorkspacesAudit(ctx, 0)
	require.Error(t, err)

	n, err := st.PurgeDeletedWorkspacesAudit(ctx, 600)
	require.NoError(t, err)
	assert.Equal(t, 3*600+1, n, "600 of each gone workspace's, and the absent one past the first page")
	n, err = st.PurgeDeletedWorkspacesAudit(ctx, 600)
	require.NoError(t, err)
	assert.Equal(t, 3*100, n)
	n, err = st.PurgeDeletedWorkspacesAudit(ctx, 600)
	require.NoError(t, err)
	assert.Zero(t, n)

	var rows int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_audit_events`).Scan(&rows))
	assert.Equal(t, 700+120, rows)
	assert.Len(t, listAll(t, ctx, st, audit.Query{WorkspaceID: live, Limit: 1000, Window: 1}), 700)
}

// The log's reads and writes run unchanged on Vitess, as PlanetScale runs
// it: compose.test.yaml's vttestserver (HELIX_TEST_VITESS), whose unsharded
// keyspace gets the table from its migration. Skipped without it.
func TestFoundryAuditEventsOnVitess(t *testing.T) {
	host := os.Getenv("HELIX_TEST_VITESS")
	if host == "" {
		t.Skip("HELIX_TEST_VITESS is not set (compose.test.yaml's vitess: 127.0.0.1)")
	}
	ctx := context.Background()
	mc := gomysql.NewConfig()
	mc.User, mc.Net, mc.Addr, mc.DBName, mc.ParseTime, mc.ClientFoundRows = "root", "tcp", host+":33577", "foundry_vt", true, true
	vdb, err := sql.Open("mysql", mc.FormatDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = vdb.Close() })
	// vtgate prepares no EXPLAIN, so the plans' arguments are sent inline.
	mc.InterpolateParams = true
	explainDB, err := sql.Open("mysql", mc.FormatDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = explainDB.Close() })
	raw, err := fs.ReadFile(migrations.FS, "20261231060000_foundry_audit_events.sql")
	require.NoError(t, err)
	up := string(raw)
	up = up[strings.Index(up, "CREATE TABLE") : strings.Index(up, "-- +goose Down")-1]
	// vtgate takes a statement at a time.
	for _, stmt := range append([]string{"DROP TABLE IF EXISTS foundry_audit_events", "DROP TABLE IF EXISTS workspaces",
		"DROP TABLE IF EXISTS workspace_plans", strings.TrimSuffix(strings.TrimSpace(up), ";")}, strings.Split(hostWorkspacesDDL, ";")...) {
		_, err := vdb.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	t.Cleanup(func() {
		_, _ = vdb.Exec("DROP TABLE IF EXISTS foundry_audit_events")
		_, _ = vdb.Exec("DROP TABLE IF EXISTS workspaces")
		_, _ = vdb.Exec("DROP TABLE IF EXISTS workspace_plans")
	})
	st := store.NewMySQL(vdb, hostWorkspaces{})
	events, ws := seedAuditEvents(t, ctx, st, 42, 300, 60)
	_, err = vdb.Exec(`INSERT INTO workspaces (id) VALUES (?)`, ws)
	require.NoError(t, err)

	rng := rand.New(rand.NewPCG(42, 3))
	for i := range 40 {
		q := randomAuditQuery(rng, ws, events)
		q.Window = 20
		require.Equal(t, nilIfEmpty(bruteAudit(events, q)), nilIfEmpty(listAll(t, ctx, st, q)), "query %d: %+v", i, q)
	}
	explained := 0
	for _, q := range []audit.Query{
		{}, {ResourceType: audit.ResourceTypeConnector, ResourceID: "r-1"}, {ActorKind: audit.ActorKindUser, ActorID: "user-1"},
		{Action: audit.ActionTeamCreated}, {Area: audit.AreaDocuments}, {Text: "shop", Source: audit.SourceMCP},
	} {
		q.WorkspaceID, q.Limit, q.Window = ws, 7, 20
		require.Equal(t, nilIfEmpty(bruteAudit(events, q)), nilIfEmpty(listAll(t, ctx, st, q)), "%+v", q)
		index, window, windowArgs, page, pageArgs := store.AuditReadSQL(q, "")
		for name, s := range map[string]struct {
			q    string
			args []any
		}{"window": {window, windowArgs}, "page": {page, pageArgs}} {
			var plan string
			if err := explainDB.QueryRow("EXPLAIN FORMAT=JSON "+s.q, s.args...).Scan(&plan); err != nil {
				t.Logf("vtgate EXPLAIN of the %s on %s: %v", name, index, err)
				continue
			}
			assert.Contains(t, plan, `"key": "`+index+`"`, "%s on %s: %s", name, index, plan)
			assert.NotContains(t, plan, `"using_filesort": true`, "%s on %s: %s", name, index, plan)
			explained++
		}
	}
	var plan string
	if err := explainDB.QueryRow("EXPLAIN FORMAT=JSON "+store.AuditNextWorkspaceSQL, "").Scan(&plan); err != nil {
		t.Logf("vtgate EXPLAIN of the next workspace's read: %v", err)
	} else {
		assert.Contains(t, plan, `"key": "PRIMARY"`, plan)
	}

	t.Logf("vtgate explained %d of the 12 statements as MySQL does", explained)

	n, err := st.SweepFoundryAuditEvents(ctx, time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC), 10_000)
	require.NoError(t, err)
	assert.Positive(t, n)
	t.Logf("swept %d", n)
	n, err = st.PurgeDeletedWorkspacesAudit(ctx, 10_000)
	require.NoError(t, err)
	assert.Positive(t, n, "the other workspace isn't in the host's table")
	var left int
	require.NoError(t, vdb.QueryRow(`SELECT COUNT(*) FROM foundry_audit_events WHERE workspace_id <> ?`, ws).Scan(&left))
	assert.Zero(t, left)
}

// A read or write the database fails reports it, as does a row whose
// details aren't the log's.
func TestFoundryAuditEventsFailures(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	ws := id26("WSFAIL")
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	_, err := testDB.Exec(`INSERT INTO foundry_audit_events
  (workspace_id, id, action, area, actor_kind, actor_id, source, resource_type, resource_id, details)
VALUES (?, ?, 'connector_created', 'connectors', 'user', 'user-ada', 'app', 'connector', 'c', '[1]')`, ws, auditID(at, 1))
	require.NoError(t, err)
	_, err = st.ListFoundryAuditEvents(ctx, audit.Query{WorkspaceID: ws, Limit: 5, Window: 5})
	require.Error(t, err, "details that aren't an object")

	closed, err := sql.Open("mysql", testDSN)
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	down := store.NewMySQL(closed, hostWorkspaces{})
	require.Error(t, down.AppendFoundryAuditEvent(ctx, auditEvent(ws, at, 2)))
	for _, q := range []audit.Query{{}, {Source: audit.SourceApp}} {
		q.WorkspaceID, q.Limit, q.Window = ws, 5, 5
		_, err = down.ListFoundryAuditEvents(ctx, q)
		require.Error(t, err)
	}
	_, err = down.SweepFoundryAuditEvents(ctx, at, 10)
	require.Error(t, err)
	_, err = down.PurgeDeletedWorkspacesAudit(ctx, 10)
	require.Error(t, err)
}
