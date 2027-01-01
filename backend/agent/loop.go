// Package agent is Founder (the Assistant in Go's names): Foundry's own
// agent, which a person talks to in the site. Each turn runs a model
// (package llm) over the thread's transcript with a closed list of Foundry's
// tools (Tools), acting as the person through a host's session
// (integration.SessionHost). It changes nothing itself: what it prepares, the
// person runs with a click (integration.ConfirmByPerson, actionSink), but for
// a new dashboard their message asked for, which runs at once (autoRun).
package agent

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/automation"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/sourceaccess"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/ontology/reviewcards"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

const (
	// waitSlack is how long past a question's wait its call may run: the
	// server ends the wait before the turn's wall time, and answers.
	waitSlack = 10 * time.Second
	// maxResultBytes is the most of one tool's result the model reads, and
	// the event shows.
	maxResultBytes = 16 << 10
	// maxTitleChars is how much of a thread's first message titles it.
	maxTitleChars = 80
	// maxCallsPerReply is how many of one reply's tool calls run; the rest
	// are answered unrun, so one reply can't queue a turn's worth of work.
	maxCallsPerReply = 8
	// maxAsksPerTurn is how many Analyst questions a turn asks: each spends
	// the workspace's questions budget.
	maxAsksPerTurn = 3
	// liveTextEvery is how often the text a model is writing is shown, as
	// TextDelta events.
	liveTextEvery = 250 * time.Millisecond
	// minContextTokens is the least of a transcript a model's window must
	// hold beside the system prompt, the tools and the answer.
	minContextTokens = 4000
)

// toolTimeout bounds one tool call but ask's and get_question's, which wait
// for the question until the turn's wall time; a var so tests can shorten it.
var toolTimeout = 30 * time.Second

// Store is what a turn reads and records of Foundry's store.
type Store interface {
	Reads
	ListFoundryAgentMessages(ctx context.Context, threadID string) ([]model.FoundryAgentMessage, error)
	ListFoundryAgentTurns(ctx context.Context, threadID string, limit int) ([]*model.FoundryAgentTurn, error)
	GetFoundryAgentTurn(ctx context.Context, workspaceID, id string) (*model.FoundryAgentTurn, error)
	AskFoundryAgentQuestions(ctx context.Context, turnID, workerID string, asked *model.FoundryAgentAsked, event json.RawMessage) error
	// AskFoundryGmail ends a turn with what Google asks its person, sealed,
	// and TakeFoundryGmailApproval takes that and their choices for the turn
	// that answers it, once: ErrConflict when there is none to take.
	AskFoundryGmail(ctx context.Context, workerID string, approval model.GmailApproval, messages []model.FoundryAgentMessage, keep int) error
	TakeFoundryGmailApproval(ctx context.Context, turnID, workerID string) (*model.GmailApproval, error)
	AppendFoundryAgentMessages(ctx context.Context, turnID, workerID string, messages []model.FoundryAgentMessage, keep int) error
	AppendFoundryAgentEvents(ctx context.Context, id, workerID string, events []json.RawMessage) error
	FinishFoundryAgentText(ctx context.Context, id, workerID string, step int, events []json.RawMessage) error
	RecordFoundryAgentAction(ctx context.Context, workerID string, a *model.FoundryAgentAction, maxPending int,
		card func(*model.FoundryAgentAction) (json.RawMessage, error)) (*model.FoundryAgentAction, error)
	GetFoundryAgentAction(ctx context.Context, workspaceID, id string) (*model.FoundryAgentAction, error)
	GetFoundryAgentActionByPayload(ctx context.Context, turnID, payloadHash string) (*model.FoundryAgentAction, error)
	FinishFoundryAgentAction(ctx context.Context, id string, end model.FoundryAgentActionEnd, continuation *model.FoundryAgentTurn, firstEvent json.RawMessage) error
	// MarkFoundryAutomationCause marks a sync or a load an automation's
	// Assistant step started as its run's.
	MarkFoundryAutomationCause(ctx context.Context, runID string, job model.FoundryAutomationJob) error
	GetFoundryAutomationRun(ctx context.Context, workspaceID, id string) (*model.FoundryAutomationRun, error)
	ListFoundryAutomationRunNodes(ctx context.Context, runID string) ([]*model.FoundryAutomationRunNode, error)
	GetFoundryAutomationWorkflowRun(ctx context.Context, automationRunID, ontologyID string) (*model.FoundryWorkflowRun, error)
	StartFoundryAutomationWorkflowRun(ctx context.Context, start model.FoundryAutomationWorkflowStart) (*model.FoundryWorkflowRun, error)
	GetFoundryAgentThread(ctx context.Context, workspaceID, id string) (*model.FoundryAgentThread, error)
	RecordFoundryAgentThreadGrants(ctx context.Context, workspaceID, id string, granted *model.FoundryAgentThreadGrants) error
	// MarkFoundryAgentThreadSlackSearched marks a thread whose turn searched
	// Slack as its person (toolSlackSearch), before it does; ErrNotFound
	// when the thread is gone or no chat.
	MarkFoundryAgentThreadSlackSearched(ctx context.Context, workspaceID, id string) error
	// MarkFoundryAgentThreadMailRead marks a thread as reading its person's
	// Gmail through their sign-in accountID, before it does; ErrNotFound when
	// the thread is gone or read through another, or the sign-in ended.
	MarkFoundryAgentThreadMailRead(ctx context.Context, workspaceID, id, accountID string) error
	// CreateFoundryGmailDraft and RedraftFoundryGmailDraft write an email the
	// turn drafts for its person (toolMailDraft), under its lease, and
	// ListFoundryGmailDrafts reads its chat's.
	CreateFoundryGmailDraft(ctx context.Context, workerID string, w model.GmailDraftWrite) (*model.GmailDraft, error)
	RedraftFoundryGmailDraft(ctx context.Context, workerID string, w model.GmailDraftWrite) (*model.GmailDraft, error)
	ListFoundryGmailDrafts(ctx context.Context, threadID string) ([]*model.GmailDraft, error)
	FoundryTeamsOf(ctx context.Context, workspaceID, userID string) ([]string, error)
	// sourceaccess.TargetStore reads a restricted member's effective
	// targets, and sourceaccess.LimitStore its ontology limit (threadReach).
	sourceaccess.TargetStore
	sourceaccess.LimitStore
	// FoundryLoadHoldings and GetFoundryQuestion tell what a grantee's
	// call read (drew).
	FoundryLoadHoldings(ctx context.Context, workspaceID, loadID string) (access.Holdings, error)
	GetFoundryQuestion(ctx context.Context, ontologyID, id string) (*model.FoundryQuestion, error)
	// SetFoundryQuestionOrigin marks a turn's ask as Founder's (markAsked).
	SetFoundryQuestionOrigin(ctx context.Context, workspaceID, ontologyID, id string, origin model.FoundryQuestionOrigin) error
}

// Resolver is where a workspace's model calls go; *ai.Resolver resolves it.
type Resolver interface {
	Resolve(ctx context.Context, workspaceID string) (ai.Resolved, error)
}

// Models binds the model a turn calls (its pick, else the workspace's ask
// model), its price, its output room and its window; llm.New, or a test's.
// A pick the setting doesn't offer is llm.ErrNotOffered.
type Models func(r ai.Resolved, catalog *ai.Catalog, pick llm.Pick) (llm.Binding, error)

// PickOf is the model and effort turn's person picked, as the model calls
// take them: the zero Pick for none.
func PickOf(turn *model.FoundryAgentTurn) llm.Pick {
	return llm.Pick{Model: turn.Model, Effort: map[model.FoundryAgentEffort]llm.Effort{
		model.FoundryAgentEffortLow: llm.EffortLow, model.FoundryAgentEffortMedium: llm.EffortMedium, model.FoundryAgentEffortHigh: llm.EffortHigh,
	}[turn.Effort]}
}

// Runner runs the attempts of turns.
type Runner struct {
	DB       Store
	Sessions integration.SessionHost
	AI       Resolver
	Models   Models
	Catalog  *ai.Catalog
	// Meter admits each attempt as it is about to call the model.
	Meter *allowance.Meter
	// Keys seals the confirmations of the actions turns prepare.
	Keys *secretbox.Keyring
	// ProposalTTL is how long a Slack bot's proposal waits for an owner or
	// admin (foundry.slack.bot.proposal_ttl); 0 keeps none.
	ProposalTTL time.Duration
	// Databases says whose a database is, for a create_ontology on one;
	// nil refuses those.
	Databases ports.Databases
	// SlackSearch searches Slack as a person who connected their Slack
	// account (toolSlackSearch); nil while foundry.slack.user_search is off.
	SlackSearch SlackSearch
	// MaxWorkflows is how many use cases an ontology holds, those of the
	// automations whose steps this runs among them.
	MaxWorkflows model.Cap
	// Mail reads a person's own Gmail as them (toolMailSearch, toolMailRead),
	// and says whether Founder drafts their emails (toolMailDraft);
	// nil while foundry.gmail lists no workspace.
	Mail     Mail
	Cfg      config.AssistantConfig
	WorkerID string
	Now      func() time.Time
}

