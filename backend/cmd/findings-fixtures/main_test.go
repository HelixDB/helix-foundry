package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// The files the command writes are held to what it makes now, as CI wants
// of every generated fixture.

func TestReadsAreFresh(t *testing.T) {
	out, err := reads()
	require.NoError(t, err)
	require.NoError(t, writeOrCheck("backend/findings/testdata/mock/reads.json", out, true))
}

// TestMeasuresAreFresh needs the engine: ONTOLOGY_AGENT_BIN names the
// ontology agent binary of the contract the vendored schemas are.
func TestMeasuresAreFresh(t *testing.T) {
	engine := os.Getenv("ONTOLOGY_AGENT_BIN")
	if engine == "" {
		t.Skip("ONTOLOGY_AGENT_BIN names no ontology agent")
	}
	out, err := measures(engine)
	require.NoError(t, err)
	require.NoError(t, writeOrCheck("backend/findings/testdata/mock/measures.json", out, true))
}

func TestDropTable(t *testing.T) {
	doc := "[types.A]\nx = 1\n\n[rules.r]\ny = 2\n\n[rules.s]\nz = 3\n"
	require.Equal(t, "[types.A]\nx = 1\n\n[rules.s]\nz = 3\n", dropTable(doc, "rules.r"))
	require.Equal(t, doc, dropTable(doc, "rules.none"))
}
