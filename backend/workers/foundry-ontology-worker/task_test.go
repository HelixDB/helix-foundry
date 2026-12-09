package foundryontologyworker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agentquestion"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/ontologygen"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/ports"
	"github.com/helixdb/helix-foundry/backend/sample"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// queue hands out its generations in order and records what each attempt
// ended with. spent is what the workspace's loads spent this month, and
// spendErr what summing it fails with.
type queue struct {
	mu        sync.Mutex
	pending   []*model.OntologyGeneration
	outcomes  map[string]model.OntologyGenerationOutcome
	renewals  int
	loseLease bool
	spent     int64
	spendErr  error
	// since is the month the last sum began at.
	since time.Time
	// waiting are the generations waiting for answers, answered what each
	// was answered with, and answerErr what answering fails with.
	waiting   []*model.OntologyGeneration
	answered  map[string][]agentquestion.Answer
	answerErr error
	// askedBefore is the time the last listing of overdue ones was cut at.
	askedBefore time.Time
	// progress is what each generation's attempts reported, in order.
	progress map[string][]model.OntologyGenerationProgress
	// claimed are the generations claimed, in order.
	claimed []string
}

func (q *queue) ListOntologyGenerationsAskedBefore(_ context.Context, asked time.Time, limit int) ([]*model.OntologyGeneration, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.askedBefore = asked
	var out []*model.OntologyGeneration
	for _, gen := range q.waiting {
		if gen.Questions.AskedAt.Before(asked) && len(out) < limit {
			out = append(out, gen)
		}
	}
	return out, nil
}

func (q *queue) AnswerOntologyGeneration(_ context.Context, _, id string, draftRev uint64, answers []agentquestion.Answer) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.answerErr != nil {
		return q.answerErr
	}
	if q.answered == nil {
		q.answered = map[string][]agentquestion.Answer{}
	}
	for _, gen := range q.waiting {
		if gen.ID == id && gen.Questions.DraftRev == draftRev {
			q.answered[id] = answers
			return nil
		}
	}
	return store.ErrNotFound
}

func (q *queue) SumFoundryGraphJobSpend(_ context.Context, _ string, since time.Time) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.since = since
	return q.spent, q.spendErr
}

// ClaimOntologyGeneration hands out the lane's first pending generation:
// revisions in theirs, drafts in the other, either in the one lane.
func (q *queue) ClaimOntologyGeneration(_ context.Context, _ string, _ time.Duration, lane model.OntologyGenerationLane) (*model.OntologyGeneration, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := slices.IndexFunc(q.pending, func(gen *model.OntologyGeneration) bool {
		return lane == model.OntologyAnyLane || (gen.Input.Revise != nil) == (lane == model.OntologyRevisionLane)
	})
	if i < 0 {
		return nil, nil
	}
	next := q.pending[i]
	q.pending = slices.Delete(q.pending, i, i+1)
	q.claimed = append(q.claimed, next.ID)
	return next, nil
}

func (q *queue) SetOntologyGenerationProgress(_ context.Context, id, _ string, p model.OntologyGenerationProgress) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.progress == nil {
		q.progress = map[string][]model.OntologyGenerationProgress{}
	}
	q.progress[id] = append(q.progress[id], p)
	return nil
}

func (q *queue) RenewOntologyGenerationLease(context.Context, string, string, time.Duration) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.renewals++
	if q.loseLease {
		return store.ErrNotFound
	}
	return nil
}

func (q *queue) FinishOntologyGeneration(_ context.Context, id, _ string, outcome model.OntologyGenerationOutcome) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.outcomes[id] = outcome
	return nil
}

type generatorFunc func(ctx context.Context, gen *model.OntologyGeneration) (ontologygen.Result, error)

func (f generatorFunc) Run(ctx context.Context, gen *model.OntologyGeneration, report ontologyagent.Report) (ontologygen.Result, error) {
	report(ctx, model.OntologyGenerationProgress{Phase: model.GenerationPreparing})
	return f(ctx, gen)
}

