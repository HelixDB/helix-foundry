package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	gomysql "github.com/go-sql-driver/mysql"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/sync/errgroup"

	foundryconfig "github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/host/local"
	"github.com/helixdb/helix-foundry/backend/host/local/awssecrets"
	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/local/relay"
	"github.com/helixdb/helix-foundry/backend/internal/objectstore"
	"github.com/helixdb/helix-foundry/backend/internal/objectstore/azureblob"
	"github.com/helixdb/helix-foundry/backend/pkg/helixgateway"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/slack/slackbot"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/ai/detect"
)

// shutdownGrace is how long the install's parts get to stop.
const shutdownGrace = 30 * time.Second

// component is one part of the install that runs until stopped: the front
// end, foundry-read and each worker.
type component interface {
	Name() string
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
}

// run starts the install and blocks until ctx is cancelled, SIGINT or
// SIGTERM arrives, or a part exits, returning the first error.
//
//  1. Open the database, migrate it (the directory's set, then Foundry's) and
//     write the owner's row, their first workspace (until they have one)
//     and the bucket, then queue the reloads of current loads a release
//     owes (local.RebuildOwedLoads); while any is still owed, a part
//     (local.Rebuilds) queues them again every minute until none is.
//  2. Without a configured AI provider, look for one on this machine
//     (package ai/detect), so model work starts on it.
//  3. Build the link to Helix's Slack relay (with foundry.slack.enabled),
//     the mail (with local.mail), the front end (the directory and
//     FoundryService, behind the site token), foundry-read and the workers.
//  4. Start them, then report ready on the health listener. Beside them,
//     check once that the ontology agent speaks this build's contract
//     (checkAgentContract), test a configured AI default once
//     (testAIDefault), and reach the SMTP server once (checkMail), logging
//     what each finds.
//  5. On shutdown, stop the workers, then the front end, within shutdownGrace.
func run(parent context.Context, cfg *Config) error {
	ctx, stop := signal.NotifyContext(parent, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logger := log.New(cfg.Log.Format, cfg.Log.Level)
	// Code that logs with no logger of its own, such as each call's
	// grpc.unary line, logs in the same format and level.
	slog.SetDefault(logger)
	ctx = log.Into(ctx, logger)
	fcfg := cfg.foundry()

	db, err := openInstallDB(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	logger.Info("running db migrations")
	if err := local.Migrate(ctx, db); err != nil {
		return err
	}
	dir := directory.NewStore(db)
	team := cfg.Local.Team.Enabled
	// A team install has no owner of its own: its people sign in.
	if !team {
		if err := dir.SeedOwner(ctx); err != nil {
			return err
		}
	}
	directorySvc := directory.NewService(dir, cfg.Local.HelixURL, helixgateway.NewHTTPClient(directory.QueryTimeout, 0))
	if team {
		directorySvc.EnableTeam(cfg.teamPolicy(), cfg.Local.Team.WorkspaceName)
	}
	if fcfg.Host.SendsMail() {
		directorySvc.EnableMail()
	}
	switch seeded, err := directorySvc.SeedWorkspace(ctx); {
	case err != nil:
		return err
	case seeded != nil:
		logger.Info("created the install's first workspace", "workspace", seeded.GetId(), "name", seeded.GetDisplayName())
	}
	awsCfg, err := local.LoadAWSConfig(ctx, cfg.AWS.Region, cfg.Local.S3)
	if err != nil {
		return err
	}
	objects, err := newObjects(cfg)
	if err != nil {
		return err
	}
	// AWS S3's bucket and Azure's container are the install's to use, not to
	// make.
	if !cfg.Local.S3.AWS() {
		if err := local.CreateBucket(ctx, s3.NewFromConfig(awsCfg), fcfg.Foundry.Sync.DataBucket); err != nil {
			return err
		}
	}
	detector, err := newDetector(fcfg, logger, os.Getenv)
	if err != nil {
		return err
	}
	if detector != nil {
		detector.Detect(ctx)
	}

	st := store.NewMySQL(db, local.Workspaces{})
	rebuildsOwed, err := local.RebuildOwedLoads(ctx, db, st, logger)
	if err != nil {
		return err
	}
	probes := newProbes(db.PingContext, logger)
	link, err := newRelay(cfg, fcfg, logger, dir, st)
	if err != nil {
		return err
	}
	mailer, sender, err := newMail(ctx, cfg, dir)
	if err != nil {
		return err
	}
	f, err := newFront(ctx, cfg, logger, probes, directorySvc, dir, st, awsCfg, objects, detector, link)
	if err != nil {
		return err
	}
	dbs := local.Databases{Directory: dir, HelixURL: cfg.Local.HelixURL}
	var relayed *slackbot.Relayed
	if link != nil {
		relayed = link.Transport()
	}
	parts, err := buildWorkers(fcfg, logger, probes, st, awsCfg, objects, dbs, local.People{Directory: dir, Team: team}, f.sessions, relayed, mailer)
	if err != nil {
		_ = f.Stop(ctx)
		return err
	}
	if team {
		parts = append(parts, &sessionSweeper{dir: dir, idle: cfg.Local.Team.SessionIdle, every: sweepSessionsEvery, logger: logger})
	}
	// The relay runs whether or not the install is linked: unlinked, it only
	// reads whether it was.
	if link != nil {
		parts = append(parts, link)
	}
	if rebuildsOwed {
		parts = append(parts, local.Rebuilds{DB: db, Store: st, Logger: logger, Every: local.RebuildEvery})
	}
	healthLn, err := net.Listen("tcp", cfg.Local.Listen.Health)
	if err != nil {
		_ = f.Stop(ctx)
		return fmt.Errorf("health listen %s: %w", cfg.Local.Listen.Health, err)
	}
	go checkAgentContract(ctx, fcfg.Foundry.Ontology.Agent.Addr, logger)
	go testAIDefault(ctx, fcfg, logger)
	if sender != nil {
		go checkMail(ctx, sender, cfg.Local.Mail.Addr(), logger)
	}
	return serve(ctx, logger, probes, healthLn, append([]component{f}, parts...))
}

// newRelay is the install's link to Helix's Slack relay, with
// foundry.slack.enabled; nil without. Helix names the install by this
// machine's name.
func newRelay(cfg *Config, fcfg *foundryconfig.Config, logger *slog.Logger, dir *directory.Store, st store.Store) (*relay.Relay, error) {
	if !fcfg.Foundry.Slack.Enabled {
		return nil, nil
	}
	keys, err := connector.NewKeyring(fcfg.Foundry.Connectors)
	if err != nil {
		return nil, err
	}
	name, err := os.Hostname()
	if name = strings.TrimSpace(name); err != nil || name == "" {
		name = "Foundry"
	}
	if len(name) > 128 {
		name = name[:128]
	}
	return relay.New(relay.Options{Directory: dir, DB: st, Keys: keys, Door: cfg.Local.Relay.URL, Site: cfg.Local.Relay.SiteURL,
		Origin: strings.TrimRight(cfg.Local.SiteOrigin, "/"), Name: name, Slack: fcfg.Foundry.Slack, Logger: logger})
}

// newDetector is the look for an AI default on this machine, of an install
// that configures none (Host.DetectedAI), or nil: the keys foundry was
// started with, the bundled Ollama, this computer's, and LM Studio.
func newDetector(fcfg *foundryconfig.Config, logger *slog.Logger, getenv func(string) string) (*detect.Detector, error) {
	if fcfg.Host.DetectedAI == nil {
		return nil, nil
	}
	d, err := ai.NewDeployment(fcfg)
	if err != nil {
		return nil, err
	}
	return &detect.Detector{
		AnthropicKey: getenv("ANTHROPIC_API_KEY"), OpenAIKey: getenv("OPENAI_API_KEY"),
		Check: d.CheckDefault, Live: fcfg.Host.DetectedAI, Logger: logger.With("component", "ai-detect"),
	}, nil
}

// openInstallDB opens the install's database: db.dsn, with its credentials
// from the cloud's db secret (local.aws_secrets.db or
// local.azure_key_vault.db) when that names them.
func openInstallDB(ctx context.Context, cfg *Config) (*sql.DB, error) {
	cloud := cfg.cloudSecrets()
	if cloud.db == "" {
		return openDB(ctx, cfg.DB.DSN)
	}
	secrets, err := cloud.open(ctx)
	if err != nil {
		return nil, err
	}
	creds := &awssecrets.DBCredentials{Secrets: secrets, ID: cloud.db, TTL: dbCredentialsTTL}
	return openDBWith(ctx, cfg.DB.DSN, func(mc *gomysql.Config) (driver.Connector, error) {
		return rotatingConnector{cfg: mc, creds: creds}, nil
	})
}

// openDB opens the MySQL database at dsn as Foundry's store expects it.
func openDB(ctx context.Context, dsn string) (*sql.DB, error) {
	return openDBWith(ctx, dsn, func(mc *gomysql.Config) (driver.Connector, error) { return gomysql.NewConnector(mc) })
}

// openDBWith opens dsn through connect's connector.
func openDBWith(ctx context.Context, dsn string, connect func(*gomysql.Config) (driver.Connector, error)) (*sql.DB, error) {
	mc, err := gomysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse db.dsn: %w", err)
	}
	// Times scan as time.Time; parameters are interpolated, so statements
	// run on the text protocol; and an UPDATE reports the rows it matched,
	// so a guarded write that changes nothing is not taken for a missing
	// row.
	mc.ParseTime, mc.InterpolateParams, mc.ClientFoundRows = true, true, true
	connector, err := connect(mc)
	if err != nil {
		return nil, fmt.Errorf("configure mysql: %w", err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)
	// The database may still be starting: wait for it a while.
	for attempt := 1; ; attempt++ {
		pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = db.PingContext(pingCtx)
		cancel()
		if err == nil || attempt == 30 || ctx.Err() != nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping mysql: %w", err)
	}
	return db, nil
}

// teamPolicy is who may sign in to a team install, and who owns it.
func (c *Config) teamPolicy() directory.TeamPolicy {
	return directory.NewTeamPolicy(c.Local.Team.OwnerEmails, c.Local.Team.AllowedDomains)
}

// serve runs parts and the health listener until ctx ends or one of them
// exits, then stops them, the front end (parts[0]) last.
func serve(ctx context.Context, logger *slog.Logger, probes *probes, healthLn net.Listener, parts []component) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", probes.LivenessHandler())
	mux.HandleFunc("/readyz", probes.ReadinessHandler())
	mux.Handle("/metrics", promhttp.Handler())
	healthSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	eg, egCtx := errgroup.WithContext(ctx)
	eg.Go(func() error {
		if err := healthSrv.Serve(healthLn); !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("health: %w", err)
		}
		return nil
	})
	for _, p := range parts {
		eg.Go(func() error {
			logger.Info("started", "part", p.Name())
			if err := p.Start(egCtx); err != nil && !errors.Is(err, context.Canceled) {
				return fmt.Errorf("%s: %w", p.Name(), err)
			}
			return nil
		})
	}
	probes.markReady()
	logger.Info("foundry ready")

	<-egCtx.Done()
	logger.Info("foundry shutdown", "reason", egCtx.Err())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	for i := len(parts) - 1; i >= 0; i-- {
		if err := parts[i].Stop(shutdownCtx); err != nil {
			logger.Error("stop", "part", parts[i].Name(), "err", err)
		}
	}
	_ = healthSrv.Shutdown(shutdownCtx)
	if err := eg.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// newObjects is the install's bucket on Azure (local.azure_blob): the
// container foundry.sync.data_bucket names, reached as the pod's workload
// identity. nil elsewhere: the bucket is the store the AWS configuration
// reaches.
func newObjects(cfg *Config) (*objectstore.Store, error) {
	if cfg.Local.AzureBlob.URL == "" {
		return nil, nil
	}
	cred, err := azureCredential()
	if err != nil {
		return nil, err
	}
	client, err := azureblob.New(cfg.Local.AzureBlob.URL, cfg.Foundry.Sync.DataBucket, cred)
	if err != nil {
		return nil, fmt.Errorf("local.azure_blob: %w", err)
	}
	return client.Store(), nil
}
