package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// baseStore is ont1 of ws1 with v1 and v2 finished drafts, v3 a draft that
// ran out of budget and v4 hand-written, current as given.
func baseStore(current string) *memStore {
	o := &model.FoundryOntology{ID: "ont1", WorkspaceID: "ws1", Name: "Sales graph"}
	if current != "" {
		o.CurrentVersionID = &current
	}
	return &memStore{ontologies: []*model.FoundryOntology{o}, versions: map[string]*model.OntologyVersion{
		"ver1": draftVersion(1, "done", "type.Customer"),
		"ver2": draftVersion(2, "done", "type.Customer", "type.Order"),
		"ver3": draftVersion(3, "budget_exhausted", "type.Customer"),
		"ver4": {ID: "ver4", OntologyID: "ont1", Version: 4, Format: model.OntologyFormatFoundryV1, Definition: []byte(`{}`)},
	}}
}

func generate(payload map[string]any) integration.FoundryOperationInput {
	return integration.FoundryOperationInput{Operation: "generate_ontology", Target: "ontology:ws1/ont1", Payload: payload}
}

// A draft left to the default is pinned to the current version when it can
// be built on; anything that names its base, or builds on none, or can't
// be read, is left as the model wrote it.
func TestPinFixesTheBaseADraftLeavesToTheDefault(t *testing.T) {
	ctx := context.Background()
	cards := Cards{DB: baseStore("ver2"), WorkspaceID: "ws1"}

	payload := map[string]any{"goal": "Add orders"}
	pinned, err := cards.Pin(ctx, generate(payload))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"goal": "Add orders", "base_version_id": "ver2"}, pinned.Payload)
	assert.Equal(t, map[string]any{"goal": "Add orders"}, payload, "the model's payload is left as it was")

	pinned, err = cards.Pin(ctx, generate(map[string]any{"base_version_id": ""}))
	require.NoError(t, err)
	assert.Equal(t, "ver2", pinned.Payload["base_version_id"], "an empty base is the default")

	for name, in := range map[string]integration.FoundryOperationInput{
		"a base named":                generate(map[string]any{"base_version_id": "ver1"}),
		"a base of another type":      generate(map[string]any{"base_version_id": 7}),
		"starting over":               generate(map[string]any{"from_scratch": true}),
		"from_scratch not a bool":     generate(map[string]any{"from_scratch": "yes"}),
		"the sample's":                generate(map[string]any{"sample": "acme"}),
		"another operation":           {Operation: "create_load", Target: "ontology:ws1/ont1", Payload: map[string]any{"version_id": "ver2"}},
		"another workspace":           {Operation: "generate_ontology", Target: "ontology:ws2/ont1", Payload: map[string]any{}},
		"an ontology it doesn't hold": {Operation: "generate_ontology", Target: "ontology:ws1/ont9", Payload: map[string]any{}},
		"a target that isn't one":     {Operation: "generate_ontology", Target: "workspace:ws1", Payload: map[string]any{}},
		"no payload":                  {Operation: "generate_ontology", Target: "ontology:ws1/ont1"},
	} {
		out, err := cards.Pin(ctx, in)
		require.NoError(t, err, name)
		assert.Equal(t, in, out, name)
	}
	pinned, err = cards.Pin(ctx, generate(map[string]any{"from_scratch": false}))
	require.NoError(t, err)
	assert.Equal(t, "ver2", pinned.Payload["base_version_id"], "from_scratch false is the default")

	// A current version that can't be built on starts over, pinned so, as
	// the card says; a first draft (nothing current) is left to the default.
	for _, current := range []string{"ver3", "ver4", "gone"} {
		cards := Cards{DB: baseStore(current), WorkspaceID: "ws1"}
		out, err := cards.Pin(ctx, generate(map[string]any{"base_version_id": ""}))
		require.NoError(t, err, current)
		assert.Equal(t, map[string]any{"from_scratch": true}, out.Payload, current)
	}
	out, err := Cards{DB: baseStore(""), WorkspaceID: "ws1"}.Pin(ctx, generate(map[string]any{}))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{}, out.Payload, "a first draft")
	deleted := baseStore("ver2")
	now := time.Now()
	deleted.ontologies[0].DeletedAt = &now
	out, err = Cards{DB: deleted, WorkspaceID: "ws1"}.Pin(ctx, generate(map[string]any{}))
	require.NoError(t, err)
	assert.NotContains(t, out.Payload, "base_version_id")
}

