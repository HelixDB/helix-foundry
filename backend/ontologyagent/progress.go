package ontologyagent

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	// MaxContinues is how many times a generation continues turns that
	// stopped short of a finished draft before it stores what it has.
	MaxContinues = 2
	// ProgressEvery is how often a running turn's progress is written.
	ProgressEvery = 5 * time.Second
	// modelContinueWait is how long a continue after a model failure that
	// passes with time waits, for a rate limit to lift.
	modelContinueWait = time.Minute
	// softCap is the share of a cap at which the agent tells the model to
	// wrap up (the engine's driver::SOFT_CAP), and wrapUpSteps the model
	// calls left at which it does whatever else (harness WRAP_UP_STEPS).
	softCap     = 0.8
	wrapUpSteps = 4
)

// The agent's warnings that say why a turn ended budget_exhausted short of
// its caps (the engine's harness writes them): a conversation past the
// model's context, whether the provider refused the prompt or the model
// filled its window, both ending with contextWarning; a draft the model left
// without finish that doesn't account for every source, ending with
// unfinishedWarning; rule evidence still pending, starting with
// pendingWarning.
const (
	contextWarning    = "`continue` resumes in a fresh one"
	unfinishedWarning = "the turn is not done, `continue` resumes it"
	pendingWarning    = "Rule or constraint evidence is still pending"
)

// The agent's warnings for a model call its budget counts as a step though
// no usage event follows it, by their start (the engine's driver writes
// them): a failed attempt, which it counts when the provider billed it, and
// the call the wall-time cap cut.
const (
	failedCallWarning = "the model call failed"
	wallCutWarning    = "the wall-time cap passed during a model call"
)

// FailedCall is a model call the agent warned failed: the contract's class
// of the failure and, when the provider answered, its HTTP status (0
// otherwise). The warning carries the provider's codes, never what it
// wrote; FailedCall keeps less still, so wording it says nothing a
// provider sent but a status.
type FailedCall struct {
	Failure    ModelFailure
	HTTPStatus int
}

// failedCallText reads the agent's warning of a failed call (the engine's
// driver writes it): "the model call failed: <failure> (<codes>)", its codes
// starting "HTTP <status>" when the provider answered.
var failedCallText = regexp.MustCompile(`^` + failedCallWarning + `: ([a-z_]+)(?: \(HTTP ([1-5][0-9]{2})\b)?`)

// parseFailedCall reads a warning's text as a failed call; false for any
// other warning, or a failure the contract doesn't name.
func parseFailedCall(text string) (FailedCall, bool) {
	m := failedCallText.FindStringSubmatch(text)
	if m == nil || !slices.Contains(ModelFailures, ModelFailure(m[1])) {
		return FailedCall{}, false
	}
	status, _ := strconv.Atoi(m[2]) // "" (no status) is 0
	return FailedCall{Failure: ModelFailure(m[1]), HTTPStatus: status}, true
}

// toolPhases are the phases the agent's tools stand for. A tool this table
// doesn't know leaves the phase as it was.
var toolPhases = map[string]model.OntologyGenerationPhase{
	"list_sources": model.GenerationReading, "describe": model.GenerationReading, "sample_rows": model.GenerationReading,
	"profile_columns": model.GenerationReading, "read_text": model.GenerationReading, "search_text": model.GenerationReading,
	"check_key": model.GenerationCheckingKeys, "check_join": model.GenerationCheckingKeys,
	"get_draft": model.GenerationWriting, "put_items": model.GenerationWriting, "remove_items": model.GenerationWriting,
	"dry_run": model.GenerationDryRun, "preview_extraction": model.GenerationPreviewing, "evaluate": model.GenerationEvaluating,
	"check_draft": model.GenerationChecking, "finish": model.GenerationFinishing, "ask_user": model.GenerationFinishing,
}

// tableTools read a table, naming it by its source id in their arguments'
// summary (check_join names two).
var tableTools = []string{"describe", "sample_rows", "profile_columns", "check_key", "check_join"}

