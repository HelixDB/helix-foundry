package config

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// SlackUserSearch is foundry.slack.user_search: the Slack Web API method
// Founder searches Slack with as each member (package slack's SearchAPI, by
// its method's name), or off. A member's sign-in is to the method in force
// when they connected, so changing it has them connect again.
type SlackUserSearch string

const (
	// SlackUserSearchOff offers no member a Slack sign-in.
	SlackUserSearchOff SlackUserSearch = ""
	// SlackUserSearchLegacy is search.messages, which any app may call.
	SlackUserSearchLegacy SlackUserSearch = "search.messages"
	// SlackUserSearchRealtime is assistant.search.context, Slack's Real-time
	// Search, which only an app Slack lists in its Marketplace may call.
	SlackUserSearchRealtime SlackUserSearch = "assistant.search.context"
)

// SlackConfig is Helix's own Slack app, Helix Foundry (foundry.slack),
// which brings the Assistant (foundry.agent) to Slack: owners and admins
// install it into their Slack workspace by OAuth, people link their Slack
// accounts to their Foundry ones, and the foundry-slack-worker turns their
// mentions and direct messages into the Assistant's turns and posts what
// those say. Slack reaches it through the foundry-events door
// (EventsEndpointConfig.Slack), which holds no secret: the API verifies
// every request with SigningSecret.
//
// Off unless enabled: the door answers Slack's routes not found, the API
// refuses its methods and the worker idles. Who reads what: the API and the
// worker need the app's identity and secrets (hosted; Validate), the worker
// its own settings, and the door only Enabled and Relay.Enabled.
type SlackConfig struct {
	Enabled bool `koanf:"enabled"`
	// InstallAllowlist is the Foundry workspaces that may add the app, until
	// Slack authorizes its commercial distribution; empty lets every
	// workspace (InstallAllowed).
	InstallAllowlist []string `koanf:"install_allowlist"`
	// ClientID and AppID name the stamp's Slack app; they are not secret.
	ClientID string `koanf:"client_id"`
	AppID    string `koanf:"app_id"`
	// ClientSecret exchanges an install's code for its bot token and
	// uninstalls it; SigningSecret verifies Slack's requests. Both are
	// secrets (HELIX_FOUNDRY__SLACK__CLIENT_SECRET,
	// HELIX_FOUNDRY__SLACK__SIGNING_SECRET), held by a hosted deployment
	// only: a standalone install reaches Slack through Helix's relay.
	ClientSecret  string `koanf:"client_secret"`
	SigningSecret string `koanf:"signing_secret"`
	// SiteURL is the Foundry site's origin, such as
	// https://foundry.helix-db.com: Slack returns an install to its
	// /slack/installed, link prompts open its /slack/link, and only links
	// under it show as links in Slack.
	SiteURL string `koanf:"site_url"`
	// HTTP is the worker's health listener.
	HTTP ServiceHTTPConfig `koanf:"http"`
	// PollInterval is how often the worker claims Slack's messages and
	// reads the turns it follows.
	PollInterval time.Duration `koanf:"poll_interval"`
	// Lease is how long a claimed message or followed turn stays the
	// worker's without a renewal; a follow renews it on every read, a
	// message's claim never: at least MinSlackLease.
	Lease time.Duration `koanf:"lease"`
	// Concurrency is how many messages and follows one worker handles at
	// once.
	Concurrency int `koanf:"concurrency"`
	// MaxAttempts caps a message's attempts to start its turn;
	// RetryBackoff is the wait before the next, doubling.
	MaxAttempts  int           `koanf:"max_attempts"`
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// APIShare is the share of each of Slack's rate limits (per app, Slack
	// workspace and method) one worker uses: 1 over the worker's replicas.
	APIShare float64 `koanf:"api_share"`
	// BusyWait is how long a message waits on a thread whose turn is still
	// running before it is turned away: at least a turn's attempt
	// (AssistantConfig.AttemptTimeout).
	BusyWait time.Duration `koanf:"busy_wait"`
	// Retention is how long Slack's data stays.
	Retention SlackRetentionConfig `koanf:"retention"`
	// Feed is the Slack data connector on the app's install, and Follow the
	// bot's answers to replies that don't mention it. Either one makes the
	// app read channel messages (ReadsHistory). Both are off on hosted until
	// Slack confirms in writing that the app may keep copies of them.
	Feed   SlackFeedConfig   `koanf:"feed"`
	Follow SlackFollowConfig `koanf:"follow"`
	// Backfill paces the worker's reads of a feed's history from Slack.
	Backfill SlackBackfillConfig `koanf:"backfill"`
	// Relay bounds what hosted holds of a relayed install's feed until the
	// install takes it.
	Relay SlackRelayConfig `koanf:"relay"`
	// Bot bounds an install's shared bot (bot mode).
	Bot SlackBotConfig `koanf:"bot"`
	// UserSearch lets each workspace member connect their own Slack account
	// to the install so Founder can search Slack as them, live, in their own
	// threads (foundry.slack.user_search), and names the Slack method it
	// searches with (slack.SearchAPI): off by default; a hosted
	// deployment's only: a standalone install's Slack is Helix's relay.
	UserSearch SlackUserSearch `koanf:"user_search"`
}