// settle drains until nothing is left to claim, waiting out every attempt
// it started.
func (t *Task) settle(ctx context.Context) {
	for t.running.Wait(); t.drain(ctx); t.running.Wait() {
	}
}

var now = time.Date(2026, time.October, 17, 12, 0, 0, 0, time.UTC)

func newTask(q *queue, g generatorFunc) *Task {
	cfg := config.OntologyConfig{Lease: 30 * time.Millisecond, Timeout: time.Minute, MaxAttempts: 3, AnswerDays: 7, MaxQuestionRounds: 3, Concurrency: 1}
	return &Task{
		cfg: cfg, lanes: lanes(cfg),
		graph: config.GraphConfig{MonthlyUSD: 100, MaxJobUSD: 20},
		queue: q, generator: g, workerID: "worker-1", now: func() time.Time { return now },
	}
}

func newQueue(gens ...*model.OntologyGeneration) *queue {
	return &queue{pending: gens, outcomes: map[string]model.OntologyGenerationOutcome{}}
}

func spent(err error) generatorFunc {
	return func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
		return ontologygen.Result{Format: model.OntologyFormatFoundryV1, Definition: []byte(`{"entities":[]}`), Model: "claude-opus-5-5",
			InputTokens: 900, OutputTokens: 90}, err
	}
}

