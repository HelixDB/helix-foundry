package foundrysyncworker

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/store"
)

// auditSweeps records the audit sweep's calls to the store and answers each
// with deleted rows and an error.
type auditSweeps struct {
	calls []auditSweepCall
	// swept and purged are what each call deletes; sweepErr and purgeErr
	// fail them after that.
	swept, purged      int
	sweepErr, purgeErr error
}

type auditSweepCall struct {
	call   string
	before time.Time
	limit  int
}

func (a *auditSweeps) SweepFoundryAuditEvents(_ context.Context, before time.Time, perWorkspace int) (int, error) {
	a.calls = append(a.calls, auditSweepCall{call: "sweep", before: before, limit: perWorkspace})
	return a.swept, a.sweepErr
}

func (a *auditSweeps) PurgeDeletedWorkspacesAudit(_ context.Context, batch int) (int, error) {
	a.calls = append(a.calls, auditSweepCall{call: "purge", limit: batch})
	return a.purged, a.purgeErr
}

// sweptBy is helix_foundry_audit_swept_total's count for reason.
func sweptBy(reason auditSweepReason) float64 {
	return testutil.ToFloat64(auditSwept.WithLabelValues(string(reason)))
}

// The sweep deletes what is older than the retention and then a deleted
// workspace's every event, a bounded number of each workspace's a tick; at
// a retention of 0 it only purges; it counts what a failing call deleted
// before it failed, and one failure keeps neither from running.
func TestSweepAudit(t *testing.T) {
	const year = 8760 * time.Hour
	for _, tc := range []struct {
		name      string
		retention time.Duration
		sweeps    auditSweeps
		want      []auditSweepCall
		retained  float64 // swept for retention
		purged    float64 // swept for a deleted workspace
	}{
		{name: "a year", retention: year, sweeps: auditSweeps{swept: 7, purged: 3},
			want:     []auditSweepCall{{"sweep", now.Add(-year), auditSweepPerWorkspace}, {"purge", time.Time{}, auditSweepPerWorkspace}},
			retained: 7, purged: 3},
		{name: "for ever", retention: 0, sweeps: auditSweeps{swept: 7, purged: 2},
			want:   []auditSweepCall{{"purge", time.Time{}, auditSweepPerWorkspace}},
			purged: 2},
		{name: "the sweep fails part way", retention: year,
			sweeps:   auditSweeps{swept: 4, sweepErr: errors.New("down"), purged: 1},
			want:     []auditSweepCall{{"sweep", now.Add(-year), auditSweepPerWorkspace}, {"purge", time.Time{}, auditSweepPerWorkspace}},
			retained: 4, purged: 1},
		{name: "the purge fails part way", retention: year,
			sweeps: auditSweeps{swept: 0, purged: 5, purgeErr: errors.New("down")},
			want:   []auditSweepCall{{"sweep", now.Add(-year), auditSweepPerWorkspace}, {"purge", time.Time{}, auditSweepPerWorkspace}},
			purged: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := newTask(newQueue(), nil)
			sweeps := tc.sweeps
			task.audit, task.auditRetention = &sweeps, tc.retention
			retained, purged := sweptBy(auditSweptRetention), sweptBy(auditSweptWorkspaceDeleted)
			task.sweepAudit(context.Background())
			if !slices.Equal(sweeps.calls, tc.want) {
				t.Fatalf("calls = %+v, want %+v", sweeps.calls, tc.want)
			}
			if got := sweptBy(auditSweptRetention) - retained; got != tc.retained {
				t.Fatalf("swept for retention = %v, want %v", got, tc.retained)
			}
			if got := sweptBy(auditSweptWorkspaceDeleted) - purged; got != tc.purged {
				t.Fatalf("swept for a deleted workspace = %v, want %v", got, tc.purged)
			}
		})
	}
}

// A worker built from its configuration sweeps its store with the
// configured retention.
func TestNewSweepsTheAuditLog(t *testing.T) {
	cfg := config.Defaults()
	db := store.Unimplemented{}
	task, err := New(Deps{Cfg: &cfg, DB: db})
	if err != nil {
		t.Fatal(err)
	}
	if task.audit != auditSweeper(db) || task.auditRetention != cfg.Foundry.Audit.Retention || task.auditRetention == 0 {
		t.Fatalf("audit = %T, retention %s", task.audit, task.auditRetention)
	}
}
