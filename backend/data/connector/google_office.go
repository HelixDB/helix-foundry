package connector

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	googleSheetType = "application/vnd.google-apps.spreadsheet"
	googleExcelType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	googleWordType  = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	// googleOfficeMaxBytes is the largest Excel or Word file downloaded, as
	// large as Drive's export of a Sheet, and the most text kept of one.
	googleOfficeMaxBytes = 10 << 20
	// googleOfficePartMaxBytes bounds what is unpacked of one file.
	googleOfficePartMaxBytes = 64 << 20
	// googleOfficeKeptMaxBytes bounds what is held of a workbook's sheet
	// list, strings and styles while its sheets are read.
	googleOfficeKeptMaxBytes = 64 << 20
	// googleXMLTokenBytes is the longest one tag or text of a part, which the
	// decoder holds whole, as it does a name space per xmlns attribute of
	// every open element. An Excel cell has at most 32767 characters.
	googleXMLTokenBytes = 128 << 10
	// googleXMLDepth is the deepest elements nest in a part that is read.
	googleXMLDepth = 256
	// googleWordTableDepth is the deepest tables in a Word file are read.
	googleWordTableDepth = 16
	// googleWordColumns is the most columns a table in a Word file has.
	googleWordColumns = 63
	// googleSheetRetries is how often a Sheet's or presentation's export is
	// tried again after a 5xx: one Drive can't make fails each time, after
	// minutes.
	googleSheetRetries = 1
	// googleSheetStalled is how long a read spends on Sheets and
	// presentations Drive fails to export before it asks for each one left
	// once, for at most googleSheetHurriedTimeout: the others still get their
	// turn. Past googleSheetGivenUp it asks for no more, so that their exports
	// alone being down leaves the read time for everything else.
	googleSheetStalled        = 10 * time.Minute
	googleSheetGivenUp        = 30 * time.Minute
	googleSheetHurriedTimeout = 20 * time.Second
	// googleSheetColumns is the most columns a sheet can have.
	googleSheetColumns = 16384
)

// googleOfficeTypes are the types of the office stream. The old binary
// formats are listed so that their document says they are not read.
var googleOfficeTypes = map[string]bool{googleSheetType: true, googleExcelType: true, googleWordType: true,
	"application/vnd.ms-excel": false, "application/msword": false}

// googleOfficeStream is every Google Sheet, Excel and Word file in the
// files table that the user may download.
var googleOfficeStream = Stream{Name: "office", Table: "files", Title: "Sheets and Office files", Format: Markdown,
	Description: "Each Google Sheet, Excel (.xlsx) and Word (.docx) file that the connection's user can open and download " +
		"in Drive, as text: every sheet's cells row by row, or the document's paragraphs and table rows, without headers, " +
		"footnotes or images. A file over 10 MiB, a .xls or .doc file, or a damaged or protected one says that its " +
		"content was not read."}

const googleSlidesType = "application/vnd.google-apps.presentation"

// googleTextTypes are the types of the text stream. It is a stream of its
// own so that its files never take the places of Sheets and Office files
// under the syncer's cap, and plain text, whose lines show as they are.
var googleTextTypes = map[string]bool{googleSlidesType: true, "text/plain": true, "text/csv": true,
	"text/xml": true, "application/xml": true}

var googleTextStream = Stream{Name: "text", Table: "files", Title: "Slides and text files", Format: PlainText,
	Description: "Each Google Slides presentation and plain text, CSV or XML file that the connection's user can open and " +
		"download in Drive, as plain text: its name, owner, last modified time and file id, then its text. A CSV or XML " +
		"file is its text as written, not typed rows. A file over 10 MiB or not in UTF-8 says that its content was not read."}

// textText is a Slides or text file's document.
func (e *googleExporter) textText(ctx context.Context, doc googleDoc) ([]byte, error) {
	content, err := e.textContent(ctx, doc)
	if err != nil {
		return nil, err
	}
	return googleFileText(doc.name, doc, content), nil
}

