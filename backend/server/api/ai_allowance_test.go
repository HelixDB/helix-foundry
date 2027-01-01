package api

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agent/agentquestion"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

const aiUsedReason = "FOUNDRY_AI_ALLOWANCE_USED"

// usedMeter is the meter of workspaces that have used the AI their plan
// includes.
func usedMeter() *allowance.Meter {
	l := &allowancetest.Ledger{}
	l.Use(allowancetest.Allowance)
	return l.Meter()
}

// onOwnKey is a store whose workspace has key, a provider key of its own, in
// force; err fails reading it.
type onOwnKey struct {
	foundrystore.Store
	key *foundrymodel.FoundryAIConfig
	err error
}

func (s onOwnKey) GetActiveFoundryAIConfig(context.Context, string) (*foundrymodel.FoundryAIConfig, error) {
	return s.key, s.err
}

// withTexts is s whose document sets each hold documents a model reads.
type withTexts struct {
	*reloadStore
	counted [][]string
}

func (s *withTexts) CountReadableFoundryTextDocuments(_ context.Context, _ string, setIDs []string) (int, error) {
	s.counted = append(s.counted, setIDs)
	return len(setIDs), nil
}

// Everything a person asks a model for is refused before it is queued once
// the workspace's AI is used up, each with the one reason, and works again
// with some left.
func TestModelWorkIsRefusedOnceTheAIIsUsedUp(t *testing.T) {
	ctx := ports.WithActor(context.Background(), person)
	// Each answers what it asks for and how many it has queued.
	type kind func(t *testing.T, meter *allowance.Meter) (ask func() error, queued func() int)
	for name, with := range map[string]kind{
		"a question": func(t *testing.T, meter *allowance.Meter) (func() error, func() int) {
			s, store := questionService(t)
			s.deps.Allowance = meter
			return func() error { _, err := ask(s, "c1", "Who?"); return err }, func() int { return len(store.questions) }
		},
		"a message to Founder": func(t *testing.T, meter *allowance.Meter) (func() error, func() int) {
			f := newAgentFixture(t)
			f.s.deps.Allowance = meter
			return func() error {
				_, err := f.s.SendFoundryAgentMessage(personCtx, &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", Input: textInput("Hi"), ClientToken: "c1"})
				return err
			}, func() int { return len(f.store.turns) }
		},
		"a draft": func(t *testing.T, meter *allowance.Meter) (func() error, func() int) {
			s, store := generationService(t, 50)
			s.deps.Allowance = meter
			return func() error {
				_, err := s.GenerateOntology(ctx, &foundryv1.GenerateOntologyRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
				return err
			}, func() int { return len(store.generations) }
		},
		"answers to a draft's questions": func(t *testing.T, meter *allowance.Meter) (func() error, func() int) {
			s, store := generationService(t, 50)
			s.deps.Allowance = meter
			gen := &foundrymodel.OntologyGeneration{ID: "gen-1", WorkspaceID: "ws-1", OntologyID: "ont-1", Status: foundrymodel.OntologyGenerationNeedsInput,
				Questions: &foundrymodel.OntologyQuestions{Round: 1, DraftRev: 3, AskedAt: time.Now(), Asked: []foundrymodel.OntologyQuestion{
					{Question: agentquestion.Question{ID: "q1", Text: "Is a customer an account?"}}}}}
			store.generations = append(store.generations, gen)
			return func() error {
					_, err := s.AnswerOntologyGeneration(ctx, &foundryv1.AnswerOntologyGenerationRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "gen-1", Round: 1, UseDefaults: true})
					return err
				}, func() int {
					if gen.Status == foundrymodel.OntologyGenerationQueued {
						return 1
					}
					return 0
				}
		},
		"a PDF's deep read": func(t *testing.T, meter *allowance.Meter) (func() error, func() int) {
			store := &deepReadStore{doc: scannedDoc()}
			s := deepReadService(t, store)
			s.deps.Allowance = meter
			return func() error {
				_, err := s.StartFoundryDeepRead(ctx, &foundryv1.StartFoundryDeepReadRequest{WorkspaceId: "ws-1", Id: "doc-1"})
				return err
			}, func() int { return len(store.requested) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			ask, queued := with(t, usedMeter())
			before := queued()
			if err := ask(); status.Code(err) != codes.FailedPrecondition || foundryReason(err) != aiUsedReason || queued() != before {
				t.Fatalf("used up: %v, %d queued", err, queued()-before)
			}
			ask, queued = with(t, (&allowancetest.Ledger{}).Meter())
			before = queued()
			if err := ask(); err != nil || queued() != before+1 {
				t.Fatalf("with some left: %v, %d queued", err, queued()-before)
			}
		})
	}
}

// A load is refused only where a model would read its documents: one that
// writes tables alone costs no AI.
func TestALoadIsRefusedOnlyForWhatAModelReads(t *testing.T) {
	const routes = "[extractions.notes]\ndocuments = [\"set-1\"]\n"
	version := func(t *testing.T, number int, extra string) *foundrymodel.OntologyVersion {
		v := reloadVersion(t, number, "done", true, extra)
		v.DocumentSetIDs = &[]string{"set-1", "set-2"}
		return v
	}
	service := func(t *testing.T, extra string) (*Service, *withTexts) {
		s, reloads := reloadService(t)
		store := &withTexts{reloadStore: reloads}
		store.versions = append(store.versions, version(t, 20, extra))
		s.deps.DB, s.deps.Allowance, s.deps.Cfg.Foundry.Graph.RemapInPlace = store, usedMeter(), true
		return s, store
	}
	create := func(s *Service) error {
		_, err := s.CreateFoundryLoad(asReloader, &foundryv1.CreateFoundryLoadRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", VersionId: "v20", ClientToken: "l-1"})
		return err
	}
	retry := func(s *Service, store *withTexts) error {
		now := time.Now()
		store.loads = append(store.loads, &foundrymodel.FoundryLoad{ID: "load-f", WorkspaceID: "ws-1", OntologyID: "ont-1", VersionID: "v20", Version: 20,
			MarkerVersion: 20, Status: foundrymodel.FoundryLoadFailed, CreatedAt: now, FinishedAt: &now})
		store.jobs = append(store.jobs, &foundrymodel.FoundryGraphJob{ID: "load-f", WorkspaceID: "ws-1", OntologyID: "ont-1", LoadID: "load-f", VersionID: "v20",
			Kind: foundrymodel.FoundryGraphJobLoad, Status: foundrymodel.FoundryGraphJobFailed, Continuable: true})
		_, err := s.RetryFoundryLoad(asReloader, &foundryv1.RetryFoundryLoadRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "load-f", ClientToken: "r-1"})
		return err
	}
	remap := func(s *Service, store *withTexts) error {
		current := "v20"
		store.ontologies["ont-1"].CurrentVersionID = &current
		req := reloadRequest("m-1", "core")
		req.VersionId = &current
		_, err := s.ReloadFoundryLoad(asReloader, req)
		return err
	}

	t.Run("one that reads documents", func(t *testing.T) {
		for name, start := range map[string]func(*Service, *withTexts) error{
			"a new load":   func(s *Service, _ *withTexts) error { return create(s) },
			"a retry":      retry,
			"a remap load": remap,
		} {
			s, store := service(t, routes)
			jobs := len(store.jobs)
			err := start(s, store)
			if foundryReason(err) != aiUsedReason || len(store.plans) != 0 || len(store.jobs) > jobs+1 {
				t.Errorf("%s: %v", name, err)
			}
			if !slices.EqualFunc(store.counted, [][]string{{"set-1"}}, slices.Equal) {
				t.Errorf("%s counted %v: only the sets a route reads cost AI", name, store.counted)
			}
		}
	})
	t.Run("one that writes tables alone", func(t *testing.T) {
		for name, start := range map[string]func(*Service, *withTexts) error{
			"a new load":   func(s *Service, _ *withTexts) error { return create(s) },
			"a retry":      retry,
			"a remap load": remap,
		} {
			s, store := service(t, "")
			if err := start(s, store); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	// A reload at the load's own version reads its tables again.
	t.Run("a reload of tables", func(t *testing.T) {
		s, store := service(t, routes)
		if _, err := s.ReloadFoundryLoad(asReloader, reloadRequest("r-1", "billing")); err != nil || len(store.plans) != 1 {
			t.Fatalf("reload: %v", err)
		}
	})
}

// Proposing a plan, confirming it and going on with one start drafts, so they
// are refused; pausing and cancelling one never are.
func TestAPlanIsRefusedOnceTheAIIsUsedUp(t *testing.T) {
	h := newPlanHarness(t)
	h.core()
	ada := h.as("user-ada")
	p, err := h.create(ada, h.addSales(false))
	require.NoError(t, err)
	h.ledger.Use(allowancetest.Allowance)

	_, err = h.s.ProposeOntologyPlan(ada, &foundryv1.ProposeOntologyPlanRequest{WorkspaceId: h.ws, OntologyId: h.o.ID,
		Goal: "Orders over customers.", NoConnectors: true, DocumentSetIds: []string{h.set(0)}})
	assert.Equal(t, aiUsedReason, reason(err))
	_, err = h.run(ada, p, &foundryv1.OntologyPlanConfirm{})
	assert.Equal(t, aiUsedReason, reason(err))
	assert.Equal(t, "proposed", h.get(p.GetId()).GetState())

	held := h.hold(p.GetId(), foundrymodel.PlanHold{Reason: foundrymodel.HoldAllowance, Entry: 0})
	assert.Equal(t, "allowance", held.GetHoldReason())
	_, err = h.run(ada, held, &foundryv1.OntologyPlanContinue{})
	assert.Equal(t, aiUsedReason, reason(err))
	cancelled, err := h.run(ada, held, &foundryv1.OntologyPlanCancel{})
	require.NoError(t, err)
	assert.Equal(t, "cancelled", cancelled.GetState())
}

// A refusal says what its reader can do about it, and when the AI starts
// over, to an agent as a time.
func TestTheRefusalIsInItsReadersWords(t *testing.T) {
	s, _ := questionService(t)
	s.deps.Allowance = usedMeter()
	s.deps.People = dashboardPeople{"owner": ports.RoleOwner, "admin": ports.RoleAdmin, "member": ports.RoleMember}
	as := func(a ports.Actor) context.Context { return ports.WithActor(context.Background(), a) }
	restricted := access.WithCaller(as(ports.Actor{Source: ports.SourceUser, UserID: "member"}),
		access.Grantee{Principal: access.Principal{Kind: access.PrincipalUser, ID: "member"}})
	for name, c := range map[string]struct {
		ctx   context.Context
		words string
	}{
		"an owner":            {as(ports.Actor{Source: ports.SourceUser, UserID: "owner"}), "add your own model key"},
		"an admin":            {as(ports.Actor{Source: ports.SourceUser, UserID: "admin"}), "ask an owner to add a model key"},
		"a member":            {as(ports.Actor{Source: ports.SourceUser, UserID: "member"}), "An owner can add a model key."},
		"an agent's key":      {as(ports.Actor{Source: ports.SourceMCP, ServiceCredentialID: "key-1"}), "An owner can add a model key."},
		"a key with an owner": {as(ports.Actor{Source: ports.SourceMCP, UserID: "owner", ServiceCredentialID: "key-1"}), "An owner can add a model key."},
		"a restricted member": {restricted, "Questions are paused here until"},
	} {
		err := s.requireAllowance(c.ctx, "ws-1")
		if foundryReason(err) != aiUsedReason {
			t.Errorf("%s: %v", name, err)
			continue
		}
		assert.Contains(t, status.Convert(err).Message(), c.words, name)
		info := status.Convert(err).Details()[0].(*errdetails.ErrorInfo)
		assert.Equal(t, "ws-1", info.GetMetadata()["workspace_id"], name)
		resets, parsed := time.Parse(time.RFC3339, info.GetMetadata()["resets_at"])
		assert.NoError(t, parsed, name)
		assert.True(t, resets.After(time.Now()), name)
	}
}

// Nothing is refused on a workspace's own key, before the day the allowance
// decides, on an install, or while the billing system is away. Not knowing
// whose key the work would run on is an outage, never a refusal.
func TestWhatIsNeverRefusedForTheAI(t *testing.T) {
	used := func(mutate func(l *allowancetest.Ledger) *allowance.Meter) *allowance.Meter {
		l := &allowancetest.Ledger{}
		l.Use(10 * allowancetest.Allowance)
		return mutate(l)
	}
	later, install := allowancetest.Billing(), allowancetest.Billing()
	later.AllowanceFrom = time.Now().Add(time.Hour)
	install.Plans[1].AutumnPlanID = ""
	for name, set := range map[string]func(*Service, *questionStore){
		"its own key": func(s *Service, q *questionStore) {
			s.deps.Allowance, s.deps.AIPlans = usedMeter(), ai.NewPlans(&stubFoundryPlans{status: held("pro")})
			s.deps.DB = onOwnKey{Store: q, key: savedClaude(t, aiKeyring(t), "cfg-1", ownKey)}
		},
		"before the day": func(s *Service, _ *questionStore) {
			s.deps.Allowance = used(func(l *allowancetest.Ledger) *allowance.Meter { return allowance.NewMeter(later, l, ai.NewPlans(nil)) })
		},
		"billing away": func(s *Service, _ *questionStore) {
			s.deps.Allowance = used(func(l *allowancetest.Ledger) *allowance.Meter {
				return allowance.NewMeter(allowancetest.Billing(), l, ai.NewPlans(unread{}))
			})
		},
		"an install": func(s *Service, _ *questionStore) {
			s.deps.Allowance = used(func(l *allowancetest.Ledger) *allowance.Meter {
				return allowance.NewMeter(install, l, ai.NewPlans(nil))
			})
		},
	} {
		s, store := questionService(t)
		set(s, store)
		if err := s.requireAllowance(context.Background(), "ws-1"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	s, store := questionService(t)
	s.deps.Allowance, s.deps.DB = usedMeter(), onOwnKey{Store: store, err: errors.New("mysql is away")}
	if err := s.requireAllowance(context.Background(), "ws-1"); status.Code(err) != codes.Unavailable {
		t.Errorf("whose key is unread: %v", err)
	}
}

// unread is a host whose plans can't be read.
type unread struct{}

func (unread) Status(context.Context, string) (foundryplan.Status, error) {
	return foundryplan.Status{}, errors.New("mysql is away")
}
