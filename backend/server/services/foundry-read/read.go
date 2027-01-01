package foundryread

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

const (
	// MaxReadsPerWorkspace is how many reads one workspace runs at once on a
	// replica; past it a read waits up to readSlotWait for one to end, then is
	// RESOURCE_EXHAUSTED.
	MaxReadsPerWorkspace = 4
	// readSlotWait is how long a read waits for one of its workspace's slots.
	// Most reads end well within it, so a page that asks for a few more than
	// the slots at once is answered rather than told to ask again.
	readSlotWait = 2 * time.Second
	// MaxTitlesPerWorkspace is how many titles one workspace writes at once on
	// a replica, apart from its reads: each spends its AI setting's key. Past
	// it a title is RESOURCE_EXHAUSTED, and the backend titles with the goal.
	MaxTitlesPerWorkspace = 2
	// MaxResultBytes is the largest result relayed. The plan bounds the agent's
	// at 4 MiB, but the backend's and the website front end's gRPC clients keep
	// gRPC's 4 MiB default, envelope included.
	MaxResultBytes = 3 << 20
	// helixTimeoutSecs bounds one Helix request of a read, or the read's wall
	// time when that is longer, up to foundry.ask.helix_timeout_secs
	// (readBudget).
	helixTimeoutSecs = 10
	// admissionWait is how long the proxy sends a read the gateway turned
	// away (rate limited) again: within the budget's wall time.
	admissionWait = 2 * time.Second
	// readTail is how long a call may outlast the budget's wall time, for the
	// agent's round in flight and its answer.
	readTail = 10 * time.Second
	// agentReadyWait bounds the contract check of a sidecar still starting.
	agentReadyWait = 5 * time.Second
)

// agent is the sidecar; *engine.Client calls it.
type agent interface {
	Info(ctx context.Context) (*agentv1.GetInfoResponse, error)
	Read(ctx context.Context, request []byte) (json.RawMessage, error)
	Title(ctx context.Context, request []byte, key engine.ModelKey) (json.RawMessage, error)
}

// reader serves FoundryRead.
type reader struct {
	db graphproxy.Store
	// dbs are the host's databases, which a load's is.
	dbs   ports.Databases
	cfg   *config.Config
	agent agent
	// ai resolves the model and key each title runs on.
	ai resolver
	// meter records what each title spends.
	meter *allowance.Meter
	proxy *graphproxy.ReadProxy
	limit *workspaceLimit
	// slotWait is readSlotWait.
	slotWait time.Duration
	// titles holds each workspace's titles in flight, apart from its reads.
	titles *workspaceLimit
	now    func() time.Time
}

// Read reads one load.
//  1. Check the request and parse its reads.
//  2. Take one of the workspace's MaxReadsPerWorkspace slots, waiting up to
//     readSlotWait for one, or refuse.
//  3. Check the sidecar speaks the vendored contract.
//  4. Bind the ontology's live database and register the binding on the
//     read-only proxy for the call's life: the budget's wall time plus
//     readTail, checked again past graphproxy.RecheckEvery.
//  5. Call the sidecar's Read with the configured budget (readBudget), asked
//     today (UTC), as of the request's valid_at when it has one (a day not
//     after today).
//  6. Relay its result, at most MaxResultBytes, once it answers each read
//     in order, with an answer of its kind or a failure.
func (r *reader) Read(ctx context.Context, req *foundryreadv1.ReadRequest) (*foundryreadv1.ReadResponse, error) {
	if req.GetWorkspaceId() == "" || req.GetOntologyId() == "" || req.GetLoadId() == "" || req.GetOntologyVersion() == "" || req.GetOntologyToml() == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id, ontology_id, load_id, ontology_version and ontology_toml are required")
	}
	reads, err := engine.ParseReads(req.GetReadsJson())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	now := r.now()
	if day := req.GetValidAt(); day != "" {
		if _, err := engine.ParseValidAt(day, now); err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
	}
	release, ok := r.limit.acquire(ctx, req.GetWorkspaceId(), r.slotWait)
	if !ok {
		return nil, status.Errorf(codes.ResourceExhausted, "the workspace already runs %d graph reads; try again when one ends", r.limit.max)
	}
	defer release()
	infoCtx, cancelInfo := context.WithTimeout(ctx, agentReadyWait)
	info, err := r.agent.Info(infoCtx)
	cancelInfo()
	if err != nil {
		log.From(ctx).Warn("foundry-read: the ontology agent is unavailable", "err", err)
		return nil, status.Error(codes.Unavailable, "the graph reader is unavailable; try again")
	}
	if info.GetContractVersion() != engine.ContractVersion {
		return nil, status.Errorf(codes.FailedPrecondition, "the graph reader speaks contract %s, not %s", info.GetContractVersion(), engine.ContractVersion)
	}
	binding, err := graphproxy.BindRead(ctx, r.db, r.dbs, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err // gRPC statuses: NotFound, FailedPrecondition, Unavailable
	}
	budget, helixSecs := readBudget(r.cfg.Foundry.Ask)
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(budget.WallMS)*time.Millisecond+readTail)
	defer cancel() // ends the token and any of the call's reads still in flight
	// A call past graphproxy.RecheckEvery (a wall time configured longer) has
	// its binding checked again: a database paused or deleted meanwhile takes
	// no more of its reads.
	token, err := r.proxy.Register(callCtx, binding, func(ctx context.Context) error {
		_, err := graphproxy.BindRead(ctx, r.db, r.dbs, req.GetWorkspaceId(), req.GetOntologyId())
		return err
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "register read: %v", err)
	}
	var visibility *engine.Visibility
	if raw := req.GetVisibilityJson(); raw != "" {
		visibility = &engine.Visibility{}
		if err := json.Unmarshal([]byte(raw), visibility); err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "visibility_json: %v", err)
		}
	}
	body, err := json.Marshal(engine.ReadRequest{
		RequestID: id.New(), Database: binding.TenantID, Load: req.GetLoadId(), OntologyTOML: req.GetOntologyToml(),
		OntologyVersion: req.GetOntologyVersion(),
		Helix: engine.HelixTarget{
			URL: r.proxy.URL(), Token: token, MaxRequestBytes: graphproxy.MaxRequestBytes, TimeoutSecs: helixSecs,
		},
		AskedAt: now.UTC().Format(time.DateOnly), ValidAt: req.GetValidAt(), Budget: budget, Reads: reads,
		Visibility: visibility, MappingsTOML: req.GetMappingsToml(),
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encode read: %v", err)
	}
	result, err := r.agent.Read(callCtx, body)
	if err != nil {
		return nil, agentError(ctx, err)
	}
	if len(result) > MaxResultBytes {
		return nil, status.Errorf(codes.ResourceExhausted, "the reads' result is %d KiB, past the %d MiB a read returns; ask for fewer reads at once",
			len(result)>>10, MaxResultBytes>>20)
	}
	if err := engine.CheckReadResult(result, reads); err != nil {
		log.From(ctx).Error("foundry-read: unreadable result from the ontology agent", "err", err)
		return nil, status.Error(codes.Internal, "the graph reader returned a result Helix can't read")
	}
	return &foundryreadv1.ReadResponse{ResultJson: string(result)}, nil
}

