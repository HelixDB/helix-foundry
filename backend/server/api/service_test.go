package api

import (
	"bytes"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
)

// A hosted API with foundry.slack on refuses to start without a way to read
// users' emails, which linking a Slack account compares; with one, with
// Slack off, or on a standalone install (whose front end refuses every Slack
// method) it starts.
func TestNewSlackNeedsEmails(t *testing.T) {
	build := func(slack, local bool, emails UserEmails) error {
		cfg := config.Defaults()
		cfg.Foundry.AI.Default = config.AIDefault{Provider: "anthropic", APIKey: "sk-ant-helix-0123456789", Models: config.AIModels{
			Draft: "claude-opus-5-5", Ask: "claude-sonnet-5-5", Extract: "claude-haiku-5-5", Verify: "claude-sonnet-5-5"}}
		cfg.Foundry.Slack.Enabled = slack
		cfg.Host.Local = local
		s, err := New(Deps{Cfg: &cfg, DB: foundrystore.Unimplemented{}, Emails: emails})
		if err == nil {
			require.NoError(t, s.Close())
		}
		return err
	}
	err := build(true, false, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Deps.Emails")
	assert.NoError(t, build(true, false, slackPeople{}), "hosted, with emails")
	assert.NoError(t, build(false, false, nil), "Slack off")
	assert.NoError(t, build(true, true, nil), "a standalone install")
}

// An API that offers anyone Gmail refuses to start without what a sign-in
// needs: who the members are, and the keyring its token is sealed with.
func TestNewGmailNeedsPeopleAndKeys(t *testing.T) {
	build := func(people ports.People, keyed bool, workspaces ...string) error {
		cfg := config.Defaults()
		cfg.Foundry.AI.Default = config.AIDefault{Provider: "anthropic", APIKey: "sk-ant-helix-0123456789", Models: config.AIModels{
			Draft: "claude-opus-5-5", Ask: "claude-sonnet-5-5", Extract: "claude-haiku-5-5", Verify: "claude-sonnet-5-5"}}
		cfg.Foundry.Gmail.Workspaces = workspaces
		if keyed {
			cfg.Foundry.Connectors.CurrentKeyID = "k1"
			cfg.Foundry.Connectors.CurrentKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
		}
		s, err := New(Deps{Cfg: &cfg, DB: foundrystore.Unimplemented{}, People: people})
		if err == nil {
			require.NoError(t, s.Close())
		}
		return err
	}
	assert.NoError(t, build(slackPeople{}, true, "ws-1"))
	assert.ErrorContains(t, build(nil, true, "ws-1"), "Deps.People")
	assert.ErrorContains(t, build(slackPeople{}, false, "ws-1"), "no connector keyring")
	assert.NoError(t, build(nil, false), "off")
}