// textContent is the file's text, or a sentence saying why it was not read.
func (e *googleExporter) textContent(ctx context.Context, doc googleDoc) (string, error) {
	if doc.mimeType == googleSlidesType {
		body, err := e.c.exportConverted(ctx, doc.id, "text/plain", e.stalled >= googleSheetStalled)
		if errors.Is(err, errExportTooLarge) {
			return "Content not read: the presentation is over Drive's 10 MB export limit.", nil
		}
		return strings.TrimSpace(googlePlainExport(body)), err
	}
	const tooLarge = "Content not read: the file is over 10 MiB."
	if doc.size > googleOfficeMaxBytes {
		return tooLarge, nil
	}
	// One byte more than is kept: the listed size may be missing or stale.
	body, err := e.c.downloadUpTo(ctx, doc.id, googleOfficeMaxBytes+1)
	if err != nil {
		return "", err
	}
	if len(body) > googleOfficeMaxBytes {
		return tooLarge, nil
	}
	// A NUL is UTF-16 without its byte order mark, or no text at all.
	if !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
		return "Content not read: the file is not UTF-8 text.", nil
	}
	return strings.TrimPrefix(string(body), "\ufeff"), nil
}

// officeText is a Sheet's, Excel or Word file's document.
func (e *googleExporter) officeText(ctx context.Context, doc googleDoc) ([]byte, error) {
	content, skipped, err := e.officeContent(ctx, doc)
	if err != nil {
		return nil, err
	}
	if skipped != "" {
		content = "Content not read: " + skipped + "."
	}
	return googleFileText("# "+doc.name, doc, content), nil
}

// googleFileText is content under title, its file's name, and the file's
// owner, last modified time and id.
func googleFileText(title string, doc googleDoc, content string) []byte {
	var text strings.Builder
	fmt.Fprintf(&text, "%s\n\n", strings.Join(strings.Fields(title), " "))
	if doc.owner != "" {
		fmt.Fprintf(&text, "Owner: %s\n", doc.owner)
	}
	fmt.Fprintf(&text, "Last modified: %s\nFile id: %s\n\n%s\n", doc.modified.UTC().Format("2006-01-02 15:04 UTC"), doc.id, content)
	return []byte(text.String())
}

// officeContent is the file's text, or why it has none.
func (e *googleExporter) officeContent(ctx context.Context, doc googleDoc) (content, skipped string, err error) {
	var body []byte
	switch {
	case doc.mimeType == googleSheetType:
		body, err = e.c.exportConverted(ctx, doc.id, googleExcelType, e.stalled >= googleSheetStalled)
		if errors.Is(err, errExportTooLarge) {
			return "", "the spreadsheet is over Drive's 10 MB export limit", nil
		}
	case !googleOfficeTypes[doc.mimeType]:
		return "", ".xls and .doc files are not supported", nil
	case doc.size > googleOfficeMaxBytes:
		return "", "the file is over 10 MiB", nil
	default:
		body, err = e.c.download(ctx, doc.id)
	}
	if err != nil {
		return "", "", err
	}
	out := &officeOutput{}
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err == nil {
		if doc.mimeType == googleWordType {
			err = wordText(ctx, z, out)
		} else {
			err = sheetText(ctx, z, out)
		}
	}
	switch {
	case ctx.Err() != nil: // the read ended, which says nothing of the file
		return "", "", ctx.Err()
	case errors.Is(err, errOfficeHeld):
		return "", "the file has more sheets, strings or styles than are read", nil
	case errors.Is(err, errOfficeFull):
		out.text.WriteString("\n\nContent cut: the rest is over 10 MiB of text.")
	case errors.Is(err, errOfficeUnpacked):
		out.text.WriteString("\n\nContent cut: the file unpacks to more than 64 MiB.")
	case err != nil:
		return "", "the file is damaged, password protected or not of its type", nil
	}
	return strings.TrimSpace(out.text.String()), "", nil
}

var (
	errOfficeFull = errors.New("google: the file's text is over the limit")
	// errOfficeUnpacked ends a file that unpacks past googleOfficePartMaxBytes.
	errOfficeUnpacked = errors.New("google: the file unpacks to more than is read")
	errOfficeHeld     = errors.New("google: the file's sheets, strings and styles are over the limit")
)

type officeOutput struct{ text strings.Builder }

func (o *officeOutput) write(s string) error {
	if o.text.Len()+len(s) > googleOfficeMaxBytes {
		return errOfficeFull
	}
	o.text.WriteString(s)
	return nil
}

