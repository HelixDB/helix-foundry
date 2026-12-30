package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

var _ ChangeReader = (*googleKind)(nil)

// googleChangeFields are what a page of a Drive change feed asks for: each
// change's file with the fields a listing asks for, and whether it is in the
// trash, which a listing leaves out by its query; and the shared drive a
// drive's own change is of.
const googleChangeFields = "nextPageToken,newStartPageToken,changes(changeType,removed,fileId,driveId,file(" + googleFileFieldList + ",trashed))"

const googleCursorVersion = 2

// googleCursor is where each followed API's next change read begins, and
// the settings it was taken under: another user's feeds, another window of
// events, or another folder scope, are not this read's. Files is null, and
// Events null, when the cursor follows none of their tables. Folders is
// left out when the settings have none, as a cursor from before folder
// scopes has it.
type googleCursor struct {
	// Version is googleCursorVersion; an older cursor is read past once, in
	// full, so a stream added since gets the files that did not change.
	Version   int                `json:"version,omitempty"`
	Subject   string             `json:"subject"`
	EventDays int                `json:"event_days"`
	Folders   *GoogleFolders     `json:"drive_folders,omitempty"`
	Files     *googleFilesCursor `json:"files"`
	// Events is each calendar's sync token, by calendar id: Calendar's
	// nextSyncToken of its events, listed as a full read lists them; "" when
	// Calendar gave the list none, and a change read lists its window
	// instead. A calendar the user can't read the events of is not in it.
	Events map[string]string `json:"events"`
}

// googleFilesCursor is the page token of each Drive change feed a full
// read's listings match: the user's (My Drive and what is shared with them,
// corpora=user) and each shared drive's (corpora=drive), by drive id; ""
// for a shared drive whose token Drive refused, one the user can't read.
//
// Under a folder scope, Kept are the folders it keeps, sorted: the
// settings' the user can read and every folder under them, as listed after
// the tokens were taken, and those a change read found joining since. A
// change read tells by them which files are in the scope, and which
// folders moved into or out of it, without listing the folders again.
type googleFilesCursor struct {
	User   string            `json:"user"`
	Drives map[string]string `json:"drives"`
	Kept   []string          `json:"kept,omitempty"`
}

// Capture follows files through Drive's change feeds and the event tables
// through each calendar's sync token. Users and calendars have no change
// feed but push notifications, so every sync reads them in full.
func (k *googleKind) Capture(_ Source, table string) Capture {
	switch table {
	case "files", "calendar_events", "event_attendees":
		return CaptureCursor
	}
	return CaptureFull
}

// Start takes the tokens of each followed API's feeds before the full read
// lists anything: Drive's start page token of the user's changes and of
// each shared drive's, and each calendar's sync token. Calendar gives a sync
// token only on the last page of a list, so each calendar's window is listed
// once more, as Google's own full sync takes it, and its events discarded.
func (k *googleKind) Start(ctx context.Context, src Source, tables []Table) (Start, error) {
	c, err := k.client(src)
	if err != nil {
		return Start{}, err
	}
	follow := map[string]bool{}
	for _, t := range tables {
		follow[t.Name] = true
	}
	cursor := googleCursor{Version: googleCursorVersion, Subject: c.settings.Subject, EventDays: c.settings.EventDays, Folders: c.settings.Folders}
	if follow["files"] {
		drives, err := c.drives(ctx)
		if err != nil {
			return Start{}, err
		}
		if cursor.Files, err = c.filesStart(ctx, drives); err != nil {
			return Start{}, err
		}
	}
	if follow["calendar_events"] || follow["event_attendees"] {
		calendars, err := c.calendarList(ctx, func(string, map[string]any) error { return nil })
		if err != nil {
			return Start{}, err
		}
		from, to := googleWindow(time.Now(), c.settings.EventDays)
		cursor.Events = map[string]string{}
		for _, calendar := range calendars {
			token, err := c.eventToken(ctx, calendar, from, to, func(string, map[string]any) error { return nil })
			switch {
			case errors.Is(err, errNoAccess):
				continue
			case err != nil:
				return Start{}, err
			}
			cursor.Events[calendar] = token
		}
	}
	b, err := json.Marshal(cursor)
	return Start{Cursor: b}, err
}

