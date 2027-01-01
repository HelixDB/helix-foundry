// Package foundrydocumentworker reads each Foundry table file and PDF once,
// when its upload completes or a connector's sync publishes it (Google
// Drive's PDFs), so loads and generations read a table file as
// a table of its own and a PDF as its text (foundry_document_reads,
// document/read). It runs as a second task of the
// foundry-sync-worker role, which already reads untrusted files in a pod
// with a scratch volume and room for them. A PDF's read that ends wakes the
// loads waiting for it. A scanned PDF's deep read, which a person asks for,
// is a second read of the same queue, read by the workspace's own model
// (read.DeepPDFs).
package foundrydocumentworker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"go.uber.org/dig"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/data/document/read"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/internal/objectstore"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/server/endpoint"
	"github.com/helixdb/helix-foundry/backend/server/workers/kit"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

const Name = "foundry-document-worker"

// finishWait is how long recording an outcome may take once the read ended,
// even while the worker stops.
const finishWait = 10 * time.Second

// maxRetryBackoff caps how long a read waits after a failure that is not the
// file's: an outage never fails a file, and it is tried again a few times a
// day however long it lasts.
const maxRetryBackoff = 6 * time.Hour

type Deps struct {
	dig.In

	Cfg    *config.Config
	Logger *slog.Logger
	Health endpoint.Health `optional:"true"`
	DB     store.Store     `optional:"true"`
	AWS    aws.Config      `optional:"true"`
	// Objects is the data bucket when the host keeps it elsewhere than S3
	// (an install on Azure); nil, it is the S3 store AWS reaches.
	Objects *objectstore.Store `optional:"true"`
	// Plans tells the AI resolver which hosted workspaces may read on their
	// own provider (deep reads).
	Plans ports.PlanReader `optional:"true"`
}

// readQueue is foundry_document_reads, and the documents they read.
type readQueue interface {
	ClaimFoundryFileRead(ctx context.Context, mediaTypes []model.FoundryMediaType, token string, lease time.Duration,
		wake model.FoundryFileReadWake) (*model.FoundryFileReadClaim, error)
	RenewFoundryFileReadLease(ctx context.Context, documentID string, mode model.FoundryFileReadMode, token string, lease time.Duration) error
	FinishFoundryFileRead(ctx context.Context, documentID string, mode model.FoundryFileReadMode, token string,
		outcome model.FoundryFileReadOutcome, wake model.FoundryFileReadWake) error
	GetFoundryDocument(ctx context.Context, workspaceID, id string) (*model.FoundryDocument, error)
}

// cleaner removes what a read wrote for a document deleted under it.
type cleaner interface {
	DeletePrefix(ctx context.Context, prefix string) error
}

// Task runs due reads one at a time.
type Task struct {
	deps  Deps
	cfg   config.DocumentWorkerConfig
	queue readQueue
	// graphBudget is the month's budget the extracts a PDF's read wakes count
	// against (config.Config.FoundryAt, GraphConfig.MonthBudget).
	graphBudget func(now time.Time) model.FoundryGraphBudget
	// readers read each kind it reads; it claims documents of those kinds
	// only.
	readers map[model.FoundryReadKind]read.Reader
	// deep deep-reads scanned PDFs; nil where deep reads are off.
	deep   read.Reader
	store  cleaner
	now    func() time.Time
	worker kit.Worker
	// tempDir holds each file and its converted rows while it is read.
	tempDir string
	// deepTimeout bounds a deep read, in place of cfg.Timeout.
	deepTimeout time.Duration
}

