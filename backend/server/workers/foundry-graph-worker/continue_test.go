package foundrygraphworker

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// storingEngine is an engine that keeps what each load holds, as the real
// one does: an Ingest writes a load's chunks in order, telling one it stored
// before as skipped, and every row it writes is an entity.
type storingEngine struct {
	chunks int
	// stopAfter fails the store once an Ingest wrote that many new chunks; 0
	// never does.
	stopAfter int
	// written counts the rows sent to the store, and entities what each load
	// holds, by chunk.
	written  int
	entities map[string]map[int]int
	requests []string
}

const rowsPerChunk = 100

func (e *storingEngine) ingest(raw string, stream agentv1.Agent_IngestServer) error {
	var req struct {
		RequestID string `json:"request_id"`
		Load      string `json:"load"`
	}
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		return err
	}
	e.requests = append(e.requests, req.RequestID)
	if e.entities == nil {
		e.entities = map[string]map[int]int{}
	}
	held := e.entities[req.Load]
	if held == nil {
		held = map[int]int{}
		e.entities[req.Load] = held
	}
	wrote := 0
	for chunk := range e.chunks {
		outcome, rows := "skipped", 0
		if held[chunk] == 0 {
			if e.stopAfter > 0 && wrote == e.stopAfter {
				return ingestEvents(stream, nil, `{"status":"store_failed","error":"the store is full"}`)
			}
			if err := writeThroughProxy(raw); err != nil {
				return status.Error(codes.Internal, err.Error())
			}
			wrote, held[chunk], e.written = wrote+1, rowsPerChunk, e.written+rowsPerChunk
			outcome, rows = "loaded", rowsPerChunk
		}
		if err := ingestEvents(stream, []string{fmt.Sprintf(
			`{"event":"chunk","report":{"mapping":"customers","pass":"create","chunk":%d,"rows":%d,"outcome":%q}}`, chunk, rows, outcome)}, ""); err != nil {
			return err
		}
	}
	return ingestEvents(stream, nil, `{"status":"done","report":`+ingestReport+`}`)
}

// A load that ran out of attempts part way is continued by another job: it
// reads the same snapshots into the same load, the engine keeps the chunks it
// stored and writes the rest, and the load ends holding what an uninterrupted
// one does.
func TestContinuedLoadWritesOnlyWhatIsLeft(t *testing.T) {
	whole := &storingEngine{chunks: 5}
	uninterrupted := newHarness(t)
	uninterrupted.agent.ingest = whole.ingest
	if outcome := uninterrupted.run(t, loadJob()); outcome.Status != model.FoundryGraphJobSucceeded {
		t.Fatalf("the uninterrupted load: %+v", outcome)
	}

	h := newHarness(t)
	h.task.cfg.MaxAttempts = 1
	eng := &storingEngine{chunks: 5, stopAfter: 2}
	h.agent.ingest = eng.ingest
	job := loadJob()
	outcome := h.run(t, job)
	if outcome.Status != model.FoundryGraphJobFailed || !outcome.Continuable || outcome.IngestDone ||
		!strings.Contains(outcome.Error, "gave up after 1 attempts") {
		t.Fatalf("the load stopped on purpose: %+v", outcome)
	}
	if eng.written != 2*rowsPerChunk {
		t.Fatalf("wrote %d rows before it stopped", eng.written)
	}

	// The tables were synced again meanwhile: the continued load still reads
	// what the first job pinned.
	h.store.tables[0].S3Key, h.store.tables[0].ChangeSeq = "ws/ws-1/connectors/conn-1/customers/s2.jsonl.gz", 8
	_, extracts := h.agent.calls()
	if len(extracts) != 0 {
		t.Fatalf("documents were sent before the tables were in: %d", len(extracts))
	}
	eng.stopAfter = 0
	next := loadJob()
	next.ID, next.Sources = "job-9", h.store.pins["job-1"]
	outcome = h.run(t, next)
	if outcome.Status != model.FoundryGraphJobSucceeded || !outcome.IngestDone || outcome.Continuable || outcome.Progress.ChunksDone != 5 {
		t.Fatalf("the continued load: %+v", outcome)
	}
	if eng.written != whole.written {
		t.Fatalf("wrote %d rows in all, an uninterrupted load writes %d: a stored chunk was written again", eng.written, whole.written)
	}
	if !reflect.DeepEqual(eng.entities, whole.entities) {
		t.Fatalf("the load holds %v, an uninterrupted one %v", eng.entities, whole.entities)
	}
	if !slices.Equal(eng.requests, []string{"job-1", "job-1"}) {
		t.Fatalf("requests %v: the engine is asked for the same load the same way", eng.requests)
	}
	ingests, extracts := h.agent.calls()
	if gjson(t, ingests[0], "sources") == "" || !sameSources(t, ingests[0], ingests[1]) {
		t.Fatalf("sources differ:\n%s\n%s", gjson(t, ingests[0], "sources"), gjson(t, ingests[1], "sources"))
	}
	_, whole1 := uninterrupted.agent.calls()
	if len(extracts) != 1 || !slices.Equal(documentIDs(t, extracts[0]), documentIDs(t, whole1[0])) {
		t.Fatalf("the continued load reads %d extracts", len(extracts))
	}
	if !slices.Equal(slices.Sorted(maps.Keys(h.store.extractions)), slices.Sorted(maps.Keys(uninterrupted.store.extractions))) {
		t.Fatalf("documents recorded: %v", h.store.extractions)
	}
}

