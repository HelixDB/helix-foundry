package swarm

import "github.com/helixdb/helix-foundry/backend/agent/llm"

// SwarmPricer is a Sonnet-class price for the examples of the external test package.
func SwarmPricer() llm.Pricer { return llm.Pricer{Input: 3000, Output: 15000} }
