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
	at                       time.Time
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
		// getPdf can mark an invoice as sent, so it is asked for none without
		// a send date: a status doesn't prove one, as a cancellation is
		// settled unsent. A draft (100) has no final PDF even if sent before.
		sent, err := time.Parse(time.RFC3339, str("send_date"))
		if err != nil || sent.Before(sevdeskEpoch) || str("status") == "100" {
			f.unsent++
			f.gone(file.id)
			return
		}
		file.version, file.path = str("updated_at"), "/Invoice/"+url.PathEscape(file.id)+"/getPdf"
		// Without it sevdesk marks the invoice as sent.
		file.query = url.Values{"download": {"true"}, "preventSendBy": {"true"}}
		file.title, day = str("invoice_number"), str("invoice_date")
	}
	for _, v := range []string{day, str("created_at")} {
		for _, layout := range []string{time.DateOnly, "02.01.2006"} {
			if at, err := time.Parse(layout, v[:min(len(v), len(layout))]); err == nil && file.at.IsZero() && (f.stream != sevdeskVoucherFiles.Name || at.Year() >= 1000) {
				file.at = at
			}
		}
	}
	if file.at.IsZero() {
		return
	}
	// A new title or date is a new version, or the document keeps the old one.
	meta := sha256.Sum256([]byte(file.title + "\x00" + day))
	file.version = fmt.Sprintf("2-%s-%x", file.version, meta[:4])
	f.files = append(f.files, file)
}

// gone notes a row that names no file.
func (f *sevdeskFiles) gone(id string) {
	f.files = append(f.files, sevdeskFile{id: id, version: "none"})
}

// offer visits the newest files first. An unreadable file keeps any held
// copy. Even after downloads stop, Want marks the rest for retention.
func (c *sevdeskClient) offer(ctx context.Context, f *sevdeskFiles, docs DocumentWriter) error {
	slices.SortStableFunc(f.files, func(a, b sevdeskFile) int { return b.at.Compare(a.at) })
	if f.unsent > 0 {
		slog.InfoContext(ctx, "sevdesk invoices without a PDF, as drafts or never sent", "stream", f.stream, "unsent", f.unsent)
	}
	// An invoice may be a draft again by the time a wait is over, so getPdf
	// is asked again only by a sync that read the row again.
	files := *c
	files.once = f.stream == sevdeskInvoiceFiles.Name
	failed, missed, skipped := 0, 0, 0
	defer func() {
		if missed+skipped > 0 {
			slog.WarnContext(ctx, "sevdesk files not downloaded", "stream", f.stream, "failed", missed, "skipped", skipped)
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
		seen := sha256.Sum256([]byte(c.key + " " + f.stream + " " + file.path + " " + file.version))
		if _, no := c.noPDF.Load(seen); no {
			if err := docs.Drop(f.stream, file.id); err != nil {
				return err
			}
			continue
		}
		if failed >= sevdeskFileFailures {
			skipped++
			continue
		}
		status, body, err := files.get(ctx, file.path, file.query)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var rejected *AuthError
		if errors.As(err, &rejected) || errors.Is(err, errSevdeskLimited) {
			return err
		}
		silent := err != nil // no connection or HTTP 5xx
		var pdf []byte
		if err == nil {
			pdf, err = sevdeskPDF(status, body, file.path)
		}
		if err != nil {
			failed++
			missed++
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
