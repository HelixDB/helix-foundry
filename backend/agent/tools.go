package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Tools is every tool the Assistant may offer its model: a closed list,
// intersected with what the user's identity gets. Everything else a session
// registers is removed before the model sees the list, so a tool added to
// the MCP stays out of the Assistant until it is named here.
//
// Left out on purpose: execute_operation and complete_document_upload (only
// the person runs an action; uploads stay in the browser), send_pieces and
// cancel_question (they change things without a confirmation), the use case
// tools (an outside agent's records), get_sign_in, and helix_list_workspaces
// (a turn is of one workspace).
var Tools = map[string]bool{
	"helix_foundry_list_ontologies":      true,
	"helix_foundry_get_ontology":         true,
	"helix_foundry_get_version":          true,
	"helix_foundry_get_context":          true,
	"helix_foundry_read_guide":           true,
	"helix_foundry_get_generation":       true,
	"helix_foundry_get_load":             true,
	"helix_foundry_get_sync":             true,
	"helix_foundry_list_documents":       true,
	"helix_foundry_list_connectors":      true,
	"helix_foundry_list_connector_kinds": true,
	"helix_foundry_get_ai_settings":      true,
	// A local install's only: where the Assistant runs, and its helpers.
	"helix_foundry_get_assistant_runtime": true,
	"helix_foundry_list_review_decisions": true,
	"helix_foundry_list_reviews":          true,
	"helix_foundry_read_graph":            true,
	"helix_foundry_ask":                   true,
	"helix_foundry_get_question":          true,
	"helix_foundry_list_questions":        true,
	// What agents and people sent an API source to remember: read only.
	"helix_foundry_recall": true,
	// Dashboards: read, and a tile's query tried before it is proposed.
	"helix_foundry_list_dashboards":        true,
	"helix_foundry_get_dashboard":          true,
	"helix_foundry_preview_dashboard_tile": true,
	// Workflows: read, and their runs.
	"helix_foundry_list_workflows":     true,
	"helix_foundry_get_workflow":       true,
	"helix_foundry_list_workflow_runs": true,
	"helix_foundry_get_workflow_run":   true,
	// Link-only: a session's Service offers no sign-in, so it answers with
	// the site's /data?add=<kind>, where the person enters credentials.
	"helix_foundry_connect": true,
	// The host's, which create_ontology needs.
	"helix_list_projects":  true,
	"helix_list_databases": true,
	// Prepare only: its person runs what it prepares (integration.ConfirmByPerson).
	toolPrepare: true,
	// A workflow's turn's report, registered for those turns alone.
	toolReport: true,
	// Asks the person, for a person's turns alone, and ends the turn.
	toolAskPerson: true,
	// Searches Slack as the person, registered only for a turn no one else
	// reads, of someone who connected their Slack account (offeredSlackSearch).
	toolSlackSearch: true,
	// Read the person's own Gmail as them, registered only for a turn no one
	// else reads, of someone who signed in to it (offeredMail).
	toolMailSearch: true,
	toolMailRead:   true,
	// Drafts an email for that person to send, where foundry.gmail.send is on.
	toolMailDraft: true,
}

// toolGetGeneration takes compact from an outside agent that polls it: the
// answer then leaves out the generation's goal and API sources and has empty
// tables, files and sets whatever it drafts from. The Assistant reads a
// generation's sources from this tool (a gap draft repeats them, the prompt
// says), and an empty list would read as a draft from none, so it is never
// offered compact: withoutCompact takes it out of the tool as listed, input
// and output, and out of every call, the worker's model's and a helper's
// CLI's alike.
const (
	toolGetGeneration = "helix_foundry_get_generation"
	compactField      = "compact"
)

// withoutCompact is the receiving middleware of the Assistant's tool server
// that keeps compact from it (toolGetGeneration).
func withoutCompact(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if call, ok := req.(*mcp.CallToolRequest); ok && method == "tools/call" && call.Params != nil && call.Params.Name == toolGetGeneration {
			call.Params.Arguments = withoutArg(call.Params.Arguments, compactField)
		}
		result, err := next(ctx, method, req)
		listed, ok := result.(*mcp.ListToolsResult)
		if err != nil || !ok {
			return result, err
		}
		for i, tool := range listed.Tools {
			if tool == nil || tool.Name != toolGetGeneration {
				continue
			}
			// A copy: the listed tool is the server's own.
			shown := *tool
			if shown.InputSchema, err = schemaWithout(tool.InputSchema, compactField); err != nil {
				return nil, err
			}
			if tool.OutputSchema != nil {
				if shown.OutputSchema, err = schemaWithout(tool.OutputSchema, compactField); err != nil {
					return nil, err
				}
			}
			listed.Tools[i] = &shown
		}
		return listed, nil
	}
}

// schemaWithout is a listed tool's schema without its property field.
func schemaWithout(schema any, field string) (json.RawMessage, error) {
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	return withoutProperty(raw, field), nil
}

