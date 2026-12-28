package gateway_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/gateway"
)

var limits = gateway.Limits{MaxDocuments: 1000, MaxTextBytes: 64}

const token = `"client_token":"6f1d0a4e-0000-4000-8000-000000000001"`

// doc is one document's JSON with field set to value (a JSON literal), or
// left out for an empty value.
func doc(field, value string) string {
	fields := map[string]string{
		"external_id": `"spdoc:1"`, "version": `"1.0"`, "library": `"Shared Documents"`, "title": `"Q3 plan.docx"`,
		"url": `"https://sp.corp.example/q3.docx"`, "modified_at": `"2026-11-30T14:02:11+01:00"`, "item": `"scope:root"`, "text": `"# Q3"`,
	}
	fields[field] = value
	var parts []string
	for _, name := range []string{"external_id", "version", "library", "title", "url", "modified_at", "item", "text"} {
		if fields[name] != "" {
			parts = append(parts, fmt.Sprintf("%q:%s", name, fields[name]))
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func refusal(t *testing.T, err error) string {
	t.Helper()
	var r *gateway.Refusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a Refusal", err)
	}
	return r.Message
}

func TestParseUpsert(t *testing.T) {
	t.Run("takes a batch, its times in UTC", func(t *testing.T) {
		u, err := gateway.ParseUpsert([]byte(`{`+token+`,"documents":[`+doc("", "")+`]}`), limits)
		if err != nil {
			t.Fatal(err)
		}
		d := u.Documents[0]
		if u.ClientToken != "6f1d0a4e-0000-4000-8000-000000000001" || d.ModifiedAt != time.Date(2026, 11, 30, 13, 2, 11, 0, time.UTC) ||
			d.URL != "https://sp.corp.example/q3.docx" || d.Item != "scope:root" {
			t.Fatalf("upsert = %+v", u)
		}
	})
	t.Run("keeps no url but an absolute https one", func(t *testing.T) {
		for _, link := range []string{`"http://sp.corp.example/a"`, `"/sites/a"`, `"https://` + strings.Repeat("a", 2049) + `"`, `""`} {
			u, err := gateway.ParseUpsert([]byte(`{`+token+`,"documents":[`+doc("url", link)+`]}`), limits)
			if err != nil || u.Documents[0].URL != "" {
				t.Errorf("url %s = %q, %v", link[:min(len(link), 30)], u.Documents[0].URL, err)
			}
		}
	})
	for name, tc := range map[string]struct{ body, says string }{
		"not JSON":                {`{`, "the body is not"},
		"an unknown field":        {`{` + token + `,"documents":[],"extra":1}`, "unknown field"},
		"two values":              {`{` + token + `,"documents":[` + doc("", "") + `]} {}`, "more than"},
		"no client token":         {`{"documents":[` + doc("", "") + `]}`, "client_token"},
		"a short client token":    {`{"client_token":"short","documents":[` + doc("", "") + `]}`, "client_token"},
		"no documents":            {`{` + token + `,"documents":[]}`, "1 to 100 documents"},
		"too many documents":      {`{` + token + `,"documents":[` + strings.TrimSuffix(strings.Repeat(doc("", "")+",", 101), ",") + `]}`, "1 to 100"},
		"an id twice":             {`{` + token + `,"documents":[` + doc("", "") + `,` + doc("", "") + `]}`, "twice"},
		"an id with a space":      {`{` + token + `,"documents":[` + doc("external_id", `"sp doc"`) + `]}`, "external_id must be"},
		"no version":              {`{` + token + `,"documents":[` + doc("version", "") + `]}`, "version must be"},
		"a long version":          {`{` + token + `,"documents":[` + doc("version", `"`+strings.Repeat("v", 129)+`"`) + `]}`, "version must be"},
		"no library":              {`{` + token + `,"documents":[` + doc("library", "") + `]}`, "library must be"},
		"a title with a newline":  {`{` + token + `,"documents":[` + doc("title", `"Q3\nplan"`) + `]}`, "title must be"},
		"a title spaced":          {`{` + token + `,"documents":[` + doc("title", `" Q3"`) + `]}`, "title must be"},
		"no time":                 {`{` + token + `,"documents":[` + doc("modified_at", "") + `]}`, "modified_at must be"},
		"a time out of range":     {`{` + token + `,"documents":[` + doc("modified_at", `"0999-01-01T00:00:00Z"`) + `]}`, "modified_at must be"},
		"a time not RFC 3339":     {`{` + token + `,"documents":[` + doc("modified_at", `"30/11/2026"`) + `]}`, "the body is not"},
		"no item":                 {`{` + token + `,"documents":[` + doc("item", "") + `]}`, "item must be"},
		"no text":                 {`{` + token + `,"documents":[` + doc("text", "") + `]}`, "text is empty"},
		"text past the cap":       {`{` + token + `,"documents":[` + doc("text", `"`+strings.Repeat("x", 65)+`"`) + `]}`, "65 bytes; a document holds at most 64"},
		"the second one's broken": {`{` + token + `,"documents":[` + doc("", "") + `,` + doc("external_id", `""`) + `]}`, "documents[1]"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := gateway.ParseUpsert([]byte(tc.body), limits)
			if got := refusal(t, err); !strings.Contains(got, tc.says) {
				t.Fatalf("refusal = %q, want %q", got, tc.says)
			}
		})
	}
}

func TestParseDelete(t *testing.T) {
	d, err := gateway.ParseDelete([]byte(`{` + token + `,"external_ids":["a","b"]}`))
	if err != nil || len(d.ExternalIDs) != 2 {
		t.Fatalf("delete = %+v, %v", d, err)
	}
	many := `"` + strings.Repeat(`a","`, 1000) + `b"`
	for name, tc := range map[string]struct{ body, says string }{
		"no ids":         {`{` + token + `,"external_ids":[]}`, "1 to 1000"},
		"too many ids":   {`{` + token + `,"external_ids":[` + many + `]}`, "1 to 1000"},
		"an id twice":    {`{` + token + `,"external_ids":["a","a"]}`, "named twice"},
		"a blank id":     {`{` + token + `,"external_ids":[""]}`, "external_ids[0]"},
		"no token":       {`{"external_ids":["a"]}`, "client_token"},
		"an extra field": {`{` + token + `,"external_ids":["a"],"x":1}`, "unknown field"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := gateway.ParseDelete([]byte(tc.body))
			if got := refusal(t, err); !strings.Contains(got, tc.says) {
				t.Fatalf("refusal = %q, want %q", got, tc.says)
			}
		})
	}
}