func TestFoundryOntologyWorker(t *testing.T) {
	// A turn that asked stores no version: the generation waits for the
	// answers, with the state to carry on from.
	t.Run("leaves a generation that asked waiting for answers", func(t *testing.T) {
		asked := &model.OntologyGenerationAsked{State: []byte(`{"draft":{"rev":2}}`), DraftRev: 2,
			Questions: []model.OntologyQuestion{{Question: agentquestion.Question{ID: "q1", Text: "Is a customer an account?", Blocking: true}}}}
		q := newQueue(&model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1,
			Input: model.OntologyGenerationInput{LoadWhenReady: true}})
		newTask(q, func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
			return ontologygen.Result{Format: model.OntologyFormatAgentBundle, Asked: asked, Model: "claude-opus-5-5", InputTokens: 900}, nil
		}).settle(context.Background())
		got := q.outcomes["g1"]
		if got.Status != model.OntologyGenerationNeedsInput || got.Asked != asked || got.Result != nil || got.Load != nil || got.RetryAt != nil ||
			got.InputTokens != 900 {
			t.Fatalf("outcome = %+v", got)
		}
	})

	// Each answer pays for a turn, so asking again after the last round
	// fails the generation, and asking before it waits again.
	t.Run("fails a generation that asks past its rounds of questions", func(t *testing.T) {
		asked := &model.OntologyGenerationAsked{State: []byte(`{}`), DraftRev: 9,
			Questions: []model.OntologyQuestion{{Question: agentquestion.Question{ID: "q9", Text: "And now?", Blocking: true}}}}
		for round, want := range map[int]model.OntologyGenerationStatus{2: model.OntologyGenerationNeedsInput, 3: model.OntologyGenerationFailed} {
			q := newQueue(&model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1,
				Questions: &model.OntologyQuestions{Round: round, DraftRev: 8, Answers: []agentquestion.Answer{{QuestionID: "q8", Text: "Yes"}}}})
			newTask(q, func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
				return ontologygen.Result{Asked: asked, InputTokens: 50}, nil
			}).settle(context.Background())
			got := q.outcomes["g1"]
			if got.Status != want || got.InputTokens != 50 || (want == model.OntologyGenerationFailed) != (got.Asked == nil) {
				t.Fatalf("round %d: outcome = %+v", round, got)
			}
		}
	})

	// Questions no one answers in foundry.ontology.answer_days take the
	// agent's defaults, so they never hold the ontology.
	t.Run("answers overdue questions with the agent's defaults", func(t *testing.T) {
		overdue := func(id string, askedAt time.Time) *model.OntologyGeneration {
			return &model.OntologyGeneration{ID: id, OntologyID: "ont-1", Status: model.OntologyGenerationNeedsInput,
				Questions: &model.OntologyQuestions{DraftRev: 3, AskedAt: askedAt, Asked: []model.OntologyQuestion{
					{Question: agentquestion.Question{ID: "q1", Text: "Is a customer an account?", Blocking: true}},
					{Question: agentquestion.Question{ID: "q2", Text: "How often?", Choice: &agentquestion.Choice{
						Options: []agentquestion.Option{{Label: "Monthly"}, {Label: "Yearly"}}, Multiple: true}, Recommended: "Monthly"}},
				}}}
		}
		q := newQueue()
		q.waiting = []*model.OntologyGeneration{overdue("g-old", now.Add(-8*24*time.Hour)), overdue("g-new", now.Add(-time.Hour))}
		newTask(q, spent(nil)).settle(context.Background())
		if !q.askedBefore.Equal(now.Add(-7 * 24 * time.Hour)) {
			t.Fatalf("listed those asked before %s", q.askedBefore)
		}
		// Left to the agent, which takes its recommended answers as its own.
		want := []agentquestion.Answer{{QuestionID: "q1", Left: true}, {QuestionID: "q2", Left: true}}
		if len(q.answered) != 1 || fmt.Sprint(q.answered["g-old"]) != fmt.Sprint(want) {
			t.Fatalf("answered = %v", q.answered)
		}

		// One answered or cancelled meanwhile, or a store that fails, leaves
		// the rest of the tick to run.
		for _, err := range []error{store.ErrNotFound, errors.New("db down")} {
			q := newQueue(&model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1})
			q.waiting, q.answerErr = []*model.OntologyGeneration{overdue("g-old", now.Add(-8*24*time.Hour))}, err
			newTask(q, spent(nil)).settle(context.Background())
			if q.outcomes["g1"].Status != model.OntologyGenerationSucceeded {
				t.Fatalf("%v: due generations still run, got %+v", err, q.outcomes)
			}
		}
	})

	// The draft is a generated version credited to whoever asked for it.
	t.Run("stores the draft of a successful generation", func(t *testing.T) {
		user := "user-1"
		q := newQueue(&model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1, RequestedByUserID: &user})
		newTask(q, spent(nil)).settle(context.Background())
		got := q.outcomes["g1"]
		v := got.Result
		if got.Status != model.OntologyGenerationSucceeded || v == nil || v.Source != model.OntologySourceGenerated ||
			v.Format != model.OntologyFormatFoundryV1 ||
			*v.GenerationID != "g1" || v.WorkspaceID != "ws-1" || v.OntologyID != "ont-1" || *v.CreatedByUserID != "user-1" || string(v.Definition) != `{"entities":[]}` {
			t.Fatalf("outcome = %+v, version = %+v", got, v)
		}
		if got.Model != "claude-opus-5-5" || got.InputTokens != 900 || got.OutputTokens != 90 {
			t.Fatalf("usage = %+v", got)
		}
	})
	// A version reads the sets its generation read: none when it read none,
	// which is a scope, not a legacy version's NULL.
	t.Run("stores the generation's document sets as the version's scope", func(t *testing.T) {
		q := newQueue(
			&model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1,
				Input: model.OntologyGenerationInput{DocumentSetIDs: []string{"set-a", "set-b"}}},
			&model.OntologyGeneration{ID: "g2", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1})
		newTask(q, spent(nil)).settle(context.Background())
		if v := q.outcomes["g1"].Result; v == nil || v.DocumentSetIDs == nil || strings.Join(*v.DocumentSetIDs, ",") != "set-a,set-b" {
			t.Fatalf("version = %+v", v)
		}
		if v := q.outcomes["g2"].Result; v == nil || v.DocumentSetIDs == nil || len(*v.DocumentSetIDs) != 0 {
			t.Fatalf("version = %+v", v)
		}
	})
	// An agent generation's draft keeps the format its generator wrote.
	t.Run("stores an agent draft as an agent bundle", func(t *testing.T) {
		q := newQueue(&model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", Attempts: 1})
		newTask(q, func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
			return ontologygen.Result{Format: model.OntologyFormatAgentBundle, Definition: []byte(`{"format":"agent_bundle"}`)}, nil
		}).settle(context.Background())
		if v := q.outcomes["g1"].Result; v == nil || v.Format != model.OntologyFormatAgentBundle || string(v.Definition) != `{"format":"agent_bundle"}` {
			t.Fatalf("version = %+v", v)
		}
	})
	t.Run("retries a transient failure with backoff and keeps its tokens", func(t *testing.T) {
		q := newQueue(&model.OntologyGeneration{ID: "g1", Attempts: 2})
		newTask(q, spent(&ontologygen.Failure{Message: "Claude is unavailable; Helix will retry"})).settle(context.Background())
		got := q.outcomes["g1"]
		if got.RetryAt == nil || !got.RetryAt.Equal(now.Add(2*time.Minute)) || got.Result != nil || got.InputTokens != 900 {
			t.Fatalf("outcome = %+v", got)
		}
	})
	t.Run("fails a permanent failure at once", func(t *testing.T) {
		q := newQueue(&model.OntologyGeneration{ID: "g1", Attempts: 1})
		newTask(q, spent(&ontologygen.Failure{Message: "the generated ontology is not valid", Permanent: true})).settle(context.Background())
		got := q.outcomes["g1"]
		if got.Status != model.OntologyGenerationFailed || got.RetryAt != nil || got.Error != "the generated ontology is not valid" {
			t.Fatalf("outcome = %+v", got)
		}
	})
	t.Run("gives up after the last attempt", func(t *testing.T) {
		q := newQueue(&model.OntologyGeneration{ID: "g1", Attempts: 3})
		newTask(q, spent(errors.New("boom"))).settle(context.Background())
		got := q.outcomes["g1"]
		if got.Status != model.OntologyGenerationFailed || !strings.Contains(got.Error, "gave up after 3 attempts") {
			t.Fatalf("outcome = %+v", got)
		}
	})
	// The agent's internal error is its bug on this input: it is retried
	// once, whatever max_attempts says, and logged as an error with its code
	// and description, which the stored error never holds; an unavailable
	// agent is retried to max_attempts.
	t.Run("retries the agent's internal error once", func(t *testing.T) {
		const description = "the turn failed: a panic at crates/x.rs:1:2: boom"
		const says = "the ontology agent failed to draft this ontology on this input; Helix will retry once"
		panicked := status.Error(codes.Internal, description)
		internal := &ontologygen.Failure{Message: ontologyagent.InternalMessage("draft this ontology"), Internal: true, Err: panicked}
		unavailable := &ontologygen.Failure{Message: "the ontology agent is unavailable; Helix will retry", Err: status.Error(codes.Unavailable, "shutting down")}
		for name, tc := range map[string]struct {
			err                  *ontologygen.Failure
			attempt, maxAttempts int
			retried              bool
			says, level          string
		}{
			"an internal error on the first attempt":  {internal, 1, 5, true, says, "ERROR"},
			"an internal error on the second attempt": {internal, 2, 5, false, says + " (gave up after 2 attempts)", "ERROR"},
			"an internal error with one attempt":      {internal, 1, 1, false, says + " (gave up after 1 attempts)", "ERROR"},
			// The cap counts every attempt: an internal error after attempts that failed otherwise fails at once.
			"an internal error on a later attempt":       {internal, 3, 5, false, says + " (gave up after 3 attempts)", "ERROR"},
			"an unavailable agent on the second attempt": {unavailable, 2, 5, true, unavailable.Message, "WARN"},
			"an unavailable agent on the last attempt":   {unavailable, 5, 5, false, unavailable.Message + " (gave up after 5 attempts)", "WARN"},
		} {
			q := newQueue(&model.OntologyGeneration{ID: "g1", Attempts: tc.attempt})
			task := newTask(q, spent(tc.err))
			task.cfg.MaxAttempts = tc.maxAttempts
			var logs bytes.Buffer
			task.settle(log.Into(context.Background(), slog.New(slog.NewJSONHandler(&logs, nil))))
			got := q.outcomes["g1"]
			if got.Error != tc.says || (got.RetryAt != nil) != tc.retried || (got.Status == model.OntologyGenerationFailed) == tc.retried ||
				strings.Contains(got.Error, description) || strings.Contains(got.Error, "panic") {
				t.Fatalf("%s: outcome = %+v", name, got)
			}
			logged := logs.String()
			if !strings.Contains(logged, `"level":"`+tc.level+`","msg":"ontology generation attempt failed"`) ||
				strings.Contains(logged, `"code":"Internal","description":"`+description+`"`) != (tc.level == "ERROR") {
				t.Fatalf("%s: logged %s", name, logged)
			}
		}
	})
	// A claim past max_attempts takes back a generation whose attempts ended
	// without recording an outcome: it fails without another turn.
	t.Run("fails a generation claimed past its attempts without running it", func(t *testing.T) {
		for _, tc := range []struct {
			attempt int
			runs    bool
		}{{3, true}, {4, false}, {13, false}} {
			q := newQueue(&model.OntologyGeneration{ID: "g1", Attempts: tc.attempt})
			ran := false
			newTask(q, func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
				ran = true
				return ontologygen.Result{Format: model.OntologyFormatFoundryV1, Definition: []byte(`{"entities":[]}`)}, nil
			}).settle(context.Background())
			got := q.outcomes["g1"]
			if ran != tc.runs {
				t.Fatalf("attempt %d of 3: ran = %v", tc.attempt, ran)
			}
			if !tc.runs && (got.Status != model.OntologyGenerationFailed ||
				got.Error != fmt.Sprintf("the generation failed; Helix gave up after %d attempts", tc.attempt-1)) {
				t.Fatalf("attempt %d of 3: outcome = %+v", tc.attempt, got)
			}
		}
	})
	// Another worker owns a generation whose lease was lost, so this attempt must stop.
	t.Run("cancels the attempt when the lease is lost", func(t *testing.T) {
		q := newQueue(&model.OntologyGeneration{ID: "g1", Attempts: 1})
		q.loseLease = true
		newTask(q, func(ctx context.Context, _ *model.OntologyGeneration) (ontologygen.Result, error) {
			<-ctx.Done()
			return ontologygen.Result{}, ctx.Err()
		}).settle(context.Background())
		if q.renewals == 0 {
			t.Fatal("lease was never renewed")
		}
	})
}

