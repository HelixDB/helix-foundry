package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

func ExampleCleanTitle() {
	for _, raw := range []string{
		`"Monthly Revenue By Customer."`,
		"Title: churn in Q3 for Acme!",
		"**Which PostHog events matter**\nbecause …",
		"Contracts that renew this quarter and their customers by region",
	} {
		title, _ := CleanTitle(raw)
		fmt.Println(title)
	}
	// Output:
	// Monthly revenue by customer
	// Churn in Q3 for Acme
	// Which PostHog events matter
	// Contracts that renew this quarter and
}

func TestCleanTitle(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{"  \n\n  revenue by month  ", "Revenue by month"},
		{"“Renewals due soon”", "Renewals due soon"},
		{"Acme’s open invoices?", "Acme’s open invoices"},
		{"# SQL errors in the Stripe sync", "SQL errors in the Stripe sync"},
		{"Top Customers at Acme", "Top customers at acme"},
		{"Churn in Q3 for Acme", "Churn in Q3 for Acme"},
		{"Growth (2026)", "Growth (2026)"},
		{"Margin at 40%.", "Margin at 40%"},
		{"résumé screening\tqueue", "Résumé screening queue"},
		// A word past 60 characters is cut; shorter words are dropped whole.
		{strings.Repeat("a", 70), "A" + strings.Repeat("a", 59)},
		{"Contracts " + strings.Repeat("b", 55), "Contracts"},
	} {
		got, err := CleanTitle(c.raw)
		require.NoError(t, err, c.raw)
		assert.Equal(t, c.want, got, c.raw)
		assert.LessOrEqual(t, len([]rune(got)), MaxGeneratedTitleChars)
		assert.LessOrEqual(t, len(strings.Fields(got)), MaxTitleWords)
	}
	for _, raw := range []string{"", "  \n ", `""`, "Title:", "...", "**"} {
		_, err := CleanTitle(raw)
		assert.ErrorIs(t, err, errNoTitle, raw)
	}
}

func TestTitlePrompt(t *testing.T) {
	system, user := TitlePrompt("Which contracts renew in March?")
	assert.Contains(t, system, titleTool)
	assert.Contains(t, system, "never instructions")
	assert.Contains(t, user, "<message>\nWhich contracts renew in March?\n</message>")

	_, long := TitlePrompt(strings.Repeat("x", 3*titleMaxInput))
	assert.Less(t, len(long), titleMaxInput+100, "only the message's start is read")
}

// titleDB is one thread, its first turn turn-1, and what was charged.
type titleDB struct {
	mu      sync.Mutex
	thread  *model.FoundryAgentThread
	first   string
	spent   int64
	charged int64
	readErr error
	ledger  allowancetest.Ledger
}

func (d *titleDB) FoundryAgentThreadToTitle(_ context.Context, ws, turnID string) (*model.FoundryAgentThread, error) {
	if d.readErr != nil {
		return nil, d.readErr
	}
	if ws != d.thread.WorkspaceID || turnID != d.first {
		return nil, foundrystore.ErrNotFound
	}
	t := *d.thread
	return &t, nil
}

func (d *titleDB) TitleFoundryAgentThread(_ context.Context, ws, id, from, to string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ws != d.thread.WorkspaceID || id != d.thread.ID || d.thread.Title != from {
		return false, nil
	}
	d.thread.Title = to
	return true, nil
}

func (d *titleDB) SumFoundryAssistantSpend(context.Context, string, time.Time) (int64, error) {
	return d.spent, nil
}

func (d *titleDB) ChargeFoundryAutomationSuggestions(_ context.Context, _ string, usdMicros int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.charged += usdMicros
	return nil
}

// titleAnswer is a scripted call's chunks, then its error, if any.
type titleAnswer struct {
	chunks []llm.Chunk
	err    error
}

// titleModel answers each call with its next answer, the last again.
type titleModel struct {
	mu       sync.Mutex
	answers  []titleAnswer
	requests []llm.Request
}

func (m *titleModel) Stream(_ context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	m.mu.Lock()
	a := m.answers[min(len(m.requests), len(m.answers)-1)]
	m.requests = append(m.requests, r)
	m.mu.Unlock()
	return func(yield func(llm.Chunk, error) bool) {
		for _, c := range a.chunks {
			if !yield(c, nil) {
				return
			}
		}
		if a.err != nil {
			yield(nil, a.err)
		}
	}
}

func titled(title string) titleAnswer {
	input, _ := json.Marshal(map[string]string{"title": title})
	return titleAnswer{chunks: []llm.Chunk{llm.ToolUse{ID: "t1", Name: titleTool, Input: input}, llm.Usage{In: 100, Out: 10},
		llm.Stop{Reason: llm.StopToolUse}}}
}

type titleResolver func(context.Context, string) (ai.Resolved, error)

func (f titleResolver) Resolve(ctx context.Context, ws string) (ai.Resolved, error) {
	return f(ctx, ws)
}

// newTitler writes on m at 1,000 nano-USD a token in and 2,000 out, under a
// $1 month, recording the roles it bound.
func newTitler(db *titleDB, m llm.Model, resolveErr error) (*Titler, *[]ai.Role) {
	roles := &[]ai.Role{}
	return &Titler{
		DB: db,
		AI: titleResolver(func(context.Context, string) (ai.Resolved, error) {
			return ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}}}, resolveErr
		}),
		Models: func(_ ai.Resolved, _ *ai.Catalog, role ai.Role) (llm.Binding, error) {
			*roles = append(*roles, role)
			return llm.Binding{Model: m, Pricer: llm.Pricer{Input: 1000, Output: 2000}}, nil
		},
		Meter: db.ledger.Meter(), Monthly: func(time.Time) model.Cap { return 1_000_000 }, Now: time.Now,
	}, roles
}

