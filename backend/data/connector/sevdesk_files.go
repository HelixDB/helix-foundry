package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
)

// The files of vouchers and invoices, as documents keyed by their row's id.
// sevdesk stores images for some receipts; only PDFs can be documents.
var (
	sevdeskVoucherFiles = Stream{Name: "voucher_files", Table: "vouchers", Title: "Voucher receipts", Format: PDF,
		Description: "The PDF receipt attached to each voucher, under the voucher's id; a receipt that is an image is left out."}
	sevdeskInvoiceFiles = Stream{Name: "invoice_files", Table: "invoices", Title: "Invoice PDFs", Format: PDF,
		Description: "The PDF of each invoice already sent, under the invoice's id, as sevdesk renders it."}
)

// sevdeskFileFailures failed downloads in a row stop requests for the stream.
const sevdeskFileFailures = 5

// Streams are the files, when the settings ask for them.
func (k *sevdeskKind) Streams(src Source) []Stream {
	s, err := sevdeskSettingsOf(src.Settings)
	if err != nil || !s.Files {
		return nil
	}
	var on []Stream
	for _, stream := range []Stream{sevdeskVoucherFiles, sevdeskInvoiceFiles} {
		if s.chosen(stream.Table) {
			on = append(on, stream)
		}
	}
	return on
}

// sevdeskFile is one row's file, not yet asked for.
type sevdeskFile struct {
	id, version, title, path string
	query                    url.Values
	at                       time.Time // zero when the row holds no usable one
}

// sevdeskFiles collects the files that table's rows name.
type sevdeskFiles struct {
	stream string
	files  []sevdeskFile
	unsent int // invoices left out as drafts or never sent
}

func sevdeskFilesOf(table string) *sevdeskFiles {
	for _, s := range []Stream{sevdeskVoucherFiles, sevdeskInvoiceFiles} {
		if s.Table == table {
			return &sevdeskFiles{stream: s.Name}
		}
	}
	return nil
}