// A first draft (LoadWhenReady) comes with its load when a load would take
// it and the month has budget left; otherwise it waits for review, as a
// draft without it does.
func TestFoundryOntologyWorkerFirstDraft(t *testing.T) {
	user := "user-1"
	first := func() *model.OntologyGeneration {
		return &model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1, RequestedByUserID: &user,
			Input: model.OntologyGenerationInput{LoadWhenReady: true}}
	}
	// drafted answers an agent draft whose turn ended as status with
	// evaluated of its 3 rules evaluated.
	drafted := func(status string, evaluated int) generatorFunc {
		return func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
			return ontologygen.Result{Format: model.OntologyFormatAgentBundle,
				Definition: []byte(fmt.Sprintf(`{"format":"agent_bundle","status":%q,"rules":{"count":3,"evaluated":%d}}`, status, evaluated))}, nil
		}
	}

	t.Run("loads a finished draft the month has room for", func(t *testing.T) {
		q := newQueue(first())
		q.spent = 99_999_999
		newTask(q, drafted("done", 3)).settle(context.Background())
		got := q.outcomes["g1"]
		v, load := got.Result, got.Load
		if got.Status != model.OntologyGenerationSucceeded || v == nil || load == nil {
			t.Fatalf("outcome = %+v", got)
		}
		if load.ID == "" || load.LoadID != load.ID || load.Kind != model.FoundryGraphJobLoad || load.Phase != model.FoundryGraphJobProvisioning ||
			load.WorkspaceID != "ws-1" || load.OntologyID != "ont-1" || load.VersionID != v.ID ||
			load.RequestedByUserID == nil || *load.RequestedByUserID != "user-1" || load.ClientToken == nil || *load.ClientToken != "first-draft:g1" {
			t.Fatalf("load = %+v", load)
		}
		if want := time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC); !q.since.Equal(want) {
			t.Fatalf("spend summed since %v, want the month's first day %v", q.since, want)
		}
	})
	// Each of these a load would refuse, or can't pay for: the draft is
	// stored for review all the same.
	for name, c := range map[string]struct {
		gen      generatorFunc
		spent    int64
		spendErr error
	}{
		"a draft that needs input":       {gen: drafted("needs_input", 3)},
		"a draft with rules unevaluated": {gen: drafted("done", 2)},
		"a Definition v1":                {gen: spent(nil)},
		"an unreadable draft": {gen: func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
			return ontologygen.Result{Format: model.OntologyFormatAgentBundle, Definition: []byte(`not json`)}, nil
		}},
		"the month's budget spent":  {gen: drafted("done", 3), spent: 100_000_000},
		"the month's spend unknown": {gen: drafted("done", 3), spendErr: errors.New("connection reset")},
	} {
		t.Run("leaves for review "+name, func(t *testing.T) {
			q := newQueue(first())
			q.spent, q.spendErr = c.spent, c.spendErr
			newTask(q, c.gen).settle(context.Background())
			got := q.outcomes["g1"]
			if got.Status != model.OntologyGenerationSucceeded || got.Result == nil || got.Load != nil {
				t.Fatalf("outcome = %+v", got)
			}
		})
	}
	t.Run("loads nothing without load_when_ready, or for a failure", func(t *testing.T) {
		plain := first()
		plain.Input.LoadWhenReady = false
		q := newQueue(plain)
		newTask(q, drafted("done", 3)).settle(context.Background())
		if got := q.outcomes["g1"]; got.Result == nil || got.Load != nil {
			t.Fatalf("outcome = %+v", got)
		}
		q = newQueue(first())
		newTask(q, spent(&ontologygen.Failure{Message: "the generated ontology is not valid", Permanent: true})).settle(context.Background())
		if got := q.outcomes["g1"]; got.Status != model.OntologyGenerationFailed || got.Load != nil {
			t.Fatalf("outcome = %+v", got)
		}
	})
}

