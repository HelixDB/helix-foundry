// Package foundryslackworker runs Helix Foundry's Slack bot (package
// slackbot, foundry.slack): it handles what Slack sent, which the API
// recorded in intake, follows the Founder turns it started into Slack, and
// sweeps (uninstalls Slack wasn't told of, Slack-born threads past their
// retention, rows Slack's terms let go, data connectors of removed
// installs). With the Slack data connector on (foundry.slack.feed), it also
// reads its feeds' history from Slack (the backfill), flips staged switches
// and closes yesterday's days. Off (foundry.slack.enabled false) it only
// serves its health listener, so a host may list it everywhere.
//
// Messages and follows run on slots of their own, so turns being followed
// never hold messages back: foundry.slack.concurrency messages at once, and
// followsPerSlot times as many follows, each a goroutine that mostly waits
// for its next read.
package foundryslackworker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"go.uber.org/dig"

	"github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/internal/objectstore"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/server/endpoint"
	"github.com/helixdb/helix-foundry/backend/server/workers/kit"
	"github.com/helixdb/helix-foundry/backend/slack"
	"github.com/helixdb/helix-foundry/backend/slack/slackbot"
	"github.com/helixdb/helix-foundry/backend/store"
)

// Name is the task's name in a host's task list.
const Name = "foundry-slack-worker"

const (
	// sweepEvery is how often the worker sweeps.
	sweepEvery = 30 * time.Second
	// followsPerSlot is how many follows the worker runs per message slot:
	// a follow waits for its turn most of its life.
	followsPerSlot = 4
	// stopWait bounds a stop: follows give their replies back at once.
	stopWait = 15 * time.Second
)

// Deps is what the worker needs from its host.
type Deps struct {
	dig.In

	Cfg    *config.Config
	Logger *slog.Logger
	Health endpoint.Health `optional:"true"`
	DB     store.Store     `optional:"true"`
	// Sessions opens a linked person's session, whose Founder API the bot
	// calls as them; required while foundry.slack is on.
	Sessions integration.SessionHost `optional:"true"`
	// AWS reaches the data bucket that holds the feeds' day mirror
	// (foundry.sync.data_bucket), hosted with foundry.slack.feed on.
	AWS aws.Config `optional:"true"`
	// Objects is that bucket when the host keeps it elsewhere than S3;
	// nil, it is the S3 store AWS reaches.
	Objects *objectstore.Store `optional:"true"`
	// People says who owns or administers a workspace: bot mode's
	// approvers. Without it no one approves a bot's proposals.
	People ports.People `optional:"true"`
	// Databases says whose a database is, for a create_ontology proposal
	// on one; without it such a proposal is refused at Review.
	Databases ports.Databases `optional:"true"`
	// BotCredentials revokes the keys of revoked installs' bots, hosted,
	// where bot mode makes them; without it they stay, locked, until
	// revoked by hand.
	BotCredentials ports.BotCredentials `optional:"true"`
	// Relayed reaches Slack through Helix's relay: a standalone install's
	// (package local/relay), whose installs hold no token here. Nil hosted.
	Relayed *slackbot.Relayed `optional:"true"`
}

// bot is what the worker runs: *slackbot.Bot.
type bot interface {
	NextIntake(ctx context.Context) (func(context.Context), error)
	NextFollow(ctx context.Context) (func(context.Context), error)
	Sweep(ctx context.Context)
	Backfill(ctx context.Context)
}

// Task runs the bot on its slots.
type Task struct {
	deps    Deps
	cfg     config.SlackConfig
	bot     bot
	worker  kit.Worker
	intake  chan struct{}
	follows chan struct{}
	running sync.WaitGroup
}

