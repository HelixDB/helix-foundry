package model

import (
	"slices"
	"time"
)

// AIWork is a kind of work that calls a model, as the ledger of what AI work
// costs (foundry_ai_spend) stores it. A new kind needs no migration.
type AIWork string

const (
	// AIWorkQuestion is a question a person, their own agent or Founder asked.
	AIWorkQuestion AIWork = "question"
	// AIWorkAgentQuestion is a question a step of a Foundry agent asked.
	AIWorkAgentQuestion AIWork = "agent_question"
	// AIWorkFounder is a turn of a person's Founder thread.
	AIWorkFounder AIWork = "founder"
	// AIWorkAgentStep is a Founder step of a Foundry agent's run.
	AIWorkAgentStep AIWork = "agent_step"
	// AIWorkChatTitle names a Founder thread.
	AIWorkChatTitle AIWork = "chat_title"
	// AIWorkSuggestions writes Founder's and agents' suggestions.
	AIWorkSuggestions AIWork = "suggestions"
	// AIWorkResearch reads a company's site, or drafts a goal from it.
	AIWorkResearch AIWork = "research"
	// AIWorkLoad reads documents into an ontology's load.
	AIWorkLoad AIWork = "load"
	// AIWorkDocumentRead reads a scanned PDF.
	AIWorkDocumentRead AIWork = "document_read"
	// AIWorkDraft drafts an ontology: a generation, a plan or a plan's step.
	AIWorkDraft AIWork = "draft"
	// AIWorkDraftTitle names a generation.
	AIWorkDraftTitle AIWork = "draft_title"
	// AIWorkPlanAdvice says whether to draft in one go or by subgraphs.
	AIWorkPlanAdvice AIWork = "plan_advice"
	// AIWorkAssessment judges how much an ontology helped a use case's run.
	AIWorkAssessment AIWork = "assessment"
	// AIWorkReviewAdvice suggests a choice on a review card.
	AIWorkReviewAdvice AIWork = "review_advice"
)

// Valid reports whether w is a kind of work the ledger takes.
func (w AIWork) Valid() bool {
	return slices.Contains([]AIWork{
		AIWorkQuestion, AIWorkAgentQuestion, AIWorkFounder, AIWorkAgentStep, AIWorkChatTitle, AIWorkSuggestions, AIWorkResearch,
		AIWorkLoad, AIWorkDocumentRead, AIWorkDraft, AIWorkDraftTitle, AIWorkPlanAdvice, AIWorkAssessment, AIWorkReviewAdvice,
	}, w)
}

// AIPayer is whose model key paid for AI work.
type AIPayer string

const (
	// AIPayerHelix is a hosted deployment's own key, the only one whose
	// spend counts toward a plan's allowance.
	AIPayerHelix AIPayer = "helix"
	// AIPayerWorkspace is a key the workspace's owner brought.
	AIPayerWorkspace AIPayer = "workspace"
	// AIPayerInstall is the key of an install's own default.
	AIPayerInstall AIPayer = "install"
)

// Valid reports whether p is a payer the ledger takes.
func (p AIPayer) Valid() bool {
	return p == AIPayerHelix || p == AIPayerWorkspace || p == AIPayerInstall
}

// AISpend is an attempt at AI work that is about to call a model.
type AISpend struct {
	ID, WorkspaceID string
	// SubjectID is what the attempt pays for: a question, a turn, a job.
	SubjectID string
	Work      AIWork
	Payer     AIPayer
	// AskMicros is the most the attempt means to spend before it reports
	// more; positive when Helix pays.
	AskMicros int64
	// Partial is an attempt that can go on with less than it asks.
	Partial bool
}

// AILimit is what a workspace may spend on Helix's key: Micros in all, of
// attempts that started at Since or later.
type AILimit struct {
	Micros int64
	Since  time.Time
}

// AISpent is what attempts come to.
type AISpent struct {
	// Micros is what they have spent.
	Micros int64
	// CountedMicros is the same with each running one at no less than it
	// holds.
	CountedMicros int64
}
