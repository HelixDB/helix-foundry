package api

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// planOver is a workspace whose plan ended on 3 March, for why.
func planOver(why foundryplan.EndedWhy) foundryplan.Status {
	end := time.Date(2027, 3, 3, 9, 0, 0, 0, time.UTC)
	return foundryplan.Status{Plan: testCatalog().Get("pro"), State: foundryplan.Ended{Start: end.AddDate(0, 0, -14), End: end, Why: why}}
}

// Every method that starts work is refused in a workspace whose plan has
// ended, and no other is. Work asks only whether the plan ended, never where
// it stands: that reads the billing system for a workspace with no trial, so
// its being away would stop them all.
func TestEndedPlanRefusesWorkAlone(t *testing.T) {
	ctx := context.Background()
	for _, m := range servedMethods(t) {
		req := newMessage(t, m.Input())
		if f := m.Input().Fields().ByName("workspace_id"); f != nil {
			req.ProtoReflect().Set(f, protoreflect.ValueOfString("ws-1"))
		}
		method := fullMethod(m)
		work := access.NeedsPlan(method)

		plans := &stubFoundryPlans{status: planOver(foundryplan.TrialOver{})}
		err := foundryPlanService(plans).requirePlan(ctx, method, req)
		if !work {
			if err != nil || len(plans.asked) != 0 {
				t.Errorf("%s of an ended workspace: %v, asked %v", m.Name(), err, plans.asked)
			}
			continue
		}
		if status.Code(err) != codes.FailedPrecondition || foundryReason(err) != "FOUNDRY_PLAN_ENDED" {
			t.Errorf("%s of an ended workspace: %v", m.Name(), err)
		}

		trial := foundryplan.Status{Plan: testCatalog().Get("pro"), State: foundryplan.Trialing{End: time.Now().Add(time.Hour)}}
		for name, current := range map[string]foundryplan.Status{"included": held("free"), "trialing": trial, "paying": held("max")} {
			plans := &stubFoundryPlans{status: current}
			if err := foundryPlanService(plans).requirePlan(ctx, method, req); err != nil || !slices.Equal(plans.asked, []string{"ws-1"}) || plans.begun != nil {
				t.Errorf("%s while %s: %v, asked %v, begun %v", m.Name(), name, err, plans.asked, plans.begun)
			}
		}
		if err := foundryPlanService(nil).requirePlan(ctx, method, req); err != nil {
			t.Errorf("%s where no plan is sold: %v", m.Name(), err)
		}
		if err := foundryPlanService(&stubFoundryPlans{err: errors.New("mysql is away")}).requirePlan(ctx, method, req); status.Code(err) != codes.Unavailable {
			t.Errorf("%s with the plan unread: %v", m.Name(), err)
		}
		if err := foundryPlanService(&stubFoundryPlans{}).requirePlan(ctx, method, newMessage(t, m.Input())); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s of no workspace: %v", m.Name(), err)
		}
	}
}

// awayFromBilling is a host whose billing system can't be reached, asked of
// workspaces that hold no row of a plan.
type awayFromBilling struct{ stubFoundryPlans }

func (awayFromBilling) Status(context.Context, string) (foundryplan.Status, error) {
	return foundryplan.Status{}, errors.New("billing is away")
}

func (p awayFromBilling) Begin(ctx context.Context, workspaceID string) (foundryplan.Status, error) {
	return p.Status(ctx, workspaceID)
}

func TestBillingAwayStopsNoWork(t *testing.T) {
	admitted := 0
	for _, m := range servedMethods(t) {
		if !access.NeedsPlan(fullMethod(m)) {
			continue
		}
		req := newMessage(t, m.Input())
		req.ProtoReflect().Set(m.Input().Fields().ByName("workspace_id"), protoreflect.ValueOfString("ws-1"))
		if err := foundryPlanService(&awayFromBilling{}).requirePlan(context.Background(), fullMethod(m), req); err != nil {
			t.Errorf("%s: %v", m.Name(), err)
		}
		admitted++
	}
	assert.NotZero(t, admitted)
}

// A host that sells no plan has none to end: nothing is refused, and every
// workspace is on Free.
func TestNoPlansRefuseNothing(t *testing.T) {
	s := foundryPlanService(nil)
	for _, m := range servedMethods(t) {
		if err := s.requirePlan(context.Background(), fullMethod(m), newMessage(t, m.Input())); err != nil {
			t.Errorf("%s: %v", m.Name(), err)
		}
	}
	plan, err := s.workspacePlan(context.Background(), "ws-1")
	require.NoError(t, err)
	assert.Equal(t, s.foundryCatalog().Free(), plan)
}

