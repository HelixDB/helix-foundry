// Package provider builds the models of the AI provider in the environment, for the evaluation harness.
package provider

import (
	"fmt"
	"os"
	"strconv"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/config"
)

// Set is the models a findings run calls, and a label saying which.
type Set struct {
	Ask, Verify, Extract llm.Binding
	Label                string
}

// Bindings builds the ask, verify and extract (a hunt draft's) models of the provider the worker would use for a workspace with no
// setting of its own: foundry.ai.default, read from the same environment the foundry process gets
// (HELIX_FOUNDRY__AI__DEFAULT__PROVIDER and its siblings) or, as the stack's compose file spells them, FOUNDRY_AI_*.
// The key is read and handed to the client, never printed.
func Bindings() (Set, error) {
	var out Set
	var err error
	get := func(helix, compose string) string {
		if v := os.Getenv(helix); v != "" {
			return v
		}
		return os.Getenv(compose)
	}
	model := func(role string) string {
		return get("HELIX_FOUNDRY__AI__DEFAULT__MODELS__"+role, "FOUNDRY_AI_"+role+"_MODEL")
	}
	// A role with no model of its own takes the one model, else the ask model: the swarm calls only ask and verify,
	// but a setting names all four.
	pick := func(role string) string {
		for _, m := range []string{model(role), os.Getenv("FOUNDRY_AI_MODEL"), model("ASK"), model("VERIFY")} {
			if m != "" {
				return m
			}
		}
		return ""
	}
	def := config.AIDefault{
		Provider: get("HELIX_FOUNDRY__AI__DEFAULT__PROVIDER", "FOUNDRY_AI_PROVIDER"),
		APIKey:   get("HELIX_FOUNDRY__AI__DEFAULT__API_KEY", "FOUNDRY_AI_API_KEY"),
		BaseURL:  get("HELIX_FOUNDRY__AI__DEFAULT__BASE_URL", "FOUNDRY_AI_BASE_URL"),
		Endpoint: get("HELIX_FOUNDRY__AI__DEFAULT__ENDPOINT", "FOUNDRY_AI_ENDPOINT"),
		Region:   get("HELIX_FOUNDRY__AI__DEFAULT__REGION", "FOUNDRY_AI_REGION"),
		API:      get("HELIX_FOUNDRY__AI__DEFAULT__API", "FOUNDRY_AI_API"),
		Models:   config.AIModels{Draft: pick("DRAFT"), Ask: pick("ASK"), Extract: pick("EXTRACT"), Verify: pick("VERIFY")},
	}
	if v := get("HELIX_FOUNDRY__AI__DEFAULT__CONTEXT_TOKENS", "FOUNDRY_AI_CONTEXT_TOKENS"); v != "" {
		n, perr := strconv.ParseUint(v, 10, 32)
		if perr != nil {
			return out, fmt.Errorf("context tokens: %w", perr)
		}
		def.ContextTokens = uint32(n)
	}
	if def.Provider == "" || def.Provider == "none" {
		return out, fmt.Errorf("no AI provider in the environment: set FOUNDRY_AI_PROVIDER and its key (or HELIX_FOUNDRY__AI__DEFAULT__*)")
	}
	// A model the environment leaves out is the one a settings page would suggest for the provider.
	if roles, ok := ai.Suggested(ai.Kind(def.Provider)); ok {
		for _, m := range []struct {
			got  *string
			role ai.Model
		}{{&def.Models.Draft, roles.Draft}, {&def.Models.Ask, roles.Ask}, {&def.Models.Extract, roles.Extract}, {&def.Models.Verify, roles.Verify}} {
			if *m.got == "" {
				*m.got = m.role.Name
			}
		}
	}
	cfg := config.Defaults()
	cfg.Foundry.AI.Default = def
	cfg.Host.Local = true
	dep, err := ai.NewDeployment(&cfg)
	if err != nil {
		return out, err
	}
	cur := dep.Current()
	if cur == nil {
		return out, fmt.Errorf("the deployment has no default provider")
	}
	resolved := ai.Resolved{Source: ai.SourceDefault, Settings: cur.Settings, Key: cur.Key, CallTimeout: dep.CallTimeout, Rules: dep.Rules}
	if out.Ask, err = llm.NewFor(resolved, dep.Catalog, ai.RoleAsk); err != nil {
		return out, err
	}
	if out.Verify, err = llm.NewFor(resolved, dep.Catalog, ai.RoleVerify); err != nil {
		return out, err
	}
	if out.Extract, err = llm.NewFor(resolved, dep.Catalog, ai.RoleExtract); err != nil {
		return out, err
	}
	out.Label = fmt.Sprintf("%s (ask %s, verify %s, draft %s)", resolved.Label(), def.Models.Ask, def.Models.Verify, def.Models.Extract)
	return out, nil
}