// SlackBotConfig bounds an install's shared bot, which a whole Slack
// workspace talks to as one principal (foundry.slack.bot).
type SlackBotConfig struct {
	// PerHour is how many messages the bot may send Founder in an hour, in
	// place of foundry.agent.per_hour, which bounds one person.
	PerHour int `koanf:"per_hour"`
	// PerUserPerHour is how many of them one Slack user may ask in an hour.
	PerUserPerHour int `koanf:"per_user_per_hour"`
	// ProposalTTL is how long an action the bot proposes waits for an owner
	// or admin to run it: at most MaxSlackThreadRetention, the longest its
	// thread is kept.
	ProposalTTL time.Duration `koanf:"proposal_ttl"`
}

// ReadsHistory reports whether the app reads channel messages, as the
// feed or the bot's follow-ups need: only then does it ask Slack for
// history scopes and message events.
func (s SlackConfig) ReadsHistory() bool {
	return s.Feed.Enabled || s.Follow.Enabled
}

// SlackFeedConfig is the Slack data connector whose credential is the
// app's install (foundry.slack.feed): Slack's events about the channels the
// bot is in are buffered (foundry_slack_feed), folded into a mirror of each
// channel-day, and synced from it into the connector's rows and documents.
type SlackFeedConfig struct {
	Enabled bool `koanf:"enabled"`
	// Spacing is how long after a buffer's first waiting row its connector
	// syncs, so a burst syncs once.
	Spacing time.Duration `koanf:"spacing"`
	// ReadBudget bounds one fold of the buffer; past it the connector syncs
	// again at once.
	ReadBudget SlackFeedReadBudget `koanf:"read_budget"`
	// MaxBufferedRows is how many rows may wait to be folded per connector;
	// past it a batch is recorded as a gap, for the backfill to read again.
	MaxBufferedRows int `koanf:"max_buffered_rows"`
	// BackendInFlight is how many channel messages one API replica takes
	// at once; past it it refuses at once rather than wait, so mentions and
	// clicks keep their database connections: at most
	// MaxSlackFeedBackendInFlight.
	BackendInFlight int `koanf:"backend_in_flight"`
	// DirectoryEvery is how often a sync lists the team's users, channels
	// and members again: at least 5 minutes.
	DirectoryEvery time.Duration `koanf:"directory_every"`
	// RedocumentEvery is how often a closed day that keeps changing (its
	// threads' replies) offers its document again: at least an hour.
	RedocumentEvery time.Duration `koanf:"redocument_every"`
	// CloseAt is how long after midnight UTC yesterday's days close: at
	// least MinSlackFeedCloseAt, past Slack's last retry of an event.
	CloseAt time.Duration `koanf:"close_at"`
	// GapThreadLookback is how long before a gap a thread's latest reply
	// may be for the backfill to read its replies again too.
	GapThreadLookback time.Duration `koanf:"gap_thread_lookback"`
	// OrphanRetention is how long a feed whose install is gone keeps its
	// data before it is deleted.
	OrphanRetention time.Duration `koanf:"orphan_retention"`
}

// SlackFeedReadBudget bounds one fold of a feed's buffer, by its rows and
// their payloads' bytes: Bytes is at least SlackEventsBodyBytes, so the
// largest row always fits.
type SlackFeedReadBudget struct {
	Rows  int   `koanf:"rows"`
	Bytes int64 `koanf:"bytes"`
}

