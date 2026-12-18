package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
)

// Usage is a row's tokens, as the hillclimb report reads them: every call's
// of the case, failed attempts' included.
type Usage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

func (u *Usage) add(x llm.Usage) {
	u.InputTokens += x.In
	u.OutputTokens += x.Out
	u.CacheReadInputTokens += x.CacheRead
	u.CacheCreationInputTokens += x.CacheWrite
}

// Status is a scored row's state: a closed set.
type Status string

const (
	StatusOK Status = "ok"
	// StatusTruncated: a call stopped at its output bound; the report counts
	// the row but keeps it out of the means.
	StatusTruncated Status = "truncated"
)

// ModelSource says where a row's model came from. llm.Model's stream
// carries no served model id, so it is always the binding's.
const ModelSource = "binding"

// Row is one line of results.jsonl: one scored (case, rep).
type Row struct {
	PromptID    string             `json:"prompt_id"`
	Rep         int                `json:"rep"`
	Prompt      string             `json:"prompt"`
	Tags        []string           `json:"tags"`
	Grade       map[string]float64 `json:"grade"`
	Explanation map[string]string  `json:"explanation,omitempty"`
	Status      Status             `json:"status"`
	Model       string             `json:"model"`
	Usage       Usage              `json:"usage"`
	// LatencyS is the seconds of each call's last attempt, summed: retry
	// waits and failed attempts are left out.
	LatencyS float64 `json:"latency_s"`
	Retries  int     `json:"retries"`
	Calls    int     `json:"calls"`
	// CostUSD is the usage at the catalog's price; BilledUSD the part a
	// live provider was called for (none for a tape's answers).
	CostUSD   float64 `json:"cost_usd"`
	BilledUSD float64 `json:"billed_usd"`
	// Error is always null here: a harness error is an ErrorRow.
	Error *string `json:"error"`
	Meta  RowMeta `json:"meta"`
}

// RowMeta is what the report shows in a transcript's header.
type RowMeta struct {
	Eval        string `json:"eval"`
	ModelSource string `json:"model_source"`
}

// FailureClass is why a (case, rep) wasn't scored: a closed set.
type FailureClass string

const (
	// FailTimeout: the case outlived its wall-clock ceiling.
	FailTimeout FailureClass = "timeout"
	// FailModel: a provider refused a call, after any retries.
	FailModel FailureClass = "model_error"
	// FailNotRecorded: a replay asked for a call the tape lacks.
	FailNotRecorded FailureClass = "not_recorded"
	// FailRun: the eval's Run returned an error.
	FailRun FailureClass = "run_error"
	// FailGrade: the grader's verdict broke the eval's metrics.
	FailGrade FailureClass = "grade_error"
	// FailPanic: Run or Grade panicked.
	FailPanic FailureClass = "panic"
	// FailInterrupted: the run stopped before the case ended. Written only
	// for a case that used tokens, to keep its spend: never a failure the
	// counts or the exit code see.
	FailInterrupted FailureClass = "interrupted"
)

// ErrorRow is one line of errors.jsonl: a (case, rep) the harness couldn't
// score. It never occupies the slot in results.jsonl, so a resume runs it
// again; its spend counts toward the directory's.
type ErrorRow struct {
	PromptID     string       `json:"prompt_id"`
	Rep          int          `json:"rep"`
	FailureClass FailureClass `json:"failure_class"`
	Error        string       `json:"error"`
	Model        string       `json:"model"`
	Usage        Usage        `json:"usage"`
	LatencyS     float64      `json:"latency_s"`
	Retries      int          `json:"retries"`
	Calls        int          `json:"calls"`
	CostUSD      float64      `json:"cost_usd"`
	BilledUSD    float64      `json:"billed_usd"`
}

// Stopped is why a run stopped before every (case, rep) ran: a closed set.
type Stopped string

const (
	NotStopped Stopped = ""
	// StoppedMaxUSD: the billed spend reached the ceiling.
	StoppedMaxUSD Stopped = "max_usd"
	// StoppedInterrupted: the run's context ended.
	StoppedInterrupted Stopped = "interrupted"
)

// Counts are a run's (case, rep) tallies.
type Counts struct {
	Cases   int `json:"cases"`
	Planned int `json:"planned"`
	// Before were scored by an earlier run of this directory.
	Before    int `json:"before"`
	OK        int `json:"ok"`
	Truncated int `json:"truncated"`
	Errors    int `json:"errors"`
	// NotRun were left when the run stopped.
	NotRun int `json:"not_run"`
}

