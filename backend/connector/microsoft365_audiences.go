package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/config"
)

// The items a Microsoft 365 connector shares are its documents' files, by
// file_id: SharePoint and OneDrive share item by item, a file inheriting its
// folder's sharing unless it was shared on its own, and Graph gives each
// file's permissions as they apply to it, inherited ones included.

// m365TableRows are how each table tells its rows' file: files by file_id,
// which is the item. users, groups and their members are the directory,
// which every member of the tenant may read, and no guest.
var m365TableRows = map[string]access.RowRule{
	"files":         access.ItemRows("file_id"),
	"users":         access.DirectoryRows(),
	"groups":        access.DirectoryRows(),
	"group_members": access.DirectoryRows(),
}

// TableRows is how a table tells its rows' file (m365TableRows); none for
// sites, drives and lists, which only full readers read.
func (k *m365Kind) TableRows(table string) access.RowRule { return m365TableRows[table] }

// ItemOfDocument is a document's file: its external id is its file_id.
func (k *m365Kind) ItemOfDocument(stream, externalID string) (string, bool) {
	drive, item, found := strings.Cut(externalID, ":")
	if !found || drive == "" || item == "" || !slices.Contains([]string{m365FilesStream.Name, m365FileTextsStream.Name,
		m365OneDriveStream.Name, m365OneDriveTextsStream.Name}, stream) {
		return "", false
	}
	return externalID, true
}

// m365Permission is one of a drive item's permissions: whom it is granted
// to, or a sharing link and whom that names.
type m365Permission struct {
	GrantedToV2           *m365IdentitySet  `json:"grantedToV2"`
	GrantedToIdentitiesV2 []m365IdentitySet `json:"grantedToIdentitiesV2"`
	Link                  *struct {
		Scope string `json:"scope"`
	} `json:"link"`
}

