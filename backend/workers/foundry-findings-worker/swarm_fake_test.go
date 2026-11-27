package foundryfindingsworker

import (
	"context"
	"sync"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/findings"
)

func errNotConfigured() error { return ai.ErrNotConfigured }
func errProRequired() error   { return ai.ErrProRequired }

// scriptedSwarm is the model half as a test scripts it.
type scriptedSwarm struct {
	mu      sync.Mutex
	allowed error
	run     func(ctx context.Context, env Env, in RunIn) (RunOut, error)
	hunt    func(ctx context.Context, env Env, in HuntIn) (HuntOut, error)
	refute  func(ctx context.Context, env Env, in RefuteIn) (RefuteOut, error)
	// candidate scripts the refuter of one agent candidate (a Watch that promoted); nil concedes.
	candidate  func(ctx context.Context, env Env, in RefuteCandidateIn) (RefuteCandidateOut, error)
	candidates int

	runs, hunts, refutes int
	lastRun              RunIn
	lastHunt             HuntIn
}

func (s *scriptedSwarm) Allowed(ai.Resolved) error { return s.allowed }

func (s *scriptedSwarm) Run(ctx context.Context, env Env, in RunIn) (RunOut, error) {
	s.mu.Lock()
	s.runs++
	s.lastRun = in
	s.mu.Unlock()
	if s.run == nil {
		return RunOut{End: "done"}, nil
	}
	return s.run(ctx, env, in)
}

func (s *scriptedSwarm) Hunt(ctx context.Context, env Env, in HuntIn) (HuntOut, error) {
	s.mu.Lock()
	s.hunts++
	s.lastHunt = in
	s.mu.Unlock()
	if s.hunt == nil {
		return HuntOut{End: "done"}, nil
	}
	return s.hunt(ctx, env, in)
}

func (s *scriptedSwarm) RefuteCandidate(ctx context.Context, env Env, in RefuteCandidateIn) (RefuteCandidateOut, error) {
	s.mu.Lock()
	s.candidates++
	s.mu.Unlock()
	if s.candidate == nil {
		return RefuteCandidateOut{Outcome: findings.Conceded{}, End: "done"}, nil
	}
	return s.candidate(ctx, env, in)
}

func (s *scriptedSwarm) RefuteLeads(ctx context.Context, env Env, in RefuteIn) (RefuteOut, error) {
	s.mu.Lock()
	s.refutes++
	s.mu.Unlock()
	if s.refute == nil {
		return RefuteOut{End: "done"}, nil
	}
	return s.refute(ctx, env, in)
}