// noDatabases stands in for the host's databases where none is read.
type noDatabases struct{ ports.Databases }

// The worker drafts with the agent, on its settings, and resolves each
// workspace's AI setting.
// sampleGeneration asks for the sample from connector conn-k's tables and
// its documents' set.
func sampleGeneration(tables ...string) *model.OntologyGeneration {
	gen := &model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1,
		Input: model.OntologyGenerationInput{Sample: sample.Acme, DocumentSetIDs: []string{"set-k"}}}
	for _, name := range tables {
		gen.Input.Tables = append(gen.Input.Tables, model.OntologyGenerationTable{ConnectorID: "conn-k", Table: name, SyncID: "sync-1"})
	}
	return gen
}

func TestFoundryOntologyWorkerSample(t *testing.T) {
	never := func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) {
		t.Fatal("the sample called the agent")
		return ontologygen.Result{}, nil
	}
	// The sample's draft is stored at once, naming the connector's tables.
	t.Run("stores the sample's draft for its tables, with no model", func(t *testing.T) {
		q := newQueue(sampleGeneration(sample.Tables...))
		newTask(q, never).settle(context.Background())
		got := q.outcomes["g1"]
		v := got.Result
		if got.Status != model.OntologyGenerationSucceeded || v == nil || v.Format != model.OntologyFormatAgentBundle ||
			v.Source != model.OntologySourceGenerated || strings.Join(*v.DocumentSetIDs, ",") != "set-k" {
			t.Fatalf("outcome = %+v, version = %+v", got, v)
		}
		accounts := ontologyagent.TableSourceID("conn-k", "accounts")
		if !strings.Contains(string(v.Definition), `source = \"`+accounts+`\"`) || strings.Contains(string(v.Definition), "{{") {
			t.Fatalf("definition does not name the connector's tables")
		}
		if got.Model != "" || got.InputTokens != 0 || got.OutputTokens != 0 {
			t.Fatalf("usage = %+v", got)
		}
	})
	// A table the generation didn't record fails the sample for good.
	t.Run("fails a sample missing a table, for good", func(t *testing.T) {
		q := newQueue(sampleGeneration("accounts", "contacts"))
		newTask(q, never).settle(context.Background())
		got := q.outcomes["g1"]
		if got.Status != model.OntologyGenerationFailed || got.RetryAt != nil || got.Error != "the sample's database is missing a table: add the sample again" {
			t.Fatalf("outcome = %+v", got)
		}
	})
}

