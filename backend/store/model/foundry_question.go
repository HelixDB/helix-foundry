package model

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// FoundryQuestionStatus is where a question is in its life.
type FoundryQuestionStatus string

const (
	// FoundryQuestionQueued waits for the foundry-ask-worker: new, retried,
	// or held back by its workspace's limits.
	FoundryQuestionQueued FoundryQuestionStatus = "queued"
	// FoundryQuestionRunning is an attempt holding the question's lease and
	// its spend reservation.
	FoundryQuestionRunning FoundryQuestionStatus = "running"
	// FoundryQuestionAnswered has an answer with citations.
	FoundryQuestionAnswered FoundryQuestionStatus = "answered"
	// FoundryQuestionCannotAnswer has the agent's reason and the gap in the
	// ontology that kept it from answering.
	FoundryQuestionCannotAnswer FoundryQuestionStatus = "cannot_answer"
	// FoundryQuestionFailed ended without an answer: its error says why.
	FoundryQuestionFailed FoundryQuestionStatus = "failed"
	// FoundryQuestionCancelled was cancelled by a user before it ended.
	FoundryQuestionCancelled FoundryQuestionStatus = "cancelled"
)

// Live reports a question not yet ended.
func (s FoundryQuestionStatus) Live() bool {
	return s == FoundryQuestionQueued || s == FoundryQuestionRunning
}

// Rateable reports a question whose answer a person may grade: one that
// ended answered or cannot_answer.
func (s FoundryQuestionStatus) Rateable() bool {
	return s == FoundryQuestionAnswered || s == FoundryQuestionCannotAnswer
}

// FoundryQuestionOrigin is where a question was asked: a closed set, kept
// as foundry_questions.origin. The zero value is unknown: a question asked
// before origins were kept, or by a caller of no known kind.
type FoundryQuestionOrigin uint8

const (
	// FoundryQuestionOriginUnknown is a question asked before origins were
	// kept, or by no known caller.
	FoundryQuestionOriginUnknown FoundryQuestionOrigin = iota
	// FoundryQuestionOriginWeb is a person on Foundry's site
	// (ports.SourceUser).
	FoundryQuestionOriginWeb
	// FoundryQuestionOriginMCP is an agent through the Helix MCP or its HTTP
	// API (ports.SourceMCP).
	FoundryQuestionOriginMCP
	// FoundryQuestionOriginGrantee is a caller Foundry admitted by its source
	// grants (ports.SourceGrantee), through whichever front end.
	FoundryQuestionOriginGrantee
	// FoundryQuestionOriginFounder is a Founder turn a person started, on the
	// site or in Slack.
	FoundryQuestionOriginFounder
	// FoundryQuestionOriginAutomation is an automation's Founder step.
	FoundryQuestionOriginAutomation
)

var foundryQuestionOrigins = [...]string{
	FoundryQuestionOriginUnknown:    "unknown",
	FoundryQuestionOriginWeb:        "web",
	FoundryQuestionOriginMCP:        "mcp",
	FoundryQuestionOriginGrantee:    "grantee",
	FoundryQuestionOriginFounder:    "founder",
	FoundryQuestionOriginAutomation: "automation",
}

// String is the origin as its column keeps it.
func (o FoundryQuestionOrigin) String() string {
	if int(o) < len(foundryQuestionOrigins) {
		return foundryQuestionOrigins[o]
	}
	return fmt.Sprintf("FoundryQuestionOrigin(%d)", uint8(o))
}

// ParseFoundryQuestionOrigin reads an origin as its column keeps it,
// refusing any other.
func ParseFoundryQuestionOrigin(s string) (FoundryQuestionOrigin, error) {
	for o, name := range foundryQuestionOrigins {
		if name == s {
			return FoundryQuestionOrigin(o), nil
		}
	}
	return 0, fmt.Errorf("unknown foundry question origin %q", s)
}

// QuestionGrade is a person's grade of an answer, 1 (poor) to 5 (excellent).
// Only NewQuestionGrade makes one, so a grade is always in range; the zero
// QuestionGrade is no grade and is never stored.
type QuestionGrade struct{ n int32 }

// NewQuestionGrade is n as a grade, or an error when n is not 1 to 5.
func NewQuestionGrade(n int32) (QuestionGrade, error) {
	if n < 1 || n > 5 {
		return QuestionGrade{}, fmt.Errorf("a rating is 1 to 5, not %d", n)
	}
	return QuestionGrade{n: n}, nil
}

// Int is the grade as a number, 1 to 5.
func (g QuestionGrade) Int() int32 { return g.n }

// FoundryQuestionRating is one person's grade of one question's answer:
// there is one per person per question, and rating again replaces it.
type FoundryQuestionRating struct {
	QuestionID string
	UserID     string
	Grade      QuestionGrade
	// Note is what the person said was right or wrong; empty for none.
	Note string
	// RatedAt is when they last rated it; the store sets it.
	RatedAt time.Time
}

