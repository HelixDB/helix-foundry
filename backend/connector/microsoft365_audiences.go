package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/config"
)

// The items a Microsoft 365 connector shares are its documents' files, by
// file_id: SharePoint and OneDrive share item by item, a file inheriting its
// folder's sharing unless it was shared on its own, and Graph gives each
// file's permissions as they apply to it, inherited ones included. With
// Teams on, its teams and channels are items too, by id: a team is shared
// with its members, a standard channel with its team's, and a private or
// shared channel with its own. None of their ids is another's or a
// file_id: a team's is a GUID, a channel's "19:…@thread…", a file_id
// "<drive>:<item>" with a drive id "b!…".

// m365TableRows are how each table tells its rows' item: files by file_id;
// teams and their members by team_id; channels and their members by
// channel_id, and their messages and days by their keys' "<channel>|".
// users, groups and their members are the directory, which every member of
// the tenant may read, and no guest.
var m365TableRows = map[string]access.RowRule{
	"files":           access.ItemRows("file_id"),
	"users":           access.DirectoryRows(),
	"groups":          access.DirectoryRows(),
	"group_members":   access.DirectoryRows(),
	"teams":           access.ItemRows("team_id"),
	"team_members":    access.ItemRows("team_id"),
	"channels":        access.ItemRows("channel_id"),
	"channel_members": access.ItemRows("channel_id"),
	"messages":        access.ItemPrefixRows("message_id", "|"),
	"channel_days":    access.ItemPrefixRows("channel_day_id", "|"),
}

// TableRows is how a table tells its rows' item (m365TableRows); none for
// sites, drives and lists, which only full readers read.
func (k *m365Kind) TableRows(table string) access.RowRule { return m365TableRows[table] }

