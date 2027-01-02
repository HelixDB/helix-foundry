package gmailuser_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/gmail/gmailtest"
	"github.com/helixdb/helix-foundry/backend/gmail/gmailuser"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// accounts is the store: the sign-ins of ws-1's people, by user.
type accounts struct {
	held           map[string]*model.GmailAccount
	ended, deleted []string
	// readFail and writeFail fail every read and write.
	readFail, writeFail error
}

func (s *accounts) GetFoundryGmailAccount(_ context.Context, ws, userID string) (*model.GmailAccount, error) {
	if s.readFail != nil {
		return nil, s.readFail
	}
	a, ok := s.held[userID]
	if !ok || a.WorkspaceID != ws {
		return nil, store.ErrNotFound
	}
	out := *a
	return &out, nil
}

// holds reports whether a's row still holds the token a was read with.
func (s *accounts) holds(a *model.GmailAccount) bool {
	held, ok := s.held[a.UserID]
	if !ok || held.ID != a.ID {
		return false
	}
	now, live := held.Status.(model.GmailLive)
	was, wasLive := a.Status.(model.GmailLive)
	return live == wasLive && now.KeyID == was.KeyID && bytes.Equal(now.Sealed, was.Sealed)
}

func (s *accounts) EndFoundryGmailAccount(_ context.Context, a *model.GmailAccount) error {
	switch {
	case s.writeFail != nil:
		return s.writeFail
	case !s.holds(a):
		return store.ErrNotFound
	}
	s.held[a.UserID].Status = model.GmailEnded{At: time.Now()}
	s.ended = append(s.ended, a.ID)
	return nil
}

func (s *accounts) RemoveFoundryGmailAccount(_ context.Context, _, userID string) (*model.GmailAccount, error) {
	a, ok := s.held[userID]
	switch {
	case s.writeFail != nil:
		return nil, s.writeFail
	case !ok:
		return nil, store.ErrNotFound
	}
	delete(s.held, userID)
	s.deleted = append(s.deleted, a.ID)
	return a, nil
}

// people is the workspace's members; asked runs as each is asked.
type people struct {
	roles map[string]ports.Role
	err   error
	asked func()
	name  string
	// nameless fails the reads of a name.
	nameless error
}

func (people) MayManageAI(context.Context, string, string) bool { return false }
func (p people) DisplayName(context.Context, string) (string, error) {
	return p.name, p.nameless
}
func (p people) Member(_ context.Context, _, userID string) (ports.Member, error) {
	if p.asked != nil {
		p.asked()
	}
	return ports.Member{Role: p.roles[userID]}, p.err
}

type fixture struct {
	db     *accounts
	keys   *secretbox.Keyring
	google *gmailtest.Google
	mail   gmailuser.Mail
}

// signIn seals a refresh token of ada's as the API does.
func (f fixture) signIn(t *testing.T, id string) *model.GmailAccount {
	t.Helper()
	sealed, keyID, err := f.keys.Seal([]byte(f.google.Grant("sub-ada")), model.GmailTokenContext(id))
	require.NoError(t, err)
	return &model.GmailAccount{ID: id, WorkspaceID: "ws-1", UserID: "user-ada", GoogleSub: "sub-ada", Address: "ada@example.com",
		Status: model.GmailLive{Sealed: sealed, KeyID: keyID}}
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	keys, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{7}, 32)})
	require.NoError(t, err)
	f := fixture{db: &accounts{held: map[string]*model.GmailAccount{}}, keys: keys, google: gmailtest.New(t)}
	f.google.Tool = func(name string, _ map[string]any) any {
		if name == "get_thread" {
			return gmailtest.Structured(map[string]any{"id": "18a", "messages": []any{map[string]any{"subject": "Renewal"}}})
		}
		return gmailtest.Structured(map[string]any{"threads": []any{map[string]any{"id": "18a"}}})
	}
	f.db.held["user-ada"] = f.signIn(t, "gmail-1")
	f.mail = gmailuser.Mail{Workspaces: config.GmailConfig{Workspaces: []string{"ws-1"}}, DB: f.db, Keys: keys, Google: f.google.Client("https://foundry.example.com"),
		People: people{roles: map[string]ports.Role{"user-ada": ports.RoleMember}}}
	return f
}

