package config

import (
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Defaults is every Foundry setting's default; a host loads its file and
// environment over them.
func Defaults() Config {
	return Config{Foundry: Foundry{Sync: SyncConfig{
		HTTP:                   ServiceHTTPConfig{Listen: ":8097"},
		PollInterval:           5 * time.Second,
		Lease:                  2 * time.Minute,
		Timeout:                2 * time.Hour,
		Concurrency:            1,
		MaxRunningPerWorkspace: 2,
		MaxAttempts:            3,
		MaxRowsPerTable:        2_000_000,
		MaxTableBytes:          2 << 30,
		MaxSourceBytes:         2 << 30,
		MaxConnectorBytes:      20 << 30,
		SchedulePoll:           30 * time.Second,
		ScheduleBatch:          100,
		ReplacedSnapshotGrace:  time.Hour,
		ChangeRetention:        30 * 24 * time.Hour,
		RefreshPoll:            30 * time.Second,
	}, Events: EventsConfig{
		Endpoint: EventsEndpointConfig{
			GRPC:         ServiceGRPCConfig{Listen: ":50069"},
			HTTP:         ServiceHTTPConfig{Listen: ":8101"},
			Backend:      BackendClientConfig{Address: "localhost:50063"},
			MaxBodyBytes: 2 << 20,
			// Above one workspace's 20 sends a second (burst 50).
			AddressRequestsPerSecond: 50,
			AddressBurstRequests:     100,
			AddressMaxInFlight:       8, // a quarter of the places, half the bytes
			RequestsPerSecond:        200,
			BurstRequests:            400,
			MaxInFlight:              32,
			MaxBytesInFlight:         32 << 20,
			ValidatedFor:             30 * time.Second,
			// Slack sends every install's events from a few addresses, so
			// one address may take half of a pod's room.
			Slack: DoorGateConfig{
				AddressRequestsPerSecond: 100,
				AddressBurstRequests:     200,
				AddressMaxInFlight:       32,
				RequestsPerSecond:        200,
				BurstRequests:            400,
				MaxInFlight:              64,
				MaxBytesInFlight:         64 << 20,
			},
			// Channel messages come in bursts: 400 a second, 16 held, 32
			// MiB of bodies.
			SlackFeed: DoorGateConfig{
				AddressRequestsPerSecond: 200,
				AddressBurstRequests:     400,
				AddressMaxInFlight:       8,
				RequestsPerSecond:        400,
				BurstRequests:            800,
				MaxInFlight:              16,
				MaxBytesInFlight:         32 << 20,
			},
			// Replies in threads: 100 a second, 8 held; their bytes are
			// bound by their places alone (8 of the largest body).
			SlackReply: DoorGateConfig{
				AddressRequestsPerSecond: 50,
				AddressBurstRequests:     100,
				AddressMaxInFlight:       4,
				RequestsPerSecond:        100,
				BurstRequests:            200,
				MaxInFlight:              8,
				MaxBytesInFlight:         8 * SlackEventsBodyBytes,
			},
			// Linked installs call from their owners' machines, each a few
			// calls a minute: 64 held, 16 of the largest bodies each.
			Relay: DoorGateConfig{
				AddressRequestsPerSecond: 10,
				AddressBurstRequests:     20,
				AddressMaxInFlight:       4,
				RequestsPerSecond:        200,
				BurstRequests:            400,
				MaxInFlight:              64,
				MaxBytesInFlight:         16 * MaxSlackRelayCallBytes,
			},
			RelayMaxWaiting: 512,
		},
		MaxSourcesPerWorkspace:     20,
		MaxTokensPerSource:         10,
		MaxPiecesPerSend:           500,
		MaxSendBytes:               1 << 20,
		MaxPieceBytes:              256 << 10,
		MaxFields:                  200,
		SourceSendsPerSecond:       5,
		SourceSendsBurst:           20,
		WorkspaceSendsPerSecond:    20,
		WorkspaceSendsBurst:        50,
		WorkspacePiecesPerDay:      200_000,
		WorkspaceBytesPerDay:       1 << 30,
		SendConcurrency:            8,
		MaxSendsInProgress:         16,
		SyncAfter:                  time.Minute,
		SyncAfterPerMillionRows:    10 * time.Minute,
		MaxBatchesPerSync:          1000,
		MaxPiecesPerSync:           50_000,
		MaxBytesPerSync:            128 << 20,
		MaxExtracted:               500,
		MaxSystemUSDPerSourceMonth: 5,
		// Half the system share of a graph month of monthly_usd 50 less
		// max_job_usd 10, so API sources leave the rest to other documents.
		MaxSystemUSDPerWorkspaceMonth: 20,
	}, Ontology: OntologyConfig{
		HTTP:            ServiceHTTPConfig{Listen: ":8098"},
		PollInterval:    5 * time.Second,
		Lease:           2 * time.Minute,
		Timeout:         15 * time.Minute,
		MaxAttempts:     3,
		MaxTables:       200,
		MaxDocumentSets: 20,
		PerHour:         10,
		AnswerDays:      7,
		// PlanAdvice is 30 calls a person an hour and $1 a workspace a
		// month: one cheap call per settled goal and sources.
		PlanAdvice: CompanyResearchConfig{PerUserPerHour: 30, MonthlyUSD: 1},
		// MaxQuestionRounds is 3: a draft rarely needs more, and a fourth
		// ask means the goal is too thin to draft from.
		MaxQuestionRounds: 3,
		// Concurrency is 1: hosted, each replica's agent sidecar is sized for
		// one draft at a time.
		Concurrency:            1,
		MaxRunningPerWorkspace: 2,
		// Limits fit the 15m timeout with AgentAttemptMargin to spare; a
		// deployment that lets turns run longer raises both.
		Agent: AgentConfig{
			Addr:         "127.0.0.1:50051",
			WorkDir:      "/work",
			Limits:       AgentLimits{MaxUSD: 10, MaxSteps: 200, MaxWallSecs: 600},
			MaxWorkBytes: 6 << 30,
			// What one attempt may use: a retry finds its files, and the
			// volume holds no more than an attempt's.
			CacheKeepBytes: 6 << 30,
		},
	}, AI: AIConfig{
		// Claude alone, unless a deployment offers more kinds once its
		// agent image calls them.
		Kinds:       []string{"anthropic"},
		CallTimeout: 10 * time.Minute,
		Probe: AIProbe{
			PollInterval: 2 * time.Second, Timeout: 2 * time.Minute, Lease: 5 * time.Minute, PerHour: 10, MaxAttempts: 3,
		},
	}, Documents: DocumentsConfig{
		MaxBytes:        1 << 20,
		MaxTableBytes:   3 << 20,
		MaxPDFBytes:     3 << 20,
		MediaTypes:      model.FoundryMediaTypes(),
		MaxPerWorkspace: 2_000,
		MaxPerStream:    MaxDocumentsPerStream,
		UploadTTL:       15 * time.Minute,
		Worker: DocumentWorkerConfig{
			PollInterval: 5 * time.Second,
			Lease:        5 * time.Minute,
			Timeout:      5 * time.Minute,
			MaxPages:     150,
			RetryBackoff: time.Minute,
		},
		DeepRead: DeepReadConfig{MonthlyUSD: 10, Concurrency: 4, MaxPageOutputTokens: 4096, Timeout: 30 * time.Minute},
	}, Graph: GraphConfig{
		HTTP:                   ServiceHTTPConfig{Listen: ":8099"},
		PollInterval:           5 * time.Second,
		Lease:                  2 * time.Minute,
		Concurrency:            1,
		MaxRunningPerWorkspace: 3,
		Timeout:                2 * time.Hour,
		MaxAttempts:            5,
		RetryBackoff:           2 * time.Minute,
		ShutdownDrain:          90 * time.Second,
		Agent:                  GraphAgentConfig{Addr: "127.0.0.1:50051", WorkDir: "/work", MaxWorkBytes: 6 << 30, CacheKeepBytes: 6 << 30},
		HelixTimeoutSecs:       60,
		ChunkRows:              1000,
		DocumentsInFlight:      4,
		MaxJobUSD:              20,
		MonthlyUSD:             100,
		RetainLoads:            5,
		DeleteBatch:            1000,
		Apply:                  true,
		RebuildEvery:           7 * 24 * time.Hour,
	}, Read: ReadConfig{
		GRPC:      ServiceGRPCConfig{Listen: ":50068", MaxRecvMsgMB: 16},
		HTTP:      ServiceHTTPConfig{Listen: ":8100"},
		AgentAddr: "127.0.0.1:50051",
	}, Ask: AskConfig{
		HTTP:             ServiceHTTPConfig{Listen: ":8100"},
		PollInterval:     time.Second,
		Lease:            3 * time.Minute,
		Concurrency:      4,
		MaxAttempts:      2,
		RetryBackoff:     10 * time.Second,
		Defer:            15 * time.Second,
		Agent:            AskAgentConfig{Addr: "127.0.0.1:50051"},
		HelixTimeoutSecs: 30,
		MaxUSD:           0.5,
		MaxSteps:         20,
		MaxWallSecs:      240,
		MaxReads:         12,
		ReadWallMS:       5000,
		ReadScanEntities: 20000,
		MonthlyUSD:       30,
		MaxRunning:       4,
		PerHour:          200,
		// A third of the workspace's: several grantees can ask in the same
		// month, and none of them can spend it all.
		GranteeMonthlyUSD: 10,
		GranteePerHour:    10,
	}, Enrichment: EnrichmentConfig{
		HTTP:                 ServiceHTTPConfig{Listen: ":8100"},
		Provider:             EnrichmentFake,
		BaseURL:              "https://api.context.dev/v1",
		MinScore:             90,
		Concurrency:          48,
		MaxRunning:           3,
		ClaimWait:            5 * time.Minute,
		LoadWait:             time.Hour,
		Grace:                2 * time.Minute,
		MonthlyCreditsMax:    100_000,
		GlobalMonthlyCredits: 300_000,
		RawRetentionDays:     90,
		NotFoundDays:         90,
		PollInterval:         5 * time.Second,
		Lease:                2 * time.Minute,
		MaxPeople:            2_000_000,
	}, Notify: NotifyConfig{
		PollInterval:   30 * time.Second,
		FollowUpAfter:  24 * time.Hour,
		FollowUpWindow: 72 * time.Hour,
		MaxAttempts:    5,
	}, Onboarding: OnboardingConfig{
		Research: CompanyResearchConfig{PerUserPerHour: 20, MonthlyUSD: 2},
	}, Audit: AuditConfig{
		Retention: 365 * 24 * time.Hour,
	}, Reminders: RemindersConfig{
		MaxNewPerHour:          300,
		MaxNewPerClientPerHour: 5,
		GapDays:                []int{7, 14, 28},
		MinGapDays:             7,
	}, Heal: HealConfig{
		PollInterval: time.Minute,
		Every:        24 * time.Hour,
		RetryAfter:   15 * time.Minute,
		Lease:        2 * time.Minute,
	}, Dashboards: DashboardsConfig{
		PublicEnabled: true,
	}, Agent: AssistantConfig{
		HTTP:              ServiceHTTPConfig{Listen: ":8102"},
		PollInterval:      time.Second,
		Lease:             time.Minute,
		Concurrency:       4,
		MaxAttempts:       3,
		RetryBackoff:      10 * time.Second,
		Defer:             15 * time.Second,
		MaxUSD:            0.5,
		MaxSteps:          20,
		MaxWallSecs:       240,
		PerHour:           30,
		MonthlyUSD:        30,
		MaxRunning:        4,
		ContextTokens:     100_000,
		MaxPendingActions: 3,
	}, Automations: AutomationsConfig{
		HTTP:               ServiceHTTPConfig{Listen: ":8103"},
		PollInterval:       5 * time.Second,
		Lease:              5 * time.Minute,
		MaxAttempts:        3,
		RetryBackoff:       30 * time.Second,
		Settle:             2 * time.Minute,
		WatchEvery:         30 * time.Second,
		WatchBatch:         200,
		MaxPerWorkspace:    50,
		RunsPerDay:         2_000,
		MonthlyUSD:         20,
		MaxUSD:             0.5,
		MaxRunning:         2,
		PauseAfterFailures: 3,
		FailureBackoff:     5 * time.Minute,
		StepWait:           5 * time.Second,
	}, Slack: SlackConfig{
		HTTP:         ServiceHTTPConfig{Listen: ":8104"},
		PollInterval: time.Second,
		Lease:        MinSlackLease,
		Concurrency:  16,
		MaxAttempts:  5,
		RetryBackoff: 10 * time.Second,
		APIShare:     0.5,
		BusyWait:     15 * time.Minute,
		Retention: SlackRetentionConfig{
			Threads: MaxSlackThreadRetention,
			Intake:  7 * 24 * time.Hour,
			Replies: 7 * 24 * time.Hour,
		},
		Feed: SlackFeedConfig{
			Spacing:           2 * time.Minute,
			ReadBudget:        SlackFeedReadBudget{Rows: 50_000, Bytes: 64 << 20},
			MaxBufferedRows:   200_000,
			BackendInFlight:   8,
			DirectoryEvery:    time.Hour,
			RedocumentEvery:   24 * time.Hour,
			CloseAt:           10 * time.Minute,
			GapThreadLookback: 24 * time.Hour,
			OrphanRetention:   7 * 24 * time.Hour,
		},
		Follow: SlackFollowConfig{Window: 24 * time.Hour},
		// Slack's pace for apps outside its Marketplace.
		Backfill: SlackBackfillConfig{
			HistoryPerMinute: 1,
			RepliesPerMinute: 1,
			PageLimit:        15,
			RepliesDays:      30,
			GapCallsPerDay:   60,
			MaxAttempts:      5,
			RetryBackoff:     time.Minute,
			PollInterval:     5 * time.Second,
		},
		Relay: SlackRelayConfig{
			ClaimWait: 20 * time.Second, ClaimPoll: 2 * time.Second, DeliveryTTL: 10 * time.Minute, CallsPerMinute: 60, MaxCallBytes: 64 << 10,
			FeedTTL: 24 * time.Hour, FeedBatch: 500, FeedBatchBytes: 4 << 20, FeedMaxRows: 100_000,
		},
		Bot: SlackBotConfig{PerHour: 120, PerUserPerHour: 20, ProposalTTL: 24 * time.Hour},
	}, Reviews: ReviewsConfig{Advise: ReviewAdviceConfig{
		MonthlyUSD:   10,
		MaxPerLoad:   200,
		CardsPerCall: 5,
	}}, Workflows: WorkflowsConfig{Assess: WorkflowAssessConfig{
		Enabled:      true,
		MonthlyUSD:   20,
		MaxUSD:       1,
		PollInterval: 5 * time.Second,
		Lease:        2 * time.Minute,
		MaxAttempts:  3,
		RetryBackoff: time.Minute,
	}}},
		Billing: Billing{Plans: DefaultPlans()},
	}
}