func (f *sevdeskFiles) add(row map[string]any) {
	str := func(field string) string {
		if v := row[field]; v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	file := sevdeskFile{id: str("id")}
	var day string
	switch f.stream {
	case sevdeskVoucherFiles.Name:
		doc := str("document_id")
		if doc == "" {
			f.gone(file.id)
			return
		}
		file.version, file.path = doc, "/Document/"+url.PathEscape(doc)+"/download"
		file.title, day = str("description"), str("voucher_date")
	case sevdeskInvoiceFiles.Name:
		if !sevdeskSent(row) {
			f.unsent++
			f.gone(file.id)
			return
		}
		file.version, file.path = str("updated_at"), "/Invoice/"+url.PathEscape(file.id)+"/getPdf"
		// Without it sevdesk marks the invoice as sent.
		file.query = url.Values{"download": {"true"}, "preventSendBy": {"true"}}
		file.title, day = str("invoice_number"), str("invoice_date")
	}
	// The row's own day may be a slip of a hand (0024-05-03, 12024-05-03),
	// and one document of a year outside 1000 to 9999 fails the whole sync.
	// An invoice here always has a send date.
	for _, v := range []string{day, str("created_at"), str("send_date")} {
		if len(v) > 10 && v[10] >= '0' && v[10] <= '9' {
			continue // a year of five digits
		}
		for _, layout := range []string{time.DateOnly, "02.01.2006"} {
			if at, err := time.Parse(layout, v[:min(len(v), len(layout))]); err == nil && file.at.IsZero() && at.Year() >= 1000 {
				file.at = at
			}
		}
	}
	// A new title or date is a new version, or the document keeps the old
	// one. Hashed, as the syncer takes only a short printable version.
	meta := sha256.Sum256([]byte(file.version + "\x00" + file.title + "\x00" + day))
	file.version = fmt.Sprintf("2-%x", meta[:16])
	f.files = append(f.files, file)
}

// sevdeskSent says an invoice's row shows it as sent. getPdf can mark an
// invoice as sent, so it is asked for none without a send date: a status
// doesn't prove one, as a cancellation is settled unsent. A draft (100) has
// no final PDF even if sent before.
func sevdeskSent(row map[string]any) bool {
	sent, err := time.Parse(time.RFC3339, fmt.Sprint(row["send_date"]))
	status, _ := strconv.Atoi(fmt.Sprint(row["status"]))
	return err == nil && !sent.Before(sevdeskEpoch) && status != 100
}

// stillSent reads invoice id again: its row may be minutes old by the time
// its PDF's turn comes.
func (c *sevdeskClient) stillSent(ctx context.Context, id string) (bool, error) {
	invoices, _ := sevdeskTableNamed("invoices")
	path := invoices.path + "/" + url.PathEscape(id)
	status, body, err := c.get(ctx, path, nil)
	if err != nil {
		return false, err
	}
	rows, _, err := sevdeskAnswer(invoices, nil, status, body)
	if err != nil {
		return false, err
	}
	if len(rows) != 1 || fmt.Sprint(rows[0]["id"]) != id {
		return false, fmt.Errorf("sevdesk %s: another answer than the invoice", path)
	}
	if _, err := strconv.Atoi(fmt.Sprint(rows[0]["status"])); err != nil {
		return false, fmt.Errorf("sevdesk %s: no status in its answer", path)
	}
	return sevdeskSent(sevdeskRow(rows[0])), nil
}

// unrepeated is client on a new HTTP/1 connection per request: net/http
// itself sends a GET again when a reused connection drops, or over HTTP/2.
func unrepeated(client *http.Client) *http.Client {
	from := client.Transport
	if from == nil {
		from = http.DefaultTransport
	}
	transport := from.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	if transport.TLSClientConfig != nil {
		transport.TLSClientConfig.NextProtos = nil // a clone still offers h2
	}
	once := *client
	once.Transport = transport
	return &once
}

// gone notes a row that names no file.
func (f *sevdeskFiles) gone(id string) {
	f.files = append(f.files, sevdeskFile{id: id, version: "none"})
}

// offer visits the newest files first. An unreadable file, or one with no
// usable time, is Missed, which keeps any held copy. Even after downloads
// stop, Want marks the rest for retention.
func (c *sevdeskClient) offer(ctx context.Context, f *sevdeskFiles, docs DocumentWriter) error {
	slices.SortStableFunc(f.files, func(a, b sevdeskFile) int { return b.at.Compare(a.at) })
	// An invoice may be a draft again by the time a wait is over, so getPdf
	// is never repeated without reading the invoice again.
	invoices := f.stream == sevdeskInvoiceFiles.Name
	files := *c
	if invoices {
		files.once, files.http = true, unrepeated(c.http)
	}
	failed, missed, skipped, undated := 0, 0, 0, 0
	defer func() {
		if f.unsent > 0 {
			slog.InfoContext(ctx, "sevdesk invoices without a PDF, as drafts or never sent", "stream", f.stream, "unsent", f.unsent)
		}
		if missed+skipped+undated > 0 {
			slog.WarnContext(ctx, "sevdesk files not downloaded", "stream", f.stream, "failed", missed, "skipped", skipped, "undated", undated)
		}
	}()
	for _, file := range f.files {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, has := docs.Held(f.stream, file.id)
		if file.path == "" {
			if has && docs.Want(f.stream, file.id, file.version) {
				if err := docs.Drop(f.stream, file.id); err != nil {
					return err
				}
			}
			continue
		}
		// Want comes first: it counts toward the stream's cap, cached or not.
		if !docs.Want(f.stream, file.id, file.version) {
			continue
		}
		if file.at.IsZero() {
			undated++
			if err := docs.Missed(f.stream, file.id, MissUndated); err != nil {
				return err
			}
			continue
		}
		seen := sha256.Sum256([]byte(c.key + " " + f.stream + " " + file.path + " " + file.version))
		if _, no := c.noPDF.Load(seen); no {
			if err := docs.Drop(f.stream, file.id); err != nil {
				return err
			}
			continue
		}
		if failed >= sevdeskFileFailures {
			skipped++
			if err := docs.Missed(f.stream, file.id, MissSkipped); err != nil {
				return err
			}
			continue
		}
		var (
			status int
			body   []byte
			err    error
		)
		sent := true
		if invoices {
			sent, err = c.stillSent(ctx, file.id)
		}
		if err == nil && sent {
			status, body, err = files.get(ctx, file.path, file.query)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var rejected *AuthError
		if errors.As(err, &rejected) || errors.Is(err, errSevdeskLimited) {
			return err
		}
		if err == nil && !sent {
			f.unsent++
			if err := docs.Drop(f.stream, file.id); err != nil {
				return err
			}
			continue
		}
		silent := err != nil // no connection, HTTP 5xx or an unread invoice
		var pdf []byte
		if err == nil {
			pdf, err = sevdeskPDF(status, body, file.path)
		}
		if err != nil {
			failed++
			missed++
			why := MissRefused
			if errors.Is(err, errSevdeskSilent) {
				why = MissUnanswered
			}
			if err := docs.Missed(f.stream, file.id, why); err != nil {
				return err
			}
			// A broken file alone doesn't establish an outage. Probe a
			// separate endpoint if the last download did not answer.
			if silent && failed == sevdeskFileFailures {
				if _, _, down := c.get(ctx, "/Tools/bookkeepingSystemVersion", nil); down != nil {
					return down
				}
			}
			continue
		}
		failed = 0
		if len(pdf) > config.MaxDocumentBytes || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
			c.noPDF.Store(seen, true)
			if err := docs.Drop(f.stream, file.id); err != nil {
				return err
			}
			continue
		}
		if err := docs.Put(ctx, f.stream, Document{ExternalID: file.id, Version: file.version, At: file.at,
			Title: strings.TrimSpace(file.title), Text: pdf}); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// sevdeskPDF is the file an answer carries.
func sevdeskPDF(status int, body []byte, path string) ([]byte, error) {
	failed := func() error {
		return refused(fmt.Errorf("HTTP %d for %s", status, path), "sevdesk did not answer a file download; Helix will retry")
	}
	if status != http.StatusOK {
		return nil, failed()
	}
	if bytes.HasPrefix(body, []byte("%PDF-")) {
		return body, nil
	}
	// Vouchers wrap the file in objects; getPdf is documented without.
	var answer struct {
		Content []byte `json:"content"`
		Objects struct {
			Content []byte `json:"content"`
		} `json:"objects"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return nil, failed()
	}
	if len(answer.Objects.Content) != 0 {
		return answer.Objects.Content, nil
	}
	if len(answer.Content) == 0 {
		return nil, failed()
	}
	return answer.Content, nil
}
