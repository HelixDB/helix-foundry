package model

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGmailConnectionValidate(t *testing.T) {
	good := GmailConnection{NewID: "gm1", WorkspaceID: "ws1", UserID: "user-ada", GoogleSub: "1234567890", Address: "ada@example.com"}
	assert.NoError(t, good.Validate())
	for name, change := range map[string]func(*GmailConnection){
		"no row":             func(c *GmailConnection) { c.NewID = "" },
		"no workspace":       func(c *GmailConnection) { c.WorkspaceID = "" },
		"no person":          func(c *GmailConnection) { c.UserID = "" },
		"a long person":      func(c *GmailConnection) { c.UserID = strings.Repeat("u", 65) },
		"no Google account":  func(c *GmailConnection) { c.GoogleSub = "" },
		"a long account":     func(c *GmailConnection) { c.GoogleSub = strings.Repeat("1", 256) },
		"an account of é":    func(c *GmailConnection) { c.GoogleSub = "é" },
		"no address":         func(c *GmailConnection) { c.Address = "" },
		"a long address":     func(c *GmailConnection) { c.Address = strings.Repeat("a", 321) },
		"an address of \xff": func(c *GmailConnection) { c.Address = "\xff" },
	} {
		bad := good
		change(&bad)
		assert.Error(t, bad.Validate(), name)
	}
}

func TestGmailLiveValidate(t *testing.T) {
	assert.NoError(t, GmailLive{Sealed: make([]byte, 1024), KeyID: "k"}.Validate())
	for name, bad := range map[string]GmailLive{
		"nothing sealed": {KeyID: "k"}, "too much": {Sealed: make([]byte, 1025), KeyID: "k"},
		"no key": {Sealed: []byte("x")}, "a long key id": {Sealed: []byte("x"), KeyID: strings.Repeat("k", 65)},
	} {
		assert.Error(t, bad.Validate(), name)
	}
}

// One sign-in's token never opens as another's.
func TestGmailTokenContext(t *testing.T) {
	assert.Equal(t, "gmail-user:gm1", GmailTokenContext("gm1"))
}