// officeFile is an Excel or Word file being read: its parts and how many more
// bytes of them may be unpacked, counted over all of them.
type officeFile struct {
	ctx  context.Context // ends the reading of a part
	left int64
	kept int
	// names are the file's parts by name in lower case.
	names map[string]*zip.File
}

// keep counts an entry held until the file is read, and its strings.
func (o *officeFile) keep(s ...string) error {
	o.kept += 32
	for _, v := range s {
		o.kept += len(v)
	}
	if o.kept > googleOfficeKeptMaxBytes {
		return errOfficeHeld
	}
	return nil
}

func newOfficeFile(ctx context.Context, z *zip.Reader) *officeFile {
	names := make(map[string]*zip.File, len(z.File))
	for _, f := range z.File {
		names[strings.ToLower(officeSlashes(f.Name))] = f
	}
	return &officeFile{ctx: ctx, left: googleOfficePartMaxBytes, names: names}
}

// officeSlashes is a part's name as Office takes it, with either slash.
func officeSlashes(name string) string { return strings.ReplaceAll(name, `\`, "/") }

// relationships calls each for every relationship of the part name, with the
// part it targets.
func (o *officeFile) relationships(name string, each func(id, kind, target string) error) error {
	dir, base := path.Split(name)
	return o.part(dir+"_rels/"+base+".rels", func(_ *xml.Decoder, token xml.Token) error {
		t, ok := token.(xml.StartElement)
		if !ok || t.Name.Local != "Relationship" {
			return nil
		}
		target := officeSlashes(officeAttr(t, "Target"))
		if !strings.HasPrefix(target, "/") {
			target = "/" + dir + target
		}
		return each(officeAttr(t, "Id"), officeAttr(t, "Type"), strings.TrimPrefix(path.Clean(target), "/"))
	})
}

// main is the part that holds the document, as the file names it: some
// programs write it elsewhere than usual, where Office does.
func (o *officeFile) main(usual string) (string, error) {
	name := usual
	err := o.relationships("", func(_, kind, target string) error {
		if strings.HasSuffix(kind, "/officeDocument") {
			name = target
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return name, err
}

func officeAttr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// part calls each for every token of a part, whose name's case is no matter.
func (o *officeFile) part(name string, each func(*xml.Decoder, xml.Token) error) error {
	entry := o.names[strings.ToLower(name)]
	if entry == nil {
		return fmt.Errorf("google: the file has no part %s: %w", name, fs.ErrNotExist)
	}
	f, err := entry.Open()
	if err != nil {
		return err
	}
	defer f.Close()
	limited := &io.LimitedReader{R: f, N: o.left + 1} // the byte past the limit tells it was passed
	defer func() { o.left = max(0, limited.N-1) }()
	reader := &tokenReader{r: bufio.NewReader(limited)}
	d := xml.NewTokenDecoder(&shallowXML{ctx: o.ctx, d: xml.NewDecoder(reader), r: reader})
	for {
		token, err := d.Token()
		if limited.N <= 0 {
			return errOfficeUnpacked
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := each(d, token); err != nil {
			return err
		}
	}
}

// shallowXML fails elements nested past googleXMLDepth, which the decoder
// would otherwise keep a stack of, and every token once ctx ends.
type shallowXML struct {
	ctx   context.Context
	d     *xml.Decoder
	r     *tokenReader
	depth int
}

// tokenReader fails a tag or text longer than googleXMLTokenBytes: read is
// what the current one took.
type tokenReader struct {
	r    *bufio.Reader
	read int
}

func (t *tokenReader) ReadByte() (byte, error) {
	if t.read++; t.read > googleXMLTokenBytes {
		return 0, errors.New("google: a tag or text in the file is too long")
	}
	return t.r.ReadByte()
}

// Read makes tokenReader an io.Reader; the XML decoder reads by the byte.
func (t *tokenReader) Read(p []byte) (int, error) {
	b, err := t.ReadByte()
	if err != nil || len(p) == 0 {
		return 0, err
	}
	p[0] = b
	return 1, nil
}

func (s *shallowXML) Token() (xml.Token, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	s.r.read = 0
	token, err := s.d.Token()
	switch token.(type) {
	case xml.StartElement:
		if s.depth++; s.depth > googleXMLDepth {
			return nil, errors.New("google: the file's elements are nested too deep")
		}
	case xml.EndElement:
		s.depth--
	}
	return token, err
}

// wordText writes a paragraph a line, and a table row's cells on one line.
func wordText(ctx context.Context, z *zip.Reader, out *officeOutput) error {
	file := newOfficeFile(ctx, z)
	document, err := file.main("word/document.xml")
	if err != nil {
		return err
	}
	var rows [][]string // the cells of the open rows, a nested table's last
	var outer []string  // the text of the open cells around the current one
	var line strings.Builder
	var spans []int // the columns each open cell takes beyond its first
	return file.part(document, func(d *xml.Decoder, token xml.Token) error {
		switch t := token.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				var s string
				if err := d.DecodeElement(&s, &t); err != nil {
					return err
				}
				line.WriteString(s)
			case "Fallback": // an older form of the Choice before it, as a text box's
				return d.Skip()
			case "del", "moveFrom": // what a tracked change took from here
				return d.Skip()
			case "tabs": // a paragraph's tab stops, which are no text
				return d.Skip()
			case "tab", "br", "cr":
				line.WriteByte(' ')
			case "noBreakHyphen": // Word keeps it as an element, not as text
				line.WriteByte('-')
			case "sym": // and a character of a symbol font
				line.WriteString(wordSymbol(officeAttr(t, "font"), officeAttr(t, "char")))
			case "tr":
				if len(rows) > len(outer) {
					return errors.New("google: a table row inside a row")
				}
				rows = append(rows, nil)
			case "tc":
				// Each level keeps a copy of its cells' text.
				if len(outer) >= googleWordTableDepth {
					return errors.New("google: the file's tables are nested too deep")
				}
				outer = append(outer, line.String())
				spans = append(spans, 0)
				line.Reset()
			case "gridSpan":
				for _, a := range t.Attr {
					if n, err := strconv.Atoi(a.Value); err == nil && a.Name.Local == "val" && len(spans) > 0 {
						spans[len(spans)-1] = max(0, min(n, googleWordColumns)-1)
					}
				}
			}
			if line.Len() > googleOfficeMaxBytes {
				return errOfficeFull
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "p":
				if len(outer) > 0 {
					line.WriteByte(' ')
					return nil
				}
				s := line.String()
				line.Reset()
				return out.write(s + "\n")
			case "tc":
				if len(rows) == 0 {
					return errors.New("google: a table cell outside a row")
				}
				row := rows[len(rows)-1]
				if len(row)+1+spans[len(spans)-1] > googleWordColumns {
					return errors.New("google: a table row has too many cells")
				}
				row = append(row, strings.TrimSpace(line.String()))
				size := 0
				for _, cell := range row {
					size += len(cell)
				}
				if size > googleOfficeMaxBytes {
					return errOfficeFull
				}
				rows[len(rows)-1] = append(row, make([]string, spans[len(spans)-1])...)
				spans = spans[:len(spans)-1]
				line.Reset()
				line.WriteString(outer[len(outer)-1])
				outer = outer[:len(outer)-1]
			case "tr":
				cells := rows[len(rows)-1]
				rows[len(rows)-1] = nil
				rows = rows[:len(rows)-1]
				if len(outer) > 0 { // a nested table's row stays in its cell
					line.WriteString("(" + strings.Join(cells, ", ") + ") ")
					if line.Len() > googleOfficeMaxBytes {
						return errOfficeFull
					}
					return nil
				}
				return out.write(strings.Join(cells, " | ") + "\n")
			}
		}
		return nil
	})
}

// symbolFont is what Adobe's Symbol encoding holds from 0x20 on, as
// unicode.org/Public/MAPPINGS/VENDORS/ADOBE/symbol.txt maps it, but ®, © and ™
// for its private ones, and U+FFFD where it has no character.
var symbolFont = []rune(" !∀#∃%&∋()∗+,−./0123456789:;<=>?" +
	"≅ΑΒΧΔΕΦΓΗΙϑΚΛΜΝΟΠΘΡΣΤΥςΩΞΨΖ[∴]⊥_" +
	"\ufffdαβχδεφγηιϕκλµνοπθρστυϖωξψζ{|}∼\ufffd" +
	"\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd" +
	"€ϒ′≤⁄∞ƒ♣♦♥♠↔←↑→↓°±″≥×∝∂•÷≠≡≈…\ufffd\ufffd↵" +
	"ℵℑℜ℘⊗⊕∅∩∪⊃⊇⊄⊂⊆∈∉∠∇®©™∏√⋅¬∧∨⇔⇐⇑⇒⇓" +
	"◊〈®©™∑\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd〉∫⌠\ufffd⌡\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd\ufffd")

// wingdings are the marks, boxes and arrows of the Wingdings fonts, which
// have no encoding of their own in Unicode: the nearest plain character.
var wingdings = map[string]map[rune]string{
	"wingdings": {0x6F: "□", 0xA8: "□", 0xDF: "←", 0xE0: "→", 0xE1: "↑", 0xE2: "↓", 0xE7: "⇐", 0xE8: "⇒",
		0xF3: "⇔", 0xFB: "✗", 0xFC: "✓", 0xFD: "☒", 0xFE: "☑"},
	"wingdings 2": {0x4F: "✗", 0x50: "✓", 0x51: "☒", 0x52: "☑", 0x53: "☒", 0x54: "☒", 0xA3: "□"},
}

// wordSymbol is the text of a w:sym, whose char is the font's code in hex,
// often moved up to U+F000 (ISO/IEC 29500-1, 17.3.3.30). It is empty for a
// font or code not mapped.
func wordSymbol(font, char string) string {
	n, err := strconv.ParseUint(char, 16, 16)
	if err != nil {
		return ""
	}
	code := rune(n)
	if code&0xFF00 == 0xF000 {
		code &= 0xFF
	}
	if font = strings.ToLower(font); font != "symbol" {
		return wingdings[font][code]
	}
	if i := int(code) - 0x20; i >= 0 && i < len(symbolFont) && symbolFont[i] != '\uFFFD' {
		return string(symbolFont[i])
	}
	return ""
}

// officeElement reads the rest of a cell or shared string: its value, and the
// text of its runs without the phonetic ones.
func officeElement(d *xml.Decoder) (value, text string, err error) {
	var v, t strings.Builder
	for depth := 1; depth > 0; {
		token, err := d.Token()
		if err != nil {
			return "", "", err
		}
		switch e := token.(type) {
		case xml.StartElement:
			var into *strings.Builder
			switch e.Name.Local {
			case "v":
				into = &v
			case "t":
				into = &t
			case "rPh":
				if err := d.Skip(); err != nil {
					return "", "", err
				}
				continue
			default:
				depth++
				continue
			}
			var s string
			if err := d.DecodeElement(&s, &e); err != nil {
				return "", "", err
			}
			if into.Len()+len(s) > googleOfficeMaxBytes {
				return "", "", errOfficeFull
			}
			into.WriteString(s)
		case xml.EndElement:
			depth--
		}
	}
	return v.String(), t.String(), nil
}

type officeCell struct {
	Ref, Type   string
	Style       int
	Value, Text string
}

// sheetText writes every sheet under its name, a row a line.
func sheetText(ctx context.Context, z *zip.Reader, out *officeOutput) error {
	file := newOfficeFile(ctx, z)
	workbook, err := file.main("xl/workbook.xml")
	if err != nil {
		return err
	}
	var sheets [][2]string // name, relation id
	epoch := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	targets := map[string]string{}
	stringsPart, stylesPart := path.Join(path.Dir(workbook), "sharedStrings.xml"), path.Join(path.Dir(workbook), "styles.xml")
	var shared []string
	formats := map[int]string{}
	var styles []int               // a cell style's number format
	shows := map[int]officeShows{} // a number format's, once a cell has it
	if err := file.part(workbook, func(_ *xml.Decoder, token xml.Token) error {
		if t, ok := token.(xml.StartElement); ok {
			switch t.Name.Local {
			case "sheet":
				name, id := officeAttr(t, "name"), officeAttr(t, "id")
				sheets = append(sheets, [2]string{name, id})
				return file.keep(name, id)
			case "workbookPr":
				if v := officeAttr(t, "date1904"); v == "1" || v == "true" {
					epoch = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := file.relationships(workbook, func(id, kind, target string) error {
		targets[id] = target
		switch {
		case strings.HasSuffix(kind, "/sharedStrings"):
			stringsPart = target
		case strings.HasSuffix(kind, "/styles"):
			stylesPart = target
		}
		return file.keep(id, target)
	}); err != nil {
		return err
	}
	// A workbook without strings or styles has neither part.
	err = file.part(stringsPart, func(d *xml.Decoder, token xml.Token) error {
		t, ok := token.(xml.StartElement)
		if !ok || t.Name.Local != "si" {
			return nil
		}
		_, text, err := officeElement(d)
		if err != nil {
			return err
		}
		text = officeClean(text)
		shared = append(shared, text)
		return file.keep(text)
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	inCellStyles := false
	err = file.part(stylesPart, func(_ *xml.Decoder, token xml.Token) error {
		switch t := token.(type) {
		case xml.StartElement:
			id, _ := strconv.Atoi(officeAttr(t, "numFmtId"))
			switch t.Name.Local {
			case "numFmt":
				formats[id] = officeAttr(t, "formatCode")
				return file.keep(formats[id])
			case "cellXfs":
				inCellStyles = true
			case "xf":
				if inCellStyles {
					styles = append(styles, id)
					return file.keep()
				}
			}
		case xml.EndElement:
			if t.Name.Local == "cellXfs" {
				inCellStyles = false
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// value is a cell's text, cleaned as officeClean does.
	value := func(c officeCell) string {
		switch c.Type {
		case "s":
			if i, err := strconv.Atoi(c.Value); err == nil && i >= 0 && i < len(shared) {
				return shared[i]
			}
		case "inlineStr":
			return officeClean(c.Text)
		case "b":
			if c.Value == "1" {
				return "TRUE"
			}
			return "FALSE"
		case "", "n":
			n, err := strconv.ParseFloat(c.Value, 64)
			if err != nil || c.Style < 0 || c.Style >= len(styles) || n < 0 || n > 2958465 {
				break
			}
			show, known := shows[styles[c.Style]]
			if !known {
				show = officeShowsOf(styles[c.Style], formats)
				shows[styles[c.Style]] = show
			}
			if show.elapsed {
				s := int64(math.Round(n * 86400))
				return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
			}
			// mm:ss shows neither hours nor days: from a day on, the number says more.
			if !show.date || show.seconds && !show.day && n >= 1 {
				break
			}
			days, part := math.Modf(n)
			early := epoch.Year() == 1899 && days > 0 && days <= 60
			at := epoch.AddDate(0, 0, int(days)).Add(time.Duration(part * float64(24*time.Hour)))
			clock := "15:04"
			if show.fraction {
				at, clock = at.Round(time.Millisecond), "15:04:05.999"
			} else if at = at.Round(time.Second); at.Second() != 0 || show.seconds { // 00:02 for mm:ss would read as seconds
				clock = "15:04:05"
			}
			date := at.Format(time.DateOnly)
			switch {
			case early && days == 60:
				date = "1900-02-29"
			case early:
				date = at.AddDate(0, 0, 1).Format(time.DateOnly)
			}
			switch {
			case !show.day, days == 0 && epoch.Year() == 1899:
				return at.Format(clock)
			case part == 0:
				return date
			}
			return date + " " + at.Format(clock)
		}
		return officeClean(c.Value)
	}
	read := map[string]bool{}
	for _, sheet := range sheets {
		if read[targets[sheet[1]]] {
			continue
		}
		read[targets[sheet[1]]] = true
		if err := out.write("\n## " + sheet[0] + "\n\n"); err != nil {
			return err
		}
		var cells []string
		size := 0 // of the row's text so far, checked before the row is joined
		if err := file.part(targets[sheet[1]], func(d *xml.Decoder, token xml.Token) error {
			switch t := token.(type) {
			case xml.StartElement:
				if t.Name.Local != "c" {
					return nil
				}
				c := officeCell{Ref: officeAttr(t, "r"), Type: officeAttr(t, "t")}
				c.Style, _ = strconv.Atoi(officeAttr(t, "s"))
				var err error
				if c.Value, c.Text, err = officeElement(d); err != nil {
					return err
				}
				column := 0
				for _, r := range c.Ref {
					if r < 'A' || r > 'Z' || column > googleSheetColumns {
						break
					}
					column = column*26 + int(r-'A') + 1
				}
				if i, err := strconv.Atoi(c.Value); c.Type == "s" && c.Value != "" && (err != nil || i < 0 || i >= len(shared)) {
					return errors.New("google: a cell's shared string is missing")
				}
				text := value(c)
				if text == "" && c.Ref != "" { // costs nothing, wherever it is
					return nil
				}
				for len(cells) < min(column, googleSheetColumns)-1 {
					cells = append(cells, "")
				}
				if len(cells) >= googleSheetColumns {
					return errOfficeFull
				}
				if size += len(text) + len(" | "); out.text.Len()+size > googleOfficeMaxBytes {
					return errOfficeFull
				}
				cells = append(cells, text)
			case xml.EndElement:
				if t.Name.Local != "row" {
					return nil
				}
				for len(cells) > 0 && cells[len(cells)-1] == "" {
					cells = cells[:len(cells)-1]
				}
				line := strings.Join(cells, " | ")
				cells, size = cells[:0], 0
				if line != "" {
					return out.write(line + "\n")
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// officeClean is s on one line, a pipe marked so it is no cell's end, built no
// longer than the text limit.
func officeClean(s string) string {
	var b strings.Builder
	for word := range strings.FieldsSeq(s) {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(strings.ReplaceAll(word, "|", `\|`))
		if b.Len() > googleOfficeMaxBytes {
			break
		}
	}
	return b.String()
}

// officeShows is what a number format shows a number as: a duration, a date
// or time, if that has a day, if it is minutes and seconds with no hour, and
// if its seconds have a fraction.
type officeShows struct{ elapsed, date, day, seconds, fraction bool }

func officeShowsOf(id int, formats map[int]string) officeShows {
	letters := officeLetters(formats[id])
	return officeShows{elapsed: officeElapsed(id, formats), date: officeDate(id, formats), day: officeHasDay(id, formats),
		seconds:  id == 45 || id == 47 || strings.Contains(letters, "s") && !strings.Contains(letters, "h"),
		fraction: id == 47 || strings.Contains(letters, "s.0")}
}

// officeHasDay reports a date format that shows a day or a year.
func officeHasDay(id int, formats map[int]string) bool {
	letters := officeLetters(formats[id])
	return id >= 14 && id <= 17 || id == 22 || officeEastAsian(id, formats) && id != 32 && id != 33 ||
		strings.ContainsAny(letters, "dy") ||
		// With no hour or second beside it, an m is a month.
		strings.Contains(letters, "m") && !strings.ContainsAny(letters, "hs")
}

// officeCode is a number format in lower case without its literals: quoted
// text, and the character a \, _ or * takes.
func officeCode(format string) string {
	var b strings.Builder
	quoted, literal := false, false
	for _, r := range strings.ToLower(format) {
		switch {
		case literal:
			literal = false
		case r == '"':
			quoted = !quoted
		case quoted:
		case r == '\\' || r == '_' || r == '*':
			literal = true
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// officeLetters is a number format without its literals and bracketed parts.
func officeLetters(format string) string {
	var b strings.Builder
	bracketed := false
	for _, r := range officeCode(format) {
		switch {
		case r == '[':
			bracketed = true
		case r == ']':
			bracketed = false
		case !bracketed:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// officeElapsedCode is a duration's bracket, and not a colour's as [magenta].
var officeElapsedCode = regexp.MustCompile(`\[(h+|m+|s+)\]`)

// officeElapsed reports a number format that shows a duration, as [h]:mm:ss.
func officeElapsed(id int, formats map[int]string) bool {
	return id == 46 || officeElapsedCode.MatchString(officeCode(formats[id]))
}

// officeDate reports a number format that shows a date or time: a built-in
// one, or a custom one with a day, year, hour, month or minute and second.
func officeDate(id int, formats map[int]string) bool {
	letters := officeLetters(formats[id])
	return id >= 14 && id <= 22 || id >= 45 && id <= 47 || officeEastAsian(id, formats) ||
		strings.ContainsAny(letters, "dyh") ||
		// Beside a digit an m is a unit, as in 0 mm, unless seconds follow, as in mm:ss.0.
		strings.Contains(letters, "m") && (!strings.ContainsAny(letters, "0#?") || strings.Contains(letters, "ss"))
}

// officeEastAsian reports a built-in date or time format whose code depends on
// the language of the Excel showing it, so the file names it by id alone
// (ISO/IEC 29500-1, 18.8.30). 32 and 33 are times in every language listed;
// some others are a time in one and a date in another, and show both.
func officeEastAsian(id int, formats map[int]string) bool {
	_, own := formats[id]
	return !own && (id >= 27 && id <= 36 || id >= 50 && id <= 58)
}
