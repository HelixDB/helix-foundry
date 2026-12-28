package store_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// The load benchmark's shape: HELIX_AUDIT_LOAD_ROWS rows over a year,
// across auditLoadWorkspaces workspaces, half of them in the first, each
// workspace with auditLoadPeople people and auditLoadResources resources of
// each type a row may name.
const (
	auditLoadWorkspaces = 200
	auditLoadPeople     = 50
	auditLoadResources  = 200
	auditLoadSpan       = 365 * 24 * time.Hour
	auditLoadInsert     = 2000
	auditLoadWriters    = 8
)

// auditLoadTypes are the resource types rows name.
var auditLoadTypes = []audit.ResourceType{
	audit.ResourceTypeConnector, audit.ResourceTypeDocument, audit.ResourceTypeDocumentSet,
	audit.ResourceTypeDatabase, audit.ResourceTypeProject, audit.ResourceTypeDataLayout,
}

// auditLoadWords name resources, so free text matches some and not others.
var auditLoadWords = []string{"Shop", "Stripe", "Contracts", "Renewals", "Pipeline", "Board", "Revenue", "Support"}

// BenchmarkFoundryAuditLoad measures the audit log's reads and its sweep
// on a large table: HELIX_AUDIT_LOAD_ROWS rows (unset, it is skipped), half
// in one workspace and the rest across 199 others, over the last year. Each
// read path runs b.N times on the big workspace, with its filter's values
// varied, and reports its p50 and p95 latency; the sweep reports one call
// of the retention sweep (a batch of up to 500 rows of each workspace).
//
//	HELIX_AUDIT_LOAD_ROWS=1000000 go test ./store -run '^$' -bench FoundryAuditLoad -benchtime 300x
func BenchmarkFoundryAuditLoad(b *testing.B) {
	total, _ := strconv.Atoi(os.Getenv("HELIX_AUDIT_LOAD_ROWS"))
	if total < 2*auditLoadWorkspaces {
		b.Skip("set HELIX_AUDIT_LOAD_ROWS to the rows to load (1000000)")
	}
	ctx := context.Background()
	if _, err := testDB.Exec("TRUNCATE TABLE foundry_audit_events"); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _, _ = testDB.Exec("TRUNCATE TABLE foundry_audit_events") })
	now := time.Now()
	workspaces := make([]string, auditLoadWorkspaces)
	for i := range workspaces {
		workspaces[i] = id26(fmt.Sprintf("WSLOAD%03d", i))
	}
	big := workspaces[0]
	start := time.Now()
	seedAuditLoad(b, workspaces, total, now)
	if _, err := testDB.Exec("ANALYZE TABLE foundry_audit_events"); err != nil {
		b.Fatal(err)
	}
	b.Logf("loaded %d rows in %s", total, time.Since(start).Round(time.Second))
	st := store.NewMySQL(testDB, hostWorkspaces{})

	actions := slices.DeleteFunc(audit.Actions(), audit.Action.System)
	areas := audit.Areas()
	person := func(r *rand.Rand) string { return fmt.Sprintf("user-%02d", r.IntN(auditLoadPeople)) }
	at := func(r *rand.Rand) time.Time { return now.Add(-time.Duration(r.Int64N(int64(auditLoadSpan)))) }
	base := func() audit.Query {
		return audit.Query{WorkspaceID: big, Limit: 50, Window: audit.DefaultWindow}
	}
	text := func(q audit.Query, t string) audit.Query {
		q.Text, q.TextActions = t, audit.MatchActions(t)
		return q
	}
	paths := []struct {
		name  string
		query func(*rand.Rand) audit.Query
	}{
		{"none/first", func(*rand.Rand) audit.Query { return base() }},
		{"none/deep", func(r *rand.Rand) audit.Query { q := base(); q.Before = id.Floor(at(r)); return q }},
		{"resource", func(r *rand.Rand) audit.Query {
			q := base()
			q.ResourceType = audit.ResourceTypeConnector
			q.ResourceID = fmt.Sprintf("res-%d", r.IntN(auditLoadResources))
			return q
		}},
		{"actor", func(r *rand.Rand) audit.Query {
			q := base()
			q.ActorKind, q.ActorID = audit.ActorKindUser, person(r)
			return q
		}},
		{"action", func(r *rand.Rand) audit.Query { q := base(); q.Action = actions[r.IntN(len(actions))]; return q }},
		{"area", func(r *rand.Rand) audit.Query { q := base(); q.Area = areas[r.IntN(len(areas))]; return q }},
		{"residual/source", func(*rand.Rand) audit.Query { q := base(); q.Source = audit.SourceFounder; return q }},
		{"text/common", func(r *rand.Rand) audit.Query { return text(base(), auditLoadWords[r.IntN(len(auditLoadWords))]) }},
		{"text/none", func(*rand.Rand) audit.Query {
			q := text(base(), "nothing-matches")
			q.TextActorIDs = []string{"user-none-1", "user-none-2"}
			return q
		}},
		{"text/person", func(r *rand.Rand) audit.Query {
			q := text(base(), "Ada")
			q.TextActorIDs = []string{person(r)}
			return q
		}},
		{"area+source+text", func(r *rand.Rand) audit.Query {
			q := text(base(), auditLoadWords[r.IntN(len(auditLoadWords))])
			q.Area, q.Source = audit.AreaConnectors, audit.SourceMCP
			return q
		}},
		{"dates/30d", func(r *rand.Rand) audit.Query {
			q, from := base(), at(r)
			q.Floor, q.Ceil = id.Floor(from.Add(-30*24*time.Hour)), id.Floor(from)
			return q
		}},
		{"dates/30d+text", func(r *rand.Rand) audit.Query {
			q, from := text(base(), auditLoadWords[r.IntN(len(auditLoadWords))]), at(r)
			q.Floor, q.Ceil = id.Floor(from.Add(-30*24*time.Hour)), id.Floor(from)
			return q
		}},
		{"export/1000", func(*rand.Rand) audit.Query { q := base(); q.Limit = audit.MaxLimit; return q }},
	}
	for _, p := range paths {
		b.Run(p.name, func(b *testing.B) {
			r := rand.New(rand.NewPCG(1, uint64(len(p.name))))
			took, events, short := make([]time.Duration, 0, b.N), 0, 0
			for b.Loop() {
				q := p.query(r)
				t0 := time.Now()
				page, err := st.ListFoundryAuditEvents(ctx, q)
				took = append(took, time.Since(t0))
				if err != nil {
					b.Fatal(err)
				}
				events += len(page.Events)
				if page.ScannedTo != "" {
					short++
				}
			}
			reportLatency(b, took)
			b.ReportMetric(float64(events)/float64(len(took)), "events/op")
			b.ReportMetric(float64(short)/float64(len(took)), "windowed/op")
		})
	}
	// The retention sweep, a year less 30 days: each call deletes up to 500
	// of each workspace's oldest rows.
	b.Run("sweep", func(b *testing.B) {
		took, swept := make([]time.Duration, 0, b.N), 0
		for b.Loop() {
			t0 := time.Now()
			n, err := st.SweepFoundryAuditEvents(ctx, now.Add(-auditLoadSpan+30*24*time.Hour), 500)
			took = append(took, time.Since(t0))
			if err != nil {
				b.Fatal(err)
			}
			swept += n
		}
		reportLatency(b, took)
		b.ReportMetric(float64(swept)/float64(len(took)), "rows/op")
	})
}

