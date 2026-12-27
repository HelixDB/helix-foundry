package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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
		Description: "The PDF of each invoice that is no draft, under the invoice's id, as sevdesk renders it."}
)

// sevdeskFileFailures unanswered downloads in a row fail the read.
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
		// A draft (100) has no final PDF.
		if str("status") == "100" {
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
			if at, err := time.Parse(layout, v[:min(len(v), len(layout))]); err == nil && file.at.IsZero() {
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

// offer fetches and Puts, newest first, each file the stream wants. A file
// its row no longer names or that is no PDF within the cap is dropped; one
// sevdesk does not answer with a file (no connection, HTTP 4xx or 5xx, an
// unreadable body) keeps what the stream holds and fails the read once per
// version, so the sync is retried, but never blocks it for good. A rejected
// token, a rate limit, the read ending, an outage, or downloads all refused
// with nothing held fail the read every time.
func (c *sevdeskClient) offer(ctx context.Context, f *sevdeskFiles, docs DocumentWriter) error {
	slices.SortStableFunc(f.files, func(a, b sevdeskFile) int { return b.at.Compare(a.at) })
	var missed, last error
	failing, fetched, refusals, held := 0, 0, 0, 0
	for _, file := range f.files {
		_, has := docs.Held(f.stream, file.id)
		if has {
			held++
		}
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
		status, body, err := c.get(ctx, file.path, file.query)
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
			if status == http.StatusBadRequest || status == http.StatusForbidden || status == http.StatusNotFound {
				refusals++
				last = err
			}
			// In a row it is an outage only if sevdesk answers nothing else:
			// broken files can follow each other.
			if !silent {
				failing = 0
			} else if failing++; failing >= sevdeskFileFailures {
				if _, _, down := c.get(ctx, "/Tools/bookkeepingSystemVersion", nil); down != nil {
					return err
				}
				failing = 0
			}
			if _, again := c.failed.LoadOrStore(seen, true); !again {
				missed = err
			}
			continue
		}
		failing = 0
		fetched++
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
	if fetched == 0 && held == 0 && refusals >= sevdeskFileFailures {
		return last
	}
	return missed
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
	if answer.Objects.Content != nil {
		return answer.Objects.Content, nil
	}
	return answer.Content, nil
}
