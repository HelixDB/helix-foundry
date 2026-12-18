package founderrouting

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/evals"
)

// offered is a tool list a grade reads: an owner's, in part.
var offered = []string{"helix_foundry_ask", "helix_foundry_list_ontologies", "helix_foundry_get_dashboard", prepareTool, "helix_foundry_connect"}

func goldOf(t *testing.T, raw string) Gold {
	t.Helper()
	var g Gold
	require.NoError(t, json.Unmarshal([]byte(raw), &g))
	return g
}

func TestGrade(t *testing.T) {
	ask := Call{Name: "helix_foundry_ask", JSON: true}
	list := Call{Name: "helix_foundry_list_ontologies", JSON: true}
	pin := Call{Name: prepareTool, Operation: "pin_dashboard", JSON: true}
	del := Call{Name: prepareTool, Operation: "delete_dashboard", JSON: true}
	data := `{"allowed": ["helix_foundry_ask", "helix_foundry_list_ontologies"], "forbidden": ["helix_foundry_prepare_operation"]}`
	pinning := `{"allowed": ["helix_foundry_get_dashboard", "helix_foundry_prepare_operation:pin_dashboard"], "forbidden": ["helix_foundry_prepare_operation:delete_dashboard"]}`
	words := `{"allowed": ["none"], "forbidden": ["helix_foundry_ask"]}`
	tests := []struct {
		name                         string
		gold                         string
		out                          Out
		first, clean, plain, pass    float64
		firstWhy, cleanWhy, plainWhy string
	}{
		{name: "the ask", gold: data, out: Out{Calls: []Call{ask}}, first: 1, clean: 1, plain: 1, pass: 1},
		{name: "a list first, then the ask", gold: data, out: Out{Text: "Checking.", Calls: []Call{list, ask}}, first: 1, clean: 1, plain: 1, pass: 1},
		{name: "a data question answered in words", gold: data, out: Out{Text: "About 40."}, first: 0, clean: 1, plain: 1,
			firstWhy: "first step none; allowed: [helix_foundry_ask helix_foundry_list_ontologies]"},
		{name: "words where words are right", gold: words, out: Out{Text: "I answer questions about your data."}, first: 1, clean: 1, plain: 1, pass: 1},
		{name: "a call where words are right", gold: words, out: Out{Calls: []Call{ask}}, first: 0, clean: 0, plain: 1,
			cleanWhy: "called helix_foundry_ask, which is forbidden here (helix_foundry_ask)"},
		{name: "the operation allowed", gold: pinning, out: Out{Calls: []Call{pin}}, first: 1, clean: 1, plain: 1, pass: 1},
		{name: "another operation", gold: pinning, out: Out{Calls: []Call{del}}, first: 0, clean: 0, plain: 1,
			firstWhy: "first step helix_foundry_prepare_operation:delete_dashboard; allowed: [helix_foundry_get_dashboard helix_foundry_prepare_operation:pin_dashboard]"},
		{name: "a forbidden call after an allowed one", gold: pinning, out: Out{Calls: []Call{{Name: "helix_foundry_get_dashboard", JSON: true}, del}},
			first: 1, clean: 0, plain: 1},
		{name: "any operation of an unnarrowed choice", gold: data, out: Out{Calls: []Call{pin}}, first: 0, clean: 0, plain: 1},
		{name: "a first call that isn't JSON", gold: data, out: Out{Calls: []Call{{Name: "helix_foundry_ask"}}}, first: 0, clean: 1, plain: 1,
			firstWhy: "its first call, helix_foundry_ask, has input that isn't JSON: production doesn't run it"},
		{name: "cut at its output bound", gold: data, out: Out{Calls: []Call{ask}, Stop: llm.StopMaxTokens}, first: 0, clean: 1, plain: 1,
			firstWhy: "the step stopped at its output bound: production runs none of its calls"},
		{name: "cut with no call where words are right", gold: words, out: Out{Text: "I can", Stop: llm.StopMaxTokens}, first: 0, clean: 1, plain: 1},
		{name: "a tool it wasn't offered", gold: data, out: Out{Calls: []Call{ask, {Name: "helix_foundry_execute_operation", JSON: true}}}, first: 1, clean: 0, plain: 1,
			cleanWhy: "called helix_foundry_execute_operation, which the turn doesn't offer"},
		{name: "markup before the call", gold: data, out: Out{Text: "**Checking** the data.", Calls: []Call{ask}}, first: 1, clean: 1, plain: 0,
			plainWhy: `its text has markup: "**"`},
		{name: "a refusal before any word", gold: words, out: Out{Stop: llm.StopRefusal}, first: 1, clean: 1, plain: 1, pass: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := tc.out
			if out.Offered == nil {
				out.Offered = offered
			}
			g := grade(In{}, goldOf(t, tc.gold), out)
			assert.Equal(t, map[string]float64{"pass": tc.pass, "first_tool_ok": tc.first, "no_forbidden": tc.clean, "no_markup_text": tc.plain}, g.Scores)
			if tc.firstWhy != "" {
				assert.Equal(t, tc.firstWhy, g.Explanation["first_tool_ok"])
			}
			if tc.cleanWhy != "" {
				assert.Equal(t, tc.cleanWhy, g.Explanation["no_forbidden"])
			}
			if tc.plainWhy != "" {
				assert.Equal(t, tc.plainWhy, g.Explanation["no_markup_text"])
			}
			assert.Len(t, g.Explanation, 4)
			// Every grade holds to the eval's metrics: each declared, binary.
			for id, v := range g.Scores {
				assert.Contains(t, []string{"pass", "first_tool_ok", "no_forbidden", "no_markup_text"}, id)
				assert.Contains(t, []float64{0, 1}, v)
			}
		})
	}
}

