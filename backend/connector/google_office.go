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

// officeText is a Sheet's, Excel or Word file's document.
func (e *googleExporter) officeText(ctx context.Context, doc googleDoc) ([]byte, error) {
	content, skipped, err := e.officeContent(ctx, doc)
	if err != nil {
		return nil, err
	}
	if skipped != "" {
		content = "Content not read: " + skipped + "."
	}
	var text strings.Builder
	fmt.Fprintf(&text, "# %s\n\n", strings.Join(strings.Fields(doc.name), " "))
	if doc.owner != "" {
		fmt.Fprintf(&text, "Owner: %s\n", doc.owner)
	}
	fmt.Fprintf(&text, "Last modified: %s\nFile id: %s\n\n%s\n", doc.modified.UTC().Format("2006-01-02 15:04 UTC"), doc.id, content)
	return []byte(text.String()), nil
}

// officeContent is the file's text, or why it has none.
func (e *googleExporter) officeContent(ctx context.Context, doc googleDoc) (content, skipped string, err error) {
	var body []byte
	switch {
	case doc.mimeType == googleSheetType:
		body, err = e.c.exportSheet(ctx, doc.id)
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
			err = wordText(z, out)
		} else {
			err = sheetText(z, out)
		}
	}
	switch {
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
	z    *zip.Reader
	left int64
	kept int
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

func newOfficeFile(z *zip.Reader) *officeFile {
	return &officeFile{z: z, left: googleOfficePartMaxBytes}
}

// part calls each for every token of a part.
func (o *officeFile) part(name string, each func(*xml.Decoder, xml.Token) error) error {
	f, err := o.z.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	limited := &io.LimitedReader{R: f, N: o.left + 1} // the byte past the limit tells it was passed
	defer func() { o.left = max(0, limited.N-1) }()
	reader := &tokenReader{r: bufio.NewReader(limited)}
	d := xml.NewTokenDecoder(&shallowXML{d: xml.NewDecoder(reader), r: reader})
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
// would otherwise keep a stack of.
type shallowXML struct {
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
func wordText(z *zip.Reader, out *officeOutput) error {
	var rows [][]string // the cells of the open rows, a nested table's last
	var outer []string  // the text of the open cells around the current one
	var line strings.Builder
	var spans []int // the columns each open cell takes beyond its first
	return newOfficeFile(z).part("word/document.xml", func(d *xml.Decoder, token xml.Token) error {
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
			case "tabs": // a paragraph's tab stops, which are no text
				return d.Skip()
			case "tab", "br":
				line.WriteByte(' ')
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
func sheetText(z *zip.Reader, out *officeOutput) error {
	var sheets [][2]string // name, relation id
	epoch := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	targets := map[string]string{}
	stringsPart, stylesPart := "xl/sharedStrings.xml", "xl/styles.xml"
	var shared []string
	formats := map[int]string{}
	var styles []int // a cell style's number format
	file := newOfficeFile(z)
	attr := func(t xml.StartElement, name string) string {
		for _, a := range t.Attr {
			if a.Name.Local == name {
				return a.Value
			}
		}
		return ""
	}
	if err := file.part("xl/workbook.xml", func(_ *xml.Decoder, token xml.Token) error {
		if t, ok := token.(xml.StartElement); ok {
			switch t.Name.Local {
			case "sheet":
				name, id := attr(t, "name"), attr(t, "id")
				sheets = append(sheets, [2]string{name, id})
				return file.keep(name, id)
			case "workbookPr":
				if v := attr(t, "date1904"); v == "1" || v == "true" {
					epoch = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := file.part("xl/_rels/workbook.xml.rels", func(_ *xml.Decoder, token xml.Token) error {
		if t, ok := token.(xml.StartElement); ok && t.Name.Local == "Relationship" {
			target := attr(t, "Target")
			if !strings.HasPrefix(target, "/") {
				target = path.Join("xl", target)
			}
			id, target := attr(t, "Id"), strings.TrimPrefix(target, "/")
			targets[id] = target
			switch kind := attr(t, "Type"); {
			case strings.HasSuffix(kind, "/sharedStrings"):
				stringsPart = target
			case strings.HasSuffix(kind, "/styles"):
				stylesPart = target
			}
			return file.keep(id, target)
		}
		return nil
	}); err != nil {
		return err
	}
	// A workbook without strings or styles has neither part.
	err := file.part(stringsPart, func(d *xml.Decoder, token xml.Token) error {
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
			id, _ := strconv.Atoi(attr(t, "numFmtId"))
			switch t.Name.Local {
			case "numFmt":
				formats[id] = attr(t, "formatCode")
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
			if officeElapsed(styles[c.Style], formats) {
				s := int64(math.Round(n * 86400))
				return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
			}
			if !officeDate(styles[c.Style], formats) {
				break
			}
			days, part := math.Modf(n)
			early := epoch.Year() == 1899 && days > 0 && days <= 60
			at := epoch.AddDate(0, 0, int(days)).Add(time.Duration(part * float64(24*time.Hour))).Round(time.Second)
			clock := "15:04"
			if at.Second() != 0 {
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
			case !officeHasDay(styles[c.Style], formats), days == 0 && epoch.Year() == 1899:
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
				c := officeCell{Ref: attr(t, "r"), Type: attr(t, "t")}
				c.Style, _ = strconv.Atoi(attr(t, "s"))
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

// officeHasDay reports a date format that shows a day or a year.
func officeHasDay(id int, formats map[int]string) bool {
	return id >= 14 && id <= 17 || id == 22 || strings.ContainsAny(officeLetters(formats[id]), "dy")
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
// one, or a custom one with a day, year or hour.
func officeDate(id int, formats map[int]string) bool {
	return id >= 14 && id <= 22 || id >= 45 && id <= 47 || strings.ContainsAny(officeLetters(formats[id]), "dyh")
}