func New(d Deps) (*Task, error) {
	if d.DB == nil {
		return nil, errors.New("foundry-document-worker: db not configured")
	}
	store := document.On(objectstore.Or(d.Objects, d.AWS), d.Cfg.Foundry.Sync.DataBucket)
	tempDir := os.TempDir()
	cfg := d.Cfg.Foundry.Documents
	pdfium := read.NewPDFium(read.PDFMemoryLimit)
	t := &Task{
		deps: d, cfg: cfg.Worker, queue: d.DB, store: store, now: time.Now, tempDir: tempDir,
		graphBudget: func(now time.Time) model.FoundryGraphBudget { return d.Cfg.FoundryAt(now).Graph.MonthBudget(now) },
		readers: map[model.FoundryReadKind]read.Reader{
			model.FoundryReadTable: &read.Tables{Store: store, TempDir: tempDir, Limits: read.DocumentLimits},
			model.FoundryReadPDF: &read.PDFs{Store: store, PDFium: pdfium,
				Limits: read.PDFLimits{MaxPages: cfg.Worker.MaxPages, MaxTextBytes: cfg.MaxBytes}},
		},
		deepTimeout: cfg.DeepRead.Timeout,
	}
	if cfg.DeepRead.Enabled {
		resolver, err := ai.NewResolver(d.Cfg, d.DB, d.Plans)
		if err != nil {
			return nil, fmt.Errorf("foundry-document-worker: %w", err)
		}
		catalog, err := ai.VendoredCatalog()
		if err != nil {
			return nil, fmt.Errorf("foundry-document-worker: %w", err)
		}
		t.deep = &read.DeepPDFs{Store: store, PDFium: pdfium, Meter: allowance.NewMeter(d.Cfg.Billing, d.DB, resolver.Plans),
			Limits: read.DeepLimits{MaxPages: cfg.Worker.MaxPages, MaxTextBytes: cfg.MaxBytes, Concurrency: cfg.DeepRead.Concurrency,
				MaxPageOutput: cfg.DeepRead.MaxPageOutputTokens},
			Pages: func(ctx context.Context, workspaceID string) (read.PageModel, error) {
				return DeepPages(ctx, resolver, catalog, workspaceID, cfg.DeepRead.MaxPageOutputTokens)
			},
		}
	}
	return t, nil
}

// settingRefusals are the AI resolver's answers that are the workspace's
// setting, not a passing failure: a deep read fails for good saying why.
var settingRefusals = []error{ai.ErrNotConfigured, ai.ErrKeyUnreadable, ai.ErrSettingsUnreadable, ai.ErrNotServed, ai.ErrProRequired}

// DeepPages is the workspace's page model: its extraction model
// (ai.RoleExtract) on its provider, at no effort (llm.NewFor), when that
// provider's wire takes images (llm.TakesImages); read.ErrNoDeepModel says
// why not.
func DeepPages(ctx context.Context, resolver *ai.Resolver, catalog *ai.Catalog, workspaceID string, maxOutput int) (read.PageModel, error) {
	resolved, err := resolver.Resolve(ctx, workspaceID)
	for _, refusal := range settingRefusals {
		if errors.Is(err, refusal) {
			return read.PageModel{}, fmt.Errorf("%w: %v", read.ErrNoDeepModel, err)
		}
	}
	if err != nil {
		return read.PageModel{}, err
	}
	if !llm.TakesImages(resolved.Settings.Provider.Kind()) {
		return read.PageModel{}, fmt.Errorf("%w: the workspace's provider (%s) doesn't read pictures", read.ErrNoDeepModel, resolved.Settings.Provider.Kind())
	}
	binding, err := llm.NewFor(resolved, catalog, ai.RoleExtract)
	if err != nil {
		return read.PageModel{}, fmt.Errorf("%w: %v", read.ErrNoDeepModel, err)
	}
	room := binding.Room(maxOutput)
	return read.PageModel{
		PageReader:      read.ModelPages{Model: binding.Model, Pricer: binding.Pricer, MaxOutput: room},
		Payer:           resolved.Source.Payer(),
		WorstPageMicros: binding.Pricer.Micros(llm.Usage{In: read.PageInputTokens, Out: int64(room)}),
	}, nil
}

func (t *Task) Name() string { return Name }

// Start reads until Stop. It serves no HTTP of its own: the pod's health
// and metrics are the sync worker's listener's.
func (t *Task) Start(ctx context.Context) error {
	t.sweepTemp(ctx)
	return t.worker.Run(ctx, Name, "", t.deps.Health, t.deps.Logger, func(ctx context.Context) error {
		kit.Tick(ctx, t.cfg.PollInterval, t.drain)
		return nil
	})
}

func (t *Task) Stop(ctx context.Context) error { return t.worker.Stop(ctx) }

