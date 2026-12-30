package connector

import (
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"
)

func TestKeepLastReset(t *testing.T) {
	type status struct {
		Position    string     `json:"position"`
		LastResetAt *time.Time `json:"last_reset_at"`
		LastReset   string     `json:"last_reset"`
	}
	decode := func(t *testing.T, cursor json.RawMessage) status {
		t.Helper()
		var c struct {
			CDC status `json:"cdc"`
		}
		if err := json.Unmarshal(cursor, &c); err != nil {
			t.Fatalf("decode %s: %v", cursor, err)
		}
		return c.CDC
	}
	prev := json.RawMessage(`{"lsn":"0/1","cdc":{"position":"s at 0/1","last_reset_at":"2026-10-22T20:56:26Z","last_reset":"orders: truncate"}}`)

	// A reconcile or a manual full read is not a reset, so the status keeps
	// saying when the log last could not be followed.
	t.Run("carries the previous reset across a full read", func(t *testing.T) {
		next := KeepLastReset(json.RawMessage(`{"lsn":"0/9","cdc":{"position":"s at 0/9"}}`), prev, nil)
		got := decode(t, next)
		if got.Position != "s at 0/9" || got.LastReset != "orders: truncate" || got.LastResetAt == nil || !got.LastResetAt.Equal(time.Date(2026, 10, 22, 20, 56, 26, 0, time.UTC)) {
			t.Fatalf("status = %+v", got)
		}
		var c map[string]json.RawMessage
		if err := json.Unmarshal(next, &c); err != nil || string(c["lsn"]) != `"0/9"` {
			t.Fatalf("cursor = %s", next)
		}
	})
	// A purged binlog or a dropped slot is the reset the customer needs to see:
	// it is why every table was copied again.
	t.Run("records the lost position that forced the full read", func(t *testing.T) {
		before := time.Now().Add(-time.Second)
		got := decode(t, KeepLastReset(json.RawMessage(`{"cdc":{"position":"s at 0/9"}}`), prev, &PositionLostError{Reason: "missing"}))
		if got.LastReset != "missing" || got.LastResetAt == nil || got.LastResetAt.Before(before) {
			t.Fatalf("status = %+v", got)
		}
	})
	// Start sees what the change read cannot, such as a slot that lost WAL.
	t.Run("keeps a reset the full read recorded itself", func(t *testing.T) {
		next := json.RawMessage(`{"cdc":{"position":"s at 0/9","last_reset_at":"2026-10-23T00:00:00Z","last_reset":"lost"}}`)
		if got := KeepLastReset(next, prev, &PositionLostError{Reason: "missing"}); string(got) != string(next) {
			t.Fatalf("cursor = %s", got)
		}
	})
	// An expiry that is not a lost position, such as CDC turned on, records nothing new.
	t.Run("treats a plain expiry as no reset", func(t *testing.T) {
		got := decode(t, KeepLastReset(json.RawMessage(`{"cdc":{"position":"s at 0/9"}}`), prev, ErrCursorExpired))
		if got.LastReset != "orders: truncate" {
			t.Fatalf("status = %+v", got)
		}
	})
	// Kinds that follow no log, and connectors leaving CDC, have no status to fill.
	t.Run("leaves a cursor without a CDC status alone", func(t *testing.T) {
		for _, next := range []json.RawMessage{nil, json.RawMessage(`"c0"`), json.RawMessage(`{"columns":{"orders":null}}`)} {
			if got := KeepLastReset(next, prev, &PositionLostError{Reason: "missing"}); string(got) != string(next) {
				t.Fatalf("KeepLastReset(%s) = %s", next, got)
			}
		}
	})
	// The first full read of a log has no earlier reset to show.
	t.Run("adds nothing when there was no earlier reset", func(t *testing.T) {
		next := json.RawMessage(`{"cdc":{"position":"s at 0/9"}}`)
		if got := KeepLastReset(next, nil, nil); string(got) != string(next) {
			t.Fatalf("cursor = %s", got)
		}
	})
	// A connector's lost position must still be recognised as an expired cursor.
	t.Run("is an expired cursor", func(t *testing.T) {
		if !errors.Is(&PositionLostError{Reason: "missing"}, ErrCursorExpired) {
			t.Fatal("a lost position is not ErrCursorExpired")
		}
	})
}