func part(n, of int, people, items string) string {
	return fmt.Sprintf(`{%s,"generation":7,"part":%d,"parts":%d,"people":[%s],"items":[%s]}`, token, n, of, people, items)
}

func TestParseAudiencePart(t *testing.T) {
	p, err := gateway.ParseAudiencePart([]byte(part(1, 2, `{"email":" Ada@Corp.Example "},{"email":"x@other.example","guest":true}`,
		`{"id":"scope:a","members":["ADA@corp.example"]},{"id":"scope:root","everyone":true}`)))
	if err != nil || p.Generation != 7 || p.People[0].Email != "ada@corp.example" || !p.People[1].Guest || p.Items[0].Members[0] != "ada@corp.example" {
		t.Fatalf("part = %+v, %v", p, err)
	}
	for name, tc := range map[string]struct{ body, says string }{
		"no generation":       {`{` + token + `,"part":1,"parts":1}`, "generation must be"},
		"part 0":              {`{` + token + `,"generation":1,"part":0,"parts":1}`, "part must be"},
		"too many parts":      {`{` + token + `,"generation":1,"part":1,"parts":17}`, "parts 1 to 16"},
		"a bad email":         {part(1, 1, `{"email":"ada"}`, ``), "people[0]"},
		"a bad member":        {part(1, 1, ``, `{"id":"a","members":["ada at corp"]}`), "items[0].members[0]"},
		"an item both ways":   {part(1, 1, ``, `{"id":"a","everyone":true,"members":["a@b.c"]}`), "not both"},
		"an item with no id":  {part(1, 1, ``, `{"id":"","everyone":true}`), "items[0]: id"},
		"too many items":      {part(1, 1, ``, strings.TrimSuffix(strings.Repeat(`{"id":"a","everyone":true},`, 1001), ",")), "at most 1000 items"},
		"no client token":     {`{"generation":1,"part":1,"parts":1}`, "client_token"},
		"an unknown property": {`{` + token + `,"generation":1,"part":1,"parts":1,"groups":[]}`, "unknown field"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := gateway.ParseAudiencePart([]byte(tc.body))
			if got := refusal(t, err); !strings.Contains(got, tc.says) {
				t.Fatalf("refusal = %q, want %q", got, tc.says)
			}
		})
	}
}

