package findings_test

import (
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

// The detectors and the gate over the recorded answers of the fixtures (plan §14, "Go"): testdata/acme holds the
// planted Acme snapshots as the worker measured them, testdata/vc the missed-deals fund. scripts/findings-record.sh
// writes them on the box; until it has, these tests skip. The same scorers are the gates `findings-eval gates` prints.

func recordings(t *testing.T, name string) map[string]score.Recording {
	t.Helper()
	recs, err := score.LoadDir(filepath.Join("testdata", name))
	require.NoError(t, err)
	if len(recs) == 0 {
		t.Skipf("testdata/%s holds no recording: scripts/findings-record.sh writes them on the box", name)
	}
	return recs
}

// Every signal a recording makes passes the gate: the answers it was measured from are what the gate replays.
func requireGated(t *testing.T, rep score.Replay) {
	t.Helper()
	for _, o := range rep.Observed {
		require.True(t, o.Verified, "%s %s: %s: %+v", rep.Rec.Name, o.Key, o.Text, o.Verdict)
	}
}

// acmeRecordings are the recordings of an Acme path: a directory of its own for each, because a no-AI recording holds
// no decision and a model one does. A path with no recording fails: it is never skipped.
func acmeRecordings(t *testing.T, dir string) map[string]score.Recording {
	t.Helper()
	recs, err := score.LoadDir(filepath.Join("testdata", dir))
	require.NoError(t, err)
	require.NotEmpty(t, recs, "testdata/%s holds no recording: tests/stack/slots/final pull puts each task's recording in its directory", dir)
	return recs
}

// Both recordings of Acme score on every deterministic row (recall P1-P5 and P9-P13, P6, P7, P14, churn); P8 only on the
// model one, and on the no-AI one no agent finding was published at all.
func TestDetectRecordedAcme(t *testing.T) {
	for _, path := range []struct {
		dir   string
		model bool
	}{{"acme", false}, {"acme-model", true}} {
		t.Run(path.dir, func(t *testing.T) { detectRecordedAcme(t, path.dir, path.model) })
	}
}

func detectRecordedAcme(t *testing.T, dir string, model bool) {
	recs := acmeRecordings(t, dir)
	require.Contains(t, recs, "anchor")
	require.Contains(t, recs, "anchor+7d")
	require.Contains(t, recs, "anchor+7d.v2", "P6 is scored on the week read under the version that maps contacts_extra")
	planted, err := score.LoadAcmePlanted(filepath.Join("..", "..", "local", "acme", "eval"))
	require.NoError(t, err)
	plants, err := planted.Plants()
	require.NoError(t, err)
	reps := map[string]score.Replay{}
	names := []string{"anchor", "anchor+7d", "anchor+7d.v2"}
	for _, name := range names {
		rep, err := recs[name].Replay()
		require.NoError(t, err)
		requireGated(t, rep)
		reps[name] = rep
	}
	recall := map[string]bool{"P1": true, "P2": true, "P3": true, "P4": true, "P5": true, "P9": true, "P10": true, "P11": true, "P12": true, "P13": true}
	for _, snap := range names {
		results, _ := score.ScorePlants(plants, snap, reps[snap])
		for _, r := range results {
			if recall[r.ID] || r.ID == "P6" || r.ID == "P7" || r.ID == "P14" {
				require.True(t, r.OK, "%s (%s): %s", r.ID, r.Expect, r.Why)
			}
		}
	}
	t.Run("fingerprint churn across re-loads", func(t *testing.T) {
		var names []string
		for n := range recs {
			if strings.HasPrefix(n, "reload-") {
				names = append(names, n)
			}
		}
		require.NotEmpty(t, names, "no re-load recorded")
		sort.Strings(names)
		fps := func(r score.Recording) []string {
			var out []string
			for _, p := range r.Published {
				if p.Status != "dismissed" && p.Status != "stale" {
					out = append(out, p.Fingerprint)
				}
			}
			return out
		}
		all := [][]string{fps(recs["anchor+7d"])}
		for _, n := range names {
			all = append(all, fps(recs[n]))
		}
		require.LessOrEqual(t, score.Churn(all), 0.05)
	})
	var pub []score.Published
	for _, r := range recs {
		pub = append(pub, r.Published...)
	}
	require.NotEmpty(t, pub, "no published findings recorded")
	if model {
		t.Run("the published decision", func(t *testing.T) {
			for _, r := range score.ScorePublished(pub) {
				require.True(t, r.OK, "%s: %s", r.ID, r.Why)
			}
		})
		return
	}
	t.Run("no agent finding", func(t *testing.T) {
		for _, f := range pub {
			require.NotEqual(t, "agent", f.Origin, "a run with no AI provider published an agent %s: %s", f.Kind, f.Text)
		}
	})
}

// The replay scores the detectors under test, not the stack that made the recording: the findings it published, even
// one for every measure, change nothing of what the detectors make of the recorded answers.
func TestRecordedReplayIgnoresThePublishedRows(t *testing.T) {
	for _, dir := range []string{"acme", "acme-model"} {
		recs := acmeRecordings(t, dir)
		for _, name := range []string{"anchor", "anchor+7d"} {
			rec, ok := recs[name]
			require.True(t, ok, name)
			plain, err := rec.Replay()
			require.NoError(t, err)
			rec.Published = nil
			for _, m := range rec.Measures {
				rec.Published = append(rec.Published, score.Published{Kind: "insight", Family: string(m.Family), Origin: "detector", Status: "new", Identities: []string{m.Key}})
			}
			forged, err := rec.Replay()
			require.NoError(t, err)
			require.Equal(t, plain.Fingerprints, forged.Fingerprints, dir+" "+name)
			require.Len(t, forged.Observed, len(plain.Observed), dir+" "+name)
		}
	}
}

func TestDetectRecordedVC(t *testing.T) {
	recs := recordings(t, "vc")
	planted, err := score.LoadVCPlanted(filepath.Join("..", "..", "tests", "findings", "vc", "planted.json"))
	require.NoError(t, err)
	base, ok := recs["vc.noai"]
	require.True(t, ok, "vc.noai.json is the no-AI run on the base snapshot")
	rep, err := base.Replay()
	require.NoError(t, err)
	requireGated(t, rep)
	for _, c := range score.ScoreSeries(planted, rep) {
		require.True(t, c.OK, "%s: %s", c.ID, c.Why)
	}
	for name, snap := range map[string]string{"vc": "vc.sql", "vc+7d": "vc+7d.sql", "vc+14d": "vc+14d.sql"} {
		for _, path := range []string{"noai", "model"} {
			rec, ok := recs[name+"."+path]
			if !ok {
				continue
			}
			confirmed := score.Confirmed(rec.Variants)
			s := score.ScoreLeads(rec.LeadDomains(), planted.Expected(snap, confirmed...))
			require.Equal(t, 1.0, s.Precision, "%s %s: spurious %v", name, path, s.Spurious)
			require.Equal(t, 1.0, s.Recall, "%s %s: missed %v", name, path, s.Missed)
			require.Empty(t, s.Duplicates, "twins are one lead")
			require.Empty(t, score.NonLeadHits(planted, rec, confirmed...))
		}
	}
	require.True(t, score.QuoteCited(base, "eskmintsampleworks.example"), "V3 cites a Press span")
}