// GranteeTools are the tools a restricted member's turn offers (ReachGrants),
// within Tools: reads and asks whose every call the API narrows to their
// grants, toolAskPerson, toolSlackSearch, toolMailSearch and toolMailRead,
// which read only what the person's own Slack and Gmail do, and toolMailDraft,
// which only they send. Left out: documents (a grantee reads one only by
// id), generations, syncs and connectors (helix_foundry_get_load says how
// fresh those behind the load are), the AI setting, the runtime, reviews,
// a tile's preview, automations, connect, prepare, the report, and the host's
// projects and databases.
var GranteeTools = map[string]bool{
	"helix_foundry_list_ontologies": true,
	"helix_foundry_get_ontology":    true,
	"helix_foundry_get_context":     true,
	"helix_foundry_get_version":     true,
	"helix_foundry_get_load":        true,
	"helix_foundry_read_guide":      true,
	"helix_foundry_read_graph":      true,
	"helix_foundry_ask":             true,
	"helix_foundry_get_question":    true,
	"helix_foundry_list_questions":  true,
	"helix_foundry_list_dashboards": true,
	"helix_foundry_get_dashboard":   true,
	toolAskPerson:                   true,
	toolSlackSearch:                 true,
	toolMailSearch:                  true,
	toolMailRead:                    true,
	toolMailDraft:                   true,
}

// BotTools are the tools a Slack install's bot's turn offers (Reach.bot):
// GranteeTools, whose every call the API reads as the bot's scope says (the
// whole workspace, or its source grants), and toolPrepare, which proposes an action for an owner or admin to run
// (integration.ConfirmByAdmin); never toolSlackSearch, toolMailSearch, toolMailRead or toolMailDraft, as the bot is no one
// person.
var BotTools = func() map[string]bool {
	tools := maps.Clone(GranteeTools)
	tools[toolPrepare] = true
	for _, personal := range []string{toolSlackSearch, toolMailSearch, toolMailRead, toolMailDraft} {
		delete(tools, personal)
	}
	return tools
}()

const (
	toolPrepare     = "helix_foundry_prepare_operation"
	toolAsk         = "helix_foundry_ask"
	toolGetQuestion = "helix_foundry_get_question"
)

// Operations are the actions the Assistant may prepare, each drawn as a card
// (describe). The sink refuses every other before it is checked or
// confirmed: upload_document (the person's browser holds the file),
// create_event_source (an API source is set up with its send tokens, in
// Foundry), answer_generation_questions (the person sends a relayed
// generation's answers themselves, from the questions in the dock),
// pair_assistant_helper (its result is a credential, which
// would pass through the model's provider) and remove_review_decision (the
// site removes a decision in one click: Saved decisions, and the review
// walk's Undo). publish_dashboard and
// unpublish_dashboard are prepared only where the host offers public links.
var Operations = map[string]bool{
	"create_ontology":     true,
	"generate_ontology":   true,
	"set_current_version": true,
	"create_load":         true,
	"set_current_load":    true,
	"delete_load":         true,
	"revise_version":      true,
	"sync_connector":      true,
	"add_sample_data":     true,
	"create_document_set": true,
	"update_document_set": true,
	"move_document":       true,
	"settle_review":       true,
	"create_dashboard":    true,
	"update_dashboard":    true,
	"delete_dashboard":    true,
	"pin_dashboard":       true,
	"publish_dashboard":   true,
	"unpublish_dashboard": true,
	// Workflows: the person's click on a create or an edit approves the
	// spec its card showed, and nothing when it showed none (the API's
	// ExecuteFoundryAgentAction).
	"create_workflow": true,
	"update_workflow": true,
	"pause_workflow":  true,
	"resume_workflow": true,
	"delete_workflow": true,
	"run_workflow":    true,
	// A local install's only (Service.AgentHosts).
	"set_assistant_runtime":   true,
	"revoke_assistant_helper": true,
}

// BotOperations are the actions a Slack install's bot may propose:
// Operations but a local install's own (set_assistant_runtime,
// revoke_assistant_helper), as bot mode is hosted only.
var BotOperations = func() map[string]bool {
	ops := maps.Clone(Operations)
	delete(ops, "set_assistant_runtime")
	delete(ops, "revoke_assistant_helper")
	return ops
}()

// askClientToken is the client token every ask of a turn's tool call sends,
// whatever the model wrote: a replayed attempt asks the same question again
// rather than a second one.
func askClientToken(turnID, toolUseID string) string {
	sum := sha256.Sum256([]byte(turnID + "\x00" + toolUseID))
	return hex.EncodeToString(sum[:])
}

// markAsked marks the question an ask of turn's asked as Founder's or, for
// an automation's turn, the automation's (Store.SetFoundryQuestionOrigin):
// the API stored the caller the ask reached it as. It runs as soon as the
// API has stored the question (integration.Service.OnAsked), before the ask
// waits for its answer, on a context the turn's end doesn't cancel, so a
// turn cancelled while it waits still leaves its question marked. A mark
// that fails leaves the question as the API stored it and never fails the
// turn; a replay of the turn asks with the same token, and marks it again.
func markAsked(ctx context.Context, db Store, turn *model.FoundryAgentTurn, ontologyID, questionID string) {
	origin := model.FoundryQuestionOriginFounder
	if turn.Kind == model.FoundryAgentTurnAutomation {
		origin = model.FoundryQuestionOriginAutomation
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), markAskedTimeout)
	defer cancel()
	if err := db.SetFoundryQuestionOrigin(ctx, turn.WorkspaceID, ontologyID, questionID, origin); err != nil && !errors.Is(err, foundrystore.ErrNotFound) {
		log.From(ctx).Warn("agent: a question's origin went unmarked", "turn", turn.ID, "err", err)
	}
}

// markAskedTimeout bounds markAsked's one UPDATE.
const markAskedTimeout = 5 * time.Second

// withAskClientToken is input with its client_token forced, for the ask tool.
func withAskClientToken(input json.RawMessage, turnID, toolUseID string) (json.RawMessage, error) {
	var args map[string]any
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, err
	}
	if args == nil {
		args = map[string]any{}
	}
	args["client_token"] = askClientToken(turnID, toolUseID)
	return json.Marshal(args)
}
