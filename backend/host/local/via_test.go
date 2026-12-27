package local

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
)

// withVia is a call's metadata: bearer, and each value of ViaHeader.
func withVia(bearerValue string, vias ...string) context.Context {
	md := metadata.Pairs("authorization", bearerValue)
	for _, v := range vias {
		md.Append(ViaHeader, v)
	}
	return metadata.NewIncomingContext(context.Background(), md)
}

// Every via a session's actor has is one ViaHeader carries and the front
// end reads back; a step without its run, a run without a step, and a via
// no release knows are refused.
func TestViaValueRoundTrips(t *testing.T) {
	run := id.New()
	a := newAuth(t, testDirectory())
	for _, want := range []ports.Actor{
		{}, {Via: ports.ViaFounder}, {Via: ports.ViaSlack}, {Via: ports.ViaMCP}, {Via: ports.ViaAutomation, AutomationRunID: run},
	} {
		value, err := viaValue(want)
		require.NoError(t, err)
		var vias []string
		if value != "" {
			vias = append(vias, value)
		}
		got, err := call(a, withVia("Bearer "+token, vias...), foundry("ListConnectors"), request{workspace: "ws"})
		require.NoError(t, err, value)
		assert.Equal(t, want.Via, got.Via, value)
		assert.Equal(t, want.AutomationRunID, got.AutomationRunID, value)
		assert.Equal(t, "owner", got.UserID, "a via never changes who calls")
	}
	for name, bad := range map[string]ports.Actor{
		"a step without its run": {Via: ports.ViaAutomation},
		"a run without a step":   {Via: ports.ViaFounder, AutomationRunID: run},
		"an unknown via":         {Via: ports.Via(99)},
	} {
		_, err := viaValue(bad)
		assert.Error(t, err, name)
	}
}

// The site token's calls say what they came through; a value no install
// writes is refused, and copies of one value are one.
func TestViaHeaderOfTheSiteToken(t *testing.T) {
	a := newAuth(t, testDirectory())
	run := id.New()
	actor, err := call(a, withVia("Bearer "+token, viaAutomationPrefix+run, viaAutomationPrefix+run), foundry("ListConnectors"), request{workspace: "ws"})
	require.NoError(t, err)
	assert.Equal(t, ports.ViaAutomation, actor.Via)
	assert.Equal(t, run, actor.AutomationRunID)
	for _, bad := range []string{"", "Founder", "api", "app", "automation", viaAutomationPrefix, viaAutomationPrefix + "not-a-run",
		viaAutomationPrefix + run + "0", "founder,slack"} {
		_, err := call(a, withVia("Bearer "+token, bad), foundry("ListConnectors"), request{workspace: "ws"})
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "%q", bad)
	}
	_, err = call(a, withVia("Bearer "+token, viaFounder, viaSlack), foundry("ListConnectors"), request{workspace: "ws"})
	assert.Equal(t, codes.InvalidArgument, status.Code(err), "two vias")
}

// An agent's key can't relabel its calls: its ViaHeader is never read, not
// even refused.
func TestViaHeaderIsIgnoredForAgentKeys(t *testing.T) {
	dir := testDirectory()
	dir.credentials = map[string]directory.ServiceCredential{"scoped-token": {ID: "credential-1", WorkspaceID: "ws"}}
	a := newAuth(t, dir)
	for _, via := range []string{viaFounder, viaAutomationPrefix + id.New(), "nonsense"} {
		actor, err := call(a, withVia("Bearer scoped-token", via), foundry("ListFoundryDocuments"), request{workspace: "ws"})
		require.NoError(t, err, via)
		assert.Equal(t, ports.SourceGrantee, actor.Source)
		assert.Equal(t, ports.ViaUnspecified, actor.Via, via)
		assert.Empty(t, actor.AutomationRunID, via)
	}
}

// On a team install the internal token's calls (Founder's, for the member
// it acts for) say what they came through; a person's session, or an
// agent's key, can't.
func TestViaHeaderOnATeamInstall(t *testing.T) {
	dir := teamDirectory()
	dir.credentials = map[string]directory.ServiceCredential{"scoped-token": {ID: "credential-1", WorkspaceID: "ws"}}
	a := newTeamAuth(t, dir)
	internal := withVia("Bearer "+internalToken, viaSlack)
	md, _ := metadata.FromIncomingContext(internal)
	md.Append(ActAsHeader, "bob")
	actor, err := call(a, metadata.NewIncomingContext(context.Background(), md), foundry("ListConnectors"), request{workspace: "ws"})
	require.NoError(t, err)
	assert.Equal(t, "bob", actor.UserID)
	assert.Equal(t, ports.ViaSlack, actor.Via)

	bad := metadata.Pairs("authorization", "Bearer "+internalToken, ActAsHeader, "bob", ViaHeader, "nonsense")
	_, err = call(a, metadata.NewIncomingContext(context.Background(), bad), foundry("ListConnectors"), request{workspace: "ws"})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	actor, err = call(a, withVia("Bearer "+SessionPrefix+"bob", viaFounder), foundry("ListConnectors"), request{workspace: "ws"})
	require.NoError(t, err)
	assert.Equal(t, "bob", actor.UserID)
	assert.Equal(t, ports.ViaUnspecified, actor.Via, "a session is the person's own")

	actor, err = call(a, withVia("Bearer scoped-token", viaFounder), foundry("ListFoundryDocuments"), request{workspace: "ws"})
	require.NoError(t, err)
	assert.Equal(t, ports.ViaUnspecified, actor.Via, "a key is its own")
}

// A Founder session's calls carry its actor's via, the owner's on a
// standalone install and a member's through the internal token, and the
// front end reads it back; a session whose via is malformed isn't opened.
func TestAgentSessionsCarryTheirVia(t *testing.T) {
	run := id.New()
	sessions, auth := agentSessions(t)
	team := newTeamAuth(t, teamDirectory())
	teamSessions := &AgentSessions{auth: team, service: &integration.Service{}}
	for _, c := range []struct {
		sessions *AgentSessions
		auth     *Authenticator
		user     string
	}{{sessions, auth, "owner"}, {teamSessions, team, "bob"}} {
		for _, want := range []ports.Actor{{}, {Via: ports.ViaFounder}, {Via: ports.ViaSlack}, {Via: ports.ViaAutomation, AutomationRunID: run}} {
			want.Source, want.UserID, want.WorkspaceID = ports.SourceUser, c.user, "ws"
			s, err := c.sessions.Session(context.Background(), want, integration.ConfirmByCaller{})
			require.NoError(t, err)
			out, _ := metadata.FromOutgoingContext(s.Ctx)
			if want.Via == ports.ViaUnspecified {
				assert.Empty(t, out.Get(ViaHeader), "a call with no via says none")
			}
			gated, err := c.auth.gate(metadata.NewIncomingContext(context.Background(), out), foundry("ListConnectors"), request{workspace: "ws"})
			require.NoError(t, err)
			got, _ := ports.ActorFrom(gated)
			assert.Equal(t, c.user, got.UserID)
			assert.Equal(t, want.Via, got.Via)
			assert.Equal(t, want.AutomationRunID, got.AutomationRunID)
		}
		_, err := c.sessions.Session(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: c.user, WorkspaceID: "ws", Via: ports.ViaAutomation},
			integration.ConfirmByCaller{})
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "a step names its run")
	}
}
