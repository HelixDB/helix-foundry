package swarm

import (
	"encoding/json"
	"strconv"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// Read is one recorded read a claim may cite, by its handle (r1, r2 …): the routed signals' evidence first,
// then the reads the agent makes. The answer is the engine's, as it came.
type Read struct {
	Handle string
	// Item is the Read item as sent, byte for byte (what the gate replays).
	Item json.RawMessage
	At   findings.ReadAt
	// Answer is the item's `ok` answer.
	Answer   json.RawMessage
	Unfilled bool
	// Entities are the handles its answer shows a model: only these may be aimed at from it.
	Entities []string
}

// Log is a conversation's recorded reads, in order.
type Log struct {
	reads []Read
	byID  map[string]int
}

// NewLog is an empty log.
func NewLog() *Log { return &Log{byID: map[string]int{}} }

// Add records a read and returns its handle.
func (l *Log) Add(r Read) string {
	r.Handle = "r" + strconv.Itoa(len(l.reads)+1)
	l.byID[r.Handle] = len(l.reads)
	l.reads = append(l.reads, r)
	return r.Handle
}

// Get is the read of a handle.
func (l *Log) Get(handle string) (Read, bool) {
	i, ok := l.byID[handle]
	if !ok {
		return Read{}, false
	}
	return l.reads[i], true
}

// Len is how many reads are recorded.
func (l *Log) Len() int { return len(l.reads) }

// Items are the Read items of the recorded reads: a candidate's context, which `admit` checks for a viewer.
func (l *Log) Items() []json.RawMessage {
	out := make([]json.RawMessage, len(l.reads))
	for i, r := range l.reads {
		out[i] = r.Item
	}
	return out
}
