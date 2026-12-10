package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// Defaults for an endpoint's own settings, where the owner left them out.
const (
	// DefaultContextTokens is the context window Ollama is asked to load
	// models with: room for a draft's system prompt, tools and turns, as the
	// agent's own default (llm::wire::ollama::CONTEXT_TOKENS) and no less
	// than MinContextTokens.
	DefaultContextTokens = 65536
	// DefaultCallsInFlight is how many calls an OpenAI-compatible server is
	// sent at once.
	DefaultCallsInFlight = 4
)

// Deployment is a deployment's foundry.ai, checked once as a process starts.
type Deployment struct {
	// Kinds are the kinds owners may choose, in the settings page's order.
	Kinds []Kind
	// Default is the deployment's own provider, as configured; nil is none,
	// which only a local install may have. Current is the one in force.
	Default *Default
	// Detected is set only in a local install that configures no default:
	// the one it found on its machine (config.Host.DetectedAI), which may
	// change while it runs.
	Detected *config.LiveAIDefault
	Rules    Rules
	Catalog  *Catalog
	// Local is a local install: no plan is sold, so owners bring keys freely.
	Local       bool
	CallTimeout time.Duration
	// Problem is why a local install's configured default can't be used,
	// naming the local/.env variables that set it (FOUNDRY_AI_ENDPOINT, not
	// foundry.ai.default.endpoint): it then has none (Default nil), and
	// model work waits for an owner's choice. "" when it can; hosted, such a
	// default stops the process.
	Problem string
	// Tested is set only in a local install that configures a default: what
	// testing it at start found (TestDefault), which Current gives its runs.
	Tested *config.LiveAIReport
}

// Current is the default in force: the configured one, else the one a local
// install last found on its machine, else nil, none. A found default that
// doesn't check (the detector stores only ones that do) is none. Reading a
// found one checks it again, which costs no I/O.
//
//	d.Current() // Helix's Claude, hosted
func (d *Deployment) Current() *Default {
	if d.Default != nil && d.Tested != nil {
		def := *d.Default
		var tested testedDefault
		// A report that doesn't read is none: the default runs untested.
		if raw := d.Tested.Load(); len(raw) > 0 && json.Unmarshal(raw, &tested) == nil {
			def.Report, def.Failed = tested.ProbeReport, tested.Failed
		}
		return &def
	}
	if d.Default != nil || d.Detected == nil {
		return d.Default
	}
	from := d.Detected.Load().Default
	if from.Provider == "" {
		return nil
	}
	def, err := d.defaultOf(from)
	if err != nil {
		return nil
	}
	return def
}

// CheckDefault checks a default as NewDeployment checks the configured one,
// under d's rules: the detector's, before it stores what it found.
func (d *Deployment) CheckDefault(c config.AIDefault) error {
	_, err := d.defaultOf(c)
	return err
}

// Default is the deployment's provider: Helix's Claude when hosted.
type Default struct {
	Settings Settings
	// Key is the zero key where the process makes no model calls (the
	// backend), and for a kind that takes none.
	Key ontologyagent.ModelKey
	// Report is what testing a local install's configured default at start
	// found (TestDefault): each role's reasoning knob and output bound, as
	// a saved setting's probe finds them. Empty until that test ends, and
	// for any other default, which runs untested.
	Report ProbeReport
	// Failed is the check of that test that failed first, which Settings ›
	// AI models shows as a saved setting's failed test; nil when it passed,
	// hasn't ended, or didn't run.
	Failed *DefaultFailure
}

// DefaultFailure is why a local install's configured default failed its
// test at start: the task whose check failed, the agent's failure and what
// the check saw, and what the provider said (never the key).
type DefaultFailure struct {
	Role            string                     `json:"role"`
	Failure         ontologyagent.ModelFailure `json:"failure"`
	Detail          ontologyagent.ProbeDetail  `json:"detail,omitempty"`
	ProviderMessage string                     `json:"provider_message,omitempty"`
}

