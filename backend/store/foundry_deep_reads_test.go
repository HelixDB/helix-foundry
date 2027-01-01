package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// deepBudget is a month's deep reads: 20 pages at most a read, 1,000 micros
// a page at worst, within cap.
func deepBudget(capMicros model.Cap) model.FoundryDeepReadBudget {
	return model.FoundryDeepReadBudget{Since: time.Now().Add(-time.Hour), CapMicros: capMicros, WorstPageMicros: 1_000, MaxPages: 20}
}

// scannedPDF is a PDF whose standard read found it a scan of pages pages.
func (f foundryFixture) scannedPDF(t *testing.T, tag string, pages int) string {
	t.Helper()
	pdf := f.uploadedAs(t, tag, model.FoundryMediaPDF)
	readPDF(t, f, pdf, model.FoundryFileUnreadable{Pages: pages,
		Error: model.FoundryFileReadError{Code: model.FoundryFileReadUnsupported, Message: model.FoundryScannedPDF}})
	return pdf
}

// deepRead claims the due deep read, which must be of docID, and ends it
// with outcome.
func deepRead(t *testing.T, f foundryFixture, docID string, outcome model.FoundryFileReadOutcome) {
	t.Helper()
	ctx := context.Background()
	claim, err := f.db.ClaimFoundryFileRead(ctx, pdfTypes, id.New(), time.Minute, wake)
	require.NoError(t, err)
	require.NotNil(t, claim, "a deep read is due")
	require.Equal(t, docID, claim.Document.ID)
	require.Equal(t, model.FoundryFileReadDeep, claim.Read.Mode)
	require.NoError(t, f.db.FinishFoundryFileRead(ctx, docID, model.FoundryFileReadDeep, *claim.Read.ClaimToken, outcome, wake))
}

func deepText(docID string, usd int64) model.FoundryPDFRead {
	return model.FoundryPDFRead{ArtifactKey: "ws/x/documents/" + docID + "/read/deep-" + strings.Repeat("b", 64) + ".txt", Pages: 3,
		TextSHA256: strings.Repeat("b", 64), USDMicros: usd}
}