// New is the worker on d's store and sessions, with Slack's Web API paced
// at foundry.slack.api_share of its limits and installs' tokens opened with
// the connectors' keyring, or, on a standalone install, called through
// Helix's relay (Deps.Relayed); with the feed on, the feeds' mirror in the
// data bucket.
func New(d Deps) (*Task, error) {
	cfg := d.Cfg.Foundry.Slack
	slots := max(cfg.Concurrency, 1)
	t := &Task{deps: d, cfg: cfg, intake: make(chan struct{}, slots), follows: make(chan struct{}, slots*followsPerSlot)}
	if !cfg.Enabled {
		return t, nil
	}
	if d.DB == nil || d.Sessions == nil {
		return nil, errors.New("foundry-slack-worker: the store and a session host are required while foundry.slack.enabled")
	}
	keys, err := connector.NewKeyring(d.Cfg.Foundry.Connectors)
	switch {
	case err != nil:
		return nil, fmt.Errorf("foundry-slack-worker: %w", err)
	case keys == nil:
		return nil, errors.New("foundry-slack-worker: the connectors' keyring, which seals installs' tokens, is required")
	}
	limiter, err := slack.NewLimiter(cfg.APIShare)
	if err != nil {
		return nil, fmt.Errorf("foundry-slack-worker: %w", err)
	}
	copts := slack.ClientOptions{Limiter: limiter}
	if d.Relayed != nil {
		copts.HTTP = d.Relayed.Client()
	}
	client, err := slack.NewClient(copts)
	if err != nil {
		return nil, fmt.Errorf("foundry-slack-worker: %w", err)
	}
	o := slackbot.Options{DB: d.DB, Sessions: d.Sessions, Slack: client, Keys: keys, Cfg: cfg, Relayed: d.Relayed, BotKeys: d.BotCredentials}
	if d.People != nil {
		// Bot mode's proposals, reviewed and run as an owner or admin; the
		// turn the bot goes on in is capped as any Founder turn.
		o.People = d.People
		o.Proposals = agent.Proposals{DB: d.DB, Sessions: d.Sessions, Databases: d.Databases, MaxMicros: d.Cfg.Foundry.Agent.MaxMicros()}
	}
	// The feed's mirror sits beside the sync's snapshots; a standalone
	// install reads its history through Helix's relay.
	if cfg.Feed.Enabled {
		o.Objects = snapshot.NewS3(objectstore.Or(d.Objects, d.AWS).API, d.Cfg.Foundry.Sync.DataBucket)
	}
	b, err := slackbot.New(o)
	if err != nil {
		return nil, fmt.Errorf("foundry-slack-worker: %w", err)
	}
	t.bot = b
	return t, nil
}

// Name is Name.
func (t *Task) Name() string { return Name }

// Start handles messages and follows turns every poll interval while a slot
// is free, sweeps every sweepEvery, and, with the feed on, backfills every
// foundry.slack.backfill.poll_interval; off, it only serves its health
// listener.
func (t *Task) Start(ctx context.Context) error {
	return t.worker.Run(ctx, Name, t.cfg.HTTP.Listen, t.deps.Health, t.deps.Logger, func(ctx context.Context) error {
		if !t.cfg.Enabled {
			<-ctx.Done()
			return nil
		}
		var loops sync.WaitGroup
		loops.Go(func() {
			kit.Tick(ctx, t.cfg.PollInterval, func(ctx context.Context) { t.drain(ctx, t.intake, t.bot.NextIntake, "claim a Slack message") })
		})
		loops.Go(func() {
			kit.Tick(ctx, t.cfg.PollInterval, func(ctx context.Context) { t.drain(ctx, t.follows, t.bot.NextFollow, "claim a Slack reply") })
		})
		if t.cfg.Feed.Enabled && t.cfg.Backfill.PollInterval > 0 {
			loops.Go(func() { kit.Tick(ctx, t.cfg.Backfill.PollInterval, t.bot.Backfill) })
		}
		kit.Tick(ctx, sweepEvery, t.bot.Sweep)
		loops.Wait()
		t.running.Wait()
		return nil
	})
}

// Stop stops claiming; follows in flight give their replies back, due at
// once, and a message being handled ends its claim.
func (t *Task) Stop(ctx context.Context) error {
	waitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopWait)
	defer cancel()
	return t.worker.Stop(waitCtx)
}

// drain claims with next while a slot of slots is free and it finds work,
// and runs what it claimed on a goroutine of its own, holding the slot.
func (t *Task) drain(ctx context.Context, slots chan struct{}, next func(context.Context) (func(context.Context), error), what string) {
	for ctx.Err() == nil {
		select {
		case slots <- struct{}{}:
		default:
			return
		}
		run, err := next(ctx)
		if err != nil || run == nil {
			<-slots
			if err != nil {
				log.From(ctx).Error(what+" failed", "err", err)
			}
			return
		}
		t.running.Add(1)
		go func() {
			defer t.running.Done()
			defer func() { <-slots }()
			run(ctx)
		}()
	}
}
