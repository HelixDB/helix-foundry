package llm

import (
	"fmt"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/openai/openai-go/v3/shared"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// offered is offers by name, each with its efforts and whether it is the default.
func offered(offers []Offer) []string {
	out := make([]string, 0, len(offers))
	for _, o := range offers {
		out = append(out, fmt.Sprintf("%s %v %v", o.Model.Name, o.Efforts, o.Default))
	}
	return out
}

func every(m ai.Model) ai.Roles { return ai.Roles{Draft: m, Ask: m, Extract: m, Verify: m} }

func ExampleEffort_MaxOutput() {
	for _, e := range []Effort{EffortDefault, EffortLow, EffortMedium, EffortHigh} {
		fmt.Printf("%q %d\n", e.String(), e.MaxOutput())
	}
	// Output:
	// "" 8192
	// "low" 16384
	// "medium" 32768
	// "high" 65536
}

// Claude, OpenAI and Bedrock offer the setting's models, the ask model first
// and default, then the catalog's other rows of the kind; the kinds whose
// owner names every model offer only the setting's. Efforts go only to a
// model whose row reasons, on a wire that takes one, while the probe let
// the knob through.
func TestOffers(t *testing.T) {
	catalog, err := ai.VendoredCatalog()
	require.NoError(t, err)
	claude := ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}, Models: ai.Roles{
		Draft: ai.Model{Name: "claude-opus-5-5", Price: ai.PriceTable{}}, Ask: ai.Model{Name: "claude-sonnet-5-5", Price: ai.PriceTable{}},
		Extract: ai.Model{Name: "claude-haiku-5-5", Price: ai.PriceTable{}}, Verify: ai.Model{Name: "claude-sonnet-5-5", Price: ai.PriceTable{}},
	}}}
	all := fmt.Sprint(efforts)
	assert.Equal(t, []string{
		"claude-sonnet-5-5 " + all + " true", "claude-opus-5-5 " + all + " false", "claude-haiku-5-5 " + all + " false",
		"claude-opus-5 " + all + " false", "claude-opus-4-8 " + all + " false",
	}, offered(Offers(claude, catalog)), "the ask model first, the setting's next, the rest in the table's order, once each")

	// A probe that found the ask model refuses the knob offers no effort.
	refused := claude
	refused.Report = ai.ProbeReport{Checks: []ai.ProbeCheck{{Role: "ask", Passed: true, Reasoning: false}}}
	for _, o := range Offers(refused, catalog) {
		assert.Empty(t, o.Efforts, o.Model.Name)
	}

	openai := ai.Resolved{Settings: ai.Settings{Provider: ai.OpenAI{}, Models: every(ai.Model{Name: "gpt-6.1-sol", Price: ai.PriceTable{}})}}
	assert.Len(t, Offers(openai, catalog), 4, "every OpenAI row, the setting's once")

	// Azure's deployments are the owner's: priced as a reasoning row, they
	// take an effort; at rates, they take none; and no catalog row is added.
	azure := ai.Resolved{Settings: ai.Settings{Provider: ai.AzureOpenAI{Endpoint: "https://acme.openai.azure.com"}, Models: ai.Roles{
		Draft: ai.Model{Name: "sol", Price: ai.PriceTableAs{Model: "gpt-6.1-sol"}}, Ask: ai.Model{Name: "sol", Price: ai.PriceTableAs{Model: "gpt-6.1-sol"}},
		Extract: ai.Model{Name: "cheap", Price: ai.PriceRates{Input: 1, Output: 2}}, Verify: ai.Model{Name: "sol", Price: ai.PriceTableAs{Model: "gpt-6.1-sol"}},
	}}}
	assert.Equal(t, []string{"sol " + all + " true", "cheap [] false"}, offered(Offers(azure, catalog)))

	// Bedrock offers rows under the ask model's profile only, and no effort:
	// Converse takes none here.
	bedrock := ai.Resolved{Settings: ai.Settings{Provider: ai.Bedrock{Region: "us-east-1"},
		Models: every(ai.Model{Name: "global.anthropic.claude-sonnet-5-5", Price: ai.PriceTable{}})}}
	for _, o := range Offers(bedrock, catalog) {
		assert.Equal(t, "global.", ai.BedrockProfile(o.Model.Name), o.Model.Name)
		assert.Empty(t, o.Efforts, o.Model.Name)
	}
	assert.Len(t, Offers(bedrock, catalog), 6, "the global profiles' rows")
	regional := bedrock
	regional.Settings.Models = every(ai.Model{Name: "anthropic.claude-sonnet-5-5", Price: ai.PriceTable{}})
	for _, o := range Offers(regional, catalog) {
		assert.Empty(t, ai.BedrockProfile(o.Model.Name), "a region's setting stays in its region: %s", o.Model.Name)
	}

	// Helix's Claude with Helix's OpenAI beside it: OpenAI's rows follow,
	// each on OpenAI, at its row's efforts whatever the default's probe
	// found.
	key := ontologyagent.NewModelKey("sk-helix")
	extra := claude
	extra.Extras = []ai.Extra{{Provider: ai.OpenAI{}, Key: key}}
	withExtra := Offers(extra, catalog)
	require.Len(t, withExtra, 9)
	assert.Equal(t, offered(Offers(claude, catalog)), offered(withExtra[:5]), "the default's own first, as without an extra")
	assert.Equal(t, []string{"gpt-6-astra " + all + " false", "gpt-6.1-sol " + all + " false", "gpt-6-luna " + all + " false", "gpt-5.6-terra " + all + " false"},
		offered(withExtra[5:]))
	for _, o := range withExtra {
		want := ai.KindAnthropic
		if strings.HasPrefix(o.Model.Name, "gpt-") {
			want = ai.KindOpenAI
		}
		assert.Equal(t, want, o.Kind, o.Model.Name)
	}
	refusedExtra := refused
	refusedExtra.Extras = extra.Extras
	for _, o := range Offers(refusedExtra, catalog) {
		if o.Kind == ai.KindOpenAI {
			assert.Equal(t, efforts, o.Efforts, "the default's probe isn't the extra's: %s", o.Model.Name)
		} else {
			assert.Empty(t, o.Efforts, o.Model.Name)
		}
	}

	for _, settings := range []ai.Settings{
		{Provider: ai.Compatible{BaseURL: "https://llm.example.com/v1", API: ai.CompatResponses, MaxCallsInFlight: 4}, Models: every(ai.Model{Name: "m", Price: ai.PriceFree{}})},
		{Provider: ai.Ollama{BaseURL: "http://127.0.0.1:11434", ContextTokens: 65536}, Models: every(ai.Model{Name: "qwen3", Price: ai.PriceFree{}})},
		{Provider: ai.Cohere{}, Models: every(ai.Model{Name: "command-a", Price: ai.PriceRates{Input: 1, Output: 2}})},
	} {
		got := Offers(ai.Resolved{Settings: settings}, catalog)
		require.Len(t, got, 1, "%T", settings.Provider)
		assert.True(t, got[0].Default)
		assert.Empty(t, got[0].Efforts, "%T: no catalog row that reasons", settings.Provider)
	}
}