func TestFoundryDeepReads(t *testing.T) {
	ctx := context.Background()
	user := "user-1"

	// A scan keeps its pages on its failed read, and only a scan takes a
	// deep read: a PDF that read, one still read, or a file of another kind
	// is refused.
	t.Run("deep reads only a scan", func(t *testing.T) {
		f := newFoundryFixture(t, "DR1")
		ws := f.ontology.WorkspaceID
		scan := f.scannedPDF(t, "scan", 3)
		d, err := f.db.GetFoundryDocument(ctx, ws, scan)
		require.NoError(t, err)
		assert.True(t, d.Read.Scanned())
		assert.Equal(t, 3, *d.Read.PageCount)

		reading := f.uploadedAs(t, "reading", model.FoundryMediaPDF)
		_, err = f.db.RequestFoundryDeepRead(ctx, ws, reading, user, deepBudget(1<<40))
		assert.ErrorIs(t, err, store.ErrNotScanned, "a PDF still being read")
		readPDF(t, f, reading, pdfRead(reading))
		_, err = f.db.RequestFoundryDeepRead(ctx, ws, reading, user, deepBudget(1<<40))
		assert.ErrorIs(t, err, store.ErrNotScanned, "a PDF that read")
		_, err = f.db.RequestFoundryDeepRead(ctx, ws, f.uploaded(t, "md"), user, deepBudget(1<<40))
		assert.ErrorIs(t, err, store.ErrNotScanned, "Markdown")
		_, err = f.db.RequestFoundryDeepRead(ctx, ws, "no-such-document", user, deepBudget(1<<40))
		assert.ErrorIs(t, err, store.ErrNotFound)
		_, err = f.db.RequestFoundryDeepRead(ctx, "another-workspace", scan, user, deepBudget(1<<40))
		assert.ErrorIs(t, err, store.ErrNotFound)
	})

	// A deep read takes the standard read's place: the document reads as
	// queued, then as the deep read's text, and its spend is kept.
	t.Run("reads a scan with AI", func(t *testing.T) {
		f := newFoundryFixture(t, "DR2")
		ws := f.ontology.WorkspaceID
		scan := f.scannedPDF(t, "scan", 3)
		d, err := f.db.RequestFoundryDeepRead(ctx, ws, scan, user, deepBudget(1<<40))
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFileReadDeep, d.Read.Mode)
		assert.Equal(t, model.FoundryFileReadQueued, d.Read.Status)
		assert.Equal(t, 3, *d.Read.PageCount)
		assert.Equal(t, user, *d.Read.RequestedByUserID)
		assert.Equal(t, model.FoundryFileReadReading, d.ReadState())
		again, err := f.db.RequestFoundryDeepRead(ctx, ws, scan, "user-2", deepBudget(1<<40))
		require.NoError(t, err)
		assert.Equal(t, user, *again.Read.RequestedByUserID, "a second request changes nothing")

		claim, err := f.db.ClaimFoundryFileRead(ctx, pdfTypes, id.New(), time.Minute, wake)
		require.NoError(t, err)
		require.NotNil(t, claim)
		require.NoError(t, f.db.FinishFoundryFileRead(ctx, scan, model.FoundryFileReadDeep, *claim.Read.ClaimToken,
			model.FoundryFileReadRetry{At: time.Now().Add(-time.Second), Message: "rate limited", USDMicros: 400}, wake))
		deepRead(t, f, scan, deepText(scan, 2_600))

		d, err = f.db.GetFoundryDocument(ctx, ws, scan)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFileReadDeep, d.Read.Mode)
		assert.Equal(t, model.FoundryFileReadReady, d.ReadState())
		assert.Equal(t, int64(3_000), d.Read.USDMicros, "both attempts' spend")
		key, ok := d.TextKey()
		assert.True(t, ok)
		assert.Equal(t, deepText(scan, 0).ArtifactKey, key)
		listed, err := f.db.ListFoundryDocumentsByID(ctx, ws, []string{scan})
		require.NoError(t, err)
		require.Len(t, listed, 1)
		assert.Equal(t, model.FoundryFileReadDeep, listed[scan].Read.Mode)
		spend, err := f.db.SumFoundryDeepReadSpend(ctx, ws, deepBudget(1<<40))
		require.NoError(t, err)
		assert.Equal(t, model.FoundryDeepReadSpend{SpentMicros: 3_000}, spend)
		_, err = f.db.RequestFoundryDeepRead(ctx, ws, scan, user, deepBudget(1<<40))
		assert.NoError(t, err, "a read scan is returned as it is")
		none, err := f.db.ClaimFoundryFileRead(ctx, pdfTypes, id.New(), time.Minute, wake)
		require.NoError(t, err)
		assert.Nil(t, none)
	})

	// A request's worst case must fit the month: what was spent and what
	// live reads may still spend count against the cap.
	t.Run("keeps to the month's cap", func(t *testing.T) {
		f := newFoundryFixture(t, "DR3")
		ws := f.ontology.WorkspaceID
		first := f.scannedPDF(t, "first", 3)
		second := f.scannedPDF(t, "second", 4)
		_, err := f.db.RequestFoundryDeepRead(ctx, ws, first, user, deepBudget(6_000))
		require.NoError(t, err)
		spend, err := f.db.SumFoundryDeepReadSpend(ctx, ws, deepBudget(6_000))
		require.NoError(t, err)
		assert.Equal(t, model.FoundryDeepReadSpend{ReservedMicros: 3_000}, spend, "3 pages at worst")
		_, err = f.db.RequestFoundryDeepRead(ctx, ws, second, user, deepBudget(6_000))
		assert.ErrorIs(t, err, store.ErrLimitExceeded, "3,000 held and 4,000 asked of 6,000")
		deepRead(t, f, first, deepText(first, 1_000))
		_, err = f.db.RequestFoundryDeepRead(ctx, ws, second, user, deepBudget(6_000))
		require.NoError(t, err, "1,000 spent and 4,000 asked of 6,000")
		lastMonth := deepBudget(6_000)
		lastMonth.Since = time.Now().Add(time.Hour)
		spend, err = f.db.SumFoundryDeepReadSpend(ctx, ws, lastMonth)
		require.NoError(t, err)
		assert.Zero(t, spend, "a new month counts none of it")
	})

	// A deep read that fails says why in the scan's place, and may be
	// asked again: its spend is kept.
	t.Run("asks again after a failure", func(t *testing.T) {
		f := newFoundryFixture(t, "DR4")
		ws := f.ontology.WorkspaceID
		scan := f.scannedPDF(t, "scan", 2)
		_, err := f.db.RequestFoundryDeepRead(ctx, ws, scan, user, deepBudget(1<<40))
		require.NoError(t, err)
		deepRead(t, f, scan, model.FoundryFileUnreadable{Pages: 2, USDMicros: 700,
			Error: model.FoundryFileReadError{Code: model.FoundryFileReadUnsupported, Message: "Helix's AI found no text on any page"}})
		d, err := f.db.GetFoundryDocument(ctx, ws, scan)
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFileReadDeep, d.Read.Mode)
		assert.Equal(t, model.FoundryFileReadFailed, d.Read.Status)
		assert.False(t, d.Read.Scanned(), "a failed deep read is no scan's standard read")
		d, err = f.db.RequestFoundryDeepRead(ctx, ws, scan, "user-2", deepBudget(1<<40))
		require.NoError(t, err)
		assert.Equal(t, model.FoundryFileReadQueued, d.Read.Status)
		assert.Equal(t, "user-2", *d.Read.RequestedByUserID)
		assert.Equal(t, int64(700), d.Read.USDMicros)
		assert.Nil(t, d.Read.Error)
	})

	// A load recorded the scan failed, for good. Its deep read's text has
	// the load read it again.
	t.Run("has a load read a scan again once it is read", func(t *testing.T) {
		f := newFoundryFixture(t, "DR5")
		ws := f.ontology.WorkspaceID
		pdf := f.uploadedAs(t, "pdf", model.FoundryMediaPDF)
		load := f.load(t, "L1")
		f.loaded(t, "w1")
		readPDF(t, f, pdf, model.FoundryFileUnreadable{Pages: 1,
			Error: model.FoundryFileReadError{Code: model.FoundryFileReadUnsupported, Message: model.FoundryScannedPDF}})
		job, err := f.db.ClaimFoundryGraphJob(ctx, "w1", time.Minute, 100)
		require.NoError(t, err)
		require.NotNil(t, job, "the scan's failure is sent to be recorded")
		require.NoError(t, f.db.RecordFoundryDocumentExtraction(ctx, job.ID, "w1", &model.FoundryDocumentExtraction{
			DocumentID: pdf, Status: model.FoundryExtractionFailed,
			Error: &model.FoundryExtractionError{Code: model.FoundryExtractionUnsupported},
		}, false))
		_, err = f.db.FinishFoundryGraphJob(ctx, job.ID, "w1", model.FoundryGraphJobOutcome{Status: model.FoundryGraphJobSucceeded, Next: next("DR5")})
		require.NoError(t, err)
		require.Nil(t, f.liveJob(t))
		assert.Empty(t, pendingIDs(t, f, load))

		_, err = f.db.RequestFoundryDeepRead(ctx, ws, pdf, user, deepBudget(1<<40))
		require.NoError(t, err)
		assert.Nil(t, f.liveJob(t), "nothing is sent while it is read")
		deepRead(t, f, pdf, deepText(pdf, 100))
		require.NotNil(t, f.liveJob(t), "the deep read's end queued an extract")
		pending := pendingIDs(t, f, load)
		assert.Equal(t, []string{pdf}, pending)
	})
}