// Changes reads what each followed API's feeds hold after the cursor; a
// table whose feeds can't be followed this time is reset, and the syncer
// reads it in full in the same sync, from the tokens Changes returns, which
// it takes before that read. A cursor taken as another user, for another
// window of events or under another folder scope, is expired: a settings
// change can race a queued sync.
func (k *googleKind) Changes(ctx context.Context, src Source, tables []Table, cursor json.RawMessage, w ChangeWriter) (json.RawMessage, error) {
	var prev googleCursor
	if err := json.Unmarshal(cursor, &prev); err != nil {
		return nil, fmt.Errorf("decode google change cursor: %w", ErrCursorExpired)
	}
	if prev.Version != googleCursorVersion {
		return nil, fmt.Errorf("the google change cursor is from an older release: %w", ErrCursorExpired)
	}
	c, err := k.client(src)
	if err != nil {
		return nil, err
	}
	if prev.Subject != c.settings.Subject || prev.EventDays != c.settings.EventDays {
		return nil, fmt.Errorf("the google change cursor was taken as %q with %d days of events: %w", prev.Subject, prev.EventDays, ErrCursorExpired)
	}
	if (prev.Folders == nil) != (c.settings.Folders == nil) || prev.Folders != nil && (!slices.Equal(prev.Folders.IDs, c.settings.Folders.IDs) ||
		prev.Folders.PDFSetPerFolder != c.settings.Folders.PDFSetPerFolder) {
		return nil, fmt.Errorf("the google change cursor was taken under another Drive folder scope: %w", ErrCursorExpired)
	}
	follow := map[string]bool{}
	for _, t := range tables {
		if k.Capture(src, t.Name) != CaptureCursor {
			return nil, invalid("Google Workspace can't follow the changes of %q", t.Name)
		}
		follow[t.Name] = true
	}
	next := googleCursor{Version: googleCursorVersion, Subject: c.settings.Subject, EventDays: c.settings.EventDays, Folders: c.settings.Folders}
	if follow["files"] {
		if next.Files, err = c.fileChanges(ctx, prev.Files, MissedDocumentsOf(cursor), w); err != nil {
			return nil, err
		}
	}
	if follow["calendar_events"] || follow["event_attendees"] {
		if next.Events, err = c.eventChanges(ctx, prev.Events, follow, w); err != nil {
			return nil, err
		}
	}
	return json.Marshal(next)
}

// filesStart is the start page token of the user's feed and of each of
// drives' feeds; "" for a drive whose token is refused, as one the user left
// since the drives were listed, or can't read. Under a folder scope, the
// folders under the settings' are listed after the tokens (scope, folders
// alone), as the full read that follows lists them: a folder moved since is
// the next change read's.
func (c *googleClient) filesStart(ctx context.Context, drives []string) (*googleFilesCursor, error) {
	user, err := c.startPageToken(ctx, "")
	if err != nil {
		return nil, err
	}
	cursor := &googleFilesCursor{User: user, Drives: map[string]string{}}
	for _, drive := range drives {
		token, err := c.startPageToken(ctx, drive)
		if err != nil && !errors.Is(err, errNoAccess) {
			return nil, err
		}
		cursor.Drives[drive] = token
	}
	if c.settings.Folders != nil {
		kept, err := c.scope(ctx, true, func(string, map[string]any) error { return nil })
		if err != nil {
			return nil, err
		}
		cursor.Kept = slices.Sorted(maps.Keys(kept))
	}
	return cursor, nil
}

// errFilesReset stops a Drive feed at a change that resets the files table.
var errFilesReset = errors.New("google: the files table is read in full")

