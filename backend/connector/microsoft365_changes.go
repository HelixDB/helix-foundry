package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
)

// m365Cursor is each drive's delta link, by drive id, the Teams tables'
// cursor when they are followed, and the settings it was taken under:
// another tenant, other sites or OneDrive turned on or off are not this
// read's drives.
type m365Cursor struct {
	TenantID string            `json:"tenant_id"`
	Sites    []string          `json:"sites"`
	OneDrive bool              `json:"one_drive"`
	Drives   map[string]string `json:"drives"`
	Teams    *m365TeamsCursor  `json:"teams,omitempty"`
}

// Capture follows files through each drive's delta query, and Teams'
// messages and days through each channel's threads (teamsChanges). Graph
// keeps no change feed of sites, users, groups, list items, teams, channels
// or members that a read of them in full doesn't cost the same as, so every
// sync reads them in full.
func (k *m365Kind) Capture(_ Source, table string) Capture {
	if table == "files" || slices.Contains(m365TeamsFollowed, table) {
		return CaptureCursor
	}
	return CaptureFull
}

// m365Follows reports tables holding one of names.
func m365Follows(tables []Table, names ...string) bool {
	return slices.ContainsFunc(tables, func(t Table) bool { return slices.Contains(names, t.Name) })
}

// Start takes each drive's delta link as of now, before the full read lists
// anything: a delta query with token=latest answers its link and no items;
// and the Teams tables' cursor (startTeams).
func (k *m365Kind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	c, err := k.client(src)
	if err != nil {
		return Start{}, err
	}
	cursor := m365Cursor{TenantID: c.settings.TenantID, Sites: c.settings.Sites, OneDrive: c.settings.OneDrive, Drives: map[string]string{}}
	if m365Follows(tables, m365TeamsFollowed...) {
		if cursor.Teams, err = c.startTeams(ctx); err != nil {
			return Start{}, err
		}
	}
	if m365Follows(tables, "files") {
		drives, err := c.allDrives(ctx)
		if err != nil {
			return Start{}, err
		}
		// A drive whose changes Graph refuses, or an admin locked, is one
		// the full read leaves out too: the cursor holds none of it.
		skipping := m365Skipping{what: "drives"}
		for _, d := range drives {
			link, err := c.latest(ctx, d)
			switch {
			case errors.Is(err, errM365Gone):
				return Start{}, err
			case skipping.skip(err):
			case err != nil:
				return Start{}, err
			default:
				cursor.Drives[d.ID] = link
			}
		}
		if err := skipping.done(ctx, len(drives)); err != nil {
			return Start{}, err
		}
	}
	b, err := json.Marshal(cursor)
	return Start{Cursor: b}, err
}

// latest is drive's delta link as of now: a delta query with token=latest
// answers its link and no items.
func (c *m365Client) latest(ctx context.Context, d m365Drive) (string, error) {
	link, err := c.pages(ctx, "/drives/"+m365Escape(d.ID)+"/root/delta?token=latest", "the files of drive "+d.ID, m365FilesPermission,
		func(json.RawMessage) error { return nil })
	if err == nil && link == "" {
		return "", fmt.Errorf("microsoft365 drive %s: the latest delta has no link", d.ID)
	}
	return link, err
}

// allDrives lists the drives a full read lists: each site's document
// libraries, and each user's OneDrive when on.
func (c *m365Client) allDrives(ctx context.Context) ([]m365Drive, error) {
	sites, _, err := c.sites(ctx)
	if err != nil {
		return nil, err
	}
	var users []m365User
	if c.settings.OneDrive {
		if users, err = c.users(ctx); err != nil {
			return nil, err
		}
	}
	drives, _, err := c.drives(ctx, sites, users)
	return drives, err
}