// A pick is the setting's offer, or refused: a model it doesn't list, an
// effort the model doesn't take.
func TestOffered(t *testing.T) {
	catalog, err := ai.VendoredCatalog()
	require.NoError(t, err)
	r := ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}, Models: every(ai.Model{Name: "claude-sonnet-5-5", Price: ai.PriceTable{}})}}
	o, err := Offered(r, catalog, Pick{})
	require.NoError(t, err)
	assert.Equal(t, "claude-sonnet-5-5", o.Model.Name, "no pick is the ask model")
	o, err = Offered(r, catalog, Pick{Model: "claude-opus-5-5", Effort: EffortHigh})
	require.NoError(t, err)
	assert.Equal(t, ai.Model{Name: "claude-opus-5-5", Price: ai.PriceTable{}}, o.Model)
	_, err = Offered(r, catalog, Pick{Model: "gpt-6.1-sol"})
	assert.ErrorIs(t, err, ErrNotOffered, "another kind's model")
	_, err = Offered(r, catalog, Pick{Effort: Effort(9)})
	assert.ErrorIs(t, err, ErrNotOffered, "an effort no model takes")
	free := ai.Resolved{Settings: ai.Settings{Provider: ai.Compatible{BaseURL: "https://llm.example.com/v1", API: ai.CompatChatCompletions,
		MaxCallsInFlight: 1}, Models: every(ai.Model{Name: "m", Price: ai.PriceFree{}})}}
	_, err = Offered(free, catalog, Pick{Effort: EffortLow})
	assert.ErrorIs(t, err, ErrNotOffered, "a model with no row that reasons takes no effort")
	_, err = New(r, catalog, Pick{Model: "claude-unknown"})
	assert.ErrorIs(t, err, ErrNotOffered, "New refuses as Offered does")

	// With OpenAI beside the default, its models are offered on it.
	r.Extras = []ai.Extra{{Provider: ai.OpenAI{}}}
	o, err = Offered(r, catalog, Pick{Model: "gpt-6.1-sol", Effort: EffortMedium})
	require.NoError(t, err)
	assert.Equal(t, Offer{Model: ai.Model{Name: "gpt-6.1-sol", Price: ai.PriceTable{}}, Kind: ai.KindOpenAI, Efforts: efforts}, o)
	o, err = Offered(r, catalog, Pick{})
	require.NoError(t, err)
	assert.Equal(t, ai.KindAnthropic, o.Kind, "no pick stays on the default")
}

