package foundrysyncworker

import (
	"context"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
)

// sweepGateway tidies what Helix Gateways pushed to SharePoint Server
// connections, each tick (store.SweepGateway): the text and tombstones a
// sync has published, deleted connections' rows and tokens, and old client
// tokens and unfinished snapshots, sweepBatch rows a statement. It is safe
// to repeat, and a failure waits for the next tick.
func (t *Task) sweepGateway(ctx context.Context) {
	n, err := t.queue.SweepGateway(ctx, t.now(), sweepBatch)
	if err != nil {
		log.From(ctx).Error("sweep SharePoint Server pushes failed", "err", err)
		return
	}
	gatewaySwept.Add(float64(n))
}
