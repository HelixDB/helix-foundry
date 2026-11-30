package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/engineread"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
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
	// ReadInvalid: foundry-read or the engine refused the call as malformed (InvalidArgument), before any Helix
	// request. A read the code wrote that comes back so is a bug and fails loudly; one a model wrote is its
	// mistake, which the swarm's reader (swarmReader) answers as findings.Refused.
	ReadInvalid ReadFailure = "invalid"
	// ReadUnavailable is anything else: the transport failed.
	ReadUnavailable ReadFailure = "unavailable"
	// ReadSlow: the hosted gateway gave up on a query that ran past its attempt budget and answered 503
	// failover_wait_unavailable (not a 408). It is one read's trouble, not the database starting: ReadAt settles it
	// into that read's budget failure and never returns it.
	ReadSlow ReadFailure = "slow"
)

// maxSlowCalls is how many calls in a row may end slow with no answer between them before the database, not a read,
// is taken to be at fault: the run is then paused as for an unavailable one.
const maxSlowCalls = 3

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
	// MappingsTOML is the version's mappings, which the `measures` read plans from.
	MappingsTOML string
}

// background is a run's Reader: foundry-read's background lane, with the
// day's request bound, the boost check before each call and the load state
// before and after it.
type background struct {
	client foundryreadv1.FoundryReadClient
	db     findingsStore

	load loadRef
	// state is the load state the run started on; asked is its day.
	state findings.LoadState
	asked findings.Day
	// base is what the workspace's earlier runs used today (the store's count, so it holds across
	// restarts and replicas: a workspace has one run at a time).
	base uint64
	// progress is the requests so far, which the run's lease renewal records.
	progress *atomic.Uint32

	mu       sync.Mutex
	requests uint64
	// items are the read items answered, for the cost of a stage per item.
	items uint64
	calls int
	// byPhase is requests by the part of the run that asked for them (inPhase).
	byPhase map[string]uint64
	// slowCalls is the calls in a row that ended slow, since the last that answered.
	slowCalls int
}

// Requests is the Helix requests this run has made.
func (b *background) Requests() uint32 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return uint32(min(b.requests, 1<<32-1))
}

// Items is the read items this run has had answered.
func (b *background) Items() uint32 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return uint32(min(b.items, 1<<32-1))
}

// Spent says the workspace's day bound is reached, by this run and the earlier ones the store counts.
func (b *background) Spent() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.base+b.requests >= DailyHelixRequests
}

// RequestsByPhase is the requests this run has made, by the part of it that asked for them.
func (b *background) RequestsByPhase() map[string]uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.byPhase)
}

type phaseKey struct{}

// inPhase names the part of the run (measure, hunts, ...) that the reads made under ctx belong to, so the run says
// what its requests went to against the plan's bound for each.
func inPhase(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, phaseKey{}, name)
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
	call, err := engineread.NewCall(items)
	if err != nil {
		return Reply{}, err
	}
	if call.Body == "" {
		res := call.Invalid() // every item was refused by the contract, as the engine would
		return Reply{Stamp: b.stampAt(asked), Outcomes: res.Outcomes, Requests: res.Requests}, nil
	}
	resp, err := b.client.Read(ctx, &foundryreadv1.ReadRequest{
		WorkspaceId: b.load.WorkspaceID, OntologyId: b.load.OntologyID, LoadId: b.load.LoadID, OntologyVersion: b.load.OntologyVersion,
		OntologyToml: b.load.OntologyTOML, MappingsToml: b.load.MappingsTOML, ReadsJson: call.Body, AskedAt: asked.String(),
		Lane: foundryreadv1.ReadLane_READ_LANE_BACKGROUND,
	}, grpcOptions...)
	if err != nil {
		err = classify(err)
		var re *ReadError
		if errors.As(err, &re) && re.Why == ReadInvalid {
			return Reply{}, err // refused before any request: it cost none
		}
		// A call that failed may still have sent requests; count what it can have cost.
		b.count(ctx, uint64(len(items)))
		if errors.As(err, &re) && re.Why == ReadSlow {
			return b.slow(ctx, items, asked, re)
		}
		return Reply{}, err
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
	res, err := call.Parse(resp.GetResultJson(), ontologyagent.BackgroundReadBudget.HelixRequests)
	if err != nil {
		return Reply{}, &ReadError{Why: ReadUnavailable, Err: err}
	}
	b.count(ctx, res.Helix)
	b.mu.Lock()
	b.items += uint64(len(items))
	b.slowCalls = 0
	b.mu.Unlock()
	return Reply{
		Stamp: b.stampAt(asked), Outcomes: res.Outcomes, Requests: res.Requests,
		Overlapped: pre.Writing || post.Writing || post.Rev != pre.Rev || post.Rev != b.state.Rev,
	}, nil
}

