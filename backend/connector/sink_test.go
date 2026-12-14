package connector

import (
	"encoding/json"
	"fmt"
)

// rowSink collects synced rows as decoded maps.
type rowSink struct {
	rows []map[string]any
	kept []string // what KeepWhere kept, as column=value
	// unwritten says KeepUnwritten was asked for.
	unwritten bool
}

func (s *rowSink) KeepUnwritten() error {
	s.unwritten = true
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