// search is one search as ada through account id.
func (f fixture) search(id string) (gmail.Found, error) {
	found, _, err := f.mail.Search(context.Background(), "ws-1", "user-ada", id, gmail.Query{Query: "q", Limit: 5}, nil)
	return found, err
}

// refusal is why a read was refused; the test fails on any other error.
func refusal(t *testing.T, err error) string {
	t.Helper()
	var r agent.MailRefusal
	require.ErrorAs(t, err, &r, "%v", err)
	return r.Message
}

// untold is that a read failed without words for the model, and Google was
// asked nothing.
func (f fixture) untold(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	assert.NotErrorAs(t, err, new(agent.MailRefusal))
	assert.Empty(t, f.google.Bearers)
}

func TestReadsAsTheirPerson(t *testing.T) {
	f := newFixture(t)
	found, err := f.search("gmail-1")
	require.NoError(t, err)
	assert.Equal(t, "18a", found.Threads[0].ID)
	thread, _, err := f.mail.Thread(context.Background(), "ws-1", "user-ada", "gmail-1", "18a", nil)
	require.NoError(t, err)
	assert.Equal(t, "Renewal", thread.Messages[0].Subject)
	for _, bearer := range f.google.Bearers {
		assert.Equal(t, "Bearer access-sub-ada", bearer)
	}
	assert.Empty(t, f.db.ended)
	assert.Empty(t, f.db.deleted)
}

// Google's question comes back as it is, its answer reaches Google with a
// fresh token, and a refusal stays the person's own, never an outage.
func TestGooglesQuestions(t *testing.T) {
	f := newFixture(t)
	f.google.Tool = func(name string, _ map[string]any) any {
		if name == "get_thread" {
			return gmailtest.Asks{Then: gmailtest.Structured(map[string]any{"id": "18a", "messages": []any{map[string]any{"subject": "Renewal"}}})}
		}
		return gmailtest.Asks{Then: gmailtest.Structured(map[string]any{"threads": []any{map[string]any{"id": "18a"}}})}
	}
	ctx, q := context.Background(), gmail.Query{Query: "q", Limit: 5}
	_, asked, err := f.mail.Search(ctx, "ws-1", "user-ada", "gmail-1", q, nil)
	require.NoError(t, err)
	require.NotNil(t, asked)
	allow := asked.Answer("ALLOW_ONCE")
	found, asked, err := f.mail.Search(ctx, "ws-1", "user-ada", "gmail-1", q, &allow)
	require.NoError(t, err)
	assert.Nil(t, asked)
	assert.Equal(t, "18a", found.Threads[0].ID)

	_, asked, err = f.mail.Thread(ctx, "ws-1", "user-ada", "gmail-1", "18a", nil)
	require.NoError(t, err)
	require.NotNil(t, asked)
	deny := asked.Answer(gmail.DenyOnce)
	_, _, err = f.mail.Thread(ctx, "ws-1", "user-ada", "gmail-1", "18a", &deny)
	assert.Equal(t, gmail.ErrDenied, err)
}

// Ready asks what a read asks, and calls no tool.
func TestReady(t *testing.T) {
	f := newFixture(t)
	require.NoError(t, f.mail.Ready(context.Background(), "ws-1", "user-ada", "gmail-1"))
	assert.Contains(t, refusal(t, f.mail.Ready(context.Background(), "ws-1", "user-ada", "gmail-2")), "changed")
	assert.Empty(t, f.google.Bearers)
	f.google.End("sub-ada")
	assert.Contains(t, refusal(t, f.mail.Ready(context.Background(), "ws-1", "user-ada", "gmail-1")), "sign in again")
	assert.Equal(t, []string{"gmail-1"}, f.db.ended)
}

