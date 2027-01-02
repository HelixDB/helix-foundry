package connector

import (
	"fmt"
	"testing"
)

func Example_confluenceMarkdown() {
	markdown, _ := confluenceMarkdown(`<h1>Runbook</h1><ac:structured-macro ac:name="info"><ac:parameter ac:name="title">Before you start</ac:parameter>`+
		`<ac:rich-text-body><p>Ask in <a href="/wiki/spaces/OPS">#ops</a> first.</p></ac:rich-text-body></ac:structured-macro>`,
		"https://acme.atlassian.net")
	fmt.Println(markdown)
	// Output:
	// # Runbook
	//
	// > **Before you start**
	// >
	// > Ask in [#ops](https://acme.atlassian.net/wiki/spaces/OPS) first.
}

func TestConfluenceMarkdown(t *testing.T) {
	for name, c := range map[string]struct{ storage, want string }{
		"a code macro in its language, its CDATA kept as written": {
			`<ac:structured-macro ac:name="code" ac:schema-version="1"><ac:parameter ac:name="language">go</ac:parameter>` +
				`<ac:plain-text-body><![CDATA[if a < b && c {` + "\n" + `}]]></ac:plain-text-body></ac:structured-macro>`,
			"```go\nif a < b && c {\n}\n```"},
		"a noformat macro": {
			`<ac:structured-macro ac:name="noformat"><ac:plain-text-body><![CDATA[raw <text>]]></ac:plain-text-body></ac:structured-macro>`,
			"```\nraw <text>\n```"},
		"a warning panel without a title": {
			`<ac:structured-macro ac:name="warning"><ac:rich-text-body><p>Careful.</p></ac:rich-text-body></ac:structured-macro>`,
			"> Careful."},
		"an expand macro": {
			`<ac:structured-macro ac:name="expand"><ac:parameter ac:name="title">Details</ac:parameter><ac:rich-text-body>` +
				`<p>More here.</p></ac:rich-text-body></ac:structured-macro>`,
			"**Details**\n\nMore here."},
		"status and jira macros inline": {
			`<p>State: <ac:structured-macro ac:name="status"><ac:parameter ac:name="title">IN REVIEW</ac:parameter>` +
				`<ac:parameter ac:name="colour">Yellow</ac:parameter></ac:structured-macro>, see ` +
				`<ac:structured-macro ac:name="jira"><ac:parameter ac:name="key">ENG-12</ac:parameter></ac:structured-macro>.</p>`,
			"State: IN REVIEW, see ENG-12."},
		"an unknown macro keeps its body's text, not its parameters": {
			`<ac:structured-macro ac:name="details"><ac:parameter ac:name="id">x1</ac:parameter><ac:rich-text-body>` +
				`<p>Owner: Ada</p></ac:rich-text-body></ac:structured-macro><ac:structured-macro ac:name="toc"/>` +
				`<ac:structured-macro ac:name="html"><ac:plain-text-body><![CDATA[shown as text]]></ac:plain-text-body></ac:structured-macro>`,
			"Owner: Ada\n\nshown as text"},
		"a date, an empty time element, is its day": {
			`<p>Ship <time datetime="2026-03-15" /> or <time datetime="2026-04-01"/>, not later.</p>`,
			"Ship 2026-03-15 or 2026-04-01, not later."},
		"a date in a table, in a task, with text of its own, and in code": {
			`<table><tbody><tr><th>Due</th></tr><tr><td><time datetime="2026-03-15" /></td></tr></tbody></table>` +
				`<ac:task-list><ac:task><ac:task-status>incomplete</ac:task-status><ac:task-body>ship <time datetime="2026-04-01" /></ac:task-body></ac:task></ac:task-list>` +
				`<p>On <time datetime="2026-05-01">1 May</time><time /></p>` +
				`<ac:structured-macro ac:name="code"><ac:plain-text-body><![CDATA[<time datetime="2026-06-01" />]]></ac:plain-text-body></ac:structured-macro>`,
			"| Due        |\n|------------|\n| 2026-03-15 |\n\n- [ ] ship 2026-04-01\n\nOn 1 May\n\n```\n<time datetime=\"2026-06-01\" />\n```"},
		"links by what they name": {
			`<p><ac:link><ri:page ri:content-title="Onboarding" /><ac:plain-text-link-body><![CDATA[the guide]]></ac:plain-text-link-body></ac:link>, ` +
				`<ac:link><ri:page ri:content-title="Runbook"/></ac:link>, <ac:link><ri:attachment ri:filename="plan.pdf"/></ac:link>, ` +
				`<ac:link><ri:user ri:account-id="acc-1"/></ac:link>, <ac:link><ri:space ri:space-key="OPS"/></ac:link>, ` +
				`<ac:link><ri:url ri:value="https://example.com"/><ac:link-body>Example</ac:link-body></ac:link>, <ac:link></ac:link>end</p>`,
			"the guide, Runbook, plan.pdf, @acc-1, OPS, [Example](https://example.com), end"},
		"emoticons, images and placeholders": {
			`<p>Done <ac:emoticon ac:name="tick" ac:emoji-fallback="✅"/> <ac:emoticon ac:name="smile"/><ac:emoticon/> ` +
				`<ac:image ac:alt="chart"><ri:attachment ri:filename="chart.png"/></ac:image><ac:placeholder>Type here</ac:placeholder></p>`,
			"Done ✅ :smile:"},
		"a task list": {
			`<ac:task-list><ac:task><ac:task-id>1</ac:task-id><ac:task-status>complete</ac:task-status><ac:task-body>Ship it</ac:task-body></ac:task>` +
				`<ac:task><ac:task-id>2</ac:task-id><ac:task-status>incomplete</ac:task-status><ac:task-body>Tell <ac:link><ri:user ri:account-id="acc-2"/></ac:link></ac:task-body></ac:task></ac:task-list>`,
			"- [x] Ship it\n- [ ] Tell @acc-2"},
		"text that only looks like a task keeps its escape": {
			`<ul><li>[x] not a task</li></ul><p>[ ] nor this</p>`,
			"- \\[x] not a task\n\n\\[ ] nor this"},
		"a table": {
			`<table><tbody><tr><th>Name</th><th>Plan</th></tr><tr><td>Acme</td><td><ac:structured-macro ac:name="status">` +
				`<ac:parameter ac:name="title">GOLD</ac:parameter></ac:structured-macro></td></tr></tbody></table>`,
			"| Name | Plan |\n|------|------|\n| Acme | GOLD |"},
		"a table Markdown can't hold keeps a row a line": {
			`<table><tbody><tr><th>Item</th><th>Price</th><th>Sizes</th></tr>` +
				`<tr><td>Bolt</td><td></td><td><ul><li>M4</li><li>M5 | M6</li></ul></td></tr></tbody></table>`,
			"Item | Price | Sizes\n\nBolt |  | - M4 - M5 \\| M6"},
		"lists side by side in cells": {
			`<table><tbody><tr><td><ul><li>fast</li></ul></td><td><ul><li>slow</li></ul></td></tr>` +
				`<tr><td><ul><li>small</li></ul></td><td>none</td></tr></tbody></table>`,
			"- fast | - slow\n\n- small | none"},
		"a pipe in a cell's code": {
			`<table><tbody><tr><td>Check a|b</td><td><ul><li><code>ps aux | grep api</code></li></ul></td></tr></tbody></table>`,
			"Check a\\|b | - `ps aux | grep api`"},
		"a heading and a panel in cells": {
			`<table><tbody><tr><td><h3>Bolt</h3></td><td>Costs 100</td></tr><tr><td>Owner</td><td><ac:structured-macro ac:name="info">` +
				`<ac:parameter ac:name="title">Note</ac:parameter><ac:rich-text-body><p>Ask Ada</p></ac:rich-text-body></ac:structured-macro></td></tr></tbody></table>`,
			"Bolt | Costs 100\n\nOwner | **Note** Ask Ada"},
		"a table in a cell keeps its lines": {
			`<table><tbody><tr><td>A</td><td><table><tbody><tr><th align="left">K</th></tr><tr><td>1</td></tr></tbody></table></td></tr>` +
				`<tr><td>B</td><td><table><tbody><tr><td>x</td><td><ul><li>y</li></ul></td></tr><tr><td>z</td><td></td></tr></tbody></table></td></tr></tbody></table>`,
			"A | \n\n| K |\n|:--|\n| 1 |\n\nB | \n\nx | - y\n\nz |"},
		"an ADF panel and its fallback": {
			`<ac:adf-extension><ac:adf-node type="panel"><ac:adf-attribute key="panel-type">note</ac:adf-attribute><ac:adf-content>` +
				`<p>Noted.</p></ac:adf-content></ac:adf-node><ac:adf-fallback><div><p>Noted.</p></div></ac:adf-fallback></ac:adf-extension>` +
				`<ac:adf-extension><ac:adf-node type="decision-list"><ac:adf-content><p>Decided.</p></ac:adf-content></ac:adf-node>` +
				`<ac:adf-fallback><p>Decided.</p></ac:adf-fallback></ac:adf-extension>`,
			"> Noted.\n\nDecided."},
		"formatting, layouts and strikethrough": {
			`<ac:layout><ac:layout-section ac:type="two_equal"><ac:layout-cell><p><strong>Bold</strong> and <del>gone</del></p>` +
				`</ac:layout-cell><ac:layout-cell><ul><li>one</li></ul></ac:layout-cell></ac:layout-section></ac:layout>`,
			"**Bold** and ~~gone~~\n\n- one"},
		"nothing": {`<p> </p>`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := confluenceMarkdown(c.storage, "https://acme.atlassian.net")
			if err != nil || got != c.want {
				t.Fatalf("confluenceMarkdown = %q, %v\nwant                 %q", got, err, c.want)
			}
		})
	}
}
