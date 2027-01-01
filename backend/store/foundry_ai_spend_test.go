package store_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// aiFixture is a workspace whose allowance started an hour ago.
type aiFixture struct {
	db          store.Store
	workspaceID string
	since       time.Time
}

func newAIFixture(t *testing.T, tag string) aiFixture {
	t.Helper()
	f := aiFixture{db: newTestStore(t), workspaceID: id26("AIW-" + tag), since: time.Now().Add(-time.Hour)}
	createWorkspace(t, f.workspaceID)
	return f
}

// attempt is a question's on Helix's key, asking for ask.
func (f aiFixture) attempt(subject string, ask int64) model.AISpend {
	return model.AISpend{ID: id.New(), WorkspaceID: f.workspaceID, SubjectID: id26(subject), Work: model.AIWorkQuestion, Payer: model.AIPayerHelix, AskMicros: ask}
}

// open opens a under an allowance of micros, and returns its grant.
func (f aiFixture) open(a model.AISpend, micros int64) (int64, error) {
	return f.db.OpenFoundryAISpend(context.Background(), a, &model.AILimit{Micros: micros, Since: f.since})
}

// spent opens an attempt that ended, having spent micros.
func (f aiFixture) spent(t *testing.T, subject string, micros int64) model.AISpend {
	t.Helper()
	a := f.attempt(subject, 1)
	_, err := f.db.OpenFoundryAISpend(context.Background(), a, nil)
	require.NoError(t, err)
	require.NoError(t, f.db.CloseFoundryAISpend(context.Background(), a.ID, micros))
	return a
}

// sum is the workspace's spend of every kind of work.
func (f aiFixture) sum(t *testing.T) model.AISpent {
	t.Helper()
	works, err := f.db.SumFoundryAISpend(context.Background(), f.workspaceID, f.since)
	require.NoError(t, err)
	var all model.AISpent
	for _, w := range works {
		all.Micros += w.Micros
		all.CountedMicros += w.CountedMicros
	}
	return all
}

// died lets a's hold run out, as its process no longer reports.
func (f aiFixture) died(t *testing.T, a model.AISpend) {
	t.Helper()
	_, err := testDB.Exec(`UPDATE foundry_ai_spend SET hold_until=NOW(6) - INTERVAL 1 MICROSECOND WHERE id=?`, a.ID)
	require.NoError(t, err)
}

// runningSpend is a running attempt of subjectID's that asked Helix's key for
// half a dollar and has reported micros so far.
func runningSpend(t *testing.T, db store.Store, workspaceID, subjectID string, work model.AIWork, micros int64) {
	t.Helper()
	a := model.AISpend{ID: id.New(), WorkspaceID: workspaceID, SubjectID: subjectID, Work: work, Payer: model.AIPayerHelix, AskMicros: 500_000}
	_, err := db.OpenFoundryAISpend(context.Background(), a, nil)
	require.NoError(t, err)
	require.NoError(t, db.RecordFoundryAISpend(context.Background(), a.ID, micros))
}

