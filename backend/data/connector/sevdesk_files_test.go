package connector

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type sevdeskDocs struct {
	held                 map[string]string
	put, dropped, wanted []string
	missed               map[string]MissReason
}

func (d *sevdeskDocs) Want(_, id, version string) bool {
	d.wanted = append(d.wanted, id)
	return d.held[id] != version
}
func (d *sevdeskDocs) Put(_ context.Context, _ string, doc Document) error {
	d.put = append(d.put, doc.ExternalID)
	d.held[doc.ExternalID] = doc.Version
	return nil
}
func (d *sevdeskDocs) Drop(_, id string) error { d.dropped = append(d.dropped, id); return nil }
func (d *sevdeskDocs) Missed(_, id string, why MissReason) error {
	if d.missed == nil {
		d.missed = map[string]MissReason{}
	}
	d.missed[id] = why
	return nil
}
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
			_, _ = w.Write([]byte(`{"objects":{"filename":"no-content.pdf"}}`))
			return
		case "/Tools/bookkeepingSystemVersion":
			if down {
				w.WriteHeader(http.StatusBadGateway)
			}
			return
		case "/Document/17/download":
			w.WriteHeader(http.StatusBadGateway)
			return
		case "/Invoice/4":
			_, _ = w.Write([]byte(`{"objects":[{"id":"4","status":"200","sendDate":"2026-01-02T10:00:00+01:00"}]}`))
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
	for id, doc := range map[string]any{"1": "11", "2": "12", "3": "13", "5": nil, "6": "99", "9": "16"} {
		vouchers.add(map[string]any{"id": id, "document_id": doc, "voucher_date": "0" + id + ".01.2026"})
	}
	docs := &sevdeskDocs{held: map[string]string{"3": "1-old", "6": "1-old", "9": "1-old"}}
	if err := c.offer(context.Background(), vouchers, docs); err != nil {
		t.Fatal(err)
	}
	if err := c.offer(context.Background(), vouchers, docs); err != nil {
		t.Fatal(err)
	}
	// The PDF is put once; the image is dropped, again from the cache; the
	// refused and the missing one keep what the stream holds.
	if !slices.Equal(docs.put, []string{"1"}) || !slices.Equal(docs.dropped, []string{"2", "2"}) || docs.held["3"] != "1-old" || docs.held["6"] != "1-old" || docs.held["9"] != "1-old" {
		t.Fatalf("put %v, dropped %v, held %v", docs.put, docs.dropped, docs.held)
	}
	// The image and the voucher without a file are left out by design.
	if want := map[string]MissReason{"3": MissRefused, "6": MissRefused, "9": MissRefused}; !maps.Equal(docs.missed, want) {
		t.Fatalf("missed %v, want %v", docs.missed, want)
	}

	gone := sevdeskFilesOf("vouchers")
	asked, docs.wanted, docs.missed = nil, nil, nil
	for i := range sevdeskFileFailures + 1 {
		gone.add(map[string]any{"id": "g" + strconv.Itoa(i), "document_id": "99", "voucher_date": "2026-01-09"})
	}
	if err := c.offer(context.Background(), gone, docs); err != nil || len(asked) != sevdeskFileFailures || len(docs.wanted) != sevdeskFileFailures+1 {
		t.Fatalf("refused downloads: asked %v, wanted %v, error %v", asked, docs.wanted, err)
	}
	if last := "g" + strconv.Itoa(sevdeskFileFailures); len(docs.missed) != sevdeskFileFailures+1 || docs.missed["g0"] != MissRefused || docs.missed[last] != MissSkipped {
		t.Fatalf("missed %v", docs.missed)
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
	if err := c.offer(context.Background(), broken, docs); err != nil || docs.missed["d0"] != MissUnanswered {
		t.Fatalf("broken files while sevdesk answers: missed %v, %v", docs.missed, err)
	}
	down = true
	if err := c.offer(context.Background(), broken, docs); err == nil {
		t.Fatal("an outage passed")
	}
	down = false

	// A voucher that lost its file loses the document.
	bare := sevdeskFilesOf("vouchers")
	bare.add(map[string]any{"id": "1"})
	docs.dropped, docs.missed = nil, nil
	if err := c.offer(context.Background(), bare, docs); err != nil || !slices.Equal(docs.dropped, []string{"1"}) || len(docs.missed) != 0 {
		t.Fatalf("dropped %v, missed %v, %v", docs.dropped, docs.missed, err)
	}

	asked = nil
	invoices := sevdeskFilesOf("invoices")
	invoices.add(map[string]any{"id": "4", "status": "200", "send_date": "2026-01-02T10:00:00+01:00", "updated_at": "2026-01-02T10:00:00+01:00", "invoice_date": "2026-01-02"})
	invoices.add(map[string]any{"id": "7", "status": "100", "created_at": "2026-01-02T10:00:00+01:00"})
	docs.put = nil
	if err := c.offer(context.Background(), invoices, docs); err != nil || len(docs.put) != 1 || len(docs.missed) != 0 {
		t.Fatalf("invoice: put %v, missed %v, %v", docs.put, docs.missed, err)
	}
	if !slices.Equal(asked, []string{"/Invoice/4", "/Invoice/4/getPdf?download=true&preventSendBy=true"}) {
		t.Fatalf("asked %v", asked)
	}
}

