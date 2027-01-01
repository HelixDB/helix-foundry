package read

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"sync"
	"testing"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/data/document"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// pageReader answers each page with text(page) at usd a call, after
// failing page fail with err.
type pageReader struct {
	mu     sync.Mutex
	text   func(page int) string
	usd    int64
	fail   int
	err    error
	calls  int
	images [][]byte
}

func (r *pageReader) ReadPage(_ context.Context, image []byte, page, _ int) (string, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.images = append(r.images, image)
	if page == r.fail {
		return "", r.usd, r.err
	}
	return r.text(page), r.usd, nil
}

func deep(s *store, r PageReader, pagesErr error) *DeepPDFs {
	return deepMetered(s, r, pagesErr, &allowancetest.Ledger{})
}

func deepMetered(s *store, r PageReader, pagesErr error, ledger *allowancetest.Ledger) *DeepPDFs {
	return &DeepPDFs{
		Store: s, PDFium: documentPDFium, Meter: ledger.Meter(),
		Limits: DeepLimits{MaxPages: 150, MaxTextBytes: 1 << 20, Concurrency: 2, MaxPageOutput: 4096},
		Pages: func(context.Context, string) (PageModel, error) {
			if pagesErr != nil {
				return PageModel{}, pagesErr
			}
			return PageModel{PageReader: r, Payer: model.AIPayerHelix, WorstPageMicros: 2_000}, nil
		},
	}
}

func TestDeepReadJoinsPagesByFormFeeds(t *testing.T) {
	s := newStore()
	doc := s.upload("scan.pdf", model.FoundryMediaPDF, textPDF("", scanned, scanned, scanned))
	r := &pageReader{text: func(page int) string { return fmt.Sprintf("  Page %d  \r\nline two\n\n\n", page) }, usd: 1_500}
	out, err := deep(s, r, nil).Read(context.Background(), doc)
	if err != nil {
		t.Fatal(err)
	}
	read, ok := out.(model.FoundryPDFRead)
	if !ok {
		t.Fatalf("outcome = %#v, want a PDF read", out)
	}
	if read.Pages != 3 || read.USDMicros != 4_500 || r.calls != 3 {
		t.Fatalf("pages %d, usd %d, calls %d", read.Pages, read.USDMicros, r.calls)
	}
	text := string(s.objects[read.ArtifactKey])
	if want := "  Page 1\nline two\n\f  Page 2\nline two\n\f  Page 3\nline two\n"; text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	if !strings.Contains(read.ArtifactKey, string(model.FoundryFileReadDeep)) ||
		read.ArtifactKey != document.TextKey("ws-1", "doc-1", model.FoundryFileReadDeep, read.TextSHA256) {
		t.Fatalf("key = %s", read.ArtifactKey)
	}
	for i, image := range r.images {
		if !bytes.HasPrefix(image, []byte{0xFF, 0xD8, 0xFF}) {
			t.Fatalf("page %d is not a JPEG", i+1)
		}
	}
}

// What a read cost is recorded page by page, and stays recorded whatever
// became of the read: its document's deletion, a refusal, its time running out.
func TestDeepReadRecordsWhatItSpends(t *testing.T) {
	refused := &llm.Error{Kind: llm.ErrAuth, Err: errors.New("bad key")}
	limited := &llm.Error{Kind: llm.ErrRateLimited, Err: errors.New("slow down")}
	for name, tc := range map[string]struct {
		reader *pageReader
		spent  int64
	}{
		"read":                {&pageReader{text: func(int) string { return "x" }, usd: 1_500}, 4_500},
		"refused for good":    {&pageReader{text: func(int) string { return "x" }, usd: 1_500, fail: 1, err: refused}, 1_500},
		"refused for now":     {&pageReader{text: func(int) string { return "x" }, usd: 1_500, fail: 1, err: limited}, 1_500},
		"nothing on any page": {&pageReader{text: func(int) string { return "" }, usd: 700}, 2_100},
	} {
		t.Run(name, func(t *testing.T) {
			s, ledger := newStore(), &allowancetest.Ledger{}
			p := deepMetered(s, tc.reader, nil, ledger)
			p.Limits.Concurrency = 1
			_, _ = p.Read(context.Background(), s.upload("scan.pdf", model.FoundryMediaPDF, textPDF("", scanned, scanned, scanned)))
			runs := ledger.Runs()
			if len(runs) != 1 {
				t.Fatalf("%d runs recorded", len(runs))
			}
			r := runs[0]
			if r.Work != model.AIWorkDocumentRead || r.SubjectID != "doc-1" || r.WorkspaceID != "ws-1" || r.Payer != model.AIPayerHelix || r.AskMicros != 6_000 {
				t.Fatalf("recorded as %+v", r.AISpend)
			}
			if r.Spent() != tc.spent || !r.Closed {
				t.Fatalf("recorded %v, closed %v, want %d", r.Reports, r.Closed, tc.spent)
			}
		})
	}
}

