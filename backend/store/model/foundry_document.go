package model

import (
	"encoding/json"
	"slices"
	"time"
)

// FoundryDocumentStatus is where a document is in its upload. A connector's
// document is only ever uploaded or deleted: its sync writes the bytes
// before the row.
type FoundryDocumentStatus string

const (
	// FoundryDocumentPendingUpload is an upload's row written before the
	// bytes; the browser PUTs them to the presigned URL, then completes the
	// upload.
	FoundryDocumentPendingUpload FoundryDocumentStatus = "pending_upload"
	// FoundryDocumentUploaded has its bytes: an upload's checked against its
	// declared size and checksum, a connector's written by its sync. They
	// never change after; a connector's new text is a new document that
	// replaces it.
	FoundryDocumentUploaded FoundryDocumentStatus = "uploaded"
	// FoundryDocumentDeleted has no original left: deleted by a person, or
	// a connector's document replaced or removed at its source. What it put
	// in the database stays there.
	FoundryDocumentDeleted FoundryDocumentStatus = "deleted"
)

// FoundryMediaType is a document's format, as the browser declares it and the
// presigned PUT signs it as Content-Type. The file extension picks it at
// upload (document.MediaTypeOf) and a rename keeps it. Foundry stores and
// shows every one; how ontologies read it is its ReadKind.
type FoundryMediaType string

const (
	FoundryMediaMarkdown FoundryMediaType = "text/markdown"
	// FoundryMediaMDX is Markdown with JSX and JavaScript expressions. It is
	// read as Markdown once its code is blanked (document.BlankMDX); it is
	// never compiled or run.
	FoundryMediaMDX       FoundryMediaType = "text/mdx"
	FoundryMediaPlainText FoundryMediaType = "text/plain"
	FoundryMediaJSON      FoundryMediaType = "application/json"
	FoundryMediaCSV       FoundryMediaType = "text/csv"
	FoundryMediaTSV       FoundryMediaType = "text/tab-separated-values"
	FoundryMediaJSONL     FoundryMediaType = "application/x-ndjson"
	FoundryMediaParquet   FoundryMediaType = "application/vnd.apache.parquet"
	FoundryMediaPDF       FoundryMediaType = "application/pdf"
	// FoundryMediaVTT is a WebVTT transcript, of a meeting or a call: read
	// as its turns, a line each with its start and speaker
	// (transcript.Text), not as the cues it is stored as.
	FoundryMediaVTT FoundryMediaType = "text/vtt"
)

// FoundryMediaTypes are the types Foundry stores, in a fixed order.
func FoundryMediaTypes() []FoundryMediaType {
	return []FoundryMediaType{
		FoundryMediaMarkdown, FoundryMediaMDX, FoundryMediaPlainText, FoundryMediaJSON, FoundryMediaCSV,
		FoundryMediaTSV, FoundryMediaJSONL, FoundryMediaParquet, FoundryMediaPDF, FoundryMediaVTT,
	}
}

// FoundryMediaTypesRead are the types Foundry stores that ontologies read
// as one of kinds, in FoundryMediaTypes' order.
//
//	FoundryMediaTypesRead(FoundryReadText) // text/markdown, text/mdx, text/plain, text/vtt
func FoundryMediaTypesRead(kinds ...FoundryReadKind) []FoundryMediaType {
	var out []FoundryMediaType
	for _, t := range FoundryMediaTypes() {
		if slices.Contains(kinds, t.ReadKind()) {
			out = append(out, t)
		}
	}
	return out
}

// FoundryReadKind is how ontologies read a type of document.
type FoundryReadKind string

const (
	// FoundryReadText is read as text, by extraction: Markdown, MDX, plain
	// text and WebVTT transcripts.
	FoundryReadText FoundryReadKind = "text"
	// FoundryReadTable loads as a table of its own, through mappings, whose
	// source id is the document's id: CSV, TSV, JSON, JSONL and Parquet. The
	// document worker reads it once (foundry_document_reads); its text is
	// never extracted.
	FoundryReadTable FoundryReadKind = "table"
	// FoundryReadPDF is read as text once the document worker has read its
	// text (foundry_document_reads), and not before: a PDF whose read is
	// still to end waits in its loads, and one whose read failed is
	// recorded unsupported there.
	FoundryReadPDF FoundryReadKind = "pdf"
)

