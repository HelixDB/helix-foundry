package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	foundryagent "github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// agentHosts is a local install's helpers in memory: Ada's Mac runs Claude
// Code and is online; an old laptop ran Codex an hour ago.
type agentHosts struct {
	runtimes map[string]foundryagent.RuntimeSetting
	hosts    []foundryagent.Host
	revoked  []string
	// runtimeRefusal is what reading a workspace's runtime fails with.
	runtimeRefusal error
}

const macID = "01JAAAAAAAAAAAAAAAAAAAAAAA"

func newAgentHosts() *agentHosts {
	return &agentHosts{runtimes: map[string]foundryagent.RuntimeSetting{}, hosts: []foundryagent.Host{
		{ID: macID, Name: "Ada's Mac", Runtimes: []foundrymodel.FoundryAgentRuntime{foundrymodel.FoundryAgentRuntimeClaudeCode}, LastSeenAt: ago(0)},
		{ID: "01JBBBBBBBBBBBBBBBBBBBBBBB", Name: "Old laptop", Runtimes: []foundrymodel.FoundryAgentRuntime{foundrymodel.FoundryAgentRuntimeCodex},
			LastSeenAt: ago(time.Hour)},
		// Paired a moment ago, and not started yet.
		{ID: "01JDDDDDDDDDDDDDDDDDDDDDDD", Name: "New laptop", Runtimes: []foundrymodel.FoundryAgentRuntime{foundrymodel.FoundryAgentRuntimeCodex}},
	}}
}

// ago is a time d before now.
func ago(d time.Duration) *time.Time {
	t := time.Now().Add(-d)
	return &t
}

func (h *agentHosts) AgentRuntime(_ context.Context, ws string) (foundryagent.RuntimeSetting, error) {
	if h.runtimeRefusal != nil {
		return foundryagent.RuntimeSetting{}, h.runtimeRefusal
	}
	if r, ok := h.runtimes[ws]; ok {
		return r, nil
	}
	return foundryagent.RuntimeSetting{Runtime: foundrymodel.FoundryAgentRuntimeAPI}, nil
}

// SetAgentRuntime keeps codex's confirmation as the directory does.
func (h *agentHosts) SetAgentRuntime(_ context.Context, ws string, r foundrymodel.FoundryAgentRuntime, confirm bool) (foundryagent.RuntimeSetting, error) {
	set := h.runtimes[ws]
	if set.CodexConfirmedAt == nil && confirm {
		set.CodexConfirmedAt = ago(0)
	}
	if r == foundrymodel.FoundryAgentRuntimeCodex && set.CodexConfirmedAt == nil {
		return foundryagent.RuntimeSetting{}, foundryagent.ErrCodexUnconfirmed
	}
	set.Runtime = r
	h.runtimes[ws] = set
	return set, nil
}

// set makes r a workspace's runtime, codex confirmed.
func (h *agentHosts) set(ws string, r foundrymodel.FoundryAgentRuntime) {
	h.runtimes[ws] = foundryagent.RuntimeSetting{Runtime: r, CodexConfirmedAt: ago(time.Hour)}
}