func TestConnected(t *testing.T) {
	f := newFixture(t)
	got, err := f.mail.Connected(context.Background(), "ws-1", "user-ada")
	require.NoError(t, err)
	assert.Equal(t, agent.MailAccount{ID: "gmail-1", Address: "ada@example.com"}, got)
	for _, who := range [][2]string{{"ws-1", "user-grace"}, {"ws-2", "user-ada"}} {
		_, err = f.mail.Connected(context.Background(), who[0], who[1])
		assert.ErrorIs(t, err, agent.ErrMailNotConnected)
	}
	f.db.held["user-ada"].Status = model.GmailEnded{At: time.Now()}
	_, err = f.mail.Connected(context.Background(), "ws-1", "user-ada")
	assert.ErrorIs(t, err, agent.ErrMailNotConnected, "ended")
	f.db.readFail = errors.New("down")
	_, err = f.mail.Connected(context.Background(), "ws-1", "user-ada")
	require.Error(t, err)
	assert.NotErrorIs(t, err, agent.ErrMailNotConnected, "it can't be told")
	assert.True(t, f.mail.Offered("ws-1"))
	assert.False(t, f.mail.Offered("ws-2"))
	assert.False(t, gmailuser.Mail{}.Offered("ws-1"), "an empty list is no one")
}

// Founder drafts for someone only while foundry.gmail.send is on, signed with
// their name where they have one that isn't their email.
func TestConnectedDrafts(t *testing.T) {
	for name, c := range map[string]struct {
		send   bool
		people people
		want   agent.MailAccount
	}{
		"off":              {people: people{name: "Ada Lovelace"}, want: agent.MailAccount{}},
		"on":               {send: true, people: people{name: " Ada\n Love\u200blace "}, want: agent.MailAccount{Name: "Ada Lovelace", Drafts: true}},
		"an email for one": {send: true, people: people{name: "ada@example.com"}, want: agent.MailAccount{Drafts: true}},
		"no one to ask":    {send: true, people: people{name: "Ada", nameless: errors.New("down")}, want: agent.MailAccount{Drafts: true}},
		"none, so no name": {send: true, want: agent.MailAccount{Drafts: true}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.mail.Workspaces.Send, f.mail.People = c.send, c.people
			got, err := f.mail.Connected(context.Background(), "ws-1", "user-ada")
			require.NoError(t, err)
			c.want.ID, c.want.Address = "gmail-1", "ada@example.com"
			assert.Equal(t, c.want, got)
		})
	}
}

func TestWhoMayStillBeReadAs(t *testing.T) {
	t.Run("someone no longer a member", func(t *testing.T) {
		f := newFixture(t)
		f.mail.People = people{}
		_, err := f.search("gmail-1")
		assert.Contains(t, refusal(t, err), "no longer a member")
		assert.Equal(t, []string{"gmail-1"}, f.db.deleted)
		assert.Empty(t, f.google.Bearers, "Google wasn't asked")
	})
	t.Run("who signed in again as they were asked about", func(t *testing.T) {
		f := newFixture(t)
		f.mail.People = people{asked: func() { f.db.held["user-ada"] = f.signIn(t, "gmail-2") }}
		_, err := f.search("gmail-1")
		assert.Contains(t, refusal(t, err), "no longer a member")
		assert.Equal(t, []string{"gmail-2"}, f.db.deleted, "no member may hold any")
	})
	t.Run("another sign-in than the turn's", func(t *testing.T) {
		f := newFixture(t)
		_, err := f.search("gmail-0")
		assert.Contains(t, refusal(t, err), "changed during this message")
		delete(f.db.held, "user-ada")
		_, err = f.search("gmail-1")
		assert.Contains(t, refusal(t, err), "changed during this message", "disconnected")
		assert.Empty(t, f.google.Bearers)
	})
	t.Run("one Google ended before", func(t *testing.T) {
		f := newFixture(t)
		f.db.held["user-ada"].Status = model.GmailEnded{At: time.Now()}
		_, err := f.search("gmail-1")
		assert.Contains(t, refusal(t, err), "sign in again")
	})
	t.Run("any doubt refuses", func(t *testing.T) {
		for name, doubt := range map[string]func(*fixture){
			"no one to ask":      func(f *fixture) { f.mail.People = nil },
			"no keyring":         func(f *fixture) { f.mail.Keys = nil },
			"members unreadable": func(f *fixture) { f.mail.People = people{err: errors.New("down")} },
			"the store is down":  func(f *fixture) { f.db.readFail = errors.New("down") },
			"another key": func(f *fixture) {
				f.mail.Keys, _ = secretbox.NewKeyring("k1", map[string][]byte{"k1": bytes.Repeat([]byte{8}, 32)})
			},
			"a workspace unlisted":  func(f *fixture) { f.mail.Workspaces = config.GmailConfig{} },
			"a delete that failed":  func(f *fixture) { f.mail.People, f.db.writeFail = people{}, errors.New("down") },
			"another row's sealing": func(f *fixture) { f.db.held["user-ada"].Status = f.signIn(t, "gmail-9").Status },
		} {
			t.Run(name, func(t *testing.T) {
				f := newFixture(t)
				doubt(&f)
				_, err := f.search("gmail-1")
				f.untold(t, err)
				assert.Empty(t, f.db.deleted)
			})
		}
	})
}