// TestFullReadTries keeps failed full reads in a cursor beside the kind's
// own fields, and leaves a cursor that keeps none as it is.
func TestFullReadTries(t *testing.T) {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	tries := map[string]FullReadTry{"coupon_codes": {At: at, Soon: true}, "coupons": {At: at}}
	for cursor, bare := range map[string]string{"": "", `{}`: "", `{"since":12345678901234567890}`: `{"since":12345678901234567890}`} {
		kept := KeepFullReadTries(json.RawMessage(cursor), tries)
		if got := FullReadTries(kept); !maps.Equal(got, tries) {
			t.Fatalf("%q keeps %v", cursor, got)
		}
		if got := FullReadTries(KeepFullReadTries(kept, map[string]FullReadTry{"coupons": {At: at}})); len(got) != 1 {
			t.Fatalf("%q keeps %v beside the new", cursor, got)
		}
		if got := KeepFullReadTries(kept, nil); string(got) != bare {
			t.Fatalf("%q without them is %q", cursor, got)
		}
	}
	for _, cursor := range []string{"", `{"since":1}`, `[1]`, `not json`, `{"full_read_tries":7,"since":1}`} {
		if got := FullReadTries(json.RawMessage(cursor)); got == nil || len(got) != 0 {
			t.Fatalf("%q keeps %v", cursor, got)
		}
	}
	for _, cursor := range []string{"", `{ "since": 1 }`, `[1]`} {
		if got := KeepFullReadTries(json.RawMessage(cursor), nil); string(got) != cursor {
			t.Fatalf("%q became %q", cursor, got)
		}
	}
}

// TestMissedDocuments keeps missed documents in a cursor beside every other
// field, and leaves a cursor that keeps none as it is.
func TestMissedDocuments(t *testing.T) {
	missed := MissedDocuments{"files": {"1": MissRefused, "2": MissSkipped}}
	for cursor, bare := range map[string]string{"": "", `{}`: "", `{"since":12345678901234567890}`: `{"since":12345678901234567890}`} {
		kept := KeepMissedDocuments(json.RawMessage(cursor), missed)
		if got := MissedDocumentsOf(kept); len(got) != 1 || !maps.Equal(got["files"], missed["files"]) {
			t.Fatalf("%q keeps %v", cursor, got)
		}
		tries := map[string]FullReadTry{"orders": {Soon: true}}
		if got := MissedDocumentsOf(KeepFullReadTries(kept, tries)); len(got["files"]) != 2 {
			t.Fatalf("%q keeps %v beside the tries", cursor, got)
		}
		for _, none := range []MissedDocuments{nil, {}} {
			if got := KeepMissedDocuments(kept, none); string(got) != bare {
				t.Fatalf("%q without them is %q", cursor, got)
			}
		}
	}
	for _, cursor := range []string{"", `{"since":1}`, `[1]`, `not json`, `{"missed_documents":7,"since":1}`} {
		if got := MissedDocumentsOf(json.RawMessage(cursor)); got == nil || len(got) != 0 {
			t.Fatalf("%q keeps %v", cursor, got)
		}
	}
	for _, cursor := range []string{"", `{ "since": 1 }`, `[1]`} {
		if got := KeepMissedDocuments(json.RawMessage(cursor), nil); string(got) != cursor {
			t.Fatalf("%q became %q", cursor, got)
		}
	}
	for reason, want := range map[MissReason]string{
		MissRefused: "sevdesk refused the download or sent nothing", MissUnanswered: "sevdesk didn't answer",
		MissSkipped: "Helix stopped asking after others failed", MissUndated: "sevdesk gives no usable date", "newer": "the read failed",
	} {
		if got := reason.Text("sevdesk"); got != want {
			t.Errorf("%s reads %q, want %q", reason, got, want)
		}
	}
}