// A refusal says why in words anyone who meets it can act on: an owner, a
// member, an agent.
func TestEndedPlanSaysWhy(t *testing.T) {
	const stopped = " Foundry has stopped working on new data. You can still read everything, and we keep your data for at least 60 days. " +
		"An owner or admin can add a card to start it again."
	for want, why := range map[string]foundryplan.EndedWhy{
		"Your free trial of Foundry ended on 3 March." + stopped:                                                                         foundryplan.TrialOver{},
		"Your Foundry plan ended on 3 March." + stopped:                                                                                  foundryplan.PaidOver{},
		"The owner of this workspace has already had a free trial in another one. An owner or admin can add a card to use Foundry here.": foundryplan.PersonHadTrial{},
		"Someone at acme.example has already used the free trial. Ask them to invite you to their workspace, or add a card to use this one.": foundryplan.CompanyHadTrial{
			Domain: "acme.example"},
		"Someone at your company has already used the free trial. Ask them to invite you to their workspace, or add a card to use this one.": foundryplan.CompanyHadTrial{},
	} {
		s := foundryPlanService(&stubFoundryPlans{status: planOver(why)})
		err := s.requirePlan(context.Background(), foundryv1.FoundryService_SyncConnector_FullMethodName, &foundryv1.SyncConnectorRequest{WorkspaceId: "ws-1"})
		assert.Equal(t, want, status.Convert(err).Message())
	}
}

// The plan holds everyone alike, after the check of who they are: a person,
// an agent's key, a restricted member, the workspace's Slack bot and a send
// token are refused work and still read.
func TestEndedPlanHoldsEveryCaller(t *testing.T) {
	ask := &foundryv1.AskFoundryQuestionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"}
	read := &foundryv1.GetFoundryOntologyRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"}
	key := ports.Actor{Source: ports.SourceMCP, WorkspaceID: "ws-1", ServiceCredentialID: "cred-1", QueryRead: ports.AllProjects()}
	token := ports.Actor{Source: ports.SourceEventSource, WorkspaceID: "ws-1", EventSourceTokenID: "tok-1"}
	for name, who := range map[string]ports.Actor{"a person": person, "an agent's key": key, "a restricted member": member, "the shared bot": agent, "a send token": token} {
		t.Run(name, func(t *testing.T) {
			s, store := accessService(t)
			store.slackBot, store.slackBotScope = "cred-1", foundrymodel.SlackBotWorkspace{}
			plans := &stubFoundryPlans{status: planOver(foundryplan.TrialOver{})}
			s.deps.Plans = plans
			served := status.Error(codes.Aborted, "served")
			call := func(method string, req any) error {
				_, err := s.authorize(ports.WithActor(context.Background(), who), req, &grpc.UnaryServerInfo{FullMethod: method},
					func(context.Context, any) (any, error) { return nil, served })
				return err
			}
			work := func() error { return call(foundryv1.FoundryService_AskFoundryQuestion_FullMethodName, ask) }
			open := func() error { return call(foundryv1.FoundryService_GetFoundryOntology_FullMethodName, read) }
			if who.EventSourceTokenID != "" {
				work = func() error {
					return call(foundryv1.FoundryEventsService_SendFoundryEvents_FullMethodName, &foundryv1.SendFoundryEventsRequest{WorkspaceId: "ws-1", ConnectorId: "conn-1"})
				}
				open = func() error {
					return call(foundryv1.FoundryEventsService_ValidateFoundryEventSourceToken_FullMethodName, &foundryv1.ValidateFoundryEventSourceTokenRequest{})
				}
			}
			assert.Equal(t, "FOUNDRY_PLAN_ENDED", foundryReason(work()))
			require.ErrorIs(t, open(), served)
			plans.status = held("pro")
			require.ErrorIs(t, work(), served, "paid: it works on the next call")
		})
	}

	// Who may not make a call is told only that: the plan isn't theirs to know.
	t.Run("a grantee the ontology isn't shared with", func(t *testing.T) {
		s, _ := accessService(t)
		plans := &stubFoundryPlans{status: planOver(foundryplan.TrialOver{})}
		s.deps.Plans = plans
		conn, as := served(t, s)
		_, err := foundryv1.NewFoundryServiceClient(conn).AskFoundryQuestion(as(member), &foundryv1.AskFoundryQuestionRequest{WorkspaceId: "ws-1", OntologyId: "ont-3"})
		assert.Equal(t, codes.NotFound, status.Code(err))
		assert.Empty(t, plans.asked)
	})
}
