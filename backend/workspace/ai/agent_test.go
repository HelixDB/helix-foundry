package ai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/ontology/drafting"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/ontology/engine/contracttest"
)

// everyKind is a saved setting of each kind, priced each way a model can be.
func everyKind() map[Kind]Settings {
	cached := uint64(250)
	return map[Kind]Settings{
		KindAnthropic: claude,
		KindOpenAI:    {Provider: OpenAI{}, Models: every(Model{Name: "gpt-6.1", Price: PriceRates{Input: 1250, Output: 10000, CacheRead: &cached}})},
		KindAzureOpenAI: {Provider: AzureOpenAI{Endpoint: "https://acme.openai.azure.com/openai/v1"},
			Models: every(Model{Name: "drafts", Price: PriceTableAs{Model: "gpt-6.1"}})},
		KindBedrock: {Provider: Bedrock{Region: "eu-west-1", FIPS: true},
			Models: every(Model{Name: "eu.anthropic.claude-sonnet-5-5", Price: PriceTableAs{Model: "anthropic.claude-sonnet-5-5"}})},
		KindCohere: {Provider: Cohere{}, Models: every(Model{Name: "command-a-03-2025", Price: PriceRates{Input: 2500, Output: 10000}})},
		KindOllama: {Provider: Ollama{BaseURL: "http://127.0.0.1:11434", ContextTokens: 65536}, Models: every(Model{Name: "qwen3:32b", Price: PriceFree{}})},
		KindCompatible: {Provider: Compatible{BaseURL: "https://llm.example.com/v1", API: CompatResponses, MaxCallsInFlight: 6},
			Models: every(Model{Name: "llama-4", Price: PriceFree{}})},
	}
}

