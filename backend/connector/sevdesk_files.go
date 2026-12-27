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
		file.version, file.path = "1-"+doc, "/Document/"+url.PathEscape(doc)+"/download"
		file.title, day = str("description"), str("voucher_date")
	case sevdeskInvoiceFiles.Name:
		// A draft (100) has no final PDF.
		if str("status") == "100" {
			f.gone(file.id)
			return
		}
		file.version, file.path = "1-"+str("updated_at"), "/Invoice/"+url.PathEscape(file.id)+"/getPdf"
		// Without it sevdesk marks the invoice as sent.
		file.query = url.Values{"download": {"true"}, "preventSendBy": {"true"}}
		file.title, day = str("invoice_number"), str("invoice_date")
	}
	for _, v := range []string{day, str("created_at")} {
		if len(v) >= 10 {
			if at, err := time.Parse(time.DateOnly, v[:10]); err == nil {
				file.at = at
				break
			}
		}
	}
	if file.at.IsZero() {
		return
	}
	f.files = append(f.files, file)
}

// gone notes a row that names no file.
func (f *sevdeskFiles) gone(id string) {
	f.files = append(f.files, sevdeskFile{id: id, version: "none"})
}

// offer fetches and Puts, newest first, each file the stream wants. A file
// sevdesk no longer has, that its row no longer names or that is no PDF within
// the cap is dropped; any other failure keeps the held version. A rejected
// token, a rate limit, the read ending or unanswered downloads in a row fail
// the read.
// missed says a file went unanswered; one sevdesk refuses (403) doesn't count.
func (c *sevdeskClient) offer(ctx context.Context, f *sevdeskFiles, docs DocumentWriter) (missed bool, err error) {
	slices.SortStableFunc(f.files, func(a, b sevdeskFile) int { return b.at.Compare(a.at) })
	failing := 0
	for _, file := range f.files {
		if file.path == "" {
			if _, held := docs.Held(f.stream, file.id); held && docs.Want(f.stream, file.id, file.version) {
				if err := docs.Drop(f.stream, file.id); err != nil {
					return missed, err
				}
			}
			continue
		}
		seen := sha256.Sum256([]byte(c.key + " " + f.stream + " " + file.path + " " + file.version))
		if _, no := c.noPDF.Load(seen); no || !docs.Want(f.stream, file.id, file.version) {
			continue
		}
		status, body, err := c.get(ctx, file.path, file.query)
		if ctx.Err() != nil {
			return missed, ctx.Err()
		}
		var rejected *AuthError
		if errors.As(err, &rejected) || errors.Is(err, errSevdeskLimited) {
			return missed, err
		}
		if err == nil && (status == http.StatusBadRequest || status == http.StatusNotFound) {
			if err := docs.Drop(f.stream, file.id); err != nil {
				return missed, err
			}
			continue
		}
		if err != nil {
			// No answer (no connection, HTTP 5xx). In a row it is an outage only
			// if sevdesk answers nothing else: broken files can follow each other.
			if failing++; failing >= sevdeskFileFailures {
				if _, _, down := c.get(ctx, "/Tools/bookkeepingSystemVersion", nil); down != nil {
					return missed, err
				}
				failing = 0
			}
			missed = true
			continue
		}
		failing = 0
		if status == http.StatusForbidden {
			continue
		}
		if status != http.StatusOK {
			missed = true
			continue
		}
		pdf := body
		if !bytes.HasPrefix(pdf, []byte("%PDF-")) {
			// Vouchers wrap the file in objects; getPdf is documented without.
			var answer struct {
				Content []byte `json:"content"`
				Objects struct {
					Content []byte `json:"content"`
				} `json:"objects"`
			}
			if json.Unmarshal(body, &answer) != nil {
				missed = true
				continue
			}
			pdf = answer.Objects.Content
			if pdf == nil {
				pdf = answer.Content
			}
		}
		if len(pdf) > config.MaxDocumentBytes || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
			c.noPDF.Store(seen, true)
			if err := docs.Drop(f.stream, file.id); err != nil {
				return missed, err
			}
			continue
		}
		if err := docs.Put(ctx, f.stream, Document{ExternalID: file.id, Version: file.version, At: file.at,
			Title: strings.TrimSpace(file.title), Text: pdf}); err != nil {
			return missed, err
		}
	}
	return missed, nil
}