func (h *agentHosts) AgentRuntimeOnline(_ context.Context, r foundrymodel.FoundryAgentRuntime) (bool, error) {
	for _, host := range h.hosts {
		for _, offered := range host.Runtimes {
			if offered == r && host.Online(time.Now()) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (h *agentHosts) ListAgentHosts(context.Context) ([]foundryagent.Host, error) {
	return h.hosts, nil
}

func (h *agentHosts) CreateAgentPairing(context.Context) (string, time.Time, error) {
	return "hxp_code", time.Now().Add(10 * time.Minute), nil
}

func (h *agentHosts) RevokeAgentHost(_ context.Context, id string) (foundryagent.Host, error) {
	for _, host := range h.hosts {
		if host.ID == id {
			h.revoked = append(h.revoked, id)
			now := time.Now()
			host.RevokedAt = &now
			return host, nil
		}
	}
	return foundryagent.Host{}, foundrystore.ErrNotFound
}

// wsOwner may choose ws-1's model; anyone else may not.
type wsOwner struct{ ports.People }

func (wsOwner) MayManageAI(_ context.Context, ws, userID string) bool {
	return ws == "ws-1" && userID == person.UserID
}

func withHosts(t *testing.T) (agentFixture, *agentHosts) {
	t.Helper()
	f := newAgentFixture(t)
	hosts := newAgentHosts()
	f.s.deps.AgentHosts, f.s.deps.People = hosts, wsOwner{}
	return f, hosts
}

func TestTheRuntimeRoutesAreALocalOwnersOnly(t *testing.T) {
	get := &foundryv1.GetFoundryAgentRuntimeRequest{WorkspaceId: "ws-1"}
	hosted := newAgentFixture(t)
	_, err := hosted.s.GetFoundryAgentRuntime(personCtx, get)
	assert.Equal(t, "FOUNDRY_AGENT_HOSTS_LOCAL_ONLY", reasonOf(err), "hosted Helix has no helpers")

	f, _ := withHosts(t)
	_, err = f.s.GetFoundryAgentRuntime(ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceUser, UserID: "user-eve"}), get)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = f.s.CreateFoundryAgentHostPairing(ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceMCP, UserID: person.UserID}),
		&foundryv1.CreateFoundryAgentHostPairingRequest{WorkspaceId: "ws-1"})
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "only a person signed in")
	f.s.deps.Cfg.Foundry.Agent.Enabled = false
	_, err = f.s.GetFoundryAgentRuntime(personCtx, get)
	assert.Equal(t, "FOUNDRY_AGENT_DISABLED", reasonOf(err))
}

func TestGetAndUpdateTheRuntime(t *testing.T) {
	f, hosts := withHosts(t)
	got, err := f.s.GetFoundryAgentRuntime(personCtx, &foundryv1.GetFoundryAgentRuntimeRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	r := got.GetRuntime()
	assert.Equal(t, "api", r.GetRuntime())
	assert.Equal(t, []string{"claude_code"}, r.GetOnline(), "only an online helper's runtimes")
	require.Len(t, r.GetHosts(), 3)
	assert.True(t, r.GetHosts()[0].GetOnline())
	assert.False(t, r.GetHosts()[1].GetOnline())
	assert.Equal(t, []string{"codex"}, r.GetHosts()[1].GetRuntimes())
	assert.False(t, r.GetHosts()[2].GetOnline(), "a helper that only paired isn't running")
	assert.Nil(t, r.GetHosts()[2].GetLastSeenAt(), "nor was it ever seen")

	_, err = f.s.UpdateFoundryAgentRuntime(personCtx, &foundryv1.UpdateFoundryAgentRuntimeRequest{WorkspaceId: "ws-1", Runtime: "gemini"})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, foundryagent.MinCodexVersion, r.GetCodexMinVersion())
	assert.Nil(t, r.GetCodexConfirmedAt())
	_, err = f.s.UpdateFoundryAgentRuntime(personCtx, &foundryv1.UpdateFoundryAgentRuntimeRequest{WorkspaceId: "ws-1", Runtime: "codex"})
	assert.Equal(t, "FOUNDRY_AGENT_CODEX_UNCONFIRMED", reasonOf(err), "codex runs with the owner's own setup: they confirm it first")
	hosts.hosts = nil
	updated, err := f.s.UpdateFoundryAgentRuntime(personCtx, &foundryv1.UpdateFoundryAgentRuntimeRequest{WorkspaceId: "ws-1", Runtime: "claude_code"})
	require.NoError(t, err)
	assert.Equal(t, "claude_code", updated.GetRuntime().GetRuntime(), "a helper need not be online to be chosen")
	assert.Equal(t, foundrymodel.FoundryAgentRuntimeClaudeCode, hosts.runtimes["ws-1"].Runtime)

	confirmed, err := f.s.UpdateFoundryAgentRuntime(personCtx, &foundryv1.UpdateFoundryAgentRuntimeRequest{WorkspaceId: "ws-1", Runtime: "codex", ConfirmCodex: true})
	require.NoError(t, err)
	assert.Equal(t, "codex", confirmed.GetRuntime().GetRuntime())
	require.NotNil(t, confirmed.GetRuntime().GetCodexConfirmedAt())
	// Confirmed once: codex is chosen again without asking.
	_, err = f.s.UpdateFoundryAgentRuntime(personCtx, &foundryv1.UpdateFoundryAgentRuntimeRequest{WorkspaceId: "ws-1", Runtime: "api"})
	require.NoError(t, err)
	again, err := f.s.UpdateFoundryAgentRuntime(personCtx, &foundryv1.UpdateFoundryAgentRuntimeRequest{WorkspaceId: "ws-1", Runtime: "codex"})
	require.NoError(t, err)
	assert.Equal(t, confirmed.GetRuntime().GetCodexConfirmedAt().AsTime(), again.GetRuntime().GetCodexConfirmedAt().AsTime())
}

