// Package gmailuser reads a workspace member's own Gmail as them, for Founder
// (foundry.gmail). It is the one place that decides whether a member may
// still be read as: on every call their sign-in must be the one the turn was
// offered, and they must still be a member of the workspace, asked now, since
// not every way of leaving it deletes their sign-in. Mail is Founder's reader
// with it (agent.Mail).
package gmailuser

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/gmail/gmaildraft"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Store is what Mail reads and ends.
type Store interface {
	GetFoundryGmailAccount(ctx context.Context, workspaceID, userID string) (*model.GmailAccount, error)
	EndFoundryGmailAccount(ctx context.Context, a *model.GmailAccount) error
	RemoveFoundryGmailAccount(ctx context.Context, workspaceID, userID string) (*model.GmailAccount, error)
}

// Google is Google's side of a read; *gmail.Client.
type Google interface {
	AccessToken(ctx context.Context, refreshToken string) (string, error)
	Search(ctx context.Context, accessToken string, q gmail.Query, answer *gmail.Answer) (gmail.Found, *gmail.Question, error)
	Read(ctx context.Context, accessToken, threadID string, answer *gmail.Answer) (gmail.Thread, *gmail.Question, error)
}

// Mail is Founder's live reading of a member's own Gmail (agent.Mail).
type Mail struct {
	// Workspaces is foundry.gmail, which says whose members may be read as.
	Workspaces config.GmailConfig
	DB         Store
	People     ports.People
	Keys       *secretbox.Keyring
	Google     Google
}

var _ agent.Mail = Mail{}

// The refusals, in Founder's words for the person.
const (
	signInAgain = "Google ended the person's Gmail sign-in: they can sign in again in Foundry, under Connectors › Gmail (/data/gmail)."
	changed     = "The person's connected Gmail changed during this message: ask them to send it again."
	formerly    = "The person is no longer a member of this workspace, so their Gmail was disconnected."
)

// refusals are Google's failures as Founder is told them, by kind; any other
// failure is unread.
var refusals = map[gmail.Kind]string{
	gmail.KindForbidden:     "Google doesn't let this person's account be read this way: their Google admin may need to allow it.",
	gmail.KindNeedsApproval: "Google needs the person's approval for this read, and Foundry couldn't show its question.",
	gmail.KindBlocked:       "Their Google admin blocks apps like Foundry from reading mail.",
	gmail.KindRateLimited:   "Google's limit on reading mail is reached; try again later.",
	gmail.KindNotFound:      "Gmail has no such thread: use a thread_id from a search.",
	gmail.KindTooLarge:      "That thread is too large to read here.",
	gmail.KindRejected:      "Gmail refused that request: check the query or the thread_id.",
}

const unread = "Gmail couldn't be read just now; try again later."

// Offered reports whether foundry.gmail lists workspaceID.
func (m Mail) Offered(workspaceID string) bool { return m.Workspaces.Offered(workspaceID) }

// Connected is userID's live sign-in in workspaceID, from the store alone,
// and, where Founder may draft their emails, their name
// (membership is asked at each read); agent.ErrMailNotConnected without one.
func (m Mail) Connected(ctx context.Context, workspaceID, userID string) (agent.MailAccount, error) {
	a, err := m.DB.GetFoundryGmailAccount(ctx, workspaceID, userID)
	if errors.Is(err, store.ErrNotFound) {
		return agent.MailAccount{}, agent.ErrMailNotConnected
	}
	if err != nil {
		return agent.MailAccount{}, fmt.Errorf("read the Gmail sign-in: %w", err)
	}
	if _, live := a.Status.(model.GmailLive); !live {
		return agent.MailAccount{}, agent.ErrMailNotConnected
	}
	out := agent.MailAccount{ID: a.ID, Address: a.Address, Drafts: m.Workspaces.Sends(workspaceID)}
	if out.Drafts && m.People != nil {
		// One without a name is signed for by no one: an email isn't one.
		if name, err := m.People.DisplayName(ctx, userID); err == nil && !strings.Contains(name, "@") {
			out.Name = strings.Join(strings.Fields(gmaildraft.Clean(name)), " ")
		}
	}
	return out, nil
}