// ReadKind is how ontologies read the type; "" for a type Foundry does not
// store.
func (t FoundryMediaType) ReadKind() FoundryReadKind {
	switch t {
	case FoundryMediaMarkdown, FoundryMediaMDX, FoundryMediaPlainText, FoundryMediaVTT:
		return FoundryReadText
	case FoundryMediaJSON, FoundryMediaCSV, FoundryMediaTSV, FoundryMediaJSONL, FoundryMediaParquet:
		return FoundryReadTable
	case FoundryMediaPDF:
		return FoundryReadPDF
	}
	return ""
}

// Format names the type for people, as in "PDF documents have no text"; ""
// for a type Foundry does not store.
func (t FoundryMediaType) Format() string {
	switch t {
	case FoundryMediaMarkdown:
		return "Markdown"
	case FoundryMediaMDX:
		return "MDX"
	case FoundryMediaPlainText:
		return "Plain text"
	case FoundryMediaJSON:
		return "JSON"
	case FoundryMediaCSV:
		return "CSV"
	case FoundryMediaTSV:
		return "TSV"
	case FoundryMediaJSONL:
		return "JSONL"
	case FoundryMediaParquet:
		return "Parquet"
	case FoundryMediaPDF:
		return "PDF"
	case FoundryMediaVTT:
		return "WebVTT"
	}
	return ""
}

// Binary reports a type whose bytes are not text: Parquet and PDF. The Data
// document page reads those as bytes, never as text.
func (t FoundryMediaType) Binary() bool {
	return t == FoundryMediaParquet || t == FoundryMediaPDF
}

// FoundryGeneralSetName names the set the website makes when a file is
// dropped into a workspace with no set, and each ontology's first set before
// sets belonged to the workspace: the workspace-foundry-documents step
// renames those that collide to their ontology's name.
const FoundryGeneralSetName = "General"

// FoundryDocumentSet is a named group of a workspace's documents, a folder of
// the Data tree. Each document belongs to exactly one set. A version reads
// the sets of its scope (OntologyVersion.DocumentSetIDs), and its extraction
// routes ([extractions.<name>] in its mappings) name the sets whose
// documents fill which types, props and links: a document of its scope whose
// set no route names is stored but read by none.
type FoundryDocumentSet struct {
	ID          string
	WorkspaceID string
	// Name is unique among the workspace's live sets that no connector owns,
	// under the column's collation (case and accents aside). A connector's
	// set is named for its stream, as "Notes": DisplayName says whose.
	Name string
	// Description is what its documents hold, in the user's words or its
	// stream's; the ontology agent reads it. Empty when the user gave none.
	Description string
	// Owner is the connector whose syncs write the set; nil for a set a
	// person made. People can't change a connector's set or its documents.
	Owner           *FoundryDocumentSetOwner
	CreatedByUserID *string
	CreatedAt       time.Time
	// Documents counts its documents that are not deleted, when it was read.
	Documents int
}

// FoundryDocumentSetOwner is the connector and stream a set holds the
// documents of: one set per connector and stream, for as long as the
// connector lives.
type FoundryDocumentSetOwner struct {
	ConnectorID string
	// ConnectorKind and ConnectorName are the connector's kind ("granola",
	// ConnectorKindEvents) and name when the set was read; a kind may give
	// its sets an allowance (FoundrySetAllowance).
	ConnectorKind string
	ConnectorName string
	// Stream is the kind of document the set holds, the kind's own name
	// for it ("notes"); it never changes.
	Stream string
	// OverCap counts documents offered past the limit on the last full
	// read of this stream, 0 once it is turned off. Change reads cannot tell
	// how many still lie beyond it.
	OverCap int64
}

// DisplayName is what the user calls the set: its name, or "<connection> /
// <name>" for a connector's, as a connector's table is called
// (ConnectorPartName), since connections' sets share stream names.
func (s *FoundryDocumentSet) DisplayName() string {
	if s.Owner == nil {
		return s.Name
	}
	return ConnectorPartName(s.Owner.ConnectorName, s.Name)
}

// FoundryDocumentSetUpdate changes a set's name, its description, or both;
// a nil field is left as it is.
type FoundryDocumentSetUpdate struct {
	Name        *string
	Description *string
}

