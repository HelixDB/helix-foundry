package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// fmtAll prints v every way fmt can.
func fmtAll(v any) string { return fmt.Sprintf("%v %+v %#v %s", v, v, v, v) }

func TestNewDeployment(t *testing.T) {
	// Hosted Foundry offers Claude to bring a key for, beside Helix's Claude.
	t.Run("reads Helix's Claude", func(t *testing.T) {
		d, err := NewDeployment(hostedConfig(sentinel))
		if err != nil {
			t.Fatal(err)
		}
		if d.Default == nil || d.Default.Settings.Provider != (Anthropic{}) || d.Default.Key.Reveal() != sentinel || d.Local {
			t.Fatalf("NewDeployment() = %+v", d)
		}
		if !d.Offers(KindAnthropic) || d.Offers(KindOpenAI) || d.Rules.AllowPrivate {
			t.Fatalf("kinds %v, rules %+v", d.Kinds, d.Rules)
		}
		if roles, _ := Suggested(KindAnthropic); d.Default.Settings.Models != roles {
			t.Fatalf("the default's models %+v are not Claude's suggestions", d.Default.Settings.Models)
		}
	})

	// The backend reads and saves settings without Helix's key; the workers
	// that call the model are refused it by config.
	t.Run("reads the default without a key in cloud", func(t *testing.T) {
		d, err := NewDeployment(hostedConfig(""))
		if err != nil || !d.Default.Key.IsZero() {
			t.Fatalf("NewDeployment() = %+v, %v", d, err)
		}
	})

	// A default is checked as an owner's save would be, at start: hosted, a
	// bad one fails the boot rather than every run; a local install starts
	// with none, saying why (Problem), and its owner chooses one.
	bedrock, _ := Suggested(KindBedrock)
	profile := bedrock.Ask.Name
	for name, tc := range map[string]struct {
		mutate func(*config.Config)
		want   string
	}{
		"an unknown kind offered":     {func(c *config.Config) { c.Foundry.AI.Kinds = []string{"anthropic", "gemini"} }, "foundry.ai.kinds"},
		"a kind offered twice":        {func(c *config.Config) { c.Foundry.AI.Kinds = []string{"anthropic", "anthropic"} }, "twice"},
		"an unknown default":          {func(c *config.Config) { c.Foundry.AI.Default.Provider = "gemini" }, "foundry.ai.default.provider"},
		"another kind's field":        {func(c *config.Config) { c.Foundry.AI.Default.BaseURL = "https://proxy.example.com" }, "base_url is not used by anthropic"},
		"an unpriced model":           {func(c *config.Config) { c.Foundry.AI.Default.Models.Ask = "claude-next" }, "models.ask"},
		"a model name with a space":   {func(c *config.Config) { c.Foundry.AI.Default.Models.Draft = "claude opus" }, "models.draft.name"},
		"no default in cloud":         {func(c *config.Config) { c.Foundry.AI.Default = config.AIDefault{} }, "required in cloud"},
		"an over-long key":            {func(c *config.Config) { c.Foundry.AI.Default.APIKey = strings.Repeat("k", MaxKeyBytes+1) }, "longer than"},
		"a keyed Ollama locally":      {local(config.AIDefault{Provider: "ollama", APIKey: "sk", BaseURL: "http://127.0.0.1:11434", Models: models("qwen3:32b")}, true), "FOUNDRY_AI_API_KEY: ollama takes no key"},
		"a keyless Claude locally":    {local(config.AIDefault{Provider: "anthropic", Models: models("claude-opus-5-5")}, true), "FOUNDRY_AI_API_KEY is required"},
		"a keyless OpenAI locally":    {local(config.AIDefault{Provider: "openai", Models: models("gpt-6.1-sol")}, true), "FOUNDRY_AI_API_KEY is required"},
		"an unpriced OpenAI locally":  {local(config.AIDefault{Provider: "openai", APIKey: "sk-proj-x", Models: models("gpt-next")}, true), "no price for this openai model"},
		"an Azure default off Azure":  {local(config.AIDefault{Provider: "azure_openai", APIKey: "k", Endpoint: "https://llm.example.com", Models: models("gpt-6.1-sol")}, true), "FOUNDRY_AI_ENDPOINT must be an Azure OpenAI endpoint"},
		"an endpoint for OpenAI":      {local(config.AIDefault{Provider: "openai", APIKey: "k", Endpoint: "https://acme.openai.azure.com", Models: models("gpt-6.1-sol")}, true), "FOUNDRY_AI_ENDPOINT is not used by openai"},
		"a keyless Bedrock locally":   {local(config.AIDefault{Provider: "bedrock", Region: "us-east-1", Models: models(profile)}, true), "FOUNDRY_AI_API_KEY is required"},
		"a Bedrock default anywhere":  {local(config.AIDefault{Provider: "bedrock", APIKey: "ABSK-k", Models: models(profile)}, true), "FOUNDRY_AI_REGION must be an AWS region"},
		"a Bedrock region as a host":  {local(config.AIDefault{Provider: "bedrock", APIKey: "ABSK-k", Region: "bedrock-runtime.us-east-1.amazonaws.com", Models: models(profile)}, true), "FOUNDRY_AI_REGION must be"},
		"an unpriced Bedrock model":   {local(config.AIDefault{Provider: "bedrock", APIKey: "ABSK-k", Region: "us-east-1", Models: models("us.anthropic.claude-next")}, true), "no price for this bedrock model"},
		"a base URL for Bedrock":      {local(config.AIDefault{Provider: "bedrock", APIKey: "ABSK-k", Region: "us-east-1", BaseURL: "https://bedrock.example.com", Models: models(profile)}, true), "FOUNDRY_AI_BASE_URL is not used by bedrock"},
		"a session's Bedrock key":     {local(config.AIDefault{Provider: "bedrock", APIKey: "bedrock-api-key-" + strings.Repeat("Ym", 600), Region: "us-east-1", Models: models(profile)}, true), "use a long-term Bedrock API key"},
		"a region for Claude":         {func(c *config.Config) { c.Foundry.AI.Default.Region = "us-east-1" }, "region is not used by anthropic"},
		"a Cohere default":            {local(config.AIDefault{Provider: "cohere", APIKey: "co-k", Models: models("command-a-03-2025")}, true), "cohere can't be a default"},
		"http without private hosts":  {local(config.AIDefault{Provider: "openai_compatible", BaseURL: "http://127.0.0.1:8000/v1", Models: models("m")}, false), "FOUNDRY_AI_BASE_URL must"},
		"an unknown API for a server": {local(config.AIDefault{Provider: "openai_compatible", BaseURL: "https://llm.example.com/v1", API: "messages", Models: models("m")}, true), "FOUNDRY_AI_API must be chat_completions or responses"},
		"an extra of an unknown kind": {func(c *config.Config) { c.Foundry.AI.Extra = map[string]config.AIExtra{"gemini": {APIKey: "k"}} }, "foundry.ai.extra.gemini"},
		"an extra of the default's kind": {func(c *config.Config) { c.Foundry.AI.Extra = map[string]config.AIExtra{"anthropic": {APIKey: "k"}} },
			"foundry.ai.extra.anthropic is the default's own kind"},
		"an extra with an endpoint of its own": {func(c *config.Config) { c.Foundry.AI.Extra = map[string]config.AIExtra{"azure_openai": {APIKey: "k"}} },
			"an extra is anthropic or openai"},
		"a Cohere extra":  {func(c *config.Config) { c.Foundry.AI.Extra = map[string]config.AIExtra{"cohere": {APIKey: "k"}} }, "an extra is anthropic or openai"},
		"an Ollama extra": {func(c *config.Config) { c.Foundry.AI.Extra = map[string]config.AIExtra{"ollama": {}} }, "an extra is anthropic or openai"},
		"an over-long extra": {func(c *config.Config) {
			c.Foundry.AI.Extra = map[string]config.AIExtra{"openai": {APIKey: strings.Repeat("k", MaxKeyBytes+1)}}
		}, "longer than"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			cfg := hostedConfig(sentinel)
			tc.mutate(cfg)
			d, err := NewDeployment(cfg)
			why := ""
			switch {
			case err != nil:
				why = err.Error()
			case cfg.Host.Local && d.Default == nil && d.Current() == nil:
				why = d.Problem
			}
			if !strings.Contains(why, tc.want) || (err == nil) != cfg.Host.Local {
				t.Fatalf("NewDeployment() = %+v, %v; want a refusal naming %q, fatal only hosted", d, err, tc.want)
			}
			if strings.Contains(why, sentinel) {
				t.Fatalf("the refusal names the key: %v", why)
			}
		})
	}

	// Extras sit beside a named default: beside none, the install's
	// configuration is wrong, and it doesn't start, as config refuses it.
	t.Run("refuses an extra with no default", func(t *testing.T) {
		cfg := hostedConfig(sentinel)
		local(config.AIDefault{}, true)(cfg)
		cfg.Foundry.AI.Extra = map[string]config.AIExtra{"openai": {APIKey: "k"}}
		if _, err := NewDeployment(cfg); err == nil || !strings.Contains(err.Error(), "names no provider") {
			t.Fatalf("NewDeployment() = %v; want a refusal naming no provider", err)
		}
	})

	// An extra that doesn't check never takes a local install's default
	// away: it runs without it, and Dropped says why, by its .env variable.
	t.Run("drops a local install's extras that don't check", func(t *testing.T) {
		for name, tc := range map[string]struct {
			extra map[string]config.AIExtra
			want  string
		}{
			"keyless":   {map[string]config.AIExtra{"openai": {}}, "FOUNDRY_AI_EXTRA_OPENAI_API_KEY is required"},
			"over-long": {map[string]config.AIExtra{"openai": {APIKey: strings.Repeat("k", MaxKeyBytes+1)}}, "FOUNDRY_AI_EXTRA_OPENAI_API_KEY is longer than"},
			"the default's own kind": {map[string]config.AIExtra{"anthropic": {APIKey: sentinel}, "openai": {APIKey: "sk-ok"}},
				"FOUNDRY_AI_EXTRA_ANTHROPIC_API_KEY is the default's own kind"},
		} {
			t.Run(name, func(t *testing.T) {
				cfg := hostedConfig(sentinel)
				local(cfg.Foundry.AI.Default, true)(cfg)
				cfg.Foundry.AI.Extra = tc.extra
				d, err := NewDeployment(cfg)
				if err != nil || d.Problem != "" || d.Default == nil || d.Current() == nil {
					t.Fatalf("NewDeployment() = %+v, %v; want the default, without the extra", d, err)
				}
				if got := d.Default.DroppedText(); !strings.HasPrefix(got, tc.want) || strings.Contains(got, sentinel) {
					t.Fatalf("DroppedText() = %q; want %q", got, tc.want)
				}
				// Only the extras that check are offered.
				if _, ok := tc.extra["openai"]; ok && tc.extra["openai"].APIKey == "sk-ok" {
					if len(d.Default.Extras) != 1 || d.Default.Extras[0].Provider != (OpenAI{}) {
						t.Fatalf("extras = %+v", d.Default.Extras)
					}
				} else if len(d.Default.Extras) != 0 {
					t.Fatalf("extras = %+v", d.Default.Extras)
				}
				dropped, err := d.CheckDefault(cfg.Foundry.AI.Default, tc.extra)
				if err != nil || len(dropped) != 1 {
					t.Fatalf("CheckDefault() = %v, %v", dropped, err)
				}
			})
		}
	})

	// Helix's OpenAI key beside its Claude: an extra, which hosted needs no
	// key for where no model calls are made.
	t.Run("reads extras beside the default", func(t *testing.T) {
		cfg := hostedConfig(sentinel)
		cfg.Foundry.AI.Extra = map[string]config.AIExtra{"openai": {APIKey: "sk-helix"}}
		d, err := NewDeployment(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got := d.Default.Extras; len(got) != 1 || got[0].Provider != (OpenAI{}) || got[0].Key.Reveal() != "sk-helix" {
			t.Fatalf("extras = %+v", got)
		}
		if d.Offers(KindOpenAI) {
			t.Fatal("an extra is offered to owners")
		}
		cfg.Foundry.AI.Extra = map[string]config.AIExtra{"openai": {}}
		if d, err = NewDeployment(cfg); err != nil || len(d.Default.Extras) != 1 || !d.Default.Extras[0].Key.IsZero() {
			t.Fatalf("keyless hosted extra: %+v, %v", d, err)
		}
		// An OpenAI default takes Claude beside it, in kind order.
		local(config.AIDefault{Provider: "openai", APIKey: "sk-local", Models: models("gpt-6.1-sol")}, true)(cfg)
		cfg.Foundry.AI.Extra = map[string]config.AIExtra{"anthropic": {APIKey: "sk-ant-local"}}
		if d, err = NewDeployment(cfg); err != nil || len(d.Default.Extras) != 1 || d.Default.Extras[0].Provider != (Anthropic{}) {
			t.Fatalf("Claude beside OpenAI: %+v, %v", d, err)
		}
		if printed := fmtAll(d.Default.Extras); strings.Contains(printed, "sk-ant-local") {
			t.Fatalf("an extra prints its key: %s", printed)
		}
	})

	// A local install may have no provider, or run on a server on the same
	// machine, priced free.
	t.Run("reads a local install's default", func(t *testing.T) {
		cfg := config.Defaults()
		cfg.Host.Local = true
		d, err := NewDeployment(&cfg)
		if err != nil || d.Default != nil || !d.Local {
			t.Fatalf("no default: %+v, %v", d, err)
		}
		cfg.Foundry.AI.AllowPrivateHosts = true
		cfg.Foundry.AI.Default = config.AIDefault{Provider: "ollama", BaseURL: "http://127.0.0.1:11434/", Models: models("qwen3:32b")}
		d, err = NewDeployment(&cfg)
		if err != nil {
			t.Fatal(err)
		}
		want := Ollama{BaseURL: "http://127.0.0.1:11434", ContextTokens: DefaultContextTokens}
		if d.Default.Settings.Provider != want || d.Default.Settings.Models.Draft.Price != (PriceFree{}) {
			t.Fatalf("the Ollama default = %+v", d.Default.Settings)
		}
		// OpenAI and an Azure resource's deployments, named as the models they
		// deploy, are priced by the table under the install's key.
		cfg.Foundry.AI.Default = config.AIDefault{Provider: "openai", APIKey: "sk-proj-local", Models: models("gpt-6.1-sol")}
		if d, err = NewDeployment(&cfg); err != nil || d.Default.Settings.Provider != (OpenAI{}) || d.Default.Key.Reveal() != "sk-proj-local" ||
			d.Default.Settings.Models.Ask != (Model{Name: "gpt-6.1-sol", Price: PriceTable{}}) {
			t.Fatalf("the OpenAI default = %+v, %v", d, err)
		}
		cfg.Foundry.AI.Default = config.AIDefault{Provider: "azure_openai", APIKey: "azure-key", Endpoint: "https://Acme.openai.azure.com/", Models: models("gpt-6-luna")}
		if d, err = NewDeployment(&cfg); err != nil || d.Default.Settings.Provider != (AzureOpenAI{Endpoint: "https://acme.openai.azure.com/openai/v1"}) ||
			d.Default.Settings.Models.Draft != (Model{Name: "gpt-6-luna", Price: PriceTable{}}) || d.Problem != "" {
			t.Fatalf("the Azure default = %+v, %v", d, err)
		}
		// A deployment named otherwise, from the portal's Target URI, is priced
		// as the dearest OpenAI model: .env names no price, and the caps must
		// never count it low.
		cfg.Foundry.AI.Default = config.AIDefault{Provider: "azure_openai", APIKey: "azure-key",
			Endpoint: "https://acme.openai.azure.com/openai/deployments/gpt-4o/chat/completions?api-version=2025-01-01-preview",
			Models:   config.AIModels{Draft: "gpt-4o", Ask: "gpt-6.1-sol", Extract: "gpt-4o-mini", Verify: "gpt-4o"}}
		if d, err = NewDeployment(&cfg); err != nil || d.Default == nil {
			t.Fatalf("the Azure default = %+v, %v", d, err)
		}
		if m := d.Default.Settings.Models; m.Draft != (Model{Name: "gpt-4o", Price: PriceTableAs{Model: "gpt-6-astra"}}) ||
			m.Ask != (Model{Name: "gpt-6.1-sol", Price: PriceTable{}}) || m.Extract.Price != (PriceTableAs{Model: "gpt-6-astra"}) {
			t.Fatalf("the Azure default's prices = %+v", m)
		}
		// Amazon Bedrock in the install's region, on an inference profile
		// priced as its model, under the install's Bedrock API key.
		cfg.Foundry.AI.Default = config.AIDefault{Provider: "bedrock", APIKey: "ABSK-local-key", Region: "eu-west-1", Models: models(profile)}
		if d, err = NewDeployment(&cfg); err != nil || d.Default.Settings.Provider != (Bedrock{Region: "eu-west-1"}) || d.Default.Key.Reveal() != "ABSK-local-key" ||
			d.Default.Settings.Models.Draft != (Model{Name: profile, Price: PriceTable{}}) || Label(d.Default.Settings.Provider) != "Amazon Bedrock" {
			t.Fatalf("the Bedrock default = %+v, %v", d, err)
		}
	})
}