// Failure is why an attempt didn't end its turn, worded for the person:
// Permanent fails the turn, anything else is retried, and an Uncounted one
// gives its attempt back.
type Failure struct {
	Message   string
	Permanent bool
	Uncounted bool
	// After is how long an Uncounted attempt waits to be retried; 0 is
	// foundry.agent.retry_backoff.
	After time.Duration
	Err   error
}

// allowanceRetry is how often an agent's step that waits for its workspace's
// AI is tried again.
const allowanceRetry = 10 * time.Minute

func (f *Failure) Error() string {
	if f.Err != nil {
		return f.Message + ": " + f.Err.Error()
	}
	return f.Message
}

func (f *Failure) Unwrap() error { return f.Err }

// LogError is err for the log of a turn whose thread read mail
// (Attempt.MailRead): a model provider's or a database's error may quote what
// it was sent, so it is the Failure's Message, which is Foundry's own words,
// and the class of what is behind it, never its text.
func LogError(err error) error {
	var f *Failure
	class := fmt.Sprintf("%T", err)
	if errors.As(err, &f) {
		class = fmt.Sprintf("%s (%T)", f.Message, f.Err)
	}
	var provider *llm.Error
	if errors.As(err, &provider) {
		class += fmt.Sprintf(": the provider answered %v", provider.Kind)
	}
	return errors.New(class)
}

// BotKeyRefused is why a Slack install's bot's turn fails for good when its
// host refuses its key: revoked, expired, or granted database permissions.
const BotKeyRefused = "This bot's key was revoked or changed"

// ErrLost is an attempt that lost its turn's lease, to a cancel, another
// worker or the thread's deletion: it records nothing more.
var ErrLost = errors.New("agent: the turn's lease was lost")

// Attempt is what an attempt spent, and how it ended the turn when it did.
type Attempt struct {
	Spend model.FoundryGraphJobSpend
	Steps int
	// Stop is why the turn ended; empty for an attempt that failed.
	Stop StopReason
	// Refusal is the category the provider gave the reply its model declined
	// (StopRefused), if any: for the log and the metric, never the person.
	Refusal llm.Refusal
	// MailRead is that the turn's thread read its person's Gmail, now or
	// before: an error of the attempt may quote the prompt, so only its
	// Failure's Message and its class may be logged (LogError).
	MailRead bool
	// MailDrafts is that the turn was offered toolMailDraft: its prompt may
	// hold an email, and its errors are logged alike.
	MailDrafts bool
}

// Reach is how much of its workspace a turn acts on, read each attempt
// (turnReach). The zero Reach is the narrowest: a sink that never learned it
// changes nothing.
type Reach uint8

const (
	// ReachGrants is a restricted member's: Founder reads and asks only,
	// with GranteeTools, and the API narrows every call to their grants.
	ReachGrants Reach = iota
	// ReachWorkspace is everyone else's: Tools, and cards for what the
	// person may do.
	ReachWorkspace
	// ReachBotSources is a Slack install's bot's whose scope is its sources
	// (model.SlackBotSources): it reads what its source grants give it, as a
	// restricted member does, and proposes BotOperations for an owner or
	// admin to run (BotTools).
	ReachBotSources
	// ReachReadOnly is a read-only turn's (model.FoundryAgentTurn.ReadOnly)
	// of a person with the workspace's whole view: it reads all of it, as
	// ReachWorkspace does, but with GranteeTools only, so it prepares,
	// changes and makes nothing (readOnlyPrompt).
	ReachReadOnly
	// ReachBotWorkspace is a Slack install's bot's whose scope is the
	// workspace (model.SlackBotWorkspace, the API's access.Reader): it reads
	// all of it, as ReachWorkspace does, and proposes as ReachBotSources
	// does (BotTools).
	ReachBotWorkspace
)

// tools are the tools a turn of r may offer its model.
func (r Reach) tools() map[string]bool {
	switch r {
	case ReachWorkspace:
		return Tools
	case ReachBotSources, ReachBotWorkspace:
		return BotTools
	}
	return GranteeTools
}

// wholeView reports a Reach that reads the whole workspace, never narrowed
// to source grants: the thread records no grants, and its tool calls need
// no reads of them around (reachAround).
func (r Reach) wholeView() bool {
	return r == ReachWorkspace || r == ReachReadOnly || r == ReachBotWorkspace
}

// bot reports a Slack install's bot's Reach, which proposes (BotOperations).
func (r Reach) bot() bool { return r == ReachBotSources || r == ReachBotWorkspace }

// readOnlyPrompt is what a read-only turn is told after the system prompt
// (ReachReadOnly, and a helper's turn: Hosts.Open): a standalone install's
// Slack users its owner allowed, and the owner's own while approving
// changes from Slack is off.
const readOnlyPrompt = `This conversation only reads and asks: prepare nothing, and change or make nothing, dashboards included; you have no tool that would, so what the prompt above says about actions, cards, dashboards you make and agents doesn't apply here. When they ask for a change, tell them plainly that the install's owner makes changes in Foundry, then answer what you can by reading and asking.`

// turnReach is the turn's Reach this attempt, for the worker's turns and a
// helper's alike: a Slack install's bot's as its scope says now
// (ReachBotWorkspace or ReachBotSources), else its person's now (reachOf);
// both as the API reads them (GetMyFoundryAccess), so the worker and the API
// decide alike. A read-only turn only narrows it: the whole view reads it
// all with ReachReadOnly, a restricted member keeps ReachGrants, and a bot
// of its sources reads its grants as one does (ReachGrants: it proposes
// nothing).
func turnReach(session integration.Session, turn *model.FoundryAgentTurn) (Reach, error) {
	switch turn.Principal.(type) {
	case model.AgentBot:
		mine, err := session.Service.Foundry.GetMyFoundryAccess(session.Ctx, &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: turn.WorkspaceID})
		switch {
		case err != nil:
			return ReachGrants, accessRetry(err)
		case mine.GetReadsWorkspace() && turn.ReadOnly:
			return ReachReadOnly, nil
		case mine.GetReadsWorkspace():
			return ReachBotWorkspace, nil
		case turn.ReadOnly:
			return ReachGrants, nil
		}
		return ReachBotSources, nil
	case model.AgentPerson:
		reach, err := reachOf(session, turn.WorkspaceID)
		if err == nil && reach == ReachWorkspace && turn.ReadOnly {
			reach = ReachReadOnly
		}
		return reach, err
	}
	return ReachGrants, &Failure{Message: "The turn belongs to no one Founder knows", Permanent: true, Err: fmt.Errorf("turn %s: principal %T", turn.ID, turn.Principal)}
}

// reachOf is the session's person's Reach in workspaceID now: ReachGrants
// exactly when Foundry's API reads them as a grantee there (restricted, and
// not since made an owner or admin), so the worker and the API decide alike.
// A read that fails fails the attempt, to retry, before any tool is offered.
func reachOf(session integration.Session, workspaceID string) (Reach, error) {
	mine, err := session.Service.Foundry.GetMyFoundryAccess(session.Ctx, &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: workspaceID})
	switch {
	case err != nil:
		return ReachGrants, &Failure{Message: "Your access to this workspace couldn't be read; Helix will retry", Err: err}
	case mine.GetGrantee():
		return ReachGrants, nil
	}
	return ReachWorkspace, nil
}

// threadView is what a restricted member's or a bot's turn reads under at
// one moment: its grant targets, which its thread records, and the items of
// audienced sources (Slack channels) the API reads as shared with it, of
// which the thread records only those its calls drew on (recordDrew).
type threadView struct {
	targets []access.Target
	items   []access.ItemRef
}

// sameTargets reports whether v and other hold exactly the same grants.
func (v threadView) sameTargets(other threadView) bool {
	return access.NewGrants(v.targets).Holds(other.targets) && access.NewGrants(other.targets).Holds(v.targets)
}

