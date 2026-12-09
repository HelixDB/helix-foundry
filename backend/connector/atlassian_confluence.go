package connector

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Confluence Cloud's REST API v2 (/wiki/api/v2): lists page by cursor,
// following each answer's _links.next.

// errAtlassianEnough ends a list read as far as it needs.
var errAtlassianEnough = errors.New("atlassian list read far enough")

// discoverConfluence proves the account on Confluence with one space and
// marks its tables readable; a 403 or 404 there is a site where the
// account has no Confluence.
func (c *atlassianClient) discoverConfluence(ctx context.Context, conf AtlassianConfluence, readable map[string]bool) ([]Unavailable, error) {
	status, raw, err := c.do(ctx, http.MethodGet, "/wiki/api/v2/spaces", url.Values{"limit": {"1"}}, nil)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return productDenied(confluenceObjects, "this account has no access to Confluence on this site"), nil
	case status != http.StatusOK:
		return nil, atlassianRefusal(status, raw, "/wiki/api/v2/spaces")
	}
	var out []Unavailable
	if len(conf.Spaces) > 0 {
		_, missing, err := c.confluenceSpaces(ctx, conf)
		if err != nil {
			return nil, err
		}
		for _, key := range missing {
			out = append(out, Unavailable{Name: "Confluence space " + key, Reason: "the account can't view it, or no space has this key"})
		}
	}
	for _, o := range confluenceObjects {
		readable[o.name] = true
	}
	return out, nil
}

// syncConfluence writes the Confluence tables rows asks for and, with the
// pages table, offers each current page's document to docs, newest edit
// first, so the stream's cap keeps the newest.
func (c *atlassianClient) syncConfluence(ctx context.Context, conf AtlassianConfluence, rows map[string]RowWriter, docs DocumentWriter) error {
	spacesW, pagesW := rows["spaces"], rows["pages"]
	if spacesW == nil && pagesW == nil {
		return nil
	}
	spaces, _, err := c.confluenceSpaces(ctx, conf)
	if err != nil {
		return err
	}
	if spacesW != nil {
		for _, s := range spaces {
			if err := spacesW.Write(s.row); err != nil {
				return err
			}
		}
	}
	if pagesW == nil {
		return nil
	}
	var offers []*confluencePage
	// Every current page the account can view when the settings name no
	// space, else those of the spaces read, newest edit first within each
	// chunk of them.
	err = c.confluencePages(ctx, confluencePageLists(conf, spaces, "current"), func(p *confluencePage) error {
		offers = append(offers, p)
		return pagesW.Write(p.row(c.site))
	})
	if err != nil {
		return err
	}
	return c.offerPages(ctx, offers, docs)
}

