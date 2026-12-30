package connector

import (
	"context"
	"encoding/json"
	"testing"
)

// inFull is the ChangeWriter of a sync that reads every table in full after
// the change read (FullReadTeller).
type inFull struct{ *mysqlChangeLog }

func (inFull) ReadsInFull(string) bool { return true }

// nextReadInFull is the cursor of a change read whose sync reads each of
// tables in full, for which the kind must write and reset nothing.
func nextReadInFull(t *testing.T, r ChangeReader, src Source, tables []Table, cursor json.RawMessage) string {
	t.Helper()
	log := &mysqlChangeLog{}
	next, err := r.Changes(context.Background(), src, tables, cursor, inFull{log})
	if err != nil || len(log.changes) != 0 || len(log.resets) != 0 {
		t.Fatalf("a read of tables read in full: %d changes, resets %v, %v", len(log.changes), log.resets, err)
	}
	return string(next)
}