// threadReach records the turn's Reach on its thread, as the API reads it
// (model.FoundryAgentThread.Granted), before anything of the turn runs and
// around each tool call of a restricted member's or a bot's
// (turnRun.reachAround): a whole view's run makes the thread no restricted
// member's, for good; a restricted member's runs only while they hold every
// grant the thread ran under, their ontology limit has taken none away since
// it began, and every item of an audienced source its calls drew on is still
// shared with them, which the API says (GetMyFoundryAccess's source_items):
// else its transcript holds what they may no longer read, and it fails for
// good. It adds the grants they hold now, and returns them
// with the items shared with them now. A person's grants are their own and
// their teams'; a bot's, its credential's alone. A thread begun with the
// whole view fails the attempt to retry, as a role that couldn't be read
// reads as restricted until it can; so does a read or write that fails.
func threadReach(ctx context.Context, db Store, session integration.Session, turn *model.FoundryAgentTurn, reach Reach) (threadView, error) {
	retry := func(err error) error {
		return &Failure{Message: "Your access to this workspace couldn't be read; Helix will retry", Err: err}
	}
	if reach.wholeView() {
		if err := db.RecordFoundryAgentThreadGrants(ctx, turn.WorkspaceID, turn.ThreadID, nil); err != nil {
			return threadView{}, retry(err)
		}
		return threadView{}, nil
	}
	thread, err := db.GetFoundryAgentThread(ctx, turn.WorkspaceID, turn.ThreadID)
	if err != nil {
		return threadView{}, retry(err)
	}
	principals := []access.Principal{turn.Principal.Access()}
	if person, ok := turn.Principal.(model.AgentPerson); ok {
		teams, err := db.FoundryTeamsOf(ctx, turn.WorkspaceID, person.UserID)
		if err != nil {
			return threadView{}, retry(err)
		}
		for _, team := range teams {
			principals = append(principals, access.Principal{Kind: access.PrincipalTeam, ID: team})
		}
	}
	// What their grants give now, subgraph grants expanded at each
	// ontology's current load, as the API reads them.
	targets, _, err := sourceaccess.Targets(ctx, db, turn.WorkspaceID, principals)
	if err != nil {
		return threadView{}, retry(err)
	}
	limit, err := sourceaccess.LimitOf(ctx, db, turn.WorkspaceID, principals[0])
	if err != nil {
		return threadView{}, retry(err)
	}
	mine, err := session.Service.Foundry.GetMyFoundryAccess(session.Ctx, &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: turn.WorkspaceID})
	if err != nil {
		return threadView{}, retry(err)
	}
	view := threadView{targets: targets}
	for _, item := range mine.GetSourceItems() {
		view.items = append(view.items, access.ItemRef{ConnectorID: item.GetConnectorId(), Item: item.GetItemKey()})
	}
	view.items = access.SortItems(view.items)
	shared := func(item access.ItemRef) bool { return slices.Contains(view.items, item) }
	switch {
	case thread.Granted == nil:
		return threadView{}, &Failure{Message: "This conversation began with the workspace's whole view, which your access doesn't give now: start a new one"}
	case !limit.Keeps(thread.CreatedAt), !access.NewGrants(view.targets).Holds(thread.Granted.Targets),
		slices.ContainsFunc(thread.Granted.Items, func(item access.ItemRef) bool { return !shared(item) }):
		return threadView{}, &Failure{Message: "This conversation holds what your access no longer lets you read: start a new one", Permanent: true}
	}
	if err := db.RecordFoundryAgentThreadGrants(ctx, turn.WorkspaceID, turn.ThreadID,
		&model.FoundryAgentThreadGrants{Targets: view.targets}); err != nil {
		return threadView{}, retry(err)
	}
	return view, nil
}

// reachAround runs call, a restricted member's or a bot's call of name with
// input, between two reads of their reach, grants and the items their
// sources share with them (threadReach), and records on the thread the items
// of what it read once it returned (callBefore.after).
func (t *turnRun) reachAround(ctx context.Context, name string, input json.RawMessage, call func() (output any, failed bool)) error {
	reach, err := turnReach(t.session, t.turn)
	if err != nil {
		return err
	}
	held, err := threadReach(ctx, t.r.DB, t.session, t.turn, reach)
	if err != nil {
		return err
	}
	loaded, err := holdingBefore(ctx, t.r.DB, t.turn.WorkspaceID, name, input)
	if err != nil {
		return err
	}
	output, failed := call()
	return callBefore{reach: reach, held: held, loaded: loaded}.after(ctx, t.r.DB, t.session, t.turn, name, input, output, failed)
}

// callBefore is what a restricted member's or a bot's tool call was read
// against before it ran, by the worker (reachAround) and a helper's server
// alike: their reach, what they held (threadReach), and what the load a
// graph read was about to read held (holdingBefore).
type callBefore struct {
	reach  Reach
	held   threadView
	loaded heldLoad
}

// after reads the reach, grants and items of the reader of a call that ran
// from c once it returned output (failed: none, only why), recorded on the
// thread (threadReach), and records the items of what it read (recordDrew).
// The API reads every call as they are at that moment, so a call during
// which they were made an owner or admin, or their grants changed, may have
// read what the thread doesn't hold: such a call makes the thread the whole
// view's and fails the turn for good, before its result reaches the model or
// the person. A channel shared with them, or no longer, during the call
// matters only to a call that drew on it (recordDrew).
func (c callBefore) after(ctx context.Context, db Store, session integration.Session, turn *model.FoundryAgentTurn, name string,
	input json.RawMessage, output any, failed bool) error {
	reach, err := turnReach(session, turn)
	if err != nil {
		return err
	}
	holds, err := threadReach(ctx, db, session, turn, reach)
	if err != nil {
		return err
	}
	if c.reach == reach && c.held.sameTargets(holds) {
		if failed {
			return nil
		}
		return recordDrew(ctx, db, turn, name, input, output, c.held, holds, c.loaded)
	}
	if err := db.RecordFoundryAgentThreadGrants(ctx, turn.WorkspaceID, turn.ThreadID, nil); err != nil {
		return accessRetry(err)
	}
	return &Failure{Message: "Your access changed while Founder was answering: start a new conversation", Permanent: true}
}

// turnRun is one attempt's state.
type turnRun struct {
	r    *Runner
	turn *model.FoundryAgentTurn
	// session is the turn's principal's, which every tool call runs as.
	session integration.Session
	// reach is the turn's, read this attempt.
	reach Reach
	// automation is an automation's turn's step, and uses its run's uses of
	// ontologies; both nil for a person's turn.
	automation *automationStep
	uses       *AutomationUses
	model      llm.Model
	pricer     llm.Pricer
	// maxOutput is the most one call may write: the pick's effort's room.
	maxOutput int
	client    *mcp.ClientSession
	offered   map[string]*mcp.Tool
	tools     []llm.Tool
	// fixedTokens is about what every call sends besides the transcript: the
	// system prompt and the tools' definitions.
	fixedTokens int
	// budget is about how much of the transcript a call sends: the
	// Assistant's cap, within the model's window where it has one.
	budget  int
	all     []entry
	started time.Time
	out     *Attempt
	// spend is the attempt's row of the ledger, which each model call's cost
	// is reported to.
	spend *allowance.Spend
	// asked is whether the turn asked its person (toolAskPerson), or Google
	// did (waitOnPerson), in this attempt or one before: it ends once that
	// call's result is committed.
	asked bool
	// slackSearch is the turn's toolSlackSearch, nil when it offers none.
	slackSearch *slackSearcher
	// mail is what the turn may do with its person's Gmail, and mailRead that
	// its thread read it before this attempt: what the model is told.
	mail     mailOffer
	mailRead bool
	// marked is that the thread read its person's Gmail, in this turn or one
	// before, or is about to: nothing but mailThreadTools runs.
	marked atomic.Bool
	// drafting is that the model wrote an email in this attempt, kept or
	// refused: it has the words before it from then on.
	drafting bool
	// taken is that this attempt took its person's answers to Google, and
	// ending that it began the write that ends the turn (onceTaken).
	taken, ending bool
}