func TestAGrantGoogleEnded(t *testing.T) {
	t.Run("ends the sign-in", func(t *testing.T) {
		f := newFixture(t)
		f.google.End("sub-ada")
		_, err := f.search("gmail-1")
		assert.Contains(t, refusal(t, err), "sign in again")
		assert.Equal(t, []string{"gmail-1"}, f.db.ended)
		assert.IsType(t, model.GmailEnded{}, f.db.held["user-ada"].Status)
	})
	t.Run("but not one made since", func(t *testing.T) {
		f := newFixture(t)
		f.google.End("sub-ada")
		newer := *f.db.held["user-ada"]
		newer.Status = model.GmailLive{Sealed: []byte("newer"), KeyID: "k1"}
		f.mail.Google = signsInDuring{Google: f.mail.Google, during: func() { f.db.held["user-ada"] = &newer }}
		_, err := f.search("gmail-1")
		assert.Contains(t, refusal(t, err), "sign in again")
		assert.Empty(t, f.db.ended)
		assert.IsType(t, model.GmailLive{}, f.db.held["user-ada"].Status)
	})
	t.Run("and a store that can't record it says so", func(t *testing.T) {
		f := newFixture(t)
		f.google.End("sub-ada")
		f.db.writeFail = errors.New("down")
		_, err := f.search("gmail-1")
		f.untold(t, err)
	})
	// The model would otherwise be told to check a query Google never saw.
	t.Run("a refusal of Foundry's own blames no request", func(t *testing.T) {
		for _, body := range []string{`{"error":"invalid_request"}`, `{"error":"unauthorized_client"}`} {
			f := newFixture(t)
			f.google.TokenStatus, f.google.TokenBody = 400, body
			_, err := f.search("gmail-1")
			assert.Contains(t, refusal(t, err), "couldn't be read just now")
			assert.Empty(t, f.db.ended)
		}
	})
	t.Run("Google away ends nothing", func(t *testing.T) {
		f := newFixture(t)
		f.google.TokenStatus = 503
		_, err := f.search("gmail-1")
		assert.Contains(t, refusal(t, err), "try again later")
		assert.Empty(t, f.db.ended)
	})
}

// signsInDuring runs during as an access token is asked for.
type signsInDuring struct {
	gmailuser.Google
	during func()
}

func (g signsInDuring) AccessToken(ctx context.Context, refreshToken string) (string, error) {
	g.during()
	return g.Google.AccessToken(ctx, refreshToken)
}

// Each of Gmail's refusals is fixed words, that say what the person can do.
func TestGmailsRefusals(t *testing.T) {
	for words, answer := range map[string]gmailtest.Answer{
		"doesn't let this person's account": {Status: 403, Body: "private"}, "needs the person's approval": {Code: -32021, Message: "private"},
		"limit on reading mail": {Status: 429, Body: "private"}, "no such thread": {Status: 404, Body: "private"},
		"refused that request": {Status: 400, Body: "private"}, "couldn't be read just now": {Status: 500, Body: "private"},
	} {
		t.Run(words, func(t *testing.T) {
			f := newFixture(t)
			f.google.Tool = func(string, map[string]any) any { return answer }
			_, _, err := f.mail.Thread(context.Background(), "ws-1", "user-ada", "gmail-1", "18a", nil)
			said := refusal(t, err)
			assert.Contains(t, said, words)
			assert.NotContains(t, said, "private")
			assert.NotContains(t, err.Error(), "private")
			var cause gmail.Error
			assert.ErrorAs(t, err, &cause, "for the log")
		})
	}
}