func TestAgentModels(t *testing.T) {
	ctx := context.Background()
	hosted, err := NewDeployment(hostedConfig(sentinel))
	if err != nil {
		t.Fatal(err)
	}

	// The default resolves to Helix's Claude exactly as the agent's own
	// hosted default names it: so hosted requests run as they always did.
	t.Run("runs the default as Helix's Claude", func(t *testing.T) {
		r, err := (&Resolver{DB: activeConfigs{}, Deployment: hosted}).Resolve(ctx, "ws-1")
		if err != nil {
			t.Fatal(err)
		}
		endpoint := engine.Endpoint{Provider: engine.Anthropic{}, CallTimeoutSecs: 600}
		spec := func(name string, reasoning bool) engine.ModelSpec {
			return engine.ModelSpec{Name: name, Price: engine.PriceTable{}, Reasoning: reasoning}
		}
		if got, want := r.Turn(), (engine.TurnModels{Endpoint: endpoint, Draft: spec("claude-opus-5-5", true),
			Extract: spec("claude-haiku-5-5", true), Verify: spec("claude-sonnet-5-5", true)}); got != want {
			t.Errorf("Turn() = %+v", got)
		}
		if got := r.Ask(); got != (engine.AskModels{Endpoint: endpoint, Ask: spec("claude-sonnet-5-5", true)}) {
			t.Errorf("Ask() = %+v", got)
		}
		if got := r.Extract(); got != (engine.ExtractModels{Endpoint: endpoint, Extract: spec("claude-haiku-5-5", true),
			Verify: spec("claude-sonnet-5-5", true)}) {
			t.Errorf("Extract() = %+v", got)
		}
		// Titles stay on Haiku with thinking off.
		if got := r.Title(); got != (engine.TitleModels{Endpoint: endpoint, Title: spec("claude-haiku-5-5", false)}) {
			t.Errorf("Title() = %+v", got)
		}
	})

	// Each kind's endpoint and models are what the contract names: a local
	// server's bound and context window, an Ollama model's tested digest,
	// and the reasoning knob as the probe found the model took it.
	t.Run("writes each kind's endpoint and models", func(t *testing.T) {
		kinds := everyKind()
		cached := uint64(250)
		for kind, want := range map[Kind]struct {
			endpoint engine.Endpoint
			spec     engine.ModelSpec
		}{
			KindOpenAI: {engine.Endpoint{Provider: engine.OpenAI{}, CallTimeoutSecs: 600},
				engine.ModelSpec{Name: "gpt-6.1", Price: engine.PriceRates{Input: 1250, Output: 10000, CacheRead: &cached}}},
			KindAzureOpenAI: {engine.Endpoint{Provider: engine.AzureOpenAI{Endpoint: "https://acme.openai.azure.com/openai/v1"}, CallTimeoutSecs: 600},
				engine.ModelSpec{Name: "drafts", Price: engine.PriceTableAs{Model: "gpt-6.1"}}},
			KindBedrock: {engine.Endpoint{Provider: engine.Bedrock{Region: "eu-west-1", FIPS: true}, CallTimeoutSecs: 600},
				engine.ModelSpec{Name: "eu.anthropic.claude-sonnet-5-5", Price: engine.PriceTableAs{Model: "anthropic.claude-sonnet-5-5"}}},
			// Cohere's Compatibility API, as an OpenAI-compatible server the
			// agent sends no bound and no reasoning knob, under the model's
			// output ceiling.
			KindCohere: {engine.Endpoint{
				Provider:        engine.OpenAICompatible{BaseURL: "https://api.cohere.ai/compatibility/v1", API: engine.CompatChatCompletions},
				CallTimeoutSecs: 600,
			}, engine.ModelSpec{Name: "command-a-03-2025", Price: engine.PriceRates{Input: 2500, Output: 10000}, MaxOutputTokens: 8192}},
			KindOllama: {engine.Endpoint{Provider: engine.Ollama{BaseURL: "http://127.0.0.1:11434"}, CallTimeoutSecs: 600, MaxCallsInFlight: 1},
				engine.ModelSpec{Name: "qwen3:32b", Price: engine.PriceFree{}, ContextTokens: 65536, Revision: "sha256:" + strings.Repeat("cd", 32)}},
			KindCompatible: {engine.Endpoint{
				Provider: engine.OpenAICompatible{BaseURL: "https://llm.example.com/v1", API: engine.CompatResponses}, CallTimeoutSecs: 600,
				MaxCallsInFlight: 6,
			}, engine.ModelSpec{Name: "llama-4", Price: engine.PriceFree{}}},
		} {
			r := Resolved{Source: SourceWorkspace, Settings: kinds[kind], CallTimeout: 10 * time.Minute, Report: ProbeReport{
				Checks: []ProbeCheck{{Role: "draft", Passed: true, Reasoning: false}, {Role: "ask", Passed: true, Reasoning: true}},
				Ollama: &OllamaReport{Digest: "sha256:" + strings.Repeat("cd", 32), ContextLength: 65536},
			}}
			if kind != KindOllama {
				r.Report.Ollama = nil
			}
			turn, ask := r.Turn(), r.Ask()
			draft, extract := want.spec, want.spec
			draft.Reasoning, extract.Reasoning = false, kind != KindCohere
			if turn.Endpoint != want.endpoint || !specEqual(turn.Draft, draft) || !specEqual(turn.Extract, extract) {
				t.Errorf("%s: Turn() = %+v", kind, turn)
			}
			if !specEqual(ask.Ask, extract) {
				t.Errorf("%s: Ask() = %+v", kind, ask)
			}
		}
	})

	// Every request a worker builds on any kind, and every probe, is one the
	// agent's schemas take.
	t.Run("builds requests the agent accepts, for every kind", func(t *testing.T) {
		for kind, s := range everyKind() {
			r := Resolved{Source: SourceWorkspace, Settings: s, CallTimeout: 30 * time.Minute}
			for schema, request := range map[string]any{
				"turn_request.json": engine.TurnRequest{SessionID: "s", RequestID: "r", Sources: []engine.Source{},
					Input:  engine.Start{Workflow: "w", Goals: []string{}},
					Limits: engine.Limits{MaxUSD: 1, MaxSteps: 1, MaxWallSecs: 1}, Models: r.Turn()},
				"title_request.json": engine.TitleRequest{RequestID: "gen-1", Goal: "track churn", Models: r.Title()},
				"probe_request.json": hosted.ProbeRequest("cfg-1", s, 2*time.Minute),
			} {
				raw, err := json.Marshal(request)
				if err != nil {
					t.Fatalf("%s %s: %v", kind, schema, err)
				}
				if err := contracttest.Validate(t, contracttest.Schema(t, schema), raw); err != nil {
					t.Errorf("%s: %s refused %s: %v", kind, schema, raw, err)
				}
			}
			// The ask and extract blocks are the same definitions the schemas share.
			for name, block := range map[string]any{"ask": r.Ask(), "extract": r.Extract()} {
				if _, err := json.Marshal(block); err != nil {
					t.Errorf("%s %s: %v", kind, name, err)
				}
			}
		}
		if len(everyKind()) != len(Kinds) {
			t.Fatalf("%d kinds of %d", len(everyKind()), len(Kinds))
		}
	})

	// A probe checks every role as it would run, reasoning on, and a title
	// on the extraction model without it, within the spend and time it may
	// take; it names no revision, which it reads.
	t.Run("probes every role", func(t *testing.T) {
		probe := hosted.ProbeRequest("cfg-1", everyKind()[KindOllama], 90*time.Second+time.Millisecond)
		var roles []engine.ProbeRole
		for _, c := range probe.Checks {
			roles = append(roles, c.Role)
			if c.Model.Revision != "" || c.Model.ContextTokens != 65536 || c.Model.Reasoning != (c.Role != engine.ProbeTitle) {
				t.Errorf("check %s = %+v", c.Role, c.Model)
			}
		}
		if probe.RequestID != "cfg-1" || len(roles) != len(engine.ProbeRoles) || probe.Limits != (engine.ProbeLimits{MaxUSD: 0.5, MaxWallSecs: 91}) ||
			probe.Endpoint.MaxCallsInFlight != 1 {
			t.Fatalf("probe = %+v", probe)
		}
		for i, role := range engine.ProbeRoles {
			if roles[i] != role {
				t.Fatalf("roles = %v", roles)
			}
		}
	})

	// Cohere's probe sends the reasoning knob for no role, as its runs never
	// do: a check that passed with it would leave every question refused.
	t.Run("probes Cohere without the reasoning knob", func(t *testing.T) {
		probe := hosted.ProbeRequest("cfg-1", everyKind()[KindCohere], time.Minute)
		for _, c := range probe.Checks {
			if c.Model.Reasoning {
				t.Errorf("check %s = %+v", c.Role, c.Model)
			}
		}
		if probe.Endpoint.Provider.Kind() != engine.KindOpenAICompatible || probe.Endpoint.MaxCallsInFlight != 0 || len(probe.Checks) != len(engine.ProbeRoles) {
			t.Fatalf("probe = %+v", probe)
		}
	})

	// Cohere refuses a max_tokens above a model's own ceiling, which a
	// draft's and a question's ask for: each spec carries it, a model not
	// listed the least of them.
	t.Run("caps Cohere's models at their output ceiling", func(t *testing.T) {
		for model, want := range map[string]uint32{
			"command-a-03-2025": 8192, "command-a-plus-05-2026": 64000, "command-a-reasoning-08-2025": 32768, "command-z-next": 4096,
		} {
			s := Settings{Provider: Cohere{}, Models: every(Model{Name: model, Price: PriceRates{Input: 1, Output: 2}})}
			r := Resolved{Source: SourceWorkspace, Settings: s}
			if got := r.Turn().Draft.MaxOutputTokens; got != want {
				t.Errorf("%s: MaxOutputTokens = %d, want %d", model, got, want)
			}
			if got := hosted.ProbeRequest("cfg-1", s, time.Minute).Checks[0].Model.MaxOutputTokens; got != want {
				t.Errorf("%s: the probe's MaxOutputTokens = %d", model, got)
			}
		}
		if spec := (Resolved{Settings: claude}).Turn().Draft; spec.MaxOutputTokens != 0 {
			t.Fatalf("Claude's draft spec = %+v", spec)
		}
	})

	// What a probe found is kept per check, with Ollama's digest, and is
	// what the setting then runs with.
	t.Run("keeps what the probe found", func(t *testing.T) {
		report := ReportOf(engine.ProbeResult{
			Checks: []engine.ProbeCheckResult{
				{Role: engine.ProbeDraft, Passed: true, Seconds: 3, Reasoning: true},
				{Role: engine.ProbeExtract, Passed: true, Seconds: 1, Reasoning: false},
			},
			Ollama: &engine.OllamaInfo{Digest: "sha256:ab", ContextLength: 1 << 40, Capabilities: []string{"tools"}},
		}, engine.ModelKey{})
		raw, _ := json.Marshal(report)
		const want = `{"checks":[{"role":"draft","passed":true,"reasoning":true,"seconds":3},{"role":"extract","passed":true,"reasoning":false,"seconds":1}],` +
			`"ollama":{"digest":"sha256:ab","context_length":4294967295}}`
		if string(raw) != want {
			t.Fatalf("report = %s", raw)
		}
		if !report.Reasoning(RoleDraft) || report.Reasoning(RoleExtract) || !report.Reasoning(RoleVerify) {
			t.Fatalf("reasoning = %+v", report)
		}
		if report.Failed() != nil || report.MaxOutputTokens(RoleDraft) != 0 {
			t.Fatalf("a passing report = %+v", report)
		}
	})

	// An output bound the probe had to lower is kept and run under; what the
	// provider said of a failure is kept, unless it holds the key.
	t.Run("keeps a lowered output bound and the provider's words", func(t *testing.T) {
		key := engine.NewModelKey("azure-0123456789abcdef")
		report := ReportOf(engine.ProbeResult{Checks: []engine.ProbeCheckResult{
			{Role: engine.ProbeDraft, Passed: true, Seconds: 3, Reasoning: false, MaxOutputTokens: 16384},
			{Role: engine.ProbeAsk, Failure: engine.ModelAuth, Detail: engine.ProbeKeyAuthDisabled,
				ProviderMessage: "Key based authentication is disabled for this resource."},
			{Role: engine.ProbeExtract, Failure: engine.ModelAuth, Detail: engine.ProbeNoDetail,
				ProviderMessage: "Access denied for key azure-0123456789abcdef."},
		}}, key)
		raw, _ := json.Marshal(report)
		const want = `{"checks":[{"role":"draft","passed":true,"reasoning":false,"seconds":3,"max_output_tokens":16384},` +
			`{"role":"ask","passed":false,"reasoning":false,"seconds":0,"provider_message":"Key based authentication is disabled for this resource."},` +
			`{"role":"extract","passed":false,"reasoning":false,"seconds":0}]}`
		if string(raw) != want {
			t.Fatalf("report = %s", raw)
		}
		if f := report.Failed(); f == nil || f.Role != "ask" || report.MaxOutputTokens(RoleDraft) != 16384 || report.MaxOutputTokens(RoleAsk) != 0 {
			t.Fatalf("Failed() = %+v, bounds %d", f, report.MaxOutputTokens(RoleDraft))
		}
		// The draft runs under it, as Cohere's ceiling would be lowered too.
		azure := Settings{Provider: AzureOpenAI{Endpoint: "https://acme.openai.azure.com/openai/v1"},
			Models: every(Model{Name: "prod-gpt", Price: PriceTableAs{Model: "gpt-6-luna"}})}
		turn := Resolved{Settings: azure, Report: report}.Turn()
		if turn.Draft.MaxOutputTokens != 16384 || turn.Draft.Reasoning || turn.Extract.MaxOutputTokens != 0 {
			t.Fatalf("turn = %+v", turn)
		}
		// A message is cut to its bound only after the whole was checked
		// for the key: one the key straddles the cut of is dropped whole,
		// and a long one without it is cut.
		pad := strings.Repeat("é", engine.MaxProviderMessage-10)
		long := ReportOf(engine.ProbeResult{Checks: []engine.ProbeCheckResult{
			{Role: engine.ProbeAsk, Failure: engine.ModelAuth, ProviderMessage: pad + "azure-0123456789abcdef was refused."},
			{Role: engine.ProbeDraft, Failure: engine.ModelAuth, ProviderMessage: pad + strings.Repeat("x", 30)},
		}}, key)
		if said := long.Checks[0].ProviderMessage; said != "" {
			t.Fatalf("a message the key straddles the cut of = %q", said)
		}
		if said := long.Checks[1].ProviderMessage; said != pad+"xxxxxxxxxx" {
			t.Fatalf("a long message = %q (%d characters)", said, len([]rune(said)))
		}
		cohere := Settings{Provider: Cohere{}, Models: every(Model{Name: "command-a-03-2025", Price: PriceRates{Input: 1, Output: 2}})}
		lower := ProbeReport{Checks: []ProbeCheck{{Role: "draft", Passed: true, MaxOutputTokens: 1000}, {Role: "ask", Passed: true, MaxOutputTokens: 1 << 20}}}
		if got := (Resolved{Settings: cohere, Report: lower}); got.Turn().Draft.MaxOutputTokens != 1000 || got.Ask().Ask.MaxOutputTokens == 1<<20 {
			t.Fatalf("Cohere's bounds = %d, %d", got.Turn().Draft.MaxOutputTokens, got.Ask().Ask.MaxOutputTokens)
		}
	})

	// The generator's adapter: a setting that can't run, or runs on a kind
	// the agent doesn't call, fails the attempt as worded; a model failure,
	// as the setting's draft copy says.
	t.Run("resolves what a draft runs on", func(t *testing.T) {
		r := &Resolver{DB: activeConfigs{}, Deployment: hosted}
		resolved, err := r.Resolve(ctx, "ws-1")
		if err != nil {
			t.Fatal(err)
		}
		draft, err := r.Draft(ctx, "ws-1", []string{"anthropic"})
		if err != nil || draft.Key.Reveal() != sentinel || draft.Models != resolved.Turn() ||
			draft.Rates != hosted.Catalog.Rates(KindAnthropic, resolved.Settings.Models.Draft) || draft.Rates.Output == 0 {
			t.Fatalf("Draft = %+v, %v", draft, err)
		}
		var f *drafting.Failure
		if err := draft.Failure(ctx, engine.ModelRefused); !errors.As(err, &f) || f.Message != houseDeclined || !f.Permanent {
			t.Fatalf("refused = %v", err)
		}
		if err := draft.Failure(ctx, engine.ModelAuth); !errors.As(err, &f) || f.Message != houseUnavailable || f.Permanent {
			t.Fatalf("auth = %v", err)
		}
		if got := draft.CallFailure(engine.FailedCall{Failure: engine.ModelUnavailable, HTTPStatus: 529}); got != "Claude was unavailable for the last model call (HTTP 529); Helix will retry" {
			t.Fatalf("a failed call = %q", got)
		}
		_, err = r.Draft(ctx, "ws-1", []string{"openai"})
		if !errors.As(err, &f) || !errors.Is(err, ErrNotServed) || f.Permanent || !strings.Contains(f.Message, "can't call this AI provider") {
			t.Fatalf("a kind not served = %v", err)
		}
		local := *hosted
		local.Default = nil
		_, err = (&Resolver{DB: activeConfigs{}, Deployment: &local}).Draft(ctx, "ws-1", []string{"anthropic"})
		if !errors.As(err, &f) || !f.Permanent || !strings.HasPrefix(f.Message, "No AI provider is set up") {
			t.Fatalf("none = %v", err)
		}
	})
}

// specEqual compares specs, a rate's cache pointer by value.
func specEqual(a, b engine.ModelSpec) bool {
	ra, aRates := a.Price.(engine.PriceRates)
	rb, bRates := b.Price.(engine.PriceRates)
	if aRates && bRates {
		same := ra.Input == rb.Input && ra.Output == rb.Output && (ra.CacheRead == nil) == (rb.CacheRead == nil) &&
			(ra.CacheRead == nil || *ra.CacheRead == *rb.CacheRead)
		a.Price, b.Price = nil, nil
		return same && a == b
	}
	return a == b
}
