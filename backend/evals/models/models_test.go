package models_test

import (
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/ai"
	"github.com/helixdb/helix-foundry/backend/evals"
	"github.com/helixdb/helix-foundry/backend/evals/models"
)

var roles = []evals.Role{evals.RoleAsk, evals.RoleDraft, evals.RoleExtract, evals.RoleVerify, evals.RoleFounder}

func catalog(t *testing.T) *ai.Catalog {
	t.Helper()
	c, err := ai.VendoredCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDefaults(t *testing.T) {
	anthropic, _ := ai.Suggested(ai.KindAnthropic)
	openai, _ := ai.Suggested(ai.KindOpenAI)
	for p, want := range map[models.Provider]map[evals.Role]string{
		models.Anthropic: {evals.RoleAsk: anthropic.Ask.Name, evals.RoleDraft: anthropic.Draft.Name, evals.RoleExtract: anthropic.Extract.Name, evals.RoleVerify: anthropic.Verify.Name, evals.RoleFounder: anthropic.Ask.Name},
		models.OpenAI:    {evals.RoleAsk: openai.Ask.Name, evals.RoleDraft: openai.Draft.Name, evals.RoleExtract: openai.Extract.Name, evals.RoleVerify: openai.Verify.Name, evals.RoleFounder: openai.Ask.Name},
	} {
		for role, name := range want {
			if got, err := models.Default(p, role); err != nil || got != name {
				t.Errorf("%s %s: %q %v, want %q", p, role, got, err, name)
			}
		}
	}
	if _, err := models.Default(models.Anthropic, "judge"); err == nil {
		t.Error("an unknown role's default")
	}
	if _, err := models.Default("cohere", evals.RoleAsk); err == nil {
		t.Error("an unknown provider's default")
	}
}

func TestProviders(t *testing.T) {
	c := catalog(t)
	for _, s := range []string{"anthropic", "openai"} {
		if p, err := models.ParseProvider(s); err != nil || string(p) != s {
			t.Errorf("%s: %v", s, err)
		}
	}
	if _, err := models.ParseProvider("bedrock"); err == nil {
		t.Error("bedrock parsed")
	}
	if models.Anthropic.KeyEnv() != "ANTHROPIC_API_KEY" || models.OpenAI.KeyEnv() != "OPENAI_API_KEY" {
		t.Error("key variables")
	}
	ask, _ := models.Default(models.OpenAI, evals.RoleAsk)
	if p, ok := models.ProviderOf(c, ask); !ok || p != models.OpenAI {
		t.Errorf("%s is %s", ask, p)
	}
	haiku, _ := models.Default(models.Anthropic, evals.RoleExtract)
	if p, ok := models.ProviderOf(c, haiku); !ok || p != models.Anthropic {
		t.Errorf("%s is %s", haiku, p)
	}
	if _, ok := models.ProviderOf(c, "no-such-model"); ok {
		t.Error("an unknown model has a provider")
	}
}

// TestReplayIsLive: a replay binding prices, and gives requests the room,
// exactly as the live one does, so a request (and its tape key) is the same
// either way; it has no model.
func TestReplayIsLive(t *testing.T) {
	c := catalog(t)
	for _, p := range []models.Provider{models.Anthropic, models.OpenAI} {
		for _, role := range roles {
			live, err := models.Bind(models.Config{Provider: p, Key: "not-a-real-key"}, c, role)
			if err != nil {
				t.Fatalf("%s %s live: %v", p, role, err)
			}
			replay, err := models.Bind(models.Config{Provider: p, Replay: true}, c, role)
			if err != nil {
				t.Fatalf("%s %s replay: %v", p, role, err)
			}
			if live.Binding.Model == nil || replay.Binding.Model != nil {
				t.Errorf("%s %s: live model %v, replay model %v", p, role, live.Binding.Model, replay.Binding.Model)
			}
			if live.Binding.Pricer != replay.Binding.Pricer || live.Binding.MaxOutput != replay.Binding.MaxOutput || live.Binding.Window != replay.Binding.Window {
				t.Errorf("%s %s: live %+v, replay %+v", p, role, live.Binding, replay.Binding)
			}
			name, _ := models.Default(p, role)
			if live.ID != string(p)+"/"+name+"/"+string(role) || live.ID != replay.ID || live.Name != name || live.Role != role || live.Provider != p {
				t.Errorf("%s %s: %+v", p, role, live)
			}
			if live.Binding.Pricer.Output == 0 || live.Binding.MaxOutput <= 0 {
				t.Errorf("%s %s: unpriced or no room: %+v", p, role, live.Binding)
			}
		}
	}
}

func TestBindNamed(t *testing.T) {
	c := catalog(t)
	draft, _ := models.Default(models.Anthropic, evals.RoleDraft)
	b, err := models.Bind(models.Config{Provider: models.Anthropic, Model: draft, Replay: true}, c, evals.RoleExtract)
	if err != nil || b.Name != draft || !strings.Contains(b.ID, draft) {
		t.Fatalf("%v %+v", err, b)
	}
	if _, err := models.Bind(models.Config{Provider: models.Anthropic, Model: "claude-unknown", Replay: true}, c, evals.RoleAsk); err == nil {
		t.Error("an unpriced model bound")
	}
	if _, err := models.Bind(models.Config{Provider: models.Anthropic}, c, evals.RoleAsk); err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Errorf("no key: %v", err)
	}
	if _, err := models.Bind(models.Config{Provider: "bedrock", Replay: true}, c, evals.RoleAsk); err == nil {
		t.Error("an unknown provider bound")
	}
	if _, err := models.Bind(models.Config{Provider: models.Anthropic, Replay: true}, c, "judge"); err == nil {
		t.Error("an unknown role bound")
	}
	if _, err := models.Bind(models.Config{Provider: models.Anthropic, Model: draft, Key: "k"}, c, "judge"); err == nil {
		t.Error("an unknown role bound live")
	}
}