// ItemOfDocument is a document's item: a file's external id is its
// file_id, and a Teams day's "<channel>|<day>" names its channel.
func (k *m365Kind) ItemOfDocument(doc access.DocumentRef) (string, bool) {
	if doc.Stream == m365TeamsStream.Name {
		channel, day, found := strings.Cut(doc.ExternalID, "|")
		if !found || channel == "" || day == "" {
			return "", false
		}
		return channel, true
	}
	drive, item, found := strings.Cut(doc.ExternalID, ":")
	if !found || drive == "" || item == "" || !slices.Contains([]string{m365FilesStream.Name, m365FileTextsStream.Name,
		m365OneDriveStream.Name, m365OneDriveTextsStream.Name}, doc.Stream) {
		return "", false
	}
	return doc.ExternalID, true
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
// A file shared by a link to anyone is shared with everyone; else with the
// people its permissions name: users by their directory id or email, Entra
// groups (and a site user that is one) by their members, transitively, or
// only its owners when the claim is its owners' (_o), and the people a link
// to the organization or to chosen people names (an organization link's
// are those who have opened it: SharePoint lets no one else in by it).
// SharePoint's own site groups can't be read through Graph: on a site a
// Microsoft 365 group owns, the site's Owners group ("<group> Owners") is
// the group's owners and its Members group ("<group> Members") its members
// and owners, as SharePoint connects them; any other site group, or one of a
// site no group owns, shares with no one, so only full readers read what it
// alone is shared with. "Everyone" and "Everyone except external users" are
// everyone. A disabled directory user is no one, however a permission names
// them. A file gone since it was listed stays unknown. With Teams on, the
// teams and channels are read too (teamsAudiences).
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
	r := m365Sharing{c: c, emails: map[string]Email{}, known: map[string]bool{}, disabled: map[Email]bool{}, groups: map[string][]Email{}}
	a := Audiences{People: map[Email]Person{}, Items: map[string]Audience{}}
	for _, u := range users {
		r.known[u.ID] = true
		email, ok := ParseEmail(cmp.Or(u.Mail, u.UserPrincipalName))
		if u.AccountEnabled != nil && !*u.AccountEnabled {
			for _, address := range []string{u.Mail, u.UserPrincipalName} {
				if e, ok := ParseEmail(address); ok {
					r.disabled[e] = true
				}
			}
			continue
		}
		if !ok {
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
	skipping := m365Skipping{what: "drives"}
	for _, drive := range drives {
		_, err := c.driveItems(ctx, drive, func(it m365Item, path any) error {
			if doc := m365DocOf(drive, it, path); doc != nil && !doc.withheld {
				files = append(files, file{drive, *doc})
			}
			return nil
		})
		if err != nil && !errors.Is(err, errM365Gone) && !skipping.skip(err) {
			return Audiences{}, err
		}
	}
	if err := skipping.done(ctx, len(drives)); err != nil {
		return Audiences{}, err
	}
	slices.SortStableFunc(files, func(a, b file) int { return b.doc.modified.Compare(a.doc.modified) })
	kept := map[string]int{}
	files = slices.DeleteFunc(files, func(f file) bool {
		kept[f.doc.stream]++
		return kept[f.doc.stream] > config.MaxDocumentsPerStream
	})
	targets := make([]string, len(files))
	for i, f := range files {
		targets[i] = "/drives/" + m365Escape(f.doc.drive) + "/items/" + m365Escape(f.doc.item) + "/permissions"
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
	if c.settings.Teams {
		if err := r.teamsAudiences(ctx, a); err != nil {
			return Audiences{}, err
		}
	}
	return a, nil
}

// teamsAudiences adds who each team the Teams package is in, and each of
// its channels, is shared with: a team with its members, a standard
// channel with its team's, and a private or shared channel with its own,
// all of them (allMembers: a shared channel's direct members and the
// members of the teams it is shared with). Members are named as person
// names them: a disabled user is no one, and one with no email is left
// out. A team or channel whose members are refused (the app isn't in it)
// or gone since it was listed stays unknown, so only full readers read it,
// and so do all the teams when the app can't list them.
func (s *m365Sharing) teamsAudiences(ctx context.Context, a Audiences) error {
	l, err := s.c.teamsListing(ctx)
	if err != nil || l.why != "" {
		return err
	}
	read := func(target, what, need string) ([]Email, bool, error) {
		var emails []Email
		_, err := s.c.pages(ctx, target, what, need, func(raw json.RawMessage) error {
			var m m365Member
			if err := json.Unmarshal(raw, &m); err != nil {
				return fmt.Errorf("microsoft365 %s: a member is malformed", what)
			}
			if email, ok := s.person(m.UserID, m.Email); ok {
				emails = append(emails, email)
			}
			return nil
		})
		switch {
		case errors.Is(err, errM365Denied), errors.Is(err, errM365Gone):
			return nil, false, nil
		case err != nil:
			return nil, false, err
		}
		return emails, true, nil
	}
	teams := map[string]Audience{}
	for _, t := range l.teams {
		members, ok, err := read("/teams/"+m365Escape(t.ID)+"/members?$top=999", "the members of team "+t.name(), m365TeamMembersRSC)
		if err != nil {
			return err
		}
		if ok {
			teams[t.ID] = MembersAudience(members...)
			a.Items[t.ID] = teams[t.ID]
		}
	}
	for _, ch := range l.channels {
		if ch.standard() {
			if audience, ok := teams[ch.team.ID]; ok {
				a.Items[ch.ID] = audience
			}
			continue
		}
		members, ok, err := read(ch.path()+"/allMembers", "the members of channel "+ch.name(), m365ChannelMembersRSC)
		if err != nil {
			return err
		}
		if ok {
			a.Items[ch.ID] = MembersAudience(members...)
		}
	}
	return nil
}

// m365Sharing reads whom permissions name: users' emails by their directory
// id, and each group's members and owners as first read.
type m365Sharing struct {
	c *m365Client
	// emails are the enabled directory users' emails by id; known every
	// directory user's id, and disabled the addresses of those disabled.
	emails   map[string]Email
	known    map[string]bool
	disabled map[Email]bool
	groups   map[string][]Email // by id and relation (m365GroupRelation)
}

// m365GroupRelation is whom of a group a permission names.
type m365GroupRelation int

const (
	m365GroupMembers m365GroupRelation = iota + 1
	m365GroupOwners
	m365GroupMembersAndOwners
)

// person is the email of a user named by directory id and, for one outside
// the directory, the addresses Graph gives: none for a disabled user, or one
// the directory lists without an email.
func (s *m365Sharing) person(id string, addresses ...string) (Email, bool) {
	if email, ok := s.emails[id]; ok {
		return email, true
	}
	if id != "" && s.known[id] {
		return Email{}, false
	}
	email, ok := ParseEmail(cmp.Or(addresses...))
	return email, ok && !s.disabled[email]
}

// m365Everyone are the claims SharePoint grants every member of the tenant
// by: "Everyone except external users" and "Everyone".
var m365Everyone = []string{"spo-grid-all-users", "c:0(.s|true"}

// audience is who perms share a file of drive with.
func (s *m365Sharing) audience(ctx context.Context, drive m365Drive, perms []m365Permission) (Audience, error) {
	var members []Email
	for _, p := range perms {
		if p.Link != nil && p.Link.Scope == "anonymous" {
			return EveryoneAudience(), nil
		}
		grantees := p.GrantedToIdentitiesV2
		if p.GrantedToV2 != nil {
			grantees = append(grantees, *p.GrantedToV2)
		}
		for _, g := range grantees {
			var group string
			relation := m365GroupMembers
			switch {
			case g.User != nil:
				if email, ok := s.person(g.User.ID, g.User.Email); ok {
					members = append(members, email)
				}
				continue
			case g.Group != nil && (g.SiteUser == nil || !strings.HasSuffix(strings.ToLower(g.SiteUser.LoginName), "_o")):
				group = g.Group.ID
			case g.SiteUser != nil:
				// Graph names a Microsoft 365 group's owners claim by its group
				// too ({group: {id: <group>, displayName: "<group> Owners"},
				// siteUser: {loginName: "…|<group>_o"}}, as a live tenant lists
				// it on every file of the group's site): its claim says it is
				// the owners alone.
				login := strings.ToLower(g.SiteUser.LoginName)
				if slices.ContainsFunc(m365Everyone, func(claim string) bool { return strings.Contains(login, claim) }) {
					return EveryoneAudience(), nil
				}
				// A user's claim ends with their sign-in name; a Microsoft 365
				// group's (federateddirectoryclaimprovider) or a security group's
				// (c:0t.c|tenant|) with its id, and _o for its owners.
				claim := login[strings.LastIndexByte(login, '|')+1:]
				if !strings.Contains(login, "federateddirectoryclaimprovider|") && !strings.Contains(login, "c:0t.c|tenant|") {
					if email, ok := s.person("", g.SiteUser.Email, claim); ok {
						members = append(members, email)
					}
					continue
				}
				var owners bool
				if group, owners = strings.CutSuffix(claim, "_o"); owners {
					relation = m365GroupOwners
				}
			case g.SiteGroup != nil && drive.Owner.Group != nil:
				// Graph names a group site's drive's owner by the group's owners
				// claim, "<group> Owners", as a live tenant does, while the
				// site's own groups are named after the group.
				name := cmp.Or(g.SiteGroup.DisplayName, g.SiteGroup.LoginName)
				owner := strings.TrimSuffix(drive.Owner.Group.DisplayName, " Owners")
				switch {
				case owner == "":
					continue
				case strings.EqualFold(name, owner+" Owners"):
					relation = m365GroupOwners
				case strings.EqualFold(name, owner+" Members"):
					relation = m365GroupMembersAndOwners
				default:
					continue
				}
				group = drive.Owner.Group.ID
			default:
				continue
			}
			emails, err := s.group(ctx, group, relation)
			if err != nil {
				return Audience{}, err
			}
			members = append(members, emails...)
		}
	}
	return MembersAudience(members...), nil
}

// group is whom of group relation names: its users, transitively, its
// owners, or both; each read once. A group gone has none.
func (s *m365Sharing) group(ctx context.Context, id string, relation m365GroupRelation) ([]Email, error) {
	switch relation {
	case m365GroupMembers:
		return s.read(ctx, id, "transitiveMembers")
	case m365GroupOwners:
		return s.read(ctx, id, "owners")
	}
	members, err := s.read(ctx, id, "transitiveMembers")
	if err != nil {
		return nil, err
	}
	owners, err := s.read(ctx, id, "owners")
	return append(slices.Clone(members), owners...), err
}

// read is the users of group id's relation (transitiveMembers or owners),
// each as person words them, read once.
func (s *m365Sharing) read(ctx context.Context, id, relation string) ([]Email, error) {
	key := id + "/" + relation
	if emails, ok := s.groups[key]; ok {
		return emails, nil
	}
	var emails []Email
	_, err := s.c.pages(ctx, "/groups/"+m365Escape(id)+"/"+relation+"/microsoft.graph.user?$top=999&$select=id,mail,userPrincipalName",
		"the members of group "+id, m365GroupsPermission, func(raw json.RawMessage) error {
			var u m365User
			if err := json.Unmarshal(raw, &u); err != nil || u.ID == "" {
				return fmt.Errorf("microsoft365 group %s: a member has no id", id)
			}
			if email, ok := s.person(u.ID, u.Mail, u.UserPrincipalName); ok {
				emails = append(emails, email)
			}
			return nil
		})
	switch {
	case errors.Is(err, errM365Gone):
	case errors.Is(err, errM365Denied):
		return nil, refused(err, "following who each file is shared with needs the %s application permission, to read groups' members; "+
			"grant it with admin consent", m365GroupsPermission)
	case err != nil:
		return nil, err
	}
	s.groups[key] = emails
	return emails, nil
}