// Run runs an attempt of turn:
//  1. read the thread, which may have read its person's Gmail: then the turn
//     runs on Helix's own provider only, with mailThreadTools alone;
//     resolve the workspace's provider and its ask model, which the turn runs
//     on, unless the setting's tool check found the Assistant can't;
//  2. open the turn's session, read its Reach (turnReach), record it on the
//     thread (threadReach), and serve its tools to the model through an
//     in-memory MCP client: a person's confirms as them, with Tools alone
//     (GranteeTools for a restricted member, whose turn only reads and asks;
//     an automation's fails for good); a Slack install's bot's is a grantee
//     session of its key, which proposes for an owner or admin (BotTools,
//     ReachBotWorkspace or ReachBotSources, as its scope says), and fails
//     for good with BotKeyRefused once its host
//     refuses the key;
//  3. read the thread's transcript, adding the turn's own message once;
//  4. once the workspace's AI allowance admits it, call the model and run
//     the tools it calls, committing each message and its events before the
//     next call, until it stops, or the turn reaches its steps, wall time or
//     budget. What each call spent is reported to the ledger as it ends, so
//     an attempt that is cancelled or dies is charged that.
//
// An attempt resumes what its turn's transcript committed: calls a stopped
// attempt left unanswered run again (an ask with the same client token, a
// prepare that finds its action). One that goes on from its person's answers
// to Google first makes those reads again (sendAnswered), and an attempt
// after it can't, so an error after them is for good (onceTaken). Its error is a *Failure, ErrLost, or
// another error to retry on.
func (r *Runner) Run(ctx context.Context, turn *model.FoundryAgentTurn) (*Attempt, error) {
	out := &Attempt{}
	// Whether the thread read mail decides what may run at all, so an attempt
	// that can't tell runs nothing.
	thread, err := r.DB.GetFoundryAgentThread(ctx, turn.WorkspaceID, turn.ThreadID)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return out, ErrLost
	case err != nil:
		return out, &Failure{Message: "The conversation couldn't be read; Helix will retry", Err: err}
	}
	out.MailRead = thread.MailRead != nil
	resolved, err := r.AI.Resolve(ctx, turn.WorkspaceID)
	if err != nil {
		c := ai.ResolveFailure(err)
		return out, &Failure{Message: c.Message, Permanent: c.Permanent, Err: err}
	}
	if out.MailRead && resolved.Source != ai.SourceHelix {
		// Every call sends the thread's earlier answers.
		return out, &Failure{Message: "This conversation read your Gmail, and the workspace now runs Founder on its own AI provider, which would be sent what it says: start a new chat.",
			Permanent: true, Err: errors.New("a thread that read mail runs on Helix's provider only")}
	}
	ask := resolved.Settings.Models.Ask
	if check := resolved.Report.Assistant; !check.Runs() {
		return out, &Failure{Message: checkFailure(check, resolved.Label(), ask.Name), Permanent: true, Err: fmt.Errorf("the setting's tool check: %s", check)}
	}
	bound, err := r.Models(resolved, r.Catalog, PickOf(turn))
	switch {
	case errors.Is(err, llm.ErrNotOffered):
		// The setting changed since the message was sent.
		return out, &Failure{Message: fmt.Sprintf("The workspace's AI setting no longer offers %s at the effort picked: pick another model and send again.",
			cmp.Or(turn.Model, ask.Name)), Permanent: true, Err: err}
	case err != nil:
		return out, &Failure{Message: "Founder can't call the workspace's model; an owner can check Settings › AI models.", Permanent: true, Err: err}
	}
	sink := &actionSink{db: r.DB, keys: r.Keys, turn: turn, workerID: r.WorkerID, maxPending: r.Cfg.MaxPendingActions, sessions: r.Sessions,
		proposalTTL: r.ProposalTTL}
	var step *automationStep
	if turn.Kind == model.FoundryAgentTurnAutomation {
		if step, err = r.automationStep(ctx, turn); err != nil {
			return out, err
		}
		sink.approved = step.allow
	}
	// A person's session confirms as them; a bot's, as a Slack install's
	// key, proposes for an owner or admin. Either's calls are attributed to
	// the turn's surface, or to its automation's run (TurnVia).
	var actor ports.Actor
	var confirm integration.ConfirmMode
	refused := "You no longer have access to this workspace."
	switch p := turn.Principal.(type) {
	case model.AgentPerson:
		actor, confirm = ports.Actor{Source: ports.SourceUser, UserID: p.UserID, WorkspaceID: turn.WorkspaceID}, integration.ConfirmByPerson{Sink: sink}
	case model.AgentBot:
		actor = ports.Actor{Source: ports.SourceGrantee, ServiceCredentialID: p.CredentialID, WorkspaceID: turn.WorkspaceID}
		confirm, refused = integration.ConfirmByAdmin{Sink: sink}, BotKeyRefused
	default:
		return out, &Failure{Message: "The turn belongs to no one Founder knows", Permanent: true, Err: fmt.Errorf("turn %s: principal %T", turn.ID, turn.Principal)}
	}
	session, err := r.Sessions.Session(ctx, TurnVia(turn).Attribute(actor), confirm)
	switch status.Code(err) {
	case codes.OK:
	case codes.PermissionDenied, codes.NotFound, codes.Unauthenticated:
		return out, &Failure{Message: refused, Permanent: true, Err: err}
	default:
		return out, &Failure{Message: "Your access to this workspace couldn't be read; Helix will retry", Err: err}
	}
	reach, err := turnReach(session, turn)
	if err != nil {
		return out, err
	}
	if step != nil && reach != ReachWorkspace {
		// Its owner is now a restricted member, who runs no automation.
		return out, &Failure{Message: "The agent's owner now reads only through source grants; an owner or admin can take it over", Permanent: true}
	}
	if _, err := threadReach(ctx, r.DB, session, turn, reach); err != nil {
		return out, err
	}
	// Before the tools register: the prepare tool reads what the sink allows.
	sink.reach = reach
	// A card is drawn as its person reads the workspace.
	sink.cards = SessionCards(r.DB, r.Databases, session, turn.WorkspaceID)
	// A question's wait (ForAgent's MaxQuestionWait) ends with the turn's wall time, on the clock
	// the wait reads: the in-process server never sees callTool's deadline.
	waits := *session.Service
	waits.WaitDeadline = time.Now().Add(time.Duration(r.Cfg.MaxWallSecs) * time.Second)
	waits.OnAsked = func(ctx context.Context, ontologyID, questionID string) {
		markAsked(ctx, r.DB, turn, ontologyID, questionID)
	}
	session.Service = &waits
	t := &turnRun{r: r, turn: turn, session: session, reach: reach, automation: step, model: bound.Model, pricer: bound.Pricer, maxOutput: bound.MaxOutput,
		started: r.Now(), out: out, asked: turn.Asked != nil, mailRead: out.MailRead}
	t.marked.Store(out.MailRead)
	defer func() { out.MailRead = t.marked.Load() }()
	t.mail = r.offeredMail(ctx, turn, thread, resolved.Source, &t.marked)
	reader, readsMail := t.mail.(*mailReader)
	out.MailDrafts = readsMail && reader.drafts != nil
	tools := reach.tools()
	if out.MailRead {
		tools = mailThreadTools
	} else {
		t.slackSearch = offeredSlackSearch(ctx, r.SlackSearch, r.DB, turn, thread)
	}
	if step != nil {
		t.uses = NewAutomationUses(r.DB, step.run, step.name, step.spec, r.MaxWorkflows)
	}
	var unregistered error
	client, offered, err := serve(session, tools, func(server *mcp.Server) {
		t.reportTool(server)
		asker{db: r.DB, session: session, turn: turn, workerID: r.WorkerID, reach: reach, marked: &t.marked}.register(server)
		if t.slackSearch != nil {
			t.slackSearch.register(server)
		}
		if readsMail {
			unregistered = reader.register(server)
		}
	})
	if err = cmp.Or(err, unregistered); err != nil {
		return out, &Failure{Message: "Founder's tools couldn't start; Helix will retry", Err: err}
	}
	defer func() { _ = client.Close() }()
	t.client, t.offered = client, offered
	stored, err := r.DB.ListFoundryAgentMessages(ctx, turn.ThreadID)
	if err != nil {
		return out, err
	}
	all, err := entries(stored)
	if err != nil {
		return out, &Failure{Message: "The thread's transcript can't be read", Permanent: true, Err: err}
	}
	t.all = asStored(all, turn.ID)
	opened := slices.ContainsFunc(all, func(e entry) bool { return e.turnID == turn.ID })
	answered, err := answeredMail(ctx, r.DB, turn)
	if err != nil {
		return out, err
	}
	t.goOnFrom(answered)
	if readsMail {
		reader.rounds = len(answered)
	}
	if t.tools, err = modelTools(offered); err != nil {
		return out, err
	}
	fixed := len(t.system())
	for _, tool := range t.tools {
		fixed += len(tool.Name) + len(tool.Description) + len(tool.InputSchema)
	}
	t.fixedTokens = fixed / 4
	t.budget = r.Cfg.ContextTokens
	if bound.Window > 0 {
		// Estimates count four bytes a token, which JSON beats: three
		// quarters of the window's room holds a transcript of three. A
		// server that loads the window cuts what passes it without a word.
		room := (bound.Window-t.maxOutput)*3/4 - t.fixedTokens
		if room < minContextTokens {
			return out, &Failure{Message: fmt.Sprintf("The model's context window, %d tokens, is too small for Founder. An owner can choose a larger one in Settings › AI models.", bound.Window),
				Permanent: true, Err: fmt.Errorf("window %d leaves %d tokens", bound.Window, room)}
		}
		t.budget = min(t.budget, room)
	}
	work := model.AIWorkFounder
	if turn.AutomationRunID != nil {
		work = model.AIWorkAgentStep
	}
	open, err := r.Meter.Open(ctx, allowance.Run{WorkspaceID: turn.WorkspaceID, SubjectID: turn.ID, Work: work,
		Payer: resolved.Source.Payer(), HoldMicros: turn.MaxUSDMicros})
	if err != nil {
		return out, &Failure{Message: "The workspace's AI allowance couldn't be read; Helix will retry", Err: err}
	}
	switch open := open.(type) {
	case allowance.UsedUp:
		if step != nil {
			// Its run waits with it, which is no failure of the agent's.
			return out, &Failure{Message: open.Words(allowance.ReaderMember), Uncounted: true, After: allowanceRetry}
		}
		reader := allowance.ReaderMember
		if !reach.wholeView() {
			reader = allowance.ReaderRestricted
		}
		return out, &Failure{Message: open.Words(reader), Permanent: true}
	case allowance.Held:
		return out, &Failure{Message: allowance.HeldWords, Uncounted: true}
	case allowance.Admitted:
		t.spend = open.Spend
	}
	defer func() { t.spend.Close(ctx, out.Spend.USDMicros) }()
	if err := t.event(ctx, Started{Model: cmp.Or(turn.Model, ask.Name), Attempt: turn.Attempts}); err != nil {
		return out, err
	}
	if len(answered) > 0 && !t.asked && !(opened && t.hasLastWords()) {
		if err := t.sendAnswered(ctx); err != nil {
			return out, t.onceTaken(err)
		}
	}
	if !opened {
		if err := t.open(ctx); err != nil {
			return out, t.onceTaken(err)
		}
	}
	if err := t.showDrafts(ctx); err != nil {
		return out, t.onceTaken(err)
	}
	return out, t.onceTaken(t.loop(ctx))
}

