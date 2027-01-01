package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// What resolving a workspace's provider can fail with. ResolveFailure words
// each for the user.
var (
	// ErrNotConfigured is a workspace on the default of a local install that
	// has none: model work waits for an owner to choose a provider.
	ErrNotConfigured = errors.New("ai: no model provider is set up")
	// ErrNoKeyring is a process without the keyring that opens workspace
	// keys: a deployment fault, which a retry after the fix gets past.
	ErrNoKeyring = errors.New("ai: no keyring to open the workspace's key")
	// ErrKeyUnreadable is a stored key that doesn't open: the keyring lost
	// its key, or the row was tampered with. An owner must enter it again.
	ErrKeyUnreadable = errors.New("ai: the workspace's stored key can't be opened")
	// ErrSettingsUnreadable is a stored config this backend can't read.
	ErrSettingsUnreadable = errors.New("ai: the workspace's saved settings can't be read")
	// ErrNotServed is a provider kind the ontology agent doesn't call (its
	// GetInfo's providers): a kind offered before the image that calls it
	// rolled out, a deployment fault.
	ErrNotServed = errors.New("ai: the ontology agent doesn't call this provider")
)

// Source is whose provider a call runs on, and so who fixes it when the
// provider refuses its key, account or models.
type Source int

const (
	// SourceHelix is a hosted deployment's default, Helix's Claude: Helix's
	// on-call fixes it.
	SourceHelix Source = iota
	// SourceInstall is a local install's default as local/.env sets it
	// (foundry.ai.default): its owner fixes it there.
	SourceInstall
	// SourceFound is the default a local install that sets none found on
	// its machine (ai/detect): its owner fixes it where it was found.
	SourceFound
	// SourceWorkspace is the provider the workspace's owner saved, in
	// Settings › AI models.
	SourceWorkspace
)

// Payer is whose key pays for a call on s. Only Helix's counts toward a
// workspace's AI allowance.
func (s Source) Payer() model.AIPayer {
	switch s {
	case SourceWorkspace:
		return model.AIPayerWorkspace
	case SourceInstall, SourceFound:
		return model.AIPayerInstall
	default:
		return model.AIPayerHelix
	}
}

// Resolved is the provider, models and key a workspace's model calls use.
type Resolved struct {
	Source   Source
	Settings Settings
	Key      engine.ModelKey
	// ConfigID is the workspace's config; "" for the default.
	ConfigID string
	// Report is what the config's probe found; for the default, what a
	// local install's test of it at start found (Default.Report), if any.
	Report ProbeReport
	// Failed is the check of that test that failed first (Default.Failed),
	// with what the provider said; nil for any other source, and when it
	// passed, hasn't ended, or didn't run.
	Failed *DefaultFailure
	// Extras are the default's (Default.Extras), whose catalog models a
	// Founder turn may run on too; none on a workspace's own provider.
	Extras []Extra
	// CallTimeout bounds each JSON or text call's attempt (foundry.ai.call_timeout).
	CallTimeout time.Duration
	// Rules are the deployment's for the provider's endpoint: a call dials
	// only addresses they allow (hosted, public ones), whatever its host
	// resolves to by then.
	Rules Rules
}

// Label names the provider for the user, as failure copy does: "Claude"
// for Anthropic, Helix's or the owner's.
func (r Resolved) Label() string { return Label(r.Settings.Provider) }

// Label names p for the user: an OpenAI-compatible server by its host.
func Label(p Provider) string {
	switch p := p.(type) {
	case Anthropic:
		return "Claude"
	case OpenAI:
		return "OpenAI"
	case AzureOpenAI:
		return "Azure OpenAI"
	case Bedrock:
		return "Amazon Bedrock"
	case Cohere:
		return "Cohere"
	case Ollama:
		return "Ollama"
	case Compatible:
		if u, err := url.Parse(p.BaseURL); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
		return "the custom endpoint"
	default:
		return "the model provider"
	}
}

// ProbeReport is what a passing probe found, stored as probe_report: per
// check, never a model's text.
type ProbeReport struct {
	Checks []ProbeCheck  `json:"checks"`
	Ollama *OllamaReport `json:"ollama,omitempty"`
	// Assistant is whether the ask model called a tool on the Assistant's
	// own wire (package agent/llm), which the agent's checks don't run.
	Assistant AssistantCheck `json:"assistant,omitempty"`
}

// AssistantCheck is what the Assistant's tool check of a setting found: a
// closed set, stored in probe_report. Only an answer that will be the same
// next time is recorded; a check the provider couldn't answer (rate limited,
// unavailable) is left unchecked, and a turn finds out for itself.
type AssistantCheck string

