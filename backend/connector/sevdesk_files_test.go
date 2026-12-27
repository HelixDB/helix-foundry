package connector

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"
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
	var down bool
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
		case "/Document/16/download":
			_, _ = w.Write([]byte("no json"))
			return
		case "/Tools/bookkeepingSystemVersion":
			if down {
				w.WriteHeader(http.StatusBadGateway)
			}
			return
		case "/Document/17/download":
			w.WriteHeader(http.StatusBadGateway)
			return
		case "/Invoice/4/getPdf":
			_, _ = w.Write([]byte(`{"filename":"RE-4.pdf","base64encoded":true,"content":"JVBERi0xLjQ="}`))
			return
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
		vouchers.add(map[string]any{"id": id, "document_id": doc, "voucher_date": "0" + id + ".01.2026"})
	}
	docs := &sevdeskDocs{held: map[string]string{"3": "1-old", "6": "1-old"}}
	// A failed file fails the read once per version.
	if err := c.offer(context.Background(), vouchers, docs); err == nil {
		t.Fatal("a failed download passed")
	}
	if err := c.offer(context.Background(), vouchers, docs); err != nil {
		t.Fatal(err)
	}
	// The PDF is put once; the image is dropped, again from the cache; the
	// refused and the missing one keep what the stream holds.
	if !slices.Equal(docs.put, []string{"1"}) || !slices.Equal(docs.dropped, []string{"2", "2"}) || docs.held["3"] != "1-old" || docs.held["6"] != "1-old" {
		t.Fatalf("put %v, dropped %v, held %v", docs.put, docs.dropped, docs.held)
	}

	gone := sevdeskFilesOf("vouchers")
	for i := range sevdeskFileFailures {
		gone.add(map[string]any{"id": "g" + strconv.Itoa(i), "document_id": "99", "voucher_date": "2026-01-09"})
	}
	for range 2 {
		if err := c.offer(context.Background(), gone, docs); err == nil {
			t.Fatal("an unavailable download route passed")
		}
	}

	limited := sevdeskFilesOf("vouchers")
	limited.add(map[string]any{"id": "8", "document_id": "15", "voucher_date": "2026-01-08"})
	if err := c.offer(context.Background(), limited, docs); !errors.Is(err, errSevdeskLimited) {
		t.Fatalf("rate limit: %v", err)
	}

	broken := sevdeskFilesOf("vouchers")
	for i := range sevdeskFileFailures {
		broken.add(map[string]any{"id": "d" + strconv.Itoa(i), "document_id": "17", "voucher_date": "2026-01-09"})
	}
	if err := c.offer(context.Background(), broken, docs); err == nil {
		t.Fatal("broken files passed at once")
	}
	if err := c.offer(context.Background(), broken, docs); err != nil {
		t.Fatalf("broken files while sevdesk answers: %v", err)
	}
	down = true
	if err := c.offer(context.Background(), broken, docs); err == nil {
		t.Fatal("an outage passed")
	}
	down = false

	// A voucher that lost its file loses the document.
	bare := sevdeskFilesOf("vouchers")
	bare.add(map[string]any{"id": "1"})
	docs.dropped = nil
	if err := c.offer(context.Background(), bare, docs); err != nil || !slices.Equal(docs.dropped, []string{"1"}) {
		t.Fatalf("dropped %v, %v", docs.dropped, err)
	}

	asked = nil
	invoices := sevdeskFilesOf("invoices")
	invoices.add(map[string]any{"id": "4", "status": "200", "updated_at": "2026-01-02T10:00:00+01:00", "invoice_date": "2026-01-02"})
	invoices.add(map[string]any{"id": "7", "status": "100", "created_at": "2026-01-02T10:00:00+01:00"})
	docs.put = nil
	if err := c.offer(context.Background(), invoices, docs); err != nil || len(docs.put) != 1 {
		t.Fatalf("invoice: put %v, %v", docs.put, err)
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

func TestSevdeskFilesSync(t *testing.T) {
	ctx := context.Background()
	a := newSevdeskAccount(t)
	a.put("/Voucher", sevdeskDoc("Voucher", 1, 1_700_000_000, time.Now().Unix(),
		map[string]any{"voucherDate": sevdeskAt(1_700_000_000), "document": sevdeskRef("11", "Document")}))
	a.put("/Contact", sevdeskDoc("Contact", 5, 1_700_000_000, 1_700_000_000, nil))
	a.files = map[string]string{"/Document/11/download": "%PDF-1.7"}
	k := sevdeskTestKind(t, a.serve())
	src := Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"files":true}`)}
	docs := &sevdeskChangeDocs{sevdeskDocs: sevdeskDocs{held: map[string]string{}}}
	if _, err := k.SyncDocuments(ctx, src, Table{Name: "vouchers"}, &sevdeskRows{}, docs); err != nil || !slices.Equal(docs.put, []string{"1"}) {
		t.Fatalf("full read: put %v, %v", docs.put, err)
	}
	cursor := sevdeskCursorJSON(t, "77", time.Now().Add(-time.Hour), "vouchers")
	docs.put, docs.held = nil, map[string]string{}
	if _, err := k.Changes(ctx, src, sevdeskTablesNamed("vouchers"), cursor, docs); err != nil || !slices.Equal(docs.put, []string{"1"}) || len(docs.resets) != 0 {
		t.Fatalf("change read: put %v, resets %v, %v", docs.put, docs.resets, err)
	}
	a.status["/Document/11/download"], docs.held = http.StatusInternalServerError, map[string]string{}
	if _, err := k.Changes(ctx, src, sevdeskTablesNamed("vouchers"), cursor, docs); err == nil {
		t.Fatal("a change read passed a failed file")
	}
	if _, err := k.Changes(ctx, src, sevdeskTablesNamed("vouchers"), cursor, docs); err != nil {
		t.Fatalf("the retry: %v", err)
	}
}

type sevdeskRows struct{ RowWriter }

func (sevdeskRows) Write(map[string]any) error { return nil }

type sevdeskChangeDocs struct {
	sevdeskDocs
	sevdeskChanges
}
