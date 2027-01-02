package connector

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/base"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/commonmark"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/strikethrough"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/table"
	xhtml "golang.org/x/net/html"

	"github.com/helixdb/helix-foundry/backend/config"
)

// Microsoft Teams, which a microsoft365 connector reads when its settings
// turn Teams on, through the same app registration and client.
//
// Access is the customer's own: Graph's tenant-wide permission to read every
// channel's messages (ChannelMessage.Read.All) is a protected API Microsoft
// approves app by app, so Foundry asks for none. The app lists the tenant's
// teams with one tenant-wide application permission (Team.ReadBasic.All,
// which reads a team's name, description and visibility only), and reads a
// team under resource-specific consent (RSC): its Teams package, which the
// site builds from the app's client ID, declares the RSC application
// permissions below, and a team owner or admin adds it to each team to
// read. Adding it to a team grants them on that team and its standard
// channels; a private or shared channel also needs the app added to it.
// Without the package in a team, every RSC read of it is refused (403),
// which is how a read tells which teams and channels it may read.
//
// A read covers the standard, private and shared channels of each team the
// app is in, and their messages and replies; not chats, meetings'
// transcripts or files (a channel's files are in its team's SharePoint
// site, which the connector reads as SharePoint).

const (
	// m365TeamsPermission lists the tenant's teams: the one tenant-wide
	// application permission Teams needs, granted with admin consent.
	m365TeamsPermission = "Team.ReadBasic.All"
	// The RSC application permissions the Teams package declares, as the
	// Teams manifest names them (the site's TEAMS_RSC, teams-package.ts):
	// each read of a team or channel needs one.
	m365ChannelsRSC       = "ChannelSettings.Read.Group" // a team's channels
	m365MessagesRSC       = "ChannelMessage.Read.Group"  // a channel's messages and replies
	m365TeamRSC           = "TeamSettings.Read.Group"    // a team's settings: its link, creation and archive state
	m365TeamMembersRSC    = "TeamMember.Read.Group"      // a team's members
	m365ChannelMembersRSC = "ChannelMember.Read.Group"   // a private or shared channel's members
	// m365TeamsApp is the name the Teams package gives the app in Teams.
	m365TeamsApp = "Helix Foundry"
	// m365TeamsHistoryDays is how many UTC days before today a read keeps
	// of each channel, and today.
	m365TeamsHistoryDays = 90
	// m365TeamsPage is the most messages Graph lists a page of a channel's
	// messages or a thread's replies.
	m365TeamsPage = "50"
	// m365TeamsExpanded is the most replies $expand=replies gives a message:
	// a thread with that many is listed in full through its replies.
	m365TeamsExpanded = 200
	// m365TeamsMessageOverhead is what a kept message costs beyond its text.
	m365TeamsMessageOverhead = 256
	// m365TeamsNamed is how many teams or channels a warning names.
	m365TeamsNamed = 5
)

// m365TeamsTextBudget bounds the document text one read holds until it
// offers the days: past it, the least recently active days' texts are
// dropped, and those days are left for a later read. Tests lower it.
var m365TeamsTextBudget = 64 << 20

// m365TeamsDayBytes bounds one day's document: the most
// foundry.documents.max_bytes may be, past which the syncer cuts it. Tests
// lower it.
var m365TeamsDayBytes = config.MaxDocumentBytes

// m365Now is the clock the Teams window is counted from. Tests set it.
var m365Now = time.Now

var m365TeamsObjects = []saasTable{
	// The teams the app's Teams package was added to.
	{"teams", "team_id"},
	// Keyed by (team_id, user_id) in Discover.
	{"team_members", "team_id"},
	// Every channel of those teams: standard, private and shared.
	{"channels", "channel_id"},
	// The members of each private and shared channel the app was added to,
	// keyed by (channel_id, user_id); a standard channel's are its team's.
	{"channel_members", "channel_id"},
	// Every message and reply of each thread started in the window, of
	// each channel the app reads, but deleted ones and Teams' own events.
	{"messages", "message_id"},
	// Each channel's UTC days with threads started on them.
	{"channel_days", "channel_day_id"},
}

var m365TeamsForeignKeys = map[string][]ForeignKey{
	"team_members":    {foreignKey("team_id", "teams", "team_id"), foreignKey("user_id", "users", "user_id")},
	"channels":        {foreignKey("team_id", "teams", "team_id")},
	"channel_members": {foreignKey("channel_id", "channels", "channel_id"), foreignKey("user_id", "users", "user_id")},
	"messages": {foreignKey("channel_id", "channels", "channel_id"), foreignKey("team_id", "teams", "team_id"),
		foreignKey("channel_day_id", "channel_days", "channel_day_id"), foreignKey("from_user_id", "users", "user_id")},
	"channel_days": {foreignKey("channel_id", "channels", "channel_id"), foreignKey("team_id", "teams", "team_id")},
}

// m365TeamsStream is the channel_days table's stream: each channel day's threads.
var m365TeamsStream = Stream{Name: "teams", Table: "channel_days", Title: "Teams conversations", Format: Markdown,
	Description: "Each finished UTC day of one Microsoft Teams channel the app reads, as Markdown: a heading with the team, the " +
		"channel and the day, then each thread started that day in time order as \"**Name** HH:MM: text\", in UTC, with " +
		"its subject in brackets when it has one and its replies listed beneath it, dated when sent on a later day. A day " +
		"is as of its last message or reply. Mentions read @Name; images, files and cards are left out (a channel's files " +
		"are in its team's SharePoint site). Threads started before the kept days are left out, replies to them included. " +
		"A day too long for one document keeps its earliest threads."}

