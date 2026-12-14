package connector

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// rowSink collects synced rows as decoded maps.
type rowSink struct {
	rows []map[string]any
	kept []string // what KeepWhere kept, as column=value
	// unwritten says KeepUnwritten was asked for, or one of its windowed
	// kinds; window says which: "before <time> <columns>" or "of <column>".
	unwritten bool
	window    string
}

func (s *rowSink) KeepUnwritten() error {
	s.unwritten = true
	return nil
}

func (s *rowSink) KeepUnwrittenBefore(at time.Time, columns ...string) error {
	s.unwritten, s.window = true, fmt.Sprint("before ", at.UTC().Format(time.DateOnly), " ", strings.Join(columns, ","))
	return nil
}

func (s *rowSink) KeepUnwrittenOf(parent RowWriter, column string) error {
	if parent == nil {
		return s.KeepUnwritten()
	}
	s.unwritten, s.window = true, "of "+column
	return nil
}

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