// getPdf is asked only for invoices already sent; the others are counted.
func TestSevdeskInvoiceFilesOnlySent(t *testing.T) {
	const sent = "2024-04-11T00:00:00+02:00"
	for _, tc := range []struct {
		name, status, kind, sendDate string
		asked                        bool
	}{
		{"open", "200", "RE", sent, true},
		{"partially paid", "750", "RE", sent, true},
		{"paid", "1000", "RE", sent, true},
		{"reminder", "200", "MA", sent, true},
		{"open, never sent", "200", "RE", "", false},
		{"settled cancellation, never sent", "1000", "SR", "", false},
		{"blank send date", "200", "RE", " ", false},
		{"zero send date", "200", "RE", "0001-01-01T00:00:00+00:00", false},
		{"unreadable send date", "200", "RE", "0000-00-00 00:00:00", false},
		{"draft", "100", "RE", "", false},
		{"draft again after sending", "100", "RE", sent, false},
		{"deactivated recurring", "50", "WKR", "", false},
		{"active recurring", "200", "WKR", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newSevdeskAccount(t)
			row := map[string]any{"invoiceDate": sevdeskAt(1_700_000_000), "status": tc.status, "invoiceType": tc.kind}
			if tc.sendDate != "" {
				row["sendDate"] = tc.sendDate
			}
			a.put("/Invoice", sevdeskDoc("Invoice", 2, 1_700_000_000, 1_700_000_000, row))
			a.files = map[string]string{"/Invoice/2/getPdf": "%PDF-1.7"}
			var logs bytes.Buffer
			before := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(before)
			docs := &sevdeskDocs{held: map[string]string{}}
			src := Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"files":true}`)}
			if _, err := sevdeskTestKind(t, a.serve()).SyncDocuments(context.Background(), src, Table{Name: "invoices"}, &sevdeskRows{}, docs); err != nil {
				t.Fatal(err)
			}
			if got := a.requests("/Invoice/2/getPdf") > 0; got != tc.asked {
				t.Errorf("asked for the PDF: %v, want %v", got, tc.asked)
			}
			if got := strings.Contains(logs.String(), "unsent=1"); got == tc.asked {
				t.Errorf("counted as unsent: %v; log %s", got, logs.String())
			}
			if len(docs.missed) != 0 {
				t.Errorf("missed %v", docs.missed)
			}
		})
	}
}

// getPdf is never repeated on its own: by the time a wait is over, the
// invoice may be a draft again. The next sync reads its row first.
func TestSevdeskInvoiceFileAskedOnce(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			a := newSevdeskAccount(t)
			a.put("/Invoice", sevdeskDoc("Invoice", 2, 1_700_000_000, 1_700_000_000,
				map[string]any{"status": "200", "sendDate": sevdeskAt(1_700_000_000)}))
			a.status["/Invoice/2/getPdf"] = status
			docs := &sevdeskDocs{held: map[string]string{"2": "old"}}
			src := Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"files":true}`)}
			_, err := sevdeskTestKind(t, a.serve()).SyncDocuments(context.Background(), src, Table{Name: "invoices"}, &sevdeskRows{}, docs)
			if limited := status == http.StatusTooManyRequests; errors.Is(err, errSevdeskLimited) != limited || !limited && err != nil {
				t.Errorf("error %v", err)
			}
			if n := a.requests("/Invoice/2/getPdf"); n != 1 || len(docs.dropped) != 0 {
				t.Errorf("asked %d times, want once; dropped %v", n, docs.dropped)
			}
			if silent := status == http.StatusBadGateway; silent != (docs.missed["2"] == MissUnanswered) {
				t.Errorf("missed %v", docs.missed)
			}
		})
	}
}