// sweepTemp removes the files a killed container left behind; the sync
// worker sweeps its own.
func (t *Task) sweepTemp(ctx context.Context) {
	for _, pattern := range []string{"foundry-read-*", "foundry-rows-*"} {
		matches, _ := filepath.Glob(filepath.Join(t.tempDir, pattern)) // the patterns are well formed
		for _, m := range matches {
			if err := os.RemoveAll(m); err != nil {
				log.From(ctx).Warn("remove a leftover read file failed", "path", m, "err", err)
			}
		}
	}
}

// mediaTypes are the types of the kinds it has readers for.
func (t *Task) mediaTypes() []model.FoundryMediaType {
	kinds := make([]model.FoundryReadKind, 0, len(t.readers))
	for kind := range t.readers {
		kinds = append(kinds, kind)
	}
	return model.FoundryMediaTypesRead(kinds...)
}

// wake is what a PDF's read that ends hands the loads waiting for it: an id
// per extract, and this month's budget.
func (t *Task) wake() model.FoundryFileReadWake {
	return model.FoundryFileReadWake{NewJobID: id.New, Budget: t.graphBudget(t.now())}
}

// drain reads due documents until none is left.
func (t *Task) drain(ctx context.Context) {
	types := t.mediaTypes()
	for ctx.Err() == nil {
		claim, err := t.queue.ClaimFoundryFileRead(ctx, types, id.New(), t.cfg.Lease, t.wake())
		if err != nil {
			log.From(ctx).Error("claim foundry document read failed", "err", err)
			return
		}
		if claim == nil {
			return
		}
		t.process(ctx, claim)
	}
}