// SlackFollowConfig is the bot's answers to replies in a thread that don't
// mention it (foundry.slack.follow): taken only while the bot posted last
// there, apart from the person replying, within Window.
type SlackFollowConfig struct {
	Enabled bool `koanf:"enabled"`
	// Window is how long after the bot's last post in a thread a reply
	// reaches it unmentioned: at most foundry.slack.retention.threads.
	Window time.Duration `koanf:"window"`
}

// SlackBackfillConfig paces the foundry-slack-worker's reads of a feed's
// history (conversations.history and conversations.replies), which Slack
// allows an app outside its Marketplace once a minute per method and
// workspace, 15 messages a page. The slots are shared by every replica;
// for a relayed install, hosted's values bind and a local install's can
// only narrow them.
type SlackBackfillConfig struct {
	// HistoryPerMinute and RepliesPerMinute are each method's calls a
	// minute per Slack workspace: 1 to 50.
	HistoryPerMinute int `koanf:"history_per_minute"`
	RepliesPerMinute int `koanf:"replies_per_minute"`
	// PageLimit is the messages a call asks for: 1 to 999.
	PageLimit int `koanf:"page_limit"`
	// RepliesDays is how many of the newest days have their threads'
	// replies read: 1 to MaxSlackAppHistoryDays.
	RepliesDays int `koanf:"replies_days"`
	// GapCallsPerDay caps the calls a connector spends repairing gaps a day;
	// past it a gap's days are published as missing messages. 0 repairs none.
	GapCallsPerDay int `koanf:"gap_calls_per_day"`
	// MaxAttempts caps a read's attempts after errors; RetryBackoff is the
	// wait before the next, doubling.
	MaxAttempts  int           `koanf:"max_attempts"`
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// PollInterval is how often the worker looks for reads due.
	PollInterval time.Duration `koanf:"poll_interval"`
}

// SlackRelayConfig is hosted's relay (foundry.slack.relay): standalone
// installs linked to a Helix workspace, whose Slack requests hosted holds
// until they claim them, and whose calls to Slack it makes for them, as
// their installs (relayed installs). Off unless Enabled: the door answers
// its routes not found and the API refuses its methods.
type SlackRelayConfig struct {
	Enabled bool `koanf:"enabled"`
	// ClaimWait is the longest a claim waits for something to arrive: at
	// most MaxSlackRelayClaimWait, within the door's call. ClaimPoll is how
	// often it looks meanwhile, a plain indexed read: at most ClaimWait.
	ClaimWait time.Duration `koanf:"claim_wait"`
	ClaimPoll time.Duration `koanf:"claim_poll"`
	// DeliveryTTL is how long a bot's request (a mention, a message, a
	// click) waits for its install before it expires unanswered.
	DeliveryTTL time.Duration `koanf:"delivery_ttl"`
	// CallsPerMinute caps one link's calls to Slack on one API replica, an
	// abuse cap beside Slack's own limits; MaxCallBytes caps one call's
	// body: from MinSlackRelayCallBytes to MaxSlackRelayCallBytes.
	CallsPerMinute int   `koanf:"calls_per_minute"`
	MaxCallBytes   int64 `koanf:"max_call_bytes"`
	// What follows bounds the channel messages hosted holds for a relayed
	// install until it claims them.
	// FeedTTL is how long a row waits to be claimed before it is deleted
	// and recorded as a gap.
	FeedTTL time.Duration `koanf:"feed_ttl"`
	// FeedBatch and FeedBatchBytes bound one claim's rows: FeedBatchBytes
	// is at least SlackEventsBodyBytes, so the largest row always fits.
	FeedBatch      int   `koanf:"feed_batch"`
	FeedBatchBytes int64 `koanf:"feed_batch_bytes"`
	// FeedMaxRows is how many rows may wait per install; past it a row is
	// recorded as a gap instead.
	FeedMaxRows int `koanf:"feed_max_rows"`
}

// MaxSlackRelayClaimWait bounds foundry.slack.relay.claim_wait: a claim is
// one unary call, which the door and the load balancers in front hold open.
const MaxSlackRelayClaimWait = 20 * time.Second

// The bounds of foundry.slack.relay.max_call_bytes: a message the bot posts
// (50 blocks of 3,000 characters, with its JSON) fits the least; the most is
// what the door reads of a call.
const (
	MinSlackRelayCallBytes = 16 << 10
	MaxSlackRelayCallBytes = 1 << 20
)

// MaxSlackAppHistoryDays bounds the history the app reads for a feed:
// Slack's free plans keep 90 days, and data from them mustn't stay
// reachable longer.
const MaxSlackAppHistoryDays = 90