// A read refused for the allowance calls no model: it fails in its words when
// the AI is used up, and is read again once running work lets go of it.
func TestDeepReadWithoutAllowance(t *testing.T) {
	r := &pageReader{text: func(int) string { return "x" }}
	s, ledger := newStore(), &allowancetest.Ledger{}
	doc := s.upload("scan.pdf", model.FoundryMediaPDF, textPDF("", scanned))
	p := deepMetered(s, r, nil, ledger)

	ledger.Refuse(foundrystore.ErrAIUsedUp)
	out, err := p.Read(context.Background(), doc)
	if err != nil {
		t.Fatal(err)
	}
	bad, ok := out.(model.FoundryFileUnreadable)
	if !ok || !strings.Contains(bad.Error.Message, "This workspace has used its AI for this period") || bad.Pages != 1 || bad.USDMicros != 0 {
		t.Fatalf("outcome = %#v", out)
	}
	ledger.Refuse(foundrystore.ErrAIHeld)
	if _, err := p.Read(context.Background(), doc); err == nil {
		t.Fatal("a held read ended")
	}
	ledger.Refuse(nil)
	ledger.Fail(errors.New("database away"))
	if _, err := p.Read(context.Background(), doc); err == nil {
		t.Fatal("a read with no ledger ended")
	}
	if r.calls != 0 || len(ledger.Runs()) != 0 {
		t.Fatalf("%d model calls, %d runs", r.calls, len(ledger.Runs()))
	}
}

func TestDeepReadKeepsEmptyPages(t *testing.T) {
	s := newStore()
	doc := s.upload("scan.pdf", model.FoundryMediaPDF, textPDF("", scanned, scanned))
	r := &pageReader{text: func(page int) string {
		if page == 1 {
			return "   "
		}
		return "Signed"
	}}
	out, err := deep(s, r, nil).Read(context.Background(), doc)
	if err != nil {
		t.Fatal(err)
	}
	if text := string(s.objects[out.(model.FoundryPDFRead).ArtifactKey]); text != "\fSigned\n" {
		t.Fatalf("text = %q", text)
	}
}