// confluenceChanges deletes the pages newly in the trash or deleted, then
// writes the pages edited from prev's Since, newest first, and those
// restored from the trash since, and offers their documents. A deleted row
// takes its document with it. Trashing or restoring a page makes no new
// version, so the whole trash is listed each time, and a trash whose
// digest is prev's changes nothing, however large. Otherwise a page is
// deleted unless prev's Trashed names it, and a page Trashed names that
// the trash no longer holds is read again by id: written when it is
// current in the spaces read, and passed over when it was purged. A page
// archived or moved out of the spaces read isn't seen; the reconcile's
// full read drops it. trash is the trash listed, for the next cursor.
func (c *atlassianClient) confluenceChanges(ctx context.Context, conf AtlassianConfluence, prev atlassianCursor,
	w ChangeWriter) (trash confluenceTrash, err error) {
	spaces, _, err := c.confluenceSpaces(ctx, conf)
	if err != nil {
		return trash, err
	}
	var listed []string
	for _, query := range confluencePageLists(conf, spaces, "trashed,deleted") {
		err := c.confluenceList(ctx, "/wiki/api/v2/pages", query, func(raw json.RawMessage) error {
			var p struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(raw, &p); err != nil || p.ID == "" {
				return fmt.Errorf("atlassian /wiki/api/v2/pages: a trashed page without its id")
			}
			listed = append(listed, p.ID)
			return nil
		})
		if err != nil {
			return trash, err
		}
	}
	trash = confluenceTrash{kept: listed[:min(len(listed), atlassianTrashedKept)], digest: confluenceTrashDigest(listed)}
	var restored []string
	if trash.digest != prev.TrashDigest {
		inTrash := make(map[string]bool, len(listed))
		for _, id := range listed {
			inTrash[id] = true
		}
		deleted := make(map[string]bool, len(prev.Trashed))
		for _, id := range prev.Trashed {
			deleted[id] = true
			if !inTrash[id] {
				restored = append(restored, id)
			}
		}
		for _, id := range listed {
			if deleted[id] {
				continue
			}
			deleted[id] = true
			if err := w.Delete("pages", map[string]any{"page_id": id}); err != nil {
				return trash, err
			}
		}
	}
	var offers []*confluencePage
	written := map[string]bool{}
	err = c.confluencePages(ctx, confluencePageLists(conf, spaces, "current"), func(p *confluencePage) error {
		if p.modified.Before(prev.Since) {
			return errAtlassianEnough
		}
		offers = append(offers, p)
		written[p.ID] = true
		return w.Upsert("pages", p.row(c.site))
	})
	if err != nil {
		return trash, err
	}
	// A page restored and edited since was written above.
	restored = slices.DeleteFunc(restored, func(id string) bool { return written[id] })
	var lists []url.Values
	for ids := range slices.Chunk(restored, confluenceIDChunk) {
		query := url.Values{"limit": {strconv.Itoa(confluencePageSize)}, "status": {"current"}, "id": {strings.Join(ids, ",")}}
		lists = append(lists, query)
	}
	err = c.confluencePages(ctx, lists, func(p *confluencePage) error {
		if len(conf.Spaces) > 0 && !slices.ContainsFunc(spaces, func(s confluenceSpace) bool { return s.id == p.SpaceID }) {
			return nil
		}
		offers = append(offers, p)
		return w.Upsert("pages", p.row(c.site))
	})
	if err != nil {
		return trash, err
	}
	return trash, c.offerPages(ctx, offers, w)
}

// confluenceTrash is the trash a change read listed, for the next one's
// cursor: kept, the pages it holds (at most atlassianTrashedKept, in the
// order listed), and digest, the whole of it (confluenceTrashDigest).
type confluenceTrash struct {
	kept   []string
	digest string
}

// confluenceTrashDigest is a trash's pages as one value, whatever order
// they were listed in: the hex SHA-256 of their sorted ids, one a line.
func confluenceTrashDigest(ids []string) string {
	sum := sha256.Sum256([]byte(strings.Join(slices.Compact(slices.Sorted(slices.Values(ids))), "\n")))
	return hex.EncodeToString(sum[:])
}

// confluenceSpace is a space the account can view, and its row.
type confluenceSpace struct {
	id, key string
	row     map[string]any
}

