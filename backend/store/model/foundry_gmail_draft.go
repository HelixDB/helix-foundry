package model

import (
	"fmt"
	"regexp"
	"time"
)

const (
	// GmailDraftKept is how long after its last change an email Founder
	// drafted is kept.
	GmailDraftKept = 30 * 24 * time.Hour
	// GmailDraftsOpen is how many drafts of a chat may wait for its person.
	GmailDraftsOpen = 3
	// GmailSendFor is how long one Send may take, and GmailSendLost, twice
	// that, how long after it started its end is anyone's to settle.
	GmailSendFor  = time.Minute
	GmailSendLost = 2 * GmailSendFor
)

// GmailDraftContext is the context the email of draft id is sealed under, and
// GmailDraftQuestionContext what Google asks about it.
func GmailDraftContext(id string) string         { return "gmail-draft:" + id }
func GmailDraftQuestionContext(id string) string { return "gmail-draft-question:" + id }

// GmailDraftStatus is where an email Founder drafted stands.
type GmailDraftStatus string

const (
	// GmailDraftOpen waits for its person to change it, send it or be done.
	GmailDraftOpen GmailDraftStatus = "open"
	// GmailDraftSending is one a Send holds: nothing changes it but that
	// Send's end, or, once GmailSendLost passed, whoever settles it.
	GmailDraftSending GmailDraftStatus = "sending"
	// GmailDraftAsking waits for the answer to a question of Google's.
	GmailDraftAsking GmailDraftStatus = "asking"
	// GmailDraftSent and GmailDraftDone are final.
	GmailDraftSent GmailDraftStatus = "sent"
	GmailDraftDone GmailDraftStatus = "done"
)

// GmailRefusal is why a Send sent nothing: a closed set, "" for none.
type GmailRefusal string

const (
	// GmailRefusalDenied: the person told Google not to allow it.
	GmailRefusalDenied GmailRefusal = "denied"
	// GmailRefusalBlocked: their Google administrator doesn't allow it.
	GmailRefusalBlocked GmailRefusal = "blocked"
	// GmailRefusalLimit: Google takes no more email from them for now.
	GmailRefusalLimit GmailRefusal = "limit"
	// GmailRefusalRefused: Google refused the email itself.
	GmailRefusalRefused GmailRefusal = "refused"
	// GmailRefusalAway: Google couldn't be reached. GmailRefusalAwayCopied is
	// the same of a Send that stopped before it knew whether it had saved a
	// draft in their Gmail.
	GmailRefusalAway       GmailRefusal = "away"
	GmailRefusalAwayCopied GmailRefusal = "away_copied"
	// GmailRefusalBelow: Gmail adds text under the body, which they haven't
	// seen.
	GmailRefusalBelow GmailRefusal = "below"
	// GmailRefusalLarge: Gmail adds more text than a card shows.
	GmailRefusalLarge GmailRefusal = "large"
	// GmailRefusalDiffers: the draft in their Gmail was changed there.
	GmailRefusalDiffers GmailRefusal = "differs"
	// GmailRefusalSender: Gmail would send it from another address.
	GmailRefusalSender GmailRefusal = "sender"
	// GmailRefusalGone: the draft in their Gmail is gone, sent or deleted.
	GmailRefusalGone GmailRefusal = "gone"
	// GmailRefusalSignedOut: Google ended their sign-in.
	GmailRefusalSignedOut GmailRefusal = "signed_out"
	// GmailRefusalApproval: Google still wants an approval it wasn't given.
	GmailRefusalApproval GmailRefusal = "approval"
)

// GmailRefusals are every reason, in no order.
var GmailRefusals = []GmailRefusal{GmailRefusalDenied, GmailRefusalBlocked, GmailRefusalLimit, GmailRefusalRefused, GmailRefusalAway, GmailRefusalAwayCopied,
	GmailRefusalBelow, GmailRefusalLarge, GmailRefusalDiffers, GmailRefusalSender, GmailRefusalGone, GmailRefusalSignedOut, GmailRefusalApproval}