// Go resends a GET whose reused connection drops, so getPdf gets its own.
func TestSevdeskInvoiceFileNotResent(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("HTTP/2 %v", h2), func(t *testing.T) {
			var mu sync.Mutex
			var asked, protos []string
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				asked, protos = append(asked, r.URL.Path), append(protos, r.Proto)
				if strings.HasSuffix(r.URL.Path, "/getPdf") {
					panic(http.ErrAbortHandler) // drops the connection unanswered
				}
				_, _ = w.Write([]byte(`{"objects":[{"id":"4","status":"200","sendDate":"2026-01-02T10:00:00+01:00"}]}`))
			}))
			srv.EnableHTTP2 = h2
			srv.StartTLS()
			defer srv.Close()
			k := sevdeskTestKind(t, srv.URL)
			k.http = srv.Client()
			files := &sevdeskFiles{stream: sevdeskInvoiceFiles.Name, files: []sevdeskFile{{id: "4", version: "1", path: "/Invoice/4/getPdf", at: time.Now()}}}
			if err := k.client(Source{Secret: sevdeskTestToken}).offer(context.Background(), files, &sevdeskDocs{}); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(asked, []string{"/Invoice/4", "/Invoice/4/getPdf"}) || protos[len(protos)-1] != "HTTP/1.1" {
				t.Errorf("asked %v over %v, want getPdf once over HTTP/1.1", asked, protos)
			}
		})
	}
}