// slow settles a call the gateway gave up on after its attempt budget. The engine would have answered a read that
// ran out of time as its `budget` failure, so the read that is too slow is that: the items are tried in halves to
// find it, the others are answered, and the run goes on. Calls that end slow again and again with nothing answered
// between them are the database's trouble, not a read's, and fail as an unavailable database does.
func (b *background) slow(ctx context.Context, items []json.RawMessage, asked findings.Day, cause *ReadError) (Reply, error) {
	if len(items) == 1 {
		b.mu.Lock()
		b.slowCalls++
		persistent := b.slowCalls >= maxSlowCalls
		b.mu.Unlock()
		if persistent {
			return Reply{}, &ReadError{Why: ReadPaused, Err: cause.Err}
		}
		return Reply{
			Stamp:    b.stampAt(asked),
			Outcomes: []findings.Outcome{findings.Failed{Code: string(ontologyagent.ReadBudgetExceeded)}},
			Requests: []uint32{1},
		}, nil
	}
	half := len(items) / 2
	first, err := b.ReadAt(ctx, items[:half], asked)
	if err != nil {
		return Reply{}, err
	}
	second, err := b.ReadAt(ctx, items[half:], asked)
	if err != nil {
		return Reply{}, err
	}
	return Reply{
		Stamp:      second.Stamp,
		Outcomes:   append(first.Outcomes, second.Outcomes...),
		Requests:   append(first.Requests, second.Requests...),
		Overlapped: first.Overlapped || second.Overlapped,
	}, nil
}

// grpcOptions are the call options of every Read: a result is at most 3 MiB.
var grpcOptions = []grpc.CallOption{grpc.MaxCallRecvMsgSize(8 << 20)}

func (b *background) count(ctx context.Context, n uint64) {
	phase, ok := ctx.Value(phaseKey{}).(string)
	if !ok {
		phase = "other"
	}
	b.mu.Lock()
	b.requests += n
	b.calls++
	if b.byPhase == nil {
		b.byPhase = map[string]uint64{}
	}
	b.byPhase[phase] += n
	if b.progress != nil {
		b.progress.Store(uint32(min(b.requests, 1<<32-1)))
	}
	b.mu.Unlock()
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
	case codes.InvalidArgument:
		// foundry-read parses the reads, the asked and valid days and the request's fields; the engine parses the whole
		// request, reads included, with unknown fields refused: a malformed read fails the call, with no item named.
		return &ReadError{Why: ReadInvalid, Err: err}
	case codes.NotFound:
		return ErrStale
	case codes.FailedPrecondition:
		if strings.Contains(msg, "load_mismatch") || strings.Contains(msg, "being deleted") {
			return ErrStale
		}
		return &ReadError{Why: ReadPaused, Err: err}
	case codes.Unavailable:
		// the engine passes the gateway's message on: what a query past the attempt budget is answered with
		if strings.Contains(msg, "failover wait budget") || strings.Contains(msg, "failover_wait_unavailable") {
			return &ReadError{Why: ReadSlow, Err: err}
		}
		return &ReadError{Why: ReadPaused, Err: err}
	case codes.Canceled:
		return err
	}
	return &ReadError{Why: ReadUnavailable, Err: err}
}
