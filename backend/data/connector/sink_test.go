package connector

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// rowSink collects synced rows as decoded maps.
type rowSink struct {
	rows []map[string]any
	kept []string // what KeepWhere kept, as column=value
	// unwritten says KeepUnwritten was asked for, or one of its windowed
	// kinds; window says which: "before <time> <columns>",
	// "before <column> of <scope>" or "of <column>".
	unwritten bool
	window    string
	// covered is what Covers said, as coveredDays writes it.
	covered string
}

func (s *rowSink) Covers(from, through, kept time.Time) { s.covered = coveredDays(from, through, kept) }

// KeepUnwritten refuses a read that already wrote a row, as the syncer's
// writer does.
func (s *rowSink) KeepUnwritten() error {
	if len(s.rows) > 0 && !s.unwritten {
		return errors.New("a read keeps the stored rows it leaves out before it writes a row")
	}
	s.unwritten = true
	return nil
}

func (s *rowSink) KeepUnwrittenBefore(at time.Time, columns ...string) error {
	if len(columns) == 0 || at.IsZero() {
		return errors.New("a window to keep the stored rows before needs a time and a column")
	}
	if err := s.KeepUnwritten(); err != nil {
		return err
	}
	s.window = fmt.Sprint("before ", at.UTC().Format(time.DateOnly), " ", strings.Join(columns, ","))
	return nil
}

func (s *rowSink) KeepUnwrittenBeforeFor(column, scope string, _ map[string]time.Time) error {
	s.window = "before " + column + " of " + scope
	return s.KeepUnwritten()
}

func (s *rowSink) KeepUnwrittenOf(parent RowWriter, column string) error {
	if err := s.KeepUnwritten(); err != nil || parent == nil {
		return err
	}
	s.window = "of " + column
	return nil
}

// unreadSink is a rowSink whose reader may leave a period unread.
type unreadSink struct {
	*rowSink
	from   time.Time
	unread func(map[string]json.RawMessage) bool
	gaps   []string
}

func (s *unreadSink) KeepUnread(from time.Time, unread func(map[string]json.RawMessage) bool) error {
	s.from, s.unread = from, unread
	return nil
}

func (s *unreadSink) Unread(gap ReadGap) { s.gaps = append(s.gaps, gap.Reason) }

func (s *rowSink) KeepWhere(column string, value any) error {
	s.kept = append(s.kept, fmt.Sprint(column, "=", value))
	return nil
}

func (s *rowSink) Write(row map[string]any) error {
	// Round-trip through JSON so assertions see what lands in the snapshot.
	b, _ := json.Marshal(row)
	return s.WriteJSON(b)
}

func (s *rowSink) WriteJSON(row []byte) error {
	var m map[string]any
	if err := json.Unmarshal(row, &m); err != nil {
		return err
	}
	s.rows = append(s.rows, m)
	return nil
}