// Each invoice is read again right before its getPdf, which is asked only
// when that answer still shows it as sent.
func TestSevdeskInvoiceCheckedBeforePDF(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   map[string]any // the invoice's fields once its list was read
		status   int            // what the check answers instead
		rows     int            // invoices the check answers
		counted  string
		dropped  []string
		missed   MissReason
		asked    int
		limited  bool
		rejected bool
	}{
		{name: "still sent", rows: 1, asked: 1},
		{name: "a draft again", change: map[string]any{"status": "100"}, rows: 1, counted: "unsent=1", dropped: []string{"2"}},
		{name: "a draft with a leading zero", change: map[string]any{"status": "0100"}, rows: 1, counted: "unsent=1", dropped: []string{"2"}},
		{name: "no send date now", change: map[string]any{"sendDate": nil}, rows: 1, counted: "unsent=1", dropped: []string{"2"}},
		{name: "no status answered", change: map[string]any{"status": nil}, rows: 1, counted: "failed=1", missed: MissRefused},
		{name: "blank status answered", change: map[string]any{"status": " "}, rows: 1, counted: "failed=1", missed: MissRefused},
		{name: "another invoice answered", change: map[string]any{"id": "3"}, rows: 1, counted: "failed=1", missed: MissRefused},
		{name: "refused", status: http.StatusForbidden, counted: "failed=1", missed: MissRefused},
		{name: "deleted", status: http.StatusNotFound, counted: "failed=1", missed: MissRefused},
		{name: "server error", status: http.StatusBadGateway, counted: "failed=1", missed: MissUnanswered},
		{name: "no invoice answered", counted: "failed=1", missed: MissRefused},
		{name: "rate limited", status: http.StatusTooManyRequests, limited: true},
		{name: "token rejected", status: http.StatusUnauthorized, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newSevdeskAccount(t)
			a.put("/Invoice", sevdeskDoc("Invoice", 2, 1_700_000_000, 1_700_000_000,
				map[string]any{"status": "200", "sendDate": sevdeskAt(1_700_000_000)}))
			a.files = map[string]string{"/Invoice/2/getPdf": "%PDF-1.7"}
			now := maps.Clone(a.lists["/Invoice"][0])
			maps.Copy(now, tc.change)
			check := http.StatusOK
			if tc.status != 0 {
				check = tc.status
			}
			answered := []any{}
			for range tc.rows {
				answered = append(answered, now)
			}
			a.answers = map[string]sevdeskAnswered{"/Invoice/2": {check, map[string]any{"objects": answered}}}
			var logs bytes.Buffer
			before := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(before)
			docs := &sevdeskDocs{held: map[string]string{"2": "old"}}
			src := Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"files":true}`)}
			_, err := sevdeskTestKind(t, a.serve()).SyncDocuments(context.Background(), src, Table{Name: "invoices"}, &sevdeskRows{}, docs)
			var rejected *AuthError
			if errors.Is(err, errSevdeskLimited) != tc.limited || errors.As(err, &rejected) != tc.rejected || err != nil && !tc.limited && !tc.rejected {
				t.Errorf("error %v", err)
			}
			if n := a.requests("/Invoice/2/getPdf"); n != tc.asked || len(docs.put) != tc.asked {
				t.Errorf("asked for the PDF %d times, put %v, want %d", n, docs.put, tc.asked)
			}
			if docs.missed["2"] != tc.missed {
				t.Errorf("missed %v, want %q", docs.missed, tc.missed)
			}
			if !slices.Equal(docs.dropped, tc.dropped) || !strings.Contains(logs.String(), tc.counted) {
				t.Errorf("dropped %v, want %v; log %s, want %q", docs.dropped, tc.dropped, logs.String(), tc.counted)
			}
		})
	}
}

// Unsent invoices count neither as failed downloads nor toward the change
// cap; a held PDF of one is offered to Want and taken back.
func TestSevdeskUnsentInvoicesLimits(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	invoice := func(id int, status string) map[string]any {
		row := map[string]any{"status": status}
		if status != "100" {
			row["sendDate"] = sevdeskAt(now.Unix())
		}
		return sevdeskDoc("Invoice", id, now.Unix(), now.Unix(), row)
	}
	src := Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"files":true}`)}
	read := func(t *testing.T, held map[string]string, rows ...map[string]any) (*sevdeskAccount, *sevdeskChangeDocs) {
		a := newSevdeskAccount(t)
		a.put("/Invoice", rows...)
		a.put("/Contact", sevdeskDoc("Contact", 1, now.Unix(), now.Unix(), nil))
		docs := &sevdeskChangeDocs{sevdeskDocs: sevdeskDocs{held: held}}
		cursor := sevdeskCursorJSON(t, "77", now.Add(-time.Hour), "invoices")
		a.files = map[string]string{"/Invoice/2000/getPdf": "%PDF-1.7"}
		for i := range sevdeskFileFailures + 1 {
			a.status["/Invoice/"+strconv.Itoa(10+2*i)+"/getPdf"] = http.StatusForbidden
		}
		if _, err := sevdeskTestKind(t, a.serve()).Changes(ctx, src, sevdeskTablesNamed("invoices"), cursor, docs); err != nil {
			t.Fatal(err)
		}
		return a, docs
	}

	rows := []map[string]any{invoice(2000, "200")}
	for i := range 1001 {
		rows = append(rows, invoice(i+1, "100"))
	}
	a, docs := read(t, map[string]string{"7": "old"}, rows...)
	if len(docs.resets) != 0 || a.requests("/Invoice/2000/getPdf") != 1 || !slices.Equal(docs.put, []string{"2000"}) {
		t.Errorf("1,001 drafts: resets %v, put %v", docs.resets, docs.put)
	}
	if !slices.Equal(docs.wanted, []string{"2000", "7"}) || !slices.Equal(docs.dropped, []string{"7"}) || len(docs.missed) != 0 {
		t.Errorf("held draft: wanted %v, dropped %v, missed %v", docs.wanted, docs.dropped, docs.missed)
	}

	// Drafts between refused downloads neither add to the row nor end it.
	rows = nil
	for i := range sevdeskFileFailures + 1 {
		rows = append(rows, invoice(10+2*i, "200"), invoice(11+2*i, "100"))
	}
	a, docs = read(t, map[string]string{}, rows...)
	asked := 0
	for i := range sevdeskFileFailures + 1 {
		asked += a.requests("/Invoice/" + strconv.Itoa(10+2*i) + "/getPdf")
	}
	if asked != sevdeskFileFailures || len(docs.wanted) != sevdeskFileFailures+1 || len(docs.missed) != sevdeskFileFailures+1 {
		t.Errorf("asked for %d refused files, wanted %v, missed %v", asked, docs.wanted, docs.missed)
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
	a.put("/Invoice", sevdeskDoc("Invoice", 2, 1_700_000_000, time.Now().Unix(),
		map[string]any{"invoiceDate": sevdeskAt(1_700_000_000), "status": "200", "sendDate": sevdeskAt(1_700_000_000)}))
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
	a.status["/Document/11/download"] = http.StatusForbidden
	a.status["/Invoice/2/getPdf"] = http.StatusForbidden
	for _, tc := range []struct{ table, id, path string }{
		{"vouchers", "1", "/Document/11/download"},
		{"invoices", "2", "/Invoice/2/getPdf"},
	} {
		cursor := sevdeskCursorJSON(t, "77", time.Now().Add(-time.Hour), tc.table)
		docs.held, docs.put, docs.ops = map[string]string{tc.id: "old"}, nil, nil
		calls := a.requests(tc.path)
		if _, err := k.Changes(ctx, src, sevdeskTablesNamed(tc.table), cursor, docs); err != nil ||
			a.requests(tc.path) != calls+1 || !slices.Contains(docs.ops, "upsert "+tc.table+" "+tc.id) ||
			len(docs.put) != 0 || len(docs.dropped) != 0 || docs.missed[tc.id] != MissRefused {
			t.Fatalf("%s change read with a refused file: ops %v, put %v, dropped %v, missed %v, error %v", tc.table, docs.ops, docs.put, docs.dropped, docs.missed, err)
		}
	}
}

