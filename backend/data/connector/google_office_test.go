package connector

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"
)

func officeZip(t *testing.T, parts map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, body := range parts {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestGoogleOffice(t *testing.T) {
	book := officeZip(t, map[string]string{
		"xl/workbook.xml": `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>
			<sheet name="Terms" r:id="rId1"/><sheet name="Notes" r:id="rId2"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/>
			<Relationship Id="rId2" Target="/xl/worksheets/sheet2.xml"/></Relationships>`,
		"xl/sharedStrings.xml": `<sst><si><t>Supplier A</t></si><si><r><t>14 </t></r><r><t>days</t></r><rPh><t>x</t></rPh></si></sst>`,
		"xl/styles.xml": `<styleSheet><numFmts><numFmt numFmtId="164" formatCode="dd/mm/yyyy;@"/><numFmt numFmtId="165" formatCode="#,##0 [$USD]"/></numFmts>
			<cellXfs><xf numFmtId="0"/><xf numFmtId="164"/><xf numFmtId="165"/><xf numFmtId="46"/><xf numFmtId="21"/></cellXfs></styleSheet>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData>
			<row r="1"><c r="A1" t="s"><v>0</v></c><c r="C1" t="s"><v>1</v></c></row>
			<row r="2"><c r="A2" s="1"><v>46000</v></c><c r="B2" s="2"><v>46000</v></c><c r="C2" t="b"><v>1</v></c></row>
			<row r="3"><c r="A3" s="3"><v>1.5</v></c><c r="B3" s="4"><v>0.5000115740740741</v></c><c r="C3" t="inlineStr"><is><t>A|</t></is></c><c r="D3"/></row>
			</sheetData></worksheet>`,
		"xl/worksheets/sheet2.xml": `<worksheet><sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>inline note</t></is></c></row></sheetData></worksheet>`,
	})
	word := officeZip(t, map[string]string{
		"word/document.xml": `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>
			<w:p><w:r><w:t>Delivery terms: </w:t></w:r><w:r><w:t>14 days</w:t></w:r></w:p>
			<w:tbl><w:tr><w:tc><w:p><w:r><w:t>Supplier</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>Days</w:t></w:r></w:p></w:tc></w:tr>
			<w:tr><w:tc><w:p><w:r><w:t>B</w:t></w:r></w:p></w:tc><w:tc><w:tbl><w:tr><w:tc><w:p><w:r><w:t>net</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>30</w:t></w:r></w:p></w:tc></w:tr></w:tbl><w:p/></w:tc></w:tr></w:tbl>
			</w:body></w:document>`,
	})
	file := func(id, mimeType, size string) string {
		return `{"id":"` + id + `","name":"` + id + `","mimeType":"` + mimeType + `",` + size + `"modifiedTime":"2026-11-01T08:00:00Z","version":"1"}`
	}
	files := `{"files":[` + strings.Join([]string{
		file("gsheet", googleSheetType, ""),
		file("excel", googleExcelType, `"size":"900",`),
		file("word", googleWordType, `"size":"900",`),
		file("huge", googleExcelType, `"size":"10485761",`),
		file("wide", googleSheetType, ""),
		file("broken", googleWordType, `"size":"9",`),
		file("old", "application/vnd.ms-excel", `"size":"9",`),
		strings.Replace(file("renamed", googleWordType, `"size":"900",`), `"name":"renamed"`, `"name":"notes.vtt"`, 1),
	}, ",") + `]}`
	answer := func(body string) func(*http.Request) (int, string) {
		return func(*http.Request) (int, string) { return http.StatusOK, body }
	}
	w := &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
		"/drive/v3/files":               answer(files),
		"/drive/v3/drives":              googleDrivesRoute(t, map[string]string{"": `{"drives":[]}`}),
		"/drive/v3/files/gsheet/export": answer(book),
		"/drive/v3/files/wide/export": func(*http.Request) (int, string) {
			return http.StatusForbidden, `{"error":{"errors":[{"reason":"exportSizeLimitExceeded"}]}}`
		},
		"/drive/v3/files/excel":   answer(book),
		"/drive/v3/files/word":    answer(word),
		"/drive/v3/files/broken":  answer("not a zip"),
		"/drive/v3/files/renamed": answer(word),
	}}
	docs := &granolaDocs{want: map[string]bool{"office": true}}
	sink := &rowSink{}
	if _, err := googleAt(t, w).SyncPass(context.Background(), googleSource(), []Table{{Name: "files"}}, map[string]RowWriter{"files": sink}, docs); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, put := range docs.puts {
		_, body, _ := strings.Cut(string(put.doc.Text), "File id: "+put.doc.ExternalID+"\n\n")
		got[put.doc.ExternalID] = strings.TrimSpace(body)
	}
	sheets := "## Terms\n\nSupplier A |  | 14 days\n2025-12-09 | 46000 | TRUE\n36:00:00 | 12:00:01 | A\\|\n\n## Notes\n\ninline note"
	for id, want := range map[string]string{
		"gsheet":  sheets,
		"excel":   sheets,
		"word":    "Delivery terms: 14 days\nSupplier | Days\nB | (net, 30)",
		"renamed": "Delivery terms: 14 days\nSupplier | Days\nB | (net, 30)",
		"huge":    "Content not read: the file is over 10 MiB.",
		"wide":    "Content not read: the spreadsheet is over Drive's 10 MB export limit.",
		"broken":  "Content not read: the file is damaged, password protected or not of its type.",
		"old":     "Content not read: .xls and .doc files are not supported.",
	} {
		if got[id] != want {
			t.Errorf("%s = %q, want %q", id, got[id], want)
		}
	}
	for _, path := range []string{"/drive/v3/files/huge", "/drive/v3/files/old"} {
		if asked := w.requested(path); len(asked) != 0 {
			t.Errorf("downloaded %v", asked)
		}
	}
}