// fileChanges reads the user's feed and each shared drive's from the
// cursor, one page each when nothing changed. Drive gives each change the
// file as it is now while the user can still read it, even one a feed
// removed (includeCorpusRemovals), so each change says where the file is
// now, and the last change to a file, in the order read, wins: a file shown
// and not in the trash gets its row, as a full read writes it; one in the
// trash, or not shown (deleted, or no longer the user's to read), loses its
// row, and the syncer its document. A file moved between shared drives
// keeps its row and document, with its new drive, whichever feed shows the
// move first, and when the other shows it only at the next read. Once every
// feed is read, as a full read lists before it exports, the Docs,
// transcripts and PDFs shown are offered, newest first (googleExporter): a
// changed one is exported or downloaded again. One its owner no longer lets
// the user download, a transcript grown past googleTranscriptMaxBytes, or a
// PDF grown past googlePDFMaxBytes, loses the document its stream holds, if
// Drive's version of it changed; a full read leaves it out. So does a file
// the Transcripts or PDFs stream holds that is no transcript or PDF now
// (one named .vtt renamed, or either given another type), and, when each
// folder has a PDF set of its own, a PDF moved to another folder's: it
// leaves the one set and is downloaded into the other.
//
// Under a folder scope, a file is in it when its parent is one of the
// folders the cursor keeps: one outside it, as one moved out of the folders
// or new in a folder not read, loses its row, which the table may never
// have held, and so its document. Drive reports a folder moved, and not the
// files under it. A folder new in the scope, or moved into it (a chosen
// one back from the trash too), is kept from then on, and what it holds
// listed then (walk: nothing for a new one), each file as a change; one
// whose listing is refused resets the files table. A folder that left it
// (moved out, to the trash, or no longer the user's to read) resets the
// files table, whose rows under it are not known here. A kept folder
// renamed or moved within the scope keeps its row, and a folder changed
// outside the scope stays out of it.
//
// Each row's folder_path names the folders that hold the file
// (googlePaths), looked up as the read meets them, each once: past
// googleFolderLookups the files table is reset. Drive reports a folder
// renamed or moved, and not the files under it, whose folder_path then
// changes: so any folder a change shows, with or without a scope, has what
// it holds listed again (walk), each file and folder under it as a change,
// at most once a read. That costs a page per 1,000 of them and per 25
// folders among them, no more than a full read lists of them.
//
// The files table is reset, and read in full, when there is no cursor; when
// the shared drives the user can read changed (one joined has no token; one
// left, or whose feed is refused now, takes its files out of the full read's
// listings; one whose token Drive gives again puts them back); when a member
// drive's own settings changed (its restrictions decide which Docs may be
// downloaded); without a folder scope, when a folder moves to the trash
// (Drive doesn't say it reports the files in it); under one, as above, and
// when the folder whose set a PDF belongs to can't be told (place); and
// when Drive no longer takes a feed's page
// token. Every feed then takes a new token before that full read, so the
// next change read replays nothing it already holds. A drive whose token is
// refused, one the user can't read, keeps none and asks again at each read:
// still refused, it changes nothing.
func (c *googleClient) fileChanges(ctx context.Context, prev *googleFilesCursor, missed MissedDocuments, w ChangeWriter) (*googleFilesCursor, error) {
	// kept are the folders the scope keeps; nil without a folder scope.
	var kept map[string]bool
	var in func(string) bool
	if c.settings.Folders != nil {
		in = func(id string) bool { return kept[id] }
	}
	c.paths = newGooglePaths(c.lookFolder, in)
	drives, err := c.drives(ctx)
	if err != nil {
		return nil, err
	}
	reset := ""
	switch {
	case prev == nil || prev.User == "":
		reset = "the table has no change cursor yet"
	default:
		if c.settings.Folders != nil {
			kept = map[string]bool{}
			for _, id := range prev.Kept {
				kept[id] = true
			}
		}
		for _, drive := range drives {
			if _, ok := prev.Drives[drive]; !ok {
				reset = "the user joined shared drive " + drive
			}
		}
		for drive, token := range prev.Drives {
			if token != "" && !slices.Contains(drives, drive) {
				reset = "the user left shared drive " + drive
			}
		}
	}
	// others are the streams that may hold a document of a file that is of
	// another stream now, or have missed it.
	others := []string{googleTranscriptsStream.Name, googleOfficeStream.Name, googleTextStream.Name}
	for _, stream := range c.settings.pdfStreams() {
		others = append(others, stream.Name)
	}
	// has says a stream holds a document of file id, or says it missed one.
	has := func(stream, id string) bool {
		_, held := w.Held(stream, id)
		_, missing := missed[stream][id]
		return held || missing
	}
	// pending are the documents to offer, by id, as last shown: a file's
	// own, and the removal of what another stream holds of it.
	pending := map[string][]googleDoc{}
	// rewalked are the folders whose files this read listed again, and every
	// folder under them.
	rewalked := map[string]bool{}
	// upsert writes the row of file id, f as Drive shows it, not in the trash.
	upsert := func(id string, f map[string]any) error {
		delete(pending, id)
		c.paths.note(id, f)
		parent, _ := firstOf(f["parents"]).(string)
		path, err := c.paths.of(ctx, parent)
		if errors.Is(err, errGoogleFolderLookups) {
			reset = fmt.Sprintf("more than %d folders would be looked up for the files' folder paths", googleFolderLookups)
			return errFilesReset
		}
		if err != nil {
			return err
		}
		row, doc, err := googleFile(id, f, path)
		if err != nil {
			return err
		}
		if !c.place(doc, f) {
			reset = "the Drive folder that holds PDF " + id + " can't be told"
			return errFilesReset
		}
		var docs []googleDoc
		if doc != nil {
			docs = append(docs, *doc)
		}
		for _, stream := range others {
			if has(stream, id) && (doc == nil || doc.stream != stream) {
				docs = append(docs, googleDoc{stream: stream, id: id, version: googleNotOfStream, withheld: true})
			}
		}
		if len(docs) > 0 {
			pending[id] = docs
		}
		return w.Upsert("files", row)
	}
	each := func(change googleFeedChange) error {
		if change.ChangeType == "drive" {
			if !slices.Contains(drives, change.DriveID) {
				return nil
			}
			reset = "the settings of shared drive " + change.DriveID + " changed"
			return errFilesReset
		}
		f, id := change.File, change.FileID
		folder, in := f["mimeType"] == googleFolderType, f != nil && f["trashed"] != true
		switch {
		case kept == nil && folder && !in:
			reset = "folder " + id + " moved to the trash"
			return errFilesReset
		case kept != nil:
			was := kept[id] // a folder's, never a file's
			parent, _ := firstOf(f["parents"]).(string)
			in = in && (kept[parent] || folder && slices.Contains(c.settings.Folders.IDs, id))
			if was && !in {
				reset = "folder " + id + " left the Drive folders read"
				return errFilesReset
			}
		}
		if !in {
			delete(pending, id)
			return w.Delete("files", map[string]any{"file_id": id})
		}
		if folder && !rewalked[id] {
			// What it holds is listed again: a folder new to the scope adds
			// its files, and one renamed or moved changes their folder_path.
			joined := kept != nil && !kept[id]
			if kept != nil {
				kept[id] = true
			}
			rewalked[id] = true
			c.paths.note(id, f)
			drive, _ := f["driveId"].(string)
			err := c.walk(ctx, drive, []string{id}, rewalked, false, func(id string, f map[string]any) error {
				if kept != nil && f["mimeType"] == googleFolderType {
					kept[id] = true
				}
				return upsert(id, f)
			})
			switch {
			case errors.Is(err, errFilesReset):
				return err
			case errors.Is(err, errNoAccess) && joined:
				reset = "folder " + id + " joined the Drive folders read"
				return errFilesReset
			case errors.Is(err, errNoAccess):
				reset = "Drive refused to list what folder " + id + " holds"
				return errFilesReset
			case err != nil:
				return err
			}
		}
		return upsert(id, f)
	}
	next := &googleFilesCursor{Drives: map[string]string{}}
	for _, drive := range slices.Concat([]string{""}, drives) {
		if reset != "" {
			break
		}
		token := prev.User
		if drive != "" {
			token = prev.Drives[drive]
		}
		if token == "" {
			// A token now means the full read can list the drive: it takes every feed's new token.
			_, err = c.startPageToken(ctx, drive)
			switch {
			case errors.Is(err, errNoAccess):
				next.Drives[drive] = ""
			case err != nil:
				return nil, err
			default:
				reset = "the user can read shared drive " + drive + " again"
			}
			continue
		}
		token, err = c.driveFeed(ctx, drive, token, each)
		switch {
		case errors.Is(err, errFilesReset):
		case drive != "" && errors.Is(err, errNoAccess):
			reset = "the user can no longer read shared drive " + drive
		case errors.Is(err, errTokenGone):
			reset = "Drive no longer holds the changes after the cursor"
		case err != nil:
			return nil, err
		case drive == "":
			next.User = token
		default:
			next.Drives[drive] = token
		}
	}
	if reset != "" {
		w.Reset("files", reset)
		return c.filesStart(ctx, drives)
	}
	if kept != nil {
		next.Kept = slices.Sorted(maps.Keys(kept))
	}
	docs := slices.SortedFunc(slices.Values(slices.Concat(slices.Collect(maps.Values(pending))...)), func(a, b googleDoc) int {
		return cmp.Or(b.modified.Compare(a.modified), strings.Compare(a.id, b.id), strings.Compare(a.stream, b.stream))
	})
	exporter := googleExporter{c: c, docs: w}
	for _, doc := range docs {
		if !doc.withheld {
			err = exporter.offer(ctx, doc)
		} else if has(doc.stream, doc.id) && w.Want(doc.stream, doc.id, doc.version) {
			err = w.Drop(doc.stream, doc.id)
		}
		if err != nil {
			return nil, err
		}
	}
	return next, nil
}