// holdsSpend reports whether an attempt of subjectID's still holds something.
func holdsSpend(t *testing.T, subjectID string) bool {
	t.Helper()
	var open int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_ai_spend WHERE open_subject=?`, subjectID).Scan(&open))
	return open > 0
}

// What an attempt is granted for what the allowance has left: all it asked
// while anything is left, no more than that for one that can go on with less,
// and nothing once it is spent, or held by what runs.
func TestFoundryAISpendAdmits(t *testing.T) {
	const allowance = 100
	for name, c := range map[string]struct {
		spent, held, ask int64
		partial          bool
		grant            int64
		refused          error
	}{
		"nothing spent":                         {ask: 30, grant: 30},
		"more than is left":                     {spent: 99, ask: 30, grant: 30},
		"more than is left beside running work": {spent: 50, held: 49, ask: 30, grant: 30},
		"spent to the last micro":               {spent: 100, ask: 30, refused: store.ErrAIUsedUp},
		"spent past it":                         {spent: 130, ask: 30, refused: store.ErrAIUsedUp},
		"held to the last micro":                {spent: 50, held: 50, ask: 30, refused: store.ErrAIHeld},
		"held alone":                            {held: 200, ask: 30, refused: store.ErrAIHeld},
		"spent, and more held":                  {spent: 100, held: 50, ask: 30, refused: store.ErrAIUsedUp},
		"a part, all of it left":                {spent: 70, ask: 30, partial: true, grant: 30},
		"a part, less left":                     {spent: 60, held: 20, ask: 30, partial: true, grant: 20},
		"a part, one micro left":                {spent: 99, ask: 30, partial: true, grant: 1},
		"a part, nothing left":                  {spent: 100, ask: 30, partial: true, refused: store.ErrAIUsedUp},
		"a part, all held":                      {held: 100, ask: 30, partial: true, refused: store.ErrAIHeld},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAIFixture(t, "admits")
			f.spent(t, "past", c.spent)
			if c.held > 0 {
				_, err := f.db.OpenFoundryAISpend(context.Background(), f.attempt("running", c.held), nil)
				require.NoError(t, err)
			}
			a := f.attempt("next", c.ask)
			a.Partial = c.partial
			grant, err := f.open(a, allowance)
			if c.refused != nil {
				require.ErrorIs(t, err, c.refused)
				assert.Zero(t, grant)
				assert.ErrorIs(t, f.db.RecordFoundryAISpend(context.Background(), a.ID, 1), store.ErrNotFound, "a refused attempt is recorded")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, c.grant, grant)
			assert.Equal(t, model.AISpent{Micros: c.spent, CountedMicros: c.spent + c.held + c.grant}, f.sum(t), "it holds what it was granted")
		})
	}
}

// Attempts that want the last of an allowance at one moment: one is admitted,
// in whichever process, and the rest wait for it.
func TestFoundryAISpendOneTakesTheLast(t *testing.T) {
	f := newAIFixture(t, "last")
	f.spent(t, "past", 99)
	errs := make([]error, 8)
	var wg sync.WaitGroup
	for n := range errs {
		wg.Go(func() { _, errs[n] = f.open(f.attempt(fmt.Sprintf("next-%d-", n), 50), 100) })
	}
	wg.Wait()
	admitted := 0
	for _, err := range errs {
		if err == nil {
			admitted++
			continue
		}
		assert.ErrorIs(t, err, store.ErrAIHeld)
	}
	assert.Equal(t, 1, admitted)
}

// An attempt whose process died counts what it reported and no more: at once
// when its subject is tried again, even if that is refused, and by itself once
// its hold runs out, which is all that frees it when nothing tries again.
func TestFoundryAISpendAfterADeath(t *testing.T) {
	ctx := context.Background()

	t.Run("tried again", func(t *testing.T) {
		f := newAIFixture(t, "again")
		first := f.attempt("question", 80)
		_, err := f.open(first, 100)
		require.NoError(t, err)
		require.NoError(t, f.db.RecordFoundryAISpend(ctx, first.ID, 30))
		_, err = f.open(f.attempt("question", 80), 100)
		require.NoError(t, err)
		assert.Equal(t, model.AISpent{Micros: 30, CountedMicros: 110}, f.sum(t))
	})

	t.Run("tried again and refused", func(t *testing.T) {
		f := newAIFixture(t, "refused")
		first := f.attempt("question", 80)
		_, err := f.open(first, 100)
		require.NoError(t, err)
		require.NoError(t, f.db.RecordFoundryAISpend(ctx, first.ID, 30))
		_, err = f.open(f.attempt("question", 80), 30)
		require.ErrorIs(t, err, store.ErrAIUsedUp)
		assert.Equal(t, model.AISpent{Micros: 30, CountedMicros: 30}, f.sum(t), "the dead attempt still holds")
	})

	t.Run("tried again on the workspace's own key", func(t *testing.T) {
		f := newAIFixture(t, "ownkey")
		_, err := f.open(f.attempt("question", 80), 100)
		require.NoError(t, err)
		own := f.attempt("question", 80)
		own.Payer = model.AIPayerWorkspace
		_, err = f.db.OpenFoundryAISpend(ctx, own, nil)
		require.NoError(t, err)
		assert.Zero(t, f.sum(t))
	})

	t.Run("never tried again", func(t *testing.T) {
		f := newAIFixture(t, "never")
		dead := f.attempt("question", 100)
		_, err := f.open(dead, 100)
		require.NoError(t, err)
		require.NoError(t, f.db.RecordFoundryAISpend(ctx, dead.ID, 30))
		_, err = f.open(f.attempt("other", 50), 100)
		require.ErrorIs(t, err, store.ErrAIHeld)
		f.died(t, dead)
		assert.Equal(t, model.AISpent{Micros: 30, CountedMicros: 30}, f.sum(t))
		_, err = f.open(f.attempt("other", 50), 100)
		require.NoError(t, err)
	})
}

// A hold lasts ten minutes from the last report, and counts for as much as the
// attempt has spent once that is more.
func TestFoundryAISpendReports(t *testing.T) {
	ctx := context.Background()
	f := newAIFixture(t, "reports")
	a := f.attempt("question", 50)
	_, err := f.open(a, 1000)
	require.NoError(t, err)
	holds := func() (left time.Duration) {
		var micros int64
		require.NoError(t, testDB.QueryRow(`SELECT TIMESTAMPDIFF(MICROSECOND, NOW(6), hold_until) FROM foundry_ai_spend WHERE id=?`, a.ID).Scan(&micros))
		return time.Duration(micros) * time.Microsecond
	}
	assert.InDelta(t, 10*time.Minute, holds(), float64(5*time.Second))

	// A run quiet for longer starts holding again as it reports.
	f.died(t, a)
	require.NoError(t, f.db.RecordFoundryAISpend(ctx, a.ID, 20))
	assert.InDelta(t, 10*time.Minute, holds(), float64(5*time.Second))
	assert.Equal(t, model.AISpent{Micros: 20, CountedMicros: 50}, f.sum(t))

	require.NoError(t, f.db.RecordFoundryAISpend(ctx, a.ID, 70))
	assert.Equal(t, model.AISpent{Micros: 70, CountedMicros: 70}, f.sum(t))
	// Nothing lowers what it spent: an older report, a close that knows less.
	require.NoError(t, f.db.RecordFoundryAISpend(ctx, a.ID, 60))
	require.NoError(t, f.db.CloseFoundryAISpend(ctx, a.ID, 65))
	assert.Equal(t, model.AISpent{Micros: 70, CountedMicros: 70}, f.sum(t))
	// A worker that lost its lease still says what it spent, and closes again.
	require.NoError(t, f.db.RecordFoundryAISpend(ctx, a.ID, 90))
	require.NoError(t, f.db.CloseFoundryAISpend(ctx, a.ID, 95))
	require.NoError(t, f.db.CloseFoundryAISpend(ctx, a.ID, 95))
	assert.Equal(t, model.AISpent{Micros: 95, CountedMicros: 95}, f.sum(t))

	for name, report := range map[string]func(context.Context, string, int64) error{
		"record": f.db.RecordFoundryAISpend, "close": f.db.CloseFoundryAISpend,
	} {
		assert.ErrorIs(t, report(ctx, id26("nobody"), 1), store.ErrNotFound, name)
	}
}

// One attempt of a subject's work holds at a time: a second opened at the same
// moment is refused, whatever let it start, while another kind of work of the
// same subject goes on beside it.
func TestFoundryAISpendOneOpenPerSubject(t *testing.T) {
	ctx := context.Background()
	f := newAIFixture(t, "one")
	tx, err := testDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	first := f.attempt("generation", 10)
	_, err = tx.Exec(`INSERT INTO foundry_ai_spend (id, workspace_id, work, subject_id, payer, hold_micros, hold_until)
VALUES (?, ?, 'question', ?, 'helix', 10, NOW(6) + INTERVAL 10 MINUTE)`, first.ID, first.WorkspaceID, first.SubjectID)
	require.NoError(t, err)
	second := make(chan error, 1)
	go func() {
		_, err := f.db.OpenFoundryAISpend(ctx, f.attempt("generation", 10), nil)
		second <- err
	}()
	// The second has read no open row, or reads none until this commits.
	time.Sleep(200 * time.Millisecond)
	require.NoError(t, tx.Commit())
	require.ErrorIs(t, <-second, store.ErrConflict)

	title := f.attempt("generation", 5)
	title.Work = model.AIWorkDraftTitle
	_, err = f.db.OpenFoundryAISpend(ctx, title, nil)
	require.NoError(t, err)
	assert.Equal(t, model.AISpent{CountedMicros: 15}, f.sum(t))
}

// Many attempts opened at once, each of its own subject, never deadlock.
func TestFoundryAISpendOpensAtOnce(t *testing.T) {
	f := newAIFixture(t, "at-once")
	errs := make([]error, 200)
	var wg sync.WaitGroup
	room := make(chan struct{}, 40)
	for n := range errs {
		a := f.attempt(fmt.Sprintf("subject-%03d-", n), 1)
		wg.Go(func() {
			room <- struct{}{}
			_, errs[n] = f.db.OpenFoundryAISpend(context.Background(), a, nil)
			<-room
		})
	}
	wg.Wait()
	require.NoError(t, errors.Join(errs...))
	assert.Equal(t, model.AISpent{CountedMicros: 200}, f.sum(t))
}

// Work on a key that isn't Helix's is recorded, holds nothing and counts
// toward nothing, whatever it costs.
func TestFoundryAISpendOnOtherKeys(t *testing.T) {
	ctx := context.Background()
	f := newAIFixture(t, "keys")
	for n, payer := range []model.AIPayer{model.AIPayerWorkspace, model.AIPayerInstall} {
		for _, ask := range []int64{0, 500} {
			a := f.attempt(fmt.Sprintf("question-%d-%d-", n, ask), ask)
			a.Payer = payer
			grant, err := f.db.OpenFoundryAISpend(ctx, a, nil)
			require.NoError(t, err)
			assert.Equal(t, ask, grant)
			require.NoError(t, f.db.RecordFoundryAISpend(ctx, a.ID, 400))
			require.NoError(t, f.db.CloseFoundryAISpend(ctx, a.ID, 500))
		}
	}
	works, err := f.db.SumFoundryAISpend(ctx, f.workspaceID, f.since)
	require.NoError(t, err)
	assert.Empty(t, works)
	var recorded int64
	require.NoError(t, testDB.QueryRow(`SELECT SUM(usd_micros) FROM foundry_ai_spend WHERE hold_micros=0`).Scan(&recorded))
	assert.Equal(t, int64(2000), recorded)
}

// A period counts the attempts that started in it, the first instant
// included, of its own workspace.
func TestFoundryAISpendSum(t *testing.T) {
	ctx := context.Background()
	f := newAIFixture(t, "sum")
	since := time.Now().Add(-48 * time.Hour).Truncate(time.Microsecond)
	for subject, at := range map[string]time.Time{"before": since.Add(-time.Microsecond), "first": since, "later": since.Add(time.Hour)} {
		_, err := testDB.Exec(`UPDATE foundry_ai_spend SET started_at=? WHERE id=?`, at, f.spent(t, subject, 10).ID)
		require.NoError(t, err)
	}
	load := f.attempt("job", 7)
	load.Work = model.AIWorkLoad
	_, err := f.db.OpenFoundryAISpend(ctx, load, nil)
	require.NoError(t, err)
	other := id26("AIW-other")
	createWorkspace(t, other)
	elsewhere := f.attempt("elsewhere", 1000)
	elsewhere.WorkspaceID = other
	_, err = f.db.OpenFoundryAISpend(ctx, elsewhere, nil)
	require.NoError(t, err)

	works, err := f.db.SumFoundryAISpend(ctx, f.workspaceID, since)
	require.NoError(t, err)
	assert.Equal(t, map[model.AIWork]model.AISpent{
		model.AIWorkQuestion: {Micros: 20, CountedMicros: 20}, model.AIWorkLoad: {CountedMicros: 7},
	}, works)
}

// What the ledger never takes, and a workspace that is gone: refused under a
// limit, recorded without one, as its money was spent all the same.
func TestFoundryAISpendRefusesBadAttempts(t *testing.T) {
	ctx := context.Background()
	f := newAIFixture(t, "bad")
	for name, edit := range map[string]func(*model.AISpend){
		"no id":                      func(a *model.AISpend) { a.ID = "" },
		"no workspace":               func(a *model.AISpend) { a.WorkspaceID = "" },
		"no subject":                 func(a *model.AISpend) { a.SubjectID = "" },
		"an unknown work":            func(a *model.AISpend) { a.Work = "lunch" },
		"an unknown payer":           func(a *model.AISpend) { a.Payer = "someone" },
		"nothing held by Helix":      func(a *model.AISpend) { a.AskMicros = 0 },
		"less than nothing":          func(a *model.AISpend) { a.AskMicros = -1 },
		"less than nothing, own key": func(a *model.AISpend) { a.AskMicros, a.Payer = -1, model.AIPayerWorkspace },
	} {
		a := f.attempt("question", 10)
		edit(&a)
		_, err := f.db.OpenFoundryAISpend(ctx, a, nil)
		assert.Error(t, err, name)
	}
	var rows int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_ai_spend`).Scan(&rows))
	assert.Zero(t, rows)

	_, err := testDB.Exec(`UPDATE workspaces SET deleted_at=NOW(6) WHERE id=?`, f.workspaceID)
	require.NoError(t, err)
	_, err = f.open(f.attempt("question", 10), 100)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = f.db.OpenFoundryAISpend(ctx, f.attempt("question", 10), nil)
	require.NoError(t, err)
}

