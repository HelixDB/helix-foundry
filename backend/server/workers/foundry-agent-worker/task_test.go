package foundryagentworker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/slack"
	"github.com/helixdb/helix-foundry/backend/slack/slackuser"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// queue hands out its turns once each and records how they were settled.
type queue struct {
	mu       sync.Mutex
	pending  []*model.FoundryAgentTurn
	settled  map[string]model.FoundryAgentTurnOutcome
	events   map[string][]json.RawMessage
	claimed  int
	renewErr error
}

func (q *queue) ClaimFoundryAgentTurn(context.Context, string, model.FoundryAgentClaim) (*model.FoundryAgentTurn, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.claimed++
	if len(q.pending) == 0 {
		return nil, nil
	}
	t := q.pending[0]
	q.pending = q.pending[1:]
	return t, nil
}

func (q *queue) RenewFoundryAgentTurnLease(context.Context, string, string, time.Duration) error {
	return q.renewErr
}

func (q *queue) AppendFoundryAgentEvents(_ context.Context, id, _ string, events []json.RawMessage) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.events[id] = append(q.events[id], events...)
	return nil
}

func (q *queue) SettleFoundryAgentTurn(_ context.Context, id, _ string, o model.FoundryAgentTurnOutcome) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := o.Validate(); err != nil {
		return err
	}
	q.settled[id] = o
	return nil
}

// fakeRunner ends each attempt with err, or refused where it names a refusal.
type fakeRunner struct {
	err     error
	refused *llm.Refusal
}

func (r fakeRunner) Run(context.Context, *model.FoundryAgentTurn) (*agent.Attempt, error) {
	if r.refused != nil {
		return &agent.Attempt{Steps: 2, Stop: agent.StopRefused, Refusal: *r.refused}, r.err
	}
	return &agent.Attempt{Steps: 2, Spend: model.FoundryGraphJobSpend{USDMicros: 700}, Stop: agent.StopAnswered}, r.err
}

// titles records the turns it was asked to title.
type titles struct {
	mu    sync.Mutex
	turns []string
}

func (w *titles) Write(_ context.Context, turn *model.FoundryAgentTurn) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.turns = append(w.turns, turn.ID)
	return true
}

func newTask(err error) (*Task, *queue) {
	q := &queue{settled: map[string]model.FoundryAgentTurnOutcome{}, events: map[string][]json.RawMessage{}}
	foundry := config.Defaults().Foundry
	foundry.Agent.Enabled = true
	return &Task{cfg: foundry.Agent, limits: func(time.Time) config.Foundry { return foundry }, queue: q, runner: fakeRunner{err: err}, workerID: "w1", now: time.Now,
		slots: make(chan struct{}, 2), titles: &titles{}}, q
}

func turn(attempts int) *model.FoundryAgentTurn {
	return &model.FoundryAgentTurn{ID: "t1", Attempts: attempts}
}

func TestProcessSettlesHowTheAttemptEnded(t *testing.T) {
	ctx := context.Background()
	t.Run("done, with what it spent", func(t *testing.T) {
		task, q := newTask(nil)
		task.process(ctx, turn(1))
		assert.Equal(t, model.FoundryAgentTurnOutcome{Status: model.FoundryAgentTurnDone, Steps: 2, Spend: model.FoundryGraphJobSpend{USDMicros: 700}}, q.settled["t1"])
	})
	t.Run("a permanent failure says why and fails", func(t *testing.T) {
		task, q := newTask(&agent.Failure{Message: "No AI provider", Permanent: true})
		task.process(ctx, turn(1))
		assert.Equal(t, model.FoundryAgentTurnFailed, q.settled["t1"].Status)
		assert.EqualValues(t, 700, q.settled["t1"].Spend.USDMicros, "what it spent is charged")
		require.Len(t, q.events["t1"], 1)
		assert.Contains(t, string(q.events["t1"][0]), `"type":"finished"`)
		assert.Contains(t, string(q.events["t1"][0]), "No AI provider")
	})
	t.Run("another failure is retried", func(t *testing.T) {
		task, q := newTask(errors.New("provider down"))
		task.process(ctx, turn(1))
		assert.NotNil(t, q.settled["t1"].RetryAt)
		assert.False(t, q.settled["t1"].Uncounted)
	})
	t.Run("until its attempts are spent", func(t *testing.T) {
		task, q := newTask(errors.New("provider down"))
		task.process(ctx, turn(task.cfg.MaxAttempts))
		assert.Equal(t, model.FoundryAgentTurnFailed, q.settled["t1"].Status)
		task.process(ctx, turn(task.cfg.MaxAttempts+1))
		assert.Contains(t, q.settled["t1"].Error, "stopped without finishing")
	})
	t.Run("a stopping worker gives the attempt back", func(t *testing.T) {
		task, q := newTask(errors.New("cancelled"))
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		task.process(stopped, turn(1))
		assert.True(t, q.settled["t1"].Uncounted)
	})
	t.Run("a lost turn settles nothing", func(t *testing.T) {
		task, q := newTask(agent.ErrLost)
		task.process(ctx, turn(1))
		assert.NotContains(t, q.settled, "t1")
		task, q = newTask(nil)
		q.renewErr = foundrystore.ErrNotFound
		task.cfg.Lease = 30 * time.Millisecond
		task.runner = slowRunner{}
		task.process(ctx, turn(1))
		assert.NotContains(t, q.settled, "t1")
	})
}