// Ready reports whether userID's sign-in accountID reads mail now, as every
// read asks it: with a fresh token, which it doesn't keep.
func (m Mail) Ready(ctx context.Context, workspaceID, userID, accountID string) error {
	_, err := m.accessToken(ctx, workspaceID, userID, accountID)
	return err
}

// Search searches the mailbox of userID's sign-in accountID, as them, with
// their answer to what Google asked of the same search.
func (m Mail) Search(ctx context.Context, workspaceID, userID, accountID string, q gmail.Query, answer *gmail.Answer) (gmail.Found, *gmail.Question, error) {
	token, err := m.accessToken(ctx, workspaceID, userID, accountID)
	if err != nil {
		return gmail.Found{}, nil, err
	}
	found, question, err := m.Google.Search(ctx, token, q, answer)
	return found, question, refused(err)
}

// Thread reads one thread of the mailbox of userID's sign-in accountID, as
// them, with their answer to what Google asked of the same read.
func (m Mail) Thread(ctx context.Context, workspaceID, userID, accountID, threadID string, answer *gmail.Answer) (gmail.Thread, *gmail.Question, error) {
	token, err := m.accessToken(ctx, workspaceID, userID, accountID)
	if err != nil {
		return gmail.Thread{}, nil, err
	}
	thread, question, err := m.Google.Read(ctx, token, threadID, answer)
	return thread, question, refused(err)
}

// refused is Google's failure as Founder is told it; nil for none, and the
// person's own refusal (gmail.ErrDenied) as it is.
func refused(err error) error {
	if err == nil || errors.Is(err, gmail.ErrDenied) {
		return err
	}
	var e gmail.Error
	if errors.As(err, &e) {
		if words, ok := refusals[e.Kind]; ok {
			return agent.MailRefusal{Message: words, Cause: e}
		}
	}
	return agent.MailRefusal{Message: unread, Cause: err}
}

// accessToken is a fresh access token of userID's sign-in, which must still
// be accountID. Someone no longer a member has the sign-in they hold deleted,
// and a refresh token Google refuses for good ends it. Any doubt refuses: with no one to ask who is a member, or no
// keyring, or for a workspace foundry.gmail doesn't list, it fails rather than
// opening the token.
func (m Mail) accessToken(ctx context.Context, workspaceID, userID, accountID string) (string, error) {
	if m.People == nil || m.Keys == nil {
		return "", errors.New("gmailuser: no one to ask who is a member, or no keyring to open the token")
	}
	if !m.Offered(workspaceID) {
		return "", errors.New("gmailuser: foundry.gmail doesn't list the workspace")
	}
	a, err := m.DB.GetFoundryGmailAccount(ctx, workspaceID, userID)
	if errors.Is(err, store.ErrNotFound) {
		return "", agent.MailRefusal{Message: changed}
	}
	if err != nil {
		return "", fmt.Errorf("read the Gmail sign-in: %w", err)
	}
	live, ok := a.Status.(model.GmailLive)
	switch {
	case a.ID != accountID:
		return "", agent.MailRefusal{Message: changed}
	case !ok:
		return "", agent.MailRefusal{Message: signInAgain}
	}
	member, err := m.People.Member(ctx, workspaceID, userID)
	if err != nil {
		return "", fmt.Errorf("read the workspace's members: %w", err)
	}
	if member.Role == ports.RoleNone {
		if _, err := m.DB.RemoveFoundryGmailAccount(ctx, workspaceID, userID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return "", fmt.Errorf("delete a former member's Gmail sign-in: %w", err)
		}
		return "", agent.MailRefusal{Message: formerly}
	}
	refresh, err := m.Keys.Open(live.Sealed, live.KeyID, model.GmailTokenContext(a.ID))
	if err != nil {
		return "", fmt.Errorf("open the Gmail token: %w", err)
	}
	token, err := m.Google.AccessToken(ctx, string(refresh))
	if gmail.IsKind(err, gmail.KindGrantEnded) {
		if err := m.DB.EndFoundryGmailAccount(ctx, a); err != nil && !errors.Is(err, store.ErrNotFound) {
			return "", fmt.Errorf("end a Gmail sign-in Google refused: %w", err)
		}
		return "", agent.MailRefusal{Message: signInAgain}
	}
	return token, refused(err)
}
