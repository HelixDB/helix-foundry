package engineread

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

const count = `{"query":{"start":{"type":"T"},"return":{"count":{"distinct_at":0}}}}`

func items(raw ...string) []json.RawMessage {
	out := make([]json.RawMessage, len(raw))
	for i, r := range raw {
		out[i] = json.RawMessage(r)
	}
	return out
}

func TestParse(t *testing.T) {
	call, err := NewCall(items(count, count))
	require.NoError(t, err)
	ok := `{"asked_at":"2026-10-27","results":[{"ok":{"kind":"query","query_echo":{},"result":{"kind":"count","count":3},"stats":{"matched":1,"patterns":0,"terminal":"store"}}},{"error":{"code":"too_broad","message":"m","limit":10,"count":9}}],"stats":{"instances":0,"wall_ms":1,"helix_requests":7,"requests":[2,5]}}`
	res, err := call.Parse(ok, 2000)
	require.NoError(t, err)
	assert.Equal(t, uint64(7), res.Helix)
	assert.Equal(t, []uint32{2, 5}, res.Requests)
	assert.IsType(t, findings.Answered{}, res.Outcomes[0])
	assert.Equal(t, findings.Failed{Code: "too_broad", Count: 9}, res.Outcomes[1])

	// The call's own checks are not metered: the total may pass the cap.
	unmetered := `{"asked_at":"d","results":[{"error":{"code":"invalid","message":"m"}},{"error":{"code":"invalid","message":"m"}}],"stats":{"instances":0,"wall_ms":1,"helix_requests":2001,"requests":[0,0]}}`
	res, err = call.Parse(unmetered, 2000)
	require.NoError(t, err)
	assert.Equal(t, uint64(2001), res.Helix)

	for name, raw := range map[string]string{
		"not json":          `{`,
		"a result missing":  `{"asked_at":"d","results":[],"stats":{"instances":0,"wall_ms":1,"helix_requests":0,"requests":[]}}`,
		"both ok and error": `{"asked_at":"d","results":[{"ok":{"kind":"query"},"error":{"code":"x"}},{}],"stats":{"instances":0,"wall_ms":1,"helix_requests":0,"requests":[0,0]}}`,
		"no accounting":     `{"asked_at":"d","results":[{"error":{"code":"invalid","message":"m"}},{"error":{"code":"invalid","message":"m"}}],"stats":{}}`,
		"past the cap":      `{"asked_at":"d","results":[{"error":{"code":"invalid","message":"m"}},{"error":{"code":"invalid","message":"m"}}],"stats":{"instances":0,"wall_ms":1,"helix_requests":2002,"requests":[1001,1001]}}`,
	} {
		_, err := call.Parse(raw, 2000)
		assert.Error(t, err, name)
	}
}

// An item the contract refuses is a failed read the engine would call invalid; the others are sent, and their results
// go back to their places.
func TestRefusedItemsAreInvalidReads(t *testing.T) {
	bad := `{"impact":{"change":{"remove":[]},"watch":{"preds":["a"]}}}`
	call, err := NewCall(items(bad, count, `{"nonsense":{}}`))
	require.NoError(t, err)
	require.NotEmpty(t, call.Body)
	assert.NotContains(t, call.Body, "impact")
	res, err := call.Parse(`{"asked_at":"d","results":[{"ok":{"kind":"query","query_echo":{},"result":{"kind":"count","count":3},"stats":{"matched":1,"patterns":0,"terminal":"store"}}}],"stats":{"instances":0,"wall_ms":1,"helix_requests":1,"requests":[1]}}`, 0)
	require.NoError(t, err)
	assert.Equal(t, findings.Failed{Code: "invalid"}, res.Outcomes[0])
	assert.IsType(t, findings.Answered{}, res.Outcomes[1])
	assert.Equal(t, findings.Failed{Code: "invalid"}, res.Outcomes[2])
	assert.Equal(t, []uint32{0, 1, 0}, res.Requests)

	none, err := NewCall(items(bad))
	require.NoError(t, err)
	assert.Empty(t, none.Body, "nothing to send")
	assert.Equal(t, []findings.Outcome{findings.Failed{Code: "invalid"}}, none.Invalid().Outcomes)

	_, err = NewCall(nil)
	assert.Error(t, err)
	_, err = NewCall(make([]json.RawMessage, ontologyagent.MaxReads+1))
	assert.Error(t, err)
}

func TestAnswerJSONKeepsTheEnginesAnswers(t *testing.T) {
	plan := `{"kind":"measures","measures":[{"measure_key":"count|T","identity":"count|T","family":"volume","types":["T"],"query":{"start":{"type":"T"}},"more":[],"terminal":"store","time_dependent":false,"sources":["s"],"requests":1,"basis":"b"}],"preds":[],"fills":{"T":["s"]},"ends":{"T":"2026-10-27"},"left_out":0,"refused":[]}`
	reads, err := ontologyagent.NewReads(ontologyagent.MeasuresRead{})
	require.NoError(t, err)
	body, err := json.Marshal(reads)
	require.NoError(t, err)
	var raw []json.RawMessage
	require.NoError(t, json.Unmarshal(body, &raw))
	call, err := NewCall(raw)
	require.NoError(t, err)
	res, err := call.Parse(`{"asked_at":"2026-10-27","results":[{"ok":`+plan+`}],"stats":{"instances":0,"wall_ms":1,"helix_requests":0,"requests":[0]}}`, 0)
	require.NoError(t, err)
	got, err := findings.ParsePlan(res.Outcomes[0].(findings.Answered).Answer)
	require.NoError(t, err, "the catalogue written again is the catalogue findings parses")
	assert.Equal(t, "count|T", got.Measures[0].Key)
	assert.Equal(t, []string{"s"}, got.Fills["T"])

	impact := `{"kind":"impact","opened":[{"constraint":"c","severity":"warn","entities":[{"type":"T","id":"a"}]}],"resolved":[],"gained":[],"lost":[{"pred":"link:l","args":[{"type":"T","id":"a"}]}]}`
	call, err = NewCall(items(`{"impact":{"change":{"remove":[{"link":"l","subject":{"type":"T","id":"a"},"object":{"type":"T","id":"b"}}]},"watch":{"preds":["link:l"]}}}`))
	require.NoError(t, err)
	res, err = call.Parse(`{"asked_at":"d","results":[{"ok":`+impact+`}],"stats":{"instances":0,"wall_ms":1,"helix_requests":1,"requests":[1]}}`, 0)
	require.NoError(t, err)
	im, err := findings.ParseImpact(res.Outcomes[0].(findings.Answered).Answer)
	require.NoError(t, err)
	assert.Equal(t, findings.Impact{Opened: []string{"c"}, Lost: []string{"link:l"}}, im)

	_, err = AnswerJSON(ontologyagent.AdmitAnswer{})
	assert.Error(t, err, "findings reads no admit answer")
	sp := ontologyagent.SpansAnswer{Spans: []ontologyagent.SpanOut{{SpanRef: ontologyagent.SpanRef{Document: "d", Section: 0, Start: 1, End: 2}}}}
	raw2, err := AnswerJSON(sp)
	require.NoError(t, err)
	assert.JSONEq(t, `{"kind":"spans","spans":[{"document":"d","section":0,"start":1,"end":2,"text":null}]}`, string(raw2))
}
