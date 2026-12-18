// Package tape records model calls and replays them: a JSONL file of every
// call's request key and the chunks it streamed, so a replay yields the
// identical stream without a model.
//
// A call's key is the sha256 of canonical JSON of {model, rep, n, request}:
// the model's id (models.Bound.ID), the rep it ran in (each rep is its own
// sample), how many identical requests this session made before it (a
// production retry that sends the same request again gets the next
// recording, not the first), and the request (Canonical). A call takes its
// number once answered whole, so a retry of a failed attempt is the same
// call; a case's calls must be made one after another for replay to find
// them.
package tape

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"sync"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

// Sources are this package's files, hashed into every run's harness_sha.
//
//go:embed *.go
var Sources embed.FS

// Mode is how a tape is used: a closed set, no zero value.
type Mode uint8

const (
	// Replay answers only from the tape; a call it lacks is NotRecorded.
	Replay Mode = iota + 1
	// Record answers from the tape where it can, else calls the live model
	// and appends what it streamed.
	Record
)

// NotRecorded is a replayed call the tape has no recording of.
type NotRecorded struct {
	Key   string
	Model string
	Rep   int
	N     int
}

func (e *NotRecorded) Error() string {
	return fmt.Sprintf("tape: no recording of %s (model %s, rep %d, call %d of this request): record it first", e.Key, e.Model, e.Rep, e.N)
}

// entry is one line of a tape.
type entry struct {
	V       int             `json:"v"`
	Key     string          `json:"key"`
	Model   string          `json:"model"`
	Rep     int             `json:"rep"`
	N       int             `json:"n"`
	Request json.RawMessage `json:"request"`
	Chunks  []Chunk         `json:"chunks"`
}

// Tape is an open tape file, safe for concurrent sessions in one process.
type Tape struct {
	mode Mode
	mu   sync.Mutex
	f    *os.File // nil in Replay
	recs map[string][]Chunk
	// skipped are lines Open couldn't read.
	skipped int
}

// Open reads the tape at path. Replay needs the file; Record creates it (and
// its directory) if missing. A line that doesn't read (one a crash cut
// short, which Record ends so the next entry starts on a line of its own)
// is skipped, and counted: it loses a recording, never answers wrongly.
func Open(path string, mode Mode) (*Tape, error) {
	if mode != Replay && mode != Record {
		return nil, fmt.Errorf("tape: unknown mode %d", mode)
	}
	t := &Tape{mode: mode, recs: map[string][]Chunk{}}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist) && mode == Record:
	case err != nil:
		return nil, fmt.Errorf("tape: %w", err)
	}
	torn := len(raw) > 0 && raw[len(raw)-1] != '\n'
	for line := range bytes.SplitSeq(raw, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e entry
		if err := json.Unmarshal(line, &e); err != nil || e.Key == "" {
			t.skipped++
			continue
		}
		if _, ok := t.recs[e.Key]; !ok {
			t.recs[e.Key] = e.Chunks
		}
	}
	if mode == Replay {
		return t, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("tape: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("tape: %w", err)
	}
	if torn {
		if _, err := f.Write([]byte("\n")); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("tape: %w", err)
		}
	}
	t.f = f
	return t, nil
}

// Mode is how t was opened.
func (t *Tape) Mode() Mode { return t.mode }

// Len is how many recordings t holds.
func (t *Tape) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.recs)
}

// Skipped is how many lines Open couldn't read.
func (t *Tape) Skipped() int { return t.skipped }

// Close closes the file a Record tape appends to.
func (t *Tape) Close() error {
	if t.f == nil {
		return nil
	}
	return t.f.Close()
}

// Key is the key of the n-th (from 0) call of r in rep by model.
func Key(model string, rep, n int, r llm.Request) (string, error) {
	req, err := Canonical(r)
	if err != nil {
		return "", err
	}
	return key(model, rep, n, req)
}

func key(model string, rep, n int, req json.RawMessage) (string, error) {
	raw, err := json.Marshal(struct {
		Model   string          `json:"model"`
		Rep     int             `json:"rep"`
		N       int             `json:"n"`
		Request json.RawMessage `json:"request"`
	}{model, rep, n, req})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// Session is a model that answers through t for one case's rep: model is
// the bound model's id, inner the live model a Record tape calls on a miss
// (unused, and may be nil, in Replay).
func (t *Tape) Session(inner llm.Model, model string, rep int) llm.Model {
	if t.mode == Record && inner == nil {
		panic("tape: a Record session needs a live model")
	}
	return &session{t: t, inner: inner, model: model, rep: rep, seen: map[string]int{}}
}

type session struct {
	t     *Tape
	inner llm.Model
	model string
	rep   int
	mu    sync.Mutex
	seen  map[string]int // answered calls so far, by canonical request
}

func (s *session) Stream(ctx context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	return func(yield func(llm.Chunk, error) bool) {
		req, err := Canonical(r)
		if err != nil {
			yield(nil, err)
			return
		}
		s.mu.Lock()
		n := s.seen[string(req)]
		s.mu.Unlock()
		k, err := key(s.model, s.rep, n, req)
		if err != nil {
			yield(nil, err)
			return
		}
		s.t.mu.Lock()
		chunks, ok := s.t.recs[k]
		s.t.mu.Unlock()
		// Only a call answered whole takes its number: a failed attempt's
		// retry is the same call, n again.
		answered := false
		switch {
		case ok:
			answered = replay(chunks, yield)
		case s.t.mode == Replay:
			yield(nil, &NotRecorded{Key: k, Model: s.model, Rep: s.rep, N: n})
		default:
			answered = s.record(ctx, r, entry{V: 1, Key: k, Model: s.model, Rep: s.rep, N: n, Request: req}, yield)
		}
		if answered {
			s.mu.Lock()
			s.seen[string(req)] = n + 1
			s.mu.Unlock()
		}
	}
}

// replay yields chunks, reporting whether it yielded them all.
func replay(chunks []Chunk, yield func(llm.Chunk, error) bool) bool {
	for _, c := range chunks {
		decoded, err := c.Decode()
		if err != nil {
			yield(nil, err)
			return false
		}
		if !yield(decoded, nil) {
			return false
		}
	}
	return true
}

// record streams the live call and appends it once it ended whole,
// reporting whether it did: an error, a chunk it can't encode or a consumer
// that stopped reading records nothing.
func (s *session) record(ctx context.Context, r llm.Request, e entry, yield func(llm.Chunk, error) bool) bool {
	e.Chunks = []Chunk{}
	for c, err := range s.inner.Stream(ctx, r) {
		if err != nil {
			yield(nil, err)
			return false
		}
		enc, err := Encode(c)
		if err != nil {
			yield(nil, err)
			return false
		}
		e.Chunks = append(e.Chunks, enc)
		if !yield(c, nil) {
			return false
		}
	}
	if err := s.t.append(e); err != nil {
		yield(nil, err)
		return false
	}
	return true
}

// append writes e as one line, unless another session recorded its key.
func (t *Tape) append(e entry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("tape: %w", err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.recs[e.Key]; ok {
		return nil
	}
	// One write per line: O_APPEND keeps it whole beside other writers.
	if _, err := t.f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("tape: %w", err)
	}
	t.recs[e.Key] = e.Chunks
	return nil
}