// testedDefault is what TestDefault keeps in Deployment.Tested: the report
// the default's runs use, and the check that failed first.
type testedDefault struct {
	ProbeReport
	Failed *DefaultFailure `json:"failed,omitempty"`
}

// Offers reports whether owners may choose kind: never Ollama hosted, whose
// server takes no key, so a hosted one would have to be open to anyone.
func (d *Deployment) Offers(kind Kind) bool {
	return slices.Contains(d.Kinds, kind) && (d.Local || kind != KindOllama)
}

// NewDeployment checks cfg's foundry.ai beyond what config can: the kinds
// are known ones, Ollama among them only locally, and the default is a
// provider an owner could have saved (its endpoint, models and prices), with
// a key where its kind needs one in a local install. Cloud's key is required
// only where model calls are made, which config checks. A local install's
// default that fails these checks is none, its Problem saying why: the
// install still starts, and its owner chooses a provider.
func NewDeployment(cfg *config.Config) (*Deployment, error) {
	a := cfg.Foundry.AI
	d := &Deployment{
		Rules: Rules{AllowPrivate: a.AllowPrivateHosts}, Local: cfg.Host.Local, CallTimeout: a.CallTimeout,
		Tested: cfg.Host.DefaultTest,
	}
	catalog, err := VendoredCatalog()
	if err != nil {
		return nil, err
	}
	d.Catalog = catalog
	for _, name := range a.Kinds {
		kind, err := ParseKind(name)
		if err != nil {
			return nil, fmt.Errorf("foundry.ai.kinds: %w", err)
		}
		switch {
		case slices.Contains(d.Kinds, kind):
			return nil, fmt.Errorf("foundry.ai.kinds lists %s twice", kind)
		case kind == KindOllama && !d.Local:
			return nil, fmt.Errorf("foundry.ai.kinds cannot offer ollama in cloud: an Ollama server takes no key")
		}
		d.Kinds = append(d.Kinds, kind)
	}
	if detected := cfg.Host.DetectedAI; detected != nil {
		switch {
		case !d.Local:
			return nil, fmt.Errorf("only a local install finds its AI default on its machine")
		case a.Default.Provider != "":
			return nil, fmt.Errorf("foundry.ai.default.provider is set: a local install finds its default only when it sets none")
		}
		d.Detected = detected
	}
	if a.Default.Provider == "" {
		if !d.Local {
			return nil, fmt.Errorf("foundry.ai.default is required in cloud")
		}
		return d, nil
	}
	def, err := d.defaultOf(a.Default)
	switch {
	case err != nil && !d.Local:
		return nil, err
	case err != nil:
		d.Problem = envWords.Replace(err.Error())
	default:
		d.Default = def
	}
	return d, nil
}

// envWords words a check of foundry.ai.default by the local/.env variables
// local/compose.yaml sets it from, which are what a local install's owner
// edits: foundry.ai.default.endpoint and its provider.endpoint are
// FOUNDRY_AI_ENDPOINT, models.draft is FOUNDRY_AI_DRAFT_MODEL. Longer keys
// come first, as a Replacer takes the first that matches.
//
//	envWords.Replace("foundry.ai.default.api_key is required for openai")
//	// "FOUNDRY_AI_API_KEY is required for openai"
var envWords = func() *strings.Replacer {
	var pairs []string
	for _, task := range []Role{RoleDraft, RoleAsk, RoleExtract, RoleVerify} {
		v := "FOUNDRY_AI_" + strings.ToUpper(string(task)) + "_MODEL"
		for _, k := range []string{"foundry.ai.default: models." + string(task), "foundry.ai.default.models." + string(task)} {
			pairs = append(pairs, k+".name", v, k+".price", v+"'s price", k, v)
		}
	}
	for _, field := range []string{"api_key", "base_url", "endpoint", "region", "api", "context_tokens", "provider"} {
		v := "FOUNDRY_AI_" + strings.ToUpper(field)
		pairs = append(pairs, "foundry.ai.default: provider."+field, v, "foundry.ai.default."+field, v)
	}
	return strings.NewReplacer(append(pairs, "foundry.ai.default: provider", "FOUNDRY_AI_PROVIDER", "foundry.ai.default: ", "")...)
}()