// MaxSlackFeedBackendInFlight bounds foundry.slack.feed.backend_in_flight:
// half the 25 connections each replica's database pool opens (a standalone
// install's, and hosted's db.max_open by default), so channel messages
// never hold the connections mentions and clicks need.
const MaxSlackFeedBackendInFlight = 25 / 2

// MinSlackFeedCloseAt bounds foundry.slack.feed.close_at from below: Slack
// retries an event at once, a minute later and five minutes later, so a day
// closed earlier may still be sent one of its messages.
const MinSlackFeedCloseAt = 6 * time.Minute

// SlackRetentionConfig is how long Foundry keeps what came from Slack, as
// little as it can (Slack's API terms): a message's text leaves its intake
// row once handled, whatever these say.
type SlackRetentionConfig struct {
	// Threads is how long after its last message an Assistant thread
	// started from Slack keeps its text: at most MaxSlackThreadRetention.
	Threads time.Duration `koanf:"threads"`
	// Intake is how long a handled message's row stays, so Slack's retries
	// of it are known: at least MinSlackIntakeRetention.
	Intake time.Duration `koanf:"intake"`
	// Replies is how long a reply's row stays after its turn ended.
	Replies time.Duration `koanf:"replies"`
}

// MaxSlackThreadRetention bounds foundry.slack.retention.threads: the
// Slack app's listing and Foundry's privacy policy promise that text from
// Slack is gone 30 days after a thread's last message.
const MaxSlackThreadRetention = 30 * 24 * time.Hour

// MinSlackLease bounds foundry.slack.lease from below. A message's claim is
// never renewed, and a card's Run waits for its action for up to
// model.FoundryAgentExecutingFor, around which come the session and Slack's
// calls (10 s each at most): a claim that ran out meanwhile would be handled
// again by another worker, and its reply lost or posted twice.
const MinSlackLease = model.FoundryAgentExecutingFor + time.Minute

// MinSlackIntakeRetention bounds foundry.slack.retention.intake from below:
// Slack retries an event for minutes after it is sent, and a retry whose
// row is gone would be taken as a new message.
const MinSlackIntakeRetention = time.Hour

// The foundry-events door's caps on Slack's request bodies, by route:
// Slack's own payloads, which the app doesn't choose. The Slack gate
// (EventsEndpointConfig.Slack) weighs a body of unknown length as the
// larger.
const (
	SlackEventsBodyBytes        = 512 << 10
	SlackInteractivityBodyBytes = 1 << 20
)

// InstallAllowed reports whether the Foundry workspace workspaceID may add
// the Slack app: any workspace while InstallAllowlist is empty, else those
// it lists.
func (s SlackConfig) InstallAllowed(workspaceID string) bool {
	return len(s.InstallAllowlist) == 0 || slices.Contains(s.InstallAllowlist, workspaceID)
}