// startPageToken is the token Drive's feed of drive's changes starts from
// now: the user's when drive is "". A shared drive the user is not in is
// errNoAccess.
func (c *googleClient) startPageToken(ctx context.Context, drive string) (string, error) {
	query := url.Values{"supportsAllDrives": {"true"}}
	if drive != "" {
		query.Set("driveId", drive)
	}
	target := "/drive/v3/changes/startPageToken?" + query.Encode()
	status, body, err := c.get(ctx, c.k.http, googleDrive, target)
	if err == nil {
		err = c.status(status, body, googleDrive, target)
	}
	if err != nil {
		return "", err
	}
	var answer struct{ StartPageToken string }
	if json.Unmarshal(body, &answer) != nil || answer.StartPageToken == "" {
		return "", errors.New("google /drive/v3/changes/startPageToken: the answer has no startPageToken")
	}
	return answer.StartPageToken, nil
}

// googleFeedChange is one change of a Drive feed: a shared drive's own
// (ChangeType "drive", of DriveID), or else a file's, FileID's. File is the
// file as it is now, in the trash or not, while the user can read it, even
// when the feed removed it (moved to another drive); nil once they can't.
type googleFeedChange struct {
	ChangeType string
	Removed    bool
	FileID     string `json:"fileId"`
	DriveID    string `json:"driveId"`
	File       map[string]any
}