// process reads one claimed document while renewing its claim, then records
// what it read. Losing the claim cancels the read: another worker holds it.
// Stopping gives the read back as it was. A read past its timeout records
// nothing and leaves its claim to lapse, which counts it as a file that
// kills the worker does: a file that keeps reading too long fails after
// model.MaxFoundryFileReadLapses. A read whose document was deleted under
// it records nothing, and what it wrote is removed: the delete removed the
// document's prefix, perhaps before the write.
func (t *Task) process(ctx context.Context, claim *model.FoundryFileReadClaim) {
	doc, r := claim.Document, claim.Read
	start := t.now()
	format := doc.MediaType.Format()
	timeout := t.cfg.Timeout
	if r.Mode == model.FoundryFileReadDeep {
		format, timeout = "PDF deep", t.deepTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stopRenewing := t.renewLease(runCtx, cancel, r)
	outcome, err := t.read(runCtx, doc, r.Mode)
	stopRenewing()

	var label string
	switch {
	case err == nil:
		label = outcomeLabel(outcome)
	case ctx.Err() != nil:
		outcome, label = model.FoundryFileReadReleased{}, "released"
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		log.From(ctx).Warn("foundry document read timed out; its claim lapses", "document", doc.ID, "workspace", doc.WorkspaceID,
			"format", format, "attempt", r.Attempts, "timeout", timeout)
		reads.WithLabelValues(format, "timed_out").Inc()
		readSeconds.WithLabelValues(format).Observe(t.now().Sub(start).Seconds())
		return
	default:
		// It waits as long as the read has existed, so waits double with no
		// counter: at least retry_backoff, at most maxRetryBackoff.
		wait := min(max(t.now().Sub(r.CreatedAt), t.cfg.RetryBackoff), maxRetryBackoff)
		log.From(ctx).Warn("foundry document read failed; it will be read again", "document", doc.ID, "workspace", doc.WorkspaceID,
			"format", format, "attempt", r.Attempts, "wait", wait, "err", err)
		retry := model.FoundryFileReadRetry{At: t.now().Add(wait), Message: "the file could not be read; Helix will retry"}
		var spent *read.SpentError
		if errors.As(err, &spent) {
			retry.USDMicros = spent.USDMicros
		}
		outcome, label = retry, "retried"
	}
	finishCtx, cancelFinish := context.WithTimeout(context.WithoutCancel(ctx), finishWait)
	defer cancelFinish()
	err = t.queue.FinishFoundryFileRead(finishCtx, doc.ID, r.Mode, *r.ClaimToken, outcome, t.wake())
	if errors.Is(err, store.ErrNotFound) {
		label = "lost"
		t.clean(finishCtx, doc)
	} else if err != nil {
		log.From(ctx).Warn("record foundry document read failed; its claim lapses and it is read again", "document", doc.ID, "err", err)
		label = "unrecorded"
	}
	reads.WithLabelValues(format, label).Inc()
	readSeconds.WithLabelValues(format).Observe(t.now().Sub(start).Seconds())
	switch o := outcome.(type) {
	case model.FoundryTableRead:
		if label == "read" {
			readRows.WithLabelValues(format).Add(float64(o.Rows))
		}
	case model.FoundryPDFRead:
		if label == "read" {
			readPages.Add(float64(o.Pages))
		}
	}
	if spent := spentOf(outcome); spent > 0 && label != "lost" && label != "unrecorded" {
		deepReadUSD.Add(float64(spent) / 1e6)
	}
}

// read runs the reader of doc's kind, or of a deep read. A deep read
// claimed where deep reads are off (switched off after it was asked for)
// fails for good, saying so.
func (t *Task) read(ctx context.Context, doc *model.FoundryDocument, mode model.FoundryFileReadMode) (model.FoundryFileReadOutcome, error) {
	if mode == model.FoundryFileReadDeep {
		if t.deep == nil {
			return model.FoundryFileUnreadable{Error: model.FoundryFileReadError{Code: model.FoundryFileReadUnsupported,
				Message: "reading with AI is off here; it was turned off after this read was asked for"}}, nil
		}
		return t.deep.Read(ctx, doc)
	}
	reader, ok := t.readers[doc.MediaType.ReadKind()]
	if !ok {
		return nil, errors.New("foundry-document-worker: no reader for " + string(doc.MediaType))
	}
	return reader.Read(ctx, doc)
}

// clean removes what a read wrote when its document is gone; a claim lost
// to another worker leaves it, since that worker's read is the same.
func (t *Task) clean(ctx context.Context, doc *model.FoundryDocument) {
	now, err := t.queue.GetFoundryDocument(ctx, doc.WorkspaceID, doc.ID)
	if err == nil && now.Status != model.FoundryDocumentDeleted {
		return
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		log.From(ctx).Warn("read a document after its read was lost failed", "document", doc.ID, "err", err)
		return
	}
	if err := t.store.DeletePrefix(ctx, document.ReadPrefix(doc.WorkspaceID, doc.ID)); err != nil {
		log.From(ctx).Warn("remove a deleted document's read failed", "document", doc.ID, "err", err)
	}
}

func (t *Task) renewLease(ctx context.Context, cancel context.CancelFunc, r *model.FoundryFileRead) (stop func()) {
	held := kit.Lease{
		Every: t.cfg.Lease / 3, Gone: store.ErrNotFound,
		Renew: func(ctx context.Context) error {
			return t.queue.RenewFoundryFileReadLease(ctx, r.DocumentID, r.Mode, *r.ClaimToken, t.cfg.Lease)
		},
		Lost: "foundry document read claim lost", Failed: "renew foundry document read claim failed", Attrs: []any{"document", r.DocumentID},
	}.Hold(ctx, cancel)
	return func() { held() }
}

// outcomeLabel names what a read gave, for metrics.
func outcomeLabel(outcome model.FoundryFileReadOutcome) string {
	switch o := outcome.(type) {
	case model.FoundryTableRead, model.FoundryPDFRead:
		return "read"
	case model.FoundryFileUnreadable:
		return string(o.Error.Code)
	case model.FoundryFileReadRetry:
		return "retried"
	case model.FoundryFileReadReleased:
		return "released"
	}
	return "unknown"
}

// spentOf is what a deep read's attempt spent, as its outcome records it.
func spentOf(outcome model.FoundryFileReadOutcome) int64 {
	switch o := outcome.(type) {
	case model.FoundryPDFRead:
		return o.USDMicros
	case model.FoundryFileUnreadable:
		return o.USDMicros
	case model.FoundryFileReadRetry:
		return o.USDMicros
	}
	return 0
}
