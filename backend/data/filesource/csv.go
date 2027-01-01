package filesource

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// sniffBytes is how much of a CSV the delimiter is guessed from.
const sniffBytes = 64 << 10

// sniffLines is how many lines the delimiter must count consistently.
const sniffLines = 20

var delimiters = []byte{',', ';', '\t', '|'}

// errNotUTF8 restarts a CSV scan as Windows-1252; it is never returned.
var errNotUTF8 = errors.New("filesource: not UTF-8")

// csvLayout is how one CSV file is read.
type csvLayout struct {
	charset charset
}

// csvRecords streams the records of one CSV text after its header.
type csvRecords struct {
	r      *csv.Reader
	br     *budgetReader
	base   int64
	tsv    bool
	header []string
	// maxRecord caps one line, its line ending included.
	maxRecord int64
	// record counts the records read so far, the header excluded.
	record int64
	// fields is the current record, valid until the next.
	fields []string
}

// newCSVRecords reads the delimiter and header from br.
func newCSVRecords(br *budgetReader, name string, maxRecord, maxColumns int, cut bool) (*csvRecords, error) {
	prefix := make([]byte, sniffBytes)
	n, err := io.ReadFull(br, prefix)
	atEOF := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	if err != nil && !atEOF {
		return nil, err
	}
	prefix = prefix[:n]
	delim, skip := sniffDelimiter(prefix, atEOF, isTSV(name))
	text := io.MultiReader(bytes.NewReader(prefix[skip:]), br)
	if delim == '\t' {
		text = &tsvQuotes{r: bufio.NewReader(text), max: maxRecord, cut: cut}
	}
	r := csv.NewReader(text)
	r.Comma = delim
	r.FieldsPerRecord = -1
	r.ReuseRecord = true
	r.LazyQuotes = true
	c := &csvRecords{r: r, br: br, base: int64(skip), tsv: delim == '\t', maxRecord: int64(maxRecord)}
	header, err := c.read()
	if errors.Is(err, io.EOF) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if len(header) > maxColumns {
		return nil, because(ErrTooManyColumns, "more than %d columns", maxColumns)
	}
	c.header = headerNames(header)
	return c, nil
}

// read reads one line's fields, checking its size and moving the budget's
// record boundary past it.
func (c *csvRecords) read() ([]string, error) {
	start := c.r.InputOffset()
	rec, err := c.r.Read()
	if err != nil {
		if errors.Is(err, io.EOF) && c.br.cause() == nil {
			return nil, io.EOF
		}
		return nil, csvError(err, c.br)
	}
	end := c.r.InputOffset()
	if end-start > c.maxRecord {
		return nil, because(ErrRecordTooLarge, "a line over %s", sizeText(c.maxRecord))
	}
	c.br.mark(c.base + end)
	if c.tsv {
		for i, v := range rec {
			if v != "" && v[0] == hiddenQuote {
				rec[i] = `"` + v[1:]
			}
		}
	}
	return rec, nil
}

// next reads the next record into fields; false is the end of the file.
func (c *csvRecords) next() (bool, error) {
	if c.header == nil {
		return false, nil
	}
	rec, err := c.read()
	if errors.Is(err, io.EOF) {
		return false, nil
	}
	if err != nil {
		return false, recordError(err, c.record+1)
	}
	c.record++
	if len(rec) > len(c.header) {
		line, _ := c.r.FieldPos(0)
		return false, recordError(because(ErrExtraFields, "line %d has %d fields; the header has %d", line, len(rec), len(c.header)), c.record)
	}
	c.fields = rec
	return true, nil
}

// value is the record's field for header column i; a short row's missing
// fields are empty, which reads as null.
func (c *csvRecords) value(i int) string {
	if i < len(c.fields) {
		return c.fields[i]
	}
	return ""
}

// hiddenQuote stands in for a quote that is text. No UTF-8 holds the byte.
const hiddenQuote = 0xff

// tsvQuotes keeps encoding/csv from reading a TSV's stray quote as an opening
// one, which takes the following lines into one value. TSV has no quoting, but
// some writers, Excel among them, quote a value holding a line break or a
// quote: a quote opens a value only if the first lone quote after it ends that
// value. Any other is hidden, byte for byte, so lines and offsets still hold.
type tsvQuotes struct {
	r *bufio.Reader
	// buf is read ahead and starts at a record; out is the checked record.
	buf bytes.Buffer
	out []byte
	err error
	// max is how far into a record a closing quote is looked for.
	max int
	// cut says the text is only a file's start: a value still open at its end
	// runs to it, so that a sample drops the record it is of, whole.
	cut bool
}