// Audiences reads the tenant's people and who each file the document
// streams may hold is shared with. People are the directory's enabled
// users, by mail, else user principal name, guests (userType Guest) marked.
// The files are those a full read offers, newest first, up to the most a
// stream may keep (config.MaxDocumentsPerStream), so every file a stream
// holds is among them; each one's permissions are read in batches.
//
// A file shared by a link to anyone, or to the organization, is shared with
// everyone; else with the people its permissions name: users by their
// directory id or email, Entra groups (and a site user that is one) by
// their members, transitively, a group's owners too when the claim is its
// owners', and SharePoint's own site groups, by the members and owners of
// the Microsoft 365 group the drive belongs to. "Everyone" and "Everyone
// except external users" are everyone. A site group of a site no Microsoft
// 365 group owns can't be read through Graph: it shares with no one, so only
// full readers read what it alone is shared with. A file gone since it was
// listed stays unknown.
func (k *m365Kind) Audiences(ctx context.Context, src Source) (Audiences, error) {
	c, err := k.client(src)
	if err != nil {
		return Audiences{}, err
	}
	users, err := c.users(ctx)
	if errors.Is(err, errM365Denied) {
		return Audiences{}, refused(err, "following who each file is shared with needs the %s application permission; grant it with admin consent", m365UsersPermission)
	}
	if err != nil {
		return Audiences{}, err
	}
	r := m365Sharing{c: c, emails: map[string]Email{}, groups: map[string][]Email{}}
	a := Audiences{People: map[Email]Person{}, Items: map[string]Audience{}}
	for _, u := range users {
		email, ok := ParseEmail(cmp.Or(u.Mail, u.UserPrincipalName))
		if !ok || u.AccountEnabled != nil && !*u.AccountEnabled {
			continue
		}
		r.emails[u.ID] = email
		a.People[email] = Person{Guest: a.People[email].Guest || u.UserType == "Guest"}
	}
	sites, _, err := c.sites(ctx)
	if err != nil {
		return Audiences{}, err
	}
	drives, err := c.drives(ctx, sites, users)
	if err != nil {
		return Audiences{}, err
	}
	type file struct {
		drive m365Drive
		doc   m365Doc
	}
	var files []file
	for _, drive := range drives {
		_, err := c.driveItems(ctx, drive, func(it m365Item, path any) error {
			if doc := m365DocOf(drive, it, path); doc != nil && !doc.withheld {
				files = append(files, file{drive, *doc})
			}
			return nil
		})
		if err != nil && !errors.Is(err, errM365Gone) {
			return Audiences{}, err
		}
	}
	slices.SortStableFunc(files, func(a, b file) int { return b.doc.modified.Compare(a.doc.modified) })
	kept := map[string]int{}
	files = slices.DeleteFunc(files, func(f file) bool {
		kept[f.doc.stream]++
		return kept[f.doc.stream] > config.MaxDocumentsPerStream
	})
	targets := make([]string, len(files))
	for i, f := range files {
		targets[i] = "/drives/" + url.PathEscape(f.doc.drive) + "/items/" + url.PathEscape(f.doc.item) + "/permissions"
	}
	err = c.batch(ctx, targets, func(i, status int, body json.RawMessage) error {
		switch err := c.status(status, body, "who a file is shared with", m365FilesPermission); {
		case errors.Is(err, errM365Gone):
			return nil
		case err != nil:
			return err
		}
		var page struct {
			Value []m365Permission `json:"value"`
			Next  string           `json:"@odata.nextLink"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("microsoft365 %s: the answer is not a list of permissions", targets[i])
		}
		if page.Next != "" {
			_, err := c.pages(ctx, page.Next, "who a file is shared with", m365FilesPermission, func(raw json.RawMessage) error {
				var p m365Permission
				if err := json.Unmarshal(raw, &p); err != nil {
					return fmt.Errorf("microsoft365 %s: a permission is malformed", targets[i])
				}
				page.Value = append(page.Value, p)
				return nil
			})
			if errors.Is(err, errM365Gone) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		audience, err := r.audience(ctx, files[i].drive, page.Value)
		if err == nil {
			a.Items[files[i].doc.id] = audience
		}
		return err
	})
	if err != nil {
		return Audiences{}, err
	}
	return a, nil
}

// m365Sharing reads whom permissions name: users' emails by their directory
// id, and each group's members as first read.
type m365Sharing struct {
	c      *m365Client
	emails map[string]Email
	groups map[string][]Email // by id, then "+owners" for a group with its owners
}

// m365Everyone are the claims SharePoint grants every member of the tenant
// by: "Everyone except external users" and "Everyone".
var m365Everyone = []string{"spo-grid-all-users", "c:0(.s|true"}

// audience is who perms share a file of drive with.
func (s *m365Sharing) audience(ctx context.Context, drive m365Drive, perms []m365Permission) (Audience, error) {
	var members []Email
	for _, p := range perms {
		if p.Link != nil && (p.Link.Scope == "anonymous" || p.Link.Scope == "organization") {
			return EveryoneAudience(), nil
		}
		grantees := p.GrantedToIdentitiesV2
		if p.GrantedToV2 != nil {
			grantees = append(grantees, *p.GrantedToV2)
		}
		for _, g := range grantees {
			var group string
			owners := false
			switch {
			case g.User != nil:
				if email, ok := s.emails[g.User.ID]; ok {
					members = append(members, email)
				} else if email, ok := ParseEmail(g.User.Email); ok {
					members = append(members, email)
				}
				continue
			case g.Group != nil:
				group = g.Group.ID
			case g.SiteUser != nil:
				login := strings.ToLower(g.SiteUser.LoginName)
				if slices.ContainsFunc(m365Everyone, func(claim string) bool { return strings.Contains(login, claim) }) {
					return EveryoneAudience(), nil
				}
				// A user's claim ends with their sign-in name; a Microsoft 365
				// group's (federateddirectoryclaimprovider) or a security group's
				// (c:0t.c|tenant|) with its id, and _o for its owners.
				claim := login[strings.LastIndexByte(login, '|')+1:]
				if !strings.Contains(login, "federateddirectoryclaimprovider|") && !strings.Contains(login, "c:0t.c|tenant|") {
					if email, ok := ParseEmail(cmp.Or(g.SiteUser.Email, claim)); ok {
						members = append(members, email)
					}
					continue
				}
				group, owners = strings.CutSuffix(claim, "_o")
			case g.SiteGroup != nil && drive.Owner.Group != nil:
				group, owners = drive.Owner.Group.ID, true
			default:
				continue
			}
			emails, err := s.group(ctx, group, owners)
			if err != nil {
				return Audience{}, err
			}
			members = append(members, emails...)
		}
	}
	return MembersAudience(members...), nil
}

// group is the users in group, transitively, and its owners with owners:
// each by their directory email, else the address Graph gives. A group gone
// has none.
func (s *m365Sharing) group(ctx context.Context, id string, owners bool) ([]Email, error) {
	key := id
	if owners {
		key += "+owners"
	}
	if emails, ok := s.groups[key]; ok {
		return emails, nil
	}
	var emails []Email
	read := func(relation string) error {
		_, err := s.c.pages(ctx, "/groups/"+url.PathEscape(id)+"/"+relation+"/microsoft.graph.user?$top=999&$select=id,mail,userPrincipalName",
			"the members of group "+id, m365GroupsPermission, func(raw json.RawMessage) error {
				var u m365User
				if err := json.Unmarshal(raw, &u); err != nil || u.ID == "" {
					return fmt.Errorf("microsoft365 group %s: a member has no id", id)
				}
				if email, ok := s.emails[u.ID]; ok {
					emails = append(emails, email)
				} else if email, ok := ParseEmail(cmp.Or(u.Mail, u.UserPrincipalName)); ok {
					emails = append(emails, email)
				}
				return nil
			})
		if errors.Is(err, errM365Gone) {
			return nil
		}
		if errors.Is(err, errM365Denied) {
			return refused(err, "following who each file is shared with needs the %s application permission, to read groups' members; "+
				"grant it with admin consent", m365GroupsPermission)
		}
		return err
	}
	if err := read("transitiveMembers"); err != nil {
		return nil, err
	}
	if owners {
		if err := read("owners"); err != nil {
			return nil, err
		}
	}
	s.groups[key] = emails
	return emails, nil
}