// defaultOf is c as the deployment's default: a provider an owner could have
// saved (its endpoint, models and prices), with a key where its kind needs
// one in a local install.
func (d *Deployment) defaultOf(c config.AIDefault) (*Default, error) {
	settings, err := defaultSettings(c)
	if err != nil {
		return nil, err
	}
	if err := settings.Validate(d.Rules); err != nil {
		return nil, fmt.Errorf("foundry.ai.default: %w", err)
	}
	settings = settings.Normalized(d.Rules)
	// An Azure deployment is named by its owner, rarely as the model it runs:
	// one the table has no row for is priced as the dearest OpenAI model, as
	// .env names no price, so the spend caps count it high, never low.
	if settings.Provider.Kind() == KindAzureOpenAI {
		dearest, _ := d.Catalog.Dearest(KindAzureOpenAI)
		for _, m := range []*Model{&settings.Models.Draft, &settings.Models.Ask, &settings.Models.Extract, &settings.Models.Verify} {
			if _, priced := d.Catalog.Lookup(KindAzureOpenAI, m.Name); !priced && dearest.Model != "" {
				m.Price = PriceTableAs{Model: dearest.Model}
			}
		}
	}
	if unpriced := d.Catalog.Unpriced(settings); len(unpriced) > 0 {
		return nil, fmt.Errorf("foundry.ai.default.models.%s: the agent has no price for this %s model", unpriced[0], settings.Provider.Kind())
	}
	key := ontologyagent.NewModelKey(c.APIKey)
	switch rule := settings.Provider.Kind().Key(); {
	case rule == KeyRefused && !key.IsZero():
		return nil, fmt.Errorf("foundry.ai.default.api_key: %s takes no key", settings.Provider.Kind())
	case rule == KeyRequired && key.IsZero() && d.Local:
		return nil, fmt.Errorf("foundry.ai.default.api_key is required for %s", settings.Provider.Kind())
	case len(key.Reveal()) > MaxKeyBytes && settings.Provider.Kind() == KindBedrock:
		return nil, fmt.Errorf("foundry.ai.default.api_key is longer than %d bytes, as a short-term Bedrock key made from temporary AWS credentials is; use a long-term Bedrock API key", MaxKeyBytes)
	case len(key.Reveal()) > MaxKeyBytes:
		return nil, fmt.Errorf("foundry.ai.default.api_key is longer than %d bytes", MaxKeyBytes)
	}
	return &Default{Settings: settings, Key: key}, nil
}