// A turn whose model declined is counted by the category its provider gave,
// and ends done.
func TestProcessCountsRefusals(t *testing.T) {
	for refusal, category := range map[llm.Refusal]string{llm.RefusalCyber: "cyber", "": "none"} {
		task, q := newTask(nil)
		task.runner = fakeRunner{refused: &refusal}
		before := testutil.ToFloat64(refusals.WithLabelValues(category))
		task.process(context.Background(), turn(1))
		assert.InDelta(t, before+1, testutil.ToFloat64(refusals.WithLabelValues(category)), 0, category)
		assert.Equal(t, model.FoundryAgentTurnDone, q.settled["t1"].Status)
	}
}

// A message's turn that ends done is titled, beside the turns; one that
// failed, or another kind's, isn't.
func TestProcessTitlesAMessageThatEndedDone(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		kind   model.FoundryAgentTurnKind
		err    error
		titled bool
	}{
		{"a message done", model.FoundryAgentTurnMessage, nil, true},
		{"a message failed", model.FoundryAgentTurnMessage, &agent.Failure{Message: "no", Permanent: true}, false},
		{"an action's result done", model.FoundryAgentTurnActionResult, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			task, _ := newTask(c.err)
			tt := turn(1)
			tt.Kind = c.kind
			task.process(ctx, tt)
			task.running.Wait()
			written := task.titles.(*titles).turns
			if c.titled {
				assert.Equal(t, []string{"t1"}, written)
			} else {
				assert.Empty(t, written)
			}
		})
	}
}

// slowRunner runs until its context ends.
type slowRunner struct{}

func (slowRunner) Run(ctx context.Context, _ *model.FoundryAgentTurn) (*agent.Attempt, error) {
	<-ctx.Done()
	return &agent.Attempt{}, ctx.Err()
}

func TestDrainClaimsWhileASlotIsFree(t *testing.T) {
	task, q := newTask(nil)
	q.pending = []*model.FoundryAgentTurn{{ID: "a", Attempts: 1}, {ID: "b", Attempts: 1}}
	task.drain(context.Background())
	task.running.Wait()
	assert.Len(t, q.settled, 2)
}

func TestOffItClaimsNothing(t *testing.T) {
	cfg := config.Defaults()
	cfg.Foundry.Agent.HTTP.Listen = ""
	task, err := New(Deps{Cfg: &cfg})
	require.NoError(t, err, "off, it needs neither store nor sessions")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, task.Start(ctx))
	assert.Nil(t, task.queue)

	cfg.Foundry.Agent.Enabled = true
	_, err = New(Deps{Cfg: &cfg})
	assert.Error(t, err, "on, it needs a session host")
}

func TestClaimKeepsAutomationsApart(t *testing.T) {
	task, _ := newTask(nil)
	foundry := task.limits(task.now())
	foundry.Automations.MonthlyUSD, foundry.Automations.MaxRunning = 7, 1
	task.limits = func(time.Time) config.Foundry { return foundry }
	claim := task.claim()
	require.Equal(t, task.cfg.MonthlyMicros(), claim.Limits.CapMicros)
	require.EqualValues(t, 7_000_000, claim.Automations.CapMicros, "automations' turns spend a budget of their own")
	require.Equal(t, 1, claim.Automations.Running)
	require.Equal(t, claim.Limits.Since, claim.Automations.Since)
}

// fakeWaker records the sweeps it was asked for.
type fakeWaker struct{ before []time.Time }

func (w *fakeWaker) WakeHeldFoundryAgentThreads(_ context.Context, before time.Time) (int64, error) {
	w.before = append(w.before, before)
	return 0, nil
}

