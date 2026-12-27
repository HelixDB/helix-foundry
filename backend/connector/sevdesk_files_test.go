package connector

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

type sevdeskDocs struct {
	held         map[string]string
	put, dropped []string
}

func (d *sevdeskDocs) Want(_, id, version string) bool { return d.held[id] != version }
func (d *sevdeskDocs) Put(_ context.Context, _ string, doc Document) error {
	d.put = append(d.put, doc.ExternalID)
	d.held[doc.ExternalID] = doc.Version
	return nil
}
func (d *sevdeskDocs) Drop(_, id string) error { d.dropped = append(d.dropped, id); return nil }
func (d *sevdeskDocs) Held(_, id string) (string, bool) {
	v, ok := d.held[id]
	return v, ok
}
func (d *sevdeskDocs) Paused(string) bool { return false }

func TestSevdeskFiles(t *testing.T) {
	content := map[string]string{"11": "%PDF-1.7 a", "12": "\x89PNG", "14": "%PDF-1.7 b"}
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RequestURI())
		var id string
		switch r.URL.Path {
		case "/Document/11/download":
			id = "11"
		case "/Document/12/download":
			id = "12"
		case "/Document/13/download":
			w.WriteHeader(http.StatusForbidden)
			return
		case "/Invoice/4/getPdf":
			id = "14"
		case "/Document/15/download":
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"objects": map[string]any{"filename": "x.pdf",
			"base64Encoded": true, "content": base64.StdEncoding.EncodeToString([]byte(content[id]))}})
	}))
	defer srv.Close()
	k := sevdeskTestKind(t, srv.URL)
	c := k.client(Source{Secret: sevdeskTestToken})

	vouchers := sevdeskFilesOf("vouchers")
	for id, doc := range map[string]any{"1": "11", "2": "12", "3": "13", "5": nil, "6": "99"} {
		vouchers.add(map[string]any{"id": id, "document_id": doc, "voucher_date": "2026-01-0" + id})
	}
	docs := &sevdeskDocs{held: map[string]string{"3": "1-old"}}
	for range 2 {
		if err := c.offer(context.Background(), vouchers, docs); err != nil {
			t.Fatal(err)
		}
	}
	// The PDF is put once; the image and the missing file are dropped; the
	// refused one keeps what the stream holds.
	if !slices.Equal(docs.put, []string{"1"}) || docs.held["3"] != "1-old" || !slices.Contains(docs.dropped, "2") || !slices.Contains(docs.dropped, "6") || slices.Contains(docs.dropped, "3") {
		t.Fatalf("put %v, dropped %v, held %v", docs.put, docs.dropped, docs.held)
	}

	limited := sevdeskFilesOf("vouchers")
	limited.add(map[string]any{"id": "8", "document_id": "15", "voucher_date": "2026-01-08"})
	if err := c.offer(context.Background(), limited, docs); !errors.Is(err, errSevdeskLimited) {
		t.Fatalf("rate limit: %v", err)
	}

	asked = nil
	invoices := sevdeskFilesOf("invoices")
	invoices.add(map[string]any{"id": "4", "status": "200", "updated_at": "2026-01-02T10:00:00+01:00", "invoice_date": "2026-01-02"})
	invoices.add(map[string]any{"id": "7", "status": "100", "created_at": "2026-01-02T10:00:00+01:00"})
	if err := c.offer(context.Background(), invoices, docs); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(asked, []string{"/Invoice/4/getPdf?download=true&preventSendBy=true"}) {
		t.Fatalf("asked %v", asked)
	}
}

func TestSevdeskStreams(t *testing.T) {
	k := &sevdeskKind{}
	for settings, want := range map[string]int{`{}`: 0, `{"files":true}`: 2, `{"files":true,"tables":["vouchers"]}`: 1} {
		src := Source{Secret: sevdeskTestToken, Settings: json.RawMessage(settings)}
		if got := k.Streams(src); len(got) != want {
			t.Errorf("%s: %d streams, want %d", settings, len(got), want)
		}
		prepared, err := k.Prepare(src)
		if err != nil || len(k.Streams(Source{Settings: prepared})) != want {
			t.Errorf("%s: prepared %s, %v", settings, prepared, err)
		}
	}
}
