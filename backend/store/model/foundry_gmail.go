package model

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// GmailThreadKept is how long after its first read a Founder thread that
	// read its person's Gmail is kept: SweepFoundryGmail then erases it.
	// Google's terms for its MCP servers bound how long what they return may
	// be kept.
	GmailThreadKept = 30 * 24 * time.Hour
	// GmailEndedKept is how long a sign-in Google ended waits for its person
	// to sign in again before it, and the threads that read through it, go.
	GmailEndedKept = 7 * 24 * time.Hour
)

// GmailTokenContext is the context the sign-in id's refresh token is sealed
// under, so no other secret, nor another sign-in's, opens as it.
func GmailTokenContext(id string) string { return "gmail-user:" + id }

// GmailAccount is a person's own Google sign-in in a workspace, which Founder
// reads their Gmail with as them. ID is its row's, kept while they sign in
// again with the same Google account (GoogleSub) and never given to another:
// a thread that read mail names it (FoundryAgentThread.MailRead).
type GmailAccount struct {
	ID          string
	WorkspaceID string
	UserID      string
	// GoogleSub is Google's id of the account, and Address its email
	// address, which only this person is ever shown.
	GoogleSub   string
	Address     string
	ConnectedAt time.Time
	Status      GmailStatus
}

// GmailStatus is what a sign-in is: GmailLive or GmailEnded.
type GmailStatus interface{ gmailStatus() }

// GmailLive is a sign-in that reads mail: its refresh token, sealed under
// KeyID with GmailTokenContext. It never leaves the backend.
type GmailLive struct {
	Sealed []byte
	KeyID  string
}

// GmailEnded is a sign-in Google refused at At: its token is gone.
type GmailEnded struct{ At time.Time }

func (GmailLive) gmailStatus()  {}
func (GmailEnded) gmailStatus() {}

// Validate checks a token before it is stored.
func (l GmailLive) Validate() error {
	if len(l.Sealed) == 0 || len(l.Sealed) > 1024 || l.KeyID == "" || len(l.KeyID) > 64 {
		return fmt.Errorf("a Gmail token is sealed, at most 1024 bytes, under a key id")
	}
	return nil
}

// GmailConnection is a sign-in Google just confirmed, to keep
// (ConnectFoundryGmail): NewID is its row's id unless the person signed in
// again with the Google account they had.
type GmailConnection struct {
	NewID       string
	WorkspaceID string
	UserID      string
	GoogleSub   string
	Address     string
}

// Validate checks a sign-in before it is stored.
func (c GmailConnection) Validate() error {
	ascii := func(s string) bool { return strings.IndexFunc(s, func(r rune) bool { return r <= ' ' || r > '~' }) < 0 }
	switch {
	case c.NewID == "" || c.WorkspaceID == "" || c.UserID == "" || len(c.UserID) > 64:
		return fmt.Errorf("a Gmail sign-in names its row, its workspace and its person")
	case c.GoogleSub == "" || len(c.GoogleSub) > 255 || !ascii(c.GoogleSub):
		return fmt.Errorf("a Gmail sign-in names its Google account's id")
	case c.Address == "" || !utf8.ValidString(c.Address) || utf8.RuneCountInString(c.Address) > 320:
		return fmt.Errorf("a Gmail sign-in names its address, at most 320 characters")
	}
	return nil
}

// GmailState is a sign-in a person started and hasn't finished: the SHA-256
// of its OAuth state, spent once by them in the same workspace, and the PKCE
// verifier its code is exchanged with.
type GmailState struct {
	StateHash   string
	WorkspaceID string
	UserID      string
	Verifier    string
}

// FoundryThreadMailRead is that a thread read its person's Gmail: through
// which sign-in (GmailAccount.ID), and when it first did.
type FoundryThreadMailRead struct {
	AccountID string
	At        time.Time
}

// DeletesAt is when the thread is erased, unless its sign-in goes first.
func (r FoundryThreadMailRead) DeletesAt() time.Time { return r.At.Add(GmailThreadKept) }