// A wide row of one long shared string stops at the text limit before the row is built.
func TestGoogleOfficeWideRow(t *testing.T) {
	var row strings.Builder
	for range 500 {
		row.WriteString(`<c t="s"><v>0</v></c>`)
	}
	book := officeZip(t, map[string]string{
		"xl/workbook.xml":            `<workbook><sheets><sheet name="Wide" id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="sheet1.xml"/></Relationships>`,
		"xl/sharedStrings.xml":       `<sst><si><t>` + strings.Repeat("x", 1<<16) + `</t></si></sst>`,
		"xl/sheet1.xml":              `<worksheet><sheetData><row>` + row.String() + `</row></sheetData></worksheet>`,
	})
	z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err = sheetText(context.Background(), z, &officeOutput{})
	runtime.ReadMemStats(&after)
	if !errors.Is(err, errOfficeFull) {
		t.Fatalf("err = %v, want the text limit", err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 200<<20 {
		t.Errorf("allocated %d MiB", got>>20)
	}
}

// A cell outside a row or tables nested past the limit make the file damaged, and a quoted
// "[hours]" is a label, not a duration.
func TestGoogleOfficeDamaged(t *testing.T) {
	for name, body := range map[string]string{
		"cell outside a row": `<d><tc><p><t>x</t></p></tc></d>`,
		"deep tables":        `<d>` + strings.Repeat(`<tbl><tr><tc>`, 40) + strings.Repeat(`</tc></tr></tbl>`, 40) + `</d>`,
	} {
		book := officeZip(t, map[string]string{"word/document.xml": body})
		z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
		if err != nil {
			t.Fatal(err)
		}
		if err := wordText(context.Background(), z, &officeOutput{}); err == nil {
			t.Errorf("%s: read without an error", name)
		}
	}
	if officeElapsed(164, map[int]string{164: `0" [hours]"`}) || !officeElapsed(164, map[int]string{164: `[hh]:mm`}) {
		t.Error("elapsed formats")
	}
}

// Crafted files stay bounded: a row inside a row, endless nesting, one part
// behind many sheets and a shared string of blanks.
func TestGoogleOfficeBounded(t *testing.T) {
	open := func(parts map[string]string) *zip.Reader {
		book := officeZip(t, parts)
		z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
		if err != nil {
			t.Fatal(err)
		}
		return z
	}
	for name, body := range map[string]string{
		"row in a row": "<d><tbl>" + strings.Repeat("<tr>", 3) + strings.Repeat("</tr>", 3) + "</tbl></d>",
		"deep xml":     "<d>" + strings.Repeat("<a>", 1000) + strings.Repeat("</a>", 1000) + "</d>",
	} {
		if err := wordText(context.Background(), open(map[string]string{"word/document.xml": body}), &officeOutput{}); err == nil {
			t.Errorf("%s: read without an error", name)
		}
	}
	out := &officeOutput{}
	sheets := strings.Repeat(`<sheet name="S" id="rId1"/>`, 100)
	if err := sheetText(context.Background(), open(map[string]string{
		"xl/workbook.xml":            "<workbook><sheets>" + sheets + "</sheets></workbook>",
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="s.xml"/></Relationships>`,
		"xl/s.xml":                   `<worksheet><row><c t="inlineStr"><is><t>once</t></is></c></row></worksheet>`,
	}), out); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out.text.String(), "once"); got != 1 {
		t.Errorf("a part behind 100 sheets was read %d times", got)
	}
	cells := strings.Repeat(`<c t="s"><v>0</v></c>`, 2000)
	start := time.Now()
	if err := sheetText(context.Background(), open(map[string]string{
		"xl/workbook.xml":            `<workbook><sheets><sheet name="S" id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="s.xml"/></Relationships>`,
		"xl/sharedStrings.xml":       "<sst><si><t>" + strings.Repeat(" ", 1<<16) + "</t></si></sst>",
		"xl/s.xml":                   "<worksheet><row>" + cells + "</row></worksheet>",
	}), &officeOutput{}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("a shared string of blanks was scanned per cell: %s", took)
	}
}

// Early serial dates, a date system starting at 0, a pipe in a value, a cell
// spanning columns and a nested table keep their meaning.
func TestGoogleOfficeMeaning(t *testing.T) {
	read := func(parts map[string]string, parse func(context.Context, *zip.Reader, *officeOutput) error) string {
		book := officeZip(t, parts)
		z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
		if err != nil {
			t.Fatal(err)
		}
		out := &officeOutput{}
		if err := parse(context.Background(), z, out); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out.text.String())
	}
	sheet := func(pr, row string) string {
		return read(map[string]string{
			"xl/workbook.xml":            "<workbook>" + pr + `<sheets><sheet name="S" id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="s.xml"/></Relationships>`,
			"xl/styles.xml":              `<styleSheet><cellXfs><xf numFmtId="14"/><xf numFmtId="20"/></cellXfs></styleSheet>`,
			"xl/s.xml":                   "<worksheet><row>" + row + "</row></worksheet>",
		}, sheetText)
	}
	for _, c := range []struct{ got, want string }{
		{sheet("", `<c s="0"><v>1</v></c><c s="0"><v>60</v></c><c s="0"><v>61</v></c><c s="1"><v>0</v></c>`), "## S\n\n1900-01-01 | 1900-02-29 | 1900-03-01 | 00:00"},
		{sheet(`<workbookPr date1904="1"/>`, `<c s="0"><v>0</v></c><c t="inlineStr"><is><t>a | b</t></is></c>`), "## S\n\n1904-01-01 | a \\| b"},
		{read(map[string]string{"word/document.xml": `<d><tbl><tr><tc><tcPr><gridSpan val="2"/></tcPr><p><t>wide</t></p></tc><tc><p><t>next</t></p></tc></tr></tbl></d>`}, wordText), "wide |  | next"},
		{sheet("", `<c s="1"><v>1.5</v></c>`), "## S\n\n12:00"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

// A cursor from before the office stream is expired, so the next sync reads the files in full.
func TestGoogleOfficeOldCursor(t *testing.T) {
	_, err := googleAt(t, &googleWorkspace{}).Changes(context.Background(), googleSource(), []Table{{Name: "files"}},
		json.RawMessage(`{"subject":"x","files":{"user":"1"}}`), nil)
	if !errors.Is(err, ErrCursorExpired) || !strings.Contains(err.Error(), "older release") {
		t.Errorf("err = %v", err)
	}
}

// A .vtt name beats an old binary Office type, which was read as a transcript
// before the office stream; a .xlsx or .docx type beats the name.
func TestGoogleOfficeTranscriptName(t *testing.T) {
	for mimeType, want := range map[string]string{
		"application/msword":       googleTranscriptsStream.Name,
		"application/vnd.ms-excel": googleTranscriptsStream.Name,
		googleWordType:             googleOfficeStream.Name,
	} {
		_, doc, err := googleFile("f", map[string]any{"id": "f", "name": "call.vtt", "mimeType": mimeType,
			"modifiedTime": "2025-12-09T10:00:00Z", "capabilities": map[string]any{"canDownload": true}}, nil)
		if err != nil || doc == nil || doc.stream != want {
			t.Errorf("%s: not in %s", mimeType, want)
		}
	}
}

// Whatever a file repeats is bounded before it is held: cells in a row, shared
// strings, and one long tag.
func TestGoogleOfficeHeld(t *testing.T) {
	word := func(body string) (*officeOutput, error, *zip.Reader) {
		book := officeZip(t, map[string]string{"word/document.xml": body})
		z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
		if err != nil {
			t.Fatal(err)
		}
		return &officeOutput{}, nil, z
	}
	sheet := func(shared, row, name string) error {
		book := officeZip(t, map[string]string{
			"xl/workbook.xml":            `<workbook><sheets><sheet name="` + name + `" id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="s.xml"/></Relationships>`,
			"xl/sharedStrings.xml":       "<sst>" + shared + "</sst>",
			"xl/s.xml":                   "<worksheet><row>" + row + "</row></worksheet>",
		})
		z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
		if err != nil {
			t.Fatal(err)
		}
		return sheetText(context.Background(), z, &officeOutput{})
	}
	span := `<tc><tcPr><gridSpan val="63"/></tcPr></tc>`
	for name, body := range map[string]string{
		"spanned cells": "<d><tbl><tr>" + span + span + "</tr></tbl></d>",
		"many cells":    "<d><tbl><tr>" + strings.Repeat("<tc/>", 64) + "</tr></tbl></d>",
		"long tag":      "<d><p" + strings.Repeat(` a=""`, 1<<15) + "/></d>",
	} {
		out, _, z := word(body)
		if err := wordText(context.Background(), z, out); err == nil {
			t.Errorf("%s: read without an error", name)
		}
	}
	for name, err := range map[string]error{
		"empty cells":    sheet("", strings.Repeat("<c/>", googleSheetColumns+1), "S"),
		"shared strings": sheet(strings.Repeat("<si/>", 1<<21+1), "", "S"),
	} {
		if !errors.Is(err, errOfficeFull) && !errors.Is(err, errOfficeHeld) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// The other lists a file fills are bounded too: sheets, relationships, number
// formats, styles, a string of many runs, and the text of a Word row.
func TestGoogleOfficeHeldLists(t *testing.T) {
	read := func(parts map[string]string, parse func(context.Context, *zip.Reader, *officeOutput) error) error {
		book := officeZip(t, parts)
		z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
		if err != nil {
			t.Fatal(err)
		}
		return parse(context.Background(), z, &officeOutput{})
	}
	many := func(s string) string { return strings.Repeat(s, 1<<21+1) }
	run := "<r><t>" + strings.Repeat("y", 1<<16) + "</t></r>"
	for name, part := range map[string][2]string{
		"sheets":        {"xl/workbook.xml", "<workbook><sheets>" + many(`<sheet name="a" id="b"/>`) + "</sheets></workbook>"},
		"relationships": {"xl/_rels/workbook.xml.rels", "<r>" + many(`<Relationship Id="a"/>`) + "</r>"},
		"formats":       {"xl/styles.xml", "<s>" + many(`<numFmt numFmtId="9"/>`) + "</s>"},
		"styles":        {"xl/styles.xml", "<s><cellXfs>" + many("<xf/>") + "</cellXfs></s>"},
		"runs":          {"xl/sharedStrings.xml", "<sst><si>" + strings.Repeat(run, 170) + "</si></sst>"},
	} {
		parts := map[string]string{
			"xl/workbook.xml":            "<workbook/>",
			"xl/_rels/workbook.xml.rels": "<r/>",
		}
		parts[part[0]] = part[1]
		want := errOfficeHeld
		if name == "runs" {
			want = errOfficeFull
		}
		if err := read(parts, sheetText); !errors.Is(err, want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	cell := "<tc><p>" + strings.Repeat("<r><t>"+strings.Repeat("y", 1<<16)+"</t></r>", 88) + "</p></tc>"
	for name, body := range map[string]string{
		"row text":    "<d><tbl><tr>" + cell + cell + "</tr></tbl></d>",
		"nested text": "<d><tbl><tr><tc><tbl><tr>" + cell + "</tr><tr>" + cell + "</tr></tbl></tc></tr></tbl></d>",
	} {
		if err := read(map[string]string{"word/document.xml": body}, wordText); !errors.Is(err, errOfficeFull) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// 85,000 rows of ten distinct IDs are read in full.
func TestGoogleOfficeManyStrings(t *testing.T) {
	var shared, rows strings.Builder
	for i := range 850_000 {
		fmt.Fprintf(&shared, "<si><t>%08d</t></si>", i)
		if i%10 == 0 {
			rows.WriteString("<row>")
		}
		fmt.Fprintf(&rows, `<c t="s"><v>%d</v></c>`, i)
		if i%10 == 9 {
			rows.WriteString("</row>")
		}
	}
	book := officeZip(t, map[string]string{
		"xl/workbook.xml":            `<workbook><sheets><sheet name="S" id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="s.xml"/></Relationships>`,
		"xl/sharedStrings.xml":       "<sst>" + shared.String() + "</sst>",
		"xl/s.xml":                   "<worksheet>" + rows.String() + "</worksheet>",
	})
	z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
	if err != nil {
		t.Fatal(err)
	}
	out := &officeOutput{}
	if err := sheetText(context.Background(), z, out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out.text.String(), "00849999\n") {
		t.Error("the last row is missing")
	}
}

func officeRead(t *testing.T, parts map[string]string, parse func(context.Context, *zip.Reader, *officeOutput) error) (string, error) {
	t.Helper()
	book := officeZip(t, parts)
	z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
	if err != nil {
		t.Fatal(err)
	}
	out := &officeOutput{}
	err = parse(context.Background(), z, out)
	return strings.TrimSpace(out.text.String()), err
}

func officeBook(cell string, parts map[string]string) map[string]string {
	book := map[string]string{
		"xl/workbook.xml":            `<workbook><sheets><sheet name="S" id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="s.xml"/></Relationships>`,
		"xl/s.xml":                   "<worksheet><row>" + cell + "</row></worksheet>",
	}
	maps.Copy(book, parts)
	return book
}

func TestGoogleOfficeSharedStrings(t *testing.T) {
	if got, err := officeRead(t, officeBook(`<c t="s"><v>7</v></c>`, nil), sheetText); err == nil {
		t.Errorf("an unresolved shared string read as %q", got)
	}
	got, err := officeRead(t, officeBook(`<c t="s"><v>0</v></c><c s="0"><v>46000</v></c>`, map[string]string{
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="s.xml"/>
			<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="text/words.xml"/>
			<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="/xl/look.xml"/></Relationships>`,
		"xl/text/words.xml": `<sst><si><t>found</t></si></sst>`,
		"xl/look.xml":       `<styleSheet><cellXfs><xf numFmtId="14"/></cellXfs></styleSheet>`,
	}), sheetText)
	if want := "## S\n\nfound | 2025-12-09"; err != nil || got != want {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
}

func TestGoogleOfficeFormats(t *testing.T) {
	for _, format := range []string{`[Magenta]0`, `[Color10]0`, `0\ \h`, `0\d`, `0_d`, `[$-de-DE]0`, `0" [h]"`} {
		formats := map[int]string{164: format}
		if officeElapsed(164, formats) || officeDate(164, formats) {
			t.Errorf("%s read as a date or duration", format)
		}
	}
	for _, format := range []string{`[h]:mm`, `[mm]:ss`, `[ss]`} {
		if !officeElapsed(164, map[int]string{164: format}) {
			t.Errorf("%s not read as a duration", format)
		}
	}
}

// Excel in Chinese, Japanese and Korean saves its own date formats as an id
// alone, with no format code in the file.
func TestGoogleOfficeEastAsianFormats(t *testing.T) {
	for _, c := range []struct{ id, format, value, want string }{
		{id: "27", value: "46000", want: "2025-12-09"},
		{id: "31", value: "46000", want: "2025-12-09"},
		{id: "36", value: "46000", want: "2025-12-09"},
		{id: "50", value: "46000", want: "2025-12-09"},
		{id: "58", value: "46000", want: "2025-12-09"},
		{id: "32", value: "0.5", want: "12:00"},
		{id: "33", value: "46000.5", want: "12:00"},
		// A time in Chinese, a date in Japanese and Korean: nothing of the value is lost.
		{id: "55", value: "0.5", want: "12:00"},
		{id: "55", value: "46000", want: "2025-12-09"},
		{id: "55", value: "46000.5", want: "2025-12-09 12:00"},
		{id: "26", value: "46000", want: "46000"},
		{id: "37", value: "46000", want: "46000"},
		{id: "49", value: "46000", want: "46000"},
		{id: "59", value: "46000", want: "46000"},
		// The file's own code wins, an empty one too.
		{id: "31", format: `formatCode="0.00"`, value: "46000", want: "46000"},
		{id: "31", format: `formatCode=""`, value: "46000", want: "46000"},
	} {
		formats := ""
		if c.format != "" {
			formats = `<numFmts><numFmt numFmtId="` + c.id + `" ` + c.format + `/></numFmts>`
		}
		book := officeZip(t, map[string]string{
			"xl/workbook.xml":            `<workbook><sheets><sheet name="S" id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="s.xml"/></Relationships>`,
			"xl/styles.xml":              `<styleSheet>` + formats + `<cellXfs><xf numFmtId="` + c.id + `"/></cellXfs></styleSheet>`,
			"xl/s.xml":                   `<worksheet><row><c s="0"><v>` + c.value + `</v></c></row></worksheet>`,
		})
		z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
		if err != nil {
			t.Fatal(err)
		}
		out := &officeOutput{}
		if err := sheetText(context.Background(), z, out); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimPrefix(strings.TrimSpace(out.text.String()), "## S\n\n"); got != c.want {
			t.Errorf("format %s %s shows %s as %q, want %q", c.id, c.format, c.value, got, c.want)
		}
	}
}

// A format of months, or of minutes and seconds, has no d, y or h. Excel saves
// its own mm:ss as 45 and mm:ss.0 as 47, without a code.
func TestGoogleOfficeCustomDateFormats(t *testing.T) {
	for _, c := range []struct{ format, value, want string }{
		{"45", "0.00138888888888889", "00:02:00"},
		{"47", "0.00138888888888889", "00:02:00"},
		{"mmm", "46023", "2026-01-01"},
		{"mmmm", "46023", "2026-01-01"},
		{"[$-411]mmm", "46023", "2026-01-01"},
		{"mm:ss", "0.00104166666666667", "00:01:30"},
		{"mm:ss", "0.00138888888888889", "00:02:00"},
		{`mm\:ss.0`, "0.00138888888888889", "00:02:00"},
		{"m:s", "0.00138888888888889", "00:02:00"},
		// A fraction of a second the format shows is kept, to the millisecond.
		{"47", "0.000621991", "00:00:53.74"},
		{"mm:ss.00", "0.000621991", "00:00:53.74"},
		{"mm:ss.00", "0.000622569", "00:00:53.79"},
		{"h:mm:ss.000", "0.000621991", "00:00:53.74"},
		{"mm:ss", "0.000621991", "00:00:54"},
		// mm:ss hides whole hours and days, so a longer one stays a number.
		{"mm:ss", "1.04166666666667", "1.04166666666667"},
		{"45", "1.04166666666667", "1.04166666666667"},
		{"h:mm", "0.0625", "01:30"},
		{"General", "46023", "46023"},
		{`0 "m"`, "46023", "46023"},
		{`0\m`, "46023", "46023"},
		{"0.0,,m", "46023", "46023"},
		{"[$USD] #,##0;[Magenta]-#,##0", "46023", "46023"},
	} {
		id, formats := c.format, ""
		if id != "45" && id != "47" {
			id, formats = "164", `<numFmts><numFmt numFmtId="164" formatCode="`+html.EscapeString(c.format)+`"/></numFmts>`
		}
		got, err := officeRead(t, map[string]string{
			"xl/workbook.xml":            `<workbook><sheets><sheet name="S" id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="s.xml"/></Relationships>`,
			"xl/styles.xml":              `<styleSheet>` + formats + `<cellXfs><xf numFmtId="` + id + `"/></cellXfs></styleSheet>`,
			"xl/s.xml":                   `<worksheet><row><c s="0"><v>` + c.value + `</v></c></row></worksheet>`,
		}, sheetText)
		if want := "## S\n\n" + c.want; err != nil || got != want {
			t.Errorf("%s shows %s as %q, %v, want %q", c.format, c.value, got, err, want)
		}
	}
}

// An Excel or Word file read before a fix to its text is offered at a new
// version, so the next full read replaces it; other files keep theirs.
func TestGoogleOfficeRevision(t *testing.T) {
	for mimeType, want := range map[string]string{googleExcelType: "3|", googleSheetType: "2|", googleWordType: "3|", googlePDFType: "1|"} {
		_, doc, err := googleFile("f", map[string]any{"mimeType": mimeType, "size": "9", "modifiedTime": "2026-11-01T08:00:00Z", "version": "1"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(doc.version, want) {
			t.Errorf("%s version = %q, want prefix %q", mimeType, doc.version, want)
		}
	}
}

func TestGoogleOfficeUnpackedLimit(t *testing.T) {
	book := officeBook(`<c t="inlineStr"><is><t>kept</t></is></c>`, map[string]string{
		"xl/workbook.xml":            `<workbook><sheets><sheet name="S" id="rId1"/><sheet name="Big" id="rId2"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="s.xml"/><Relationship Id="rId2" Target="big.xml"/></Relationships>`,
		"xl/big.xml":                 "<worksheet>" + strings.Repeat("<row/>", googleOfficePartMaxBytes/6+1) + "</worksheet>",
	})
	got, err := officeRead(t, book, sheetText)
	if !errors.Is(err, errOfficeUnpacked) || !strings.Contains(got, "kept") {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestGoogleOfficeTextBox(t *testing.T) {
	got, err := officeRead(t, map[string]string{"word/document.xml": `<d xmlns:mc="m"><p><mc:AlternateContent>
		<mc:Choice><txbxContent><p><t>boxed</t></p></txbxContent></mc:Choice>
		<mc:Fallback><txbxContent><p><t>boxed</t></p></txbxContent></mc:Fallback></mc:AlternateContent></p></d>`}, wordText)
	if err != nil || strings.Count(got, "boxed") != 1 {
		t.Errorf("got %q, %v", got, err)
	}
}

// Word saves a non-breaking hyphen as an element of its own, not as text.
func TestGoogleOfficeNonBreakingHyphen(t *testing.T) {
	got, err := officeRead(t, map[string]string{"word/document.xml": `<d><p><r><t>555</t></r><r><noBreakHyphen/><t>0142</t></r></p></d>`}, wordText)
	if err != nil || got != "555-0142" {
		t.Errorf("got %q, %v", got, err)
	}
}

// Word saves a character of a symbol font, as Insert Symbol puts one, as an
// element that names the font and its code.
func TestGoogleOfficeSymbol(t *testing.T) {
	sym := func(font, char string) string { return `<r><sym font="` + font + `" char="` + char + `"/></r>` }
	got, err := officeRead(t, map[string]string{"word/document.xml": "<d><p>" +
		sym("Symbol", "F0A3") + "<r><t> 5 </t></r>" + sym("symbol", "006D") + "<r><t>g</t></r>" +
		sym("Wingdings", "F0E0") + sym("Wingdings 2", "F050") + sym("Symbol", "F0D4") + sym("Symbol", "F0E2") +
		sym("Symbol", "F094") + sym("Webdings", "F061") + sym("Symbol", "") + "</p></d>"}, wordText)
	if want := "≤ 5 µg→✓™®"; err != nil || got != want {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
}

// What a tracked change deleted or moved away is no text; a line break of
// either kind keeps the words around it apart.
func TestGoogleOfficeTrackedChanges(t *testing.T) {
	for document, want := range map[string]string{
		`<r><t>555</t></r><del><r><noBreakHyphen/><delText>0142</delText></r></del><ins><r><noBreakHyphen/><t>0199</t></r></ins>`: "555-0199",
		`<pPr><rPr><del/></rPr></pPr><r><t>Call us.</t></r><del><r><noBreakHyphen/><tab/></r></del>`:                              "Call us.",
		`<moveFrom><r><t>moved</t></r></moveFrom><r><t>X </t></r><moveTo><r><t>moved</t></r></moveTo>`:                            "X moved",
		`<r><t>Bill to</t><cr/><t>Acme</t></r>`: "Bill to Acme",
	} {
		got, err := officeRead(t, map[string]string{"word/document.xml": "<d><p>" + document + "</p></d>"}, wordText)
		if err != nil || got != want {
			t.Errorf("%s: got %q, %v, want %q", document, got, err, want)
		}
	}
}

// Sheets Drive can't export never fail the sync, however many: the Sheets,
// Docs and Office files after them are still read, and what the stream holds
// of the failed ones stays.
func TestGoogleOfficeSheetsDriveFails(t *testing.T) {
	noBackoff(t)
	book := officeZip(t, officeBook(`<c t="inlineStr"><is><t>kept</t></is></c>`, nil))
	bad := func(*http.Request) (int, string) { return http.StatusInternalServerError, `{}` }
	var files []string
	routes := map[string]func(*http.Request) (int, string){
		"/drive/v3/drives":            googleDrivesRoute(t, map[string]string{"": `{"drives":[]}`}),
		"/drive/v3/files/good/export": func(*http.Request) (int, string) { return http.StatusOK, book },
		"/drive/v3/files/doc/export":  func(*http.Request) (int, string) { return http.StatusOK, "text" },
	}
	for i := range 5 {
		id := fmt.Sprintf("bad%d", i)
		files = append(files, googleChangeFile(id, googleSheetType, fmt.Sprintf("2026-11-0%dT08:00:00Z", 9-i), "1", ""))
		routes["/drive/v3/files/"+id+"/export"] = bad
	}
	files = append(files, googleChangeFile("good", googleSheetType, "2026-10-02T08:00:00Z", "1", ""),
		googleChangeFile("doc", googleDocType, "2026-10-01T08:00:00Z", "1", ""))
	routes["/drive/v3/files"] = func(*http.Request) (int, string) {
		return http.StatusOK, `{"files":[` + strings.Join(files, ",") + `]}`
	}
	w := &googleWorkspace{routes: routes}
	docs := &granolaDocs{want: map[string]bool{"office": true, "docs": true}}
	_, err := googleAt(t, w).SyncPass(context.Background(), googleSource(), []Table{{Name: "files"}}, map[string]RowWriter{"files": &rowSink{}}, docs)
	if err != nil || fmt.Sprint(docs.putNames()) != "[office good docs doc]" || len(docs.drops) != 0 {
		t.Fatalf("SyncPass = %v, puts = %v, drops = %v", err, docs.putNames(), docs.drops)
	}
	if exports := len(w.requested("/drive/v3/files/bad0/export")); exports != 1+googleSheetRetries {
		t.Errorf("exported a failing Sheet %d times", exports)
	}
}

// Once failing Sheets took their time, each one left is asked for once and
// briefly, and one Drive can export is still read.
func TestGoogleOfficeHurriedSheets(t *testing.T) {
	noBackoff(t)
	book := officeZip(t, officeBook(`<c t="inlineStr"><is><t>kept</t></is></c>`, nil))
	w := &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
		"/drive/v3/files/bad/export":  func(*http.Request) (int, string) { return http.StatusBadGateway, `` },
		"/drive/v3/files/good/export": func(*http.Request) (int, string) { return http.StatusOK, book },
	}}
	c, err := googleAt(t, w).client(googleSource())
	if err != nil {
		t.Fatal(err)
	}
	docs := &granolaDocs{want: map[string]bool{"office": true}}
	e := googleExporter{c: c, docs: docs, stalled: googleSheetStalled}
	for _, id := range []string{"bad", "good"} {
		if err := e.offer(context.Background(), googleDoc{stream: "office", id: id, mimeType: googleSheetType}); err != nil {
			t.Fatal(err)
		}
	}
	if fmt.Sprint(docs.putNames()) != "[office good]" || len(w.requested("/drive/v3/files/bad/export")) != 1 || e.stalled <= googleSheetStalled || e.failed != 0 {
		t.Fatalf("puts = %v, exports = %d, stalled = %s, failed = %d", docs.putNames(), len(w.requested("/drive/v3/files/bad/export")), e.stalled, e.failed)
	}
	// Past the most they may take, no Sheet is asked for; other files are.
	e.stalled = googleSheetGivenUp
	docs.puts = nil
	for _, doc := range []googleDoc{{stream: "office", id: "good", mimeType: googleSheetType}, {stream: "office", id: "old", mimeType: "application/msword"}} {
		if err := e.offer(context.Background(), doc); err != nil {
			t.Fatal(err)
		}
	}
	if fmt.Sprint(docs.putNames()) != "[office old]" || len(w.requested("/drive/v3/files/good/export")) != 1 {
		t.Fatalf("puts = %v, exports = %v", docs.putNames(), w.requested("/drive/v3/files/good/export"))
	}
	if want := map[string]MissReason{"bad": MissUnanswered, "good": MissSkipped}; !maps.Equal(docs.missed, want) {
		t.Errorf("missed %v, want %v", docs.missed, want)
	}
	if c.exports.Timeout != googleExportTimeout {
		t.Errorf("the client's own timeout became %s", c.exports.Timeout)
	}
}

// A file names its main part, which some programs write elsewhere than Office
// does; the parts beside it are found from there.
func TestGoogleOfficeMainPart(t *testing.T) {
	rel := func(target string) string {
		return `<Relationships><Relationship Id="r1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="` + target + `"/></Relationships>`
	}
	for _, target := range []string{"word/document2.xml", "/word/document2.xml", "./word/x/../document2.xml", `word\document2.xml`, "/Word/Document2.xml"} {
		got, err := officeRead(t, map[string]string{"_rels/.rels": rel(target), "word/document2.xml": `<d><p><t>moved</t></p></d>`}, wordText)
		if err != nil || got != "moved" {
			t.Errorf("%s: got %q, %v", target, got, err)
		}
	}
	got, err := officeRead(t, map[string]string{
		"_rels/.rels":                rel("book/main.xml"),
		"book/main.xml":              `<workbook><sheets><sheet name="S" id="rId1"/></sheets></workbook>`,
		"book/_rels/main.xml.rels":   `<Relationships><Relationship Id="rId1" Target="s.xml"/></Relationships>`,
		"book/SharedStrings.xml":     `<sst><si><t>moved</t></si></sst>`,
		"book/s.xml":                 `<worksheet><row><c t="s"><v>0</v></c></row></worksheet>`,
		"xl/workbook.xml":            `<workbook/>`,
		"xl/_rels/workbook.xml.rels": `<Relationships/>`,
	}, sheetText)
	if err != nil || got != "## S\n\nmoved" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := officeRead(t, map[string]string{"_rels/.rels": rel("word/gone.xml"), "word/document.xml": `<d/>`}, wordText); err == nil {
		t.Error("read a file whose main part is missing")
	}
}

// A long number format is read once, not for every cell that has it.
func TestGoogleOfficeFormatOnce(t *testing.T) {
	start := time.Now()
	got, err := officeRead(t, officeBook(strings.Repeat(`<c s="0"><v>1.5</v></c>`, 16000), map[string]string{
		"xl/styles.xml": `<styleSheet><numFmts><numFmt numFmtId="164" formatCode="yyyy` + strings.Repeat("-", 100<<10) + `"/></numFmts><cellXfs><xf numFmtId="164"/></cellXfs></styleSheet>`,
	}), sheetText)
	if err != nil || strings.Count(got, "1899-12-31") != 0 || !strings.Contains(got, "1900-01-01 12:00 | 1900-01-01 12:00") {
		t.Fatalf("got %.80q, %v", got, err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("a number format was read per cell: %s", took)
	}
}

// A read that ends stops at the file it is reading, and stores nothing of it.
func TestGoogleOfficeStops(t *testing.T) {
	book := officeZip(t, officeBook(`<c><v>1</v></c>`, nil))
	z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, parse := range map[string]func(context.Context, *zip.Reader, *officeOutput) error{"sheet": sheetText, "word": wordText} {
		if err := parse(ctx, z, &officeOutput{}); name == "sheet" && !errors.Is(err, context.Canceled) || err == nil {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestGoogleText(t *testing.T) {
	file := func(id, mimeType, size string) string {
		return `{"id":"` + id + `","name":"` + id + `","mimeType":"` + mimeType + `",` + size + `"modifiedTime":"2026-11-01T08:00:00Z","version":"1"}`
	}
	files := `{"files":[` + strings.Join([]string{
		file("plain", "text/plain", `"size":"9",`),
		file("csv", "text/csv", `"size":"9",`),
		file("latin", "text/xml", `"size":"2",`),
		file("wide", "text/csv", `"size":"8",`),
		file("huge", "application/xml", `"size":"10485761",`),
		file("slides", googleSlidesType, ""),
		strings.Replace(file("call", "text/plain", `"size":"9",`), `"name":"call"`, `"name":"call.vtt"`, 1),
	}, ",") + `]}`
	answer := func(body string) func(*http.Request) (int, string) {
		return func(*http.Request) (int, string) { return http.StatusOK, body }
	}
	w := &googleWorkspace{routes: map[string]func(*http.Request) (int, string){
		"/drive/v3/files":               answer(files),
		"/drive/v3/drives":              googleDrivesRoute(t, map[string]string{"": `{"drives":[]}`}),
		"/drive/v3/files/plain":         answer("note\n"),
		"/drive/v3/files/csv":           answer("\ufeffa,b\n1,2\n"),
		"/drive/v3/files/latin":         answer("\xfc"),
		"/drive/v3/files/wide":          answer("a\x00,\x00b\x00\n\x00"), // UTF-16 without its mark
		"/drive/v3/files/slides/export": answer("Title\r\nPoint"),
	}}
	docs := &granolaDocs{want: map[string]bool{"text": true}}
	if _, err := googleAt(t, w).SyncPass(context.Background(), googleSource(), []Table{{Name: "files"}}, map[string]RowWriter{"files": &rowSink{}}, docs); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, put := range docs.puts {
		_, body, _ := strings.Cut(string(put.doc.Text), "File id: "+put.doc.ExternalID+"\n\n")
		got[put.doc.ExternalID] = strings.TrimSpace(body)
		// Stored as plain text, so its header is no Markdown.
		if !strings.HasPrefix(string(put.doc.Text), put.doc.ExternalID+"\n\nLast modified: ") {
			t.Errorf("%s starts %.40q", put.doc.ExternalID, put.doc.Text)
		}
	}
	want := map[string]string{
		"wide":   "Content not read: the file is not UTF-8 text.",
		"plain":  "note",
		"csv":    "a,b\n1,2",
		"latin":  "Content not read: the file is not UTF-8 text.",
		"huge":   "Content not read: the file is over 10 MiB.",
		"slides": "Title\nPoint",
	}
	if !maps.Equal(got, want) {
		t.Errorf("documents = %q, want %q", got, want)
	}
	if asked := w.requested("/drive/v3/files/huge"); len(asked) != 0 {
		t.Errorf("downloaded %v", asked)
	}
}