// NeedsReading reports whether a refusal tells the person something they must
// read before they send again: what Gmail adds, or that it may have gone.
func (r GmailRefusal) NeedsReading() bool { return r == GmailRefusalBelow || r == GmailRefusalGone }

// GmailDraft is an email Founder drafted for a person in a chat of theirs,
// through their sign-in AccountID. What it says is sealed (GmailSealed under
// GmailDraftContext): the store never opens it.
type GmailDraft struct {
	ID          string
	WorkspaceID string
	ThreadID    string
	// TurnID is the turn that last drafted it.
	TurnID    string
	UserID    string
	AccountID string
	Status    GmailDraftStatus
	// Revision goes up by one at every change of the email, and at a refusal
	// its person must read first (NeedsReading).
	Revision int
	Email    GmailSealed
	// GoogleID is the draft in their Gmail that holds this revision; "" for
	// none known.
	GoogleID string
	// Question is what Google asks, only while asking.
	Question *GmailDraftQuestion
	Refusal  GmailRefusal
	// SendingAt is when the Send that holds it started, only while sending:
	// its name, too, to the writes that end it.
	SendingAt *time.Time
	// UpdatedAt is when what it says last changed, and GmailDraftKept runs
	// from it: no Send or question that changed nothing of it counts.
	UpdatedAt time.Time
}

// GmailSealed is something of a person's mail, sealed under KeyID.
type GmailSealed struct {
	Sealed []byte
	KeyID  string
}

// Validate checks it before it is stored.
func (s GmailSealed) Validate() error {
	if len(s.Sealed) == 0 || len(s.Sealed) > 4<<20 || s.KeyID == "" || len(s.KeyID) > 64 {
		return fmt.Errorf("a draft's email is sealed, at most 4 MiB, under a key id")
	}
	return nil
}

// GmailDraftQuestion is a question of Google's about a draft, sealed under
// GmailDraftQuestionContext, answered by Until or not at all.
type GmailDraftQuestion struct {
	GmailSealed
	Until time.Time
}

// GmailDraftWrite is an email Founder's turn TurnID writes: a new draft ID of
// its chat, or a change of that open one. Email gives what it says, sealed,
// from the draft as it stands (nil for a new one), under its lock.
type GmailDraftWrite struct {
	ID        string
	TurnID    string
	AccountID string
	Email     func(held *GmailDraft) (GmailSealed, error)
}

// GmailDraftEdit is what a message brings of an open draft of its chat: the
// person's version of its Revision, which Email folds in as GmailDraftWrite's
// does; changed is whether the email itself changed.
type GmailDraftEdit struct {
	ID       string
	Revision int
	Email    func(held *GmailDraft) (sealed GmailSealed, changed bool, err error) `json:"-"`
}

// GmailSendEnd is how a Send ends: GmailSendDone, GmailSendAsks or
// GmailSendNothing. Each brings the email as it is kept from then on.
type GmailSendEnd interface{ gmailSendEnd() GmailSealed }

// GmailSendDone is an email Google took.
type GmailSendDone struct{ Email GmailSealed }

// GmailSendAsks is Google asking the person first.
type GmailSendAsks struct {
	Email    GmailSealed
	Question GmailSealed
}

// GmailSendNothing is nothing sent, and why. Forget drops the draft in their
// Gmail: the next Send makes another.
type GmailSendNothing struct {
	Email   GmailSealed
	Refusal GmailRefusal
	Forget  bool
}

func (e GmailSendDone) gmailSendEnd() GmailSealed    { return e.Email }
func (e GmailSendAsks) gmailSendEnd() GmailSealed    { return e.Email }
func (e GmailSendNothing) gmailSendEnd() GmailSealed { return e.Email }

// GmailSendEmail is what end keeps of the email.
func GmailSendEmail(end GmailSendEnd) GmailSealed { return end.gmailSendEnd() }

// FoundryAgentToolCall is a tool a chat's turns ran, and the email thread its
// call named; "" for none.
type FoundryAgentToolCall struct{ Name, MailThreadID string }

var googleDraftID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidGoogleDraftID reports whether id can be a draft's of Google's.
func ValidGoogleDraftID(id string) bool { return googleDraftID.MatchString(id) }
