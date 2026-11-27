package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A Reader that refuses, as foundry-read does, a whole call that holds a malformed item, and answers the others.
type refusingReader struct {
	mu    sync.Mutex
	calls [][]json.RawMessage
	stamp findings.Stamp
	// err is what a call of a good item fails with, when set.
	err error
}

func (r *refusingReader) Read(_ context.Context, items []json.RawMessage) (Reply, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, items)
	out := make([]findings.Outcome, len(items))
	for i, it := range items {
		if strings.Contains(string(it), "bogus") {
			return Reply{}, &ReadError{Why: ReadInvalid, Err: status.Error(codes.InvalidArgument, "request_json is not a ReadRequest: unknown field `bogus`")}
		}
		out[i] = findings.Answered{Answer: json.RawMessage(`{"n":1}`)}
	}
	if r.err != nil {
		return Reply{}, r.err
	}
	return Reply{Stamp: r.stamp, Outcomes: out, Requests: make([]uint32, len(items))}, nil
}

func TestSwarmReaderFindsTheItemsAMalformedCallIsRefusedFor(t *testing.T) {
	ctx := context.Background()
	stamp := findings.Stamp{LoadID: "load", State: findings.LoadState{LoadID: "load", Rev: 7}}
	item := func(s string) json.RawMessage { return json.RawMessage(`{"query":{"tag":"` + s + `"}}`) }
	t.Run("one bad item of five", func(t *testing.T) {
		rd := &refusingReader{stamp: stamp}
		got, err := swarmReader{r: rd, stamp: stamp}.Read(ctx, []json.RawMessage{item("a"), item("b"), item("bogus"), item("c"), item("d")})
		require.NoError(t, err)
		require.Len(t, got.Outcomes, 5)
		for i, o := range got.Outcomes {
			if i == 2 {
				assert.Equal(t, findings.Refused{Why: "request_json is not a ReadRequest: unknown field `bogus`"}, o)
				continue
			}
			assert.IsType(t, findings.Answered{}, o, "item %d", i)
		}
		assert.Equal(t, stamp, got.Stamp)
		assert.False(t, got.Overlapped)
	})
	t.Run("every item bad", func(t *testing.T) {
		got, err := swarmReader{r: &refusingReader{stamp: stamp}, stamp: stamp}.Read(ctx, []json.RawMessage{item("bogus1"), item("bogus2"), item("bogus3")})
		require.NoError(t, err)
		for _, o := range got.Outcomes {
			assert.IsType(t, findings.Refused{}, o)
		}
		assert.Equal(t, stamp, got.Stamp, "a reply of refusals is on the run's load: nothing was read")
	})
	t.Run("a good item after a refused half keeps the load it was read on", func(t *testing.T) {
		moved := stamp
		moved.State.Rev = 8
		got, err := swarmReader{r: &refusingReader{stamp: moved}, stamp: stamp}.Read(ctx, []json.RawMessage{item("bogus"), item("a")})
		require.NoError(t, err)
		assert.Equal(t, moved, got.Stamp, "so the swarm still sees the load moved")
	})
	t.Run("a half that fails otherwise fails the call", func(t *testing.T) {
		rd := &refusingReader{stamp: stamp, err: &ReadError{Why: ReadPaused, Err: errors.New("starting")}}
		_, err := swarmReader{r: rd, stamp: stamp}.Read(ctx, []json.RawMessage{item("bogus"), item("a")})
		var re *swarm.ReadError
		require.ErrorAs(t, err, &re)
		assert.Equal(t, swarm.ReadPaused, re.Why, "a database that is starting is not the read's fault")
	})
}

