package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/findings"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	"github.com/helixdb/helix-foundry/backend/store"
)

// MaxItemsPerCall is the most items one foundry-read call carries (the
// contract's MAX_READS).
const MaxItemsPerCall = 20

// DailyHelixRequests bounds a workspace's scheduled background work a day;
// coverage says `budget` past it.
const DailyHelixRequests = 20_000

// ReadFailure is why a Read call failed, a closed set.
type ReadFailure string

const (
	// ReadPaused: the database is starting, its queries are paused or it is disabled.
	ReadPaused ReadFailure = "paused"
	// ReadBusy: the database holds a boost, which background work defers to.
	ReadBusy ReadFailure = "busy"
	// ReadThrottled: the gateway refused. ReadContended: no background read permit was free in time.
	ReadThrottled ReadFailure = "throttled"
	ReadContended ReadFailure = "contended"
	// ReadBudget: the workspace's day or the run's request allowance is spent, or one call was too large or slow.
	ReadBudget ReadFailure = "budget"
	// ReadUnavailable is anything else: the transport failed.
	ReadUnavailable ReadFailure = "unavailable"
)

// ReadError is a Read call that failed: the call, not a read of it, which
// would be a findings.Failed outcome.
type ReadError struct {
	Why ReadFailure
	Err error
}

func (e *ReadError) Error() string { return fmt.Sprintf("read %s: %v", e.Why, e.Err) }
func (e *ReadError) Unwrap() error { return e.Err }

// ErrStale says the load changed under the run, or the lease was taken: nothing read
// since belongs to it, and nothing of it is published.
var ErrStale = errors.New("findings: the load changed under the run")

// Reply is what a Read call answered.
type Reply struct {
	// Stamp is the load the items were read on and the day they were asked.
	Stamp findings.Stamp
	// Outcomes and Requests are one per item.
	Outcomes []findings.Outcome
	Requests []uint32
	// Overlapped says a write to the load overlapped the call: its answers are refused.
	Overlapped bool
}

// Reader runs recorded Reads on the background lane of the run's load at the run's asked_at.
type Reader interface {
	Read(ctx context.Context, items []json.RawMessage) (Reply, error)
}

// loadRef is the load a run reads: what foundry-read needs to evaluate its version's rules.
type loadRef struct {
	WorkspaceID, OntologyID, LoadID, VersionID string
	// OntologyVersion is foundry-v<number>.
	OntologyVersion string
	OntologyTOML    string
}

// helixBudget counts a workspace's background Helix requests: a floor kept in
// this process, and the day's total of earlier runs when the store knows it.
type helixBudget struct {
	mu   sync.Mutex
	days map[string]*dayTally
}

type dayTally struct {
	day string
	n   uint64
}

func newHelixBudget() *helixBudget { return &helixBudget{days: map[string]*dayTally{}} }

// used is the requests the workspace made today in this process.
func (b *helixBudget) used(workspaceID string, now time.Time) uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.days[workspaceID]
	if t == nil || t.day != now.UTC().Format(time.DateOnly) {
		return 0
	}
	return t.n
}

func (b *helixBudget) add(workspaceID string, now time.Time, n uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	day := now.UTC().Format(time.DateOnly)
	t := b.days[workspaceID]
	if t == nil || t.day != day {
		t = &dayTally{day: day}
		b.days[workspaceID] = t
	}
	t.n += n
}

// background is a run's Reader: foundry-read's background lane, with the
// day's request bound, the boost check before each call and the load state
// before and after it.
type background struct {
	client foundryreadv1.FoundryReadClient
	db     findingsStore
	budget *helixBudget
	now    func() time.Time

	load loadRef
	// state is the load state the run started on; asked is its day.
	state findings.LoadState
	asked findings.Day
	// base is what the workspace's earlier runs used today.
	base uint64

	mu       sync.Mutex
	requests uint64
	calls    int
}

// Requests is the Helix requests this run has made.
func (b *background) Requests() uint32 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return uint32(min(b.requests, 1<<32-1))
}

// Spent says the workspace's day bound is reached: by this run and the earlier ones the store counts, or by
// what this process counted (the larger).
func (b *background) Spent() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return max(b.base+b.requests, b.budget.used(b.load.WorkspaceID, b.now())) >= DailyHelixRequests
}

func (b *background) stampAt(asked findings.Day) findings.Stamp {
	return findings.Stamp{LoadID: b.load.LoadID, VersionID: b.load.VersionID, State: b.state, AskedOn: asked}
}

// Read implements Reader. ErrStale when the load is no longer the ontology's current
// one or moved before the call; a *ReadError for a call that failed; an Overlapped
// reply when a write to the load was live at either check or moved its rev meanwhile.
func (b *background) Read(ctx context.Context, items []json.RawMessage) (Reply, error) {
	return b.ReadAt(ctx, items, b.asked)
}

