package model

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewFoundryReload(t *testing.T) {
	r, err := NewFoundryReload([]string{"usage", "billing"}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"billing", "usage"}, r.Subgraphs(), "sorted")
	from, remap := r.RemapFrom()
	assert.False(t, remap)
	assert.Empty(t, from)
	assert.True(t, r.Covers("billing"))
	assert.True(t, r.Covers("usage"))
	assert.False(t, r.Covers("core"))

	got := r.Subgraphs()
	got[0] = "changed"
	assert.Equal(t, []string{"billing", "usage"}, r.Subgraphs(), "a caller's copy changes nothing")

	sixteen := make([]string, MaxSubgraphs)
	for i := range sixteen {
		sixteen[i] = "s" + strings.Repeat("a", i+1)
	}
	_, err = NewFoundryReload(sixteen, nil)
	require.NoError(t, err, "as many as a version declares")

	for name, names := range map[string][]string{
		"none":      nil,
		"empty":     {},
		"too many":  append(slices16(sixteen), "zz"),
		"repeated":  {"billing", "billing"},
		"invalid":   {"Billing!"},
		"blank":     {""},
		"one wrong": {"billing", "-x"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewFoundryReload(names, nil)
			assert.ErrorIs(t, err, ErrFoundryReloadSubgraphs)
			assert.EqualError(t, err, "subgraphs: name 1 to 16 different subgraphs")
		})
	}

	v := "01JVERSION0000000000000000"
	remapped, err := NewFoundryReload([]string{"billing"}, &v)
	require.NoError(t, err)
	v = "changed"
	from, remap = remapped.RemapFrom()
	assert.True(t, remap)
	assert.Equal(t, "01JVERSION0000000000000000", from, "the reload keeps its own copy")
	_, err = NewFoundryReload([]string{"billing"}, ptrTo(""))
	assert.Error(t, err, "a remap names its version")

	same, err := NewFoundryReload([]string{"billing"}, ptrTo("01JVERSION0000000000000000"))
	require.NoError(t, err)
	plain, err := NewFoundryReload([]string{"billing"}, nil)
	require.NoError(t, err)
	assert.True(t, remapped.Equal(same))
	assert.False(t, remapped.Equal(plain), "a remap is another reload than a reload in place")
	assert.False(t, plain.Equal(r), "another selection")
	assert.True(t, plain.Equal(plain))
}

func slices16(s []string) []string { return append([]string(nil), s...) }

func ptrTo[T any](v T) *T { return &v }

func TestFoundryReloadRefusalWords(t *testing.T) {
	for _, c := range []struct {
		got     *FoundryReloadRefusal
		invalid bool
		words   string
	}{
		{FoundryReloadTokenReused, true, "client_token was already used for another job"},
		{FoundryReloadNotCurrent, false, "only the current load can be reloaded; make this load current first"},
		{FoundryReloadNotServable(FoundryLoadWriting), false,
			"this load is being written; a subgraph can be reloaded only into a ready or partial load"},
		{FoundryReloadNotServable(FoundryLoadFailed), false,
			"this load is failed; a subgraph can be reloaded only into a ready or partial load"},
		{FoundryReloadNoPositions, false, "this load was written before Helix recorded its tables' snapshots; " +
			"load it again in full once, then reload its subgraphs"},
		{FoundryReloadWhole(8), false, "v8 declares no subgraphs; load it again in full"},
		{FoundryReloadFromWhole(7, 8), false, "the current load's v7 declares no subgraphs; load v8 in full"},
		{FoundryReloadUnknown(8, "x"), true, "v8 declares no subgraph `x`"},
		{FoundryReloadEnriches(8), false, "v8 enriches people, which only a full load applies; load it again in full"},
		{FoundryReloadNotCurrentVersion(9), false, "only the ontology's current version, v9, can be reloaded into its current load"},
		{FoundryReloadHealing, false, "a suggested link is being added to this load; reload once it ends, or load it again in full"},
		{FoundryReloadNeverSynced("Stripe / invoices", "billing"), false,
			"Stripe / invoices has no synced data yet; sync it, then reload `billing`"},
		{FoundryReloadPinMissing("Segment / eventsT", "usage"), false,
			"the load holds no snapshot of Segment / eventsT, which `usage` reads; load it again in full"},
		{FoundryReloadPinMissing("Segment / eventsT", ""), false, "the load holds no snapshot of Segment / eventsT; load it again in full"},
		{FoundryReloadFileGone("the file \"a.csv\" is gone", "billing"), false, "the file \"a.csv\" is gone (subgraph `billing`)"},
		{FoundryReloadFileGone("the file \"a.csv\" is gone", ""), false, "the file \"a.csv\" is gone"},
		{FoundryReloadNotGenerated(8), false, "v8 maps a table its generation doesn't name; load it in full"},
	} {
		assert.Equal(t, c.words, c.got.Message)
		assert.Equal(t, c.words, c.got.Error())
		assert.Equal(t, c.invalid, c.got.Invalid, c.words)
	}
}

