package config

import (
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// AIConfig is where Foundry's model calls go (package ai):
// the deployment's default, the provider kinds an owner may choose for a
// workspace instead, and how a choice is tested before it is used.
type AIConfig struct {
	// Default is the deployment's provider. Hosted it is Helix's Claude and
	// required; locally it is the install's own, and none while Provider is
	// empty, so model work is refused until an owner chooses one.
	Default AIDefault `koanf:"default"`
	// Extra are providers beside Default, keyed by kind (anthropic or
	// openai, never Default's own), each with the deployment's key for it:
	// a Founder turn of a workspace on Default may run on any of their
	// catalog models too, on that provider and key, priced by the catalog.
	// Every other model call, and a workspace on its own provider, keeps
	// to its one provider. Hosted, Helix's OpenAI key beside its Claude is
	// foundry.ai.extra.openai.api_key, HELIX_FOUNDRY__AI__EXTRA__OPENAI__API_KEY
	// in the environment. None is none.
	Extra map[string]AIExtra `koanf:"extra"`
	// Kinds are the provider kinds owners may choose: the rollout gate. A kind
	// is added once the ontology-agent image implements it.
	Kinds []string `koanf:"kinds"`
	// AllowPrivateHosts lets endpoints be http and private addresses; local
	// mode only.
	AllowPrivateHosts bool `koanf:"allow_private_hosts"`
	// CallTimeout bounds one JSON or text call attempt.
	CallTimeout time.Duration `koanf:"call_timeout"`
	Probe       AIProbe       `koanf:"probe"`
}

// AIDefault is the deployment's provider, read as an owner's saved
// choice is: Provider is its kind ("" none), BaseURL, Endpoint, Region and
// API the kind's endpoint, and APIKey the key its calls send.
// ContextTokens is the context window an Ollama server loads the models
// with; 0 is the ai package's default.
type AIDefault struct {
	Provider      string   `koanf:"provider"`
	APIKey        string   `koanf:"api_key"`
	BaseURL       string   `koanf:"base_url"`
	Endpoint      string   `koanf:"endpoint"`
	Region        string   `koanf:"region"`
	API           string   `koanf:"api"`
	ContextTokens uint32   `koanf:"context_tokens"`
	Models        AIModels `koanf:"models"`
}

// AIExtra is a provider beside the default (AIConfig.Extra): its kind is
// its key in the map, and APIKey the key its calls send.
type AIExtra struct {
	APIKey string `koanf:"api_key"`
}

// AIModels names a model per task: drafting ontologies, answering
// questions, reading documents and checking the facts read.
type AIModels struct {
	Draft   string `koanf:"draft"`
	Ask     string `koanf:"ask"`
	Extract string `koanf:"extract"`
	Verify  string `koanf:"verify"`
}

// AIProbeOverhead is the most a probe's claim is held past
// foundry.ai.probe.timeout: the foundry-ask-worker waits for its sidecar to
// answer, lets the Probe call end its checks, and records the outcome
// (AskReadyWait, and its probeTail and finishTimeout). The lease covers it
// all, so no other replica probes the same key while one still is.
const AIProbeOverhead = time.Minute

// AIToolCheckTimeout bounds the Assistant's tool check of a setting the
// sidecar passed (llm.CheckTools, its few calls together), which the
// foundry-ask-worker runs while foundry.agent is on: the lease covers it
// too, past AIProbeOverhead, so a slow probe never leaves it no time.
const AIToolCheckTimeout = 2 * time.Minute

// AIProbe is how the foundry-ask-worker tests a saved choice: it
// polls every PollInterval, a probe runs at most Timeout under a Lease of at
// least Timeout plus AIProbeOverhead, a probe that loses its worker
// is tried MaxAttempts times, and a workspace saves at most PerHour choices
// an hour (-1 is no cap, on a self-hosted install).
type AIProbe struct {
	PollInterval time.Duration `koanf:"poll_interval"`
	Timeout      time.Duration `koanf:"timeout"`
	Lease        time.Duration `koanf:"lease"`
	PerHour      model.Cap     `koanf:"per_hour"`
	MaxAttempts  int           `koanf:"max_attempts"`
}

// validate checks foundry.ai for a process that serves or makes model calls.
// Hosted Foundry runs on Helix's Claude: an anthropic default naming every model,
// public https endpoints only and no Ollama (a hosted Ollama would be a
// public server with no key); the key, and each extra's, is required where
// model calls are made. Extras sit beside a default only. Locally an empty
// provider is none. The kinds, endpoints and models
// themselves are the ai package's to check when the process starts.
func (a AIConfig) validate(local, modelCalls bool) error {
	p := a.Probe
	d := a.Default
	models := d.Models
	switch {
	case len(a.Kinds) == 0:
		return fmt.Errorf("foundry.ai.kinds must name at least one provider kind")
	case a.CallTimeout <= 0:
		return fmt.Errorf("foundry.ai.call_timeout must be positive")
	case p.PollInterval <= 0 || p.Timeout <= 0 || p.PerHour == 0 || p.MaxAttempts < 1:
		return fmt.Errorf("foundry.ai.probe poll_interval, timeout, per_hour and max_attempts must be positive")
	case p.Lease < p.Timeout+AIProbeOverhead:
		return fmt.Errorf("foundry.ai.probe.lease %s must be at least its timeout %s plus %s for the sidecar to answer and the outcome to be recorded",
			p.Lease, p.Timeout, AIProbeOverhead)
	case d.Provider == "" && d != (AIDefault{}):
		return fmt.Errorf("foundry.ai.default has settings but no provider")
	case d.Provider != "" && (models.Draft == "" || models.Ask == "" || models.Extract == "" || models.Verify == ""):
		return fmt.Errorf("foundry.ai.default.models must name draft, ask, extract and verify")
	case d.Provider == "" && len(a.Extra) > 0:
		return fmt.Errorf("foundry.ai.extra sits beside foundry.ai.default, which names no provider (an install that finds its default finds its extras too)")
	}
	if local {
		return nil
	}
	switch {
	case a.AllowPrivateHosts:
		return fmt.Errorf("foundry.ai.allow_private_hosts is for local mode only")
	case slices.Contains(a.Kinds, "ollama"):
		return fmt.Errorf("foundry.ai.kinds cannot offer ollama in cloud")
	case d.Provider != "anthropic":
		return fmt.Errorf("foundry.ai.default.provider is %q; in cloud it must be anthropic, Helix's Claude", d.Provider)
	case modelCalls && d.APIKey == "":
		return fmt.Errorf("foundry.ai.default.api_key must be set where Foundry's workers or foundry-read run")
	}
	for _, kind := range slices.Sorted(maps.Keys(a.Extra)) {
		if modelCalls && a.Extra[kind].APIKey == "" {
			return fmt.Errorf("foundry.ai.extra.%s.api_key must be set where Foundry's workers or foundry-read run", kind)
		}
	}
	return nil
}

// loopback reports whether addr, a host and port, dials this machine. Each
// process that calls the ontology agent sends it model keys in plaintext
// gRPC metadata, so the agent must be the process's own sidecar (its pod's,
// or locally the compose stack's shared network namespace).
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}