// serve puts the session's tools, and own's, on a server of their own,
// allowed alone (toolServer), and connects a client to it in memory. offered
// is what the client lists.
func serve(session integration.Session, allowed map[string]bool, own func(*mcp.Server)) (*mcp.ClientSession, map[string]*mcp.Tool, error) {
	server, offered, err := toolServer(session, own, allowed)
	if err != nil {
		return nil, nil, err
	}
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := server.Connect(session.Ctx, serverSide, nil); err != nil {
		return nil, nil, err
	}
	client, err := mcp.NewClient(&mcp.Implementation{Name: "helix-foundry-assistant", Version: PromptVersion}, nil).Connect(session.Ctx, clientSide, nil)
	if err != nil {
		return nil, nil, err
	}
	return client, offered, nil
}

// modelTools is offered as the model is shown it on every call of a turn:
// each tool's schema without use_case_run_id (withoutWorkflowRun), in one
// order, by name, so the cached prefix holds. EvalFirstRequest shows it the
// same.
func modelTools(offered map[string]*mcp.Tool) ([]llm.Tool, error) {
	var tools []llm.Tool
	for _, tool := range offered {
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return nil, err
		}
		tools = append(tools, llm.Tool{Name: tool.Name, Description: tool.Description, InputSchema: withoutWorkflowRun(schema)})
	}
	slices.SortFunc(tools, func(a, b llm.Tool) int { return strings.Compare(a.Name, b.Name) })
	return tools, nil
}

// toolServer is a server of the session's tools, and own's (nil for none),
// allowed alone (Tools, or GranteeTools), and those tools by name: every
// other tool the session registers is removed before anyone lists them.
func toolServer(session integration.Session, own func(*mcp.Server), allowed map[string]bool) (*mcp.Server, map[string]*mcp.Tool, error) {
	server := mcp.NewServer(&mcp.Implementation{Name: "helix-foundry-assistant", Version: PromptVersion}, nil)
	session.Service.AddTools(server, session.Identity)
	if session.HostTools != nil {
		session.HostTools(server)
	}
	if own != nil {
		own(server)
	}
	// Before anyone lists them: offered is what the model is shown.
	server.AddReceivingMiddleware(withoutCompact)
	// The SDK lists a server's tools only to a client: list them to one of
	// its own, in memory.
	serverSide, clientSide := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(session.Ctx, serverSide, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = serverSession.Close() }()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "helix-foundry-assistant", Version: PromptVersion}, nil).Connect(session.Ctx, clientSide, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = client.Close() }()
	listed, err := client.ListTools(session.Ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	var outside []string
	offered := map[string]*mcp.Tool{}
	for _, tool := range listed.Tools {
		if allowed[tool.Name] {
			offered[tool.Name] = tool
		} else {
			outside = append(outside, tool.Name)
		}
	}
	server.RemoveTools(outside...)
	return server, offered, nil
}

// open adds the turn's own message to the transcript: the person's text with
// the page they were on, checked against the workspace, their answers, or
// how their click on an action ended.
func (t *turnRun) open(ctx context.Context) error {
	text, err := openingText(ctx, t.r.DB, t.turn)
	if err != nil {
		return err
	}
	opening := llm.Message{Role: llm.User, Content: []llm.Block{llm.Text{Text: text}}}
	return t.commit(ctx, opening, opening)
}

// openingText is what a turn opens its model's part of the transcript with:
// the person's text with the page they were on, checked against the
// workspace, their answers to the questions the turn before asked, or how
// their click on an action ended.
func openingText(ctx context.Context, db Store, turn *model.FoundryAgentTurn) (string, error) {
	switch turn.Kind {
	case model.FoundryAgentTurnMessage:
		return messageText(turn.Input, page(ctx, db, turn)), nil
	case model.FoundryAgentTurnAutomation:
		// The step's instruction, with what fired the run, as the
		// foundry-automation-worker wrote it.
		return turn.Input, nil
	case model.FoundryAgentTurnAnswers:
		asking, err := db.GetFoundryAgentTurn(ctx, turn.WorkspaceID, turn.Input)
		if err == nil && asking.Asked == nil {
			err = errors.New("the turn answered asked nothing")
		}
		if err != nil {
			return "", &Failure{Message: "The questions these answers answer can't be read", Permanent: true, Err: err}
		}
		if asking.Asked.Gmail {
			return mailAnswered, nil
		}
		return answersText(asking.Asked, turn.Answers), nil
	case model.FoundryAgentTurnActionResult:
		a, err := db.GetFoundryAgentAction(ctx, turn.WorkspaceID, turn.Input)
		if err != nil {
			return "", &Failure{Message: "The action this turn goes on from can't be read", Permanent: true, Err: err}
		}
		_, proposal := a.Principal.(model.AgentBot)
		return actionResultText(ActionResult{ActionID: a.ID, Operation: a.Operation, Status: string(a.Status), Result: a.Result, Error: deref(a.Error)},
			proposal), nil
	}
	return "", &Failure{Message: "The turn is of no kind Founder runs", Permanent: true, Err: fmt.Errorf("kind %q", turn.Kind)}
}

// page is the turn's page context as the model is told it: each id the
// workspace's, with the ontology's and the dashboard's names, and the
// person's time zone when it is one; nil when it names nothing that is.
func page(ctx context.Context, db Reads, turn *model.FoundryAgentTurn) *shownPage {
	var p PageContext
	if len(turn.PageContext) == 0 || json.Unmarshal(turn.PageContext, &p) != nil {
		return nil
	}
	var out shownPage
	if p.OntologyID != "" {
		if o, err := db.GetFoundryOntology(ctx, turn.WorkspaceID, p.OntologyID); err == nil && o.DeletedAt == nil {
			out.OntologyID, out.OntologyName = o.ID, o.Name
			if p.LoadID != "" {
				if l, err := db.GetFoundryLoad(ctx, o.ID, p.LoadID); err == nil && l.Status != model.FoundryLoadDeleted {
					out.LoadID = l.ID
				}
			}
			out.Review = reviewOf(ctx, db, o, p.ReviewCardID)
		}
	}
	if p.DashboardID != "" {
		if d, err := db.GetFoundryDashboard(ctx, turn.WorkspaceID, p.DashboardID); err == nil {
			out.DashboardID, out.DashboardName = d.ID, d.Name
		}
	}
	out.CreatingAutomation = p.NewAutomation
	if _, err := automation.Zone(p.TimeZone); err == nil {
		out.TimeZone = p.TimeZone
	}
	if out == (shownPage{}) {
		return nil
	}
	return &out
}

// reviewOf is the review card cardID of o's current load, as the model is
// told it; nil when it names none that load's index holds. Its review key is
// graph data the model reads as it is, so a card is kept only when the key
// is one the engine writes (a SHA-256 in lowercase hexadecimal).
func reviewOf(ctx context.Context, db Reads, o *model.FoundryOntology, cardID string) *shownReview {
	raw, err := hex.DecodeString(cardID)
	var id reviewcards.ID
	if cardID == "" || err != nil || len(raw) != len(id) || o.CurrentLoadID == nil {
		return nil
	}
	copy(id[:], raw)
	card, open, err := db.GetFoundryReviewCard(ctx, *o.CurrentLoadID, id)
	if err != nil || !reviewKeyPattern.MatchString(card.ReviewKey) {
		return nil
	}
	return &shownReview{CardID: cardID, ReviewKey: card.ReviewKey, Kind: string(card.Kind), DocumentID: card.DocID, Open: open}
}

