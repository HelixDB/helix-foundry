package foundryontologyworker

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	generations = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "helix_foundry_ontology_generations_total",
		Help: "Ontology generation attempts by the outcome recorded: succeeded, needs_input, continued, retried (one the worker stopped itself included) or failed.",
	}, []string{"outcome"})
	splits = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "helix_foundry_ontology_splits_total",
		Help: "Ontology splits into subgraphs by outcome: checked (a clean dry run), created (a split version to store), refused (the ontology agent's findings), or changed_more (the agent's split changed more than membership, so nothing was stored).",
	}, []string{"outcome"})
	tokens = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "helix_foundry_ontology_tokens_total",
		Help: "Claude tokens spent on ontology generations, by direction: input or output.",
	}, []string{"direction"})
)
