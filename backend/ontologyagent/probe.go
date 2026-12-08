package ontologyagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// probe.go is the Title and Probe RPCs' contract (schema/title_request.json,
// title_result.json, probe_request.json, probe_result.json): a generation's
// title from its goal, and a test of whether an endpoint's models can do
// what each role needs before a workspace's settings are used.

// TitleRequest is one title's request.
type TitleRequest struct {
	// RequestID is what is titled, the same on every attempt.
	RequestID string      `json:"request_id"`
	Goal      string      `json:"goal"`
	Models    TitleModels `json:"models"`
}

// TitleResult is how a title call ended: Text when the model ended its
// turn with it, else Failure.
type TitleResult struct {
	Text    string
	Failure ModelFailure
	Usage   Usage
}

// DecodeTitleResult reads a title result, refusing one that is neither a
// text nor a failure the contract names.
func DecodeTitleResult(data []byte) (TitleResult, error) {
	var raw struct {
		Outcome struct {
			Text *struct {
				Text *string `json:"text"`
			} `json:"text"`
			Failed *struct {
				Failure ModelFailure `json:"failure"`
			} `json:"failed"`
		} `json:"outcome"`
		Usage *Usage `json:"usage"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return TitleResult{}, fmt.Errorf("read title result: %w", err)
	}
	o := raw.Outcome
	switch {
	case raw.Usage == nil:
		return TitleResult{}, errors.New("title result has no usage")
	case o.Text != nil && o.Failed == nil && o.Text.Text != nil:
		return TitleResult{Text: *o.Text.Text, Usage: *raw.Usage}, nil
	case o.Failed != nil && o.Text == nil && o.Failed.Failure != "":
		return TitleResult{Failure: o.Failed.Failure, Usage: *raw.Usage}, nil
	}
	return TitleResult{}, errors.New("title result is neither a text nor a failure")
}

// ProbeRole is a role a probe checks a model for.
type ProbeRole string

const (
	ProbeDraft   ProbeRole = "draft"
	ProbeAsk     ProbeRole = "ask"
	ProbeExtract ProbeRole = "extract"
	ProbeVerify  ProbeRole = "verify"
	ProbeTitle   ProbeRole = "title"
)

// ProbeRoles are every role, in the order a probe checks them.
var ProbeRoles = []ProbeRole{ProbeDraft, ProbeAsk, ProbeExtract, ProbeVerify, ProbeTitle}

// ProbeCheck is a role's model, to check.
type ProbeCheck struct {
	Role  ProbeRole `json:"role"`
	Model ModelSpec `json:"model"`
}

// ProbeLimits are hard caps on a whole probe.
type ProbeLimits struct {
	MaxUSD      float64 `json:"max_usd"`
	MaxWallSecs uint32  `json:"max_wall_secs"`
}

// ProbeRequest checks an endpoint's models, one check per role.
type ProbeRequest struct {
	// RequestID is the settings tested, the same on every attempt.
	RequestID string       `json:"request_id"`
	Endpoint  Endpoint     `json:"endpoint"`
	Checks    []ProbeCheck `json:"checks"`
	Limits    ProbeLimits  `json:"limits"`
}

// ProbeDetail is what a failed check saw.
type ProbeDetail string

const (
	ProbeToolsRejected   ProbeDetail = "tools_rejected"
	ProbeToolCallMissing ProbeDetail = "tool_call_missing"
	ProbeSchemaRejected  ProbeDetail = "schema_rejected"
	ProbeJSONInvalid     ProbeDetail = "json_invalid"
	ProbeTextMissing     ProbeDetail = "text_missing"
	ProbeContextTooSmall ProbeDetail = "context_too_small"
	ProbeUnpriced        ProbeDetail = "unpriced"
	// ProbeKeyAuthDisabled is a resource that refuses key sign-in (Azure's
	// AuthenticationTypeDisabled): only Microsoft Entra ID may call it.
	ProbeKeyAuthDisabled ProbeDetail = "key_auth_disabled"
	// ProbeNetworkRestricted is a resource that refuses public networks'
	// calls: only a private endpoint's.
	ProbeNetworkRestricted ProbeDetail = "network_restricted"
	// ProbeAPIUnsupported is a deployment or model that can't serve the API
	// called (Azure's OperationNotSupported).
	ProbeAPIUnsupported ProbeDetail = "api_unsupported"
	// ProbeOutputTooLarge is an output bound more than the model writes, at
	// every bound the probe tried.
	ProbeOutputTooLarge ProbeDetail = "output_too_large"
	// ProbeTPMTooLow is a tokens-per-minute limit the request alone exceeds.
	ProbeTPMTooLow ProbeDetail = "tpm_too_low"
	ProbeNoDetail  ProbeDetail = "none"
)

var probeDetails = []ProbeDetail{
	ProbeToolsRejected, ProbeToolCallMissing, ProbeSchemaRejected, ProbeJSONInvalid, ProbeTextMissing, ProbeContextTooSmall,
	ProbeUnpriced, ProbeKeyAuthDisabled, ProbeNetworkRestricted, ProbeAPIUnsupported, ProbeOutputTooLarge, ProbeTPMTooLow,
	ProbeNoDetail,
}

// MaxProviderMessage is the most of a provider's error text a failed check
// carries, in characters, as the contract bounds it and a probe report
// keeps it (ai.ReportOf).
const MaxProviderMessage = 400

// ProbeCheckResult is one check's outcome: Passed, or Failure and Detail.
type ProbeCheckResult struct {
	Role   ProbeRole
	Passed bool
	// Seconds is how long a passed check took; Reasoning whether it passed
	// with the reasoning knob sent, which the role's model then runs with;
	// MaxOutputTokens the output bound it passed under when the probe had to
	// lower the task's (0: the model's default bound works).
	Seconds         float64
	Reasoning       bool
	MaxOutputTokens uint32
	Failure         ModelFailure
	Detail          ProbeDetail
	// ProviderMessage is what the provider said of a failed check, trimmed
	// but whole: the contract bounds it to MaxProviderMessage characters,
	// and ai.ReportOf cuts it there only after it checked the whole for the
	// key, so a key across the cut is never kept in part. "" when it said
	// nothing.
	ProviderMessage string
}

// OllamaInfo is what an Ollama server said of its model.
type OllamaInfo struct {
	Digest        string   `json:"digest"`
	ContextLength uint64   `json:"context_length"`
	Capabilities  []string `json:"capabilities"`
}

// ProbeResult is what each check found, and what the probe spent.
type ProbeResult struct {
	Checks []ProbeCheckResult
	// Ollama is what an Ollama server said; nil for any other provider.
	Ollama *OllamaInfo
	Usage  Usage
}

// Failed is the first failed check, or nil when every check passed.
func (r ProbeResult) Failed() *ProbeCheckResult {
	for i := range r.Checks {
		if !r.Checks[i].Passed {
			return &r.Checks[i]
		}
	}
	return nil
}

// DecodeProbeResult reads a probe result, refusing one whose checks aren't
// exactly the roles asked for, in their order, each passed or failed as the
// contract names it.
func DecodeProbeResult(data []byte, asked []ProbeRole) (ProbeResult, error) {
	var raw struct {
		Checks []struct {
			Role    ProbeRole `json:"role"`
			Outcome struct {
				Passed *struct {
					Seconds         *float64 `json:"seconds"`
					Reasoning       *bool    `json:"reasoning"`
					MaxOutputTokens *uint32  `json:"max_output_tokens"`
				} `json:"passed"`
				Failed *struct {
					Failure         ModelFailure `json:"failure"`
					Detail          ProbeDetail  `json:"detail"`
					ProviderMessage *string      `json:"provider_message"`
				} `json:"failed"`
			} `json:"outcome"`
		} `json:"checks"`
		Ollama *OllamaInfo `json:"ollama"`
		Usage  *Usage      `json:"usage"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return ProbeResult{}, fmt.Errorf("read probe result: %w", err)
	}
	if raw.Usage == nil || len(raw.Checks) != len(asked) {
		return ProbeResult{}, fmt.Errorf("probe result has %d checks of %d, or no usage", len(raw.Checks), len(asked))
	}
	out := ProbeResult{Ollama: raw.Ollama, Usage: *raw.Usage}
	for i, c := range raw.Checks {
		passed, failed := c.Outcome.Passed, c.Outcome.Failed
		switch {
		case c.Role != asked[i]:
			return ProbeResult{}, fmt.Errorf("probe check %d is %q, not %q", i, c.Role, asked[i])
		case passed != nil && failed == nil && passed.Seconds != nil && passed.Reasoning != nil:
			check := ProbeCheckResult{Role: c.Role, Passed: true, Seconds: *passed.Seconds, Reasoning: *passed.Reasoning}
			if passed.MaxOutputTokens != nil {
				check.MaxOutputTokens = *passed.MaxOutputTokens
			}
			out.Checks = append(out.Checks, check)
		case failed != nil && passed == nil && failed.Failure != "" && slices.Contains(probeDetails, failed.Detail):
			check := ProbeCheckResult{Role: c.Role, Failure: failed.Failure, Detail: failed.Detail}
			if m := failed.ProviderMessage; m != nil {
				check.ProviderMessage = strings.TrimSpace(*m)
			}
			out.Checks = append(out.Checks, check)
		default:
			return ProbeResult{}, fmt.Errorf("probe check %s is neither passed nor failed", c.Role)
		}
	}
	return out, nil
}
