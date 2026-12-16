// Package models binds an eval's role to a model as production binds it:
// llm.NewFor for ai's roles, llm.New with no pick for Founder, on the
// provider's hosted default model for the role (ai.Suggested) unless one is
// named, priced from the vendored catalog. The key comes from the caller
// (the CLI reads it from its own environment); a replay binding needs none
// and constructs no client.
package models

import (
	"embed"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// Sources are this package's files, hashed into every run's harness_sha.
//
//go:embed *.go
var Sources embed.FS

// Provider is whose API an eval calls: a closed set.
type Provider string

const (
	Anthropic Provider = "anthropic"
	OpenAI    Provider = "openai"
)

// ParseProvider reads a provider's name.
func ParseProvider(s string) (Provider, error) {
	switch p := Provider(s); p {
	case Anthropic, OpenAI:
		return p, nil
	}
	return "", fmt.Errorf("unknown provider %q (anthropic or openai)", s)
}

// KeyEnv is the environment variable the CLI reads p's key from.
func (p Provider) KeyEnv() string {
	if p == OpenAI {
		return "OPENAI_API_KEY"
	}
	return "ANTHROPIC_API_KEY"
}

func (p Provider) kind() ai.Kind {
	if p == OpenAI {
		return ai.KindOpenAI
	}
	return ai.KindAnthropic
}

func (p Provider) provider() ai.Provider {
	if p == OpenAI {
		return ai.OpenAI{}
	}
	return ai.Anthropic{}
}

// ProviderOf is the provider whose catalog rows list model, Anthropic's
// first.
func ProviderOf(catalog *ai.Catalog, model string) (Provider, bool) {
	for _, p := range []Provider{Anthropic, OpenAI} {
		if _, ok := catalog.Lookup(p.kind(), model); ok {
			return p, true
		}
	}
	return "", false
}

// Default is p's hosted default model for role (ai.Suggested); Founder's is
// the ask model.
func Default(p Provider, role evals.Role) (string, error) {
	if _, err := ParseProvider(string(p)); err != nil {
		return "", err
	}
	roles, _ := ai.Suggested(p.kind()) // both providers have them
	switch role {
	case evals.RoleAsk, evals.RoleFounder:
		return roles.Ask.Name, nil
	case evals.RoleDraft:
		return roles.Draft.Name, nil
	case evals.RoleExtract:
		return roles.Extract.Name, nil
	case evals.RoleVerify:
		return roles.Verify.Name, nil
	}
	return "", fmt.Errorf("unknown role %q", role)
}

// Config is what to bind.
type Config struct {
	Provider Provider
	// Model is a catalog model of Provider's; "" is the role's default.
	Model string
	// Key is the provider's API key; unused with Replay.
	Key string
	// Replay binds no client: the binding's Model is nil, its price and
	// room the live binding's.
	Replay bool
	// CallTimeout bounds each call's attempt; 0 is two minutes.
	CallTimeout time.Duration
}

// Bound is a bound model and what names it.
type Bound struct {
	// ID names the model in tape keys: provider/model/role (the role
	// decides the reasoning knob production sends).
	ID string
	// Name is the model's id, as rows record it.
	Name     string
	Provider Provider
	Role     evals.Role
	Binding  llm.Binding
}

// Bind binds role to c's model.
func Bind(c Config, catalog *ai.Catalog, role evals.Role) (Bound, error) {
	if _, err := ParseProvider(string(c.Provider)); err != nil {
		return Bound{}, err
	}
	name := c.Model
	if name == "" {
		var err error
		if name, err = Default(c.Provider, role); err != nil {
			return Bound{}, err
		}
	}
	row, ok := catalog.Lookup(c.Provider.kind(), name)
	if !ok {
		return Bound{}, fmt.Errorf("%s %s has no row in the catalog (contract/ontology_agent/catalog.json): it can't be priced", c.Provider, name)
	}
	out := Bound{ID: string(c.Provider) + "/" + name + "/" + string(role), Name: name, Provider: c.Provider, Role: role}
	m := ai.Model{Name: name, Price: ai.PriceTable{}}
	if c.Replay {
		pricer, err := llm.NewPricer(catalog, c.Provider.kind(), m)
		if err != nil {
			return Bound{}, err
		}
		// bind's room with no effort picked, at most the row's.
		room := llm.EffortDefault.MaxOutput()
		if row.MaxOutput > 0 {
			room = min(room, row.MaxOutput)
		}
		out.Binding = llm.Binding{Pricer: pricer, MaxOutput: room}
		return out, nil
	}
	if c.Key == "" {
		return Bound{}, fmt.Errorf("no %s key: set %s", c.Provider, c.Provider.KeyEnv())
	}
	timeout := c.CallTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	r := ai.Resolved{
		Settings:    ai.Settings{Provider: c.Provider.provider(), Models: ai.Roles{Draft: m, Ask: m, Extract: m, Verify: m}},
		Key:         ontologyagent.NewModelKey(c.Key),
		CallTimeout: timeout,
	}
	var err error
	switch role {
	case evals.RoleFounder:
		out.Binding, err = llm.New(r, catalog, llm.Pick{})
	case evals.RoleAsk, evals.RoleDraft, evals.RoleExtract, evals.RoleVerify:
		out.Binding, err = llm.NewFor(r, catalog, ai.Role(role))
	default:
		err = fmt.Errorf("unknown role %q", role)
	}
	if err != nil {
		return Bound{}, err
	}
	return out, nil
}
