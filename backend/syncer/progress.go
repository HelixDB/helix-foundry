package syncer

import (
	"context"
	"errors"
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

// progress records, as rows arrive from the source, that a sync's attempt
// is reading (MarkConnectorSyncProgress): at the first row, then at the
// first row at least progressEvery after the last write. It holds a time
// only, never a row, a cursor or an address. A write that fails is logged
// and the read goes on: progress tells a person the sync is alive, and
// losing a write of it must never fail the sync. A lost lease is left to
// the writes that guard the sync's tables.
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
}

// read notes that the source gave a row; nil notes nothing.
func (p *progress) read() {
	if p == nil {
		return
	}
	now := p.s.now()
	next := p.next.Load()
	if now.UnixNano() < next || !p.next.CompareAndSwap(next, now.Add(progressEvery).UnixNano()) {
		return
	}
	ctx, cancel := context.WithTimeout(p.ctx, progressTimeout)
	defer cancel()
	if err := p.s.DB.MarkConnectorSyncProgress(ctx, p.sync.ID, leaseOwner(p.sync)); err != nil &&
		!errors.Is(err, foundrystore.ErrNotFound) {
		log.From(p.ctx).Warn("recording a sync's progress failed", "sync", p.sync.ID, "err", err)
	}
}