// A pick reaches the wire: Claude thinks adaptively at the effort picked,
// and as claudeThinkingOf says without one (TestNoEffortOnTheWire); the
// OpenAI wires reason at the effort picked, else sent low in no pick's room;
// the output room grows with the effort picked, within the row's limit.
func TestNewSendsThePick(t *testing.T) {
	catalog, err := ai.VendoredCatalog()
	require.NoError(t, err)
	key := ontologyagent.NewModelKey("k")
	claude := ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}, Models: every(ai.Model{Name: "claude-sonnet-5-5", Price: ai.PriceTable{}})}, Key: key}

	plain, err := New(claude, catalog, Pick{})
	require.NoError(t, err)
	assert.Equal(t, 16384, plain.MaxOutput, "Sonnet 5.5 thinks unasked: Low's room")
	params, err := plain.Model.(*anthropicModel).params(Request{MaxOutput: plain.MaxOutput, Messages: []Message{{Role: Assistant, Content: []Block{
		Reasoning{Writer: plain.Model.(*anthropicModel).writer, Signature: "s", Text: "thought"}, Text{Text: "hi"}}}}})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"thinking": map[string]any{"type": "adaptive"}, "output_config": map[string]any{"effort": "low"}}, params.ExtraFields(),
		"at low effort: left out, it would think at its default, high")
	require.Len(t, params.Messages, 1)
	require.NotNil(t, params.Messages[0].OfAssistant)
	assert.Len(t, params.Messages[0].OfAssistant.Content, 2, "its thinking goes back unchanged")

	high, err := New(claude, catalog, Pick{Model: "claude-opus-5-5", Effort: EffortHigh})
	require.NoError(t, err)
	m := high.Model.(*anthropicModel)
	assert.Equal(t, "claude-opus-5-5", m.model)
	assert.Equal(t, 65536, high.MaxOutput)
	assert.Equal(t, Pricer{Input: 4000, Output: 20000, CacheRead: 200, CacheWrite: 5000}, high.Pricer, "priced by the picked model's row")
	params, err = m.params(Request{MaxOutput: high.MaxOutput, Messages: []Message{{Role: Assistant, Content: []Block{
		Reasoning{Writer: m.writer, Signature: "s", Text: "thought"}, Reasoning{Writer: "anthropic:other", Signature: "s", Text: "theirs"}, Text{Text: "hi"}}}}})
	require.NoError(t, err)
	assert.NotNil(t, params.Thinking.OfAdaptive)
	assert.Equal(t, anthropic.OutputConfigEffortHigh, params.OutputConfig.Effort)
	assert.EqualValues(t, 65536, params.MaxTokens)
	assert.Len(t, params.Messages[0].OfAssistant.Content, 2, "its own thinking goes back, another model's doesn't")

	openai := ai.Resolved{Settings: ai.Settings{Provider: ai.OpenAI{}, Models: every(ai.Model{Name: "gpt-6.1-sol", Price: ai.PriceTable{}})}, Key: key}
	for pick, want := range map[Effort]shared.ReasoningEffort{
		EffortDefault: shared.ReasoningEffortLow, EffortLow: shared.ReasoningEffortLow, EffortMedium: shared.ReasoningEffortMedium,
		EffortHigh: shared.ReasoningEffortHigh,
	} {
		b, err := New(openai, catalog, Pick{Effort: pick})
		require.NoError(t, err)
		rm := b.Model.(*responsesModel)
		assert.Equal(t, want, rm.effort, pick.String())
		assert.Equal(t, pick.MaxOutput(), b.MaxOutput, "%q: the room is the pick's, no pick's 8192 though sent low", pick)
		p, err := rm.params(Request{MaxOutput: b.MaxOutput})
		require.NoError(t, err)
		assert.Equal(t, want, p.Reasoning.Effort)
	}
	refused := openai
	refused.Report = ai.ProbeReport{Checks: []ai.ProbeCheck{{Role: "ask", Passed: true, Reasoning: false}}}
	b, err := New(refused, catalog, Pick{})
	require.NoError(t, err)
	assert.Empty(t, b.Model.(*responsesModel).effort, "a model that refused the knob is sent none")
	assert.Equal(t, 8192, b.MaxOutput, "and no knob is no pick's room")

	// A picked model whose row doesn't reason (one at the owner's rates) is
	// sent no knob, though the ask model takes one.
	rated := openai
	rated.Settings.Models.Extract = ai.Model{Name: "ft:gpt-6-luna:acme", Price: ai.PriceRates{Input: 1, Output: 2}}
	b, err = New(rated, catalog, Pick{Model: "ft:gpt-6-luna:acme"})
	require.NoError(t, err)
	rm := b.Model.(*responsesModel)
	assert.Equal(t, "ft:gpt-6-luna:acme", rm.model)
	assert.Empty(t, rm.effort, "a model that doesn't reason is sent no knob")
	p, err := rm.params(Request{MaxOutput: b.MaxOutput})
	require.NoError(t, err)
	assert.Empty(t, p.Reasoning.Effort)
	assert.Equal(t, 8192, b.MaxOutput)
	b, err = New(rated, catalog, Pick{})
	require.NoError(t, err)
	assert.Equal(t, shared.ReasoningEffortLow, b.Model.(*responsesModel).effort, "the ask model still reasons low")
	_, err = New(rated, catalog, Pick{Model: "ft:gpt-6-luna:acme", Effort: EffortLow})
	assert.ErrorIs(t, err, ErrNotOffered, "and takes no effort")

	// Azure's deployment with no pick is sent low as OpenAI's is, in no
	// pick's room.
	azure := ai.Resolved{Settings: ai.Settings{Provider: ai.AzureOpenAI{Endpoint: "https://acme.openai.azure.com"},
		Models: every(ai.Model{Name: "sol", Price: ai.PriceTableAs{Model: "gpt-6.1-sol"}})}, Key: key}
	b, err = New(azure, catalog, Pick{})
	require.NoError(t, err)
	assert.Equal(t, shared.ReasoningEffortLow, b.Model.(*responsesModel).effort)
	assert.Equal(t, 8192, b.MaxOutput)
	b, err = New(azure, catalog, Pick{Effort: EffortLow})
	require.NoError(t, err)
	assert.Equal(t, shared.ReasoningEffortLow, b.Model.(*responsesModel).effort, "Low picked sends the same knob")
	assert.Equal(t, 16384, b.MaxOutput, "in Low's room")

	// A row that writes less than the effort's room bounds it.
	small, err := ai.ParseCatalog([]byte(`{"models":[{"kind":"openai","model":"gpt-small","output":1,"reasoning":true,"max_output":20000}]}`))
	require.NoError(t, err)
	b, err = New(ai.Resolved{Settings: ai.Settings{Provider: ai.OpenAI{}, Models: every(ai.Model{Name: "gpt-small", Price: ai.PriceTable{}})}, Key: key},
		small, Pick{Effort: EffortHigh})
	require.NoError(t, err)
	assert.Equal(t, 20000, b.MaxOutput)

	chat := ai.Resolved{Settings: ai.Settings{Provider: ai.Compatible{BaseURL: "https://llm.example.com/v1", API: ai.CompatChatCompletions, MaxCallsInFlight: 1},
		Models: every(ai.Model{Name: "m", Price: ai.PriceFree{}})}}
	b, err = New(chat, catalog, Pick{})
	require.NoError(t, err)
	assert.Equal(t, shared.ReasoningEffortLow, b.Model.(*chatModel).effort, "a custom server reasons low, as before picks")
	assert.Equal(t, 8192, b.MaxOutput, "in no pick's room: a 16k server still runs every unpicked turn")

	// Claude that can go without thinking keeps the default room.
	b, err = New(claude, catalog, Pick{Model: "claude-haiku-5-5"})
	require.NoError(t, err)
	assert.Equal(t, EffortDefault.MaxOutput(), b.MaxOutput)
}