type sevdeskRows struct{ RowWriter }

func (sevdeskRows) Write(map[string]any) error { return nil }

type sevdeskChangeDocs struct {
	sevdeskDocs
	sevdeskChanges
}

// A row's own day may be one no document can have, and one such document
// ends the whole sync, so its file takes a time sevdesk set instead.
func TestSevdeskFileDates(t *testing.T) {
	const created, sent = "2024-05-04T10:00:00+02:00", "2024-05-06T10:00:00+02:00"
	for _, tc := range []struct{ name, day, created, voucher, invoice string }{
		{"its own day", "2024-05-03", created, "2024-05-03", "2024-05-03"},
		{"a German day", "03.05.2024", created, "2024-05-03", "2024-05-03"},
		{"no day", "", created, "2024-05-04", "2024-05-04"},
		{"a year before 1000", "0024-05-03", created, "2024-05-04", "2024-05-04"},
		{"a German year before 1000", "03.05.0024", created, "2024-05-04", "2024-05-04"},
		{"a year over 9999", "12024-05-03T00:00:00+02:00", created, "2024-05-04", "2024-05-04"},
		{"a German year over 9999", "03.05.12024", created, "2024-05-04", "2024-05-04"},
		{"no usable creation either", "0024-05-03", "0000-00-00 00:00:00", "", "2024-05-06"},
		{"nothing but the send date", "", "", "", "2024-05-06"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for table, want := range map[string]string{"vouchers": tc.voucher, "invoices": tc.invoice} {
				files := sevdeskFilesOf(table)
				row := map[string]any{"id": "1", "created_at": tc.created, "voucher_date": tc.day, "document_id": "11"}
				if table == "invoices" {
					row = map[string]any{"id": "1", "created_at": tc.created, "invoice_date": tc.day, "status": "200", "send_date": sent}
				}
				files.add(row)
				if len(files.files) != 1 {
					t.Fatalf("%s: files %+v, want one", table, files.files)
				}
				if at := files.files[0].at; want == "" && !at.IsZero() || want != "" && at.Format(time.DateOnly) != want {
					t.Errorf("%s: at %v, want %q", table, at, want)
				}
			}
		})
	}
}