// validate checks what the roles read of an enabled app: the app's
// identity and secrets where the API or the worker runs hosted (a
// standalone install holds none: validateLocal), the feed's, the
// follow-ups', the backfill's and the relay's where they are on and the
// API or a worker reads them, and the worker's own settings where it runs.
// The feed and the follow-ups need the app on, whatever the roles. The door
// reads Enabled alone. agent is foundry.agent, whose turns a message waits
// on.
func (s SlackConfig) validate(roles Roles, local bool, agent AssistantConfig) error {
	if !s.Enabled {
		if s.ReadsHistory() {
			return fmt.Errorf("foundry.slack.feed.enabled and foundry.slack.follow.enabled need foundry.slack.enabled")
		}
		if s.UserSearch != SlackUserSearchOff {
			return fmt.Errorf("foundry.slack.user_search needs foundry.slack.enabled")
		}
		return nil
	}
	if !slices.Contains([]SlackUserSearch{SlackUserSearchOff, SlackUserSearchLegacy, SlackUserSearchRealtime}, s.UserSearch) {
		return fmt.Errorf("foundry.slack.user_search is %q, %q or empty (off): not %q", SlackUserSearchLegacy, SlackUserSearchRealtime, s.UserSearch)
	}
	if (roles.API || roles.SlackWorker) && !local {
		for _, required := range []struct{ name, value string }{
			{"client_id", s.ClientID}, {"app_id", s.AppID}, {"client_secret", s.ClientSecret}, {"signing_secret", s.SigningSecret},
		} {
			if strings.TrimSpace(required.value) == "" {
				return fmt.Errorf("foundry.slack.%s must be set when foundry.slack is enabled", required.name)
			}
		}
		switch origin, err := validatedApplicationOrigin(s.SiteURL); {
		case s.SiteURL == "":
			return fmt.Errorf("foundry.slack.site_url must be set when foundry.slack is enabled: the Foundry site's origin, such as https://foundry.helix-db.com")
		case err != nil:
			return fmt.Errorf("foundry.slack.site_url: %w", err)
		case origin != s.SiteURL:
			return fmt.Errorf("foundry.slack.site_url %q must be an origin, such as https://foundry.helix-db.com, with no path", s.SiteURL)
		}
		for i, id := range s.InstallAllowlist {
			switch {
			case strings.TrimSpace(id) != id || id == "":
				return fmt.Errorf("foundry.slack.install_allowlist[%d] %q must be a workspace id, with no spaces", i, id)
			case slices.Contains(s.InstallAllowlist[:i], id):
				return fmt.Errorf("foundry.slack.install_allowlist lists %q twice", id)
			}
		}
	}
	// The relay is hosted's: the API claims and calls for linked installs,
	// the Slack worker tells their conversations when they are offline.
	if (roles.API || roles.SlackWorker) && !local && s.Relay.Enabled {
		switch r := s.Relay; {
		case r.ClaimWait <= 0 || r.ClaimWait > MaxSlackRelayClaimWait:
			return fmt.Errorf("foundry.slack.relay.claim_wait is %s; it must be above 0 and at most %s", r.ClaimWait, MaxSlackRelayClaimWait)
		case r.ClaimPoll <= 0 || r.ClaimPoll > r.ClaimWait:
			return fmt.Errorf("foundry.slack.relay.claim_poll is %s; it must be above 0 and at most claim_wait (%s)", r.ClaimPoll, r.ClaimWait)
		case r.DeliveryTTL <= 0 || r.CallsPerMinute < 1:
			return fmt.Errorf("foundry.slack.relay delivery_ttl and calls_per_minute must be positive")
		case r.MaxCallBytes < MinSlackRelayCallBytes || r.MaxCallBytes > MaxSlackRelayCallBytes:
			return fmt.Errorf("foundry.slack.relay.max_call_bytes is %d; it must be from %d to %d", r.MaxCallBytes, MinSlackRelayCallBytes,
				MaxSlackRelayCallBytes)
		}
	}
	// Bot mode is hosted only: the API bounds its turns, the agent worker
	// its proposals, the Slack worker its people.
	if (roles.API || roles.AgentWorker || roles.SlackWorker) && !local {
		switch b := s.Bot; {
		case b.PerHour < 1 || b.PerUserPerHour < 1:
			return fmt.Errorf("foundry.slack.bot per_hour and per_user_per_hour must be positive")
		case b.ProposalTTL <= 0 || b.ProposalTTL > MaxSlackThreadRetention:
			return fmt.Errorf("foundry.slack.bot.proposal_ttl is %s; it must be above 0 and at most %s, while its thread may be kept",
				b.ProposalTTL, MaxSlackThreadRetention)
		}
	}
	// Channel messages reach the API, the sync worker folds them and the
	// Slack worker reads history and sweeps: each checks all of it, the
	// relay's too (a standalone install's are never read).
	if (roles.API || roles.SyncWorker || roles.SlackWorker) && s.ReadsHistory() {
		f, b, rl := s.Feed, s.Backfill, s.Relay
		switch {
		case f.BackendInFlight < 1 || f.BackendInFlight > MaxSlackFeedBackendInFlight:
			return fmt.Errorf("foundry.slack.feed.backend_in_flight is %d; it must be from 1 to %d, half a replica's database connections",
				f.BackendInFlight, MaxSlackFeedBackendInFlight)
		case s.Follow.Enabled && (s.Follow.Window <= 0 || s.Follow.Window > s.Retention.Threads):
			return fmt.Errorf("foundry.slack.follow.window is %s; it must be above 0 and at most foundry.slack.retention.threads (%s), while the thread is kept",
				s.Follow.Window, s.Retention.Threads)
		case rl.FeedTTL <= 0 || rl.FeedBatch < 1 || rl.FeedMaxRows < 1:
			return fmt.Errorf("foundry.slack.relay feed_ttl, feed_batch and feed_max_rows must be positive")
		case rl.FeedBatchBytes < SlackEventsBodyBytes:
			return fmt.Errorf("foundry.slack.relay.feed_batch_bytes is %d; it must be at least %d, or the largest row is never delivered",
				rl.FeedBatchBytes, SlackEventsBodyBytes)
		case !f.Enabled:
			// The rest is the feed's alone.
		case f.Spacing <= 0 || f.ReadBudget.Rows < 1 || f.MaxBufferedRows < 1 || f.GapThreadLookback < 0 || f.OrphanRetention <= 0:
			return fmt.Errorf("foundry.slack.feed spacing, read_budget.rows, max_buffered_rows and orphan_retention must be positive, and gap_thread_lookback not negative")
		case f.ReadBudget.Bytes < SlackEventsBodyBytes:
			return fmt.Errorf("foundry.slack.feed.read_budget.bytes is %d; it must be at least %d, or the largest row is never folded",
				f.ReadBudget.Bytes, SlackEventsBodyBytes)
		case f.DirectoryEvery < 5*time.Minute:
			return fmt.Errorf("foundry.slack.feed.directory_every is %s; it must be at least 5m0s", f.DirectoryEvery)
		case f.RedocumentEvery < time.Hour:
			return fmt.Errorf("foundry.slack.feed.redocument_every is %s; it must be at least 1h0m0s", f.RedocumentEvery)
		case f.CloseAt < MinSlackFeedCloseAt || f.CloseAt >= 24*time.Hour:
			return fmt.Errorf("foundry.slack.feed.close_at is %s; it must be from %s, past Slack's last retry, to under 24h after midnight UTC",
				f.CloseAt, MinSlackFeedCloseAt)
		case b.HistoryPerMinute < 1 || b.HistoryPerMinute > 50 || b.RepliesPerMinute < 1 || b.RepliesPerMinute > 50:
			return fmt.Errorf("foundry.slack.backfill history_per_minute and replies_per_minute must be from 1 to 50")
		case b.PageLimit < 1 || b.PageLimit > 999:
			return fmt.Errorf("foundry.slack.backfill.page_limit is %d; it must be from 1 to 999", b.PageLimit)
		case b.RepliesDays < 1 || b.RepliesDays > MaxSlackAppHistoryDays:
			return fmt.Errorf("foundry.slack.backfill.replies_days is %d; it must be from 1 to %d", b.RepliesDays, MaxSlackAppHistoryDays)
		case b.GapCallsPerDay < 0 || b.MaxAttempts < 1 || b.RetryBackoff <= 0 || b.PollInterval <= 0:
			return fmt.Errorf("foundry.slack.backfill max_attempts, retry_backoff and poll_interval must be positive, and gap_calls_per_day not negative")
		}
	}
	if !roles.SlackWorker {
		return nil
	}
	r := s.Retention
	switch {
	case s.HTTP.Listen == "":
		return fmt.Errorf("foundry.slack.http.listen must be set when 'foundry-slack-worker' is in tasks")
	case s.PollInterval <= 0 || s.Concurrency < 1 || s.MaxAttempts < 1 || s.RetryBackoff <= 0:
		return fmt.Errorf("foundry.slack poll_interval, concurrency, max_attempts and retry_backoff must be positive")
	case s.Lease < MinSlackLease:
		return fmt.Errorf("foundry.slack.lease is %s; it must be at least %s, past a card's run and the Slack calls around it", s.Lease, MinSlackLease)
	case !(s.APIShare > 0 && s.APIShare <= 1):
		// Written so NaN is refused too.
		return fmt.Errorf("foundry.slack.api_share is %v; it must be above 0 and at most 1", s.APIShare)
	case s.BusyWait < agent.AttemptTimeout():
		return fmt.Errorf("foundry.slack.busy_wait %s must be at least a turn's attempt, foundry.agent.max_wall_secs plus a minute (%s)",
			s.BusyWait, agent.AttemptTimeout())
	case r.Threads <= 0 || r.Threads > MaxSlackThreadRetention:
		return fmt.Errorf("foundry.slack.retention.threads is %s; it must be above 0 and at most %s", r.Threads, MaxSlackThreadRetention)
	case r.Intake < MinSlackIntakeRetention:
		return fmt.Errorf("foundry.slack.retention.intake is %s; it must be at least %s, past Slack's retries", r.Intake, MinSlackIntakeRetention)
	case r.Replies <= 0:
		return fmt.Errorf("foundry.slack.retention.replies must be positive")
	}
	return nil
}