func TestFoundryOntologyWorkerGenerator(t *testing.T) {
	cfg := config.Defaults()
	cfg.Foundry.AI.Default = config.AIDefault{Provider: "anthropic", APIKey: "sk-test", Models: config.AIModels{
		Draft: "claude-opus-5-5", Ask: "claude-sonnet-5-5", Extract: "claude-haiku-5-5", Verify: "claude-sonnet-5-5",
	}}
	task, err := New(Deps{Cfg: &cfg, DB: store.Unimplemented{}, Databases: noDatabases{}})
	if err != nil {
		t.Fatal(err)
	}
	gen, ok := task.generator.(*ontologyagent.Generator)
	if !ok || gen.AI == nil || gen.WorkDir != "/work" || gen.MaxWorkBytes != cfg.Foundry.Ontology.Agent.MaxWorkBytes || gen.Limits.MaxWallSecs != 600 ||
		task.reviser == nil {
		t.Fatalf("generator = %T %+v", task.generator, gen)
	}
	if err := task.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Without the default's model, a cloud worker doesn't start.
	cfg.Foundry.AI.Default = config.AIDefault{}
	if _, err := New(Deps{Cfg: &cfg, DB: store.Unimplemented{}, Databases: noDatabases{}}); err == nil {
		t.Fatal("a worker started without Helix's Claude")
	}
}

