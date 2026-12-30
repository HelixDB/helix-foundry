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
// Its rows are those the source gave the attempt, each time it gave one: a
// row the kind reads only to size a table, drops, merges or leaves out with
// its table counts, and one read from the source again counts again, so it
// can pass the rows the sync writes. A row a kind stages counts as it is
// staged (Staged), not when it is written from there (Replay).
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
	// replaying is true while the rows written were noted already (Replay).
	replaying atomic.Bool
	// mu guards state and orders its writes.
	mu    sync.Mutex
	state model.ConnectorSyncState
}

// read notes a row written; nil, or a row of a Replay, notes nothing.
func (p *progress) read() {
	if p != nil && !p.replaying.Load() {
		p.Staged()
	}
}

// Replay runs write, whose rows were noted as they were staged
// (connector.Staging). A kind replays with no other read going on.
func (p *progress) Replay(write func() error) error {
	p.replaying.Store(true)
	defer p.replaying.Store(false)
	return write()
}

// Staged notes that the source gave a row (connector.Staging).
func (p *progress) Staged() {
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