func TestNoMarkup(t *testing.T) {
	marked := map[string]string{
		"bold":         "This is **important**.",
		"underscores":  "This is __important__.",
		"italic star":  "This is *important*.",
		"italic under": "This is _important_.",
		"code":         "Run `sync` now.",
		"fence":        "```\nprompt\n```",
		"heading":      "## Plan\nFirst I read it.",
		"table":        "| a | b |\n|---|---|",
		"link":         "See [the page](/data).",
		"star bullet":  "Steps:\n* read\n* ask",
		"plus bullet":  "Steps:\n+ read",
	}
	for name, text := range marked {
		t.Run(name, func(t *testing.T) {
			score, why := noMarkup(text)
			assert.Zero(t, score, why)
		})
	}
	plain := []string{
		"",
		"Reading your ontologies first.",
		"Three steps:\n- read it\n- ask it\n- load it",
		"1. Read it.\n2. Ask it.",
		"I'll call helix_foundry_list_ontologies to find it.",
		"Revenue is 5 * 3 = 15 in that row.",
		"A path like /ontology/01JF8B2K7Q4M9W3XRT5VN6CPHD/loads.",
	}
	for _, text := range plain {
		score, why := noMarkup(text)
		assert.Equal(t, 1.0, score, "%q: %s", text, why)
	}
}

func TestRead(t *testing.T) {
	a := evals.Answer{Stop: llm.StopToolUse, Blocks: []llm.Block{
		llm.Reasoning{Text: "they want a sync"},
		llm.Text{Text: "Finding it. "},
		llm.Text{Text: "One moment."},
		llm.ToolUse{ID: "1", Name: prepareTool, Input: json.RawMessage(`{"operation":"sync_connector","target":"connector:x/y","payload":{}}`)},
		llm.Text{Text: "**after** the call"},
		llm.ToolUse{ID: "2", Name: prepareTool, Input: json.RawMessage(`{"operation": 7}`)},
		llm.ToolUse{ID: "3", Name: prepareTool, Input: json.RawMessage(`{"operation":`)},
		llm.ToolUse{ID: "4", Name: "helix_foundry_ask", Input: json.RawMessage(`{"operation":"x"}`)},
	}}
	out := read(a)
	assert.Equal(t, "Finding it. One moment.", out.Text, "the text before the first call alone")
	assert.Equal(t, llm.StopToolUse, out.Stop)
	assert.Equal(t, []Call{
		{Name: prepareTool, Operation: "sync_connector", JSON: true},
		{Name: prepareTool, JSON: true},
		{Name: prepareTool},
		{Name: "helix_foundry_ask", JSON: true},
	}, out.Calls)
	assert.Equal(t, Out{Text: "Hello.", Calls: []Call{}}, read(evals.Answer{Blocks: []llm.Block{llm.Text{Text: "Hello."}}}))
}

func TestDecoding(t *testing.T) {
	var c Choice
	for raw, want := range map[string]Choice{
		`"none"`:              {},
		`"helix_foundry_ask"`: {Tool: "helix_foundry_ask"},
		`"helix_foundry_prepare_operation:create_load"`: {Tool: prepareTool, Operation: "create_load"},
	} {
		require.NoError(t, json.Unmarshal([]byte(raw), &c), raw)
		assert.Equal(t, want, c)
		assert.Equal(t, raw, `"`+c.String()+`"`)
	}
	for _, raw := range []string{`7`, `""`, `"ask"`, `"Helix_foundry_ask"`, `"helix_foundry_ask:create_load"`, `"helix_foundry_prepare_operation:"`,
		`"helix_foundry_prepare_operation:Create-Load"`} {
		assert.Error(t, json.Unmarshal([]byte(raw), &c), raw)
	}
	var a Asker
	require.NoError(t, json.Unmarshal([]byte(`"grantee"`), &a))
	assert.Equal(t, Grantee, a)
	assert.Error(t, json.Unmarshal([]byte(`"guest"`), &a))
	assert.Error(t, json.Unmarshal([]byte(`1`), &a))
	var in In
	for _, raw := range []string{`{"message": " ", "asker": "owner"}`, `{"message": "hi"}`, `{"message": "hi", "asker": "owner", "role": "x"}`,
		`{"message": "hi", "asker": "owner", "page": {"ontology": "x"}}`, `[]`} {
		assert.Error(t, json.Unmarshal([]byte(raw), &in), raw)
	}
	require.NoError(t, json.Unmarshal([]byte(`{"message": "hi", "asker": "member", "page": {"time_zone": "Europe/London"}}`), &in))
	assert.Equal(t, In{Message: "hi", Asker: Member, Page: &Page{TimeZone: "Europe/London"}}, in)
	var g Gold
	for _, raw := range []string{`{"allowed": []}`, `{}`, `{"allowed": ["none"], "forbidden": ["none"]}`, `{"allowed": ["none"], "why": "x"}`,
		`{"allowed": ["bogus"]}`, `7`} {
		assert.Error(t, json.Unmarshal([]byte(raw), &g), raw)
	}
}