// Changes reads each drive's changes after its delta link, one page each
// when nothing changed: a deleted item loses its row, and the syncer its
// document; any other changed item gets its row, as a full read writes it,
// the last change to an item winning. Once every drive is read, the
// documents of the files shown are offered, newest first: a changed one is
// fetched again; one now over its format's cap, or of no stream's type, loses
// the document its stream holds.
//
// The Teams tables' changes are teamsChanges'.
//
// The cursor expires, and every table is read in full, when it was taken
// under other settings, or without the Teams tables it is now asked for;
// when the drives changed (a site, library or OneDrive added or gone, or
// one that Graph now refuses or an admin locked: a full read lists them as
// they are, and keeps the rows and documents of a site or library now
// unreadable); when Graph no longer takes a delta link (410 Gone,
// resyncRequired); and when a folder is deleted, whose items' deletions
// Graph may not report one by one.
//
// A changed item's path is its parent's, from the folders the changes show,
// else from Graph's own path of the parent, read once per parent. A folder
// renamed or moved shows alone in the changes, so the paths of the items
// under it are as they were until the next full read.
func (k *m365Kind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev m365Cursor
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("decode microsoft365 change cursor: %w", ErrCursorExpired)
	}
	c, err := k.client(src)
	if err != nil {
		return nil, err
	}
	for _, t := range tables {
		if k.Capture(src, t.Name) != CaptureCursor {
			return nil, invalid("Microsoft 365 can't follow the changes of %q", t.Name)
		}
	}
	if prev.TenantID != c.settings.TenantID || !slices.Equal(prev.Sites, c.settings.Sites) || prev.OneDrive != c.settings.OneDrive {
		return nil, fmt.Errorf("the microsoft365 change cursor was taken under other settings: %w", ErrCursorExpired)
	}
	next := m365Cursor{TenantID: prev.TenantID, Sites: prev.Sites, OneDrive: prev.OneDrive, Drives: map[string]string{}}
	if m365Follows(tables, m365TeamsFollowed...) {
		if prev.Teams == nil || !c.settings.Teams {
			return nil, fmt.Errorf("the microsoft365 change cursor follows no Teams tables: %w", ErrCursorExpired)
		}
		if next.Teams, err = c.teamsChanges(ctx, *prev.Teams, tables, w); err != nil {
			return nil, err
		}
	}
	if !m365Follows(tables, "files") {
		return json.Marshal(next)
	}
	drives, err := c.allDrives(ctx)
	if err != nil {
		return nil, err
	}
	// A drive the cursor lacks is new, unless Start left it out as one
	// whose changes are unreadable, and still is.
	var followed []m365Drive
	for _, d := range drives {
		if _, held := prev.Drives[d.ID]; held {
			followed = append(followed, d)
			continue
		}
		switch _, err := c.latest(ctx, d); {
		case m365Unreadable(err):
		case err != nil:
			return nil, err
		default:
			return nil, fmt.Errorf("the tenant's drives changed since the cursor: %w", ErrCursorExpired)
		}
	}
	if len(followed) != len(prev.Drives) {
		return nil, fmt.Errorf("the tenant's drives changed since the cursor: %w", ErrCursorExpired)
	}
	// pending are the documents to offer, by file id, as last shown.
	pending := map[string][]m365Doc{}
	for _, drive := range followed {
		if next.Drives[drive.ID], err = c.driveChanges(ctx, drive, prev.Drives[drive.ID], w, pending); err != nil {
			return nil, err
		}
	}
	docs := slices.SortedFunc(slices.Values(slices.Concat(slices.Collect(maps.Values(pending))...)), func(a, b m365Doc) int {
		return cmp.Or(b.modified.Compare(a.modified), strings.Compare(a.id, b.id), strings.Compare(a.stream, b.stream))
	})
	fetcher := m365Fetcher{c: c, docs: w}
	for _, doc := range docs {
		if !doc.withheld {
			err = fetcher.offer(ctx, doc)
		} else if _, held := w.Held(doc.stream, doc.id); held && w.Want(doc.stream, doc.id, doc.version) {
			err = w.Drop(doc.stream, doc.id)
		}
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(next)
}

// m365NotOfStream is the version of a document taken back from a stream
// that holds a file no longer of its type: no document's version.
const m365NotOfStream = "0|not-of-stream"