// What was spent stays spent when what it paid for is deleted.
func TestFoundryAISpendOutlivesItsSubject(t *testing.T) {
	ctx := context.Background()
	f := newFoundryFixture(t, "AIGONE")
	ws := f.ontology.WorkspaceID
	pdf := f.uploadedAs(t, "pdf", model.FoundryMediaPDF)
	for subject, work := range map[string]model.AIWork{pdf: model.AIWorkDocumentRead, f.ontology.ID: model.AIWorkDraft} {
		a := model.AISpend{ID: id.New(), WorkspaceID: ws, SubjectID: subject, Work: work, Payer: model.AIPayerHelix, AskMicros: 1}
		_, err := f.db.OpenFoundryAISpend(ctx, a, nil)
		require.NoError(t, err)
		require.NoError(t, f.db.CloseFoundryAISpend(ctx, a.ID, 40))
	}
	require.NoError(t, f.db.DeleteFoundryDocument(ctx, ws, pdf))
	require.NoError(t, f.db.DeleteFoundryOntology(ctx, ws, f.ontology.ID, id26("FJ-AIGONE")))
	works, err := f.db.SumFoundryAISpend(ctx, ws, time.Now().Add(-time.Hour))
	require.NoError(t, err)
	assert.Equal(t, map[model.AIWork]model.AISpent{
		model.AIWorkDocumentRead: {Micros: 40, CountedMicros: 40}, model.AIWorkDraft: {Micros: 40, CountedMicros: 40},
	}, works)
}