const (
	// AssistantUnchecked: no check ran (the Assistant is off, or the check
	// couldn't), or the setting was probed before checks were.
	AssistantUnchecked AssistantCheck = ""
	// AssistantPassed: the model called the tool, its input JSON.
	AssistantPassed AssistantCheck = "passed"
	// AssistantAuth: the provider refused the key on this wire.
	AssistantAuth AssistantCheck = "auth"
	// AssistantRefused: the provider refused the request itself: a model it
	// doesn't serve there, or tools it doesn't take.
	AssistantRefused AssistantCheck = "refused"
	// AssistantNoToolCall: the model answered without calling the tool.
	AssistantNoToolCall AssistantCheck = "no_tool_call"
)

// Runs reports whether the Assistant may run on a setting the check found c:
// unchecked runs, and fails as it goes if it must.
func (c AssistantCheck) Runs() bool { return c == AssistantUnchecked || c == AssistantPassed }

// ProbeCheck is one role's check.
type ProbeCheck struct {
	Role   string `json:"role"`
	Passed bool   `json:"passed"`
	// Reasoning is whether the model took the wire's reasoning knob; a
	// model that refused it passed with it off.
	Reasoning bool    `json:"reasoning"`
	Seconds   float64 `json:"seconds"`
	// MaxOutputTokens is the output bound a passed check found the model
	// takes, where the probe had to lower the task's; 0 is the model's own.
	MaxOutputTokens uint32 `json:"max_output_tokens,omitempty"`
	// ProviderMessage is what the provider said of a failed check, never
	// the key; "" when it said nothing.
	ProviderMessage string `json:"provider_message,omitempty"`
}

// OllamaReport is the Ollama model's digest and context length at its probe.
type OllamaReport struct {
	Digest        string `json:"digest"`
	ContextLength uint32 `json:"context_length"`
}

// Reasoning reports whether role's model is sent its reasoning knob: on,
// unless its passing check turned it off.
func (p ProbeReport) Reasoning(role Role) bool {
	for _, c := range p.Checks {
		if c.Role == string(role) && c.Passed {
			return c.Reasoning
		}
	}
	return true
}

// MaxOutputTokens is the output bound role's passing check found its model
// takes, or 0 where the task's own works (or no check passed).
func (p ProbeReport) MaxOutputTokens(role Role) uint32 {
	for _, c := range p.Checks {
		if c.Role == string(role) && c.Passed {
			return c.MaxOutputTokens
		}
	}
	return 0
}

// Failed is the first check that failed, or nil when none did.
func (p ProbeReport) Failed() *ProbeCheck {
	for i := range p.Checks {
		if !p.Checks[i].Passed {
			return &p.Checks[i]
		}
	}
	return nil
}

// ActiveConfigs reads a workspace's setting.
type ActiveConfigs interface {
	GetActiveFoundryAIConfig(ctx context.Context, workspaceID string) (*model.FoundryAIConfig, error)
}

// Resolver answers which provider, models and key a workspace's model calls
// use. Every attempt resolves again: one indexed read, and for a workspace's
// own provider, hosted, its plan (cached, Plans) and one AES-GCM open. The
// keyring and the plans matter only for those: Helix's Claude resolves
// without either.
type Resolver struct {
	DB         ActiveConfigs
	Keyring    *secretbox.Keyring
	Deployment *Deployment
	// Plans says which hosted workspaces may run on their own provider; nil
	// lets none. A local install sells no plan and needs none.
	Plans *Plans
}

// Resolve is ws's provider: its owner's active config, else the default.
// Hosted, the owner's config runs only while the workspace is on a plan that
// allows it (ErrProRequired), as saving it did.
func (r *Resolver) Resolve(ctx context.Context, workspaceID string) (Resolved, error) {
	out, c, err := r.choice(ctx, workspaceID)
	if err != nil || c == nil {
		return out, err
	}
	if out.Settings.Provider.Kind().Key() == KeyRefused {
		return out, nil
	}
	switch {
	case c.Secret == nil && out.Settings.Provider.Kind().Key() == KeyOptional:
		return out, nil
	case c.Secret == nil:
		return Resolved{}, ErrKeyUnreadable
	case r.Keyring == nil:
		return Resolved{}, ErrNoKeyring
	}
	if out.Key, err = OpenKey(r.Keyring, c); err != nil {
		return Resolved{}, ErrKeyUnreadable
	}
	return out, nil
}

// Choice is ws's provider as Resolve finds it, refusing as it does, but
// with no key opened (a workspace's Key is left empty): what a caller reads
// of the setting before any call, such as the models Founder offers a
// message (Key is the default's own, which needs no opening).
func (r *Resolver) Choice(ctx context.Context, workspaceID string) (Resolved, error) {
	out, _, err := r.choice(ctx, workspaceID)
	return out, err
}