// A sink fixes the base before the action is checked and confirmed, for a
// person's card and a bot's proposal alike; one with no cards yet pins
// nothing.
func TestTheSinkPins(t *testing.T) {
	db := baseStore("ver2")
	turn := &model.FoundryAgentTurn{ID: "turn1", ThreadID: "thread1", WorkspaceID: "ws1"}
	sink := &actionSink{db: db, turn: turn, cards: Cards{DB: db, WorkspaceID: "ws1"}}
	var pinner integration.Pinner = sink
	out, err := pinner.Pin(context.Background(), generate(map[string]any{}))
	require.NoError(t, err)
	assert.Equal(t, "ver2", out.Payload["base_version_id"])
	out, err = (&actionSink{db: db, turn: turn}).Pin(context.Background(), generate(map[string]any{}))
	require.NoError(t, err)
	assert.NotContains(t, out.Payload, "base_version_id")
}

// failingVersions fails every list.
type failingVersions struct{ *memStore }

func (failingVersions) ListOntologyVersions(context.Context, string, int) ([]*model.OntologyVersion, error) {
	return nil, errors.New("down")
}

// The newest version a draft could build on above a number skips versions
// that can't be built on; NewerBase reads it above every version a card's
// display knew of, so only one that appeared since counts.
func TestNewerBaseIsAVersionThatAppearedSinceTheCard(t *testing.T) {
	ctx := context.Background()
	db := baseStore("ver2")
	newest, err := NewestBase(ctx, db, "ont1", 1)
	require.NoError(t, err)
	assert.Equal(t, &VersionRef{ID: "ver2", Number: 2}, newest)
	newest, err = NewestBase(ctx, db, "ont1", 2)
	require.NoError(t, err)
	assert.Nil(t, newest, "v3 ran out of budget and v4 is hand-written")
	db.versions["ver5"] = draftVersion(5, "done", "type.Customer")
	newest, err = NewestBase(ctx, db, "ont1", 2)
	require.NoError(t, err)
	assert.Equal(t, &VersionRef{ID: "ver5", Number: 5}, newest)

	display := func(d GenerateDisplay) json.RawMessage {
		d.Ontology = Ref{ID: "ont1", Name: "Sales graph"}
		raw, err := json.Marshal(d)
		require.NoError(t, err)
		return raw
	}
	v1, v2 := VersionRef{ID: "ver1", Number: 1}, VersionRef{ID: "ver2", Number: 2}
	newer, err := NewerBase(ctx, db, "generate_ontology", display(GenerateDisplay{Base: &v1, Newest: &v2}))
	require.NoError(t, err)
	assert.Equal(t, &VersionRef{ID: "ver5", Number: 5}, newer, "v5 appeared after the card named v2")
	delete(db.versions, "ver5")
	newer, err = NewerBase(ctx, db, "generate_ontology", display(GenerateDisplay{Base: &v1, Newest: &v2}))
	require.NoError(t, err)
	assert.Nil(t, newer, "the card named v2 already")
	newer, err = NewerBase(ctx, db, "generate_ontology", display(GenerateDisplay{Base: &v1}))
	require.NoError(t, err)
	assert.Equal(t, &v2, newer, "a card from before newest knew of its base alone")

	for name, d := range map[string]json.RawMessage{
		"no base":              display(GenerateDisplay{Current: &v2}),
		"a base of no number":  display(GenerateDisplay{Base: &VersionRef{ID: "ver1"}}),
		"a display that isn't": json.RawMessage(`{`),
	} {
		newer, err := NewerBase(ctx, db, "generate_ontology", d)
		require.NoError(t, err, name)
		assert.Nil(t, newer, name)
	}
	newer, err = NewerBase(ctx, db, "create_load", display(GenerateDisplay{Base: &v1}))
	require.NoError(t, err)
	assert.Nil(t, newer, "another operation")

	_, err = NewerBase(ctx, failingVersions{db}, "generate_ontology", display(GenerateDisplay{Base: &v1}))
	assert.Error(t, err)
}

// stored is a generate_ontology action of turn on ont1 as the sink keeps
// it: its canonical payload, and the display's current version (none for
// "", and no display at all for a bot's proposal).
func stored(t *testing.T, turn string, payload integration.GenerateOntologyPayload, current string, proposal bool) *model.FoundryAgentAction {
	t.Helper()
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	display := json.RawMessage(`{}`)
	if !proposal {
		d := GenerateDisplay{Ontology: Ref{ID: "ont1"}, FromScratch: payload.FromScratch}
		if current != "" {
			d.Current = &VersionRef{ID: current}
		}
		display, err = json.Marshal(d)
		require.NoError(t, err)
	}
	return &model.FoundryAgentAction{ID: "act-" + turn + "-" + current, TurnID: turn, ThreadID: "thread1", WorkspaceID: "ws1",
		Operation: "generate_ontology", Target: "ontology:ws1/ont1", Payload: raw, Display: display}
}