// driveFeed reads one of Drive's change feeds from token to its end: the
// user's, or shared drive's when drive is set, passing each change to each.
// It returns the feed's next page token. A token Drive no longer takes is
// errTokenGone; a shared drive the user is no longer in is errNoAccess. As
// pages does, a later page refused or a page that is not a complete one
// fails the read.
func (c *googleClient) driveFeed(ctx context.Context, drive, token string, each func(change googleFeedChange) error) (string, error) {
	query := url.Values{"pageToken": {token}, "pageSize": {"1000"}, "includeItemsFromAllDrives": {"true"}, "supportsAllDrives": {"true"},
		"includeRemoved": {"true"}, "includeCorpusRemovals": {"true"}, "fields": {googleChangeFields}}
	if drive != "" {
		query.Set("driveId", drive)
	}
	const path = "/drive/v3/changes"
	for page := 0; ; page++ {
		if page == maxGooglePages {
			return "", fmt.Errorf("google %s: more than %d pages", path, maxGooglePages)
		}
		target := path + "?" + query.Encode()
		status, body, err := c.get(ctx, c.k.http, googleDrive, target)
		if err != nil {
			return "", err
		}
		if googlePageTokenRefused(status, body) {
			return "", refused(errTokenGone, "Drive no longer holds the changes of %s; try again", path)
		}
		if err := c.status(status, body, googleDrive, target); err != nil {
			if page > 0 && errors.Is(err, errNoAccess) {
				return "", refused(nil, "Google stopped listing %s as %s part way through; try again", path, c.who())
			}
			return "", err
		}
		var p struct {
			Changes                          []*googleFeedChange
			NextPageToken, NewStartPageToken string
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return "", fmt.Errorf("google %s: the answer is not a complete page of changes", path)
		}
		for _, change := range p.Changes {
			switch {
			case change != nil && change.ChangeType == "drive" && change.DriveID == "":
				return "", fmt.Errorf("google %s: a drive's change names no drive", path)
			case change != nil && change.ChangeType == "drive":
			case change == nil || change.FileID == "" || !change.Removed && change.File == nil:
				return "", fmt.Errorf("google %s: a change names no file", path)
			}
			if err := each(*change); err != nil {
				return "", err
			}
		}
		switch {
		case p.NextPageToken == "" && p.NewStartPageToken == "":
			return "", fmt.Errorf("google %s: the last page has no newStartPageToken", path)
		case p.NextPageToken == "":
			return p.NewStartPageToken, nil
		case p.NextPageToken == query.Get("pageToken"):
			return "", fmt.Errorf("google %s: a page gives back the token it was asked with", path)
		}
		query.Set("pageToken", p.NextPageToken)
	}
}

