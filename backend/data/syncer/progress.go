package syncer

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// progressEvery is how often, at most, an attempt records that it is
// reading: a read of a row a second and one of a million write the sync's
// row as often, so a fast sync doesn't load the database.
const progressEvery = 30 * time.Second

// progressTimeout bounds one write of progress, which the read waits for.
const progressTimeout = 5 * time.Second

// progress records how far a sync's attempt is (MarkConnectorSyncProgress):
// as rows arrive, at the first row and then at the first row at least
// progressEvery after the last write, and at once when its table or report
// wait changes. It holds counts and a table name only, never a row, a cursor
// or an address. A write that fails is logged and the read goes on: progress
// tells a person the sync is alive, and losing a write of it must never fail
// the sync. A lost lease is left to the writes that guard the sync's tables.
//
// The row writers a kind writes through call read, without a context, so
// progress keeps the read's: it lives exactly as long as the read.
type progress struct {
	ctx  context.Context
	s    *Syncer
	sync *model.ConnectorSync
	// next is when, in Unix nanoseconds, a row next writes progress; 0
	// before the first row. A kind may write from several goroutines.
	next atomic.Int64
	rows atomic.Int64
	// mu guards state and orders its writes.
	mu    sync.Mutex
	state model.ConnectorSyncState
}

// read notes that the source gave a row; nil notes nothing.
func (p *progress) read() {
	if p == nil {
		return
	}
	p.rows.Add(1)
	now := p.s.now()
	next := p.next.Load()
	if now.UnixNano() < next || !p.next.CompareAndSwap(next, now.Add(progressEvery).UnixNano()) {
		return
	}
	p.write(true, nil)
}

// update changes the state and writes it at once; nil changes nothing.
func (p *progress) update(change func(*model.ConnectorSyncState)) {
	if p != nil {
		p.write(false, change)
	}
}

func (p *progress) write(read bool, change func(*model.ConnectorSyncState)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil {
		return // cancelled or stopping: the read ends, nothing left to say
	}
	if change != nil {
		change(&p.state)
	}
	p.state.RowsRead = p.rows.Load()
	ctx, cancel := context.WithTimeout(p.ctx, progressTimeout)
	defer cancel()
	if err := p.s.DB.MarkConnectorSyncProgress(ctx, p.sync.ID, leaseOwner(p.sync), p.state, read); err != nil &&
		!errors.Is(err, foundrystore.ErrNotFound) && p.ctx.Err() == nil {
		log.From(p.ctx).Warn("recording a sync's progress failed", "sync", p.sync.ID, "err", err)
	}
}