// An item the contract refuses is answered with the contract's words, without a call; the items beside it are read, and
// the answers keep their places.
func TestSwarmReaderAnswersAContractRefusalInItsWords(t *testing.T) {
	ctx := context.Background()
	stamp := findings.Stamp{LoadID: "load", State: findings.LoadState{LoadID: "load", Rev: 7}}
	good := json.RawMessage(`{"query":{"tag":"a"}}`)
	notAKind := json.RawMessage(`{"bogus":{}}`)
	notAnObject := json.RawMessage(`{"query":[1]}`)
	t.Run("between good items", func(t *testing.T) {
		rd := &refusingReader{stamp: stamp}
		got, err := swarmReader{r: rd, stamp: stamp}.Read(ctx, []json.RawMessage{good, notAKind, good, notAnObject})
		require.NoError(t, err)
		require.Len(t, got.Outcomes, 4)
		assert.IsType(t, findings.Answered{}, got.Outcomes[0])
		assert.Contains(t, got.Outcomes[1].(findings.Refused).Why, `"bogus"; it must be one of`)
		assert.IsType(t, findings.Answered{}, got.Outcomes[2])
		assert.Contains(t, got.Outcomes[3].(findings.Refused).Why, "must be an object")
		require.Len(t, rd.calls, 1)
		assert.Len(t, rd.calls[0], 2, "only the items the contract takes were sent")
	})
	t.Run("every item", func(t *testing.T) {
		rd := &refusingReader{stamp: stamp}
		got, err := swarmReader{r: rd, stamp: stamp}.Read(ctx, []json.RawMessage{notAKind})
		require.NoError(t, err)
		assert.IsType(t, findings.Refused{}, got.Outcomes[0])
		assert.Empty(t, rd.calls, "nothing was read")
		assert.Equal(t, stamp, got.Stamp)
	})
}

// foundry-read's InvalidArgument is a refusal before any request of Helix's: it costs the day nothing and is its own
// failure, which the code's reads treat as the bug it is.
func TestAMalformedCallIsAnInvalidReadThatCostsNothing(t *testing.T) {
	fx := breaksFixture(t)
	fx.read.failWhen = func([]string) error {
		return status.Error(codes.InvalidArgument, "reads must be a JSON array of objects")
	}
	rd := &background{client: fx.read, db: fx.db, load: loadRef{WorkspaceID: wsID, OntologyID: ontID, LoadID: loadID}, state: findings.LoadState{LoadID: loadID, Rev: 7}}
	_, err := rd.Read(context.Background(), []json.RawMessage{json.RawMessage(`{"query":{"start":{"type":"Invoice"},"return":{"count":{"distinct_at":0}}}}`)})
	var re *ReadError
	require.ErrorAs(t, err, &re)
	assert.Equal(t, ReadInvalid, re.Why)
	assert.Zero(t, rd.Requests())
	assert.Equal(t, 1, fx.read.callCount())
}

// A lens whose read the engine refuses as malformed is told so and goes on: its next read is answered, the refusal is
// counted in coverage, and the run publishes as it would have.
func TestALensWhoseReadIsRefusedGoesOn(t *testing.T) {
	fx := breaksFixture(t)
	fx.read.failWhen = func(items []string) error {
		for _, it := range items {
			if strings.Contains(it, `"tag":"BOGUS"`) {
				return status.Error(codes.InvalidArgument, "request_json is not a ReadRequest: unknown field")
			}
		}
		return nil
	}
	planned := fx.read.answerFn
	fx.read.answerFn = func(item string) (string, bool) {
		if strings.Contains(item, `"tag":"ok"`) {
			return countAnswer(7), true
		}
		if planned != nil {
			return planned(item)
		}
		return "", false
	}
	ask := &scriptModel{steps: [][]llm.Chunk{
		toolStep("query", `{"items":[`+countQuery("Invoice", "BOGUS")+`]}`),
		toolStep("query", `{"items":[`+countQuery("Invoice", "ok")+`]}`),
		toolStep("nothing", `{"reason":"nothing_new"}`),
	}}
	fx.r.swarm = modelHalf(ask, &scriptModel{})
	fx.r.ai = fakeAI{resolved: usable()}
	end := fx.run(model.FoundryFindingsFull)
	require.Equal(t, model.FoundryFindingsPublished, end.Status, end.Error)
	require.Len(t, ask.reqs, 3, "the lens went on after the refusal")

	results := func(req llm.Request) string {
		msgs := req.Messages
		var out string
		for _, b := range msgs[len(msgs)-1].Content {
			if r, ok := b.(llm.ToolResult); ok {
				assert.False(t, r.IsError)
				out += r.Content
			}
		}
		return out
	}
	assert.Contains(t, results(ask.reqs[1]), `"outcome":"refused"`)
	assert.Contains(t, results(ask.reqs[2]), `"read":"r`, "the next read is answered under a handle")

	var cov coverage
	require.NoError(t, json.Unmarshal(end.Coverage, &cov))
	require.NotNil(t, cov.Agent)
	assert.Equal(t, string(model.FoundryFindingsAgentRan), cov.Agent.State)
	assert.Contains(t, cov.Notes, noteOut{Family: "agent", Why: "1 reads the model wrote were refused as invalid"})
}