func TestReportUnsettled(t *testing.T) {
	assert.Equal(t, uint64(3), ReportUnsettled(json.RawMessage(`{"ingest": {"status": "done", "settled": {"unsettled": 3}}}`)))
	assert.Zero(t, ReportUnsettled(nil))
	assert.Zero(t, ReportUnsettled(json.RawMessage(`{"ingest": {"status": "done"}}`)), "an engine before 4.50.0")
	assert.Zero(t, ReportUnsettled(json.RawMessage(`not json`)))
	assert.Zero(t, ReportUnsettled(json.RawMessage(`{"ingest": {"settled": {"unsettled": "many"}}}`)))
}

func TestFoundryReloadRefreshToken(t *testing.T) {
	token := FoundryReloadRefreshToken("01JRELOAD")
	assert.Equal(t, "reload-refresh:01JRELOAD", token)
	job, ok := FoundryReloadOfRefresh(token)
	assert.True(t, ok)
	assert.Equal(t, "01JRELOAD", job)
	_, ok = FoundryReloadOfRefresh("refresh:01JRELOAD")
	assert.False(t, ok)
}

// statusFixture is a load whose version declares billing (invoicesT and
// customersT, the set general), core (customersT) and usage (eventsT, every
// set), as the status rows read them.
type statusFixture struct {
	reads FoundryReloadReads
	facts FoundryLoadSubgraphFacts
}

var (
	invoicesT  = FoundryTableRef{ConnectorID: "stripe", Table: "invoices"}
	customersT = FoundryTableRef{ConnectorID: "stripe", Table: "customers"}
	eventsT    = FoundryTableRef{ConnectorID: "segment", Table: "events"}
	t0         = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
)

func newStatusFixture() statusFixture {
	loadFinished := t0
	load := &FoundryLoad{ID: "load", VersionID: "v", Status: FoundryLoadReady, FinishedAt: &loadFinished}
	pin := func(ref FoundryTableRef, key string) FoundryLoadSource {
		return FoundryLoadSource{ConnectorID: ref.ConnectorID, Table: ref.Table, S3Key: key, ChangeSeq: 1}
	}
	return statusFixture{
		reads: FoundryReloadReads{VersionID: "v", Subgraphs: []FoundrySubgraphReads{
			{Name: "billing", Tables: []FoundryTableRef{customersT, invoicesT}, Sets: []string{"general"}, SharedWith: []string{"core"}},
			{Name: "core", Tables: []FoundryTableRef{customersT}, SharedWith: []string{"billing"}},
			{Name: "usage", Tables: []FoundryTableRef{eventsT}, AllSets: true},
		}},
		facts: FoundryLoadSubgraphFacts{
			Load:      load,
			Whole:     ended("load", FoundryGraphJobLoad, FoundryGraphJobSucceeded, t0),
			Pins:      map[FoundryTableRef]FoundryLoadSource{invoicesT: pin(invoicesT, "a"), customersT: pin(customersT, "a"), eventsT: pin(eventsT, "a")},
			Newest:    map[FoundryTableRef]FoundryLoadSource{invoicesT: pin(invoicesT, "a"), customersT: pin(customersT, "a"), eventsT: pin(eventsT, "a")},
			Waiting:   map[string]int{},
			Refreshes: map[string]string{},
			Positions: true,
		},
	}
}

func ended(id string, kind FoundryGraphJobKind, status FoundryGraphJobStatus, finished time.Time, subgraphs ...string) *FoundryGraphJob {
	job := &FoundryGraphJob{ID: id, LoadID: "load", Kind: kind, Status: status, FinishedAt: &finished, CreatedAt: finished.Add(-time.Minute)}
	if status == FoundryGraphJobFailed {
		job.Error = ptrTo("it failed")
	}
	if kind == FoundryGraphJobReload {
		r, err := NewFoundryReload(subgraphs, nil)
		if err != nil {
			panic(err)
		}
		job.Reload = &r
	}
	return job
}

func (f statusFixture) rows() map[string]FoundryLoadSubgraph {
	out := map[string]FoundryLoadSubgraph{}
	for _, row := range SubgraphStatuses(f.reads, f.facts) {
		out[row.Name] = row
	}
	return out
}