// FoundryDocument is one document of a workspace: one a person uploaded, or
// the text of one row of a connector's table (Source), which the
// connector's syncs write into its set.
type FoundryDocument struct {
	ID          string
	WorkspaceID string
	// SetID is the document set it belongs to. Moving an upload to another
	// set applies from the next load: membership captures the set when it
	// joins. A connector's document never moves.
	SetID     string
	Name      string
	MediaType FoundryMediaType
	SizeBytes int64
	// SHA256 is the lowercase hex digest of its bytes: for an upload, the
	// one the browser declared and S3 checked.
	SHA256 string
	// ClientToken makes creating an upload idempotent per workspace; nil
	// for a connector's document, exactly when Source is not.
	ClientToken *string
	// Source is the row of a connector's table the document is the text
	// of; nil for an upload.
	Source          *FoundryDocumentSource
	Status          FoundryDocumentStatus
	S3Key           string
	CreatedByUserID *string
	CreatedAt       time.Time
	UploadedAt      *time.Time
	DeletedAt       *time.Time
	// Read is its standard read (foundry_document_reads): nil for a text
	// document, and for a table file or a PDF before its upload queued one.
	Read *FoundryFileRead
}

// FoundryDocumentSource is where a connector's document comes from.
type FoundryDocumentSource struct {
	// ExternalID is the key of its row: at most one uploaded document of
	// a set has it.
	ExternalID string
	// Version is the source's version of the row's text; a new one with the
	// same bytes changes the document in place.
	Version string
	// At is the item's own time at the source (a note's creation), which
	// orders the set's documents, newest first.
	At time.Time
	// URL is the item's page at the source, an absolute https URL; nil
	// when it has none.
	URL *string
}

// ConnectorDocument is one entry of a connector set's live index: the
// uploaded document of one row, which a sync keeps while the source's
// version is the same. At is its time at the source (its Source.At), which
// orders a stream's window of newest documents.
type ConnectorDocument struct {
	ID         string
	ExternalID string
	Version    string
	SHA256     string
	At         time.Time
}

// ConnectorDocumentsPublish is what one flush of a connector's sync changes
// in one of its sets, in one transaction.
type ConnectorDocumentsPublish struct {
	WorkspaceID string
	ConnectorID string
	SetID       string
	// Add are new documents of the set, each with its Source, no client
	// token and no uploader, whose bytes are in and whose ids were reserved
	// (a purge row each) within Grace/2.
	Add []*FoundryDocument
	// Update changes documents of the set in place: the same bytes, a new
	// version.
	Update []ConnectorDocumentUpdate
	// Remove are documents of the set replaced or gone at the source.
	Remove []string
	// Expire are documents of the set that left their source's retention
	// window (a Slack app connector's days past its history): removed as
	// Remove's are, but they leave every load of every ontology, whatever
	// its refresh setting. No id is in both Remove and Expire.
	Expire []string
	// Grace is how long the purge sweep leaves a purge row
	// (ListFoundryDocumentPurges' before is now less Grace). A reservation
	// older than Grace/2 is refused, so the sweep never deletes the bytes
	// of a document being published.
	Grace time.Duration
	// Fan reads Add into the ontologies that read the set. A sync's has no
	// requester and may write every database: the trust a refresh has. A
	// stream whose kind has an allowance flushes with Fan.SystemOnly.
	Fan FoundryDocumentFanOut
}

// ConnectorDocumentUpdate is a new version of a connector's document whose
// bytes did not change: its name, version, time and link change in place,
// and nothing is extracted again.
type ConnectorDocumentUpdate struct {
	ID      string
	Name    string
	Version string
	At      time.Time
	URL     *string
}

// FoundryDocumentPurge is a document whose prefix (its original and
// extractions) the sync worker's sweep deletes: a sync's reservation no
// publish claimed, or a connector's document replaced or removed at the
// source.
type FoundryDocumentPurge struct {
	DocumentID  string
	WorkspaceID string
	CreatedAt   time.Time
}

// FoundryDocumentCap is a workspace's document cap: at most Max documents
// that are uploaded or were created since PendingSince waiting for their
// bytes. An older pending upload was abandoned (its URL expired) and no
// longer counts.
type FoundryDocumentCap struct {
	Max          Cap
	PendingSince time.Time
}

