package connector

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// restOffsetBody serves a report of pages of two, one and one row for each
// range its POST body asks for, paged by body.pagination.offset.
func restOffsetBody(t *testing.T, window, fault string) (*restKind, Source, *[]string) {
	t.Helper()
	var bodies []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		var body struct {
			Range      []string `json:"date_range"`
			Pagination struct {
				Offset int `json:"offset"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(raw, &body); err != nil || len(body.Range) != 2 || r.URL.RawQuery != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		offset, total := body.Pagination.Offset, 4
		switch {
		case fault == "total" && offset > 0:
			total = 5
		case fault == "ignored":
			offset = 0
		}
		row := func(n int) string { return `{"date":"` + body.Range[0] + `","n":` + strconv.Itoa(n) + `}` }
		rows := row(offset)
		if offset == 0 {
			rows += "," + row(1)
		}
		_, _ = io.WriteString(w, `{"results":[`+rows+`],"meta":{"total_rows":`+strconv.Itoa(total)+`}}`)
	}))
	t.Cleanup(server.Close)
	return &restKind{http: server.Client()}, Source{Secret: "synthetic-read-key", Settings: json.RawMessage(`{"url":"` + server.URL + `","auth":"bearer",
	  "root":{"name":"visits","path":"/query","method":"REPORT_POST","rows":"results","key":["date","n"],"total_rows":"meta.total_rows",
	    "pagination":{"offset_body_path":"pagination.offset"},
	    "body":{"seed":9007199254740993,"date_range":["{from}","{through}"],"pagination":{"limit":2}}},
	  "window":{"days":30,"column":"date","completed_days":true` + window + `}}`)}, &bodies
}

func TestRESTOffsetInBody(t *testing.T) {
	history := `,"history_start":"` + time.Now().UTC().AddDate(0, 0, -40).Format(time.DateOnly) + `"`
	for _, tc := range []struct {
		name, window, fault, want string
		parts                     int
	}{
		{name: "window", parts: 1},
		{name: "history", window: history, parts: 2},
		{name: "total changes", fault: "total", want: "total row count changed"},
		{name: "offset ignored", fault: "ignored", want: "repeats a row key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind, src, bodies := restOffsetBody(t, tc.window, tc.fault)
			sink := &historySink{}
			_, err := kind.SyncPass(context.Background(), src, []Table{{Name: "visits"}}, map[string]RowWriter{"visits": sink}, nil)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil || len(sink.dates) != 4*tc.parts || len(*bodies) != 3*tc.parts {
				t.Fatalf("rows %v, %d requests, err %v", sink.dates, len(*bodies), err)
			}
			for part := range slices.Chunk(*bodies, 3) {
				for i, offset := range []string{"", `,"offset":2`, `,"offset":3`} {
					want := strings.Replace(part[0], `"limit":2`, `"limit":2`+offset, 1)
					if part[i] != want || !strings.Contains(part[i], "9007199254740993") {
						t.Errorf("body %d = %s, want %s", i, part[i], want)
					}
				}
			}
		})
	}
}

func TestRESTOffsetInBodyDefinition(t *testing.T) {
	const post = `"method":"REPORT_POST","total_rows":"total",`
	at := func(path string) string { return `"pagination":{"offset_body_path":"` + path + `"}` }
	for _, tc := range []struct{ name, root, want string }{
		{"a missing object is made", post + `"body":{},` + at("page.offset"), ""},
		{"both places", post + `"body":{},"pagination":{"offset_param":"offset","offset_body_path":"offset"}`, "one of offset_param and offset_body_path"},
		{"through text", post + `"body":{"page":"{from}"},` + at("page.offset"), "only objects"},
		{"through a list", post + `"body":{"page":[{}]},` + at("page.0.offset"), "only objects"},
		{"through null", post + `"body":{"page":null},` + at("page.offset"), "only objects"},
		{"taken", post + `"body":{"page":{"offset":0}},` + at("page.offset"), "only objects"},
		{"empty step", post + `"body":{},` + at("page..offset"), "only objects"},
		{"without a body", `"total_rows":"total",` + at("offset"), "only objects"},
		{"from alone", post + `"body":{"since":"{from}"},` + at("offset") + `},"window":{"days":30,"column":"id","backfill_from":"2024-01-01"`, "needs cursor or next_link pagination"},
		{"not text", post + `"body":{},"pagination":{"offset_body_path":0}`, "offset_body_path must be text"},
		{"without a total", `"method":"REPORT_POST","body":{},` + at("offset"), "one complete REST pagination mode"},
		{"with next_link", post + `"body":{},"pagination":{"offset_body_path":"offset","next_link":"next"}`, "one complete REST pagination mode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseRESTSettings(json.RawMessage(`{"url":"https://analytics.example","auth":"bearer","root":{"name":"t","path":"/t","key":["id"],` + tc.root + `}}`))
			if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