// confluenceSpaces lists the spaces the account can view, keeping those
// the settings name, if any; missing are the keys named it can't view.
func (c *atlassianClient) confluenceSpaces(ctx context.Context, conf AtlassianConfluence) (spaces []confluenceSpace, missing []string, err error) {
	query := url.Values{"limit": {strconv.Itoa(confluencePageSize)}}
	err = c.confluenceList(ctx, "/wiki/api/v2/spaces", query, func(raw json.RawMessage) error {
		var v map[string]any
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("decode confluence space: %w", err)
		}
		s := confluenceSpace{id: jiraString(v, "id"), key: jiraString(v, "key")}
		if s.id == "" || s.key == "" {
			return fmt.Errorf("atlassian /wiki/api/v2/spaces: a space without its id or key")
		}
		if len(conf.Spaces) > 0 && !slices.Contains(conf.Spaces, s.key) {
			return nil
		}
		s.row = map[string]any{"space_id": s.id, "key": s.key, "name": v["name"], "type": v["type"], "status": v["status"],
			"author_id": v["authorId"], "homepage_id": v["homepageId"], "created_at": atlassianTime(v["createdAt"]),
			"url": c.site + "/wiki/spaces/" + url.PathEscape(s.key)}
		spaces = append(spaces, s)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	for _, key := range conf.Spaces {
		if !slices.ContainsFunc(spaces, func(s confluenceSpace) bool { return s.key == key }) {
			missing = append(missing, key)
		}
	}
	return spaces, missing, nil
}

// confluencePage is a listed page: its metadata and current version.
type confluencePage struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	Title      string `json:"title"`
	SpaceID    string `json:"spaceId"`
	ParentID   string `json:"parentId"`
	ParentType string `json:"parentType"`
	AuthorID   string `json:"authorId"`
	OwnerID    string `json:"ownerId"`
	CreatedAt  string `json:"createdAt"`
	Version    struct {
		Number    int    `json:"number"`
		CreatedAt string `json:"createdAt"`
		AuthorID  string `json:"authorId"`
	} `json:"version"`
	Links struct {
		WebUI string `json:"webui"`
	} `json:"_links"`
	// modified is the current version's time: the page's last edit.
	modified time.Time
}

// confluencePages passes each page the lists of queries read to each, in
// the order listed. each may end a list with errAtlassianEnough.
func (c *atlassianClient) confluencePages(ctx context.Context, queries []url.Values, each func(*confluencePage) error) error {
	for _, query := range queries {
		err := c.confluenceList(ctx, "/wiki/api/v2/pages", query, func(raw json.RawMessage) error {
			p := &confluencePage{}
			if err := json.Unmarshal(raw, p); err != nil {
				return fmt.Errorf("decode confluence page: %w", err)
			}
			modified, ok := parseAtlassianTime(p.Version.CreatedAt)
			if p.ID == "" || p.Version.Number < 1 || !ok {
				return fmt.Errorf("atlassian /wiki/api/v2/pages: a page without its id or version")
			}
			p.modified = modified
			return each(p)
		})
		if err != nil && !errors.Is(err, errAtlassianEnough) {
			return err
		}
	}
	return nil
}

// confluencePageLists are the queries of the page lists that read the
// pages of status (one, or several joined by commas), newest edit first:
// one of every page the account can view when the settings name no space,
// else one per chunk of the spaces read.
func confluencePageLists(conf AtlassianConfluence, spaces []confluenceSpace, status string) []url.Values {
	chunks := [][]confluenceSpace{nil}
	if len(conf.Spaces) > 0 {
		chunks = slices.Collect(slices.Chunk(spaces, confluenceSpaceChunk))
	}
	var out []url.Values
	for _, chunk := range chunks {
		query := url.Values{"limit": {strconv.Itoa(confluencePageSize)}, "status": {status}, "sort": {"-modified-date"}}
		if chunk != nil {
			ids := make([]string, len(chunk))
			for i, s := range chunk {
				ids[i] = s.id
			}
			query.Set("space-id", strings.Join(ids, ","))
		}
		out = append(out, query)
	}
	return out
}

// row is the page's row in the pages table.
func (p *confluencePage) row(site string) map[string]any {
	orNil := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	return map[string]any{"page_id": p.ID, "space_id": orNil(p.SpaceID), "title": p.Title, "parent_id": orNil(p.ParentID),
		"parent_type": orNil(p.ParentType), "status": p.Status, "author_id": orNil(p.AuthorID), "owner_id": orNil(p.OwnerID),
		"created_at": atlassianTime(p.CreatedAt), "version": p.Version.Number, "modified_at": p.modified.Format(time.RFC3339Nano),
		"modified_by_id": orNil(p.Version.AuthorID), "url": p.url(site)}
}