// FoundryDocumentReadOutcome is what completing or moving a document did for
// one ontology that reads its set: one whose live job's load, or current
// load, is of a version whose scope holds the set.
type FoundryDocumentReadOutcome string

const (
	// FoundryDocumentReadQueued queued an extract of the document into the
	// ontology's current load.
	FoundryDocumentReadQueued FoundryDocumentReadOutcome = "queued"
	// FoundryDocumentReadOwed left it to the ontology's live job: the job
	// reads it, or its end queues the extract that does.
	FoundryDocumentReadOwed FoundryDocumentReadOutcome = "owed"
	// FoundryDocumentReadNoBudget queued nothing: the workspace has spent
	// its month's budget. The ontology's next load or extract reads it.
	FoundryDocumentReadNoBudget FoundryDocumentReadOutcome = "no_budget"
	// FoundryDocumentReadHeld queued nothing: the current load already holds
	// the document (a move), and keeps what it read until the next load.
	FoundryDocumentReadHeld FoundryDocumentReadOutcome = "held"
	// FoundryDocumentReadSkipped queued and owed nothing: the caller may not
	// write the ontology's database. A later load or extract reads it.
	FoundryDocumentReadSkipped FoundryDocumentReadOutcome = "skipped"
	// FoundryDocumentReadReading queued and owed nothing yet: the document
	// is a PDF whose text is still being read. It has joined the load, and
	// the read's end has the ontology read it, as this would have.
	FoundryDocumentReadReading FoundryDocumentReadOutcome = "reading"
)

// FoundryDocumentRead is the outcome of completing or moving a document for
// one ontology that reads its set.
type FoundryDocumentRead struct {
	OntologyID string
	Outcome    FoundryDocumentReadOutcome
}

// FoundryDocumentFanOut is what completing or moving a document hands every
// ontology that reads its set: the extract each may queue (its requester, an
// id per ontology), the month's budget, and which databases the caller may
// write (by project id). An ontology whose database it may not is skipped.
type FoundryDocumentFanOut struct {
	NewJobID          func() string
	RequestedByUserID *string
	Budget            FoundryGraphBudget
	CanWrite          func(projectID string) bool
	// SystemOnly means the documents are work no person asked for (a sync
	// of a stream whose kind has a FoundrySetAllowance), so their extraction
	// is spent from that allowance: they never join a load a person's job
	// is writing, and that job's end owes their extract instead, which no
	// one requests. It has no requester (RequestedByUserID nil).
	SystemOnly bool
}

// FoundryDocumentFilter narrows an ontology's documents to how its current
// load holds them. The zero value keeps every one.
type FoundryDocumentFilter string

const (
	FoundryDocumentFilterAll FoundryDocumentFilter = ""
	// FoundryDocumentFilterWaiting is an uploaded document the current load
	// has not extracted (no load is current, or it has not got to it yet).
	FoundryDocumentFilterWaiting FoundryDocumentFilter = "waiting"
	// FoundryDocumentFilterExtracted, Duplicate, Failed and OutOfScope are
	// the extraction's status in the current load.
	FoundryDocumentFilterExtracted  FoundryDocumentFilter = "extracted"
	FoundryDocumentFilterDuplicate  FoundryDocumentFilter = "duplicate"
	FoundryDocumentFilterFailed     FoundryDocumentFilter = "failed"
	FoundryDocumentFilterOutOfScope FoundryDocumentFilter = "out_of_scope"
	// FoundryDocumentFilterReview is an extracted document that left reviews.
	FoundryDocumentFilterReview FoundryDocumentFilter = "review"
)

// Valid reports a filter the list knows.
func (f FoundryDocumentFilter) Valid() bool {
	switch f {
	case FoundryDocumentFilterAll, FoundryDocumentFilterWaiting, FoundryDocumentFilterExtracted, FoundryDocumentFilterDuplicate,
		FoundryDocumentFilterFailed, FoundryDocumentFilterOutOfScope, FoundryDocumentFilterReview:
		return true
	}
	return false
}

// FoundryDataLayout is how a workspace's Data tree is arranged: the
// website's JSON object, which the backend stores as it is. Revision counts
// its writes; a workspace that never wrote one has revision 0 and {}.
type FoundryDataLayout struct {
	WorkspaceID     string
	Layout          json.RawMessage
	Revision        int64
	UpdatedByUserID *string
	UpdatedAt       *time.Time
}
