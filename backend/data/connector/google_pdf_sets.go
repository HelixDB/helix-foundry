package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

// maxGooglePDFSets is how many Drive folders may have a PDF set each: with
// the Docs, transcripts, office files, and Slides and text files they are the
// 20 sets one ontology's version may read.
const maxGooglePDFSets = 16

// googleFolderNameMax is how many characters of a folder's name its PDF
// set's title holds.
const googleFolderNameMax = 80

// pdfSets reports whether each of the settings' folders has a PDF set of
// its own.
func (s GoogleSettings) pdfSets() bool { return s.Folders != nil && s.Folders.PDFSetPerFolder }

// googleFolderPDFs is the name of the stream of folder id's PDFs: made of
// the id alone, so a folder keeps its set when it is renamed, or others
// are added or removed. A Drive id can be too long for a stream's name, and
// has characters one can't.
func googleFolderPDFs(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "pdfs_" + hex.EncodeToString(sum[:13])
}

// pdfStreams are the streams that hold the PDFs: one for all of them, or,
// when each folder has a set of its own, one per folder, in their order.
func (s GoogleSettings) pdfStreams() []Stream {
	if !s.pdfSets() {
		return []Stream{googlePDFsStream}
	}
	named := map[string]int{}
	names := make([]string, len(s.Folders.IDs))
	for i, id := range s.Folders.IDs {
		names[i] = googleFolderName(s.FolderNames[id])
		named[strings.ToLower(names[i])]++
	}
	streams := make([]Stream, len(names))
	for i, id := range s.Folders.IDs {
		name, tail := names[i], id[max(0, len(id)-6):]
		switch {
		case name == "":
			name = "folder …" + tail
		case named[strings.ToLower(name)] > 1:
			name += " (…" + tail + ")"
		}
		streams[i] = Stream{Name: googleFolderPDFs(id), Table: "files", Title: "PDFs in " + name, Format: PDF,
			Description: "The PDFs of the Drive folder " + name + " (id " + id + ") and of the folders under it, but those " +
				"with a set of their own. " + googlePDFsStream.Description}
	}
	return streams
}

// googleFolderName is a Drive folder's name for a title: on one line, and
// at most googleFolderNameMax characters.
func googleFolderName(name string) string {
	name = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(name, ""))), " ")
	if runes := []rune(name); len(runes) > googleFolderNameMax {
		name = strings.TrimSpace(string(runes[:googleFolderNameMax]))
	}
	return name
}

// folderNames are the settings' folders' names, by id: as Drive has them
// for roots, and as they were for a folder the user can't read now. A
// shared drive's top folder is named Drive, so its name is the drive's.
func (c *googleClient) folderNames(ctx context.Context, roots []googleRoot) (map[string]string, error) {
	names := map[string]string{}
	for _, id := range c.settings.Folders.IDs {
		if name, ok := c.settings.FolderNames[id]; ok {
			names[id] = name
		}
	}
	for _, root := range roots {
		name, _ := root.file["name"].(string)
		if root.id == root.drive {
			target := "/drive/v3/drives/" + url.PathEscape(root.drive) + "?fields=name"
			status, body, err := c.get(ctx, c.k.http, googleDrive, target)
			if err == nil {
				err = c.status(status, body, googleDrive, target)
			}
			switch {
			case errors.Is(err, errNoAccess):
			case err != nil:
				return nil, err
			default:
				var drive struct{ Name string }
				if err := json.Unmarshal(body, &drive); err != nil {
					return nil, fmt.Errorf("decode google shared drive %s: %w", root.drive, err)
				}
				name = drive.Name
			}
		}
		names[root.id] = name
	}
	return names, nil
}

// place puts doc, made of the listed file f, in the set it belongs to when
// each folder has a PDF set of its own: a PDF goes to the nearest chosen
// folder above it, so to exactly one. It is false for a PDF whose chosen
// folder can't be told: Drive no longer shows a folder between them, which
// was moved or unshared as the read went. Putting it in another folder's
// set could show it to people that set alone is shared with.
func (c *googleClient) place(doc *googleDoc, f map[string]any) bool {
	if doc == nil || doc.mimeType != googlePDFType || !c.settings.pdfSets() {
		return true
	}
	parents, _ := f["parents"].([]any)
	for _, p := range parents {
		at, _ := p.(string)
		// No folder is passed twice, so more steps than folders are a loop.
		for range len(c.paths.folders) + 1 {
			if slices.Contains(c.settings.Folders.IDs, at) {
				doc.stream = googleFolderPDFs(at)
				return true
			}
			at = c.paths.folders[at].parent
		}
	}
	return false
}