// reportLatency reports took's p50 and p95 in milliseconds.
func reportLatency(b *testing.B, took []time.Duration) {
	slices.Sort(took)
	at := func(p float64) float64 {
		return float64(took[min(len(took)-1, int(p*float64(len(took))))]) / float64(time.Millisecond)
	}
	b.ReportMetric(at(0.50), "p50-ms")
	b.ReportMetric(at(0.95), "p95-ms")
}

// seedAuditLoad writes total rows: half in workspaces[0], the rest spread
// over the others, at random times in the year before now, auditLoadInsert
// a statement from auditLoadWriters writers.
func seedAuditLoad(b *testing.B, workspaces []string, total int, now time.Time) {
	b.Helper()
	actions := slices.DeleteFunc(audit.Actions(), audit.Action.System)
	userSources := []audit.UserSource{audit.UserApp, audit.UserApp, audit.UserApp, audit.UserMCP, audit.UserFounder}
	const cols = 14
	row := "(" + strings.TrimSuffix(strings.Repeat("?,", cols), ",") + ")"
	statements := (total + auditLoadInsert - 1) / auditLoadInsert
	var g errgroup.Group
	g.SetLimit(auditLoadWriters)
	for s := range statements {
		g.Go(func() error {
			r := rand.New(rand.NewPCG(uint64(s), 7))
			n := min(auditLoadInsert, total-s*auditLoadInsert)
			args := make([]any, 0, n*cols)
			for i := range n {
				ws := workspaces[0]
				if (s*auditLoadInsert+i)%2 == 1 {
					ws = workspaces[1+r.IntN(len(workspaces)-1)]
				}
				t := now.Add(-time.Duration(r.Int64N(int64(auditLoadSpan))))
				action := actions[r.IntN(len(actions))]
				var actor audit.Actor = audit.User{ID: fmt.Sprintf("user-%02d", r.IntN(auditLoadPeople)), Source: userSources[r.IntN(len(userSources))]}
				switch r.IntN(10) {
				case 0:
					actor = audit.AgentKey{ID: fmt.Sprintf("key-%d", r.IntN(5)), Source: audit.KeyAPI}
				case 1:
					action, actor = audit.ActionConnectorSyncsScheduled, audit.System{Worker: audit.WorkerScheduler}
				}
				kind, actorID, source, behalf, run := audit.Columns(actor)
				typ, res := auditLoadTypes[r.IntN(len(auditLoadTypes))], r.IntN(auditLoadResources)
				args = append(args, ws, auditID(t, r.Uint64()), action.Key(), action.Area().Key(),
					kind.Key(), actorID, source.Key(), behalf, run, typ.Key(), fmt.Sprintf("res-%d", res),
					fmt.Sprintf("%s %d", auditLoadWords[res%len(auditLoadWords)], res), nil, nil)
			}
			_, err := testDB.Exec(`INSERT INTO foundry_audit_events (workspace_id, id, action, area,
actor_kind, actor_id, source, on_behalf_of_user_id, automation_run_id, resource_type, resource_id,
resource_name, ontology_id, details) VALUES `+strings.TrimSuffix(strings.Repeat(row+",", n), ","), args...)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		b.Fatal(err)
	}
}