// Progress summarizes one turn's events as the generation's progress: its
// steps, spend and time added to what the turns before spent (Resume),
// against the generation's caps, so continues never run a generation past
// its time cap either; the tables it read; waiting for the model from the
// turn's start until a tool says more (GenerationWaiting); the last model
// call that failed, worded by Words, until the model answers. Not safe for
// concurrent use: its caller serializes the turn's events and the views it
// reports.
//
// Steps bound the engine's count from above, since the contract's events
// carry no count of their own: one per usage event (the engine sends one
// after each model call, and another after tools whose previews spent), and
// one per failed or cut call it warns of (counted by the engine only when
// billed). So a continue's step cap, the generation's less these, never
// lets the generation's turns past it.
type Progress struct {
	// limits are the generation's caps, and turn the turn's: the
	// generation's less what the turns before spent.
	limits, turn Limits
	before       model.OntologyGenerationResume
	continues    int
	tables, read map[string]bool
	phase        model.OntologyGenerationPhase
	started      time.Time
	steps        uint32
	usd          float64
	// warnings are the agent's warnings that say why a turn stopped short.
	contextTooLong, unfinished, pending bool
	// word words a failed call for FailedCall ("" for none), and failed is
	// the last one's, until a model call succeeds.
	word   func(FailedCall) string
	failed string
}

// NewProgress is the progress of a generation's next turn under limits over
// tables, the table sources' ids, carrying on from before (nil for a turn
// from the brief or from answers) after continues continues.
func NewProgress(limits Limits, tables []string, before *model.OntologyGenerationResume, continues int) *Progress {
	p := &Progress{limits: limits, turn: limits, continues: continues, read: map[string]bool{}, phase: model.GenerationPreparing}
	if before != nil {
		p.before = *before
		p.turn.MaxUSD = max(limits.MaxUSD-before.USD, 0)
		p.turn.MaxSteps = limits.MaxSteps - min(before.Steps, limits.MaxSteps)
		p.turn.MaxWallSecs = limits.MaxWallSecs - min(before.WallSecs, limits.MaxWallSecs)
	}
	for _, id := range p.before.Read {
		p.read[id] = true
	}
	p.SetTables(tables)
	return p
}

// SetTables replaces the tables the generation drafts from with those its
// turn reads, the table sources' ids: those still synced or uploaded.
func (p *Progress) SetTables(tables []string) {
	p.tables = map[string]bool{}
	for _, id := range tables {
		p.tables[id] = true
	}
	maps.DeleteFunc(p.read, func(id string, _ bool) bool { return !p.tables[id] })
}

// Ended takes the spend the turn's result reports, which is final.
func (p *Progress) Ended(usage Usage) { p.usd = usage.USD }

// TurnLimits are the turn's caps: the generation's less what the turns
// before spent, time included.
func (p *Progress) TurnLimits() Limits { return p.turn }

// Words has the turn's failed model calls worded by word ("" says
// nothing), carrying last, what the attempt before left, until the model
// answers. Without it a failed call is only counted.
func (p *Progress) Words(word func(FailedCall) string, last string) {
	p.word, p.failed = word, last
}

// Start marks the turn's call as started at now.
func (p *Progress) Start(now time.Time) { p.started = now }

// Event takes one line of the turn's stream: its start has it wait for the
// model, a tool call sets the phase and the tables read, a usage (a model
// call that succeeded) a step and the spend so far, a warning a step it
// counts with no usage, a failed call, or why the turn may stop short. Lines
// it doesn't read are skipped.
func (p *Progress) Event(e json.RawMessage) {
	var line struct {
		Event string `json:"event"`
		Name  string `json:"name"`
		Args  string `json:"args_summary"`
		Text  string `json:"text"`
		Usage *Usage `json:"usage"`
	}
	if json.Unmarshal(e, &line) != nil {
		return
	}
	switch line.Event {
	case "turn_started":
		if p.phase == model.GenerationPreparing {
			p.phase = model.GenerationWaiting
		}
	case "tool_call":
		if phase, ok := toolPhases[line.Name]; ok {
			p.phase = phase
		}
		if slices.Contains(tableTools, line.Name) {
			for _, word := range strings.Fields(line.Args) {
				if p.tables[word] {
					p.read[word] = true
				}
			}
		}
	case "usage":
		if line.Usage != nil {
			p.steps++
			p.usd = line.Usage.USD
			p.failed = ""
		}
	case "warning":
		if strings.HasPrefix(line.Text, failedCallWarning) || strings.HasPrefix(line.Text, wallCutWarning) {
			p.steps++
		}
		if call, ok := parseFailedCall(line.Text); ok && p.word != nil {
			p.failed = p.word(call)
		}
		p.contextTooLong = p.contextTooLong || strings.HasSuffix(line.Text, contextWarning)
		p.unfinished = p.unfinished || strings.HasSuffix(line.Text, unfinishedWarning)
		p.pending = p.pending || strings.HasPrefix(line.Text, pendingWarning)
	}
}

