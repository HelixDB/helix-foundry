package foundryread

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/helixgateway"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/sample"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

func inLane(lane foundryreadv1.ReadLane, workspace, ontology string) *foundryreadv1.ReadRequest {
	req := request(workspace, ontology)
	req.Lane = lane
	return req
}

const (
	background = foundryreadv1.ReadLane_READ_LANE_BACKGROUND
	admit      = foundryreadv1.ReadLane_READ_LANE_ADMIT
)

// A background read is Foundry's own work: it gets its own budget and
// timeout, and its queries go to Helix as background ones.
func TestReadBackgroundLane(t *testing.T) {
	ctx := context.Background()

	t.Run("sends its budget, timeout and priority", func(t *testing.T) {
		h := newHarness(t)
		before := testutil.ToFloat64(helixRequests.WithLabelValues("background"))
		if _, err := h.reader.Read(ctx, inLane(background, "ws-1", "ont-1")); err != nil {
			t.Fatal(err)
		}
		requests, statuses := h.agent.calls()
		got := requests[0]
		if got.Budget != ontologyagent.BackgroundReadBudget || got.Budget.WallMS != 120_000 || got.Budget.ScanEntities != 100_000 ||
			got.Budget.HelixRequests != 2_000 || got.Helix.TimeoutSecs != 30 {
			t.Fatalf("budget %+v, timeout %d", got.Budget, got.Helix.TimeoutSecs)
		}
		if statuses[0] != [2]int{http.StatusOK, http.StatusForbidden} {
			t.Fatalf("proxy answered read %d, write %d", statuses[0][0], statuses[0][1])
		}
		if h.gateway.priorities[0] != helixgateway.Background {
			t.Fatalf("priority = %v", h.gateway.priorities)
		}
		if n := testutil.ToFloat64(helixRequests.WithLabelValues("background")) - before; n != 1 {
			t.Fatalf("background requests counted: %v", n)
		}
	})

	t.Run("interactive reads go as a person's, with the default budget", func(t *testing.T) {
		h := newHarness(t)
		before := testutil.ToFloat64(helixRequests.WithLabelValues("interactive"))
		for _, lane := range []foundryreadv1.ReadLane{foundryreadv1.ReadLane_READ_LANE_UNSPECIFIED, foundryreadv1.ReadLane_READ_LANE_INTERACTIVE} {
			if _, err := h.reader.Read(ctx, inLane(lane, "ws-1", "ont-1")); err != nil {
				t.Fatal(err)
			}
		}
		requests, _ := h.agent.calls()
		for _, r := range requests {
			if r.Budget != ontologyagent.DefaultReadBudget || r.Budget.HelixRequests != 0 {
				t.Fatalf("budget %+v", r.Budget)
			}
		}
		if h.gateway.priorities[0] != helixgateway.Interactive || h.gateway.priorities[1] != helixgateway.Interactive {
			t.Fatalf("priorities = %v", h.gateway.priorities)
		}
		if n := testutil.ToFloat64(helixRequests.WithLabelValues("interactive")) - before; n != 2 {
			t.Fatalf("interactive requests counted: %v", n)
		}
	})

	// A background read the gateway rate limits waits for Retry-After and goes
	// again within its call, where an interactive one would give up.
	t.Run("sends a rate limited query again after Retry-After", func(t *testing.T) {
		h := newHarness(t)
		h.gateway.answers = []helixgateway.Response{{
			StatusCode: 429, ContentType: "application/json", Body: []byte(`{"error":"rate_limited"}`), RetryAfter: 50 * time.Millisecond,
		}}
		if _, err := h.reader.Read(ctx, inLane(background, "ws-1", "ont-1")); err != nil {
			t.Fatal(err)
		}
		_, statuses := h.agent.calls()
		if statuses[0][0] != http.StatusOK || len(h.gateway.priorities) != 2 {
			t.Fatalf("read answered %d after %d queries", statuses[0][0], len(h.gateway.priorities))
		}
	})

	t.Run("relays a starting database's refusal", func(t *testing.T) {
		for _, lane := range []foundryreadv1.ReadLane{foundryreadv1.ReadLane_READ_LANE_INTERACTIVE, background} {
			h := newHarness(t)
			h.gateway.answers = []helixgateway.Response{{
				StatusCode: 503, ContentType: "application/json", Body: []byte(`{"error":"rate_limit_unavailable"}`),
			}}
			if _, err := h.reader.Read(ctx, inLane(lane, "ws-1", "ont-1")); err != nil {
				t.Fatal(err)
			}
			if _, statuses := h.agent.calls(); statuses[0][0] != http.StatusServiceUnavailable {
				t.Fatalf("lane %v: the agent was answered %d, not the gateway's 503", lane, statuses[0][0])
			}
		}
	})

	// The lanes share no slots: a workspace whose interactive slots are all
	// taken still reads in the background, and the background lane has one.
	t.Run("takes no interactive slot and has one of its own", func(t *testing.T) {
		h := newHarness(t)
		for range MaxReadsPerWorkspace {
			if _, ok := h.interactive().slots.acquire("ws-1"); !ok {
				t.Fatal("no slot")
			}
		}
		if _, err := h.reader.Read(ctx, request("ws-1", "ont-1")); status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("an interactive read with full slots: %v", err)
		}
		h.agent.hold, h.agent.entered = make(chan struct{}), make(chan struct{}, 2)
		done := make(chan error, 1)
		go func() {
			_, err := h.reader.Read(ctx, inLane(background, "ws-1", "ont-1"))
			done <- err
		}()
		<-h.agent.entered
		if _, err := h.reader.Read(ctx, inLane(background, "ws-1", "ont-1")); status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("a second background read of the workspace: %v", err)
		}
		close(h.agent.hold)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})

	// The pod's two permits are shared by every workspace's background reads;
	// a third waits for one, up to BackgroundPermitWait, then is turned away
	// (the findings worker's Contended). Neither a wait that ends nor one
	// cancelled keeps a permit.
	t.Run("waits for a pod permit, then gives up, leaking none", func(t *testing.T) {
		h := newHarness(t)
		h.store.ontologies["ont-3"] = &model.FoundryOntology{ID: "ont-3", WorkspaceID: "ws-3", TenantID: "tenant-3"}
		h.store.tenants["tenant-3"] = &ports.Database{TenantID: "tenant-3", WorkspaceID: "ws-3"}
		h.agent.hold, h.agent.entered = make(chan struct{}), make(chan struct{}, MaxBackgroundReads+2)
		l := h.reader.lanes[background]
		l.permitWait = 80 * time.Millisecond
		errs := make(chan error, 3)
		for _, w := range [][2]string{{"ws-1", "ont-1"}, {"ws-2", "ont-2"}} {
			go func() {
				_, err := h.reader.Read(ctx, inLane(background, w[0], w[1]))
				errs <- err
			}()
		}
		for range MaxBackgroundReads {
			<-h.agent.entered
		}
		start := time.Now()
		if _, err := h.reader.Read(ctx, inLane(background, "ws-3", "ont-3")); status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("a third background read: %v", err)
		}
		if took := time.Since(start); took < 70*time.Millisecond {
			t.Fatalf("gave up after %s, before the permit wait", took)
		}

		cancelled, cancel := context.WithCancel(ctx)
		l.permitWait = time.Minute
		go func() { time.Sleep(30 * time.Millisecond); cancel() }()
		if _, err := h.reader.Read(cancelled, inLane(background, "ws-3", "ont-3")); status.Code(err) != codes.Canceled {
			t.Fatalf("a cancelled wait: %v", err)
		}
		if len(l.permits) != MaxBackgroundReads {
			t.Fatalf("%d permits held, want only the two reads'", len(l.permits))
		}

		// A permit freed while it waits goes to the waiting read.
		go func() {
			_, err := h.reader.Read(ctx, inLane(background, "ws-3", "ont-3"))
			errs <- err
		}()
		time.Sleep(30 * time.Millisecond)
		close(h.agent.hold)
		for range 3 {
			if err := <-errs; err != nil {
				t.Fatalf("a held read: %v", err)
			}
		}
		h.noneHeld(t)
	})

	// An interactive read is not held by the background permits.
	t.Run("leaves interactive reads their own", func(t *testing.T) {
		h := newHarness(t)
		l := h.reader.lanes[background]
		for range MaxBackgroundReads {
			l.permits <- struct{}{}
		}
		l.permitWait = 0
		if _, err := h.reader.Read(ctx, request("ws-1", "ont-1")); err != nil {
			t.Fatalf("an interactive read with every background permit taken: %v", err)
		}
		if _, err := h.reader.Read(ctx, inLane(background, "ws-1", "ont-1")); status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("a background read with none: %v", err)
		}
	})

	t.Run("refuses a lane it doesn't know", func(t *testing.T) {
		h := newHarness(t)
		req := request("ws-1", "ont-1")
		req.Lane = 99
		if _, err := h.reader.Read(ctx, req); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("err = %v", err)
		}
	})
}