// reviewKeyPattern is a review key as the engine writes it.
var reviewKeyPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// loop calls the model and runs its calls until the turn ends.
func (t *turnRun) loop(ctx context.Context) error {
	for {
		if last := t.all[len(t.all)-1]; last.turnID == t.turn.ID && last.msg.Role == llm.Assistant {
			uses := toolUses(last.msg)
			switch {
			case slices.Equal(last.msg.Content, []llm.Block{llm.Text{Text: Declined}}):
				return t.finish(ctx, StopRefused)
			case len(uses) > 0:
				if err := t.runTools(ctx, uses); err != nil {
					return err
				}
				continue
			case !saysNothing(last.msg) || t.reported():
				// A stopped attempt committed the model's last word: the turn is done.
				return t.finish(ctx, StopAnswered)
			}
			// An older worker kept a reply that says nothing, then stopped.
			if err := t.askAgain(ctx, false); err != nil {
				return err
			}
		}
		if t.asked {
			// The person answers next: no call until then.
			return t.finish(ctx, StopAsked)
		}
		if t.drafted() {
			// The person's card is the answer: the model says nothing over it.
			return t.finish(ctx, StopDrafted)
		}
		messages := prompt(t.all, t.turn.ID, t.budget)
		in := t.fixedTokens
		for _, m := range messages {
			in += estTokens(m)
		}
		spent := t.turn.Spend.USDMicros + t.out.Spend.USDMicros
		// A call may write what the turn can still pay for, up to its
		// effort's room, so the cap holds every call whole: a high effort
		// near the cap thinks less rather than not running. A call whose
		// input alone the turn can't pay for, or below a default call's
		// room, stops the turn, as it always has; whatever the output's
		// price, so a model at an owner's rates that charge input only
		// still stops at the cap.
		left := t.turn.MaxUSDMicros - spent - t.pricer.Micros(llm.Usage{In: int64(in)})
		room := t.maxOutput
		if left >= 0 && t.pricer.Output > 0 {
			room = int(min(uint64(room), uint64(left)*1000/t.pricer.Output))
		}
		switch {
		case in-t.fixedTokens > t.budget:
			// The turn running is never left out, so it alone may pass the
			// budget: a call now would be cut, or refused, by the model's window.
			return t.finish(ctx, StopContext)
		case t.turn.Steps+t.out.Steps >= t.r.Cfg.MaxSteps:
			return t.finish(ctx, StopSteps)
		case t.outOfTime():
			return t.finish(ctx, StopWallTime)
		case left < 0 || room < min(t.maxOutput, llm.EffortDefault.MaxOutput()):
			return t.finish(ctx, StopBudget)
		}
		answer, stop, dropped, streamed, err := t.call(ctx, messages, room)
		if err != nil {
			return err
		}
		if stop == StopRefused {
			return t.refused(ctx, streamed)
		}
		drafts := func(u llm.ToolUse) bool { return u.Name == toolMailDraft }
		t.drafting = t.drafting || slices.ContainsFunc(toolUses(answer), drafts) || slices.ContainsFunc(dropped, drafts)
		empty := saysNothing(answer)
		if !empty {
			answer = t.named(answer)
			t.ending = len(toolUses(answer)) == 0
			if err := t.commit(ctx, t.kept(answer), answer); err != nil {
				return err
			}
		}
		if err := t.said(ctx, answer, streamed); err != nil {
			return err
		}
		for _, use := range dropped {
			why := NotRunInput
			if stop == StopMaxTokens {
				why = NotRunLength
			}
			if err := t.notRun(ctx, use, why); err != nil {
				return err
			}
		}
		if empty && stop == StopAnswered && !t.reported() {
			if err := t.askAgain(ctx, len(dropped) > 0); err != nil {
				return err
			}
			continue
		}
		if stop != StopAnswered || len(toolUses(answer)) == 0 {
			return t.finish(ctx, stop)
		}
	}
}

// askAgain asks the model to speak after a reply that says nothing, or holds
// but a call that can't be read (unread), once: a second such reply in a row
// fails the turn, saying so. The asking is kept in the transcript, so an
// attempt after this one's worker stopped counts it.
func (t *turnRun) askAgain(ctx context.Context, unread bool) error {
	said, note, failed := saidNothing, sayMore, "The model replied twice without saying anything."
	if unread {
		said, note, failed = saidUnread, callAgain, "The model replied twice without saying anything: its tool call couldn't be read."
	}
	if last := t.all[len(t.all)-1]; last.turnID == t.turn.ID && last.msg.Role == llm.User &&
		(slices.Equal(last.msg.Content, []llm.Block{llm.Text{Text: sayMore}}) || slices.Equal(last.msg.Content, []llm.Block{llm.Text{Text: callAgain}})) {
		return &Failure{Message: failed + " Ask again, or choose another model.", Permanent: true}
	}
	ask := llm.Message{Role: llm.User, Content: []llm.Block{llm.Text{Text: note}}}
	// One write, so an attempt that resumes never reads the mark as the
	// turn's last word, and a mark, since some servers want replies between
	// the person's messages.
	mark := llm.Message{Role: llm.Assistant, Content: []llm.Block{llm.Text{Text: said}}}
	return t.commit(ctx, mark, mark, ask)
}

// reported says an automation's turn has given its report, which is its
// answer: it owes no words after it.
func (t *turnRun) reported() bool {
	if t.automation == nil {
		return false
	}
	reports := map[string]bool{}
	for _, e := range t.all {
		if e.turnID != t.turn.ID {
			continue
		}
		for _, b := range e.msg.Content {
			switch b := b.(type) {
			case llm.ToolUse:
				reports[b.ID] = b.Name == toolReport
			case llm.ToolResult:
				if reports[b.ToolUseID] && !b.IsError {
					return true
				}
			}
		}
	}
	return false
}

// outOfTime reports an attempt past the turn's wall time.
func (t *turnRun) outOfTime() bool {
	return t.r.Now().Sub(t.started) >= time.Duration(t.r.Cfg.MaxWallSecs)*time.Second
}

// step is the number of the turn's model call running, or last run.
func (t *turnRun) step() int { return t.turn.Steps + t.out.Steps }

// call makes one model call, adding what it used to the attempt. A tool call
// that isn't JSON, or that a reply cut off at its output's limit was writing,
// is left out of the answer, and returned as dropped: it never runs. The text
// the model writes is shown as it comes, every liveTextEvery, as TextDelta
// events of the call's step; streamed reports whether any were. It writes at
// most room tokens.
func (t *turnRun) call(ctx context.Context, messages []llm.Message, room int) (llm.Message, StopReason, []llm.ToolUse, bool, error) {
	answer := llm.Message{Role: llm.Assistant}
	stop := StopAnswered
	var dropped []llm.ToolUse
	streamed := false
	t.out.Steps++
	var live strings.Builder
	shown := t.r.Now()
	for chunk, err := range t.model.Stream(ctx, llm.Request{System: t.system(), Messages: messages, Tools: t.tools, MaxOutput: room}) {
		if err != nil {
			var refused *llm.Error
			if errors.As(err, &refused) && !refused.Retryable() {
				message := "The model provider refused Founder's call"
				if refused.Kind == llm.ErrAuth {
					message = "The model provider refused the workspace's key. An owner can check it in Settings › AI models."
				}
				return answer, "", nil, streamed, &Failure{Message: message, Permanent: true, Err: err}
			}
			return answer, "", nil, streamed, &Failure{Message: "The model provider is unavailable; Helix will retry", Err: err}
		}
		switch c := chunk.(type) {
		case llm.TextDelta:
			live.WriteString(c.Text)
			if now := t.r.Now(); now.Sub(shown) >= liveTextEvery {
				// Live text is for show: a write that failed keeps its text
				// for the next, and the call streams on, since the step's text
				// event replaces it. Only a lost lease ends the call.
				shown, streamed = now, true
				switch err := t.event(ctx, TextDelta{Step: t.step(), Text: live.String()}); {
				case errors.Is(err, ErrLost):
					return answer, "", nil, streamed, err
				case err != nil:
					if t.marked.Load() || t.out.MailDrafts {
						// The database may quote the text it refused.
						err = LogError(err)
					}
					log.From(ctx).Warn("the Assistant's live text couldn't be written; it streams on", "turn", t.turn.ID, "err", err)
				default:
					live.Reset()
				}
			}
		case llm.Text:
			answer.Content = append(answer.Content, c)
		case llm.ToolUse:
			if json.Valid(c.Input) {
				answer.Content = append(answer.Content, c)
			} else {
				dropped = append(dropped, c)
			}
		case llm.Reasoning:
			answer.Content = append(answer.Content, c)
		case llm.Usage:
			t.out.Spend.USDMicros += t.pricer.Micros(c)
			t.out.Spend.InputTokens += c.In + c.CacheRead + c.CacheWrite
			t.out.Spend.OutputTokens += c.Out
			t.spend.Record(ctx, t.out.Spend.USDMicros)
		case llm.Stop:
			switch c.Reason {
			case llm.StopMaxTokens:
				stop = StopMaxTokens
			case llm.StopRefusal:
				stop, t.out.Refusal = StopRefused, c.Refusal
			case llm.StopContext:
				stop = StopContext
			}
		}
	}
	if stop == StopMaxTokens {
		// The turn ends here, so no call of this reply would run.
		answer.Content = slices.DeleteFunc(answer.Content, func(b llm.Block) bool {
			use, ok := b.(llm.ToolUse)
			if ok {
				dropped = append(dropped, use)
			}
			return ok
		})
	}
	return answer, stop, dropped, streamed, nil
}