// A turn that stopped short and may go on is queued again with its state,
// after the generator's wait, its attempts starting again; a stopped-early
// draft is stored and keeps its state for a later continue; a busy agent's
// attempt is given back and retried in seconds, even on the last one.
func TestFoundryOntologyWorkerContinues(t *testing.T) {
	state := []byte(`{"draft":{"rev":4}}`)
	stopped := &model.OntologyGenerationProgress{Phase: model.GenerationWriting, Steps: 199, MaxSteps: 200, Continues: 1, MaxContinues: 2,
		Stopped: model.GenerationStopWall, Resume: &model.OntologyGenerationResume{DraftRev: 4, Steps: 199}}
	for name, tc := range map[string]struct {
		result ontologygen.Result
		err    error
		check  func(model.OntologyGenerationOutcome) bool
	}{
		"a turn that stopped short continues": {
			result: ontologygen.Result{State: state, Progress: stopped, ContinueAfter: time.Minute, InputTokens: 900},
			check: func(got model.OntologyGenerationOutcome) bool {
				return got.RetryAt != nil && got.RetryAt.Equal(now.Add(time.Minute)) && string(got.State) == string(state) &&
					got.Progress == stopped && got.Status == "" && got.Result == nil && got.Error == "" && got.InputTokens == 900
			},
		},
		"a stopped-early draft keeps its state": {
			result: ontologygen.Result{Format: model.OntologyFormatAgentBundle, Definition: []byte(`{}`), State: state, Progress: stopped},
			check: func(got model.OntologyGenerationOutcome) bool {
				return got.Status == model.OntologyGenerationSucceeded && got.Result != nil && string(got.State) == string(state) &&
					got.Progress == stopped && got.RetryAt == nil
			},
		},
		"a busy agent is retried uncounted": {
			err: &ontologygen.Failure{Message: "the ontology agent is busy; Helix will retry", Uncounted: true},
			check: func(got model.OntologyGenerationOutcome) bool {
				return got.RetryAt != nil && got.RetryAt.Equal(now.Add(busyRetry)) && got.Uncounted && got.Status == "" &&
					got.Error == "the ontology agent is busy; Helix will retry" && got.State == nil
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQueue(&model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 3})
			newTask(q, func(context.Context, *model.OntologyGeneration) (ontologygen.Result, error) { return tc.result, tc.err }).
				settle(context.Background())
			if got := q.outcomes["g1"]; !tc.check(got) {
				t.Fatalf("outcome = %+v", got)
			}
			// What the generator reported while it ran is the generation's.
			if p := q.progress["g1"]; len(p) != 1 || p[0].Phase != model.GenerationPreparing {
				t.Fatalf("progress = %+v", p)
			}
		})
	}
}

