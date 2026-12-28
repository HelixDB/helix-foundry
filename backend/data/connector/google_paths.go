package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// googleFolderLookups is the most folders a change read looks up to give
// the files it writes their folder_path. Past it the files table is read in
// full, which lists every folder once: so many changed folders cost a full
// read's listing anyway. Tests lower it.
var googleFolderLookups = 1000

// googleMaxDepth is the most folders a folder_path names: Drive allows
// folders 100 deep.
const googleMaxDepth = 100

// errGoogleFolderLookups is a change read past googleFolderLookups.
var errGoogleFolderLookups = errors.New("google: too many folders to look up")

// googleFolderIndex and googleFolderIndexFields are index's listing of
// every folder: by its id, name and parent alone.
const (
	googleFolderIndex       = "mimeType='" + googleFolderType + "' and trashed=false"
	googleFolderIndexFields = "nextPageToken,incompleteSearch,files(id,name,mimeType,parents)"
)

// googleFolder is a Drive folder as a read knows it: its name, and the
// folder that holds it ("" for none).
type googleFolder struct{ name, parent string }

// googlePaths are the Drive folders one read knows, by id, from which each
// row of the files table gets its folder_path: the names of the folders
// that hold the file, outermost first, joined with "/" (a name holding a
// "/" keeps it). A path goes up to the top of what the read reads: My
// Drive, or the shared drive, by its name, for a read of all of Drive; the
// chosen folder for a read under a folder scope. A folder the user can't
// open, or the file's parent being none, ends it; with no folder known
// the path is null.
//
// A full read knows every folder before it writes a row: under a scope it
// walks the folders a level at a time, so a file's folders are listed
// before it, and without one it lists every folder first (index). A change
// read looks up each folder it doesn't know (look), at most
// googleFolderLookups of them; in, under a scope, keeps the path to the
// folders the scope keeps, as a full read lists no folder above them.
type googlePaths struct {
	folders map[string]googleFolder
	// memo is each folder's path, as worked out: cleared when a folder
	// changes in the read.
	memo    map[string]string
	look    func(ctx context.Context, id string) (googleFolder, bool, error)
	in      func(id string) bool
	lookups int
}

func newGooglePaths(look func(context.Context, string) (googleFolder, bool, error), in func(string) bool) *googlePaths {
	return &googlePaths{folders: map[string]googleFolder{}, memo: map[string]string{}, look: look, in: in}
}

// note keeps f when it is a folder, as Drive lists it now.
func (p *googlePaths) note(id string, f map[string]any) {
	if f["mimeType"] != googleFolderType {
		return
	}
	name, _ := f["name"].(string)
	parent, _ := firstOf(f["parents"]).(string)
	p.keep(id, googleFolder{name: name, parent: parent})
}

// keep keeps folder id; a folder that differs from the one kept clears the
// paths worked out from it.
func (p *googlePaths) keep(id string, folder googleFolder) {
	if held, ok := p.folders[id]; ok && held != folder {
		clear(p.memo)
	}
	p.folders[id] = folder
}

// of is the folder_path of a file whose parent is parent: nil when no
// folder of it is known.
func (p *googlePaths) of(ctx context.Context, parent string) (any, error) {
	if parent == "" {
		return nil, nil
	}
	if path, ok := p.memo[parent]; ok {
		return nilIfEmpty(path), nil
	}
	var names []string
	seen := map[string]bool{}
	for at := parent; at != "" && !seen[at] && len(names) < googleMaxDepth; {
		if p.in != nil && !p.in(at) {
			break
		}
		seen[at] = true
		folder, ok := p.folders[at]
		if !ok {
			if p.look == nil {
				break
			}
			if p.lookups == googleFolderLookups {
				return nil, errGoogleFolderLookups
			}
			p.lookups++
			var err error
			if folder, ok, err = p.look(ctx, at); err != nil {
				return nil, err
			}
			if !ok {
				break
			}
			p.folders[at] = folder
		}
		names = append(names, folder.name)
		at = folder.parent
	}
	slices.Reverse(names)
	path := strings.Join(names, "/")
	p.memo[parent] = path
	return nilIfEmpty(path), nil
}

// lookFolder is Drive's folder id as the user sees it now, for a change
// read's folder_path; ok is false for one they can't open, or no folder.
func (c *googleClient) lookFolder(ctx context.Context, id string) (googleFolder, bool, error) {
	target := "/drive/v3/files/" + url.PathEscape(id) + "?" +
		url.Values{"supportsAllDrives": {"true"}, "fields": {"id,name,mimeType,parents"}}.Encode()
	status, body, err := c.get(ctx, c.k.http, googleDrive, target)
	if err == nil {
		err = c.status(status, body, googleDrive, target)
	}
	switch {
	case errors.Is(err, errNoAccess):
		return googleFolder{}, false, nil
	case err != nil:
		return googleFolder{}, false, err
	}
	var f map[string]any
	if err := json.Unmarshal(body, &f); err != nil {
		return googleFolder{}, false, fmt.Errorf("decode google drive folder %s: %w", id, err)
	}
	if f["mimeType"] != googleFolderType {
		return googleFolder{}, false, nil
	}
	name, _ := f["name"].(string)
	parent, _ := firstOf(f["parents"]).(string)
	return googleFolder{name: name, parent: parent}, true, nil
}

// index lists, before a full read without a folder scope lists its files,
// every folder the user can read, by its id, name and parent: My Drive's
// own folder (root), which no listing shows, then the folders of My Drive
// and what is shared with them, and of each shared drive, whose top folder
// drives names. A shared drive whose listing is refused is skipped, as the
// read skips it. It costs a page per 1,000 folders of each, and one more.
func (c *googleClient) index(ctx context.Context, drives []string) error {
	target := "/drive/v3/files/root?" + url.Values{"fields": {"id,name"}}.Encode()
	status, body, err := c.get(ctx, c.k.http, googleDrive, target)
	if err == nil {
		err = c.status(status, body, googleDrive, target)
	}
	switch {
	case errors.Is(err, errNoAccess):
	case err != nil:
		return err
	default:
		var root struct{ ID, Name string }
		if json.Unmarshal(body, &root) == nil && root.ID != "" {
			c.paths.keep(root.ID, googleFolder{name: root.Name})
		}
	}
	for _, drive := range slices.Concat([]string{""}, drives) {
		query := url.Values{"q": {googleFolderIndex}, "includeItemsFromAllDrives": {"true"},
			"supportsAllDrives": {"true"}, "pageSize": {"1000"}, "fields": {googleFolderIndexFields}}
		if drive == "" {
			query.Set("corpora", "user")
		} else {
			query.Set("corpora", "drive")
			query.Set("driveId", drive)
		}
		_, err := c.pages(ctx, googleDrive, "/drive/v3/files", query, "files", func(id string, f map[string]any) error {
			c.paths.note(id, f)
			return nil
		})
		if err != nil && (drive == "" || !errors.Is(err, errNoAccess)) {
			return err
		}
	}
	return nil
}