// refused ends the turn on a reply the model declined to finish. Nothing of
// that reply is kept or run: it broke off, maybe within a call's input or its
// thinking, and its providers say to discard it. The turn's last word is
// Foundry's own (Declined), which replaces what of the reply was shown live.
func (t *turnRun) refused(ctx context.Context, streamed bool) error {
	log.From(ctx).Warn("the model declined a call of the turn", "turn", t.turn.ID, "step", t.step(), "category", cmp.Or(string(t.out.Refusal), "none given"))
	word := llm.Message{Role: llm.Assistant, Content: []llm.Block{llm.Text{Text: Declined}}}
	if err := t.commit(ctx, word, word); err != nil {
		return err
	}
	if err := t.said(ctx, word, streamed); err != nil {
		return err
	}
	return t.finish(ctx, StopRefused)
}

// said shows the person the text of the step's answer, as it is final, and
// drops the TextDelta events of the step it supersedes; the transcript holds
// the answer either way.
func (t *turnRun) said(ctx context.Context, answer llm.Message, streamed bool) error {
	var events []json.RawMessage
	for _, b := range answer.Content {
		if said, ok := b.(llm.Text); ok && strings.TrimSpace(said.Text) != "" {
			raw, err := MarshalEvent(Said{Step: t.step(), Text: said.Text})
			if err != nil {
				return err
			}
			events = append(events, raw)
		}
	}
	if !streamed && len(events) == 0 {
		return nil
	}
	err := t.r.DB.FinishFoundryAgentText(ctx, t.turn.ID, t.r.WorkerID, t.step(), events)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return ErrLost
	}
	return err
}

// checkFailure words a setting's failed tool check for the person: the
// model, and what an owner can do.
func checkFailure(check ai.AssistantCheck, provider, model string) string {
	switch check {
	case ai.AssistantAuth:
		return provider + " refused the workspace's key for Founder. An owner can check it in Settings › AI models."
	case ai.AssistantNoToolCall:
		return "The workspace's model, " + model + ", doesn't call tools, which Founder needs. An owner can choose another in Settings › AI models."
	default:
		return provider + " refused Founder's calls to " + model + ". An owner can choose another model in Settings › AI models."
	}
}

// runTools runs the model's calls, in order, and commits their results as one
// message. A tool the model wasn't offered isn't called, nor are the calls
// past maxCallsPerReply, an ask past maxAsksPerTurn, a Slack search past
// maxSlackSearchesPerTurn, a prepare, an email draft or an Analyst question once the turn
// searched Slack (each keeps what the model wrote where others read it), anything
// once the turn's wall time is up, or anything but toolAskPerson once the
// turn asked its person (a second ask is the tool's to refuse): each is
// answered with why. So is every tool but mailThreadTools once the thread read
// its person's Gmail, and a search or read of it past its limit. A Slack
// search's result and a Gmail read's are the model's for this attempt alone:
// the transcript keeps its summary (SlackSearchSummary, MailSearchSummary,
// MailThreadSummary) in its place, or, of a read that had no approval,
// mailUnapproved. A read Google asks the person about first
// is answered with mailAsked, once every other call of the reply ran, and the
// turn then waits on them (waitOnPerson).
func (t *turnRun) runTools(ctx context.Context, uses []llm.ToolUse) error {
	// What the turn asked and searched before this reply, in this attempt or
	// one before: a search that returned counts as searched.
	asked, searches, searched := 0, 0, false
	mailCalls := map[string]int{}
	var searchIDs []string
	for _, e := range t.all[:len(t.all)-1] {
		if e.turnID != t.turn.ID {
			continue
		}
		for _, b := range e.msg.Content {
			switch b := b.(type) {
			case llm.ToolUse:
				switch b.Name {
				case toolAsk:
					asked++
				case toolSlackSearch:
					searches++
					searchIDs = append(searchIDs, b.ID)
				case toolMailSearch, toolMailRead:
					mailCalls[b.Name]++
				}
			case llm.ToolResult:
				searched = searched || !b.IsError && slices.Contains(searchIDs, b.ToolUseID)
			}
		}
	}
	results := make([]llm.Block, 0, len(uses))
	kept := make([]llm.Block, 0, len(uses))
	var asks []MailAsk
	for i, use := range uses {
		// Why it isn't run, for the person, and for the model.
		var why NotRunReason
		var told string
		switch {
		case i >= maxCallsPerReply:
			why, told = NotRunCalls, fmt.Sprintf("Not run: at most %d tool calls of one reply run. Call it again if you still need it.", maxCallsPerReply)
		case t.outOfTime():
			why, told = NotRunTime, "Not run: the turn ran out of time. Tell the person what you found so far."
		case t.marked.Load() && !mailThreadTools[use.Name]:
			why, told = NotRunMailRead, "Not run: this conversation read the person's email, so it uses nothing but their mail, for good. "+
				"Answer with what you found, and tell the person to ask for anything else in a new chat."
		case use.Name == toolMailSearch && mailCalls[toolMailSearch] >= maxMailSearchesPerTurn:
			why, told = NotRunMailCalls, fmt.Sprintf("Not run: a turn searches Gmail at most %d times. Answer with what you found.", maxMailSearchesPerTurn)
		case use.Name == toolMailRead && mailCalls[toolMailRead] >= maxMailReadsPerTurn:
			why, told = NotRunMailCalls, fmt.Sprintf("Not run: a turn reads at most %d email threads. Answer with what you found.", maxMailReadsPerTurn)
		case use.Name == toolAsk && asked >= maxAsksPerTurn:
			why, told = NotRunAsks, fmt.Sprintf("Not run: a turn asks at most %d questions. Answer with what you have, or let the person ask again.", maxAsksPerTurn)
		case t.asked && use.Name != toolAskPerson:
			why, told = NotRunAsked, "Not run: you asked the person, which ends your turn. Their answers come as the next message."
		case len(asks) > 0 && use.Name == toolAskPerson:
			why, told = NotRunApproval, "Not run: Google is asking the person about a read first. Ask them once you have what it gives, if you still need to."
		case use.Name == toolSlackSearch && searches >= maxSlackSearchesPerTurn:
			why, told = NotRunSearches, fmt.Sprintf("Not run: a turn searches Slack at most %d times. Answer with what you found.", maxSlackSearchesPerTurn)
		case use.Name == toolPrepare && searched:
			why, told = NotRunSearched, "Not run: this turn searched Slack, and nothing may keep what Slack returned, so it prepares nothing. "+
				"Answer the person, and tell them to ask for the change in a new message."
		case use.Name == toolMailDraft && searched:
			why, told = NotRunSearched, "Not run: this turn searched Slack, and nothing may keep what Slack returned, so it drafts no email. "+
				"Answer the person, and tell them to ask for the email in a new message."
		case use.Name == toolAsk && searched:
			why, told = NotRunSearched, "Not run: this turn searched Slack, and the workspace reads Analyst questions, so it asks the Analyst nothing. "+
				"Answer with what you found, and tell the person to ask about the data in a new message."
		}
		switch use.Name {
		case toolAsk:
			asked++
		case toolSlackSearch:
			searches++
		case toolMailSearch, toolMailRead:
			mailCalls[use.Name]++
		}
		if why != "" {
			if err := t.notRun(ctx, use, why); err != nil {
				return err
			}
			refusal := llm.ToolResult{ToolUseID: use.ID, Content: told, IsError: true}
			results, kept = append(results, refusal), append(kept, refusal)
			continue
		}
		ran, err := t.run(ctx, use, &mailCall{})
		if err != nil {
			return err
		}
		failed := ran.result.IsError
		if ran.asks != nil {
			asks = append(asks, *ran.asks)
		}
		t.asked = t.asked || use.Name == toolAskPerson && !failed
		results, kept = append(results, ran.result), append(kept, ran.result)
		if ran.unapproved {
			kept[len(kept)-1] = llm.ToolResult{ToolUseID: use.ID, Content: mailUnapproved, IsError: true}
		}
		if use.Name == toolSlackSearch && !failed {
			// Its structured output is its summary, which the event holds too.
			summary, err := json.Marshal(ran.output)
			if err != nil {
				return err
			}
			kept[len(kept)-1] = llm.ToolResult{ToolUseID: use.ID, Content: slackResultsNotKept + "\n" + string(summary)}
			searched = true
		}
		if (use.Name == toolMailSearch || use.Name == toolMailRead) && !failed && ran.asks == nil {
			summary, err := json.Marshal(ran.output)
			if err != nil {
				return err
			}
			kept[len(kept)-1] = llm.ToolResult{ToolUseID: use.ID, Content: mailNotKept + "\n" + string(summary)}
		}
	}
	if len(asks) > 0 {
		return t.waitOnPerson(ctx, asks, llm.Message{Role: llm.User, Content: kept})
	}
	return t.commit(ctx, llm.Message{Role: llm.User, Content: kept}, llm.Message{Role: llm.User, Content: results})
}

