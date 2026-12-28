package connector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
)

// The live test reads a real Apollo team as Foundry does, and changes
// nothing in it. It runs only when FOUNDRY_LIVE_APOLLO holds the team as
// JSON (other fields are ignored):
//
//	{"key": "<a scoped API key>", "seeded": {"contacts": 3, "accounts": 2, "deals": 1, "tasks": 1, "lists": 1},
//	 "unavailable": ["sequences"]}
//
// key is a scoped key ticking exactly the endpoints of apolloEndpoints.
// seeded is the least rows each table holds; unavailable the tables the
// team's plan or the key can't read (a Free team's, say), which a test
// lists with why and a sync never reads.
type apolloLiveTeam struct {
	Key         string         `json:"key"`
	Seeded      map[string]int `json:"seeded"`
	Unavailable []string       `json:"unavailable"`
}

func TestApolloLive(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_APOLLO")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_APOLLO is not set")
	}
	var team apolloLiveTeam
	if err := json.Unmarshal([]byte(raw), &team); err != nil || team.Key == "" {
		t.Fatalf("FOUNDRY_LIVE_APOLLO is not a team: %v", err)
	}
	ctx := context.Background()
	k := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "apollo").(*apolloKind)
	src := Source{Secret: team.Key}

	t.Run("a wrong key reads nothing", func(t *testing.T) {
		d, err := k.Discover(ctx, Source{Secret: strings.Repeat("Wr0ng", 5)})
		var auth *AuthError
		if !errors.As(err, &auth) || len(d.Tables) != 0 {
			t.Fatalf("a wrong key: %d tables, %v", len(d.Tables), err)
		}
	})

	var d Discovery
	t.Run("a test lists what the key reads and why not the rest", func(t *testing.T) {
		var err error
		if d, err = k.Discover(Interactive(ctx), src); err != nil {
			t.Fatal(err)
		}
		reasons := map[string]string{}
		for _, u := range d.Unavailable {
			reasons[u.Name] = u.Reason
			t.Logf("unavailable: %s: %s", u.Name, u.Reason)
		}
		for _, name := range team.Unavailable {
			if reasons[name] == "" {
				t.Errorf("%s is readable, want it unavailable", name)
			}
		}
		if len(d.Tables)+len(d.Unavailable) != len(apolloTables) {
			t.Fatalf("%d tables and %d unavailable, want %d", len(d.Tables), len(d.Unavailable), len(apolloTables))
		}
		for _, w := range d.Warnings {
			t.Logf("warning: %s", w)
		}
	})

	t.Run("a sync reads every readable table", func(t *testing.T) {
		tables := make([]Table, 0, len(d.Tables))
		sinks := map[string]*rowSink{}
		writers := map[string]RowWriter{}
		for _, table := range d.Tables {
			tables = append(tables, Table{Name: table.Name})
			sinks[table.Name] = &rowSink{}
			writers[table.Name] = sinks[table.Name]
		}
		if _, err := k.SyncPass(ctx, src, tables, writers, noDocuments{}); err != nil {
			t.Fatal(err)
		}
		for table, least := range team.Seeded {
			if sinks[table] == nil {
				t.Errorf("%s isn't readable, seeded %d", table, least)
			} else if got := len(sinks[table].rows); got < least {
				t.Errorf("%s holds %d rows, seeded %d", table, got, least)
			}
		}
		for name, sink := range sinks {
			table, _ := apolloTableOf(name)
			for _, row := range sink.rows {
				if len(row) != len(table.columns) {
					t.Fatalf("%s row has %d columns, want %d", name, len(row), len(table.columns))
				}
			}
		}
	})

	t.Run("Apollo says each endpoint's limits and a search's display limit", func(t *testing.T) {
		c := k.client(src)
		s, _ := apolloSourceOf("contacts")
		status, header, body, err := c.do(ctx, http.MethodPost, s.path, nil, map[string]any{"page": 1, "per_page": 1})
		if err != nil || status != http.StatusOK {
			t.Fatalf("HTTP %d, %v", status, err)
		}
		for _, name := range []string{"X-Rate-Limit-Minute", "X-Rate-Limit-Hourly", "X-Rate-Limit-24-Hour", "X-24-Hour-Requests-Left"} {
			n, err := strconv.Atoi(header.Get(name))
			if err != nil || n < 0 {
				t.Errorf("%s = %q", name, header.Get(name))
			}
			t.Logf("%s: %s", name, header.Get(name))
		}
		a, err := s.decode(body)
		if err != nil || a.total < 0 {
			t.Fatalf("decode: %+v, %v", a, err)
		}
		t.Logf("contacts: %d, partial %v, partial_results_limit %d", a.total, a.partial, a.limit)
	})
}