// View is the progress at now, without where to resume (Resume is the
// attempt's end's to say). The turn is wrapping up once it is near a cap,
// as the agent judges it: within softCap of its spend or time, within two
// model calls of its steps, or wrapUpSteps calls left.
func (p *Progress) View(now time.Time) model.OntologyGenerationProgress {
	var elapsed time.Duration
	if !p.started.IsZero() {
		elapsed = max(now.Sub(p.started), 0)
	}
	running := !p.started.IsZero()
	return model.OntologyGenerationProgress{
		Phase: p.phase, Steps: p.before.Steps + p.steps, MaxSteps: p.limits.MaxSteps, USD: p.before.USD + p.usd, MaxUSD: p.limits.MaxUSD,
		ElapsedSecs: p.before.WallSecs + uint64(elapsed/time.Second), MaxWallSecs: p.limits.MaxWallSecs, TablesRead: len(p.read), Tables: len(p.tables),
		Continues: p.continues, MaxContinues: MaxContinues, FailedCall: p.failed, UpdatedAt: now.UTC(),
		WrappingUp: running && (p.steps+2 >= p.turn.MaxSteps || p.turn.MaxSteps-min(p.steps, p.turn.MaxSteps) <= wrapUpSteps ||
			p.usd >= p.turn.MaxUSD*softCap || elapsed.Seconds() >= float64(p.turn.MaxWallSecs)*softCap),
	}
}

// Stop is why a turn that ended budget_exhausted, having spent usage,
// stopped: a conversation too long for the model, a draft the model left
// unfinished, then its spending cap, its steps, rule evidence still
// pending, else its time.
func (p *Progress) Stop(usage Usage) model.OntologyGenerationStop {
	switch {
	case p.contextTooLong:
		return model.GenerationStopContext
	case p.unfinished:
		return model.GenerationStopUnfinished
	case usage.USD >= p.turn.MaxUSD:
		return model.GenerationStopUSD
	case p.steps >= p.turn.MaxSteps:
		return model.GenerationStopSteps
	case p.pending:
		return model.GenerationStopPending
	}
	return model.GenerationStopWall
}

// Continues reports whether a turn that stopped with stop at now is
// continued: not at the spending cap, within MaxContinues, and with a tenth
// of the generation's spend, steps and time left for the next turn.
func (p *Progress) Continues(now time.Time, stop model.OntologyGenerationStop) bool {
	view := p.View(now)
	return stop != model.GenerationStopUSD && p.continues < MaxContinues &&
		p.limits.MaxUSD-view.USD >= p.limits.MaxUSD/10 && view.Steps+p.limits.MaxSteps/10 <= p.limits.MaxSteps &&
		view.ElapsedSecs+p.limits.MaxWallSecs/10 <= p.limits.MaxWallSecs
}

// Stopped is the progress at now of a turn that stopped with stop at draft
// revision rev: where it resumes from (what every turn so far spent and
// read), counted as one more continue when continued.
func (p *Progress) Stopped(now time.Time, stop model.OntologyGenerationStop, rev uint64, continued bool) model.OntologyGenerationProgress {
	view := p.View(now)
	view.Stopped, view.WrappingUp = stop, false
	if continued {
		view.Continues++
	}
	read := slices.Sorted(maps.Keys(p.read))
	if read == nil {
		read = []string{}
	}
	view.Resume = &model.OntologyGenerationResume{DraftRev: rev, Steps: view.Steps, USD: view.USD, WallSecs: view.ElapsedSecs, Read: read}
	return view
}
