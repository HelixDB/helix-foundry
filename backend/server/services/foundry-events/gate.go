package foundryevents

import (
	"sync"
	"time"

	"golang.org/x/sync/semaphore"
	"golang.org/x/time/rate"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/sendtoken"
	"github.com/helixdb/helix-foundry/backend/internal/iplimit"
)

// addressEntries bounds the client addresses whose buckets a pod holds, the least recently seen
// dropped first, so address churn can't grow the map without end.
const addressEntries = 50_000

// gate is a pod's admission of one class of its routes before it looks at a request's token or
// signature, so a flood is refused at its cheapest. A client is its address, or for the sends a
// sendtoken.Key of its address and the source it sends to, so the senders sharing an address
// (Clay's customers) each have the address's bounds; across its keys, an address has spreadFactor
// times its rate and burst, and spreadPlaces places. Each class has its own (config.DoorGateConfig):
// the sends, reminders and shared dashboards one, Slack's routes another, so a flood of either
// never refuses the other. Nothing in it waits: a request past any bound is refused at once.
//   - address: each client address's bucket, charged first, so one address never spends the
//     pod's budget.
//   - addressPlace: one of the address's places in flight, taken before the pod's room and held
//     with it, so one address never holds more than address_max_in_flight of the pod's places
//     and that many bodies' bytes, however slowly its bodies arrive.
//   - enter: the pod's places in flight, the bytes of the bodies in flight, a body of unknown
//     length (chunked) weighing the most a body may be, and the pod's bucket, charged last so a
//     full pod spends none of its rate. The places and bytes are held until the request is
//     answered.
type gate struct {
	addresses *iplimit.Limiters
	// spread are each address's buckets across its keys.
	spread   *iplimit.Limiters
	requests *rate.Limiter
	inFlight *semaphore.Weighted
	bytes    *semaphore.Weighted
	maxBody  int64
	// perAddress is address_max_in_flight, and held each address's places taken: an address
	// with none is dropped, so held has no more addresses than the pod has requests in flight.
	perAddress int
	// spreadPlaces is how many places one address holds across its keys: twice perAddress,
	// within the pod's places and bytes less one, as address_max_in_flight is.
	spreadPlaces int
	mu           sync.Mutex
	held         map[string]int
	// spreadHeld are each address's places taken across its keys.
	spreadHeld map[string]int
}

// spreadFactor is how many times a key's rate and burst its address has across its keys.
const spreadFactor = 10

// newGate is the gate of cfg for bodies of at most maxBody bytes, the weight of a body of unknown
// length.
func newGate(cfg config.DoorGateConfig, maxBody int64) *gate {
	spreadPlaces := min(2*cfg.AddressMaxInFlight, cfg.MaxInFlight-1, int((cfg.MaxBytesInFlight-1)/max(maxBody, 1)))
	return &gate{
		addresses: iplimit.New(rate.Limit(cfg.AddressRequestsPerSecond), cfg.AddressBurstRequests, addressEntries),
		spread: iplimit.New(rate.Limit(spreadFactor*cfg.AddressRequestsPerSecond), spreadFactor*cfg.AddressBurstRequests,
			addressEntries),
		requests:     rate.NewLimiter(rate.Limit(cfg.RequestsPerSecond), cfg.BurstRequests),
		inFlight:     semaphore.NewWeighted(int64(cfg.MaxInFlight)),
		bytes:        semaphore.NewWeighted(cfg.MaxBytesInFlight),
		maxBody:      maxBody,
		perAddress:   cfg.AddressMaxInFlight,
		spreadPlaces: max(spreadPlaces, cfg.AddressMaxInFlight),
		held:         map[string]int{},
		spreadHeld:   map[string]int{},
	}
}

// address charges one request to client's bucket (an address, or a sendtoken.Key of one) and its
// address's at now. It returns 0 when both had room, and otherwise how long until they have,
// having charged neither.
func (g *gate) address(client string, now time.Time) time.Duration {
	own := g.addresses.Reserve(client, now)
	if wait := own.DelayFrom(now); wait > 0 {
		own.CancelAt(now)
		return wait
	}
	all := g.spread.Reserve(sendtoken.AddressOf(client), now)
	if wait := all.DelayFrom(now); wait > 0 {
		all.CancelAt(now)
		own.CancelAt(now)
		return wait
	}
	return 0
}

// addressPlace takes one of client's places in flight (an address's, or a sendtoken.Key's) and
// one of its address's. It returns their release, to call once, or false, taking nothing, when
// the client has address_max_in_flight already or its address spreadPlaces.
func (g *gate) addressPlace(client string) (func(), bool) {
	address := sendtoken.AddressOf(client)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held[client] >= g.perAddress || g.spreadHeld[address] >= g.spreadPlaces {
		return nil, false
	}
	g.held[client]++
	g.spreadHeld[address]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.held[client]--; g.held[client] == 0 {
			delete(g.held, client)
		}
		if g.spreadHeld[address]--; g.spreadHeld[address] == 0 {
			delete(g.spreadHeld, address)
		}
	}, true
}

// enter takes the pod's room for a request at now whose body is length bytes, -1 when unknown
// (no larger than the cap: a larger Content-Length is refused before): a place in flight, the
// body's bytes and a token of the pod's bucket, in that order. It returns their release, or
// false, holding and spending nothing, when any is full: the token, which can't be given back,
// is taken only once the rest is held.
func (g *gate) enter(length int64, now time.Time) (func(), bool) {
	if length < 0 {
		length = g.maxBody
	}
	if !g.inFlight.TryAcquire(1) {
		return nil, false
	}
	release := func() {
		g.bytes.Release(length)
		g.inFlight.Release(1)
	}
	if !g.bytes.TryAcquire(length) {
		g.inFlight.Release(1)
		return nil, false
	}
	if !g.requests.AllowN(now, 1) {
		release()
		return nil, false
	}
	return release, true
}