// url is the page as people open it: its web UI path on the site.
func (p *confluencePage) url(site string) string {
	if strings.HasPrefix(p.Links.WebUI, "/") {
		return site + "/wiki" + p.Links.WebUI
	}
	return site + "/wiki/pages/viewpage.action?pageId=" + url.QueryEscape(p.ID)
}

// version is the page's document's version: a render revision, to bump
// whenever confluenceMarkdown changes, then the page's version number,
// which every edit and rename moves.
func (p *confluencePage) version() string { return "1|" + strconv.Itoa(p.Version.Number) }

// offerPages offers each page's document to docs, newest edit first (ties
// by id), and Puts those it wants: the page's title as a heading, then its
// body as Markdown. A page whose body has no text, or that is gone by the
// time its body is read, has no document: Drop takes back the one held.
func (c *atlassianClient) offerPages(ctx context.Context, pages []*confluencePage, docs DocumentWriter) error {
	slices.SortStableFunc(pages, func(a, b *confluencePage) int {
		return cmp.Or(b.modified.Compare(a.modified), cmp.Compare(a.ID, b.ID))
	})
	stream := confluencePagesStream.Name
	for _, p := range pages {
		if !docs.Want(stream, p.ID, p.version()) {
			continue
		}
		path := "/wiki/api/v2/pages/" + url.PathEscape(p.ID)
		status, raw, err := c.do(ctx, http.MethodGet, path, url.Values{"body-format": {"storage"}}, nil)
		switch {
		case err != nil:
			return err
		case status == http.StatusNotFound || status == http.StatusForbidden:
			if err := docs.Drop(stream, p.ID); err != nil {
				return err
			}
			continue
		case status != http.StatusOK:
			return atlassianRefusal(status, raw, path)
		}
		var page struct {
			Body struct {
				Storage *struct {
					Value string `json:"value"`
				} `json:"storage"`
			} `json:"body"`
		}
		if err := json.Unmarshal(raw, &page); err != nil || page.Body.Storage == nil {
			return fmt.Errorf("atlassian %s: a page without its storage body", path)
		}
		markdown, err := confluenceMarkdown(page.Body.Storage.Value, c.site)
		if err != nil {
			return fmt.Errorf("confluence page %s: %w", p.ID, err)
		}
		if strings.TrimSpace(markdown) == "" {
			if err := docs.Drop(stream, p.ID); err != nil {
				return err
			}
			continue
		}
		title := cmp.Or(strings.Join(strings.Fields(p.Title), " "), "Untitled page")
		doc := Document{ExternalID: p.ID, Version: p.version(), At: p.modified, Title: title, URL: p.url(c.site),
			Text: []byte("# " + title + "\n\n" + markdown + "\n")}
		if err := docs.Put(ctx, stream, doc); err != nil {
			return err
		}
	}
	return nil
}

// confluenceList passes each result of a v2 list to each, page by page,
// following _links.next while it stays on the same list. A page without
// its results fails the read.
func (c *atlassianClient) confluenceList(ctx context.Context, path string, query url.Values, each func(json.RawMessage) error) error {
	list := path
	for page := 0; ; page++ {
		if page == maxAtlassianPages {
			return fmt.Errorf("atlassian %s: more than %d pages", list, maxAtlassianPages)
		}
		var resp struct {
			Results []json.RawMessage `json:"results"`
			Links   struct {
				Next string `json:"next"`
			} `json:"_links"`
		}
		if err := c.get(ctx, path, query, &resp); err != nil {
			return err
		}
		if resp.Results == nil {
			return fmt.Errorf("atlassian %s: a page without its results", list)
		}
		for _, raw := range resp.Results {
			if err := each(raw); err != nil {
				return err
			}
		}
		if resp.Links.Next == "" {
			return nil
		}
		next, err := url.Parse(resp.Links.Next)
		if err != nil || next.Scheme != "" || next.Host != "" || next.Path != list {
			return fmt.Errorf("atlassian %s: a next link off the list, %q", list, resp.Links.Next)
		}
		path, query = next.Path, next.Query()
	}
}
