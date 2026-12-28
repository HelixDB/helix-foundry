package config

import (
	"fmt"
	"math"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// DocumentsConfig bounds the documents a workspace uploads. The bytes go
// straight to foundry.sync.data_bucket through a presigned PUT.
type DocumentsConfig struct {
	// MaxBytes caps one text document (Markdown, MDX, plain text),
	// MaxTableBytes one table file and MaxPDFBytes one PDF (MaxBytesFor),
	// checked when it is created and again against the object S3 holds;
	// :content and :bytes return a document whole up to its cap. Extraction
	// reads at most MaxBytes of text. Each is at most MaxDocumentBytes.
	MaxBytes      int64 `koanf:"max_bytes"`
	MaxTableBytes int64 `koanf:"max_table_bytes"`
	MaxPDFBytes   int64 `koanf:"max_pdf_bytes"`
	// MediaTypes are the Content-Types accepted, of those Foundry stores
	// (model.FoundryMediaType); every one by default.
	MediaTypes []model.FoundryMediaType `koanf:"media_types"`
	// MaxPerWorkspace caps a workspace's uploads: those uploaded, and those
	// waiting for their bytes for less than UploadTTL (an older one was
	// abandoned). A connector's documents take no place in it.
	MaxPerWorkspace int `koanf:"max_per_workspace"`
	// MaxPerStream caps the documents a connector keeps of one stream: a
	// full read keeps the newest MaxPerStream at the source, 1 to
	// MaxDocumentsPerStream.
	MaxPerStream int `koanf:"max_per_stream"`
	// UploadTTL is how long a presigned PUT stays valid.
	UploadTTL time.Duration        `koanf:"upload_ttl"`
	Worker    DocumentWorkerConfig `koanf:"worker"`
	DeepRead  DeepReadConfig       `koanf:"deep_read"`
}

// DeepReadConfig drives deep reads: a scanned PDF (its standard read found
// no text) read again, when an owner or admin asks, by the workspace's own
// model from its pages' images (document/read DeepPDFs), in the document
// worker. Off by default.
type DeepReadConfig struct {
	Enabled bool `koanf:"enabled"`
	// MonthlyUSD is a workspace's monthly budget for deep reads, apart from
	// every other task's: a read is queued only while what the month's
	// reads spent, what the live ones hold back and its own worst case fit
	// it.
	MonthlyUSD float64 `koanf:"monthly_usd"`
	// Concurrency is how many pages of one read are read at once.
	Concurrency int `koanf:"concurrency"`
	// MaxPageOutputTokens is the most a page's call may write, and the
	// worst case a page reserves.
	MaxPageOutputTokens int `koanf:"max_page_output_tokens"`
	// Timeout bounds one deep read, in place of worker.timeout.
	Timeout time.Duration `koanf:"timeout"`
}

// MonthlyMicros is MonthlyUSD in millionths of a US dollar.
func (r DeepReadConfig) MonthlyMicros() int64 { return int64(math.Round(r.MonthlyUSD * 1e6)) }

func (r DeepReadConfig) validate() error {
	switch {
	case r.MonthlyUSD < 0 || math.IsNaN(r.MonthlyUSD):
		return fmt.Errorf("foundry.documents.deep_read.monthly_usd must not be negative")
	case r.Concurrency < 1 || r.Concurrency > 16:
		return fmt.Errorf("foundry.documents.deep_read.concurrency must be 1 to 16")
	case r.MaxPageOutputTokens < 256 || r.MaxPageOutputTokens > 16_384:
		return fmt.Errorf("foundry.documents.deep_read.max_page_output_tokens must be 256 to 16384")
	case r.Timeout <= 0:
		return fmt.Errorf("foundry.documents.deep_read.timeout must be positive")
	}
	return nil
}

// MaxBytesFor is the cap on a document of mediaType, by how ontologies read
// it; 0 for a type Foundry does not store.
func (d DocumentsConfig) MaxBytesFor(mediaType model.FoundryMediaType) int64 {
	switch mediaType.ReadKind() {
	case model.FoundryReadText:
		return d.MaxBytes
	case model.FoundryReadTable:
		return d.MaxTableBytes
	case model.FoundryReadPDF:
		return d.MaxPDFBytes
	}
	return 0
}

// DocumentWorkerConfig drives the foundry-document-worker, a second
// task of the foundry-sync-worker role, which reads each table file and PDF
// once, when its upload completes (document/read). It has
// no HTTP listener of its own: the pod's is the sync worker's.
type DocumentWorkerConfig struct {
	PollInterval time.Duration `koanf:"poll_interval"`
	// Lease is how long a claimed read stays the worker's without a
	// renewal; a read whose claims lapse three times in a row fails.
	Lease time.Duration `koanf:"lease"`
	// Timeout bounds one read.
	Timeout time.Duration `koanf:"timeout"`
	// MaxPages is the most pages a PDF may have to be read; a longer one
	// fails as too_large before any page is read.
	MaxPages int `koanf:"max_pages"`
	// RetryBackoff is the least a read waits after a failure that is not the
	// file's, such as storage's; it waits as long as it has existed, up to
	// six hours.
	RetryBackoff time.Duration `koanf:"retry_backoff"`
}

// MaxDocumentBytes bounds each of foundry.documents' caps: the backend returns a
// document whole in one gRPC message to the WFE (GetFoundryDocumentBytes),
// whose client takes at most 4 MiB.
const MaxDocumentBytes = 3 << 20

// MaxDocumentsPerStream bounds foundry.documents.max_per_stream: a load sends
// every document it waits for in one Extract request, about 400 bytes each,
// and a version reads up to 20 sets, so 20 streams at this cap fit the
// agent's 32 MiB message with room to spare. More needs paged extracts.
const MaxDocumentsPerStream = 1000

func (d DocumentsConfig) validate() error {
	if d.MaxPerWorkspace < 1 || d.UploadTTL <= 0 || d.UploadTTL > 7*24*time.Hour {
		return fmt.Errorf("foundry.documents max_per_workspace and upload_ttl (at most 7 days) must be positive")
	}
	if d.MaxPerStream < 1 || d.MaxPerStream > MaxDocumentsPerStream {
		return fmt.Errorf("foundry.documents.max_per_stream is %d; it must be 1 to %d, as one load sends a version's documents in one request",
			d.MaxPerStream, MaxDocumentsPerStream)
	}
	for _, c := range []struct {
		key string
		max int64
	}{{"max_bytes", d.MaxBytes}, {"max_table_bytes", d.MaxTableBytes}, {"max_pdf_bytes", d.MaxPDFBytes}} {
		if c.max <= 0 || c.max > MaxDocumentBytes {
			return fmt.Errorf("foundry.documents.%s is %d; it must be positive, and a document is returned whole in one gRPC message, so at most %d",
				c.key, c.max, MaxDocumentBytes)
		}
	}
	for _, mediaType := range d.MediaTypes {
		if mediaType.Format() == "" {
			return fmt.Errorf("foundry.documents.media_types has %q, which Foundry does not store", mediaType)
		}
	}
	return nil
}