// The sweep wakes threads whose held messages waited past a click's run.
func TestWakeHeldSweepsPastAClicksRun(t *testing.T) {
	task, _ := newTask(nil)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	w := &fakeWaker{}
	task.held, task.now = w, func() time.Time { return now }
	task.wakeHeld(context.Background())
	require.Len(t, w.before, 1)
	assert.Equal(t, now.Add(-model.FoundryAgentExecutingFor), w.before[0])
}

// noSessions opens no session: New only keeps it.
type noSessions struct{}

func (noSessions) Session(context.Context, ports.Actor, integration.ConfirmMode) (integration.Session, error) {
	return integration.Session{}, errors.New("no sessions")
}

// people says no one is a member: New only keeps it.
type people struct{}

func (people) Member(context.Context, string, string) (ports.Member, error) {
	return ports.Member{}, nil
}
func (people) MayManageAI(context.Context, string, string) bool    { return false }
func (people) DisplayName(context.Context, string) (string, error) { return "", nil }

// With foundry.slack.user_search on, Founder searches Slack as its people,
// which needs the host's people and the connectors' keyring; off, it
// searches nothing.
func TestNewSearchesSlackOnlyWhenOn(t *testing.T) {
	cfg := config.Defaults()
	cfg.Foundry.Agent.Enabled = true
	cfg.Foundry.AI.Default = config.AIDefault{Provider: "anthropic", APIKey: "sk-ant-helix-0123456789", Models: config.AIModels{
		Draft: "claude-opus-5-5", Ask: "claude-sonnet-5-5", Extract: "claude-haiku-5-5", Verify: "claude-sonnet-5-5"}}
	d := Deps{Cfg: &cfg, DB: foundrystore.Unimplemented{}, Sessions: noSessions{}, People: people{}}
	task, err := New(d)
	require.NoError(t, err)
	assert.Nil(t, task.runner.(*agent.Runner).SlackSearch, "off")

	cfg.Foundry.Slack.Enabled, cfg.Foundry.Slack.UserSearch = true, config.SlackUserSearchLegacy
	_, err = New(d)
	assert.ErrorContains(t, err, "keyring", "a token is opened with the connectors' keyring")
	cfg.Foundry.Connectors.CurrentKeyID = "k1"
	cfg.Foundry.Connectors.CurrentKey = "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE="
	d.People = nil
	_, err = New(d)
	assert.ErrorContains(t, err, "people", "membership is asked at every search")
	d.People = people{}
	task, err = New(d)
	require.NoError(t, err)
	assert.Equal(t, slack.LegacySearch, task.runner.(*agent.Runner).SlackSearch.(slackuser.Search).API, "the method the setting names")
	cfg.Foundry.Slack.UserSearch = config.SlackUserSearchRealtime
	task, err = New(d)
	require.NoError(t, err)
	assert.Equal(t, slack.RealtimeSearch, task.runner.(*agent.Runner).SlackSearch.(slackuser.Search).API)

	cfg.Foundry.Slack.Enabled = false
	task, err = New(d)
	require.NoError(t, err)
	assert.Nil(t, task.runner.(*agent.Runner).SlackSearch, "the Slack bot off, its search is too")
}

// sweeps counts the sweeps of threads that read Gmail.
type sweeps struct {
	mu     sync.Mutex
	limits []int
	err    error
	swept  chan struct{}
}

func (s *sweeps) SweepFoundryGmail(_ context.Context, limit int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limits = append(s.limits, limit)
	select {
	case s.swept <- struct{}{}:
	default:
	}
	return 1, s.err
}

// With a workspace on foundry.gmail's list, Founder reads its people's mail as
// them, which needs the host's people and the connectors' keyring; with none,
// it reads no one's.
func TestNewReadsMailOnlyForListedWorkspaces(t *testing.T) {
	cfg := config.Defaults()
	cfg.Foundry.Agent.Enabled = true
	cfg.Foundry.AI.Default = config.AIDefault{Provider: "anthropic", APIKey: "sk-ant-helix-0123456789", Models: config.AIModels{
		Draft: "claude-opus-5-5", Ask: "claude-sonnet-5-5", Extract: "claude-haiku-5-5", Verify: "claude-sonnet-5-5"}}
	d := Deps{Cfg: &cfg, DB: foundrystore.Unimplemented{}, Sessions: noSessions{}, People: people{}}
	task, err := New(d)
	require.NoError(t, err)
	assert.Nil(t, task.runner.(*agent.Runner).Mail, "no list is no one")

	cfg.Foundry.Gmail = config.GmailConfig{Workspaces: []string{"ws-1"}, ClientID: "id", ClientSecret: "secret", SiteURL: "https://foundry.example.com"}
	_, err = New(d)
	assert.ErrorContains(t, err, "keyring")
	cfg.Foundry.Connectors.CurrentKeyID = "k1"
	cfg.Foundry.Connectors.CurrentKey = "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE="
	d.People = nil
	_, err = New(d)
	assert.ErrorContains(t, err, "people")
	d.People = people{}
	task, err = New(d)
	require.NoError(t, err)
	mail := task.runner.(*agent.Runner).Mail
	assert.True(t, mail.Offered("ws-1"))
	assert.False(t, mail.Offered("ws-2"))
}