// defaultSettings reads the default as settings: the kind's own fields and
// no other, and a model per task, priced by table or, on the owner's own
// hardware, free. An Ollama default's context window is DefaultContextTokens
// unless the install sets one.
func defaultSettings(c config.AIDefault) (Settings, error) {
	kind, err := ParseKind(c.Provider)
	if err != nil {
		return Settings{}, fmt.Errorf("foundry.ai.default.provider: %w", err)
	}
	unused := map[string]string{"base_url": c.BaseURL, "endpoint": c.Endpoint, "region": c.Region, "api": c.API}
	if kind != KindOllama && c.ContextTokens != 0 {
		return Settings{}, fmt.Errorf("foundry.ai.default.context_tokens is not used by %s", kind)
	}
	var p Provider
	switch kind {
	case KindAnthropic:
		p = Anthropic{}
	case KindOpenAI:
		p = OpenAI{}
	case KindAzureOpenAI:
		p = AzureOpenAI{Endpoint: c.Endpoint}
		delete(unused, "endpoint")
	case KindBedrock:
		p = Bedrock{Region: c.Region}
		delete(unused, "region")
	case KindCohere:
		// A default's models are priced by table, which has no Cohere rows.
		return Settings{}, errors.New("foundry.ai.default.provider: cohere can't be a default, as Helix's price table has no Cohere models; an owner saves it with their own rates")
	case KindOllama:
		window := c.ContextTokens
		if window == 0 {
			window = DefaultContextTokens
		}
		p = Ollama{BaseURL: c.BaseURL, ContextTokens: window}
		delete(unused, "base_url")
	case KindCompatible:
		api := CompatAPI(c.API)
		if api == "" {
			api = CompatChatCompletions
		}
		p = Compatible{BaseURL: c.BaseURL, API: api, MaxCallsInFlight: DefaultCallsInFlight}
		delete(unused, "base_url")
		delete(unused, "api")
	}
	for _, field := range []string{"base_url", "endpoint", "region", "api"} {
		if value, ok := unused[field]; ok && value != "" {
			return Settings{}, fmt.Errorf("foundry.ai.default.%s is not used by %s", field, kind)
		}
	}
	var price Price = PriceTable{}
	if kind.Free() {
		price = PriceFree{}
	}
	m := c.Models
	return Settings{Provider: p, Models: Roles{
		Draft: Model{Name: m.Draft, Price: price}, Ask: Model{Name: m.Ask, Price: price},
		Extract: Model{Name: m.Extract, Price: price}, Verify: Model{Name: m.Verify, Price: price},
	}}, nil
}

// DefaultProber is the ontology agent's Probe, which TestDefault calls.
type DefaultProber interface {
	Probe(ctx context.Context, request []byte, key ontologyagent.ModelKey) (json.RawMessage, error)
}

// TestDefault tests a local install's configured default once, as a saved
// setting's probe tests one (ProbeRequest, within timeout), and keeps what
// it found for the default's runs (Current): each role's reasoning knob and
// output bound, so a deployment that refuses reasoning or writes less than
// a task asks runs as it can. A failed check is kept too (Default.Failed,
// which the settings page shows), and its role runs as it would untested. No Ollama digest is kept: a configured default runs
// on whatever model its server has. An error is a probe that couldn't run
// (no configured default, the agent unreachable or of another contract),
// and the default stays untested. It returns what each check found, each
// provider's message as ReportOf keeps it (never the key), for its caller
// to log.
//
//	result, err := d.TestDefault(ctx, agent, 15*time.Minute)
func (d *Deployment) TestDefault(ctx context.Context, agent DefaultProber, timeout time.Duration) (ontologyagent.ProbeResult, error) {
	if d.Default == nil || d.Tested == nil {
		return ontologyagent.ProbeResult{}, errors.New("ai: no configured default to test")
	}
	request := d.ProbeRequest("default", d.Default.Settings, timeout)
	body, err := json.Marshal(request)
	if err != nil {
		return ontologyagent.ProbeResult{}, fmt.Errorf("write the default's probe: %w", err)
	}
	raw, err := agent.Probe(ctx, body, d.Default.Key)
	if err != nil {
		return ontologyagent.ProbeResult{}, fmt.Errorf("probe the default: %w", err)
	}
	roles := make([]ontologyagent.ProbeRole, len(request.Checks))
	for i, c := range request.Checks {
		roles[i] = c.Role
	}
	result, err := ontologyagent.DecodeProbeResult(raw, roles)
	if err != nil {
		return ontologyagent.ProbeResult{}, err
	}
	report := ReportOf(result, d.Default.Key)
	report.Ollama = nil
	for i := range result.Checks {
		result.Checks[i].ProviderMessage = report.Checks[i].ProviderMessage
	}
	tested := testedDefault{ProbeReport: report}
	if f := result.Failed(); f != nil {
		tested.Failed = &DefaultFailure{Role: string(f.Role), Failure: f.Failure, Detail: f.Detail, ProviderMessage: f.ProviderMessage}
	}
	stored, err := json.Marshal(tested)
	if err != nil {
		return ontologyagent.ProbeResult{}, fmt.Errorf("write the default's report: %w", err)
	}
	d.Tested.Store(stored)
	return result, nil
}
