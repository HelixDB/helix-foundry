package connector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestGoogleTextBounds(t *testing.T) {
	answer := func(status int, body string) func(*http.Request) (int, string) {
		return func(*http.Request) (int, string) { return status, body }
	}
	const tooLarge = "Content not read: the file is over 10 MiB."
	xml := "  <?xml version=\"1.0\"?>\n<list>\n\t<item price=\"49\">Starter</item>\n</list>\n"
	over := strings.Repeat("a", googleOfficeMaxBytes+1)
	files := `{"files":[` + strings.Join([]string{
		googleChangeFile("deck", googleSlidesType, "2026-10-29T08:00:00Z", "1", ""),
		googleChangeFile("bigdeck", googleSlidesType, "2026-10-29T08:00:00Z", "1", ""),
		googleChangeFile("xml", "text/xml", "2026-10-29T08:00:00Z", "1", `,"size":"90"`),
		googleChangeFile("app", "application/xml", "2026-10-29T08:00:00Z", "1", `,"size":"90"`),
		googleChangeFile("tsv", "text/plain", "2026-10-29T08:00:00Z", "1", `,"size":"9"`),
		googleChangeFile("full", "text/csv", "2026-10-29T08:00:00Z", "1", ""),
		googleChangeFile("unsized", "text/plain", "2026-10-29T08:00:00Z", "1", ""),
		googleChangeFile("stale", "text/csv", "2026-10-29T08:00:00Z", "1", `,"size":"9"`),
	}, ",") + `]}`
	w := &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
		"/drive/v3/files":             answer(http.StatusOK, files),
		"/drive/v3/drives":            googleDrivesRoute(t, map[string]string{"": `{"drives":[]}`}),
		"/drive/v3/files/deck/export": answer(http.StatusOK, "\ufeffKickoff\r\nJanuary\r\n"),
		"/drive/v3/files/bigdeck/export": googleFailure(http.StatusForbidden, "This file is too large to be exported.",
			"exportSizeLimitExceeded"),
		"/drive/v3/files/xml":     answer(http.StatusOK, "\ufeff"+xml),
		"/drive/v3/files/app":     answer(http.StatusOK, xml),
		"/drive/v3/files/tsv":     answer(http.StatusOK, "\t a\tb\n"),
		"/drive/v3/files/full":    answer(http.StatusOK, over[1:]),
		"/drive/v3/files/unsized": answer(http.StatusOK, over),
		"/drive/v3/files/stale":   answer(http.StatusOK, over),
	}}
	// A cursor of version 1, from before the text stream, expires; the full read that follows offers the files.
	_, err := googleAt(t, w).Changes(context.Background(), googleSource(), []Table{{Name: "files"}},
		json.RawMessage(`{"version":1,"subject":"ada@acme.com","event_days":90,"files":{"user":"100"}}`), nil)
	if !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("version 1 cursor: err = %v", err)
	}
	docs := &granolaDocs{want: map[string]bool{"text": true}}
	if _, err := googleAt(t, w).SyncPass(context.Background(), googleSource(), []Table{{Name: "files"}},
		map[string]RowWriter{"files": &rowSink{}}, docs); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, put := range docs.puts {
		_, body, _ := strings.Cut(string(put.doc.Text), "File id: "+put.doc.ExternalID+"\n\n")
		got[put.stream+" "+put.doc.ExternalID] = strings.TrimSuffix(body, "\n")
	}
	for id, want := range map[string]string{
		"deck":    "Kickoff\nJanuary",
		"bigdeck": "Content not read: the presentation is over Drive's 10 MB export limit.",
		"xml":     xml,
		"app":     xml,
		"tsv":     "\t a\tb\n",
		"full":    over[1:],
		"unsized": tooLarge,
		"stale":   tooLarge,
	} {
		if got["text "+id] != want {
			t.Errorf("%s = %.200q, want %.200q", id, got["text "+id], want)
		}
	}
	if len(docs.drops) != 0 {
		t.Errorf("drops = %v", docs.drops)
	}
	asked := w.requested("/drive/v3/files/")
	for _, want := range []string{"/drive/v3/files/deck/export?mimeType=text%2Fplain", "/drive/v3/files/xml?alt=media&supportsAllDrives=true"} {
		if !slices.Contains(asked, want) {
			t.Errorf("asked = %v, want %s", asked, want)
		}
	}
}