// choice is Choice, with the workspace's config Resolve opens the key of;
// nil for the default.
func (r *Resolver) choice(ctx context.Context, workspaceID string) (Resolved, *model.FoundryAIConfig, error) {
	c, err := r.DB.GetActiveFoundryAIConfig(ctx, workspaceID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		c = nil
	case err != nil:
		return Resolved{}, nil, fmt.Errorf("read the workspace's AI setting: %w", err)
	}
	sold := false
	if c != nil && !r.Deployment.Local {
		if sold, err = r.Plans.Sold(ctx, workspaceID); err != nil {
			return Resolved{}, nil, fmt.Errorf("read the workspace's Foundry plan: %w", err)
		}
	}
	out, err := r.ChoiceOf(c, sold)
	if err != nil || c == nil {
		return out, nil, err
	}
	return out, c, nil
}

// ChoiceOf is Choice over what its caller already read, so a page that
// shows the setting and the plan reads neither twice: c is the workspace's
// active config (nil for none: the default), and sold whether its Foundry
// plan lets it run on its own provider, which only a hosted workspace's
// config needs (Plans.Sold; a local install sells no plan).
func (r *Resolver) ChoiceOf(c *model.FoundryAIConfig, sold bool) (Resolved, error) {
	if c == nil {
		def := r.Deployment.Current()
		if def == nil {
			return Resolved{}, ErrNotConfigured
		}
		source := SourceHelix
		switch {
		case r.Deployment.Local && r.Deployment.Default != nil:
			source = SourceInstall
		case r.Deployment.Local:
			source = SourceFound
		}
		return Resolved{
			Source: source, Settings: def.Settings, Key: def.Key, Report: def.Report, Failed: def.Failed, Extras: def.Extras,
			CallTimeout: r.Deployment.CallTimeout, Rules: r.Deployment.Rules,
		}, nil
	}
	if !r.Deployment.Local && !sold {
		return Resolved{}, ErrProRequired
	}
	settings, err := DecodeSettings(c.Settings)
	if err != nil {
		return Resolved{}, fmt.Errorf("%w: %v", ErrSettingsUnreadable, err)
	}
	out := Resolved{Source: SourceWorkspace, Settings: settings, ConfigID: c.ID, CallTimeout: r.Deployment.CallTimeout, Rules: r.Deployment.Rules}
	if len(c.ProbeReport) > 0 {
		if err := json.Unmarshal(c.ProbeReport, &out.Report); err != nil {
			return Resolved{}, fmt.Errorf("%w: probe report: %v", ErrSettingsUnreadable, err)
		}
	}
	return out, nil
}

// ResolveServed is Resolve for a call to an agent that calls providers
// (GetInfo's): a provider of another kind is ErrNotServed.
func (r *Resolver) ResolveServed(ctx context.Context, workspaceID string, providers []string) (Resolved, error) {
	resolved, err := r.Resolve(ctx, workspaceID)
	if err != nil {
		return Resolved{}, err
	}
	// The kind the agent calls, which is the setting's own but for Cohere's,
	// called as an OpenAI-compatible server.
	if kind := resolved.endpoint().Provider.Kind(); !slices.Contains(providers, string(kind)) {
		return Resolved{}, fmt.Errorf("%w: %s", ErrNotServed, kind)
	}
	return resolved, nil
}

// Usable refuses ws's model work before any is queued, as Resolve would
// refuse it when it runs: ErrNotConfigured on a local install without a
// default, ErrProRequired for a hosted workspace's own provider once it is off
// a plan that allows one. It opens no key.
//
//	err := r.Usable(ctx, "ws_1") // nil on Helix's Claude
func (r *Resolver) Usable(ctx context.Context, workspaceID string) error {
	_, err := r.DB.GetActiveFoundryAIConfig(ctx, workspaceID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		if r.Deployment.Current() == nil {
			return ErrNotConfigured
		}
		return nil
	case err != nil:
		return fmt.Errorf("read the workspace's AI setting: %w", err)
	case r.Deployment.Local:
		return nil
	}
	switch sold, err := r.Plans.Sold(ctx, workspaceID); {
	case err != nil:
		return fmt.Errorf("read the workspace's Foundry plan: %w", err)
	case !sold:
		return ErrProRequired
	}
	return nil
}

// AskFree reports whether ws's questions run on a model priced free
// (PriceFree): its owner's active config, else the deployment's default, as
// Resolve picks; false with no provider. Like Usable it opens no key, and it
// reads no plan: what a question costs, not whether it may run.
//
//	free, err := r.AskFree(ctx, "ws_1") // false on Helix's Claude
func (r *Resolver) AskFree(ctx context.Context, workspaceID string) (bool, error) {
	var settings Settings
	c, err := r.DB.GetActiveFoundryAIConfig(ctx, workspaceID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		def := r.Deployment.Current()
		if def == nil {
			return false, nil
		}
		settings = def.Settings
	case err != nil:
		return false, fmt.Errorf("read the workspace's AI setting: %w", err)
	default:
		if settings, err = DecodeSettings(c.Settings); err != nil {
			return false, fmt.Errorf("%w: %v", ErrSettingsUnreadable, err)
		}
	}
	_, free := settings.Models.Ask.Price.(PriceFree)
	return free, nil
}