func (q *tsvQuotes) Read(p []byte) (int, error) {
	if len(q.out) == 0 {
		if !q.has(0) {
			return 0, q.err
		}
		end := q.line(0)
		if bytes.IndexByte(q.buf.Bytes()[:end], '"') >= 0 {
			for i := 0; ; i++ { // i is the start of a value
				if i < end && q.buf.Bytes()[i] == '"' {
					if j, ok := q.closing(i); ok {
						if i = j; j >= end { // the value holds a line break
							end = q.line(j)
						}
					} else {
						q.buf.Bytes()[i] = hiddenQuote
					}
				}
				tab := bytes.IndexByte(q.buf.Bytes()[i:end], '\t')
				if tab < 0 {
					break
				}
				i += tab
			}
		}
		q.out = q.buf.Next(end)
	}
	n := copy(p, q.out)
	q.out = q.out[n:]
	return n, nil
}

// line returns where the line holding byte i ends.
func (q *tsvQuotes) line(i int) int {
	for ; q.has(i); i = q.buf.Len() {
		if n := bytes.IndexByte(q.buf.Bytes()[i:], '\n'); n >= 0 {
			return i + n + 1
		}
	}
	return q.buf.Len()
}

// has reads until buf holds byte i; finishing the line could pass the record limit.
func (q *tsvQuotes) has(i int) bool {
	for q.err == nil && i >= q.buf.Len() {
		chunk, err := q.r.ReadSlice('\n')
		if !errors.Is(err, bufio.ErrBufferFull) {
			q.err = err
		}
		// A real 0xff must not pass for a hidden quote; 0xfe is as invalid.
		if bytes.IndexByte(chunk, hiddenQuote) >= 0 {
			chunk = bytes.ReplaceAll(chunk, []byte{hiddenQuote}, []byte{0xfe})
		}
		q.buf.Write(chunk)
	}
	return i < q.buf.Len()
}

// closing returns where the value opening at i ends: its closing quote.
func (q *tsvQuotes) closing(i int) (int, bool) {
	for j := i + 1; j < q.max && q.has(j); j++ {
		if q.buf.Bytes()[j] != '"' {
			continue
		}
		q.has(j + 2) // what follows the quote decides
		rest := q.buf.Bytes()[j+1:]
		if len(rest) > 0 && rest[0] == '"' {
			j++
			continue
		}
		return j, len(rest) == 0 || rest[0] == '\t' || rest[0] == '\n' ||
			bytes.HasPrefix(rest, []byte("\r\n")) || string(rest) == "\r"
	}
	return q.buf.Len(), q.cut && q.err != nil
}

func csvError(err error, br *budgetReader) error {
	if c := br.cause(); c != nil {
		return c
	}
	var parse *csv.ParseError
	if errors.As(err, &parse) {
		return &reason{kind: ErrMalformed, msg: fmt.Sprintf("malformed CSV on line %d", parse.Line), cause: err}
	}
	return &reason{kind: ErrMalformed, msg: "malformed CSV", cause: err}
}

// headerNames trims a header: an empty name becomes column_<n> (1-based)
// and a repeated one name_2, name_3.
func headerNames(raw []string) []string {
	names := make([]string, len(raw))
	taken := make(map[string]bool, len(raw))
	for i, n := range raw {
		n = strings.TrimSpace(n)
		if n == "" {
			n = fmt.Sprintf("column_%d", i+1)
		}
		if taken[n] {
			base := n
			for k := 2; taken[n]; k++ {
				n = fmt.Sprintf("%s_%d", base, k)
			}
		}
		taken[n] = true
		names[i] = n
	}
	return names
}