// driveChanges reads drive's changes from link to the end, writing each
// item's row and noting its documents in pending, and returns the next link.
func (c *m365Client) driveChanges(ctx context.Context, drive m365Drive, link string, w ChangeWriter, pending map[string][]m365Doc) (string, error) {
	var items []m365Item
	next, err := c.pages(ctx, link, "the changes of drive "+drive.ID, m365FilesPermission, func(raw json.RawMessage) error {
		var it m365Item
		if err := json.Unmarshal(raw, &it); err != nil || it.ID == "" {
			return fmt.Errorf("microsoft365 drive %s: a change names no item", drive.ID)
		}
		items = append(items, it)
		return nil
	})
	switch {
	// A drive refused or locked since: the full read keeps what it held.
	case errors.Is(err, errM365DeltaGone), errors.Is(err, errM365Gone), m365Unreadable(err):
		return "", fmt.Errorf("microsoft365 drive %s: %w", drive.ID, ErrCursorExpired)
	case err != nil:
		return "", err
	case next == "":
		return "", fmt.Errorf("microsoft365 drive %s: the changes end without a delta link", drive.ID)
	}
	folders := map[string]m365Item{}
	for _, it := range items {
		if it.Deleted != nil && it.Folder != nil {
			return "", fmt.Errorf("microsoft365 drive %s: folder %s was deleted: %w", drive.ID, it.ID, ErrCursorExpired)
		}
		if it.Deleted == nil && (it.Folder != nil || it.Root != nil) {
			folders[it.ID] = it
		}
	}
	paths := m365Paths{folders: folders, known: map[string]any{}}
	for _, it := range items {
		id := m365FileID(drive.ID, it.ID)
		switch {
		case it.Root != nil:
			continue
		case it.Deleted != nil:
			delete(pending, id)
			if err := w.Delete("files", map[string]any{"file_id": id}); err != nil {
				return "", err
			}
			continue
		}
		path := paths.of(it)
		if path == nil {
			parent, err := c.folderPath(ctx, drive, it.Parent.ID, paths)
			if err != nil {
				return "", err
			}
			if parent != nil {
				path = parent.(string) + "/" + it.Name
			}
		}
		row, doc := m365File(drive, it, path)
		var docs []m365Doc
		if doc != nil {
			docs = append(docs, *doc)
		}
		for _, s := range m365StreamsOf(drive) {
			if _, held := w.Held(s, id); held && (doc == nil || doc.stream != s) {
				docs = append(docs, m365Doc{stream: s, id: id, version: m365NotOfStream, withheld: true})
			}
		}
		if delete(pending, id); len(docs) > 0 {
			pending[id] = docs
		}
		if err := w.Upsert("files", row); err != nil {
			return "", err
		}
	}
	return next, nil
}

// m365StreamsOf are the streams drive's files may be documents of.
func m365StreamsOf(drive m365Drive) []string {
	if drive.oneDrive() {
		return []string{m365OneDriveStream.Name, m365OneDriveTextsStream.Name}
	}
	return []string{m365FilesStream.Name, m365FileTextsStream.Name}
}

// folderPath is the path of folder id of drive, which the changes don't
// show, from Graph's own path of it, and remembers it in paths; nil when
// the folder is gone.
func (c *m365Client) folderPath(ctx context.Context, drive m365Drive, id string, paths m365Paths) (any, error) {
	if id == "" {
		return nil, nil
	}
	if got, ok := paths.known[id]; ok && got != nil {
		return got, nil
	}
	var f m365Item
	err := c.get(ctx, "/drives/"+m365Escape(drive.ID)+"/items/"+m365Escape(id)+"?$select=id,name,root,parentReference",
		"a folder of drive "+drive.ID, m365FilesPermission, &f)
	switch {
	case errors.Is(err, errM365Gone):
		return nil, nil
	case err != nil:
		return nil, err
	}
	var got any = ""
	if f.Root == nil {
		// Graph's path of the parent: /drives/<id>/root:/Folder, or /drive/root: for the root.
		_, under, found := strings.Cut(f.Parent.Path, "root:")
		if !found {
			return nil, nil
		}
		under, _ = url.PathUnescape(under)
		got = under + "/" + f.Name
	}
	paths.known[id] = got
	return got, nil
}