// A pick of an extra's model runs on the extra's provider, priced by its
// row, at its wire's default without a pick: OpenAI sent low in no pick's room, Claude not
// thinking, or as little as its model can. The default's ask model still runs on the default.
func TestNewOnAnExtra(t *testing.T) {
	catalog, err := ai.VendoredCatalog()
	require.NoError(t, err)
	claude := ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}, Models: every(ai.Model{Name: "claude-sonnet-5-5", Price: ai.PriceTable{}})},
		Key: ontologyagent.NewModelKey("sk-ant"), Extras: []ai.Extra{{Provider: ai.OpenAI{}, Key: ontologyagent.NewModelKey("sk-openai")}}}
	b, err := New(claude, catalog, Pick{Model: "gpt-6-luna"})
	require.NoError(t, err)
	rm := b.Model.(*responsesModel)
	assert.Equal(t, responsesOpenAI, rm.host)
	assert.Equal(t, "gpt-6-luna", rm.model)
	assert.Equal(t, shared.ReasoningEffortLow, rm.effort, "no pick on OpenAI's wire is sent low")
	assert.Equal(t, EffortDefault.MaxOutput(), b.MaxOutput, "in no pick's room")
	want, err := NewPricer(catalog, ai.KindOpenAI, ai.Model{Name: "gpt-6-luna", Price: ai.PriceTable{}})
	require.NoError(t, err)
	assert.Equal(t, want, b.Pricer, "priced by OpenAI's row")
	b, err = New(claude, catalog, Pick{Model: "gpt-6-astra", Effort: EffortHigh})
	require.NoError(t, err)
	assert.Equal(t, shared.ReasoningEffortHigh, b.Model.(*responsesModel).effort)
	b, err = New(claude, catalog, Pick{})
	require.NoError(t, err)
	assert.Equal(t, "claude-sonnet-5-5", b.Model.(*anthropicModel).model, "no pick runs the default's ask model")

	// Claude beside an OpenAI default: Opus 5.5 always thinks, so no pick is
	// its least, in Low's room.
	openai := ai.Resolved{Settings: ai.Settings{Provider: ai.OpenAI{}, Models: every(ai.Model{Name: "gpt-6.1-sol", Price: ai.PriceTable{}})},
		Extras: []ai.Extra{{Provider: ai.Anthropic{}, Key: ontologyagent.NewModelKey("sk-ant")}}}
	b, err = New(openai, catalog, Pick{Model: "claude-opus-5-5"})
	require.NoError(t, err)
	am := b.Model.(*anthropicModel)
	assert.Equal(t, "claude-opus-5-5", am.model)
	assert.Empty(t, am.effort, "no effort was picked")
	assert.Equal(t, claudeLeast, claudeThinkingOf(am.model))
	assert.Equal(t, EffortLow.MaxOutput(), b.MaxOutput)
	b, err = New(openai, catalog, Pick{Model: "claude-opus-5-5", Effort: EffortMedium})
	require.NoError(t, err)
	assert.Equal(t, anthropic.OutputConfigEffortMedium, b.Model.(*anthropicModel).effort)

	// A workspace's own provider has no extras: another kind's model is refused.
	own := claude
	own.Source, own.Extras = ai.SourceWorkspace, nil
	_, err = New(own, catalog, Pick{Model: "gpt-6-luna"})
	assert.ErrorIs(t, err, ErrNotOffered)
}
