package connector

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

type mollieTestChanges struct {
	ChangeWriter
	ids []any
}

func (w *mollieTestChanges) Upsert(_ string, row map[string]any) error {
	w.ids = append(w.ids, row["id"])
	return nil
}

// The replay window hangs on the previous cursor, and reaching its end stops
// only the current profile's list.
func TestMollieChangesReplaysFromCursor(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/profiles" {
			fmt.Fprint(w, `{"_embedded":{"profiles":[{"id":"pfl_a"},{"id":"pfl_b"}]},"_links":{"next":null}}`)
			return
		}
		p := r.URL.Query().Get("profileId")
		fmt.Fprintf(w, `{"_embedded":{"payments":[{"id":"new_%s","createdAt":"2026-05-28T00:00:00+00:00"},{"id":"old_%s","createdAt":"2026-05-20T00:00:00+00:00"}]},"_links":{"next":null}}`, p, p)
	}))
	defer server.Close()
	k := kindOf(t, NewCatalog(Endpoints{Mollie: server.URL + "/v2"}, Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mollie").(*mollieKind)
	prior := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	// A cursor is an object; those stored before it was are the time alone.
	for _, cursor := range []json.RawMessage{encodeJSON(mollieCursor{At: prior}), encodeJSON(prior)} {
		w := &mollieTestChanges{}
		next, err := k.Changes(t.Context(), Source{Secret: "synthetic"}, []Table{{Name: "payments"}}, cursor, w)
		if err != nil {
			t.Fatal(err)
		}
		if want := []any{"new_pfl_a", "new_pfl_b"}; !reflect.DeepEqual(w.ids, want) {
			t.Fatalf("rows = %v", w.ids)
		}
		var c mollieCursor
		if err := json.Unmarshal(next, &c); err != nil || !c.At.After(prior) {
			t.Fatalf("cursor = %s, %v", next, err)
		}
	}
	for _, cursor := range []string{`{}`, `"c0"`, `7`} {
		if _, err := k.Changes(t.Context(), Source{Secret: "synthetic"}, nil, json.RawMessage(cursor), &mollieTestChanges{}); !errors.Is(err, ErrCursorExpired) {
			t.Fatalf("cursor %s: err = %v", cursor, err)
		}
	}
}