// FoundryQuestion is one question asked of one load of an ontology.
type FoundryQuestion struct {
	ID          string
	WorkspaceID string
	OntologyID  string
	LoadID      string
	// VersionID is the load's version, whose definition the agent is given.
	VersionID string
	// ThreadID is the first question of its thread; a new thread's is its own ID.
	ThreadID string
	Question string
	// Focus is what the user asked about, passed to the agent as it came;
	// nil when the question has none.
	Focus json.RawMessage
	// ValidAt is the day it is answered as of (midnight UTC; the as_of
	// column), nil for when it was asked.
	ValidAt *time.Time
	// Scope is where it was asked to read, as sent (the scope column); nil
	// when none was sent, so it inherits its thread's.
	Scope  QuestionScope
	Status FoundryQuestionStatus
	// Result is the agent's AskResult, set once the question is answered or
	// cannot be, and kept for a failed one whose agent sent one.
	Result        json.RawMessage
	Error         *string
	ClientToken   *string
	LeaseOwner    *string
	LeaseUntil    *time.Time
	Attempts      int
	NextAttemptAt time.Time
	// MaxUSDMicros is the question's own cap, reserved while it runs.
	MaxUSDMicros int64
	// ReservedMicros is the reservation of the running attempt; 0 otherwise.
	ReservedMicros int64
	// Spend is what its attempts spent.
	Spend FoundryGraphJobSpend
	// LastSeq is the seq of its newest event; 0 before any.
	LastSeq       int
	AskedByUserID *string
	// Origin is where it was asked; the API sets it from its caller, and
	// Founder's worker marks its own turns' (SetFoundryQuestionOrigin).
	Origin FoundryQuestionOrigin
	// Grantee is who asked through source grants, set only for such a
	// question: the question is that principal's own, and runs as its.
	Grantee *access.Principal
	// Seen is what that grantee held of the load when it ran, if not all of it.
	Seen *access.Inputs
	// SeenItems are the items of audienced sources (Slack channels) the
	// documents it held of the load then were of, sorted: its answer reads
	// only while each is still shared with the grantee (access.Grants.Keeps).
	SeenItems  []access.ItemRef
	CreatedAt  time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
}

// FoundryQuestionEvent is one event of a question's run, in its order.
type FoundryQuestionEvent struct {
	Seq       int
	Event     json.RawMessage
	CreatedAt time.Time
}

// FoundryQuestionLimits are a workspace's limits on questions, checked when
// one is asked and when one is claimed.
type FoundryQuestionLimits struct {
	// Since is the start of the month the budget covers: questions claimed
	// since then, whenever they were asked, count against CapMicros.
	Since     time.Time
	CapMicros int64
	// PerHour is how many questions the workspace may ask in an hour.
	PerHour int
	// Running is how many of its questions may run at once.
	Running int
	// GranteePerHour and GranteeCapMicros are the same limits for one grantee
	// of the workspace's source grants, on top of the workspace's, so no one
	// of them can spend it all: they bound a question with a Grantee.
	GranteePerHour   int
	GranteeCapMicros int64
	// Unmetered, when set, says whether a workspace's questions run on a
	// model priced free now (ai.Resolver.AskFree): they are charged nothing,
	// so the month's money (CapMicros, GranteeCapMicros) holds none of them
	// back, only the counts. It is asked only of a question the money would
	// hold back; an error reads as metered.
	Unmetered func(ctx context.Context, workspaceID string) (bool, error)
}

// HeldByMoney says whether the month's money holds back a question of
// workspaceID that over says passes it: not on a model priced free.
func (l FoundryQuestionLimits) HeldByMoney(ctx context.Context, workspaceID string, over bool) bool {
	if !over || l.Unmetered == nil {
		return over
	}
	free, err := l.Unmetered(ctx, workspaceID)
	return err != nil || !free
}

// FoundryQuestionSpend is what a workspace's questions charged to one month spent,
// and what its running ones hold back.
type FoundryQuestionSpend struct {
	SpentMicros    int64
	ReservedMicros int64
}

// FoundryQuestionRefusal is a question the workspace's limits refuse now.
type FoundryQuestionRefusal struct {
	// Budget is a refusal for the month's budget; otherwise the hour's count.
	Budget bool
	Reason string
}

func (r FoundryQuestionRefusal) Error() string { return r.Reason }

// FoundryQuestionClaim is how a claim leases a question.
type FoundryQuestionClaim struct {
	Lease  time.Duration
	Limits FoundryQuestionLimits
	// Defer is how long a question held back by its workspace's running
	// questions or their reservations waits before it is tried again.
	Defer time.Duration
}

// FoundryQuestionOutcome ends an attempt. A non-nil RetryAt requeues the
// question; otherwise Status is answered or cannot_answer, with Result, or
// failed, with Error. Spend adds to what earlier attempts were charged.
// Uncounted gives a retry's attempt back: only an attempt the agent never
// began, which is charged nothing, so every charged attempt is counted.
type FoundryQuestionOutcome struct {
	Status    FoundryQuestionStatus
	RetryAt   *time.Time
	Uncounted bool
	Result    json.RawMessage
	Error     string
	Spend     FoundryGraphJobSpend
}

// Validate refuses an outcome no question can end with.
func (o FoundryQuestionOutcome) Validate() error {
	switch {
	case o.RetryAt != nil && o.Status != FoundryQuestionQueued:
		return fmt.Errorf("a retried question is queued, not %s", o.Status)
	case o.RetryAt == nil && o.Uncounted:
		return fmt.Errorf("only a retry gives its attempt back")
	case o.Uncounted && o.Spend.USDMicros > 0:
		return fmt.Errorf("an attempt given back is charged nothing")
	case o.RetryAt != nil:
	case o.Status == FoundryQuestionAnswered || o.Status == FoundryQuestionCannotAnswer:
		if len(o.Result) == 0 {
			return fmt.Errorf("a question that ends %s has a result", o.Status)
		}
	case o.Status == FoundryQuestionFailed:
		if o.Error == "" {
			return fmt.Errorf("a failed question says why")
		}
	default:
		return fmt.Errorf("a question can't end %q", o.Status)
	}
	if o.Spend.USDMicros < 0 || o.Spend.InputTokens < 0 || o.Spend.OutputTokens < 0 {
		return fmt.Errorf("a question's spend is not negative")
	}
	return nil
}
