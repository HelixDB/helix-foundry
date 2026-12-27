package connector

import (
	"bytes"
	"context"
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

// sevdeskFileFailures in a row end a read's downloads; the stream keeps
// what it holds; errors among them (no connection, HTTP 5xx) fail the read.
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
			return
		}
		file.version, file.path = "1-"+doc, "/Document/"+url.PathEscape(doc)+"/download"
		file.title, day = str("description"), str("voucher_date")
	case sevdeskInvoiceFiles.Name:
		// A draft (100) has no final PDF.
		if str("status") == "100" {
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

// offer fetches and Puts, newest first, each file the stream wants. A file
// sevdesk no longer has, or that is no PDF within the cap, is dropped; any
// other failure keeps the held version. A rejected token, a rate limit or the
// read ending fails the read.
func (c *sevdeskClient) offer(ctx context.Context, f *sevdeskFiles, docs DocumentWriter) error {
	slices.SortStableFunc(f.files, func(a, b sevdeskFile) int { return b.at.Compare(a.at) })
	failing := 0
	for _, file := range f.files {
		if !docs.Want(f.stream, file.id, file.version) {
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
		if err == nil && (status == http.StatusBadRequest || status == http.StatusNotFound) {
			if err := docs.Drop(f.stream, file.id); err != nil {
				return err
			}
			continue
		}
		var answer struct {
			Objects struct {
				Content []byte `json:"content"`
			} `json:"objects"`
		}
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &answer) != nil {
			if failing++; failing >= sevdeskFileFailures {
				return err
			}
			continue
		}
		failing = 0
		pdf := answer.Objects.Content
		if len(pdf) > config.MaxDocumentBytes || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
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
	return nil
}