// ReadAt is Read as of another day: a replay of a proof made earlier asks the day it was made.
func (b *background) ReadAt(ctx context.Context, items []json.RawMessage, asked findings.Day) (Reply, error) {
	if len(items) == 0 || len(items) > MaxItemsPerCall {
		return Reply{}, fmt.Errorf("a read call carries 1 to %d items, not %d", MaxItemsPerCall, len(items))
	}
	if b.Spent() {
		return Reply{}, &ReadError{Why: ReadBudget, Err: errors.New("the workspace's background Helix requests for today are spent")}
	}
	boosted, err := b.db.FoundryDatabaseBoosted(ctx, b.load.OntologyID)
	switch {
	case err != nil:
		return Reply{}, &ReadError{Why: ReadUnavailable, Err: err}
	case boosted:
		return Reply{}, &ReadError{Why: ReadBusy, Err: errors.New("people are using the database")}
	}
	pre, err := b.db.FoundryLoadState(ctx, b.load.OntologyID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return Reply{}, ErrStale
	case err != nil:
		return Reply{}, &ReadError{Why: ReadUnavailable, Err: err}
	case pre.LoadID != b.load.LoadID || pre.Rev != b.state.Rev:
		return Reply{}, ErrStale
	}
	body, err := json.Marshal(items)
	if err != nil {
		return Reply{}, err
	}
	resp, err := b.client.Read(ctx, &foundryreadv1.ReadRequest{
		WorkspaceId: b.load.WorkspaceID, OntologyId: b.load.OntologyID, LoadId: b.load.LoadID, OntologyVersion: b.load.OntologyVersion,
		OntologyToml: b.load.OntologyTOML, ReadsJson: string(body), AskedAt: asked.String(), Lane: foundryreadv1.ReadLane_READ_LANE_BACKGROUND,
	}, grpcOptions...)
	if err != nil {
		// A call that failed may still have sent requests; count what it can have cost.
		b.count(uint64(len(items)))
		return Reply{}, classify(err)
	}
	post, err := b.db.FoundryLoadState(ctx, b.load.OntologyID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return Reply{}, ErrStale
	case err != nil:
		return Reply{}, &ReadError{Why: ReadUnavailable, Err: err}
	case post.LoadID != b.load.LoadID:
		return Reply{}, ErrStale
	}
	res, err := parseResult(resp.GetResultJson(), len(items))
	if err != nil {
		return Reply{}, &ReadError{Why: ReadUnavailable, Err: err}
	}
	b.count(res.helix)
	return Reply{
		Stamp: b.stampAt(asked), Outcomes: res.outcomes, Requests: res.requests,
		Overlapped: pre.Writing || post.Writing || post.Rev != pre.Rev || post.Rev != b.state.Rev,
	}, nil
}

// grpcOptions are the call options of every Read: a result is at most 3 MiB.
var grpcOptions = []grpc.CallOption{grpc.MaxCallRecvMsgSize(8 << 20)}

func (b *background) count(n uint64) {
	b.mu.Lock()
	b.requests += n
	b.calls++
	b.mu.Unlock()
	b.budget.add(b.load.WorkspaceID, b.now(), n)
}

// classify is the failure a foundry-read status is.
func classify(err error) error {
	st, ok := status.FromError(err)
	if !ok {
		return &ReadError{Why: ReadUnavailable, Err: err}
	}
	msg := st.Message()
	switch st.Code() {
	case codes.ResourceExhausted:
		switch {
		case strings.Contains(msg, "MiB"):
			return &ReadError{Why: ReadBudget, Err: err}
		case strings.Contains(msg, "already runs"):
			return &ReadError{Why: ReadContended, Err: err}
		}
		return &ReadError{Why: ReadThrottled, Err: err}
	case codes.DeadlineExceeded:
		return &ReadError{Why: ReadBudget, Err: err}
	case codes.NotFound:
		return ErrStale
	case codes.FailedPrecondition:
		if strings.Contains(msg, "load_mismatch") || strings.Contains(msg, "being deleted") {
			return ErrStale
		}
		return &ReadError{Why: ReadPaused, Err: err}
	case codes.Unavailable:
		return &ReadError{Why: ReadPaused, Err: err}
	case codes.Canceled:
		return err
	}
	return &ReadError{Why: ReadUnavailable, Err: err}
}

type parsed struct {
	outcomes []findings.Outcome
	requests []uint32
	helix    uint64
}

// parseResult reads a Read's result: one outcome per item, and what the
// request cost in Helix requests (ReadStats.requests parallel to the results,
// else one an item).
func parseResult(raw string, n int) (parsed, error) {
	var r struct {
		Results []json.RawMessage `json:"results"`
		Stats   struct {
			HelixRequests *uint64  `json:"helix_requests"`
			Requests      []uint64 `json:"requests"`
		} `json:"stats"`
	}
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return parsed{}, fmt.Errorf("read result: %w", err)
	}
	if len(r.Results) != n {
		return parsed{}, fmt.Errorf("read result has %d results for %d reads", len(r.Results), n)
	}
	out := parsed{requests: make([]uint32, n), helix: uint64(n)}
	for i, res := range r.Results {
		o, err := findings.ParseOutcome(res)
		if err != nil {
			return parsed{}, fmt.Errorf("result %d: %w", i, err)
		}
		out.outcomes = append(out.outcomes, o)
		if i < len(r.Stats.Requests) {
			out.requests[i] = uint32(min(r.Stats.Requests[i], 1<<32-1))
		}
	}
	if r.Stats.HelixRequests != nil {
		out.helix = *r.Stats.HelixRequests
	}
	return out, nil
}
