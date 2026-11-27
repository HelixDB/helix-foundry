package findings

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"
)

// The reads this package makes are held to the engine's own schema of a Read (the agent contract's read_request.json), so a
// shape the engine would refuse as invalid is a test failure here, not an `invalid` outcome in a run.
func readItemSchema(t *testing.T) *jsonschema.Resolved {
	t.Helper()
	raw, err := os.ReadFile("../pb/proto/ontology_agent/v1/schema/read_request.json")
	require.NoError(t, err)
	var doc map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &doc))
	wrapped, err := json.Marshal(map[string]any{"$schema": "https://json-schema.org/draft/2020-12/schema", "$ref": "#/$defs/ReadItem", "$defs": doc["$defs"]})
	require.NoError(t, err)
	var s jsonschema.Schema
	require.NoError(t, json.Unmarshal(wrapped, &s))
	r, err := s.Resolve(nil)
	require.NoError(t, err)
	return r
}

func requireRead(t *testing.T, r *jsonschema.Resolved, what string, read json.RawMessage) {
	t.Helper()
	var v any
	require.NoError(t, json.Unmarshal(read, &v), what)
	require.NoError(t, r.Validate(v), "%s: %s", what, read)
}

func TestReadsMadeHereAreReadsTheEngineTakes(t *testing.T) {
	r := readItemSchema(t)
	c := vcCriteria(t)
	t.Run("the criteria's own queries, and a seed's pages", func(t *testing.T) {
		for _, rc := range c.all() {
			for i, q := range rc.Any {
				requireRead(t, r, rc.Name+" query", queryItem(q))
				_ = i
			}
		}
		read, err := c.SeedRead(0, 0, SeedCursor{})
		require.NoError(t, err)
		requireRead(t, r, "a seed's first page", read)
		day := MustDay("2023-04-11")
		read, err = c.SeedRead(0, 0, SeedCursor{Date: &day, Offset: 200})
		require.NoError(t, err)
		requireRead(t, r, "a seed's next page", read)
	})
	t.Run("a screen's reads", func(t *testing.T) {
		reads, err := c.ScreenReads([]string{"c1", "c2"})
		require.NoError(t, err)
		for _, sr := range reads {
			requireRead(t, r, string(sr.ID), sr.Read)
		}
	})
	t.Run("a subject's reads", func(t *testing.T) {
		reads, err := c.SubjectReads("c1")
		require.NoError(t, err)
		for _, sr := range reads {
			requireRead(t, r, string(sr.ID), sr.Read)
		}
	})
	t.Run("an impact read", func(t *testing.T) {
		for _, change := range []Removal{
			RemoveFact{Link: "supplies", Subject: EntityRef{"Customer", "c1"}, Object: EntityRef{"Plan", "p1"}},
			UnsetProp{Entity: EntityRef{"Invoice", "i1"}, Prop: "due_on"},
		} {
			read, err := ImpactRead(change, "derived:late")
			require.NoError(t, err)
			requireRead(t, r, "impact", read)
		}
	})
	t.Run("the check itself refuses what is not a read", func(t *testing.T) {
		var v any
		require.NoError(t, json.Unmarshal([]byte(`{"query":{"start":{"type":"T"},"return":{"group_count":{"at":0,"limit":100}}}}`), &v))
		require.Error(t, r.Validate(v), "a group_count with no prop is not a read: an entity group is an aggregate's")
		require.NoError(t, json.Unmarshal([]byte(`{"query":{"start":{"type":"T"},"return":{"aggregate":{"fn":"max","at":0,"prop":"d","group_by":{"at":0}}}}}`), &v))
		require.NoError(t, r.Validate(v))
	})
}