func TestSubgraphStatuses(t *testing.T) {
	t.Run("a load in full covers every subgraph", func(t *testing.T) {
		f := newStatusFixture()
		rows := SubgraphStatuses(f.reads, f.facts)
		require.Len(t, rows, 3)
		assert.Equal(t, []string{"billing", "core", "usage"}, []string{rows[0].Name, rows[1].Name, rows[2].Name}, "in reads' order")
		for _, row := range rows {
			assert.Equal(t, SubgraphReady{JobID: "load", Kind: FoundryGraphJobLoad, LoadedAt: t0}, row.Status, row.Name)
			assert.Nil(t, row.Blocked)
			assert.Zero(t, row.TablesBehind)
		}
		assert.Equal(t, 2, rows[0].Tables)
		assert.Equal(t, []string{"core"}, rows[0].SharedWith)
	})
	t.Run("counts tables behind their newest snapshot", func(t *testing.T) {
		f := newStatusFixture()
		f.facts.Newest[customersT] = FoundryLoadSource{ConnectorID: "stripe", Table: "customers", S3Key: "b", ChangeSeq: 2}
		f.facts.Newest[eventsT] = FoundryLoadSource{ConnectorID: "segment", Table: "events", S3Key: "a", ChangeSeq: 2}
		delete(f.facts.Newest, invoicesT) // never synced since: not behind
		rows := f.rows()
		assert.Equal(t, 1, rows["billing"].TablesBehind)
		assert.Equal(t, 1, rows["core"].TablesBehind, "a shared table is behind for both")
		assert.Equal(t, 1, rows["usage"].TablesBehind, "a change to the same key")
	})
	t.Run("a live reload covers its selection; a live load covers all", func(t *testing.T) {
		f := newStatusFixture()
		live := ended("reload", FoundryGraphJobReload, FoundryGraphJobRunning, t0, "billing")
		live.FinishedAt = nil
		f.facts.Live, f.facts.Reloads = live, []*FoundryGraphJob{live}
		rows := f.rows()
		assert.Equal(t, SubgraphReloading{JobID: "reload", Kind: FoundryGraphJobReload}, rows["billing"].Status)
		assert.IsType(t, SubgraphReady{}, rows["core"].Status)
		f.facts.Live = &FoundryGraphJob{ID: "apply", LoadID: "load", Kind: FoundryGraphJobApply, Status: FoundryGraphJobQueued}
		f.facts.Reloads = nil
		for name, row := range f.rows() {
			assert.Equal(t, SubgraphReloading{JobID: "apply", Kind: FoundryGraphJobApply}, row.Status, name)
		}
		f.facts.Live = &FoundryGraphJob{ID: "other", LoadID: "refresh", Kind: FoundryGraphJobLoad, Status: FoundryGraphJobQueued}
		assert.IsType(t, SubgraphReady{}, f.rows()["billing"].Status, "another load's job covers none of this one's")
		f.facts.Live = &FoundryGraphJob{ID: "x", LoadID: "load", Kind: FoundryGraphJobExtract, Status: FoundryGraphJobRunning}
		assert.IsType(t, SubgraphReady{}, f.rows()["billing"].Status, "an extract covers no subgraph")
	})
	t.Run("a reload newer than the load in full speaks for its selection", func(t *testing.T) {
		f := newStatusFixture()
		later := t0.Add(time.Hour)
		f.facts.Reloads = []*FoundryGraphJob{
			ended("r2", FoundryGraphJobReload, FoundryGraphJobCancelled, later.Add(time.Hour), "core"),
			ended("r1", FoundryGraphJobReload, FoundryGraphJobSucceeded, later, "billing", "core"),
		}
		rows := f.rows()
		assert.Equal(t, SubgraphReady{JobID: "r1", Kind: FoundryGraphJobReload, LoadedAt: later}, rows["billing"].Status)
		assert.Equal(t, SubgraphReady{JobID: "r1", Kind: FoundryGraphJobReload, LoadedAt: later}, rows["core"].Status,
			"a cancelled reload covers nothing")
		assert.Equal(t, SubgraphReady{JobID: "load", Kind: FoundryGraphJobLoad, LoadedAt: t0}, rows["usage"].Status)
	})
	t.Run("a load in full newer than a reload speaks for all", func(t *testing.T) {
		// The store lists only reloads created after the newest job in full.
		f := newStatusFixture()
		f.facts.Whole = ended("apply", FoundryGraphJobApply, FoundryGraphJobSucceeded, t0.Add(2*time.Hour))
		for _, row := range f.rows() {
			assert.Equal(t, SubgraphReady{JobID: "apply", Kind: FoundryGraphJobApply, LoadedAt: t0.Add(2 * time.Hour)}, row.Status)
		}
		f.facts.Whole = ended("apply", FoundryGraphJobApply, FoundryGraphJobFailed, t0.Add(2*time.Hour))
		for _, row := range f.rows() {
			assert.IsType(t, SubgraphFailed{}, row.Status, "a failed apply fails every subgraph")
		}
	})
	t.Run("a failed reload, with the full load it queued", func(t *testing.T) {
		f := newStatusFixture()
		f.facts.Reloads = []*FoundryGraphJob{ended("r1", FoundryGraphJobReload, FoundryGraphJobFailed, t0.Add(time.Hour), "billing")}
		f.facts.Refreshes["r1"] = "refresh-load"
		rows := f.rows()
		assert.Equal(t, SubgraphFailed{JobID: "r1", Kind: FoundryGraphJobReload, EndedAt: t0.Add(time.Hour), Error: "it failed",
			RefreshLoadID: ptrTo("refresh-load")}, rows["billing"].Status)
		assert.IsType(t, SubgraphReady{}, rows["core"].Status)
		delete(f.facts.Refreshes, "r1")
		assert.Nil(t, f.rows()["billing"].Status.(SubgraphFailed).RefreshLoadID, "an untouched reload queued none")
	})
	t.Run("waiting documents make a subgraph partial until read", func(t *testing.T) {
		f := newStatusFixture()
		f.facts.Reloads = []*FoundryGraphJob{ended("r1", FoundryGraphJobReload, FoundryGraphJobBudgetExhausted, t0.Add(time.Hour), "billing")}
		f.facts.Waiting = map[string]int{"general": 2, "other": 3}
		rows := f.rows()
		assert.Equal(t, SubgraphPartial{JobID: "r1", Kind: FoundryGraphJobReload, LoadedAt: t0.Add(time.Hour), Waiting: 2}, rows["billing"].Status)
		assert.Equal(t, 2, rows["billing"].DocumentsWaiting)
		assert.IsType(t, SubgraphReady{}, rows["core"].Status, "core's routes read no set")
		assert.Equal(t, SubgraphPartial{JobID: "load", Kind: FoundryGraphJobLoad, LoadedAt: t0, Waiting: 5}, rows["usage"].Status,
			"a route of every set waits for them all")
		// An extract reads them later: the same reload now reads ready.
		f.facts.Waiting = map[string]int{}
		assert.Equal(t, SubgraphReady{JobID: "r1", Kind: FoundryGraphJobReload, LoadedAt: t0.Add(time.Hour)}, f.rows()["billing"].Status)
	})
	t.Run("says why Reload can't run", func(t *testing.T) {
		f := newStatusFixture()
		f.reads.Blocked = "v8 enriches people, which only a full load applies; load it again in full"
		f.facts.Positions = false
		assert.Equal(t, f.reads.Blocked, *f.rows()["billing"].Blocked, "the version's reason first")
		f.reads.Blocked = ""
		assert.Equal(t, FoundryReloadNoPositions.Message, *f.rows()["core"].Blocked)
		f.facts.Positions = true
		f.facts.Load.Status = FoundryLoadFailed
		assert.Equal(t, FoundryReloadNotServable(FoundryLoadFailed).Message, *f.rows()["usage"].Blocked)
	})
	t.Run("a load whose jobs are gone reads as its row says", func(t *testing.T) {
		f := newStatusFixture()
		f.facts.Whole = nil
		f.facts.Load.Status = FoundryLoadPartial
		assert.Equal(t, SubgraphReady{JobID: "load", Kind: FoundryGraphJobLoad, LoadedAt: t0}, f.rows()["core"].Status)
	})
	t.Run("reads unsettled rows from the covering job's report", func(t *testing.T) {
		f := newStatusFixture()
		r := ended("r1", FoundryGraphJobReload, FoundryGraphJobSucceeded, t0.Add(time.Hour), "billing")
		r.Report = json.RawMessage(`{"ingest": {"settled": {"unsettled": 4}}}`)
		f.facts.Reloads = []*FoundryGraphJob{r}
		rows := f.rows()
		assert.Equal(t, uint64(4), rows["billing"].Unsettled)
		assert.Zero(t, rows["core"].Unsettled)
	})
	t.Run("a version with no subgraphs has no rows", func(t *testing.T) {
		f := newStatusFixture()
		f.reads.Subgraphs = nil
		assert.Empty(t, SubgraphStatuses(f.reads, f.facts))
	})
}

func TestFoundryResendRemapIsSentByExtractsOnly(t *testing.T) {
	assert.Contains(t, FoundryResendKnown, FoundryResendRemap)
	assert.Equal(t, []FoundryResendReason{FoundryResendRemap}, FoundryResendExtracted)
	assert.NotContains(t, FoundryResendFailEnds, FoundryResendRemap)
	assert.NotContains(t, FoundryResendDocuments, FoundryResendRemap)
}