// googlePageTokenRefused is Drive refusing a change feed's page token, which
// it answers with a 400 naming the pageToken parameter.
func googlePageTokenRefused(status int, body []byte) bool {
	var answer struct {
		Error struct{ Errors []struct{ Location string } }
	}
	_ = json.Unmarshal(body, &answer) // an answer without errors names no parameter
	return status == http.StatusBadRequest &&
		slices.ContainsFunc(answer.Error.Errors, func(e struct{ Location string }) bool { return e.Location == "pageToken" })
}

// googleEventQuery is what every list of a calendar's events that takes or
// follows a sync token asks, the same on each, as Calendar requires:
// instances of recurring events, and cancelled ones, which a sync token's
// changes always include; with both, a deleted series is its instances.
func googleEventQuery() url.Values {
	return url.Values{"singleEvents": {"true"}, "showDeleted": {"true"}, "maxResults": {"2500"}}
}

// eventToken lists calendar's events in the window from to to, as a full
// read lists them, passing each to each, and returns the list's sync token,
// which Calendar gives on its last page, as Google's own full sync takes
// one; "" if it gave none.
func (c *googleClient) eventToken(ctx context.Context, calendar string, from, to time.Time,
	each func(id string, e map[string]any) error) (string, error) {
	query := googleEventQuery()
	query.Set("timeMin", from.Format(time.RFC3339))
	query.Set("timeMax", to.Format(time.RFC3339))
	return c.pages(ctx, googleCalendar, googleEventsPath(calendar), query, "items", each)
}

// eventChanges reads each listed calendar's events changed after its sync
// token, one page each when nothing changed; an event's last change wins. A
// cancelled event loses its rows; a changed one in the window gets its row
// and its attendees' rows in place of the ones it had, as a full read writes
// them, and in place of those an earlier copy of it in the read wrote. A changed event outside the window is left as it is, as a full read
// leaves it: the tables are windowed, so its row, if any, leaves when the
// next full read drops it, and is no delete. An event that enters the window
// unchanged, as each instance of a series does googleFutureDays before it,
// is no change: the next full read, the daily reconcile, adds it. A calendar
// the cursor doesn't hold, newly listed or refused before, or one it holds
// without a token, is listed in the window, as a full read lists it,
// cancelled events included; one whose events are refused is skipped.
//
// The event tables are reset, and read in full, when there is no cursor,
// when a calendar the cursor holds left the list or its events are refused
// (a full read leaves out its events, and their attendees have no calendar
// column to remove them by), and when Calendar no longer takes a token
// (410 Gone), whose calendar then takes a new one from its window.
func (c *googleClient) eventChanges(ctx context.Context, prev map[string]string, follow map[string]bool, w ChangeWriter) (map[string]string, error) {
	calendars, err := c.calendarList(ctx, func(string, map[string]any) error { return nil })
	if err != nil {
		return nil, err
	}
	reset := ""
	if prev == nil {
		reset = "the table has no change cursor yet"
	}
	for calendar := range prev {
		if !slices.Contains(calendars, calendar) {
			reset = "calendar " + calendar + " left the user's calendar list"
		}
	}
	from, to := googleWindow(time.Now(), c.settings.EventDays)
	// wrote are the attendee keys this read wrote of each event, by event
	// id: a later copy of the event, as a list paged while it changes shows,
	// takes them back, since DeleteWhere removes only the rows the table held
	// before the read.
	wrote := map[string][]map[string]any{}
	next := map[string]string{}
	for _, calendar := range calendars {
		each := func(id string, e map[string]any) error {
			if e["status"] == "cancelled" {
				return googleEventGone(w, follow, calendar+":"+id, wrote)
			}
			if !googleInWindow(e, from, to) {
				return nil
			}
			row, people := googleEvent(calendar, id, e)
			return googleEventChanged(w, follow, row, people, wrote)
		}
		token, held := prev[calendar]
		if token != "" {
			query := googleEventQuery()
			query.Set("syncToken", token)
			token, err := c.pages(ctx, googleCalendar, googleEventsPath(calendar), query, "items", each)
			switch {
			case err == nil:
				next[calendar] = token
				continue
			case errors.Is(err, errNoAccess):
				reset = "the user can no longer read the events of calendar " + calendar
				continue
			case !errors.Is(err, errTokenGone):
				return nil, err
			}
			reset = "Google no longer holds the changes of calendar " + calendar
		}
		token, err := c.eventToken(ctx, calendar, from, to, each)
		switch {
		case errors.Is(err, errNoAccess) && held:
			reset = "the user can no longer read the events of calendar " + calendar
			continue
		case errors.Is(err, errNoAccess):
			continue
		case err != nil:
			return nil, err
		}
		next[calendar] = token
	}
	if reset != "" {
		for _, table := range []string{"calendar_events", "event_attendees"} {
			if follow[table] {
				w.Reset(table, reset)
			}
		}
	}
	return next, nil
}

