package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// RunAction runs an action that is executing, as its person now, through a
// session that confirms as the caller: validated and authorized again, its
// sealed confirmation opened (keys) and consumed once. It says how it ended:
// succeeded with its result, failed, or unknown when its answer was lost
// after the confirmation was spent, never to run again. Both a person's click
// (the API) and an automation's approved step (actionSink) run actions so;
// via is how its calls are attributed (CallerVia, TurnVia).
func RunAction(ctx context.Context, sessions integration.SessionHost, keys *secretbox.Keyring, a *model.FoundryAgentAction,
	via Via) model.FoundryAgentActionEnd {
	failed := func(why string) model.FoundryAgentActionEnd {
		return model.FoundryAgentActionEnd{Status: model.FoundryAgentActionFailed, Error: why}
	}
	person, ok := a.Principal.(model.AgentPerson)
	confirmation, confirmed := a.Approval.(model.PersonApproval)
	if !ok || !confirmed {
		return failed("only its person runs this action")
	}
	token, err := keys.Open(confirmation.TokenSealed, confirmation.KeyID, a.ID)
	if err != nil {
		return failed("the action's confirmation can't be opened; ask Founder to prepare it again")
	}
	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(a.Payload))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil {
		return failed("the action's payload can't be read")
	}
	session, err := sessions.Session(ctx, via.Attribute(ports.Actor{Source: ports.SourceUser, UserID: person.UserID, WorkspaceID: a.WorkspaceID}),
		integration.ConfirmByCaller{})
	if err != nil {
		return failed("your access to this workspace couldn't be read; nothing ran, so you can ask again")
	}
	return actionEnd(session.Service.ExecuteForPerson(session.Ctx, session.Identity, integration.ExecuteFoundryInput{
		Operation: a.Operation, Target: a.Target, Payload: payload, ConfirmationID: confirmation.ConfirmationID, ConfirmationToken: string(token),
	}))
}

// actionEnd is how an action that ran ended, for the store: succeeded with
// its result, unknown when its answer (or its result) was lost, or failed.
func actionEnd(done integration.Executed) model.FoundryAgentActionEnd {
	switch done := done.(type) {
	case integration.ExecutedOK:
		result, err := json.Marshal(done.Result)
		if err != nil {
			return model.FoundryAgentActionEnd{Status: model.FoundryAgentActionUnknown, Error: "it ran, and its result can't be shown"}
		}
		return model.FoundryAgentActionEnd{Status: model.FoundryAgentActionSucceeded, Result: result}
	case integration.ExecutedUnknown:
		return model.FoundryAgentActionEnd{Status: model.FoundryAgentActionUnknown,
			Error: "it may or may not have run: Foundry lost its answer (" + ToolErrorText(done.Err) + ")"}
	case integration.ExecutedFailed:
		return model.FoundryAgentActionEnd{Status: model.FoundryAgentActionFailed, Error: ToolErrorText(done.Err)}
	}
	return model.FoundryAgentActionEnd{Status: model.FoundryAgentActionFailed, Error: "it ended in a way Foundry doesn't know"}
}

// ToolErrorText is a tool's error for the person: its message, else its code.
func ToolErrorText(err error) string {
	code, message, ok := integration.ToolErrorDetails(err)
	switch {
	case ok && message != "":
		return message
	case ok:
		return strings.ReplaceAll(code, "_", " ")
	default:
		return "internal error"
	}
}
