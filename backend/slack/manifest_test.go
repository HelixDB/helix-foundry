package slack_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/slack"
)

// The apps are made from the manifests: each asks for exactly the scopes
// and events the bot needs under its stamp's flags (prod: unmentioned
// follow-ups on, the data connector off; dev: both on; members' own Slack
// sign-ins off on both), keeps token rotation and org-wide installs off,
// returns installs and sign-ins to its stamp's site, and sends Slack's
// requests to its stamp's door.
func TestManifests(t *testing.T) {
	for file, want := range map[string]struct {
		name, ingest string
		redirects    []any
		feed, follow bool
		// userSearch is the stamp's foundry.slack.user_search: zero is off.
		userSearch slack.SearchAPI
	}{
		"prod.yaml": {name: "Founder", ingest: "https://ingest.helix-db.com", redirects: []any{
			"https://foundry.helix-db.com/slack/installed", "https://foundry.helix-db.com/slack/connected"}, follow: true},
		"dev.yaml": {name: "Founder (dev)", ingest: "https://ingest.dev.helix-db.com", redirects: []any{
			"https://dev.foundry.helix-db.com/slack/installed", "https://local.foundry.helix-db.com:3000/slack/installed",
			"https://dev.foundry.helix-db.com/slack/connected", "https://local.foundry.helix-db.com:3000/slack/connected"}, feed: true, follow: true},
	} {
		t.Run(file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("manifest", file))
			require.NoError(t, err)
			m, err := yaml.Parser().Unmarshal(raw)
			require.NoError(t, err)
			get := func(path ...string) any {
				var v any = m
				for _, key := range path {
					obj, ok := v.(map[string]any)
					require.True(t, ok, "%v", path)
					v = obj[key]
				}
				return v
			}
			strs := func(path ...string) []string {
				var out []string
				for _, v := range get(path...).([]any) {
					out = append(out, v.(string))
				}
				return out
			}
			require.Equal(t, want.name, get("display_information", "name"))
			scopes, events := slack.Required(want.feed, want.follow)
			require.Equal(t, sorted(scopes), sorted(strs("oauth_config", "scopes", "bot")))
			// User scopes only where members sign in for Founder's search.
			if want.userSearch != (slack.SearchAPI{}) {
				require.Equal(t, sorted(want.userSearch.UserScopes()), sorted(strs("oauth_config", "scopes", "user")))
			} else {
				require.Nil(t, get("oauth_config", "scopes", "user"), "no user scopes")
			}
			require.Equal(t, sorted(events), sorted(strs("settings", "event_subscriptions", "bot_events")))
			require.Nil(t, get("settings", "event_subscriptions", "user_events"))
			require.Equal(t, false, get("settings", "token_rotation_enabled"))
			require.Equal(t, false, get("settings", "org_deploy_enabled"))
			require.Equal(t, false, get("settings", "socket_mode_enabled"))
			require.Equal(t, true, get("settings", "interactivity", "is_enabled"))
			require.Equal(t, want.ingest+"/v1/slack/events", get("settings", "event_subscriptions", "request_url"))
			require.Equal(t, want.ingest+"/v1/slack/interactivity", get("settings", "interactivity", "request_url"))
			require.Equal(t, want.redirects, get("oauth_config", "redirect_urls"))
			require.Nil(t, get("features", "assistant_view"), "agent_view replaces it")
			require.NotEmpty(t, get("features", "agent_view", "agent_description"))
			require.LessOrEqual(t, len(get("features", "agent_view", "agent_description").(string)), 300)
			require.LessOrEqual(t, len(get("features", "agent_view", "suggested_prompts").([]any)), 4)
			require.Equal(t, false, get("features", "app_home", "home_tab_enabled"))
			require.Equal(t, true, get("features", "app_home", "messages_tab_enabled"))
			require.Equal(t, []any{map[string]any{"name": "Ask Founder about this", "type": "message", "callback_id": slack.CallbackAskAbout,
				"description": "Ask Founder about this message"}}, get("features", "shortcuts"), "the message shortcut, which commands lets Slack show")
		})
	}
}

func sorted(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

// Required asks for the shortcut's scopes always, channel history for either
// flag, and the channel events for the data connector alone; it never asks
// for group DMs' history or a search scope, and its slices are the caller's
// own. FeedScopes
// are the same but the shortcut's.
func TestRequired(t *testing.T) {
	for _, c := range []struct {
		feed, follow bool
		scopes       []string
		events       []string
	}{
		{scopes: slices.Concat(slack.Scopes, slack.ShortcutScopes), events: slack.Subscriptions},
		{follow: true, scopes: slices.Concat(slack.Scopes, slack.ShortcutScopes, slack.HistoryScopes),
			events: slices.Concat(slack.Subscriptions, slack.MessageSubscriptions)},
		{feed: true, scopes: slices.Concat(slack.Scopes, slack.ShortcutScopes, slack.HistoryScopes),
			events: slices.Concat(slack.Subscriptions, slack.MessageSubscriptions, slack.ChannelSubscriptions)},
		{feed: true, follow: true, scopes: slices.Concat(slack.Scopes, slack.ShortcutScopes, slack.HistoryScopes),
			events: slices.Concat(slack.Subscriptions, slack.MessageSubscriptions, slack.ChannelSubscriptions)},
	} {
		scopes, events := slack.Required(c.feed, c.follow)
		require.Equal(t, c.scopes, scopes, "feed %v follow %v", c.feed, c.follow)
		require.Equal(t, c.events, events, "feed %v follow %v", c.feed, c.follow)
		require.Contains(t, scopes, "commands")
		feedScopes := slack.FeedScopes(c.feed, c.follow)
		require.Equal(t, slices.DeleteFunc(slices.Clone(scopes), func(s string) bool { return s == "commands" }), feedScopes)
		require.NotContains(t, scopes, "mpim:history")
		for _, scope := range scopes {
			require.False(t, strings.HasPrefix(scope, "search:"), "an install asks for no search scope: %s", scope)
		}
		require.NotContains(t, events, "message.mpim")
		require.Len(t, slices.Compact(sorted(events)), len(events), "no event twice")
		scopes[0], events[0], feedScopes[0] = "changed", "changed", "changed"
		require.NotEqual(t, "changed", slack.Scopes[0])
		require.NotEqual(t, "changed", slack.Subscriptions[0])
	}
}

func ExampleRequired() {
	scopes, events := slack.Required(false, true)
	fmt.Println(scopes[len(scopes)-2:], events[len(events)-2:])
	// Output:
	// [channels:history groups:history] [message.channels message.groups]
}
