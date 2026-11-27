package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// validating is the recorded world with an engine in front of it: each item a model writes is held to what a run's reads
// are, the Read contract and then the engine's own parse of the request. What either refuses comes back refused, in its
// words, as it does in a run; what they take is answered from the recording (or not recorded). A recording holds no
// answer to a read nobody made, so this is how an eval sees what a model's reads would be refused for.
type validating struct {
	*world
	client  *ontologyagent.Client
	helix   string
	version score.PlanVersion
}

func (v validating) Read(ctx context.Context, items []json.RawMessage) (swarm.Reply, error) {
	out := make([]findings.Outcome, len(items))
	var rest []json.RawMessage
	for i, it := range items {
		reads, err := ontologyagent.ParseReads("[" + string(it) + "]")
		if err != nil {
			out[i] = findings.Refused{Why: err.Error()}
			continue
		}
		request, err := engineRequest(v.version, v.helix, v.stamp.AskedOn.String(), reads)
		if err != nil {
			return swarm.Reply{}, err
		}
		if _, err := v.client.Read(ctx, request); status.Code(err) == codes.InvalidArgument {
			out[i] = findings.Refused{Why: status.Convert(err).Message()}
			continue
		}
		rest = append(rest, it)
	}
	rep := swarm.Reply{Stamp: v.stamp}
	if len(rest) > 0 {
		var err error
		if rep, err = v.world.Read(ctx, rest); err != nil {
			return swarm.Reply{}, err
		}
	}
	for i := range out {
		if out[i] == nil {
			out[i], rep.Outcomes = rep.Outcomes[0], rep.Outcomes[1:]
		}
	}
	rep.Outcomes = out
	return rep, nil
}

// versionOf is a sample's ontology and mappings with the table and set placeholders a stack fills in.
func versionOf(path string) (score.PlanVersion, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return score.PlanVersion{}, err
	}
	placeholder := regexp.MustCompile(`\{\{table:([a-z_]+)\}\}`)
	text := placeholder.ReplaceAllStringFunc(string(raw), func(m string) string {
		return ontologyagent.TableSourceID("connector", placeholder.FindStringSubmatch(m)[1])
	})
	text = strings.ReplaceAll(text, "{{set}}", "set")
	var bundle struct {
		OntologyTOML string `json:"ontology_toml"`
		MappingsTOML string `json:"mappings_toml"`
	}
	if err := json.Unmarshal([]byte(text), &bundle); err != nil {
		return score.PlanVersion{}, fmt.Errorf("%s: %w", path, err)
	}
	return score.PlanVersion{OntologyTOML: bundle.OntologyTOML, MappingsTOML: bundle.MappingsTOML}, nil
}