// sameSources reports two Ingests that name the same tables at the same
// content, wherever each attempt staged them.
func sameSources(t *testing.T, a, b string) bool {
	t.Helper()
	read := func(raw string) (out []map[string]any) {
		if err := json.Unmarshal([]byte(gjson(t, raw, "sources")), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	return reflect.DeepEqual(read(a), read(b))
}

func documentIDs(t *testing.T, raw string) (ids []string) {
	t.Helper()
	for _, d := range decodeExtract(t, raw).Documents {
		ids = append(ids, d.DocID)
	}
	slices.Sort(ids)
	return ids
}

// Which failures leave a load another job may go on with.
func TestLoadFailureContinuable(t *testing.T) {
	ingestResult := func(result string) func(*harness) {
		return func(h *harness) {
			h.agent.ingest = func(_ string, stream agentv1.Agent_IngestServer) error { return ingestEvents(stream, nil, result) }
		}
	}
	extractCode := func(code codes.Code) func(*harness) {
		return func(h *harness) {
			h.agent.extract = func(string, agentv1.Agent_ExtractServer) error { return status.Error(code, "refused") }
		}
	}
	for name, tc := range map[string]struct {
		setup       func(*harness)
		job         func(*model.FoundryGraphJob)
		continuable bool
	}{
		"the store refused a write until the attempts ran out": {ingestResult(`{"status":"store_failed","error":"no"}`), nil, true},
		"the agent dropped every call": {func(h *harness) {
			h.agent.ingest = func(string, agentv1.Agent_IngestServer) error { return status.Error(codes.Unavailable, "gone") }
		}, nil, true},
		"every attempt killed its worker": {func(*harness) {}, func(j *model.FoundryGraphJob) { j.Attempts = 9 }, true},
		"indexes still building": {ingestResult(`{"status":"indexes_pending","label":"Customer"}`), func(j *model.FoundryGraphJob) {
			since := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC).Add(-indexWait - time.Minute)
			j.IndexesPendingSince = &since
		}, true},
		"no document could be read": {func(h *harness) {
			h.agent.extract = extractModelFailing(h, "quota", "doc-a", "doc-b", "doc-c", "doc-d")
		}, nil, true},
		"models the agent can't run":          {extractCode(codes.FailedPrecondition), nil, true},
		"an agent of another contract":        {func(h *harness) { h.agent.info.ContractVersion = "0.0.1" }, nil, true},
		"mappings that don't fit":             {ingestResult(`{"status":"invalid_mappings","errors":["customers: no column email"]}`), nil, false},
		"tables synced again mid-load":        {ingestResult(`{"status":"sources_changed","streams":[]}`), nil, false},
		"a load of another version":           {ingestResult(`{"status":"load_mismatch","stored_version":"foundry-v2"}`), nil, false},
		"a load being deleted":                {ingestResult(`{"status":"load_unknown"}`), nil, false},
		"a request the agent refuses":         {extractCode(codes.InvalidArgument), nil, false},
		"a version that is no ontology draft": {func(h *harness) { h.store.version.Format = "foundry_v1" }, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			tc.setup(h)
			job := loadJob()
			job.Attempts = h.task.cfg.MaxAttempts
			if tc.job != nil {
				tc.job(job)
			}
			began := h.task.now().Add(-time.Hour)
			job.StartedAt = &began
			outcome := h.run(t, job)
			if outcome.Status != model.FoundryGraphJobFailed || outcome.RetryAt != nil || outcome.Continuable != tc.continuable {
				t.Fatalf("outcome = %+v, want failed, continuable %t", outcome, tc.continuable)
			}
		})
	}
	// Neither a retry nor a budget stop is a failure to continue from.
	for name, setup := range map[string]func(*harness){
		"a retry": ingestResult(`{"status":"store_failed","error":"no"}`),
		"a stopping worker": func(h *harness) {
			h.agent.ingest = func(string, agentv1.Agent_IngestServer) error { return status.Error(codes.Unavailable, "gone") }
		},
		"a success": func(*harness) {},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			setup(h)
			if outcome := h.run(t, loadJob()); outcome.Continuable {
				t.Fatalf("outcome = %+v", outcome)
			}
		})
	}
}