// sniffDelimiter picks the delimiter from a CSV's first bytes. An Excel
// "sep=X" first line names it and is skipped; a .tsv uses tabs; otherwise
// it is the candidate counted most consistently over the first lines, and
// a comma when none is.
func sniffDelimiter(prefix []byte, atEOF, tsv bool) (delim rune, skip int) {
	if d, n, ok := sepLine(prefix); ok {
		return d, n
	}
	if tsv {
		return '\t', 0
	}
	lines := splitLines(prefix, atEOF)
	best, bestScore := rune(','), 0
	for _, d := range delimiters {
		counts := map[int]int{}
		for _, l := range lines {
			if n := countOutsideQuotes(l, d); n > 0 {
				counts[n]++
			}
		}
		score := 0
		for _, c := range counts {
			score = max(score, c)
		}
		if score > bestScore {
			best, bestScore = rune(d), score
		}
	}
	return best, 0
}

// sepLine reads an Excel "sep=X" first line.
func sepLine(prefix []byte) (rune, int, bool) {
	rest, ok := bytes.CutPrefix(prefix, []byte("sep="))
	if !ok {
		return 0, 0, false
	}
	d, size := utf8.DecodeRune(rest)
	if d == utf8.RuneError || d == '"' || d == '\r' || d == '\n' {
		return 0, 0, false
	}
	end := 4 + size
	switch {
	case bytes.HasPrefix(prefix[end:], []byte("\r\n")):
		end += 2
	case bytes.HasPrefix(prefix[end:], []byte("\n")):
		end++
	case end != len(prefix):
		return 0, 0, false
	}
	return d, end, true
}

// splitLines cuts the first sniffLines lines, keeping quoted newlines
// inside their line. An unfinished last line counts only at the end of
// the file.
func splitLines(b []byte, atEOF bool) [][]byte {
	var lines [][]byte
	quoted, start := false, 0
	for i, c := range b {
		switch {
		case c == '"':
			quoted = !quoted
		case c == '\n' && !quoted:
			lines = append(lines, b[start:i])
			start = i + 1
			if len(lines) == sniffLines {
				return lines
			}
		}
	}
	if atEOF && start < len(b) {
		lines = append(lines, b[start:])
	}
	return lines
}

func countOutsideQuotes(line []byte, d byte) int {
	n, quoted := 0, false
	for _, c := range line {
		switch {
		case c == '"':
			quoted = !quoted
		case c == d && !quoted:
			n++
		}
	}
	return n
}

// csvType is the type a CSV text value reads as. Leading zeros and
// integers past int64 keep the text a string, so nothing is lost.
func csvType(v string) Type {
	switch {
	case strings.EqualFold(v, "true"), strings.EqualFold(v, "false"):
		return TypeBoolean
	case isNatural(strings.TrimPrefix(v, "-")): // -?(0|[1-9][0-9]*)
		if _, err := strconv.ParseInt(v, 10, 64); err == nil {
			return TypeInteger
		}
	case isFloatText(v):
		if f, err := strconv.ParseFloat(v, 64); err == nil && !math.IsInf(f, 0) {
			return TypeFloat
		}
	}
	return TypeString
}

// isNatural matches 0|[1-9][0-9]*.
func isNatural(v string) bool { return v != "" && (v[0] != '0' || len(v) == 1) && allDigits(v) }

// isFloatText matches -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?.
func isFloatText(v string) bool {
	v = strings.TrimPrefix(v, "-")
	mant, exp, hasExp := v, "", false
	if i := strings.IndexAny(v, "eE"); i >= 0 {
		mant, exp, hasExp = v[:i], v[i+1:], true
	}
	whole, frac, hasFrac := strings.Cut(mant, ".")
	if !isNatural(whole) || hasFrac && (frac == "" || !allDigits(frac)) {
		return false
	}
	if hasExp {
		if exp != "" && (exp[0] == '+' || exp[0] == '-') {
			exp = exp[1:]
		}
		return exp != "" && allDigits(exp)
	}
	return true
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// appendCSVValue writes a CSV text value as its column's final type: an
// empty field is null, booleans and numbers are JSON literals, anything
// else a string.
func appendCSVValue(dst []byte, v string, t Type) []byte {
	switch {
	case v == "":
		return append(dst, "null"...)
	case t == TypeBoolean && strings.EqualFold(v, "true"):
		return append(dst, "true"...)
	case t == TypeBoolean && strings.EqualFold(v, "false"):
		return append(dst, "false"...)
	case t == TypeInteger || t == TypeFloat:
		if k := csvType(v); k == TypeInteger || k == TypeFloat {
			return append(dst, v...)
		}
	}
	return appendString(dst, v)
}
