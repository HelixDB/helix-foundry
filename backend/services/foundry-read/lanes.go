package foundryread

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/helixgateway"
)

const (
	// MaxBackgroundReadsPerWorkspace and MaxAdmitReadsPerWorkspace are how many
	// reads one workspace runs at once in those lanes on a replica
	// (MaxReadsPerWorkspace is the interactive lane's).
	MaxBackgroundReadsPerWorkspace = 1
	MaxAdmitReadsPerWorkspace      = 2
	// MaxBackgroundReads and MaxAdmitReads are the pod's permits, each lane's
	// own: a background read holds a sidecar's CPU and memory for minutes,
	// bounded by the 6Gi read profile, so replicas scale it, not this.
	MaxBackgroundReads = 2
	MaxAdmitReads      = 4
	// BackgroundPermitWait is how long a background read waits for a pod
	// permit before it is RESOURCE_EXHAUSTED, which its caller reads as
	// contended.
	BackgroundPermitWait = 30 * time.Second
	// helixTimeoutSecs bounds one Helix request of an interactive read, and
	// backgroundHelixTimeoutSecs of a background one: every plan's
	// max_query_wall_clock_ms, which a fold over a large load may use.
	helixTimeoutSecs           = 10
	backgroundHelixTimeoutSecs = 30
	// maxHelixTimeoutSecs sizes the gateway client's HTTP timeout.
	maxHelixTimeoutSecs = backgroundHelixTimeoutSecs
	// admitWallMS is an admit read's whole budget; it reads nothing from Helix.
	admitWallMS = 2_000
)

var helixRequests = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "helix_foundry_read_helix_requests_total",
	Help: "Requests foundry-read's proxy sent the Helix gateway for reads, by lane (interactive or background), each resend after a refusal included.",
}, []string{"lane"})

// lane is how foundry-read serves one ReadLane: its workspace slots, its
// pod permits, its budget and its Helix timeout. Lanes share nothing, so a
// background or admit read never takes an interactive slot.
type lane struct {
	name string
	// slots holds each workspace's reads in flight on this replica.
	slots *workspaceLimit
	// permits holds the pod's reads in flight; nil for no pod limit.
	permits chan struct{}
	// permitWait is how long a read waits for a permit; zero fails at once.
	permitWait time.Duration
	budget     ontologyagent.ReadBudget
	// helixTimeoutSecs is the agent's timeout for one Helix request.
	helixTimeoutSecs uint64
	// proxy is how the read's queries are sent; nil when the lane sends none,
	// which then gets a token the proxy never registered.
	proxy graphproxy.Lane
}

// newLanes is the lane table, by the request's lane: the unspecified lane is
// interactive.
func newLanes() map[foundryreadv1.ReadLane]*lane {
	interactive := &lane{
		name: "interactive", slots: newWorkspaceLimit(MaxReadsPerWorkspace), budget: ontologyagent.DefaultReadBudget,
		helixTimeoutSecs: helixTimeoutSecs, proxy: graphproxy.Interactive,
	}
	// An admit read reads nothing from Helix, and its proxy token is never
	// registered; the engine takes no cap under 1.
	admit := ontologyagent.DefaultReadBudget
	admit.WallMS, admit.HelixRequests = admitWallMS, 1
	return map[foundryreadv1.ReadLane]*lane{
		foundryreadv1.ReadLane_READ_LANE_UNSPECIFIED: interactive,
		foundryreadv1.ReadLane_READ_LANE_INTERACTIVE: interactive,
		foundryreadv1.ReadLane_READ_LANE_BACKGROUND: {
			name: "background", slots: newWorkspaceLimit(MaxBackgroundReadsPerWorkspace), permits: make(chan struct{}, MaxBackgroundReads),
			permitWait: BackgroundPermitWait, budget: ontologyagent.BackgroundReadBudget, helixTimeoutSecs: backgroundHelixTimeoutSecs,
			proxy: graphproxy.Background,
		},
		foundryreadv1.ReadLane_READ_LANE_ADMIT: {
			name: "admit", slots: newWorkspaceLimit(MaxAdmitReadsPerWorkspace), permits: make(chan struct{}, MaxAdmitReads),
			budget: admit, helixTimeoutSecs: 2,
		},
	}
}

// acquire takes one of the pod's permits, waiting up to the lane's
// permitWait, and returns its release; the error is a gRPC status, with
// nothing taken.
func (l *lane) acquire(ctx context.Context) (release func(), err error) {
	if l.permits == nil {
		return func() {}, nil
	}
	var once sync.Once
	release = func() { once.Do(func() { <-l.permits }) }
	select {
	case l.permits <- struct{}{}:
		return release, nil
	default:
	}
	if l.permitWait > 0 {
		timer := time.NewTimer(l.permitWait)
		defer timer.Stop()
		select {
		case l.permits <- struct{}{}:
			return release, nil
		case <-timer.C:
		case <-ctx.Done():
			return nil, status.FromContextError(ctx.Err()).Err()
		}
	}
	return nil, status.Errorf(codes.ResourceExhausted, "the pod already runs %d %s reads; try again when one ends", cap(l.permits), l.name)
}

// counted counts the requests its gateway is sent, by lane.
type counted struct{ graphproxy.Querier }

func (c counted) Query(ctx context.Context, endpoint, tenantID string, body []byte, extra http.Header, priority helixgateway.Priority) (helixgateway.Response, error) {
	name := "interactive"
	if priority == helixgateway.Background {
		name = "background"
	}
	helixRequests.WithLabelValues(name).Inc()
	return c.Querier.Query(ctx, endpoint, tenantID, body, extra, priority)
}
