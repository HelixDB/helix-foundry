package connector

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"testing"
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
		"/drive/v3/files/excel":         answer(book),
		"/drive/v3/files/word":          answer(word),
		"/drive/v3/files/broken":        answer("not a zip"),
		"/drive/v3/files/renamed":       answer(word),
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
	sheets := "## Terms\n\nSupplier A |  | 14 days\n2025-12-09 | 46000 | TRUE\n36:00:00 | 12:00:01 | A|\n\n## Notes\n\ninline note"
	for id, want := range map[string]string{
		"gsheet":  sheets,
		"excel":   sheets,
		"word":    "Delivery terms: 14 days\nSupplier | Days\nB | net | 30",
		"renamed": "Delivery terms: 14 days\nSupplier | Days\nB | net | 30",
		"huge":    "Content not read: the file is over 10 MiB.",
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
		"xl/sharedStrings.xml":       `<sst><si><t>` + strings.Repeat("x", 1<<20) + `</t></si></sst>`,
		"xl/sheet1.xml":              `<worksheet><sheetData><row>` + row.String() + `</row></sheetData></worksheet>`,
	})
	z, err := zip.NewReader(strings.NewReader(book), int64(len(book)))
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err = sheetText(z, &officeOutput{})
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
		if err := wordText(z, &officeOutput{}); err == nil {
			t.Errorf("%s: read without an error", name)
		}
	}
	if officeElapsed(164, map[int]string{164: `0" [hours]"`}) || !officeElapsed(164, map[int]string{164: `[hh]:mm`}) {
		t.Error("elapsed formats")
	}
}
