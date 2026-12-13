package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// atlassianFollowed are the tables a change read follows: issues and
// their comments and links by the issues' last update, and pages by their
// last edit. Projects, users and spaces are few and read in full.
var atlassianFollowed = map[string]bool{"issues": true, "issue_comments": true, "issue_links": true, "pages": true}

// atlassianCursor is where a change read begins: the followed tables'
// rows updated from Since, which every read moves to its own start;
// Trashed, the pages in the trash the last read deleted (at most
// atlassianTrashedKept), which the next one doesn't delete again and reads
// again once they leave it; and TrashDigest, the whole trash the last read
// listed (confluenceTrashDigest), which an unchanged trash matches.
type atlassianCursor struct {
	Since       time.Time `json:"since"`
	Tables      []string  `json:"tables"`
	Trashed     []string  `json:"trashed,omitempty"`
	TrashDigest string    `json:"trash_digest,omitempty"`
}

// atlassianTrashedKept bounds the cursor's Trashed: a trash larger than
// this has the rest of its pages deleted again on a change read that finds
// the trash changed, and a page restored from past it waits for the
// reconcile. Tests lower it.
var atlassianTrashedKept = 5000

func atlassianCursorAt(since time.Time, tables []Table) (json.RawMessage, error) {
	return atlassianCursorWith(since, tables, confluenceTrash{})
}

func atlassianCursorWith(since time.Time, tables []Table, trash confluenceTrash) (json.RawMessage, error) {
	c := atlassianCursor{Since: since, Tables: []string{}, Trashed: trash.kept, TrashDigest: trash.digest}
	for _, t := range tables {
		c.Tables = append(c.Tables, t.Name)
	}
	return json.Marshal(c)
}

func (k *atlassianKind) Capture(_ Source, table string) Capture {
	if atlassianFollowed[table] {
		return CaptureCursor
	}
	return CaptureFull
}

func (k *atlassianKind) Start(_ context.Context, _ Source, tables []Table) (Start, error) {
	cursor, err := atlassianCursorAt(timeCursor(time.Now()), tables)
	return Start{Cursor: cursor}, err
}

// Changes writes what changed in the followed tables since the cursor:
// the issues updated since, each with its comments and links as they are
// now (jiraChanges), and the pages edited since with their documents
// (confluenceChanges), with the pages newly in the trash deleted and those
// restored from it written again. A table the cursor doesn't follow is
// reset and read in full. Other deletions aren't seen here: an issue
// deleted, a page archived, or either moved out of the projects or spaces
// read waits for the reconcile.
func (k *atlassianKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	next := timeCursor(time.Now())
	var prev atlassianCursor
	if err := json.Unmarshal(cursor, &prev); err != nil || prev.Since.IsZero() {
		return nil, fmt.Errorf("decode atlassian change cursor: %w", ErrCursorExpired)
	}
	s, err := k.settings(src)
	if err != nil {
		return nil, err
	}
	follow := map[string]bool{}
	for _, t := range tables {
		switch {
		case !slices.Contains(prev.Tables, t.Name):
			w.Reset(t.Name, "the table has no change cursor yet")
		case atlassianFollowed[t.Name]:
			follow[t.Name] = true
		}
	}
	c, err := k.client(s, src.Secret)
	if err != nil {
		return nil, err
	}
	if err := c.provesJira(ctx, s); err != nil {
		return nil, err
	}
	if s.Jira != nil && (follow["issues"] || follow["issue_comments"] || follow["issue_links"]) {
		if err := c.jiraChanges(ctx, *s.Jira, prev.Since, follow, w); err != nil {
			return nil, err
		}
	}
	var trash confluenceTrash
	if s.Confluence != nil && follow["pages"] {
		if trash, err = c.confluenceChanges(ctx, *s.Confluence, prev, w); err != nil {
			return nil, err
		}
	}
	return atlassianCursorWith(next, tables, trash)
}