// The sum every admission takes reads one range of one index and no row, in a
// workspace with 100,000 attempts.
func TestFoundryAISpendSumPlan(t *testing.T) {
	f := newAIFixture(t, "plan")
	_, err := testDB.Exec(`INSERT INTO foundry_ai_spend (id, workspace_id, work, subject_id, payer, hold_micros, hold_until, usd_micros, started_at)
WITH d AS (SELECT 0 n UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4
  UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9),
rows_ AS (SELECT a.n + 10*b.n + 100*c.n + 1000*e.n + 10000*g.n i FROM d a, d b, d c, d e, d g)
SELECT LPAD(i, 26, '0'), ?, IF(i % 3, 'load', 'question'), LPAD(i, 26, '0'), IF(i % 10, 'helix', 'workspace'), 0, NOW(6), 5,
  NOW(6) - INTERVAL i SECOND FROM rows_`, f.workspaceID)
	require.NoError(t, err)
	_, err = testDB.Exec(`ANALYZE TABLE foundry_ai_spend`)
	require.NoError(t, err)
	for name, since := range map[string]time.Time{"a recent start": time.Now().Add(-time.Hour), "all of it": time.Now().Add(-48 * time.Hour)} {
		var plan string
		require.NoError(t, testDB.QueryRow("EXPLAIN FORMAT=JSON "+store.FoundryAISpent, f.workspaceID, since.UTC()).Scan(&plan))
		assert.Contains(t, plan, `"key": "foundry_ai_spend_period_idx"`, name)
		assert.Contains(t, plan, `"access_type": "range"`, name)
		assert.Contains(t, plan, `"using_index": true`, name)
	}
	started := time.Now()
	works, err := f.db.SumFoundryAISpend(context.Background(), f.workspaceID, started.Add(-48*time.Hour))
	require.NoError(t, err)
	t.Logf("summed 90,000 attempts in %s", time.Since(started))
	assert.Equal(t, int64(90_000*5), works[model.AIWorkLoad].Micros+works[model.AIWorkQuestion].Micros)
}