// local makes c a local install with default def.
func local(def config.AIDefault, allowPrivate bool) func(*config.Config) {
	return func(c *config.Config) {
		c.Host.Local = true
		c.Foundry.AI.Default = def
		c.Foundry.AI.AllowPrivateHosts = allowPrivate
	}
}

func models(name string) config.AIModels {
	return config.AIModels{Draft: name, Ask: name, Extract: name, Verify: name}
}

// A local install that configures no default may find one on its machine:
// Current reads the one found last, checked, so a model found later is used
// without a restart. Only such an install looks.
func TestDetectedDefault(t *testing.T) {
	cfg := hostedConfig("")
	local(config.AIDefault{}, true)(cfg)
	cfg.Foundry.AI.Kinds = []string{"ollama", "anthropic"}
	found := &config.LiveAIDefault{}
	cfg.Host.DetectedAI = found
	d, err := NewDeployment(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if d.Default != nil || d.Detected != found || d.Current() != nil {
		t.Fatalf("before a look: %+v", d)
	}
	found.Store(config.DetectedAIDefault{Default: config.AIDefault{Provider: "ollama", BaseURL: "HTTP://127.0.0.1:11434/", Models: models("llama3.2:1b")}})
	cur := d.Current()
	if cur == nil || cur.Settings.Provider != (Ollama{BaseURL: "http://127.0.0.1:11434", ContextTokens: DefaultContextTokens}) ||
		cur.Settings.Models.Ask != (Model{Name: "llama3.2:1b", Price: PriceFree{}}) || !cur.Key.IsZero() {
		t.Fatalf("found Ollama: %+v", cur)
	}
	if _, err := d.CheckDefault(found.Load().Default, nil); err != nil {
		t.Fatal(err)
	}
	found.Store(config.DetectedAIDefault{Default: config.AIDefault{Provider: "anthropic", APIKey: sentinel, Models: models("claude-sonnet-5-5")}})
	if cur := d.Current(); cur == nil || cur.Settings.Provider != (Anthropic{}) || cur.Key.Reveal() != sentinel {
		t.Fatalf("found Claude: %+v", cur)
	}
	// A workspace without a setting of its own runs on it.
	r := &Resolver{DB: activeConfigs{}, Deployment: d}
	if got, err := r.Resolve(context.Background(), "ws-1"); err != nil || got.Source != SourceFound || got.Key.Reveal() != sentinel || got.Extras != nil {
		t.Fatalf("Resolve() = %+v, %v", got, err)
	}
	// The OpenAI key found beside it is an extra, which a resolve carries.
	extra := map[string]config.AIExtra{"openai": {APIKey: "sk-found"}}
	found.Store(config.DetectedAIDefault{Default: found.Load().Default, Extra: extra})
	if got, err := r.Resolve(context.Background(), "ws-1"); err != nil || len(got.Extras) != 1 || got.Extras[0].Provider != (OpenAI{}) ||
		got.Extras[0].Key.Reveal() != "sk-found" {
		t.Fatalf("Resolve() with an extra = %+v, %v", got, err)
	}
	if cur := d.Current(); cur == nil || len(cur.Extras) != 1 || cur.Extras[0].Provider != (OpenAI{}) || cur.Extras[0].Key.Reveal() != "sk-found" {
		t.Fatalf("Current() with an extra = %+v", cur)
	}
	if dropped, err := d.CheckDefault(found.Load().Default, extra); err != nil || dropped != nil {
		t.Fatal(dropped, err)
	}
	// An extra that doesn't check is left out: the found default still runs.
	bad := map[string]config.AIExtra{"anthropic": {APIKey: "k"}}
	found.Store(config.DetectedAIDefault{Default: found.Load().Default, Extra: bad})
	if cur := d.Current(); cur == nil || cur.Settings.Provider != (Anthropic{}) || len(cur.Extras) != 0 {
		t.Fatalf("Current() with an extra that doesn't check = %+v", cur)
	}
	if dropped, err := d.CheckDefault(found.Load().Default, bad); err != nil || len(dropped) != 1 || dropped["anthropic"] == nil {
		t.Fatal(dropped, err)
	}
	// One that doesn't check is none, as is none found.
	unusable := config.AIDefault{Provider: "ollama", BaseURL: "http://127.0.0.1:11434/v1", Models: models("m")}
	found.Store(config.DetectedAIDefault{Default: unusable})
	if _, err := d.CheckDefault(unusable, nil); d.Current() != nil || err == nil {
		t.Fatal("used a default that doesn't check")
	}
	found.Store(config.DetectedAIDefault{Summary: "none"})
	if d.Current() != nil || !errors.Is(r.Usable(context.Background(), "ws-1"), ErrNotConfigured) {
		t.Fatal("none found is a default")
	}

	// A configured default wins, and the two exclude each other.
	t.Run("with a configured default", func(t *testing.T) {
		cfg := hostedConfig(sentinel)
		local(cfg.Foundry.AI.Default, true)(cfg)
		cfg.Host.DetectedAI = found
		if _, err := NewDeployment(cfg); err == nil || !strings.Contains(err.Error(), "finds its default only when it sets none") {
			t.Fatalf("err = %v", err)
		}
		cfg.Host.DetectedAI = nil
		d, err := NewDeployment(cfg)
		if err != nil || d.Current() != d.Default || d.Current() == nil {
			t.Fatalf("configured: %+v, %v", d, err)
		}
	})
	t.Run("hosted", func(t *testing.T) {
		cfg := hostedConfig(sentinel)
		cfg.Host.DetectedAI = found
		if _, err := NewDeployment(cfg); err == nil || !strings.Contains(err.Error(), "only a local install") {
			t.Fatalf("err = %v", err)
		}
	})
}

// The dearest row prices an Azure default's other deployments, a tie
// going to the first name; a kind with no rows has none.
func TestDearest(t *testing.T) {
	catalog, err := VendoredCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[Kind]string{KindAzureOpenAI: "gpt-6-astra", KindOpenAI: "gpt-6-astra", KindAnthropic: "claude-opus-4-8", KindCohere: ""} {
		if got, ok := catalog.Dearest(kind); got.Model != want || ok != (want != "") {
			t.Errorf("Dearest(%s) = %q, %v; want %q", kind, got.Model, ok, want)
		}
	}
}

// A local install's configured default runs with what testing it at start
// found, once that test ends; before, and with a report that doesn't read,
// untested.
func TestCurrentReadsTheDefaultsTest(t *testing.T) {
	cfg := config.Defaults()
	cfg.Host.Local, cfg.Host.DefaultTest = true, &config.LiveAIReport{}
	cfg.Foundry.AI.Default = config.AIDefault{Provider: "azure_openai", APIKey: "azure-key", Endpoint: "https://acme.openai.azure.com", Models: models("gpt-4o")}
	d, err := NewDeployment(&cfg)
	if err != nil || d.Current() == nil || len(d.Current().Report.Checks) != 0 {
		t.Fatalf("untested: %+v, %v", d, err)
	}
	cfg.Host.DefaultTest.Store([]byte(`{"checks":[{"role":"draft","passed":true,"reasoning":false,"seconds":2,"max_output_tokens":16384}]}`))
	r := Resolver{Deployment: d, DB: activeConfigs{}}
	got, err := r.Resolve(context.Background(), "ws")
	if err != nil || got.Source != SourceInstall || got.Turn().Draft.MaxOutputTokens != 16384 || got.Turn().Draft.Reasoning || !got.Turn().Verify.Reasoning {
		t.Fatalf("tested: %+v, %v", got.Turn(), err)
	}
	// The configured default itself is never changed.
	if len(d.Default.Report.Checks) != 0 {
		t.Fatalf("Default = %+v", d.Default)
	}
	if d.Current().Failed != nil {
		t.Fatalf("a passed test failed: %+v", d.Current().Failed)
	}
	// A failed check reaches the default's runs, whose failure copy quotes
	// what the provider said.
	cfg.Host.DefaultTest.Store([]byte(`{"checks":[{"role":"draft","passed":false,"reasoning":true,"seconds":1,"provider_message":"invalid api key"}],` +
		`"failed":{"role":"draft","failure":"auth","provider_message":"invalid api key"}}`))
	got, err = r.Resolve(context.Background(), "ws")
	if want := (DefaultFailure{Role: "draft", Failure: ontologyagent.ModelAuth, ProviderMessage: "invalid api key"}); err != nil ||
		got.Source != SourceInstall || got.Failed == nil || *got.Failed != want {
		t.Fatalf("a failed test: %+v, %v", got.Failed, err)
	}
	cfg.Host.DefaultTest.Store([]byte(`not json`))
	if len(d.Current().Report.Checks) != 0 {
		t.Fatalf("an unreadable report = %+v", d.Current().Report)
	}
}

// fakeProber answers a probe with result, or fails; it keeps what it was sent.
type fakeProber struct {
	result  string
	err     error
	request []byte
	key     string
}

func (f *fakeProber) Probe(_ context.Context, request []byte, key ontologyagent.ModelKey) (json.RawMessage, error) {
	f.request, f.key = request, key.Reveal()
	return json.RawMessage(f.result), f.err
}

// Testing a local install's configured default at start runs its probe on
// the install's key, and its runs then take what it found; a probe that
// couldn't run leaves it untested.
func TestTestDefault(t *testing.T) {
	cfg := config.Defaults()
	cfg.Host.Local, cfg.Host.DefaultTest = true, &config.LiveAIReport{}
	cfg.Foundry.AI.Default = config.AIDefault{Provider: "azure_openai", APIKey: "azure-key", Endpoint: "https://acme.openai.azure.com", Models: models("gpt-4o")}
	d, err := NewDeployment(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	usage := `"usage":{"input":1,"cache_read":0,"cache_write":0,"output":1,"usd":0.001}`
	passed := func(reasoning bool, most string) string {
		return fmt.Sprintf(`{"passed":{"seconds":1,"reasoning":%v%s}}`, reasoning, most)
	}
	agent := &fakeProber{result: `{"checks":[` +
		`{"role":"draft","outcome":` + passed(false, `,"max_output_tokens":16384`) + `},` +
		`{"role":"ask","outcome":` + passed(false, "") + `},` +
		`{"role":"extract","outcome":{"failed":{"failure":"rate_limited","detail":"tpm_too_low","provider_message":"Requests to the deployment exceed the token rate limit."}}},` +
		`{"role":"verify","outcome":` + passed(true, "") + `},` +
		`{"role":"title","outcome":` + passed(false, "") + `}],` +
		`"ollama":{"digest":"sha256:ab","context_length":8192,"capabilities":[]},` + usage + `}`}
	result, err := d.TestDefault(context.Background(), agent, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if agent.key != "azure-key" || !strings.Contains(string(agent.request), `"max_wall_secs":60`) || !strings.Contains(string(agent.request), `"request_id":"default"`) {
		t.Fatalf("sent %s with key %q", agent.request, agent.key)
	}
	if f := result.Failed(); f == nil || f.Role != ontologyagent.ProbeExtract || f.Detail != ontologyagent.ProbeTPMTooLow || f.ProviderMessage == "" {
		t.Fatalf("result = %+v", result)
	}
	if stored := string(cfg.Host.DefaultTest.Load()); strings.Contains(stored, "sha256") || !strings.Contains(stored, `"provider_message":"Requests to the deployment exceed the token rate limit."`) {
		t.Fatalf("stored %s", stored)
	}
	turn := d.Current().Report
	if turn.MaxOutputTokens(RoleDraft) != 16384 || turn.Reasoning(RoleAsk) || !turn.Reasoning(RoleExtract) || !turn.Reasoning(RoleVerify) {
		t.Fatalf("Current().Report = %+v", turn)
	}
	// The failed check is the default's too, for the settings page.
	want := DefaultFailure{Role: "extract", Failure: "rate_limited", Detail: ontologyagent.ProbeTPMTooLow,
		ProviderMessage: "Requests to the deployment exceed the token rate limit."}
	if f := d.Current().Failed; f == nil || *f != want {
		t.Fatalf("Current().Failed = %+v", f)
	}

	for name, tc := range map[string]struct {
		d     *Deployment
		agent *fakeProber
	}{
		"no configured default":        {&Deployment{Tested: &config.LiveAIReport{}}, &fakeProber{}},
		"an agent that fails":          {d, &fakeProber{err: errors.New("unavailable")}},
		"a result of another contract": {d, &fakeProber{result: `{"checks":[]}`}},
	} {
		before := tc.d.Tested.Load()
		if _, err := tc.d.TestDefault(context.Background(), tc.agent, time.Minute); err == nil {
			t.Errorf("%s: TestDefault passed", name)
		}
		if string(tc.d.Tested.Load()) != string(before) {
			t.Errorf("%s: the report changed", name)
		}
	}
}