// m365TeamsPrefer asks Graph for enum values added since v1.0's, such as a
// channel's membershipType shared, which it otherwise lists as
// unknownFutureValue.
var m365TeamsPrefer = http.Header{"Prefer": {"include-unknown-enum-members"}}

// m365Team is a team as GET /teams lists it, with its settings once the
// app is in it.
type m365Team struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Visibility  string `json:"visibility"`
	WebURL      string `json:"webUrl"`
	Created     string `json:"createdDateTime"`
	IsArchived  *bool  `json:"isArchived"`
}

func (t m365Team) name() string { return cmp.Or(strings.TrimSpace(t.DisplayName), t.ID) }

func (t m365Team) row() map[string]any {
	var archived any
	if t.IsArchived != nil {
		archived = *t.IsArchived
	}
	return map[string]any{"team_id": t.ID, "display_name": nilIfEmpty(t.DisplayName), "description": nilIfEmpty(t.Description),
		"visibility": nilIfEmpty(t.Visibility), "web_url": nilIfEmpty(t.WebURL), "created_at": googleTime(t.Created),
		"is_archived": archived}
}

// m365Channel is a team's channel, with its team.
type m365Channel struct {
	ID             string   `json:"id"`
	DisplayName    string   `json:"displayName"`
	Description    string   `json:"description"`
	MembershipType string   `json:"membershipType"`
	WebURL         string   `json:"webUrl"`
	Email          string   `json:"email"`
	Created        string   `json:"createdDateTime"`
	team           m365Team `json:"-"`
}

const m365ChannelFields = "id,displayName,description,membershipType,webUrl,email,createdDateTime"

// standard reports a channel every member of its team is in: its team's
// RSC covers it. Any other (private, shared, or a kind Graph adds) is read
// only once the app was added to it.
func (ch m365Channel) standard() bool { return ch.MembershipType == "standard" }

func (ch m365Channel) name() string { return cmp.Or(strings.TrimSpace(ch.DisplayName), ch.ID) }

// path is the channel's Graph path.
func (ch m365Channel) path() string {
	return "/teams/" + m365Escape(ch.team.ID) + "/channels/" + m365Escape(ch.ID)
}

func (ch m365Channel) row() map[string]any {
	return map[string]any{"channel_id": ch.ID, "team_id": ch.team.ID, "display_name": nilIfEmpty(ch.DisplayName),
		"description": nilIfEmpty(ch.Description), "membership_type": nilIfEmpty(ch.MembershipType),
		"web_url": nilIfEmpty(ch.WebURL), "email": googleEmail(ch.Email), "created_at": googleTime(ch.Created)}
}

// m365TeamsListing is what a read finds of the tenant's teams: the teams
// the app's Teams package is in, sorted by id, and their channels, sorted
// by team then id; notIn names the teams it isn't in, and why says why the
// teams can't be listed ("" when they can).
type m365TeamsListing struct {
	teams    []m365Team
	channels []m365Channel
	notIn    []string
	why      string
}

// teamsListing lists the tenant's teams (Team.ReadBasic.All), then each
// one's channels and settings under the package's RSC: a team whose
// channels are refused is one the package isn't in, and one gone since it
// was listed is left out. Settings refused leave the team as listed.
func (c *m365Client) teamsListing(ctx context.Context) (m365TeamsListing, error) {
	var l m365TeamsListing
	var all []m365Team
	_, err := c.pages(ctx, "/teams?$select=id,displayName,description,visibility", "the teams", m365TeamsPermission, func(raw json.RawMessage) error {
		var t m365Team
		if err := json.Unmarshal(raw, &t); err != nil || t.ID == "" {
			return errors.New("microsoft365 /teams: a listed team has no id")
		}
		all = append(all, t)
		return nil
	})
	switch {
	case errors.Is(err, errM365Denied):
		l.why = "needs " + m365TeamsPermission
		return l, nil
	case err != nil:
		return l, err
	}
	slices.SortFunc(all, func(a, b m365Team) int { return strings.Compare(a.ID, b.ID) })
	all = slices.CompactFunc(all, func(a, b m365Team) bool { return a.ID == b.ID })
	for _, t := range all {
		var channels []m365Channel
		_, err := c.pagesWith(ctx, "/teams/"+m365Escape(t.ID)+"/channels?$select="+m365ChannelFields, "the channels of team "+t.name(),
			m365ChannelsRSC, m365TeamsPrefer, func(raw json.RawMessage) error {
				var ch m365Channel
				if err := json.Unmarshal(raw, &ch); err != nil || ch.ID == "" {
					return fmt.Errorf("microsoft365 team %s: a listed channel has no id", t.ID)
				}
				channels = append(channels, ch)
				return nil
			})
		switch {
		case errors.Is(err, errM365Denied):
			l.notIn = append(l.notIn, t.name())
			continue
		case errors.Is(err, errM365Gone):
			continue
		case err != nil:
			return l, err
		}
		var settings m365Team
		err = c.get(ctx, "/teams/"+m365Escape(t.ID)+"?$select=webUrl,createdDateTime,isArchived", "the settings of team "+t.name(), m365TeamRSC, &settings)
		switch {
		case errors.Is(err, errM365Gone):
			continue
		case errors.Is(err, errM365Denied):
		case err != nil:
			return l, err
		default:
			t.WebURL, t.Created, t.IsArchived = settings.WebURL, settings.Created, settings.IsArchived
		}
		l.teams = append(l.teams, t)
		slices.SortFunc(channels, func(a, b m365Channel) int { return strings.Compare(a.ID, b.ID) })
		for _, ch := range slices.CompactFunc(channels, func(a, b m365Channel) bool { return a.ID == b.ID }) {
			ch.team = t
			l.channels = append(l.channels, ch)
		}
	}
	return l, nil
}