// readBudget is the budget each read sends and how long each of its Helix
// requests may take: the agent's defaults (engine.DefaultReadBudget)
// with foundry.ask's read_wall_ms and read_scan_entities, the caps a
// question's reads run under, so a typed read (the MCP's read_graph, a
// dashboard's tile, the site's) reads as far as a question's may. A Helix
// request ends at helixTimeoutSecs, or at the wall time when that is longer,
// up to helix_timeout_secs. The defaults (5,000 ms, 20,000 matches, 30 s)
// send what was sent before; a local install's foundry.yaml sets 150 s and
// 1,000,000. A cap not set (zero) keeps the default.
func readBudget(ask config.AskConfig) (engine.ReadBudget, uint64) {
	budget := engine.DefaultReadBudget
	if ask.ReadWallMS > 0 {
		budget.WallMS = uint64(ask.ReadWallMS)
	}
	if ask.ReadScanEntities > 0 {
		budget.ScanEntities = uint64(ask.ReadScanEntities)
	}
	secs := uint64(helixTimeoutSecs)
	wall := (budget.WallMS + 999) / 1000
	if limit := uint64(max(ask.HelixTimeoutSecs, 0)); wall > secs && limit > secs {
		secs = min(wall, limit)
	}
	return budget, secs
}

// agentError is the caller's status for a failed Read call. The agent's own
// refusals keep their code and message: bad reads (INVALID_ARGUMENT), a load
// the database doesn't hold for the version (FAILED_PRECONDITION), a full
// sidecar (RESOURCE_EXHAUSTED) and one shutting down (UNAVAILABLE).
func agentError(ctx context.Context, err error) error {
	switch code := status.Code(err); code {
	case codes.InvalidArgument, codes.FailedPrecondition, codes.ResourceExhausted, codes.Unavailable, codes.Canceled:
		return status.Error(code, status.Convert(err).Message())
	case codes.DeadlineExceeded:
		return status.Error(codes.DeadlineExceeded, "the reads took too long; ask for fewer at once")
	default:
		log.From(ctx).Error("foundry-read: the ontology agent's read failed", "err", err)
		return status.Error(codes.Unavailable, "the graph reader failed; try again")
	}
}

// workspaceLimit admits at most max calls at once per workspace.
type workspaceLimit struct {
	max int
	mu  sync.Mutex
	// slots are those of the workspaces with a call admitted or waiting.
	slots map[string]*workspaceSlots
}

type workspaceSlots struct {
	// taken holds a token per admitted call; its senders wait their turn in
	// the order they came.
	taken chan struct{}
	// calls are those admitted or waiting: the last to leave drops the slots.
	calls int
}

func newWorkspaceLimit(max int) *workspaceLimit {
	if max < 1 {
		panic(fmt.Sprintf("foundry-read: a workspace limit of %d admits nothing", max))
	}
	return &workspaceLimit{max: max, slots: map[string]*workspaceSlots{}}
}

// acquire takes one of workspaceID's slots, waiting up to wait for one while
// all are taken and ctx lasts, and returns its release. ok is false, and
// nothing taken, when none came free.
func (l *workspaceLimit) acquire(ctx context.Context, workspaceID string, wait time.Duration) (release func(), ok bool) {
	l.mu.Lock()
	slots := l.slots[workspaceID]
	if slots == nil {
		slots = &workspaceSlots{taken: make(chan struct{}, l.max)}
		l.slots[workspaceID] = slots
	}
	slots.calls++
	l.mu.Unlock()
	leave := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if slots.calls--; slots.calls == 0 {
			delete(l.slots, workspaceID)
		}
	}
	select {
	case slots.taken <- struct{}{}:
	default:
		ctx, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		select {
		case slots.taken <- struct{}{}:
		case <-ctx.Done():
			leave()
			return nil, false
		}
	}
	return sync.OnceFunc(func() {
		<-slots.taken
		leave()
	}), true
}