// ranCall is what became of a call that ran: its result, as the model reads
// it, its structured output, what Google asks the person before it answers
// it, nil for nothing: its result is then mailAsked; and whether it is a read
// that had no approval (mailCall.unread).
type ranCall struct {
	result     llm.ToolResult
	output     any
	asks       *MailAsk
	unapproved bool
}

// run runs one of the model's calls, a read of Gmail as mail, and shows it
// and what it returned.
func (t *turnRun) run(ctx context.Context, use llm.ToolUse, mail *mailCall) (ranCall, error) {
	tool := t.offered[use.Name]
	input := use.Input
	if use.Name == toolMailDraft {
		input = keptDraftInput(input)
	}
	if err := t.event(ctx, ToolCalled{ToolUseID: use.ID, Name: use.Name, Title: t.title(use.Name), Input: input}); err != nil {
		return ranCall{}, err
	}
	google, reads := map[string]string{toolMailSearch: mailGoogleSearch, toolMailRead: mailGoogleThread}[use.Name]
	if reader, ok := t.mail.(*mailReader); ok && reads {
		reader.call.Store(mail)
	}
	var content string
	var output any
	var failed bool
	if !t.reach.wholeView() && tool != nil {
		if err := t.reachAround(ctx, use.Name, use.Input, func() (any, bool) {
			content, output, failed = t.callTool(ctx, use, true)
			return output, failed
		}); err != nil {
			return ranCall{}, err
		}
	} else {
		content, output, failed = t.callTool(ctx, use, tool != nil)
	}
	if question := mail.asked.Load(); question != nil {
		return ranCall{result: llm.ToolResult{ToolUseID: use.ID, Content: mailAsked}, asks: &MailAsk{ID: use.ID, Tool: google, Question: *question}},
			t.event(ctx, ToolReturned{ToolUseID: use.ID, Name: use.Name, IsError: true, NotRun: NotRunApproval})
	}
	if mail.unapproved.Load() {
		return ranCall{result: llm.ToolResult{ToolUseID: use.ID, Content: content, IsError: true}, unapproved: true},
			t.event(ctx, ToolReturned{ToolUseID: use.ID, Name: use.Name, IsError: true, NotRun: NotRunUnapproved})
	}
	shown := ToolReturned{ToolUseID: use.ID, Name: use.Name, IsError: failed}
	if failed {
		shown.Error = content
	} else {
		if raw, err := json.Marshal(output); err == nil && len(raw) <= maxResultBytes {
			shown.Output = json.RawMessage(raw)
		} else {
			shown.Truncated = true
		}
		shown.Question = questionOf(use.Name, use.Input, output)
	}
	return ranCall{result: llm.ToolResult{ToolUseID: use.ID, Content: content, IsError: failed}, output: output}, t.event(ctx, shown)
}

// title is a tool's name for people: its title, else its name.
func (t *turnRun) title(name string) string {
	if tool := t.offered[name]; tool != nil {
		return cmp.Or(tool.Title, name)
	}
	return name
}

// notRun shows the person a call the model wrote that a limit kept from
// running, and why: the model is told the same.
func (t *turnRun) notRun(ctx context.Context, use llm.ToolUse, why NotRunReason) error {
	input := use.Input
	switch {
	case use.Name == toolMailDraft:
		input = keptDraftInput(input)
	case !json.Valid(input):
		// Shown as text, so the event stays JSON.
		input, _ = json.Marshal(string(input))
	}
	if err := t.event(ctx, ToolCalled{ToolUseID: use.ID, Name: use.Name, Title: t.title(use.Name), Input: input}); err != nil {
		return err
	}
	return t.event(ctx, ToolReturned{ToolUseID: use.ID, Name: use.Name, IsError: true, NotRun: why})
}

// callTool runs one call within toolTimeout (a question's, within its wait): what the model reads of its
// result (cut at maxResultBytes), its structured output, and whether it failed.
func (t *turnRun) callTool(ctx context.Context, use llm.ToolUse, offered bool) (string, any, bool) {
	if !offered {
		return "No tool named " + use.Name + " is available to you.", nil, true
	}
	input := use.Input
	if use.Name == toolAsk {
		forced, err := withAskClientToken(input, t.turn.ID, use.ID)
		if err != nil {
			return "The input isn't a JSON object.", nil, true
		}
		input = forced
	}
	var args map[string]any
	if err := json.Unmarshal(input, &args); err != nil || args == nil {
		return "The input isn't a JSON object.", nil, true
	}
	// Only Foundry names the workflow run a call is recorded under: an
	// automation's for its turns, none for a person's.
	if t.uses == nil {
		delete(args, workflowRunField)
	} else if err := t.uses.Called(ctx, use.Name, args); err != nil {
		log.From(ctx).Warn("automation workflows: a use of an ontology went unrecorded", "turn", t.turn.ID, "tool", use.Name, "err", err)
	}
	timeout := toolTimeout
	if use.Name == toolAsk || use.Name == toolGetQuestion {
		// The server's wait ends waitDeadlineMargin before WaitDeadline: a call
		// cut before it answers would lose a running question's ID.
		timeout = max(toolTimeout, time.Until(t.session.Service.WaitDeadline)+waitSlack)
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := t.client.CallTool(callCtx, &mcp.CallToolParams{Name: use.Name, Arguments: args})
	if err != nil {
		return "The tool call failed: " + err.Error(), nil, true
	}
	var texts []string
	for _, c := range result.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, text.Text)
		}
	}
	return cut(strings.Join(texts, "\n")), result.StructuredContent, result.IsError
}

// cut is text at most maxResultBytes long, on a rune boundary, saying so when cut.
func cut(text string) string {
	if len(text) <= maxResultBytes {
		return text
	}
	end := maxResultBytes
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "\n[Cut at 16 KiB: ask for less, or narrower.]"
}

// commit adds a message to the transcript, under the turn's lease: kept is
// what the store keeps, and live what the rest of the attempt sends, the
// same but for what a Slack search or a Gmail read returned, and the
// reasoning after a read, which only live holds (runTools, loop).
// more follow it in the same write, kept and sent as they are.
func (t *turnRun) commit(ctx context.Context, kept, live llm.Message, more ...llm.Message) error {
	rows, err := t.rows(append([]llm.Message{kept}, more...)...)
	if err != nil {
		return err
	}
	err = t.r.DB.AppendFoundryAgentMessages(ctx, t.turn.ID, t.r.WorkerID, rows, keepMessages)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return ErrLost
	}
	if err != nil {
		return err
	}
	t.all = append(t.all, entry{turnID: t.turn.ID, msg: live})
	for _, m := range more {
		t.all = append(t.all, entry{turnID: t.turn.ID, msg: m})
	}
	return nil
}

// rows are messages of the turn's, as the transcript stores them.
func (t *turnRun) rows(messages ...llm.Message) ([]model.FoundryAgentMessage, error) {
	rows := make([]model.FoundryAgentMessage, 0, len(messages))
	for _, m := range messages {
		content, err := llm.MarshalBlocks(m.Content)
		if err != nil {
			return nil, err
		}
		rows = append(rows, model.FoundryAgentMessage{TurnID: t.turn.ID, Role: model.FoundryAgentRole(m.Role), Content: content, EstTokens: estTokens(m)})
	}
	return rows, nil
}

// event shows the person e, under the turn's lease.
func (t *turnRun) event(ctx context.Context, e Event) error {
	raw, err := MarshalEvent(e)
	if err != nil {
		return err
	}
	err = t.r.DB.AppendFoundryAgentEvents(ctx, t.turn.ID, t.r.WorkerID, []json.RawMessage{raw})
	if errors.Is(err, foundrystore.ErrNotFound) {
		return ErrLost
	}
	return err
}

// finish ends the turn with why, for the person.
func (t *turnRun) finish(ctx context.Context, why StopReason) error {
	t.out.Stop = why
	return t.event(ctx, Finished{Status: string(model.FoundryAgentTurnDone), Reason: why})
}

// Title is a thread's title from its first message: its first line, cut.
func Title(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.TrimSpace(line)
	if utf8.RuneCountInString(line) <= maxTitleChars {
		return line
	}
	runes := []rune(line)
	return strings.TrimSpace(string(runes[:maxTitleChars-1])) + "…"
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
