// Package connector reads data sources: one kind per source (Stripe,
// PostgreSQL, Shopify, Notion and so on), each in its own files, named for
// the kind (stripe.go, shopify_*.go). A kind knows how to check a
// credential, list what it can read and read it; it stores nothing. Package
// syncer runs a kind's reads and keeps what they return.
//
// # A kind
//
// Every kind implements Kind (connector.go):
//
//	Prepare   check settings and credential without the network, and return
//	          the settings to store
//	Discover  prove the credential works and list the tables it reads
//	Sync      write every row of one table to a RowWriter
//	Hint      a label for the credential that doesn't reveal it
//
// NewCatalog (connector.go) lists every kind in display order. A new kind is
// added there, and to the plans that include it (package plan, host/ports/plan).
//
// # What a kind may add
//
// A kind says what more it can do by implementing an optional interface. The
// syncer asks for each with a type assertion, so a kind implements only what
// its source supports.
//
// Reading only what changed (changes.go):
//
//	ChangeReader      reads changes since a cursor, where a table can be followed
//	BehindReader      a ChangeReader whose cursor runs one read behind
//	KeylessFollower   a ChangeReader that follows tables with no key
//	NewTableFollower  a ChangeReader that takes in a table new to its cursor (new_tables.go)
//	FullReadSpacer    spaces out full reads of tables that cost too much
//	FullReadResumer   a retry resumes a full read where it stopped
//	WindowReader      reads a range of days of its daily tables again
//	Releaser          gives back what it holds on the source between reads
//	Pushed            its rows are what Helix already holds; nothing is pulled
//	IntervalFloor     must not sync more often than a floor
//
// Documents (documents.go) and permissions (audiences.go):
//
//	DocumentKind      some of its tables carry documents
//	PassKind          its tables and documents come from one read of the source
//	Counter           holds a pass's tables against its source's count (connector.go)
//	ResumablePass     a PassKind that reads its history over several syncs
//	Audienced         reports who the source shares each item with
//	AudiencesStamped  its audiences carry the time they were read
//
// Settings and credentials (connector.go, s3.go):
//
//	Variant           the kind that reads depends on the stored settings
//	Targeted          the settings choose the server the credential goes to
//	SnapshotKind      reads every table of a full read at one snapshot
//	Identifier        says who its credential reads as
//	RoleSetup         customers grant access by trusting Helix's role
//
// # What a kind writes to
//
// Sync is handed a RowWriter and a change read a ChangeWriter. A kind that
// needs more asks the writer for it the same way: RowKeeper, StoredReader,
// PartKeeper, TableFailer, Shortfaller, UnwrittenKeeper, WindowKeeper and
// CoverageWriter (connector.go), VersionedWriter, ColumnWriter,
// FullReadTeller, CoverageChangeWriter, ChangeGapWriter, UnreadKeeper and
// FullReadFloor (changes.go), DocumentWriter (documents.go). The syncer
// implements all of them.
//
// # Shared code
//
// HTTP sources call their provider through saas.go: fetch, fetchWithHeader
// and fetchGet retry rate limits, server errors and dropped connections,
// honour Retry-After and cap a page at 64 MiB; get and postJSON are single
// calls. A kind writes its own retry loop only where its provider's rules
// need one. Database sources share database.go (prepareDatabase and the
// settings every database kind takes).
//
// A read fails with one of the errors the syncer tells apart: invalid (the
// settings are wrong), refused and RefusedError (the source said no),
// rejectedCredential and AuthError (the credential was rejected),
// RateLimitError (try again later) and TableLimitError (one table failed
// alone; the others go on).
package connector