func parsed(t *testing.T, bodies ...string) []gateway.AudiencePart {
	t.Helper()
	var out []gateway.AudiencePart
	for _, b := range bodies {
		p, err := gateway.ParseAudiencePart([]byte(b))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestAssemble(t *testing.T) {
	t.Run("joins parts in any order, each person once, a guest in any part a guest", func(t *testing.T) {
		snap, err := gateway.Assemble(parsed(t,
			part(2, 2, `{"email":"ada@corp.example","guest":true}`, `{"id":"b","members":["grace@corp.example","ada@corp.example","ada@corp.example"]}`),
			part(1, 2, `{"email":"ada@corp.example"},{"email":"grace@corp.example"}`, `{"id":"a","everyone":true}`)))
		if err != nil {
			t.Fatal(err)
		}
		if snap.Generation != 7 || len(snap.People) != 2 || !snap.People[0].Guest || len(snap.Items) != 2 ||
			fmt.Sprint(snap.Items[1].Members) != "[ada@corp.example grace@corp.example]" {
			t.Fatalf("snapshot = %+v", snap)
		}
	})
	for name, tc := range map[string]struct {
		parts []string
		says  string
	}{
		"an item in two parts": {[]string{part(1, 2, ``, `{"id":"a","everyone":true}`), part(2, 2, ``, `{"id":"a","everyone":true}`)}, "twice"},
		"a member no person":   {[]string{part(1, 1, `{"email":"ada@corp.example"}`, `{"id":"a","members":["eve@corp.example"]}`)}, "not among its people"},
		"a part missing":       {[]string{part(1, 3, ``, ``), part(3, 3, ``, ``)}, "numbered 1 to 2"},
		"a part twice":         {[]string{part(1, 2, ``, ``), part(1, 2, ``, ``)}, "numbered 1 to 2"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := gateway.Assemble(parsed(t, tc.parts...))
			if got := refusal(t, err); !strings.Contains(got, tc.says) {
				t.Fatalf("refusal = %q, want %q", got, tc.says)
			}
		})
	}
	if _, err := gateway.Assemble(nil); err == nil {
		t.Fatal("no parts assembled")
	}
}

func TestEncodeSnapshot(t *testing.T) {
	raw, err := gateway.EncodeSnapshot(gateway.Snapshot{Generation: 1, People: []gateway.Person{{Email: "a@b.c"}}})
	if err != nil || string(raw) != `{"generation":1,"people":[{"email":"a@b.c"}],"items":null}` {
		t.Fatalf("EncodeSnapshot = %s, %v", raw, err)
	}
	var people []gateway.Person
	for i := range 100_000 {
		people = append(people, gateway.Person{Email: fmt.Sprintf("%0150d@corp.example", i)})
	}
	if _, err := gateway.EncodeSnapshot(gateway.Snapshot{Generation: 2, People: people}); !strings.Contains(refusal(t, err), "at most 15728640") {
		t.Fatalf("a large snapshot = %v", err)
	}
}

func TestRouteKinds(t *testing.T) {
	for route, want := range map[gateway.Route]string{gateway.Handshake: "", gateway.Documents: "documents", gateway.Deletes: "delete",
		gateway.Audiences: "audiences"} {
		if got := route.Kind(); got != want {
			t.Errorf("%d = %q, want %q", route, got, want)
		}
	}
}

// A body's hash is what a replay of its client token must match.
func ExampleRequest() {
	sent, again, other := []byte(`{"a":1}`), []byte(`{"a":1}`), []byte(`{ "a": 1 }`)
	fmt.Println(gateway.Request(sent) == gateway.Request(again), gateway.Request(sent) == gateway.Request(other))
	// Output: true false
}

// Emails are matched trimmed and lowercased.
func ExampleEmail() {
	email, ok := gateway.Email("  Ada@Corp.Example ")
	fmt.Println(email, ok)
	_, ok = gateway.Email("ada")
	fmt.Println(ok)
	// Output:
	// ada@corp.example true
	// false
}