// The admit lane answers whether a viewer would get the same answer, without
// reading Helix: admit items only, its own slots and permits, 2 s of budget.
func TestReadAdmitLane(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func(kinds []string) func() { return func() { ontologyagent.ReadKinds = kinds } }(slices.Clone(ontologyagent.ReadKinds)))
	ontologyagent.ReadKinds = append(ontologyagent.ReadKinds, "admit")
	admitRequest := func() *foundryreadv1.ReadRequest {
		req := inLane(admit, "ws-1", "ont-1")
		req.ReadsJson = `[{"admit":{"reads":[]}}]`
		return req
	}

	t.Run("sends no Helix request and 2 s of wall time", func(t *testing.T) {
		h := newHarness(t)
		if _, err := h.reader.Read(ctx, admitRequest()); err != nil {
			t.Fatal(err)
		}
		requests, statuses := h.agent.calls()
		if requests[0].Budget.WallMS != 2_000 || requests[0].Budget.HelixRequests != 0 {
			t.Fatalf("budget %+v", requests[0].Budget)
		}
		// Whatever the agent sends, the proxy refuses it and the gateway never hears.
		if statuses[0][0] != http.StatusUnauthorized || len(h.gateway.priorities) != 0 {
			t.Fatalf("the agent's read was answered %d; the gateway got %d queries", statuses[0][0], len(h.gateway.priorities))
		}
	})

	t.Run("refuses anything but admit items", func(t *testing.T) {
		h := newHarness(t)
		for name, reads := range map[string]string{
			"an entity read": `[{"entity":{"type":"Customer","id":"c-1"}}]`,
			"a mixed pair":   `[{"admit":{"reads":[]}},{"entity":{"type":"Customer","id":"c-1"}}]`,
			"not an array":   `{"admit":{}}`,
		} {
			req := admitRequest()
			req.ReadsJson = reads
			if _, err := h.reader.Read(ctx, req); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if requests, _ := h.agent.calls(); len(requests) != 0 {
			t.Fatalf("the agent read %d times", len(requests))
		}
	})

	// Admit checks run beside a workspace's full interactive and background
	// lanes, with 2 slots a workspace and 4 permits.
	t.Run("has its own slots and permits", func(t *testing.T) {
		h := newHarness(t)
		for range MaxReadsPerWorkspace {
			h.interactive().slots.acquire("ws-1")
		}
		h.reader.lanes[background].slots.acquire("ws-1")
		h.agent.hold, h.agent.entered = make(chan struct{}), make(chan struct{}, 4)
		errs := make(chan error, MaxAdmitReadsPerWorkspace)
		for range MaxAdmitReadsPerWorkspace {
			go func() {
				_, err := h.reader.Read(ctx, admitRequest())
				errs <- err
			}()
		}
		for range MaxAdmitReadsPerWorkspace {
			<-h.agent.entered
		}
		if _, err := h.reader.Read(ctx, admitRequest()); status.Code(err) != codes.ResourceExhausted {
			t.Fatalf("a third admit read of the workspace: %v", err)
		}
		close(h.agent.hold)
		for range MaxAdmitReadsPerWorkspace {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("turns away a read past the pod's permits at once", func(t *testing.T) {
		h := newHarness(t)
		l := h.reader.lanes[admit]
		for range MaxAdmitReads {
			l.permits <- struct{}{}
		}
		start := time.Now()
		if _, err := h.reader.Read(ctx, admitRequest()); status.Code(err) != codes.ResourceExhausted || time.Since(start) > time.Second {
			t.Fatalf("err = %v after %s", err, time.Since(start))
		}
	})
}

// asked_at is the day a read is asked, which rules compare `today` with.
func TestReadAskedAt(t *testing.T) {
	ctx := context.Background()
	sampleGeneration := func(status model.OntologyGenerationStatus) []*model.OntologyGeneration {
		return []*model.OntologyGeneration{
			{Status: model.OntologyGenerationSucceeded},
			{Status: status, Input: model.OntologyGenerationInput{Sample: sample.Acme}},
		}
	}
	asked := func(h *harness) string {
		t.Helper()
		requests, _ := h.agent.calls()
		if len(requests) != 1 {
			t.Fatalf("the agent read %d times", len(requests))
		}
		return requests[0].AskedAt
	}

	t.Run("is the day the caller names, as recorded", func(t *testing.T) {
		h := newHarness(t)
		req := request("ws-1", "ont-1")
		req.AskedAt, req.ValidAt = "2026-09-01", "2026-08-31"
		if _, err := h.reader.Read(ctx, req); err != nil {
			t.Fatal(err)
		}
		if got := asked(h); got != "2026-09-01" {
			t.Fatalf("asked_at = %s", got)
		}
	})

	t.Run("is today (UTC) when absent", func(t *testing.T) {
		h := newHarness(t)
		if _, err := h.reader.Read(ctx, request("ws-1", "ont-1")); err != nil {
			t.Fatal(err)
		}
		if got := asked(h); got != "2026-10-20" {
			t.Fatalf("asked_at = %s", got)
		}
	})

	t.Run("is the sample's anchor day for the sample ontology", func(t *testing.T) {
		h := newHarness(t)
		h.store.generations = map[string][]*model.OntologyGeneration{"ont-1": sampleGeneration(model.OntologyGenerationSucceeded)}
		if _, err := h.reader.Read(ctx, request("ws-1", "ont-1")); err != nil {
			t.Fatal(err)
		}
		if got := asked(h); got != sample.AnchorDate {
			t.Fatalf("asked_at = %s, want %s", got, sample.AnchorDate)
		}
	})

	t.Run("is today for a sample draft that never stored", func(t *testing.T) {
		h := newHarness(t)
		h.store.generations = map[string][]*model.OntologyGeneration{"ont-1": sampleGeneration(model.OntologyGenerationFailed)}
		if _, err := h.reader.Read(ctx, request("ws-1", "ont-1")); err != nil {
			t.Fatal(err)
		}
		if got := asked(h); got != "2026-10-20" {
			t.Fatalf("asked_at = %s", got)
		}
	})

	// Today moves past the sample's data: a read as of a later day than the
	// anchor can't be asked of it.
	t.Run("refuses a valid_at after the sample's anchor", func(t *testing.T) {
		h := newHarness(t)
		h.reader.now = func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }
		h.store.generations = map[string][]*model.OntologyGeneration{"ont-1": sampleGeneration(model.OntologyGenerationSucceeded)}
		req := request("ws-1", "ont-1")
		req.ValidAt = "2026-11-01"
		if _, err := h.reader.Read(ctx, req); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("err = %v", err)
		}
		req.ValidAt = sample.AnchorDate
		if _, err := h.reader.Read(ctx, req); err != nil {
			t.Fatal(err)
		}
		h.noneHeld(t)
	})

	t.Run("retries when the generations can't be listed", func(t *testing.T) {
		h := newHarness(t)
		h.store.generationsErr = errors.New("db down")
		if _, err := h.reader.Read(ctx, request("ws-1", "ont-1")); status.Code(err) != codes.Unavailable {
			t.Fatalf("err = %v", err)
		}
		req := request("ws-1", "ont-1")
		req.AskedAt = "2026-09-01" // a named day needs no lookup
		if _, err := h.reader.Read(ctx, req); err != nil {
			t.Fatal(err)
		}
		h.noneHeld(t)
	})

	t.Run("refuses a day it can't read", func(t *testing.T) {
		for name, tc := range map[string]struct{ asked, valid string }{
			"not a date":      {"yesterday", ""},
			"not padded":      {"2026-9-1", ""},
			"a timestamp":     {"2026-09-01T00:00:00Z", ""},
			"in the future":   {"2026-10-21", ""},
			"before valid_at": {"2026-09-01", "2026-09-02"},
		} {
			h := newHarness(t)
			req := request("ws-1", "ont-1")
			req.AskedAt, req.ValidAt = tc.asked, tc.valid
			if _, err := h.reader.Read(ctx, req); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("%s: %v", name, err)
			}
			if requests, _ := h.agent.calls(); len(requests) != 0 {
				t.Fatalf("%s: the agent read", name)
			}
			h.noneHeld(t)
		}
	})
}