// readable says whether the app may read ch's messages, by one message's
// read: a standard channel's are its team's to grant, a private or shared
// one's the channel's. A channel gone since it was listed is not.
func (c *m365Client) readable(ctx context.Context, ch m365Channel) (bool, error) {
	var first struct{ Value []json.RawMessage }
	err := c.get(ctx, ch.path()+"/messages?$top=1", "the messages of channel "+ch.name(), m365MessagesRSC, &first)
	switch {
	case errors.Is(err, errM365Denied), errors.Is(err, errM365Gone):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// covered are the ids of the channels whose messages the app may read,
// sorted: each standard one, and each other one readable says it may.
func (c *m365Client) covered(ctx context.Context, channels []m365Channel) ([]string, error) {
	ids := []string{}
	for _, ch := range channels {
		ok := ch.standard()
		if !ok {
			var err error
			if ok, err = c.readable(ctx, ch); err != nil {
				return nil, err
			}
		}
		if ok {
			ids = append(ids, ch.ID)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// discoverTeams proves the app may list the teams, or refuses, since the
// settings asked for Teams; then warns of the teams its Teams package isn't
// in, of a team whose messages its package can't read (one built before
// ChannelMessage.Read.Group), probing each team's first standard channel,
// and of the private and shared channels it wasn't added to, probing each.
func (c *m365Client) discoverTeams(ctx context.Context) ([]string, error) {
	l, err := c.teamsListing(ctx)
	switch {
	case err != nil:
		return nil, err
	case l.why != "":
		return nil, refused(nil, "reading Teams needs the %s application permission, to list the teams; grant it with admin consent, or turn Teams off",
			m365TeamsPermission)
	}
	var warnings []string
	switch {
	case len(l.teams) == 0:
		return []string{"The " + m365TeamsApp + " app is in no team yet: upload its Teams package and add it to each team to read, then test again"}, nil
	case len(l.notIn) > 0:
		warnings = append(warnings, fmt.Sprintf("The %s app isn't in %s: add it to each team to read (the team's ••• › Manage team › Apps), then test again",
			m365TeamsApp, m365Named(l.notIn, "team", "teams")))
	}
	var silent, closed []string
	probed := map[string]bool{}
	for _, ch := range l.channels {
		if ch.standard() && probed[ch.team.ID] {
			continue
		}
		ok, err := c.readable(ctx, ch)
		switch {
		case err != nil:
			return nil, err
		case ch.standard():
			probed[ch.team.ID] = true
			if !ok {
				silent = append(silent, ch.team.name())
			}
		case !ok:
			closed = append(closed, ch.team.name()+" › #"+ch.name())
		}
	}
	if len(silent) > 0 {
		warnings = append(warnings, fmt.Sprintf("The %s app can't read the messages of %s: upload its current Teams package, which asks for %s, then test again",
			m365TeamsApp, m365Named(silent, "team", "teams"), m365MessagesRSC))
	}
	if len(closed) > 0 {
		warnings = append(warnings, fmt.Sprintf("The %s app isn't in %s: add it to each private or shared channel to read (the channel's ••• › Manage channel › Apps), then test again",
			m365TeamsApp, m365Named(closed, "private or shared channel", "private or shared channels")))
	}
	return warnings, nil
}

// m365Named names up to m365TeamsNamed of names, then how many more:
// "2 teams (Sales and Support)", "7 teams (A, B, C, D, E and 2 more)".
func m365Named(names []string, one, many string) string {
	shown := names[:min(len(names), m365TeamsNamed)]
	list := strings.Join(shown, ", ")
	if rest := len(names) - len(shown); rest > 0 {
		list += fmt.Sprintf(" and %d more", rest)
	} else if len(shown) > 1 {
		list = strings.Join(shown[:len(shown)-1], ", ") + " and " + shown[len(shown)-1]
	}
	if len(names) == 1 {
		return one + " " + list
	}
	return fmt.Sprintf("%d %s (%s)", len(names), many, list)
}

// m365Body is a message's body: HTML, as Teams writes it, or text.
type m365Body struct {
	ContentType string `json:"contentType"`
	Content     string `json:"content"`
}

// m365Sender is a message's sender: a user or an app.
type m365Sender struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

// m365Message is a channel message or reply as Graph lists it; a listed
// message carries up to m365TeamsExpanded of its replies.
type m365Message struct {
	ID          string `json:"id"`
	ReplyToID   string `json:"replyToId"`
	MessageType string `json:"messageType"`
	Created     string `json:"createdDateTime"`
	Modified    string `json:"lastModifiedDateTime"`
	// Deleted is when it was deleted, "" while it isn't (Graph's null).
	Deleted    string `json:"deletedDateTime"`
	Subject    string `json:"subject"`
	Importance string `json:"importance"`
	WebURL     string `json:"webUrl"`
	From       *struct {
		User        *m365Sender `json:"user"`
		Application *m365Sender `json:"application"`
	} `json:"from"`
	Body        m365Body      `json:"body"`
	Replies     []m365Message `json:"replies"`
	RepliesNext string        `json:"replies@odata.nextLink"`
	// Attachments are the messages m forwards: a thread drops the others,
	// whose cards can be large, as it is read.
	Attachments []m365Attachment `json:"attachments"`
}

// m365Attachment is something attached to a message. A forwarded message's
// content is JSON holding the original message.
type m365Attachment struct {
	ID          string `json:"id"`
	ContentType string `json:"contentType"`
	Content     string `json:"content"`
}

// notForward reports an attachment that is no forwarded message.
func (a m365Attachment) notForward() bool { return a.ContentType != "forwardedMessageReference" }

// text is m's body as Markdown (m365TeamsMarkdown), each message it
// forwards quoted where the body holds its place.
func (m m365Message) text() string {
	forwards := map[string]string{}
	for _, a := range m.Attachments {
		var forwarded struct {
			OriginalMessageContent string `json:"originalMessageContent"`
		}
		if !a.notForward() && json.Unmarshal([]byte(a.Content), &forwarded) == nil {
			forwards[a.ID] = strings.ReplaceAll(forwarded.OriginalMessageContent, "\r\n", "\n")
		}
	}
	return m365TeamsQuoting(m.Body, forwards)
}

// shown reports a message people wrote that is still there: not deleted,
// and no event Teams posts itself (a member added, a channel renamed).
func (m m365Message) shown() bool {
	return m.Deleted == "" && (m.MessageType == "message" || m.MessageType == "")
}

// author is who sent m: a user's name, else an app's, else Teams.
func (m m365Message) author() string {
	if m.From != nil {
		if u := m.From.User; u != nil && strings.TrimSpace(u.DisplayName) != "" {
			return strings.TrimSpace(u.DisplayName)
		}
		if a := m.From.Application; a != nil && strings.TrimSpace(a.DisplayName) != "" {
			return strings.TrimSpace(a.DisplayName)
		}
	}
	return "Microsoft Teams"
}

func (m m365Message) authorID() any {
	if m.From == nil || m.From.User == nil {
		return nil
	}
	return nilIfEmpty(m.From.User.ID)
}

// m365Thread is a channel message and all its replies, in time order, with
// when it was sent (at) and the last change to any of them (changed): the
// order Graph lists a channel's threads in.
type m365Thread struct {
	root        m365Message
	replies     []m365Message
	at, changed time.Time
	// last is when its last shown message or reply was sent; zero when none is.
	last time.Time
}

// day is the UTC day its root was sent on.
func (t m365Thread) day() string { return t.at.UTC().Format(time.DateOnly) }

// thread is root's thread: its replies as the listing gave them, or, when
// it gave as many as it gives, or more to follow, every reply listed. A
// thread gone since its channel was listed wraps errM365Gone. A message or
// reply without a send time fails the read.
func (c *m365Client) thread(ctx context.Context, ch m365Channel, root m365Message) (m365Thread, error) {
	replies := root.Replies
	if len(replies) >= m365TeamsExpanded || root.RepliesNext != "" {
		replies = nil
		_, err := c.pages(ctx, ch.path()+"/messages/"+m365Escape(root.ID)+"/replies?$top="+m365TeamsPage,
			"the replies of a message of channel "+ch.name(), m365MessagesRSC, func(raw json.RawMessage) error {
				var r m365Message
				if err := json.Unmarshal(raw, &r); err != nil || r.ID == "" {
					return fmt.Errorf("microsoft365 channel %s: a listed reply has no id", ch.ID)
				}
				replies = append(replies, r)
				return nil
			})
		if err != nil {
			return m365Thread{}, err
		}
	}
	root.Replies, root.RepliesNext = nil, ""
	root.Attachments = slices.DeleteFunc(root.Attachments, m365Attachment.notForward)
	t := m365Thread{root: root}
	var err error
	if t.at, err = time.Parse(time.RFC3339, root.Created); err != nil {
		return m365Thread{}, fmt.Errorf("microsoft365 channel %s: message %s has no send time", ch.ID, root.ID)
	}
	// A listing may give a reply twice; the later is its later state.
	byID := map[string]m365Message{}
	for _, r := range replies {
		if r.ID == "" || r.ID == root.ID {
			return m365Thread{}, fmt.Errorf("microsoft365 channel %s: a reply of message %s has no id of its own", ch.ID, root.ID)
		}
		if _, err := time.Parse(time.RFC3339, r.Created); err != nil {
			return m365Thread{}, fmt.Errorf("microsoft365 channel %s: reply %s has no send time", ch.ID, r.ID)
		}
		r.Attachments = slices.DeleteFunc(r.Attachments, m365Attachment.notForward)
		byID[r.ID] = r
	}
	t.replies = slices.SortedFunc(maps.Values(byID), func(a, b m365Message) int {
		ta, _ := time.Parse(time.RFC3339, a.Created)
		tb, _ := time.Parse(time.RFC3339, b.Created)
		return cmp.Or(ta.Compare(tb), strings.Compare(a.ID, b.ID))
	})
	for _, m := range append([]m365Message{root}, t.replies...) {
		sent, _ := time.Parse(time.RFC3339, m.Created)
		changed, err := time.Parse(time.RFC3339, m.Modified)
		if err != nil || changed.Before(sent) {
			changed = sent
		}
		if changed.After(t.changed) {
			t.changed = changed
		}
		if m.shown() && sent.After(t.last) {
			t.last = sent
		}
	}
	return t, nil
}

// threads lists ch's threads in Graph's order, and passes each, with every
// reply, to each until a page's threads were all last changed before
// bound(), asked after each page, or the list ends. Graph lists threads by
// their last post, newest first: a reply moves its thread to the top, but
// an edit or a deletion doesn't (as a live tenant shows; Graph's docs say
// "by the last modified date of the entire reply chain"), so a thread
// edited or deleted in past a page whose threads all predate bound() is
// read only by a full read. A channel refused on its first page wraps errM365Denied: the app
// isn't in it; gone, errM365Gone. A thread gone since the page listed it is
// left out.
func (c *m365Client) threads(ctx context.Context, ch m365Channel, bound func() time.Time, each func(m365Thread) error) error {
	what := "the messages of channel " + ch.name()
	target := ch.path() + "/messages?$top=" + m365TeamsPage + "&$expand=replies"
	for page := 0; ; page++ {
		if page == m365MaxPages {
			return fmt.Errorf("microsoft365 %s: more than %d pages", what, m365MaxPages)
		}
		status, _, body, err := c.do(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		if err := c.status(status, body, what, m365MessagesRSC); err != nil {
			if page > 0 && (errors.Is(err, errM365Denied) || errors.Is(err, errM365Gone)) {
				return refused(nil, "Microsoft Graph stopped listing %s part way through; try again", what)
			}
			return err
		}
		var p struct {
			Value []json.RawMessage `json:"value"`
			Next  string            `json:"@odata.nextLink"`
		}
		if err := json.Unmarshal(body, &p); err != nil || p.Value == nil {
			return fmt.Errorf("microsoft365 %s: the answer is not a page of messages", what)
		}
		older := len(p.Value) > 0
		for _, raw := range p.Value {
			var m m365Message
			if err := json.Unmarshal(raw, &m); err != nil || m.ID == "" {
				return fmt.Errorf("microsoft365 %s: a listed message has no id", what)
			}
			t, err := c.thread(ctx, ch, m)
			switch {
			case errors.Is(err, errM365Gone):
				continue
			case err != nil:
				return err
			}
			if !t.changed.Before(bound()) {
				older = false
			}
			if err := each(t); err != nil {
				return err
			}
		}
		switch {
		case older || p.Next == "":
			return nil
		case p.Next == target || p.Next == c.k.graph+target:
			return fmt.Errorf("microsoft365 %s: a page links to itself", what)
		}
		target = p.Next
	}
}

// m365TeamsDay is one channel's threads started on one UTC day.
type m365TeamsDay struct {
	channel m365Channel
	day     string // YYYY-MM-DD
	threads []m365Thread
}

func (d *m365TeamsDay) id() string { return m365DayID(d.channel.ID, d.day) }

// m365DayID is a channel day's id, and its document's external id: the
// channel's id (which holds no "|") and the day.
func m365DayID(channel, day string) string { return channel + "|" + day }

// counts are the day's shown messages and replies, when its first thread
// was started, and when its last message or reply was sent (zero when none
// is shown, and the day has no row).
func (d *m365TeamsDay) counts() (messages int, first, last time.Time) {
	for _, t := range d.threads {
		if first.IsZero() || t.at.Before(first) {
			first = t.at
		}
		if t.last.After(last) {
			last = t.last
		}
		if t.root.shown() {
			messages++
		}
		for _, r := range t.replies {
			if r.shown() {
				messages++
			}
		}
	}
	return messages, first, last
}

// row is the day's channel_days row; nil when it shows no message.
func (d *m365TeamsDay) row() map[string]any {
	messages, first, last := d.counts()
	if messages == 0 {
		return nil
	}
	return map[string]any{"channel_day_id": d.id(), "channel_id": d.channel.ID, "team_id": d.channel.team.ID, "day": d.day,
		"thread_count": len(d.threads), "message_count": messages,
		"first_message_at": first.UTC().Format(time.RFC3339), "last_message_at": last.UTC().Format(time.RFC3339)}
}

// inOrder are the day's threads in the order they were started.
func (d *m365TeamsDay) inOrder() []m365Thread {
	return slices.SortedFunc(slices.Values(d.threads), func(a, b m365Thread) int {
		return cmp.Or(a.at.Compare(b.at), strings.Compare(a.root.ID, b.root.ID))
	})
}

// messageRows are the rows of the day's shown messages and replies, in the
// order its threads were started.
func (d *m365TeamsDay) messageRows() []map[string]any {
	var rows []map[string]any
	row := func(m m365Message, parent any) {
		if !m.shown() {
			return
		}
		rows = append(rows, map[string]any{
			"message_id": d.channel.ID + "|" + m.ID, "channel_id": d.channel.ID, "team_id": d.channel.team.ID,
			"channel_day_id": d.id(), "parent_id": parent, "from_user_id": m.authorID(), "from_name": m.author(),
			"created_at": googleTime(m.Created), "modified_at": googleTime(m.Modified), "subject": nilIfEmpty(strings.TrimSpace(m.Subject)),
			"text": m.text(), "importance": nilIfEmpty(m.Importance), "web_url": nilIfEmpty(m.WebURL),
		})
	}
	for _, t := range d.inOrder() {
		row(t.root, nil)
		for _, r := range t.replies {
			row(r, d.channel.ID+"|"+t.root.ID)
		}
	}
	return rows
}

// document is the day's text, and false when it shows no message: a
// heading, its team and channel, then each thread in time order, its
// replies beneath it. Once the text is over m365TeamsDayBytes no more is
// written, since the syncer cuts it, and it says how many threads it left out.
func (d *m365TeamsDay) document() ([]byte, bool) {
	if messages, _, _ := d.counts(); messages == 0 {
		return nil, false
	}
	threads := d.inOrder()
	var text strings.Builder
	team, channel := d.channel.team.name(), d.channel.name()
	fmt.Fprintf(&text, "# %s › #%s, %s\n\nTeam: %s\nChannel: #%s (%s)\n", team, channel, d.day, team, channel,
		cmp.Or(d.channel.MembershipType, "standard"))
	for i, t := range threads {
		if text.Len() > m365TeamsDayBytes {
			fmt.Fprintf(&text, "\n[Left out: %d later threads of this day]\n", len(threads)-i)
			break
		}
		replies := slices.DeleteFunc(slices.Clone(t.replies), func(r m365Message) bool { return !r.shown() })
		if !t.root.shown() && len(replies) == 0 {
			continue
		}
		text.WriteString("\n")
		if t.root.shown() {
			m365TeamsLine(&text, "", "", t.root, d.day)
		} else {
			text.WriteString("*A deleted message*\n")
		}
		for _, r := range replies {
			m365TeamsLine(&text, "  - ", "    ", r, d.day)
		}
	}
	return []byte(text.String()), true
}

// m365TeamsLine writes one message as "**Name** HH:MM: text" after bullet,
// its date before the time when it was sent on another day than day, its
// subject in brackets, and its text's later lines after indent (a blank
// one left blank). Text that opens with a quote starts below, since ">" is
// one only at the start of a line.
func m365TeamsLine(b *strings.Builder, bullet, indent string, m m365Message, day string) {
	sent, _ := time.Parse(time.RFC3339, m.Created)
	sent = sent.UTC()
	when := sent.Format("15:04")
	if sent.Format(time.DateOnly) != day {
		when = sent.Format("2006-01-02 15:04")
	}
	b.WriteString(bullet + "**" + m.author() + "** " + when)
	if subject := strings.Join(strings.Fields(m.Subject), " "); subject != "" {
		b.WriteString(" [" + subject + "]")
	}
	b.WriteString(":")
	if said := m.text(); said != "" {
		lines := strings.Split(said, "\n")
		for i, line := range lines[1:] {
			if line != "" {
				lines[i+1] = indent + line
			}
		}
		lead := " "
		if strings.HasPrefix(said, "> ") {
			lead = "\n\n" + indent
		}
		b.WriteString(lead + strings.Join(lines, "\n"))
	}
	b.WriteString("\n")
}

// m365TeamsConverter converts a message's HTML to Markdown.
var m365TeamsConverter = func() *converter.Converter {
	conv := converter.NewConverter(converter.WithPlugins(base.NewBasePlugin(), commonmark.NewCommonmarkPlugin(),
		table.NewTablePlugin(), strikethrough.NewStrikethroughPlugin()))
	// A row the table plugin gives up on reads as Confluence's do.
	conv.Register.Renderer(confluenceRow, converter.PriorityEarly)
	return conv
}()

// m365TeamsMarkdown is a message's body as Markdown, trimmed: text as it
// is; HTML (Teams' own) converted, a mention (<at>) as @ and its name, an
// emoji as itself, and an attachment, image, card or Teams' event markup
// left out.
func m365TeamsMarkdown(body m365Body) string { return m365TeamsQuoting(body, nil) }

// m365TeamsQuoting is m365TeamsMarkdown with the HTML of forwards, by the
// id of their attachment, quoted in the attachments' place.
func m365TeamsQuoting(body m365Body, forwards map[string]string) string {
	content := strings.ReplaceAll(strings.ToValidUTF8(body.Content, "�"), "\r\n", "\n")
	if !strings.EqualFold(body.ContentType, "html") {
		return strings.TrimSpace(content)
	}
	doc, err := xhtml.Parse(strings.NewReader(content))
	if err != nil {
		return strings.TrimSpace(content) // the parser fails only on a failing reader
	}
	m365TeamsRewrite(doc, forwards)
	out, err := m365TeamsConverter.ConvertNode(doc)
	if err != nil {
		return strings.TrimSpace(confluenceTextOf(doc))
	}
	return strings.TrimSpace(strings.ReplaceAll(string(out), confluenceCodePipe, "|"))
}

// m365TeamsRewrite replaces Teams' own elements under n with what a reader
// sees of them, and an attachment in forwards with its HTML, quoted.
func m365TeamsRewrite(n *xhtml.Node, forwards map[string]string) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type != xhtml.ElementNode {
			c = next
			continue
		}
		switch c.Data {
		case "at":
			n.InsertBefore(confluenceText("@"+strings.Join(strings.Fields(confluenceTextOf(c)), " ")), c)
			n.RemoveChild(c)
		case "emoji":
			n.InsertBefore(confluenceText(cmp.Or(confluenceAttr(c, "alt"), confluenceAttr(c, "title"))), c)
			n.RemoveChild(c)
		case "attachment":
			// Parsed on its own, so a tag left open in it can't reach the rest.
			if forwarded := forwards[confluenceAttr(c, "id")]; forwarded != "" {
				if doc, err := xhtml.Parse(strings.NewReader(forwarded)); err == nil {
					m365TeamsRewrite(doc, nil)
					n.InsertBefore(confluenceElement("blockquote", nil, confluenceChildren(doc)...), c)
				}
			}
			n.RemoveChild(c)
		case "img", "systemeventmessage", "script", "style":
			n.RemoveChild(c)
		default:
			m365TeamsRewrite(c, forwards)
		}
		c = next
	}
}

// m365TeamsDoc is a finished day's document as a read offers it once
// every channel is read: its text is held only while the stream may want
// it (it holds another version, or none), and dropped past
// m365TeamsTextBudget.
type m365TeamsDoc struct {
	id, version, title, url string
	at                      time.Time
	text                    []byte
	// wanted is a day whose text the stream may want: held, or dropped.
	wanted, dropped bool
}

// m365TeamsPass is one read of the Teams tables: a full read, or a change
// read's. Each channel's threads are read into days; rows are written
// per channel, and the finished days' documents are offered once every
// channel is read, most recently active first, since a full read's stream
// keeps the first it is offered up to its cap.
type m365TeamsPass struct {
	c    *m365Client
	rows map[string]RowWriter
	docs DocumentWriter
	// keep is set when the pass offers documents: channel_days is read and
	// the stream is not paused.
	keep bool
	// today is the UTC day the pass runs on, ChangeOverlap ago, and window
	// midnight UTC m365TeamsHistoryDays before it: a thread started before
	// it is left out. A day from today on gets its rows but no document
	// until it is over, or a channel still talking would replace its
	// document at every sync.
	today  string
	window time.Time
	// started is when the pass began, ChangeOverlap ago: a change read's
	// next cursor reads again what changed from it on.
	started time.Time
	offered []*m365TeamsDoc
	kept    int // the bytes of text offered holds
}

func (c *m365Client) teamsPass(rows map[string]RowWriter, docs DocumentWriter) *m365TeamsPass {
	now := m365Now().UTC().Add(-ChangeOverlap)
	p := &m365TeamsPass{c: c, rows: rows, docs: docs, today: now.Format(time.DateOnly), started: now,
		window: now.Truncate(24*time.Hour).AddDate(0, 0, -m365TeamsHistoryDays)}
	p.keep = rows["channel_days"] != nil && !docs.Paused(m365TeamsStream.Name)
	return p
}

// write writes rows to table when the pass reads it.
func (p *m365TeamsPass) write(table string, rows ...map[string]any) error {
	w := p.rows[table]
	if w == nil {
		return nil
	}
	for _, row := range rows {
		if err := w.Write(row); err != nil {
			return err
		}
	}
	return nil
}

// syncTeams reads the Teams tables asked for in full: the teams the app is
// in and their channels, each team's members, each private and shared
// channel's (Graph gives them under the team's RSC, the app added to the
// channel or not; a channel refused has none), and the threads
// of every channel it may read started in the window, with their days and
// the finished days' documents. A channel the app may not read (a private
// or shared one it wasn't added to) has its row and nothing else.
func (c *m365Client) syncTeams(ctx context.Context, rows map[string]RowWriter, docs DocumentWriter) error {
	if !c.settings.Teams {
		return refused(nil, "this connection doesn't read Microsoft Teams; turn Teams on, then test it again")
	}
	l, err := c.teamsListing(ctx)
	switch {
	case err != nil:
		return err
	case l.why != "":
		return refused(nil, "the app can't list the teams: %s; grant it with admin consent", l.why)
	}
	p := c.teamsPass(rows, docs)
	for _, t := range l.teams {
		if err := p.write("teams", t.row()); err != nil {
			return err
		}
	}
	for _, ch := range l.channels {
		if err := p.write("channels", ch.row()); err != nil {
			return err
		}
	}
	if rows["team_members"] != nil {
		for _, t := range l.teams {
			err := c.members(ctx, "/teams/"+m365Escape(t.ID)+"/members?$top=999", "the members of team "+t.name(), m365TeamMembersRSC,
				func(m m365Member) error { return p.write("team_members", m.row("team_id", t.ID)) })
			if err != nil {
				return err
			}
		}
	}
	if rows["channel_members"] != nil {
		for _, ch := range l.channels {
			if ch.standard() {
				continue
			}
			err := c.members(ctx, ch.path()+"/allMembers", "the members of channel "+ch.name(), m365ChannelMembersRSC,
				func(m m365Member) error { return p.write("channel_members", m.row("channel_id", ch.ID)) })
			if err != nil {
				return err
			}
		}
	}
	if rows["messages"] == nil && rows["channel_days"] == nil {
		return nil
	}
	for _, ch := range l.channels {
		days, err := p.read(ctx, ch, func() time.Time { return p.window }, nil)
		switch {
		case errors.Is(err, errM365Denied), errors.Is(err, errM365Gone):
			continue
		case err != nil:
			return err
		}
		for _, day := range slices.Sorted(maps.Keys(days)) {
			if err := p.day(days[day]); err != nil {
				return err
			}
		}
	}
	return p.offer(ctx)
}

// m365Member is a member of a team or channel (Graph's conversationMember);
// one with no Entra user id (an anonymous guest) has no row.
type m365Member struct {
	UserID      string   `json:"userId"`
	Email       string   `json:"email"`
	DisplayName string   `json:"displayName"`
	Roles       []string `json:"roles"`
	TenantID    string   `json:"tenantId"`
}

func (m m365Member) row(key, id string) map[string]any {
	return map[string]any{key: id, "user_id": m.UserID, "display_name": nilIfEmpty(m.DisplayName), "email": googleEmail(m.Email),
		"roles": append([]string{}, m.Roles...), "tenant_id": nilIfEmpty(m.TenantID)}
}

// members lists the members at target into each, but those with no user
// id. A team or channel refused (the app isn't in it) or gone has none.
// A team's members take $top; a channel's allMembers refuses it (400, "Query
// option 'Top' is not allowed"), and Graph pages it as it chooses.
func (c *m365Client) members(ctx context.Context, target, what, need string, each func(m365Member) error) error {
	_, err := c.pages(ctx, target, what, need, func(raw json.RawMessage) error {
		var m m365Member
		if err := json.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("microsoft365 %s: a member is malformed", what)
		}
		if m.UserID == "" {
			return nil
		}
		return each(m)
	})
	if errors.Is(err, errM365Denied) || errors.Is(err, errM365Gone) {
		return nil
	}
	return err
}

// read lists ch's threads back to bound (threads) and groups those started
// in the window that show a message by their day; seen, when set, hears of
// each thread first, whatever it shows.
func (p *m365TeamsPass) read(ctx context.Context, ch m365Channel, bound func() time.Time, seen func(m365Thread)) (map[string]*m365TeamsDay, error) {
	days := map[string]*m365TeamsDay{}
	err := p.c.threads(ctx, ch, bound, func(t m365Thread) error {
		if seen != nil {
			seen(t)
		}
		// A thread started before the window, or with nothing left to show, is no day's.
		if t.at.Before(p.window) || t.last.IsZero() {
			return nil
		}
		d := days[t.day()]
		if d == nil {
			d = &m365TeamsDay{channel: ch, day: t.day()}
			days[t.day()] = d
		}
		// A listing may give a thread twice, as threads move up while it pages; the later is its later state.
		if i := slices.IndexFunc(d.threads, func(o m365Thread) bool { return o.root.ID == t.root.ID }); i >= 0 {
			d.threads[i] = t
		} else {
			d.threads = append(d.threads, t)
		}
		return nil
	})
	return days, err
}

// day writes a day's rows, and notes its document for offer once the day
// is over: its rows when the day shows a message.
func (p *m365TeamsPass) day(d *m365TeamsDay) error {
	row := d.row()
	if row == nil {
		return nil
	}
	if err := p.write("messages", d.messageRows()...); err != nil {
		return err
	}
	if err := p.write("channel_days", row); err != nil {
		return err
	}
	p.note(d)
	return nil
}

// note notes a finished day's document for offer, holding its text while
// the stream holds another version of it, or none: past
// m365TeamsTextBudget, the least recently active days' texts are dropped
// down to three quarters of it.
func (p *m365TeamsPass) note(d *m365TeamsDay) {
	if !p.keep || d.day >= p.today {
		return
	}
	text, ok := d.document()
	if !ok {
		return
	}
	_, _, last := d.counts()
	sum := sha256.Sum256(text)
	doc := &m365TeamsDoc{id: d.id(), version: "1|" + hex.EncodeToString(sum[:20]), at: last,
		title: d.channel.team.name() + " › #" + d.channel.name() + ", " + d.day, url: d.channel.WebURL}
	if held, ok := p.docs.Held(m365TeamsStream.Name, doc.id); !ok || held != doc.version {
		doc.text, doc.wanted = text, true
		p.kept += len(text) + m365TeamsMessageOverhead
	}
	p.offered = append(p.offered, doc)
	if p.kept <= m365TeamsTextBudget {
		return
	}
	held := slices.DeleteFunc(slices.Clone(p.offered), func(d *m365TeamsDoc) bool { return d.text == nil })
	slices.SortFunc(held, func(a, b *m365TeamsDoc) int { return b.at.Compare(a.at) })
	for ; p.kept > m365TeamsTextBudget*3/4 && len(held) > 0; held = held[:len(held)-1] {
		oldest := held[len(held)-1]
		p.kept -= len(oldest.text) + m365TeamsMessageOverhead
		oldest.text, oldest.dropped = nil, true
	}
}

// offer offers the noted documents, most recently active first: one whose
// text was dropped is left as its stream holds it, for a later read.
func (p *m365TeamsPass) offer(ctx context.Context) error {
	slices.SortFunc(p.offered, func(a, b *m365TeamsDoc) int { return cmp.Or(b.at.Compare(a.at), strings.Compare(a.id, b.id)) })
	for _, doc := range p.offered {
		if doc.dropped || !p.docs.Want(m365TeamsStream.Name, doc.id, doc.version) {
			continue
		}
		if !doc.wanted {
			return fmt.Errorf("microsoft365 teams: the stream wants day %s at the version it holds", doc.id)
		}
		err := p.docs.Put(ctx, m365TeamsStream.Name, Document{ExternalID: doc.id, Version: doc.version, At: doc.at,
			Title: doc.title, URL: doc.url, Text: doc.text})
		if err != nil {
			return err
		}
	}
	return nil
}
