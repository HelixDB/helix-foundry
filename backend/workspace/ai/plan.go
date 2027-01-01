package ai

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"

	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
)

// ErrProRequired is a hosted workspace running on its own provider while
// on no plan that allows one (Foundry Pro or Max): it left the plan after
// an owner saved the provider. Its model work stops until an owner upgrades
// or goes back to Helix's Claude.
var ErrProRequired = errors.New("ai: bringing your own model key needs Foundry Pro")

// PlanTTL is how long a workspace's plan is kept once read, as long as the
// site caches it: a workspace that leaves Pro stops running on its own key
// within it.
const PlanTTL = time.Minute

// PlanReader reads a workspace's Foundry plan; the host's ports.PlanReader
// is one.
type PlanReader interface {
	Status(ctx context.Context, workspaceID string) (foundryplan.Status, error)
}

// Plans reads workspaces' plans and keeps each answer for PlanTTL, so a
// settings page polling a probe, and every model call's resolution and
// admission, don't each ask the host. A kept plan may only let something
// through: a caller about to refuse reads it again, so an upgrade counts at
// once, in every process. A failed read isn't kept.
//
// A nil Plans, like one of a nil reader, is a deployment that sells no plan.
type Plans struct {
	reader PlanReader
	now    func() time.Time
	mu     sync.Mutex
	// kept holds only the plans read within the last PlanTTL.
	kept map[string]keptPlan
}

type keptPlan struct {
	status foundryplan.Status
	at     time.Time
}

// NewPlans reads plans through reader; a nil reader sells none.
func NewPlans(reader PlanReader) *Plans {
	return &Plans{reader: reader, now: time.Now, kept: map[string]keptPlan{}}
}

// Sells reports whether workspaces have plans to read.
func (p *Plans) Sells() bool { return p != nil && p.reader != nil }

// Kept is workspaceID's plan as it was read within the last PlanTTL; ok is
// false when it wasn't.
func (p *Plans) Kept(workspaceID string) (status foundryplan.Status, ok bool) {
	if !p.Sells() {
		return foundryplan.Status{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	kept, ok := p.kept[workspaceID]
	if !ok || p.now().Sub(kept.at) >= PlanTTL {
		return foundryplan.Status{}, false
	}
	return kept.status, true
}

// Read is workspaceID's plan as the host says it now, where the deployment
// Sells any.
func (p *Plans) Read(ctx context.Context, workspaceID string) (foundryplan.Status, error) {
	now := p.now()
	status, err := p.reader.Status(ctx, workspaceID)
	if err != nil {
		return foundryplan.Status{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.kept, func(_ string, kept keptPlan) bool { return now.Sub(kept.at) >= PlanTTL })
	p.kept[workspaceID] = keptPlan{status: status, at: now}
	return status, nil
}

// Sold reports whether workspaceID is on a sold plan, Pro or above, which
// lets it bring its own model provider.
func (p *Plans) Sold(ctx context.Context, workspaceID string) (bool, error) {
	if !p.Sells() {
		return false, nil
	}
	if status, ok := p.Kept(workspaceID); ok && status.Plan.Sold() {
		return true, nil
	}
	status, err := p.Read(ctx, workspaceID)
	if err != nil {
		return false, err
	}
	return status.Plan.Sold(), nil
}