// What Founder's reading of mail left is erased whether or not Founder, or
// Gmail, is on.
func TestSweepsMailWithFounderOff(t *testing.T) {
	cfg := config.Defaults()
	cfg.Foundry.Agent.Enabled = false
	task, err := New(Deps{Cfg: &cfg, DB: foundrystore.Unimplemented{}})
	require.NoError(t, err)
	require.NotNil(t, task.mail, "the store sweeps")
	s := &sweeps{swept: make(chan struct{}, 1), err: errors.New("down")}
	task.mail = s
	task.cfg.HTTP.Listen = "127.0.0.1:0"
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- task.Start(ctx) }()
	select {
	case <-s.swept:
	case <-time.After(10 * time.Second):
		t.Error("nothing was swept")
	}
	cancel()
	require.NoError(t, task.Stop(context.Background()))
	<-done
	assert.Equal(t, maxSweptMail, s.limits[0])

	none, err := New(Deps{Cfg: &cfg})
	require.NoError(t, err)
	assert.Nil(t, none.mail, "without a store there is nothing to sweep")
}

// The failure of a turn whose thread read mail is logged by its class: the
// provider's words may quote the prompt.
func TestAMailTurnsFailureIsLoggedByClass(t *testing.T) {
	failure := &agent.Failure{Message: "The model provider refused Founder's call", Permanent: true, Err: errors.New("invalid prompt: canary-body")}
	for mailRead, quoted := range map[bool]bool{true: false, false: true} {
		var lines bytes.Buffer
		ctx := log.Into(context.Background(), slog.New(slog.NewJSONHandler(&lines, nil)))
		task, _ := newTask(nil)
		task.runner = mailRunner{err: failure, mailRead: mailRead}
		task.process(ctx, &model.FoundryAgentTurn{ID: "turn-1", Attempts: 1})
		assert.Contains(t, lines.String(), failure.Message)
		assert.Equal(t, quoted, strings.Contains(lines.String(), "canary-body"), "read mail: %v", mailRead)
	}
}

type mailRunner struct {
	err      error
	mailRead bool
}

func (r mailRunner) Run(context.Context, *model.FoundryAgentTurn) (*agent.Attempt, error) {
	return &agent.Attempt{MailRead: r.mailRead}, r.err
}

// A failure that says when to try again is tried then, its attempt given
// back; any other after the worker's own wait.
func TestAnUncountedFailureWaitsAsLongAsItSays(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, after := range []time.Duration{0, 10 * time.Minute} {
		task, q := newTask(&agent.Failure{Message: "waiting", Uncounted: true, After: after})
		task.now = func() time.Time { return now }
		task.process(context.Background(), turn(task.cfg.MaxAttempts))
		end := q.settled["t1"]
		require.NotNil(t, end.RetryAt)
		assert.Equal(t, now.Add(cmp.Or(after, task.cfg.RetryBackoff)), *end.RetryAt)
		assert.True(t, end.Uncounted)
	}
}

// From the day the AI a plan includes decides, people's turns and agents' have
// no month to spend, and what may run at once stays.
func TestClaimHasNoMonthOnceTheAllowanceDecides(t *testing.T) {
	task, _ := newTask(nil)
	cfg := config.Defaults()
	cfg.Billing = allowancetest.Billing()
	cfg.Billing.AllowanceFrom = task.now().Add(time.Hour)
	task.limits = cfg.FoundryAt
	before := task.claim()
	assert.Equal(t, cfg.Foundry.Agent.MonthlyMicros(), before.Limits.CapMicros)
	task.now = func() time.Time { return cfg.Billing.AllowanceFrom }
	claim := task.claim()
	assert.Equal(t, model.NoCap, claim.Limits.CapMicros)
	assert.Equal(t, model.NoCap, claim.Automations.CapMicros)
	assert.Equal(t, before.Limits.Running, claim.Limits.Running)
	assert.Equal(t, before.Limits.PerHour, claim.Limits.PerHour)
}