func TestDeepReadFailures(t *testing.T) {
	refused := &llm.Error{Kind: llm.ErrAuth, Err: errors.New("bad key")}
	limited := &llm.Error{Kind: llm.ErrRateLimited, Err: errors.New("slow down")}
	for _, tc := range []struct {
		name     string
		data     []byte
		reader   *pageReader
		pagesErr error
		code     model.FoundryFileReadErrorCode
		message  string
		usd      int64
	}{
		{name: "no model", data: textPDF("", scanned), reader: &pageReader{},
			pagesErr: fmt.Errorf("%w: Cohere takes no images", ErrNoDeepModel),
			code:     model.FoundryFileReadUnsupported, message: "Helix's AI can't read it: no model can read the pages: Cohere takes no images"},
		{name: "refused", data: textPDF("", scanned, scanned), reader: &pageReader{text: func(int) string { return "x" }, fail: 1, err: refused, usd: 100},
			code: model.FoundryFileReadUnsupported, message: "refused to read it (auth)"},
		{name: "no text", data: textPDF("", scanned), reader: &pageReader{text: func(int) string { return "\n " }, usd: 700},
			code: model.FoundryFileReadUnsupported, message: "found no text on any page", usd: 700},
		{name: "too much text", data: textPDF("", scanned), reader: &pageReader{text: func(int) string { return strings.Repeat("a", 2<<20) }},
			code: model.FoundryFileReadTooLarge, message: "more than 1024 KiB"},
		{name: "damaged", data: []byte("%PDF-1.7 not really"), reader: &pageReader{},
			code: model.FoundryFileReadUnsupported, message: "damaged"},
		{name: "encrypted", data: textPDF(encrypted, scanned), reader: &pageReader{},
			code: model.FoundryFileReadUnsupported, message: "encrypted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore()
			doc := s.upload("scan.pdf", model.FoundryMediaPDF, tc.data)
			out, err := deep(s, tc.reader, tc.pagesErr).Read(context.Background(), doc)
			if err != nil {
				t.Fatal(err)
			}
			bad, ok := out.(model.FoundryFileUnreadable)
			if !ok {
				t.Fatalf("outcome = %#v, want unreadable", out)
			}
			if bad.Error.Code != tc.code || !strings.Contains(bad.Error.Message, tc.message) {
				t.Fatalf("error = %+v, want %s containing %q", bad.Error, tc.code, tc.message)
			}
			if tc.usd != 0 && bad.USDMicros != tc.usd {
				t.Fatalf("usd = %d, want %d", bad.USDMicros, tc.usd)
			}
			if s.puts != 0 {
				t.Fatal("stored text for a failed read")
			}
		})
	}
	t.Run("rate limited after spending", func(t *testing.T) {
		s := newStore()
		doc := s.upload("scan.pdf", model.FoundryMediaPDF, textPDF("", scanned))
		_, err := deep(s, &pageReader{fail: 1, err: limited, usd: 250}, nil).Read(context.Background(), doc)
		var spent *SpentError
		if !errors.As(err, &spent) || spent.USDMicros != 250 || !errors.Is(err, limited) {
			t.Fatalf("err = %v, want a spent rate limit", err)
		}
	})
	t.Run("rate limited before spending", func(t *testing.T) {
		s := newStore()
		doc := s.upload("scan.pdf", model.FoundryMediaPDF, textPDF("", scanned))
		_, err := deep(s, &pageReader{fail: 1, err: limited}, nil).Read(context.Background(), doc)
		var spent *SpentError
		if err == nil || errors.As(err, &spent) {
			t.Fatalf("err = %v, want a plain error", err)
		}
	})
	t.Run("too many pages", func(t *testing.T) {
		s := newStore()
		doc := s.upload("scan.pdf", model.FoundryMediaPDF, textPDF("", scanned, scanned, scanned))
		p := deep(s, &pageReader{}, nil)
		p.Limits.MaxPages = 2
		out, err := p.Read(context.Background(), doc)
		if err != nil {
			t.Fatal(err)
		}
		if bad := out.(model.FoundryFileUnreadable); bad.Error.Code != model.FoundryFileReadTooLarge {
			t.Fatalf("error = %+v", bad.Error)
		}
	})
	t.Run("store fails after spending", func(t *testing.T) {
		s := newStore()
		doc := s.upload("scan.pdf", model.FoundryMediaPDF, textPDF("", scanned))
		s.putErr = errors.New("bucket away")
		_, err := deep(s, &pageReader{text: func(int) string { return "x" }, usd: 9}, nil).Read(context.Background(), doc)
		var spent *SpentError
		if !errors.As(err, &spent) || spent.USDMicros != 9 {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("not a PDF", func(t *testing.T) {
		s := newStore()
		doc := s.upload("notes.md", model.FoundryMediaMarkdown, []byte("# hi"))
		if _, err := deep(s, &pageReader{}, nil).Read(context.Background(), doc); err == nil {
			t.Fatal("read a Markdown file")
		}
	})
}

// streamModel is a model whose every call streams chunks.
type streamModel struct {
	chunks []llm.Chunk
	err    error
	req    llm.Request
}

func (m *streamModel) Stream(_ context.Context, req llm.Request) iter.Seq2[llm.Chunk, error] {
	m.req = req
	return func(yield func(llm.Chunk, error) bool) {
		for _, c := range m.chunks {
			if !yield(c, nil) {
				return
			}
		}
		if m.err != nil {
			yield(nil, m.err)
		}
	}
}

func TestModelPagesReadsOnePage(t *testing.T) {
	m := &streamModel{chunks: []llm.Chunk{llm.Text{Text: "first"}, llm.Usage{In: 1000, Out: 200}, llm.Text{Text: "second"}}}
	pages := ModelPages{Model: m, Pricer: llm.Pricer{Input: 3_000, Output: 15_000}, MaxOutput: 4096}
	text, usd, err := pages.ReadPage(context.Background(), []byte{1, 2}, 2, 5)
	if err != nil {
		t.Fatal(err)
	}
	if text != "first\nsecond" || usd != 6_000 {
		t.Fatalf("text %q usd %d", text, usd)
	}
	if m.req.MaxOutput != 4096 || len(m.req.Tools) != 0 {
		t.Fatalf("request = %+v", m.req)
	}
	blocks := m.req.Messages[0].Content
	image, ok := blocks[0].(llm.Image)
	if !ok || image.MediaType != "image/jpeg" || !bytes.Equal(image.Data, []byte{1, 2}) {
		t.Fatalf("first block = %#v", blocks[0])
	}
	if words := blocks[1].(llm.Text).Text; words != "Page 2 of 5. Transcribe it." {
		t.Fatalf("prompt = %q", words)
	}
	m.err = &llm.Error{Kind: llm.ErrUnavailable, Err: errors.New("away")}
	if _, usd, err := pages.ReadPage(context.Background(), nil, 1, 1); err == nil || usd != 6_000 {
		t.Fatalf("usd %d err %v", usd, err)
	}
}