// googleEventGone removes a cancelled event's rows from the followed
// tables, the attendees of it this read wrote (wrote) included.
func googleEventGone(w ChangeWriter, follow map[string]bool, eventID string, wrote map[string][]map[string]any) error {
	if follow["calendar_events"] {
		if err := w.Delete("calendar_events", map[string]any{"event_id": eventID}); err != nil {
			return err
		}
	}
	if !follow["event_attendees"] {
		return nil
	}
	if err := w.DeleteWhere("event_attendees", "event_id", eventID); err != nil {
		return err
	}
	for _, key := range wrote[eventID] {
		if err := w.Delete("event_attendees", key); err != nil {
			return err
		}
	}
	delete(wrote, eventID)
	return nil
}

// googleEventChanged writes a changed event's rows to the followed tables,
// its attendees' in place of the ones the table held and the ones this read
// wrote of it (wrote), and records them in wrote.
func googleEventChanged(w ChangeWriter, follow map[string]bool, row map[string]any, people []map[string]any,
	wrote map[string][]map[string]any) error {
	if follow["calendar_events"] {
		if err := w.Upsert("calendar_events", row); err != nil {
			return err
		}
	}
	if !follow["event_attendees"] {
		return nil
	}
	eventID, _ := row["event_id"].(string)
	if err := w.DeleteWhere("event_attendees", "event_id", eventID); err != nil {
		return err
	}
	for _, key := range wrote[eventID] {
		if err := w.Delete("event_attendees", key); err != nil {
			return err
		}
	}
	wrote[eventID] = nil
	for _, person := range people {
		if err := w.Upsert("event_attendees", person); err != nil {
			return err
		}
		wrote[eventID] = append(wrote[eventID], map[string]any{"event_id": eventID, "email": person["email"]})
	}
	return nil
}

// googleInWindow is whether a full read's list of the window from to to
// holds event e, as Calendar filters it: it ends after from and starts
// before to. An all-day event's dates are taken as UTC days, where Calendar
// takes them in the calendar's time zone, so an event at an edge of the
// window may be in it here and not there for a day; the next full read
// keeps Calendar's. An event without its times is in no window.
func googleInWindow(e map[string]any, from, to time.Time) bool {
	at := func(field string) (time.Time, bool) {
		when, _ := e[field].(map[string]any)
		if date, ok := when["date"].(string); ok {
			t, err := time.Parse(time.DateOnly, date)
			return t, err == nil
		}
		s, _ := when["dateTime"].(string)
		t, err := time.Parse(time.RFC3339, s)
		return t, err == nil
	}
	start, okStart := at("start")
	end, okEnd := at("end")
	return okStart && okEnd && end.After(from) && start.Before(to)
}
