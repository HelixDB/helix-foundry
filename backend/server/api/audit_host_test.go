package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/oklog/ulid/v2"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// hostLog is an audit log that keeps what it's given, or refuses it.
type hostLog struct {
	events []audit.Event
	err    error
}

func (l *hostLog) AppendFoundryAuditEvent(_ context.Context, ev audit.Event) error {
	if l.err != nil {
		return l.err
	}
	l.events = append(l.events, ev)
	return nil
}

func roleChanged() audit.Event {
	return audit.Event{WorkspaceID: "01JWS0000000000000000000WS", Action: audit.ActionMemberRoleChanged,
		Resource: audit.Resource{Type: audit.ResourceTypeMember, ID: "user-2"},
		Details:  audit.Details{Fields: map[string]string{"role": "WORKSPACE_ROLE_ADMIN"}}}
}

// A host's change is written once, as the caller who made it (a person, a
// key, and how they came), under an id minted here, with its name clipped
// to the log's limit.
func TestRecordHostChangeWrites(t *testing.T) {
	for name, tc := range map[string]struct {
		by   ports.Actor
		want audit.Actor
	}{
		"a person on the site": {ports.Actor{Source: ports.SourceUser, UserID: "user-1"}, audit.User{ID: "user-1", Source: audit.UserApp}},
		"a person over MCP":    {ports.Actor{Source: ports.SourceMCP, UserID: "user-1"}, audit.User{ID: "user-1", Source: audit.UserMCP}},
		"a person's run":       {ports.Actor{Source: ports.SourceUser, UserID: "user-1", Via: ports.ViaAutomation, AutomationRunID: "run"}, audit.User{ID: "user-1", Source: audit.UserApp}},
		"an agent key":         {ports.Actor{Source: ports.SourceUser, ServiceCredentialID: "cred-1"}, audit.AgentKey{ID: "cred-1", Source: audit.KeyAPI}},
		"a key in Founder":     {ports.Actor{Source: ports.SourceUser, ServiceCredentialID: "cred-1", Via: ports.ViaFounder}, audit.AgentKey{ID: "cred-1", Source: audit.KeyFounder}},
	} {
		t.Run(name, func(t *testing.T) {
			db := &hostLog{}
			before := testutil.ToFloat64(auditWrites.WithLabelValues(auditPathAfter, auditOutcomeOK))
			ev := roleChanged()
			ev.Resource.Name = strings.Repeat("é", audit.MaxNameRunes+10)
			RecordHostChange(context.Background(), db, tc.by, ev)
			if len(db.events) != 1 {
				t.Fatalf("%d events written", len(db.events))
			}
			got := db.events[0]
			if got.Actor != tc.want {
				t.Errorf("actor %#v, want %#v", got.Actor, tc.want)
			}
			if _, err := ulid.ParseStrict(got.ID); err != nil {
				t.Errorf("id %q: %v", got.ID, err)
			}
			if n := len([]rune(got.Resource.Name)); n != audit.MaxNameRunes {
				t.Errorf("name of %d runes", n)
			}
			if got.Action != audit.ActionMemberRoleChanged || got.Details.Fields["role"] != "WORKSPACE_ROLE_ADMIN" {
				t.Errorf("event %#v", got)
			}
			if testutil.ToFloat64(auditWrites.WithLabelValues(auditPathAfter, auditOutcomeOK)) != before+1 {
				t.Error("the write isn't counted")
			}
		})
	}
}

// Nothing is written for a caller the log can't name or an event it
// can't take, and a failed write is counted, never returned.
func TestRecordHostChangeWritesNothing(t *testing.T) {
	unattributed := auditUnattributed.WithLabelValues("host:member_role_changed")
	invalid := auditInvalid.WithLabelValues("host:connector_syncs_scheduled")
	missing := auditInvalid.WithLabelValues("host:member_removed")
	failed := auditWrites.WithLabelValues(auditPathAfter, auditOutcomeFailed)
	person := ports.Actor{Source: ports.SourceUser, UserID: "user-1"}
	for _, tc := range []struct {
		name  string
		by    ports.Actor
		ev    func() audit.Event
		err   error
		count func() float64
	}{
		{"no one", ports.Actor{Source: ports.SourceUser}, roleChanged, nil, func() float64 { return testutil.ToFloat64(unattributed) }},
		{"an event source's sender", ports.Actor{Source: ports.SourceEventSource, EventSourceTokenID: "tok"}, roleChanged, nil,
			func() float64 { return testutil.ToFloat64(unattributed) }},
		{"a worker's action", person, func() audit.Event {
			ev := roleChanged()
			ev.Action = audit.ActionConnectorSyncsScheduled
			return ev
		}, nil, func() float64 { return testutil.ToFloat64(invalid) }},
		{"no resource id", person, func() audit.Event {
			ev := roleChanged()
			ev.Action, ev.Resource.ID = audit.ActionMemberRemoved, ""
			return ev
		}, nil, func() float64 { return testutil.ToFloat64(missing) }},
		{"a refused write", person, roleChanged, errors.New("down"), func() float64 { return testutil.ToFloat64(failed) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &hostLog{err: tc.err}
			before := tc.count()
			RecordHostChange(context.Background(), db, tc.by, tc.ev())
			if len(db.events) != 0 {
				t.Fatalf("%d events written", len(db.events))
			}
			if tc.count() != before+1 {
				t.Error("not counted")
			}
		})
	}
}

// A host records a member's new role once the change has been made.
func ExampleRecordHostChange() {
	db := &hostLog{}
	RecordHostChange(context.Background(), db, ports.Actor{Source: ports.SourceUser, UserID: "user-1"}, audit.Event{
		WorkspaceID: "01JWS0000000000000000000WS",
		Action:      audit.ActionMemberRoleChanged,
		Resource:    audit.Resource{Type: audit.ResourceTypeMember, ID: "user-2"},
		Details:     audit.Details{Fields: map[string]string{"role": "WORKSPACE_ROLE_ADMIN"}},
	})
	ev := db.events[0]
	kind, actorID, source, _, _ := audit.Columns(ev.Actor)
	fmt.Println(ev.Action.Key(), kind.Key(), actorID, source.Key(), ev.Resource.ID, ev.Details.Fields["role"])
	// Output: member_role_changed user user-1 app user-2 WORKSPACE_ROLE_ADMIN
}
