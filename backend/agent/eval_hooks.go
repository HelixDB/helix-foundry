package agent

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/automation"
	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// This file is for evals only (backend/evals/founderrouting): what an eval
// of Founder's first step needs that the package keeps unexported. Nothing in
// Foundry calls it.

// EvalPage is the page a person's message was sent from, as page shows it
// to the model: its ids already checked against the workspace, with the names
// of what they name. A review card isn't offered: it needs the load's index.
type EvalPage struct {
	OntologyID, OntologyName, LoadID string
	DashboardID, DashboardName       string
	CreatingAutomation               bool
	// TimeZone is kept only when automation.Zone reads it, as page keeps it.
	TimeZone string
}

// EvalFirstRequest is the first model call of a person's new message turn on
// the site, as Runner.Run and turnRun.call build it: reach's system prompt
// (turnRun.system), the tools session lists that reach.tools allows, with
// toolAskPerson, as the model is shown them (withoutCompact,
// withoutWorkflowRun, sorted by name), and text with page as the turn's
// opening message (messageText, then prompt). session's Identity is copied to
// confirm by person through a sink of reach, as the worker's does; its tools
// are listed, never called. maxOutput is the call's room. A bot's reach is
// refused: its turns propose through another sink.
func EvalFirstRequest(session integration.Session, reach Reach, workspaceID string, page *EvalPage, text string, maxOutput int) (llm.Request, error) {
	switch {
	case reach.bot():
		return llm.Request{}, errors.New("agent: EvalFirstRequest builds a person's turn, not a bot's")
	case session.Service == nil || session.Identity == nil || session.Ctx == nil:
		return llm.Request{}, errors.New("agent: EvalFirstRequest needs the session's context, service and identity")
	}
	turn := &model.FoundryAgentTurn{ID: "eval-turn", WorkspaceID: workspaceID, Principal: model.AgentPerson{UserID: "eval-user"},
		Kind: model.FoundryAgentTurnMessage, Surface: model.FoundryAgentSurfaceSite, Input: text}
	identity := *session.Identity
	identity.Confirm = integration.ConfirmByPerson{Sink: &actionSink{turn: turn, reach: reach}}
	session.Identity = &identity
	_, offered, err := toolServer(session, asker{turn: turn, reach: reach}.register, reach.tools())
	if err != nil {
		return llm.Request{}, err
	}
	tools := make([]llm.Tool, 0, len(offered))
	for _, tool := range offered {
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return llm.Request{}, err
		}
		tools = append(tools, llm.Tool{Name: tool.Name, Description: tool.Description, InputSchema: withoutWorkflowRun(schema)})
	}
	slices.SortFunc(tools, func(a, b llm.Tool) int { return strings.Compare(a.Name, b.Name) })
	var shown *shownPage
	if page != nil {
		p := shownPage{OntologyID: page.OntologyID, OntologyName: page.OntologyName, LoadID: page.LoadID,
			DashboardID: page.DashboardID, DashboardName: page.DashboardName, CreatingAutomation: page.CreatingAutomation}
		if _, err := automation.Zone(page.TimeZone); err == nil {
			p.TimeZone = page.TimeZone
		}
		if p != (shownPage{}) {
			shown = &p
		}
	}
	opening := llm.Message{Role: llm.User, Content: []llm.Block{llm.Text{Text: messageText(text, shown)}}}
	t := &turnRun{turn: turn, reach: reach}
	return llm.Request{System: t.system(), Messages: prompt([]entry{{turnID: turn.ID, msg: opening}}, turn.ID, math.MaxInt),
		Tools: tools, MaxOutput: maxOutput}, nil
}