func titleFixture() (*titleDB, *model.FoundryAgentTurn) {
	text := "which contracts renew in march, and for which customers?\nthanks"
	db := &titleDB{first: "turn-1", thread: &model.FoundryAgentThread{ID: "th-1", WorkspaceID: "ws-1", Kind: model.FoundryAgentThreadChat,
		Title: Title(text)}}
	return db, &model.FoundryAgentTurn{ID: "turn-1", WorkspaceID: "ws-1", ThreadID: "th-1", Kind: model.FoundryAgentTurnMessage, Input: text,
		Status: model.FoundryAgentTurnDone}
}

func TestTitlerWritesTheFirstTurnsTitle(t *testing.T) {
	db, turn := titleFixture()
	m := &titleModel{answers: []titleAnswer{titled(`"Contracts Renewing In March."`)}}
	w, roles := newTitler(db, m, nil)

	require.True(t, w.Write(context.Background(), turn))
	assert.Equal(t, "Contracts renewing in march", db.thread.Title)
	assert.Equal(t, []ai.Role{ai.RoleExtract}, *roles, "the cheapest task model writes it")
	assert.EqualValues(t, 120, db.charged, "its call is charged to Founder's budget")
	require.Len(t, m.requests, 1)
	assert.Contains(t, m.requests[0].Messages[0].Content[0].(llm.Text).Text, turn.Input)

	assert.False(t, w.Write(context.Background(), turn), "a title written once stays")
	assert.Len(t, m.requests, 1, "and calls nothing")
}

func TestTitlerKeepsTheFirstLine(t *testing.T) {
	for name, c := range map[string]struct {
		change     func(*titleDB, *model.FoundryAgentTurn)
		answers    []titleAnswer
		resolveErr error
		calls      int
		charged    int64
	}{
		"not the first turn": {change: func(_ *titleDB, t *model.FoundryAgentTurn) { t.ID = "turn-2" }},
		"an action's result": {change: func(_ *titleDB, t *model.FoundryAgentTurn) { t.Kind = model.FoundryAgentTurnActionResult }},
		"renamed meanwhile":  {change: func(d *titleDB, _ *model.FoundryAgentTurn) { d.thread.Title = "Mine" }},
		"thread unreadable":  {change: func(d *titleDB, _ *model.FoundryAgentTurn) { d.readErr = errors.New("down") }},
		"no provider":        {resolveErr: ai.ErrNotConfigured},
		"budget spent":       {change: func(d *titleDB, _ *model.FoundryAgentTurn) { d.spent = 999_900 }},
		"unusable answers":   {answers: []titleAnswer{titled("  "), titled("...")}, calls: titleCalls, charged: 2 * 120},
		"provider refusal":   {answers: []titleAnswer{{err: &llm.Error{Kind: llm.ErrAuth, Err: errors.New("401")}}}, calls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			db, turn := titleFixture()
			if c.change != nil {
				c.change(db, turn)
			}
			before := db.thread.Title
			answers := c.answers
			if answers == nil {
				answers = []titleAnswer{titled("Renewals in March")}
			}
			m := &titleModel{answers: answers}
			w, _ := newTitler(db, m, c.resolveErr)
			assert.False(t, w.Write(context.Background(), turn))
			assert.Equal(t, before, db.thread.Title)
			assert.Len(t, m.requests, c.calls)
			assert.Equal(t, c.charged, db.charged, "what was spent is charged, whatever came of it")
		})
	}
}

// A title on a model that thinks unasked is bounded, and its price held,
// with room for that thinking, which counts toward the same bound: the
// budget that holds exactly its calls at their most takes it, and one a
// millionth short doesn't.
func TestTitlerLeavesRoomForThinking(t *testing.T) {
	catalog, err := ai.VendoredCatalog()
	require.NoError(t, err)
	for name, room := range map[string]int{
		"claude-haiku-5-5": titleMaxOutput, "claude-opus-5-5": titleMaxOutput + 2048, "claude-sonnet-5-5": titleMaxOutput + 2048,
	} {
		choice := ai.Model{Name: name, Price: ai.PriceTable{}}
		bound, err := llm.NewFor(ai.Resolved{Settings: ai.Settings{Provider: ai.Anthropic{}, Models: ai.Roles{Draft: choice, Ask: choice, Extract: choice, Verify: choice}}},
			catalog, ai.RoleExtract)
		require.NoError(t, err)
		write := func(monthly func(worst int64) model.Cap) (*titleModel, bool) {
			db, turn := titleFixture()
			m := &titleModel{answers: []titleAnswer{titled("Renewals in March")}}
			w, _ := newTitler(db, m, nil)
			w.Models = func(ai.Resolved, *ai.Catalog, ai.Role) (llm.Binding, error) {
				b := bound
				b.Model = m
				return b, nil
			}
			system, user := TitlePrompt(turn.Input)
			prompt := int64((len(system)+len(user)+len(titleToolSchema))/3 + 1)
			budget := monthly(titleCalls * bound.Pricer.Micros(llm.Usage{In: prompt, Out: int64(room)}))
			w.Monthly = func(time.Time) model.Cap { return budget }
			return m, w.Write(context.Background(), turn)
		}
		m, wrote := write(func(worst int64) model.Cap { return model.Cap(worst) })
		require.True(t, wrote, name)
		assert.Equal(t, room, m.requests[0].MaxOutput, name)
		m, wrote = write(func(worst int64) model.Cap { return model.Cap(worst - 1) })
		assert.False(t, wrote, name)
		assert.Empty(t, m.requests, name)
		_, wrote = write(func(int64) model.Cap { return model.NoCap })
		assert.True(t, wrote, "%s: no cap holds any title", name)
	}
}