// Spend is what the directory's rows cost, earlier runs' included.
type Spend struct {
	BilledUSD float64 `json:"billed_usd"`
	CostUSD   float64 `json:"cost_usd"`
	MaxUSD    float64 `json:"max_usd,omitempty"`
}

// Identity is what a directory's rows were made by, kept in its run.json
// from its first run. A resume with another is refused (ErrRefused): its
// rows would sit beside the earlier ones under one summary.
type Identity struct {
	Eval       string `json:"eval"`
	HarnessSHA string `json:"harness_sha"`
	CasesSHA   string `json:"cases_sha"`
	Role       string `json:"role"`
	Provider   string `json:"provider"`
	Model      string `json:"model"`
}

// Summary is summary.json.
type Summary struct {
	Identity
	Description string          `json:"description"`
	Target      string          `json:"target"`
	ModelSource string          `json:"model_source"`
	Reps        int             `json:"reps"`
	Metrics     json.RawMessage `json:"metrics"`
	Counts      Counts          `json:"counts"`
	Spend       Spend           `json:"spend"`
	Stopped     Stopped         `json:"stopped,omitempty"`
	Tape        string          `json:"tape,omitempty"`
	Replay      bool            `json:"replay"`
	StartedAt   string          `json:"started_at"`
	FinishedAt  string          `json:"finished_at"`
}

// jsonl appends rows to a file, one write per line.
type jsonl struct {
	mu sync.Mutex
	f  *os.File
}

// openJSONL opens path to append, ending a line a crash cut short so the
// next row starts on its own.
func openJSONL(path string) (*jsonl, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if n := st.Size(); n > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, n-1); err != nil {
			_ = f.Close()
			return nil, err
		}
		if last[0] != '\n' {
			if _, err := f.Write([]byte("\n")); err != nil {
				_ = f.Close()
				return nil, err
			}
		}
	}
	return &jsonl{f: f}, nil
}

func (j *jsonl) write(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	_, err = j.f.Write(append(line, '\n'))
	return err
}

func (j *jsonl) close() error { return j.f.Close() }

// prior is what an earlier run left in a directory.
type prior struct {
	done   map[slot]bool
	billed float64
	cost   float64
	// lines are the rows read from either file.
	lines int
}

type slot struct {
	id  string
	rep int
}

// readPrior reads results.jsonl's scored slots and both files' spend. A line
// that doesn't read (a torn last line) is skipped: its slot runs again.
func readPrior(results, errs string) (prior, error) {
	p := prior{done: map[slot]bool{}}
	for _, path := range []string{results, errs} {
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return p, err
		}
		for line := range bytes.SplitSeq(raw, []byte("\n")) {
			var r struct {
				PromptID  string  `json:"prompt_id"`
				Rep       *int    `json:"rep"`
				BilledUSD float64 `json:"billed_usd"`
				CostUSD   float64 `json:"cost_usd"`
			}
			if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &r) != nil || r.PromptID == "" || r.Rep == nil {
				continue
			}
			p.lines++
			p.billed += r.BilledUSD
			p.cost += r.CostUSD
			if path == results {
				p.done[slot{r.PromptID, *r.Rep}] = true
			}
		}
	}
	return p, nil
}

// claim makes path (a directory's run.json) id. A directory with rows keeps
// the identity that wrote them: another, or rows with no run.json, is
// refused, so a changed harness, cases file or model takes a new --out.
func claim(path string, id Identity, hasRows bool) error {
	if !hasRows {
		return writeJSON(path, id)
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return refuse("%s holds rows but no run.json: use a new --out", filepath.Dir(path))
	}
	if err != nil {
		return err
	}
	var was Identity
	if err := json.Unmarshal(raw, &was); err != nil {
		return refuse("%s: %v", path, err)
	}
	var differ []string
	for _, f := range [][3]string{
		{"eval", was.Eval, id.Eval}, {"harness_sha", was.HarnessSHA, id.HarnessSHA}, {"cases_sha", was.CasesSHA, id.CasesSHA},
		{"role", was.Role, id.Role}, {"provider", was.Provider, id.Provider}, {"model", was.Model, id.Model},
	} {
		if f[1] != f[2] {
			differ = append(differ, fmt.Sprintf("%s %s, now %s", f[0], f[1], f[2]))
		}
	}
	if len(differ) > 0 {
		return refuse("%s holds another run's rows (%s): use a new --out", filepath.Dir(path), strings.Join(differ, "; "))
	}
	return nil
}

func writeJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
