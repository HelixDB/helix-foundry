package gateway

import "time"

// Route is which of the protocol's requests a call is.
type Route uint8

const (
	// Handshake is GET .../gateway: what Foundry holds.
	Handshake Route = iota + 1
	// Documents is POST .../documents: an upsert.
	Documents
	// Deletes is POST .../documents:delete: tombstones.
	Deletes
	// Audiences is PUT .../audiences: one part of a snapshot.
	Audiences
)

// Kind is the write's name in foundry_gateway_writes.kind; "" for the
// handshake, which writes nothing.
func (r Route) Kind() string {
	switch r {
	case Documents:
		return "documents"
	case Deletes:
		return "delete"
	case Audiences:
		return "audiences"
	}
	return ""
}

// DocumentsAnswer answers an upsert: the seq of its last document written
// (the connection's seq when it wrote none), how many it stored and found
// unchanged, and the live documents the connection holds after it.
type DocumentsAnswer struct {
	Seq       int64 `json:"seq"`
	Stored    int   `json:"stored"`
	Unchanged int   `json:"unchanged"`
	Documents int   `json:"documents"`
	Replayed  bool  `json:"replayed"`
}

// DeleteAnswer answers a delete: its last tombstone's seq, how many ids it
// deleted and how many the connection didn't hold, and the live documents
// left.
type DeleteAnswer struct {
	Seq       int64 `json:"seq"`
	Deleted   int   `json:"deleted"`
	Absent    int   `json:"absent"`
	Documents int   `json:"documents"`
	Replayed  bool  `json:"replayed"`
}

// AudiencesAnswer answers one part of a snapshot: how many of its parts are
// in, and whether this one completed it.
type AudiencesAnswer struct {
	Generation int64 `json:"generation"`
	Received   int   `json:"received"`
	Parts      int   `json:"parts"`
	Complete   bool  `json:"complete"`
	Replayed   bool  `json:"replayed"`
}

// Held is a live document at the version Foundry holds of it.
type Held struct {
	ExternalID string `json:"external_id"`
	Version    string `json:"version"`
}

// SnapshotHeld is the last complete snapshot's generation and when it completed.
type SnapshotHeld struct {
	Generation int64     `json:"generation"`
	ReceivedAt time.Time `json:"received_at"`
}

// LimitsAnswer is what the handshake says of the protocol's limits.
type LimitsAnswer struct {
	MaxDocuments      int `json:"max_documents"`
	MaxBatchDocuments int `json:"max_batch_documents"`
	MaxTextBytes      int `json:"max_text_bytes"`
	MaxBodyBytes      int `json:"max_body_bytes"`
	MaxDeleteIDs      int `json:"max_delete_ids"`
	MaxAudienceParts  int `json:"max_audience_parts"`
	MaxPeople         int `json:"max_people"`
	MaxItems          int `json:"max_items"`
}

// HandshakeAnswer is what Foundry holds of a connection: its last write's
// seq, every live document at the version it holds (written to the set, or
// waiting for a sync), and its last complete snapshot (nil for none).
type HandshakeAnswer struct {
	Seq       int64         `json:"seq"`
	Documents []Held        `json:"documents"`
	Audiences *SnapshotHeld `json:"audiences"`
	Limits    LimitsAnswer  `json:"limits"`
}

// NewLimits is the handshake's limits for a deployment's limits and its
// door's body cap.
func NewLimits(l Limits, maxBodyBytes int) LimitsAnswer {
	return LimitsAnswer{
		MaxDocuments: l.MaxDocuments, MaxBatchDocuments: MaxBatchDocuments, MaxTextBytes: l.MaxTextBytes, MaxBodyBytes: maxBodyBytes,
		MaxDeleteIDs: MaxDeleteIDs, MaxAudienceParts: MaxAudienceParts, MaxPeople: MaxPeople, MaxItems: MaxItems,
	}
}

// Meta is what a stored document carries beside its text: the row of the
// connection's documents table.
type Meta struct {
	Version, Library, Title, URL, Item string
	ModifiedAt                         time.Time
}

// Row is one external id's latest write, as a sync reads it: Stored for a
// live document, nil for a tombstone.
type Row struct {
	Seq        int64
	ExternalID string
	Stored     *Stored
}

// Stored is a live document: its metadata, and its Markdown while it is
// Pending, nil once a sync has published it.
type Stored struct {
	Meta
	Pending []byte
}
