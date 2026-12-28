package connector

import (
	"encoding/json"
	"fmt"
	"testing"
)

func Example_adfText() {
	var doc any
	_ = json.Unmarshal([]byte(`{"type":"doc","version":1,"content":[
		{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Steps"}]},
		{"type":"orderedList","content":[
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"Open "},
				{"type":"text","text":"the docs","marks":[{"type":"link","attrs":{"href":"https://example.com/docs"}}]}]}]},
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"Ask "},
				{"type":"mention","attrs":{"id":"acc-1","text":"@Ada"}}]}]}]}]}`), &doc)
	fmt.Println(adfText(doc))
	// Output:
	// Steps
	//
	// 1. Open the docs (https://example.com/docs)
	// 2. Ask @Ada
}

func TestADFText(t *testing.T) {
	for name, c := range map[string]struct{ doc, want string }{
		"a plain string": {`"as it is"`, "as it is"},
		"no document":    {`12`, ""},
		"paragraphs and a hard break": {`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"One"},
			{"type":"hardBreak"},{"type":"text","text":"line two"}]},{"type":"paragraph","content":[]},
			{"type":"paragraph","content":[{"type":"text","text":"Two"}]}]}`, "One\nline two\n\nTwo"},
		"a link whose text is its address": {`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"https://a.b",
			"marks":[{"type":"link","attrs":{"href":"https://a.b"}},{"type":"strong"}]}]}]}`, "https://a.b"},
		"nested lists": {`{"type":"doc","content":[{"type":"bulletList","content":[{"type":"listItem","content":[
			{"type":"paragraph","content":[{"type":"text","text":"Parent"}]},{"type":"orderedList","attrs":{"order":3},"content":[
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"Third"}]}]},
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"Fourth"}]}]}]}]},
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"Sibling"}]}]}]}]}`,
			"- Parent\n  3. Third\n  4. Fourth\n- Sibling"},
		"tasks and decisions": {`{"type":"doc","content":[{"type":"taskList","content":[
			{"type":"taskItem","attrs":{"state":"DONE"},"content":[{"type":"text","text":"Ship"}]},
			{"type":"taskItem","attrs":{"state":"TODO"},"content":[{"type":"text","text":"Tell"}]},
			{"type":"taskList","content":[{"type":"taskItem","attrs":{"state":"TODO"},"content":[{"type":"text","text":"Sub"}]}]}]},
			{"type":"decisionList","content":[{"type":"decisionItem","content":[{"type":"text","text":"Go"}]}]}]}`,
			"[x] Ship\n[ ] Tell\n  [ ] Sub\n\n- Go"},
		"code, a quote and a rule": {`{"type":"doc","content":[{"type":"codeBlock","attrs":{"language":"go"},"content":[
			{"type":"text","text":"if x {\n\treturn\n}"}]},{"type":"blockquote","content":[{"type":"paragraph","content":[
			{"type":"text","text":"Said"}]},{"type":"paragraph","content":[{"type":"text","text":"twice"}]}]},{"type":"rule"}]}`,
			"if x {\n\treturn\n}\n\n> Said\n>\n> twice\n\n---"},
		"a table": {`{"type":"doc","content":[{"type":"table","content":[{"type":"tableRow","content":[
			{"type":"tableHeader","content":[{"type":"paragraph","content":[{"type":"text","text":"Name"}]}]},
			{"type":"tableHeader","content":[{"type":"paragraph","content":[{"type":"text","text":"Plan"}]}]}]},
			{"type":"tableRow","content":[{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"Acme"}]}]},
			{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"Gold"}]},
			{"type":"paragraph","content":[{"type":"text","text":"yearly"}]}]}]}]}]}`, "Name | Plan\nAcme | Gold yearly"},
		"inline nodes": {`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"emoji","attrs":{"shortName":":tada:"}},
			{"type":"text","text":" "},{"type":"emoji","attrs":{"shortName":":x:","text":"❌"}},{"type":"text","text":" due "},
			{"type":"date","attrs":{"timestamp":"1767225600000"}},{"type":"text","text":" "},{"type":"status","attrs":{"text":"DONE"}},
			{"type":"text","text":" "},{"type":"inlineCard","attrs":{"url":"https://acme.atlassian.net/browse/ENG-1"}},
			{"type":"text","text":" "},{"type":"mention","attrs":{"id":"acc-9"}},{"type":"date","attrs":{"timestamp":"soon"}}]}]}`,
			":tada: ❌ due 2026-01-01 DONE https://acme.atlassian.net/browse/ENG-1 @acc-9soon"},
		"media and panels": {`{"type":"doc","content":[{"type":"mediaSingle","content":[{"type":"media","attrs":{"id":"m1"}}]},
			{"type":"panel","attrs":{"panelType":"info"},"content":[{"type":"paragraph","content":[{"type":"text","text":"Heads up"}]}]},
			{"type":"expand","attrs":{"title":"More"},"content":[{"type":"paragraph","content":[{"type":"text","text":"Hidden"}]}]},
			{"type":"blockCard","attrs":{"url":"https://example.com"}},{"type":"somethingNew","content":[{"type":"text","text":"kept"}]},
			"not a node"]}`, "Heads up\n\nMore\n\nHidden\n\nhttps://example.com\n\nkept"},
	} {
		t.Run(name, func(t *testing.T) {
			var doc any
			if err := json.Unmarshal([]byte(c.doc), &doc); err != nil {
				t.Fatal(err)
			}
			if got := adfText(doc); got != c.want {
				t.Fatalf("adfText = %q\nwant      %q", got, c.want)
			}
		})
	}
}

func TestJiraValue(t *testing.T) {
	for name, c := range map[string]struct{ value, want string }{
		"a number":           {`3.5`, `3.5`},
		"an option":          {`{"self":"x","value":"Gold","id":"1"}`, `"Gold"`},
		"a cascading option": {`{"value":"EU","child":{"value":"UK"}}`, `"EU / UK"`},
		"users":              {`[{"accountId":"a1","avatarUrls":{}},{"accountId":"a2"}]`, `["a1","a2"]`},
		"a version":          {`{"self":"x","id":"1","name":"2.0","released":true}`, `"2.0"`},
		"rich text":          {`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Hi"}]}]}`, `"Hi"`},
		"anything else":      {`{"self":"x","iconUrl":"y","rating":4,"nested":{"self":"z","ok":true}}`, `{"nested":{"ok":true},"rating":4}`},
		"an empty list":      {`[]`, `[]`},
		"a string as it is":  {`"plain"`, `"plain"`},
	} {
		t.Run(name, func(t *testing.T) {
			var v any
			if err := json.Unmarshal([]byte(c.value), &v); err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(jiraValue(v))
			if err != nil || string(got) != c.want {
				t.Fatalf("jiraValue = %s, %v; want %s", got, err, c.want)
			}
		})
	}
}
