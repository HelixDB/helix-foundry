package api

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

// movedRequest is a request with a byte of its user text changed: the one a prompt that moved would make.
func movedRequest(r llm.Request) llm.Request {
	r.Messages = slices.Clone(r.Messages)
	r.Messages[0].Content = []llm.Block{llm.Text{Text: r.Messages[0].Content[0].(llm.Text).Text + "x"}}
	return r
}

// A recording answers every request of a draft, not only its first: a repair's or a lookup's prompt that moved leaves
// the recording stale, named by its text, not a draft that "failed" in the replay.
func TestARecordedRepairOrLookupThatMovedMakesTheRecordingStale(t *testing.T) {
	eval := loadDraftEval(t, "")
	eval.drafts = eval.drafts[:1]
	model := &callsModel{drafts: []string{`{"subject":"Planet","match":[],"alternatives":[]}`}}
	rec := draftRecord{Model: "scripted", Pricer: draftPricers["small"], Replies: map[string][]recordedReply{}}
	ask := eval.ask(eval.drafts[0].Text)
	maxOut, fits := draftOutput(rec.Pricer, ask)
	require.True(t, fits)
	_, _, failure, _ := draftCriteria(context.Background(), llm.Binding{Model: &recorder{inner: model, rec: &rec}, Pricer: rec.Pricer}, ask, maxOut, 0)
	require.NotEmpty(t, failure, "two refused answers: the draft and its repair")
	require.Len(t, model.requests, 2)
	require.Empty(t, staleDrafts(eval, rec), "a recording of every request is current")

	repair := requestKey(model.requests[1])
	require.NotEqual(t, requestKey(model.requests[0]), repair)
	rec.Replies[requestKey(movedRequest(model.requests[1]))] = rec.Replies[repair]
	delete(rec.Replies, repair)
	assert.Equal(t, []string{eval.drafts[0].ID}, staleDrafts(eval, rec), "the first request is still answered; the repair's is not")
}

// The same for each request of the committed recording that is no text's first (the lookups of spellings, the repairs).
func TestAnyRecordedRequestThatMovedMakesTheCommittedRecordingStale(t *testing.T) {
	eval := loadDraftEval(t, "")
	rec := loadDraftRecord(t)
	first := map[string]bool{}
	for _, d := range eval.drafts {
		ask := eval.ask(d.Text)
		maxOut, _ := draftOutput(rec.Pricer, ask)
		first[requestKey(ask.request(ask.User, maxOut))] = true
	}
	later := slices.DeleteFunc(slices.Sorted(maps.Keys(rec.Replies)), func(k string) bool { return first[k] })
	t.Logf("%d recorded requests of %d are no text's first", len(later), len(rec.Replies))
	for _, key := range later {
		moved := draftRecord{Model: rec.Model, Pricer: rec.Pricer, Replies: maps.Clone(rec.Replies)}
		moved.Replies[key+"x"] = moved.Replies[key]
		delete(moved.Replies, key)
		assert.NotEmpty(t, staleDrafts(eval, moved), "a request of the recording (%.8s) that moved is named", key)
	}
}
