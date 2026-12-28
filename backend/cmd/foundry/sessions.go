package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/helixdb/helix-foundry/backend/host/local/directory"
)

// sweepSessionsEvery is how often a team install deletes sessions that ran
// out.
const sweepSessionsEvery = time.Hour

// sessionSweeper deletes a team install's sessions that ran out, every
// every, a thousand at a time.
type sessionSweeper struct {
	dir    *directory.Store
	idle   time.Duration
	every  time.Duration
	logger *slog.Logger
}

func (s *sessionSweeper) Name() string { return "session-sweeper" }

func (s *sessionSweeper) Start(ctx context.Context) error {
	tick := time.NewTicker(s.every)
	defer tick.Stop()
	for {
		for {
			n, err := s.dir.DeleteExpiredSessions(ctx, s.idle, time.Now(), 1000)
			if err != nil && ctx.Err() == nil {
				s.logger.Warn("delete expired sessions", "err", err)
			}
			if err != nil || n < 1000 {
				break
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func (s *sessionSweeper) Stop(context.Context) error { return nil }