// Drafts take foundry.ontology.concurrency slots; with revision_lane,
// revisions run in a lane of their own, so an edit's preview never waits
// behind a long draft, and without it they take a draft's slot.
func TestFoundryOntologyWorkerLanes(t *testing.T) {
	draft := func(id string) *model.OntologyGeneration {
		return &model.OntologyGeneration{ID: id, WorkspaceID: "ws-1", OntologyID: "ont-" + id, Attempts: 1}
	}
	revision := &model.OntologyGeneration{ID: "rev", WorkspaceID: "ws-1", OntologyID: "ont-r", Attempts: 1,
		Input: model.OntologyGenerationInput{Revise: &model.OntologyRevision{DryRun: true}}}

	for _, concurrency := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d at once", concurrency), func(t *testing.T) {
			q := newQueue(draft("d1"), draft("d2"), draft("d3"), revision)
			release := make(chan struct{})
			started := make(chan string, 3)
			task := newTask(q, func(_ context.Context, gen *model.OntologyGeneration) (ontologygen.Result, error) {
				started <- gen.ID
				<-release
				return ontologygen.Result{Format: model.OntologyFormatFoundryV1, Definition: []byte(`{"entities":[]}`)}, nil
			})
			task.cfg.Concurrency, task.cfg.RevisionLane = concurrency, true
			task.lanes = lanes(task.cfg)
			// One tick fills every free slot, and the revision's lane with
			// the drafts' full.
			if !task.drain(context.Background()) {
				t.Fatal("claimed nothing")
			}
			for range concurrency {
				<-started
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				q.mu.Lock()
				_, revised := q.outcomes["rev"]
				q.mu.Unlock()
				if revised {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the revision waited behind the drafts")
				}
				time.Sleep(5 * time.Millisecond)
			}
			// No free draft slot: a second tick claims nothing.
			if task.drain(context.Background()) {
				t.Fatal("claimed past the slots")
			}
			q.mu.Lock()
			left := len(q.pending)
			q.mu.Unlock()
			if left != 3-concurrency {
				t.Fatalf("%d drafts left, want %d", left, 3-concurrency)
			}
			close(release)
			task.settle(context.Background())
			if len(q.outcomes) != 4 {
				t.Fatalf("outcomes = %+v", q.outcomes)
			}
		})
	}

	// A hosted replica, sized for one attempt at a time, runs a revision
	// only once its draft is done, and a revision due before a draft first:
	// one lane takes either kind, the one due longest first.
	t.Run("a revision takes a draft's slot without a lane", func(t *testing.T) {
		q := newQueue(draft("d1"), revision, draft("d2"))
		release := make(chan struct{})
		started := make(chan string, 2)
		task := newTask(q, func(_ context.Context, gen *model.OntologyGeneration) (ontologygen.Result, error) {
			started <- gen.ID
			<-release
			return ontologygen.Result{Format: model.OntologyFormatFoundryV1, Definition: []byte(`{"entities":[]}`)}, nil
		})
		task.cfg.Concurrency, task.cfg.RevisionLane = 1, false
		task.lanes = lanes(task.cfg)
		if !task.drain(context.Background()) {
			t.Fatal("claimed nothing")
		}
		<-started
		if task.drain(context.Background()) {
			t.Fatal("claimed the revision beside the draft")
		}
		q.mu.Lock()
		_, revised := q.outcomes["rev"]
		left := len(q.pending)
		q.mu.Unlock()
		if revised || left != 2 {
			t.Fatalf("revised %v, %d left", revised, left)
		}
		close(release)
		task.settle(context.Background())
		if len(q.outcomes) != 3 {
			t.Fatalf("outcomes = %+v", q.outcomes)
		}
		if want := []string{"d1", "rev", "d2"}; !slices.Equal(q.claimed, want) {
			t.Fatalf("claimed %v, want %v", q.claimed, want)
		}
	})
}