// A replayed attempt prepares the draft its turn already pinned with the
// base it was pinned to, whatever is current by then, so it is the action
// already stored and no second card; another turn's, another draft, and a
// base the model named itself are not it.
func TestAReplayedDraftKeepsTheBaseItsTurnPinned(t *testing.T) {
	ctx := context.Background()
	turn := &model.FoundryAgentTurn{ID: "turn1", ThreadID: "thread1", WorkspaceID: "ws1"}
	pin := func(db *memStore, payload map[string]any) map[string]any {
		t.Helper()
		out, err := (&actionSink{db: db, turn: turn, cards: Cards{DB: db, WorkspaceID: "ws1"}}).Pin(ctx, generate(payload))
		require.NoError(t, err)
		return out.Payload
	}
	type draft = integration.GenerateOntologyPayload

	// Pinned to v1 while it was current; v2 is current by the replay.
	db := baseStore("ver2")
	db.actions = []*model.FoundryAgentAction{stored(t, "turn1", draft{Goal: "Add orders", BaseVersionID: "ver1"}, "ver1", false)}
	assert.Equal(t, map[string]any{"goal": "Add orders", "base_version_id": "ver1"}, pin(db, map[string]any{"goal": "Add orders"}))
	assert.Equal(t, map[string]any{"goal": "Add orders", "base_version_id": "ver1"},
		pin(db, map[string]any{"goal": "Add orders", "connector_ids": []any{}, "from_scratch": false, "base_version_id": ""}),
		"the same draft, however the model wrote what it leaves out")
	assert.Equal(t, "ver2", pin(db, map[string]any{"goal": "Add invoices"})["base_version_id"], "another draft")
	assert.Equal(t, "ver2", pin(db, map[string]any{"goal": "Add orders", "no_connectors": true})["base_version_id"], "other sources")
	assert.Equal(t, "ver2", pin(db, map[string]any{"goal": "Add orders", "nonsense": 1})["base_version_id"],
		"a payload the checks refuse is pinned as any")

	// Another turn's card, and another target's, are not this turn's.
	db.actions = []*model.FoundryAgentAction{stored(t, "turn0", draft{Goal: "Add orders", BaseVersionID: "ver1"}, "ver1", false)}
	assert.Equal(t, "ver2", pin(db, map[string]any{"goal": "Add orders"})["base_version_id"])
	other := stored(t, "turn1", draft{Goal: "Add orders", BaseVersionID: "ver1"}, "ver1", false)
	other.Target = "ontology:ws1/ont2"
	db.actions = []*model.FoundryAgentAction{other}
	assert.Equal(t, "ver2", pin(db, map[string]any{"goal": "Add orders"})["base_version_id"])

	// A base the model named, not the version current then: another draft.
	db.actions = []*model.FoundryAgentAction{stored(t, "turn1", draft{Goal: "Add orders", BaseVersionID: "ver1"}, "ver2", false)}
	assert.Equal(t, "ver2", pin(db, map[string]any{"goal": "Add orders"})["base_version_id"])

	// Pinned to start over beside hand-written v4; v2 is current by the
	// replay. Beside v2, which can be built on, the person asked for it.
	db.actions = []*model.FoundryAgentAction{stored(t, "turn1", draft{Goal: "Add orders", FromScratch: true}, "ver4", false)}
	assert.Equal(t, map[string]any{"goal": "Add orders", "from_scratch": true}, pin(db, map[string]any{"goal": "Add orders"}))
	db.actions = []*model.FoundryAgentAction{stored(t, "turn1", draft{Goal: "Add orders", FromScratch: true}, "gone", false)}
	assert.Equal(t, map[string]any{"goal": "Add orders", "from_scratch": true}, pin(db, map[string]any{"goal": "Add orders"}))
	db.actions = []*model.FoundryAgentAction{stored(t, "turn1", draft{Goal: "Add orders", FromScratch: true}, "ver1", false)}
	assert.Equal(t, "ver2", pin(db, map[string]any{"goal": "Add orders"})["base_version_id"])

	// A first draft left to the default stays so once a version is current.
	db.actions = []*model.FoundryAgentAction{stored(t, "turn1", draft{Goal: "Add orders"}, "", false)}
	assert.Equal(t, map[string]any{"goal": "Add orders"}, pin(db, map[string]any{"goal": "Add orders"}))

	// A bot's proposal keeps no display: only one left to the default is found.
	db.actions = []*model.FoundryAgentAction{stored(t, "turn1", draft{Goal: "Add orders"}, "", true)}
	assert.Equal(t, map[string]any{"goal": "Add orders"}, pin(db, map[string]any{"goal": "Add orders"}))
	db.actions = []*model.FoundryAgentAction{stored(t, "turn1", draft{Goal: "Add orders", BaseVersionID: "ver1"}, "", true)}
	assert.Equal(t, "ver2", pin(db, map[string]any{"goal": "Add orders"})["base_version_id"])
}