// Reads of every lane and workspace at once, some cancelled mid-read, leave
// no slot and no permit taken.
func TestReadConcurrent(t *testing.T) {
	h := newHarness(t)
	h.store.ontologies["ont-3"] = &model.FoundryOntology{ID: "ont-3", WorkspaceID: "ws-3", TenantID: "tenant-3"}
	h.store.tenants["tenant-3"] = &ports.Database{TenantID: "tenant-3", WorkspaceID: "ws-3"}
	h.reader.lanes[background].permitWait = 20 * time.Millisecond
	var wg sync.WaitGroup
	var mu sync.Mutex
	codesSeen := map[codes.Code]int{}
	for i := range 60 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lane := []foundryreadv1.ReadLane{foundryreadv1.ReadLane_READ_LANE_INTERACTIVE, background}[i%2]
			ws := fmt.Sprint(i%3 + 1)
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i%4+1)*40*time.Millisecond)
			defer cancel()
			_, err := h.reader.Read(ctx, inLane(lane, "ws-"+ws, "ont-"+ws))
			mu.Lock()
			codesSeen[status.Code(err)]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	for code := range codesSeen {
		if !slices.Contains([]codes.Code{codes.OK, codes.ResourceExhausted, codes.Canceled, codes.DeadlineExceeded, codes.Unavailable}, code) {
			t.Errorf("unexpected status %s (%v)", code, codesSeen)
		}
	}
	if strings.Contains(fmt.Sprint(codesSeen), "Internal") {
		t.Errorf("statuses %v", codesSeen)
	}
	h.noneHeld(t)
}

func TestParseAskedAt(t *testing.T) {
	now := time.Date(2026, 10, 27, 23, 59, 0, 0, time.UTC)
	for day, ok := range map[string]bool{
		"2026-10-27": true, "2026-01-01": true, "2026-10-28": false, "2026-10-7": false, "": false, "2026-02-30": false,
	} {
		if _, err := ParseAskedAt(day, now); (err == nil) != ok {
			t.Errorf("%q: %v", day, err)
		}
	}
}