// A file with no usable time is asked for nothing and said in the log, and
// the stream keeps the copy it holds.
func TestSevdeskFileWithoutTime(t *testing.T) {
	a := newSevdeskAccount(t)
	a.files = map[string]string{"/Document/11/download": "%PDF-1.7"}
	files := sevdeskFilesOf("vouchers")
	files.add(map[string]any{"id": "1", "document_id": "11", "voucher_date": "0024-05-03"})
	files.add(map[string]any{"id": "2", "document_id": "11", "voucher_date": "2024-05-03"})
	var logs bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(before)
	docs := &sevdeskDocs{held: map[string]string{"1": "old"}}
	if err := sevdeskTestKind(t, a.serve()).client(Source{Secret: sevdeskTestToken}).offer(context.Background(), files, docs); err != nil {
		t.Fatal(err)
	}
	// Want is what has a full read keep the held copy.
	if !slices.Equal(docs.wanted, []string{"2", "1"}) || !slices.Equal(docs.put, []string{"2"}) || len(docs.dropped) != 0 || a.requests("/Document/11/download") != 1 {
		t.Errorf("wanted %v, put %v, dropped %v", docs.wanted, docs.put, docs.dropped)
	}
	if !strings.Contains(logs.String(), "undated=1") {
		t.Errorf("log %s, want undated=1", logs.String())
	}
	if want := map[string]MissReason{"1": MissUndated}; !maps.Equal(docs.missed, want) {
		t.Errorf("missed %v, want %v", docs.missed, want)
	}
}

// A version is one the syncer takes whatever sevdesk's fields hold, and
// changes with each of them.
func TestSevdeskFileVersions(t *testing.T) {
	version := func(table string, change map[string]any) string {
		row := map[string]any{"id": "1", "created_at": "2024-05-04T10:00:00+02:00"}
		maps.Copy(row, map[string]any{"document_id": "11", "description": "RE-1", "voucher_date": "2024-05-03",
			"status": "200", "send_date": "2024-05-06T10:00:00+02:00", "updated_at": "2024-05-06T10:00:00+02:00",
			"invoice_number": "RE-1", "invoice_date": "2024-05-03"})
		maps.Copy(row, change)
		files := sevdeskFilesOf(table)
		files.add(row)
		v := files.files[0].version
		if v == "" || len(v) > 128 || strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r > '~' }) {
			t.Errorf("%s %v: version %q is not 1 to 128 printable ASCII characters", table, change, v)
		}
		return v
	}
	for table, fields := range map[string][]string{
		"vouchers": {"document_id", "description", "voucher_date"},
		"invoices": {"updated_at", "invoice_number", "invoice_date"},
	} {
		first := version(table, nil)
		if again := version(table, nil); again != first {
			t.Errorf("%s: %q, then %q for the same row", table, first, again)
		}
		for _, field := range fields {
			for _, value := range []any{nil, "x", "Prüfung", "a\nb", strings.Repeat("9", 200)} {
				if version(table, map[string]any{field: value}) == first {
					t.Errorf("%s: the same version with %s %v", table, field, value)
				}
			}
		}
	}
}

func TestSevdeskFilesChangeCap(t *testing.T) {
	ctx := context.Background()
	a := newSevdeskAccount(t)
	now := time.Now()
	rows := make([]map[string]any, 1001)
	for i := range rows {
		rows[i] = sevdeskDoc("Voucher", i+1, now.Unix(), now.Unix(),
			map[string]any{"document": sevdeskRef("11", "Document")})
	}
	a.put("/Voucher", rows...)
	a.put("/Contact", sevdeskDoc("Contact", 1, now.Unix(), now.Unix(), nil))
	k := sevdeskTestKind(t, a.serve())
	src := Source{Secret: sevdeskTestToken, Settings: json.RawMessage(`{"files":true}`)}
	cursor := sevdeskCursorJSON(t, "77", now.Add(-time.Hour), "vouchers")
	docs := &sevdeskChangeDocs{sevdeskDocs: sevdeskDocs{held: map[string]string{}}}
	if _, err := k.Changes(ctx, src, sevdeskTablesNamed("vouchers"), cursor, docs); err != nil ||
		!slices.Equal(docs.resets, []string{"vouchers"}) || len(docs.wanted) != 0 {
		t.Fatalf("change read: resets %v, wanted %d, error %v", docs.resets, len(docs.wanted), err)
	}
}