func TestAHelpersCodexAccountSaysItsVersion(t *testing.T) {
	f, hosts := withHosts(t)
	hosts.hosts = []foundryagent.Host{{ID: macID, Name: "Ada's Mac", LastSeenAt: ago(0),
		Runtimes: []foundrymodel.FoundryAgentRuntime{foundrymodel.FoundryAgentRuntimeClaudeCode},
		Accounts: []foundryagent.HostAccount{
			{Runtime: foundrymodel.FoundryAgentRuntimeClaudeCode, State: foundryagent.AccountSignedIn, Subscription: "max"},
			{Runtime: foundrymodel.FoundryAgentRuntimeCodex, State: foundryagent.AccountSignedIn, Subscription: "plus", Version: "0.150.0"},
		}}}
	got, err := f.s.GetFoundryAgentRuntime(personCtx, &foundryv1.GetFoundryAgentRuntimeRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	accounts := got.GetRuntime().GetHosts()[0].GetAccounts()
	require.Len(t, accounts, 2)
	assert.False(t, accounts[0].GetOutdated(), "Claude Code is never outdated")
	assert.Equal(t, "0.150.0", accounts[1].GetVersion())
	assert.True(t, accounts[1].GetOutdated())
	assert.Equal(t, []string{"claude_code"}, got.GetRuntime().GetOnline(), "an outdated Codex runs nothing")

	// Sending in a Codex thread then says why.
	hosts.set("ws-1", foundrymodel.FoundryAgentRuntimeCodex)
	_, err = f.s.SendFoundryAgentMessage(personCtx, &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", Input: textInput("Hi"), ClientToken: "c1"})
	assert.Equal(t, "FOUNDRY_AGENT_HOST_OFFLINE", reasonOf(err))
	assert.Contains(t, status.Convert(err).Message(), "the Codex on Ada's Mac is older than "+foundryagent.MinCodexVersion)

	// A Codex that didn't start says so, not that it is too old.
	hosts.hosts[0].Accounts[1] = foundryagent.HostAccount{Runtime: foundrymodel.FoundryAgentRuntimeCodex, State: foundryagent.AccountUnknown}
	got, err = f.s.GetFoundryAgentRuntime(personCtx, &foundryv1.GetFoundryAgentRuntimeRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.False(t, got.GetRuntime().GetHosts()[0].GetAccounts()[1].GetOutdated())
	assert.Equal(t, []string{"claude_code"}, got.GetRuntime().GetOnline(), "a Codex of no version runs nothing")
	_, err = f.s.SendFoundryAgentMessage(personCtx, &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", Input: textInput("Hi"), ClientToken: "c2"})
	assert.Equal(t, "FOUNDRY_AGENT_HOST_OFFLINE", reasonOf(err))
	assert.Contains(t, status.Convert(err).Message(), "the Codex on Ada's Mac didn't start")
	assert.NotContains(t, status.Convert(err).Message(), "older than")
}

func TestPairAndRevokeAHelper(t *testing.T) {
	f, hosts := withHosts(t)
	paired, err := f.s.CreateFoundryAgentHostPairing(personCtx, &foundryv1.CreateFoundryAgentHostPairingRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.Equal(t, "hxp_code", paired.GetCode())
	assert.Equal(t, "npx -y @helixdb/foundry-agent-host@0.1.1 pair hxp_code", paired.GetCommand(), "a helper's default port needs no --foundry")
	f.s.deps.AgentHostURL = foundryagent.DefaultHelperFoundry
	paired, err = f.s.CreateFoundryAgentHostPairing(personCtx, &foundryv1.CreateFoundryAgentHostPairingRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.Equal(t, "npx -y @helixdb/foundry-agent-host@0.1.1 pair hxp_code", paired.GetCommand())
	// FOUNDRY_MCP_PORT moved the listener: the command says where.
	f.s.deps.AgentHostURL = "http://127.0.0.1:8090"
	paired, err = f.s.CreateFoundryAgentHostPairing(personCtx, &foundryv1.CreateFoundryAgentHostPairingRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.Equal(t, "npx -y @helixdb/foundry-agent-host@0.1.1 pair hxp_code --foundry http://127.0.0.1:8090", paired.GetCommand())

	_, err = f.s.RevokeFoundryAgentHost(personCtx, &foundryv1.RevokeFoundryAgentHostRequest{WorkspaceId: "ws-1", Id: "../x"})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = f.s.RevokeFoundryAgentHost(personCtx, &foundryv1.RevokeFoundryAgentHostRequest{WorkspaceId: "ws-1", Id: "01JCCCCCCCCCCCCCCCCCCCCCCC"})
	assert.Equal(t, codes.NotFound, status.Code(err))
	revoked, err := f.s.RevokeFoundryAgentHost(personCtx, &foundryv1.RevokeFoundryAgentHostRequest{WorkspaceId: "ws-1", Id: macID})
	require.NoError(t, err)
	assert.NotNil(t, revoked.GetHost().GetRevokedAt())
	assert.False(t, revoked.GetHost().GetOnline())
	assert.Equal(t, []string{macID}, hosts.revoked)
}

func TestASendRunsOnItsThreadsRuntime(t *testing.T) {
	send := func(f agentFixture, token, thread string) (*foundryv1.FoundryAgentTurnResponse, error) {
		return f.s.SendFoundryAgentMessage(personCtx, &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", Input: textInput("Load it"),
			ClientToken: token, ThreadId: thread})
	}
	t.Run("a new thread takes the workspace's, on a helper's subscription", func(t *testing.T) {
		f, hosts := withHosts(t)
		hosts.set("ws-1", foundrymodel.FoundryAgentRuntimeClaudeCode)
		// The workspace's own model needn't run: the helper's CLI does.
		f.s.deps.AI = deployment(t, aiConfig(modeLocal, true))
		resp, err := send(f, "c1", "")
		require.NoError(t, err)
		assert.Equal(t, "claude_code", resp.GetThread().GetRuntime())
		assert.Equal(t, foundrymodel.FoundryAgentRuntimeClaudeCode, f.store.threads[resp.GetThread().GetId()].Runtime)
	})
	t.Run("an 'api' thread still needs the workspace's model", func(t *testing.T) {
		f, _ := withHosts(t)
		f.s.deps.AI = deployment(t, aiConfig(modeLocal, true))
		_, err := send(f, "c1", "")
		assert.Equal(t, "FOUNDRY_AI_NOT_CONFIGURED", reasonOf(err))
	})
	t.Run("a helper's thread waits for its helper", func(t *testing.T) {
		f, hosts := withHosts(t)
		hosts.set("ws-1", foundrymodel.FoundryAgentRuntimeCodex)
		_, err := send(f, "c1", "")
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Equal(t, "FOUNDRY_AGENT_HOST_OFFLINE", reasonOf(err))
		assert.Empty(t, f.store.turns, "nothing is queued")

		// An existing thread keeps its runtime, whatever the workspace's is now.
		hosts.set("ws-1", foundrymodel.FoundryAgentRuntimeClaudeCode)
		f.store.threads["th-codex"] = &foundrymodel.FoundryAgentThread{ID: "th-codex", WorkspaceID: "ws-1", Principal: foundrymodel.AgentPerson{UserID: person.UserID},
			Runtime: foundrymodel.FoundryAgentRuntimeCodex, RuntimeSessionID: "s-1"}
		_, err = send(f, "c2", "th-codex")
		assert.Equal(t, "FOUNDRY_AGENT_HOST_OFFLINE", reasonOf(err))
		assert.Equal(t, foundrymodel.FoundryAgentRuntimeCodex, f.store.threads["th-codex"].Runtime)
		f.store.threads["th-claude"] = &foundrymodel.FoundryAgentThread{ID: "th-claude", WorkspaceID: "ws-1", Principal: foundrymodel.AgentPerson{UserID: person.UserID},
			Runtime: foundrymodel.FoundryAgentRuntimeClaudeCode}
		_, err = send(f, "c3", "th-claude")
		require.NoError(t, err)

		// Once the workspace runs on Foundry's worker again, a thread whose
		// helper isn't online goes on there; one whose helper runs stays on it.
		hosts.set("ws-1", foundrymodel.FoundryAgentRuntimeAPI)
		_, err = send(f, "c4", "th-codex")
		require.NoError(t, err)
		assert.Equal(t, foundrymodel.FoundryAgentRuntimeAPI, f.store.threads["th-codex"].Runtime)
		assert.Empty(t, f.store.threads["th-codex"].RuntimeSessionID, "the helper's session is forgotten")
		_, err = send(f, "c5", "th-claude")
		require.NoError(t, err)
		assert.Equal(t, foundrymodel.FoundryAgentRuntimeClaudeCode, f.store.threads["th-claude"].Runtime)

		// On Foundry's worker, it needs the workspace's model, as any thread
		// does; refused, it stays on its helper with its session.
		f.store.threads["th-codex"].Runtime, f.store.threads["th-codex"].RuntimeSessionID = foundrymodel.FoundryAgentRuntimeCodex, "s-1"
		configured := f.s.deps.AI
		f.s.deps.AI = deployment(t, aiConfig(modeLocal, true))
		_, err = send(f, "c6", "th-codex")
		assert.Equal(t, "FOUNDRY_AI_NOT_CONFIGURED", reasonOf(err))
		assert.Equal(t, foundrymodel.FoundryAgentRuntimeCodex, f.store.threads["th-codex"].Runtime)
		assert.Equal(t, "s-1", f.store.threads["th-codex"].RuntimeSessionID)

		// A message the store refuses (the thread busy, a cap) moves nothing.
		f.s.deps.AI = configured
		f.store.refusal = foundrymodel.FoundryAgentRefusal{Reason: foundrymodel.FoundryAgentThreadBusy, Detail: "busy"}
		_, err = send(f, "c7", "th-codex")
		require.Error(t, err)
		assert.Equal(t, foundrymodel.FoundryAgentRuntimeCodex, f.store.threads["th-codex"].Runtime)
		assert.Equal(t, "s-1", f.store.threads["th-codex"].RuntimeSessionID)
		f.store.refusal = nil

		// A runtime that can't be read says so.
		hosts.runtimeRefusal = errors.New("directory down")
		_, err = send(f, "c8", "th-codex")
		assert.Equal(t, codes.Internal, status.Code(err))
		assert.Equal(t, foundrymodel.FoundryAgentRuntimeCodex, f.store.threads["th-codex"].Runtime)
	})
	t.Run("a host without helpers runs every new thread on its worker", func(t *testing.T) {
		f := newAgentFixture(t)
		resp, err := send(f, "c1", "")
		require.NoError(t, err)
		assert.Equal(t, "api", resp.GetThread().GetRuntime())
		f.store.threads["th-claude"] = &foundrymodel.FoundryAgentThread{ID: "th-claude", WorkspaceID: "ws-1", Principal: foundrymodel.AgentPerson{UserID: person.UserID},
			Runtime: foundrymodel.FoundryAgentRuntimeClaudeCode}
		_, err = send(f, "c2", "th-claude")
		assert.Equal(t, "FOUNDRY_AGENT_HOST_OFFLINE", reasonOf(err))
	})
}

// A helper's thread offers a pick only once its helper lists its account's
// models: until then a message picking a model or an effort is refused, and
// one with no pick runs on the CLI's default.
func TestAHelpersThreadRefusesAPickItsHelperDoesntOffer(t *testing.T) {
	f, hosts := withHosts(t)
	hosts.set("ws-1", foundrymodel.FoundryAgentRuntimeClaudeCode)
	f.s.deps.AI = deployment(t, aiConfig(modeLocal, true))
	for name, pick := range map[string]func(*foundryv1.SendFoundryAgentMessageRequest){
		"a model": func(r *foundryv1.SendFoundryAgentMessageRequest) { r.Model = "claude-opus-5-5" },
		"an effort": func(r *foundryv1.SendFoundryAgentMessageRequest) {
			r.Effort = foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_HIGH
		},
	} {
		req := &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", Input: textInput("Hi"), ClientToken: "c-" + name}
		pick(req)
		_, err := f.s.SendFoundryAgentMessage(personCtx, req)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
	}
	assert.Empty(t, f.store.turns)
	_, err := f.s.SendFoundryAgentMessage(personCtx, &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", Input: textInput("Hi"), ClientToken: "c1"})
	require.NoError(t, err)
}

// Once its helper lists its account's models, a helper's thread takes a
// pick of them: a model it lists at an effort that model takes, or an
// effort alone on its default model. Every online helper running the
// thread's runtime must offer it, since any of them may claim the turn;
// the account's models show in Settings › AI models.
func TestAHelpersThreadTakesAPickItsHelperOffers(t *testing.T) {
	f, hosts := withHosts(t)
	hosts.set("ws-1", foundrymodel.FoundryAgentRuntimeClaudeCode)
	f.s.deps.AI = deployment(t, aiConfig(modeLocal, true))
	low, medium, high := foundrymodel.FoundryAgentEffortLow, foundrymodel.FoundryAgentEffortMedium, foundrymodel.FoundryAgentEffortHigh
	account := foundryagent.HostAccount{Runtime: foundrymodel.FoundryAgentRuntimeClaudeCode, State: foundryagent.AccountSignedIn, Subscription: "max",
		Models: []foundryagent.HostModel{
			{ID: "default", Label: "Default (recommended)", Default: true, Efforts: []foundrymodel.FoundryAgentEffort{low, medium, high}},
			{ID: "claude-sonnet-5", Label: "Sonnet 5", Efforts: []foundrymodel.FoundryAgentEffort{low, high}},
			{ID: "haiku", Label: "Haiku"},
		}}
	hosts.hosts[0].Accounts = []foundryagent.HostAccount{account}

	got, err := f.s.GetFoundryAgentRuntime(personCtx, &foundryv1.GetFoundryAgentRuntimeRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	models := got.GetRuntime().GetHosts()[0].GetAccounts()[0].GetModels()
	require.Len(t, models, 3)
	assert.Equal(t, "default", models[0].GetId())
	assert.True(t, models[0].GetDefault())
	assert.Equal(t, "Sonnet 5", models[1].GetLabel())
	assert.Equal(t, []foundryv1.FoundryAgentEffort{foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_LOW, foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_HIGH},
		models[1].GetEfforts(), "low to high")
	assert.Empty(t, models[2].GetEfforts())

	send := func(token, model string, effort foundryv1.FoundryAgentEffort) (*foundryv1.FoundryAgentTurnResponse, error) {
		return f.s.SendFoundryAgentMessage(personCtx, &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", Input: textInput("Hi"),
			ClientToken: token, Model: model, Effort: effort})
	}
	resp, err := send("c1", "claude-sonnet-5", foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_HIGH)
	require.NoError(t, err)
	assert.Equal(t, "claude-sonnet-5", resp.GetTurn().GetModel())
	assert.Equal(t, foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_HIGH, resp.GetTurn().GetEffort())
	_, err = send("c2", "", foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_MEDIUM)
	require.NoError(t, err, "an effort alone runs on the default model")
	_, err = send("c3", "haiku", foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_UNSPECIFIED)
	require.NoError(t, err)
	queued := len(f.store.turns)

	for name, pick := range map[string]struct {
		model  string
		effort foundryv1.FoundryAgentEffort
	}{
		"a model it doesn't list":              {"claude-opus-9", foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_UNSPECIFIED},
		"an effort its model doesn't take":     {"claude-sonnet-5", foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_MEDIUM},
		"an effort on a model that takes none": {"haiku", foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_LOW},
	} {
		_, err := send("c-"+name, pick.model, pick.effort)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
	}
	assert.Len(t, f.store.turns, queued, "nothing refused is queued")

	// A second helper online for Claude Code that lists none (before 0.1.1)
	// may claim the turn, and can't run the pick: refused.
	hosts.hosts = append(hosts.hosts, foundryagent.Host{ID: "01JEEEEEEEEEEEEEEEEEEEEEEE", Name: "Old Mac", LastSeenAt: ago(0),
		Runtimes: []foundrymodel.FoundryAgentRuntime{foundrymodel.FoundryAgentRuntimeClaudeCode},
		Accounts: []foundryagent.HostAccount{{Runtime: foundrymodel.FoundryAgentRuntimeClaudeCode, State: foundryagent.AccountSignedIn}}})
	_, err = send("c4", "claude-sonnet-5", foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_HIGH)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Contains(t, status.Convert(err).Message(), "Old Mac")
	_, err = send("c5", "", foundryv1.FoundryAgentEffort_FOUNDRY_AGENT_EFFORT_UNSPECIFIED)
	require.NoError(t, err, "no pick runs anywhere")
}
