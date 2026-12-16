package agent

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"math"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// This file is for evals only (backend/evals/founderrouting): what an eval
// of Founder's first step needs that the package keeps unexported. Nothing in
// Foundry calls it.

// EvalHooks is this file, for the harness hash of the evals that call it: a
// change here changes what they send.
//
//go:embed eval_hooks.go
var EvalHooks embed.FS

// EvalPage is the page a person's message was sent from: what its ids name
// in the workspace, with their names. page reads it as it reads the
// workspace (evalReads), so the model is shown what the worker would show:
// a load only beside its ontology, a time zone only when automation.Zone
// reads it, nothing for a page that keeps nothing. A review card isn't
// offered: it needs the load's index.
type EvalPage struct {
	OntologyID, OntologyName, LoadID string
	DashboardID, DashboardName       string
	CreatingAutomation               bool
	TimeZone                         string
}

// EvalFirstRequest is the first model call of a person's new message turn on
// the site, as Runner.Run builds it, through the same functions: reach's
// system prompt (turnRun.system), the tools session lists that reach.tools
// allows, with toolAskPerson, as the model is shown them (toolServer,
// modelTools), and text with from as the turn's opening message
// (messageText of page, then prompt). session's Identity is copied to
// confirm by person through a sink of reach, as the worker's does; its tools
// are listed, never called. maxOutput is the call's room. A bot's reach is
// refused: its turns propose through another sink. eval_hooks_test.go holds
// it to Runner.Run's first request.
func EvalFirstRequest(session integration.Session, reach Reach, workspaceID string, from *EvalPage, text string, maxOutput int) (llm.Request, error) {
	switch {
	case reach.bot():
		return llm.Request{}, errors.New("agent: EvalFirstRequest builds a person's turn, not a bot's")
	case session.Service == nil || session.Identity == nil || session.Ctx == nil:
		return llm.Request{}, errors.New("agent: EvalFirstRequest needs the session's context, service and identity")
	}
	turn := &model.FoundryAgentTurn{ID: "eval-turn", WorkspaceID: workspaceID, Principal: model.AgentPerson{UserID: "eval-user"},
		Kind: model.FoundryAgentTurnMessage, Surface: model.FoundryAgentSurfaceSite, Input: text}
	var reads evalReads
	if from != nil {
		reads.page = *from
		// Strings and a bool: it can't fail.
		turn.PageContext, _ = json.Marshal(PageContext{OntologyID: from.OntologyID, LoadID: from.LoadID, DashboardID: from.DashboardID,
			NewAutomation: from.CreatingAutomation, TimeZone: from.TimeZone})
	}
	identity := *session.Identity
	identity.Confirm = integration.ConfirmByPerson{Sink: &actionSink{turn: turn, reach: reach}}
	session.Identity = &identity
	_, offered, err := toolServer(session, asker{turn: turn, reach: reach}.register, reach.tools())
	if err != nil {
		return llm.Request{}, err
	}
	tools, err := modelTools(offered)
	if err != nil {
		return llm.Request{}, err
	}
	opening := llm.Message{Role: llm.User, Content: []llm.Block{llm.Text{Text: messageText(text, page(session.Ctx, reads, turn))}}}
	t := &turnRun{turn: turn, reach: reach}
	return llm.Request{System: t.system(), Messages: prompt([]entry{{turnID: turn.ID, msg: opening}}, turn.ID, math.MaxInt),
		Tools: tools, MaxOutput: maxOutput}, nil
}

// evalReads is the workspace as page reads it for an EvalPage: the
// ontology, load and dashboard the page names, with their names, and
// nothing else. page calls only these three of Reads (its review card needs
// a PageContext.ReviewCardID, which EvalPage never sets), so the embedded
// nil Reads is never called.
type evalReads struct {
	Reads
	page EvalPage
}

// errNotOnPage is a read of something the EvalPage doesn't name.
var errNotOnPage = errors.New("agent: not on the eval's page")

func (r evalReads) GetFoundryOntology(_ context.Context, workspaceID, id string) (*model.FoundryOntology, error) {
	if id == "" || id != r.page.OntologyID {
		return nil, errNotOnPage
	}
	return &model.FoundryOntology{ID: id, WorkspaceID: workspaceID, Name: r.page.OntologyName}, nil
}

func (r evalReads) GetFoundryLoad(_ context.Context, ontologyID, id string) (*model.FoundryLoad, error) {
	if id == "" || id != r.page.LoadID {
		return nil, errNotOnPage
	}
	return &model.FoundryLoad{ID: id, OntologyID: ontologyID}, nil
}

func (r evalReads) GetFoundryDashboard(_ context.Context, workspaceID, id string) (*model.FoundryDashboard, error) {
	if id == "" || id != r.page.DashboardID {
		return nil, errNotOnPage
	}
	return &model.FoundryDashboard{ID: id, WorkspaceID: workspaceID, Name: r.page.DashboardName}, nil
}
