package connector

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMicrosoft365Live runs the microsoft365 kind against a real Microsoft
// 365 tenant, as the syncer does, with SharePoint, OneDrive and Teams on:
// Prepare, Discover, Start, a full read of every table, Audiences, then
// changes made through Graph and the change reads that see them. It runs
// only when FOUNDRY_LIVE_M365 holds the connector's app registration as JSON:
//
//	{"tenant_id": "…", "client_id": "…", "client_secret": "…",
//	 "partial_client_id": "…", "partial_client_secret": "…"}
//
// The app is registered as the site's Microsoft 365 guide says, with
// Sites.Read.All, Files.Read.All, User.Read.All, GroupMember.Read.All and
// Team.ReadBasic.All granted with admin consent; the partial app, which
// checks a missing permission, has Sites.Read.All and Files.Read.All only.
//
// The changes need FOUNDRY_LIVE_M365_WRITER, and are skipped without it: an
// app registration with Files.ReadWrite.All (application) and, delegated
// with admin consent and public client flows on, ChannelMessage.Send and
// ChannelMessage.ReadWrite, and a member of LT Alpha without MFA whom it
// signs in as, to reply in a channel and delete the reply:
//
//	{"client_id": "…", "client_secret": "…", "user": "lt-two@…", "password": "…"}
//
// The tenant holds this fixture, which the test reads and leaves as it is
// (but for a reply it posts and deletes, and two files of its own it writes
// and deletes):
//
//   - users lt-one, lt-two, lt-three and lt-four, and an admin, all licensed;
//   - LT Alpha, a team (and Microsoft 365 group) of lt-one and the admin
//     (owners), lt-two and lt-three, with the Teams package the site builds
//     installed: standard channels General, Design and Ops, and Leads, a
//     private channel of lt-one and lt-two that the app was added to
//     (Manage channel › Apps). Its messages were imported back-dated (2026-12-01
//     to 2026-12-05), so they leave the 90-day window in March 2027;
//   - LT Beta, a team of lt-three and lt-four without the package, with a
//     private channel;
//   - in LT Alpha's site: alpha-plan.pdf, alpha-spec.docx and
//     alpha-public.txt, shared with the site only (the site allows no link
//     to anyone), alpha-notes.md, also shared with lt-four, and
//     alpha-readme.txt, shared by an organization link lt-four opened;
//     in LT Beta's: beta-report.pdf and beta-memo.docx;
//   - in lt-one's OneDrive: onedrive-draft.md, shared with lt-two, and
//     onedrive-private.txt.
//
// It settles, against Graph itself, what the kind's design assumes of it
// (see each assertion):
//
//	(a) Graph lists a channel's threads by their last post, newest first: a
//	    reply to an old thread moves it to the top, though its root's
//	    lastModifiedDateTime stays as it was. An edit or a deletion doesn't
//	    move a thread (a deleted root stays where it was, its
//	    lastModifiedDateTime the deletion's), nor do replies imported in
//	    migration mode, nor, in the General channel of a team created in
//	    migration mode, live replies to its imported threads.
//	(b) A team without the Teams package refuses its channel list with 403.
//	(c) A deleted message or reply is still listed, with deletedDateTime set.
//	(d) Team.ReadBasic.All is no protected API: an app granted it with admin
//	    consent lists the teams app-only, with no approval from Microsoft.
func TestMicrosoft365Live(t *testing.T) {
	raw := os.Getenv("FOUNDRY_LIVE_M365")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_M365 is not set")
	}
	var creds struct {
		TenantID      string `json:"tenant_id"`
		ClientID      string `json:"client_id"`
		ClientSecret  string `json:"client_secret"`
		PartialID     string `json:"partial_client_id"`
		PartialSecret string `json:"partial_client_secret"`
	}
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		t.Fatalf("FOUNDRY_LIVE_M365: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{}, S3Options{}, EventsOptions{}), "microsoft365").(*m365Kind)
	source := func(clientID, secret string, oneDrive, teams bool) Source {
		t.Helper()
		settings, _ := json.Marshal(map[string]any{"tenant_id": strings.ToUpper(creds.TenantID), "client_id": clientID,
			"sites": []string{}, "one_drive": oneDrive, "teams": teams})
		prepared, err := kind.Prepare(Source{Settings: settings, Secret: secret})
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		return Source{Settings: prepared, Secret: secret}
	}
	src := source(creds.ClientID, creds.ClientSecret, true, true)
	c, err := kind.client(src)
	if err != nil {
		t.Fatal(err)
	}
	writer := m365LiveWriterOf(t, creds.TenantID)
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	run := hex.EncodeToString(suffix)

	// The teams, by name, and LT Alpha's document library.
	var teams struct {
		Value []struct{ ID, DisplayName string }
	}
	if err := c.get(ctx, "/teams?$select=id,displayName", "the teams", m365TeamsPermission, &teams); err != nil {
		t.Fatalf("(d) Team.ReadBasic.All lists no teams app-only: %v", err)
	}
	teamID := map[string]string{}
	for _, team := range teams.Value {
		teamID[team.DisplayName] = team.ID
	}
	alpha, beta := teamID["LT Alpha"], teamID["LT Beta"]
	if alpha == "" || beta == "" {
		t.Fatalf("the tenant lacks the fixture's teams: %v", teamID)
	}
	// (b) A team without the package refuses its channel list.
	if status, _, _, err := c.do(ctx, http.MethodGet, "/teams/"+beta+"/channels", nil); err != nil || status != http.StatusForbidden {
		t.Fatalf("(b) LT Beta's channels: HTTP %d, %v; want 403", status, err)
	}
	var alphaDrive m365Drive
	if err := c.get(ctx, "/groups/"+alpha+"/drive?$select=id", "LT Alpha's library", m365FilesPermission, &alphaDrive); err != nil {
		t.Fatal(err)
	}

	// Two files of the test's own, which the changes edit and delete.
	liveMD, liveTXT := "live-"+run+".md", "live-"+run+".txt"
	var mdID, txtID string
	if writer != nil {
		mdID = writer.upload(ctx, alphaDrive.ID, liveMD, "# Live\n\nWritten by the live test.\n")
		txtID = writer.upload(ctx, alphaDrive.ID, liveTXT, "Deleted by the live test.\n")
		t.Cleanup(func() {
			stop, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			writer.remove(stop, alphaDrive.ID, mdID)
			writer.remove(stop, alphaDrive.ID, txtID)
		})
	}

	d, err := kind.Discover(ctx, src)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	names := tableNames(d)
	for _, want := range []string{"sites", "drives", "files", "users", "groups", "group_members", "teams", "team_members",
		"channels", "channel_members", "messages", "channel_days"} {
		if !slices.Contains(names, want) {
			t.Errorf("Discover lacks table %s: %v (unavailable %v)", want, names, d.Unavailable)
		}
	}
	if !slices.ContainsFunc(d.Warnings, func(w string) bool { return strings.Contains(w, "isn't in") && strings.Contains(w, "LT Beta") }) {
		t.Errorf("no warning names LT Beta: %q", d.Warnings)
	}
	if slices.ContainsFunc(d.Warnings, func(w string) bool { return strings.Contains(w, "Leads") }) {
		t.Errorf("a warning names Leads, which the app was added to: %q", d.Warnings)
	}
	t.Logf("tables %v, warnings %q", names, d.Warnings)

	var tables []Table
	for _, name := range names {
		tables = append(tables, Table{Name: name})
	}
	start, err := kind.Start(ctx, src, tables)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	sinks := map[string]*rowSink{}
	rows := map[string]RowWriter{}
	for _, name := range names {
		sinks[name] = &rowSink{}
		rows[name] = sinks[name]
	}
	docs := &googleDocs{}
	if _, err := kind.SyncPass(ctx, src, tables, rows, docs); err != nil {
		t.Fatalf("SyncPass: %v", err)
	}
	count := map[string]int{}
	for name, s := range sinks {
		count[name] = len(s.rows)
	}
	t.Logf("rows %v, %d documents", count, len(docs.puts))

	// The users, and the domain their addresses are on.
	domain := ""
	for _, u := range sinks["users"].rows {
		if local, host, _ := strings.Cut(fmt.Sprint(u["user_principal_name"]), "@"); local == "lt-one" {
			domain = host
		}
	}
	if domain == "" {
		t.Fatalf("no user lt-one: %v", sinks["users"].rows)
	}
	email := func(local string) string { return local + "@" + domain }
	admin := ""
	for _, m := range sinks["group_members"].rows {
		if m["group_id"] == alpha && !strings.HasPrefix(fmt.Sprint(m["email"]), "lt-") {
			admin = fmt.Sprint(m["email"])
		}
	}

	// The files, by name, and their documents.
	files := map[string]string{} // file_id by name
	for _, f := range sinks["files"].rows {
		if name, _ := f["name"].(string); name != "" {
			files[name] = f["file_id"].(string)
		}
	}
	put := map[string]Document{}
	for _, doc := range docs.puts {
		put[doc.ExternalID] = doc
	}
	for name, want := range map[string]string{
		"alpha-plan.pdf": "%PDF-", "alpha-spec.docx": "%PDF-", "beta-report.pdf": "%PDF-", "beta-memo.docx": "%PDF-",
		"alpha-notes.md": "Shared with one person outside the team.", "alpha-readme.txt": "Alpha readme",
		"onedrive-draft.md": "Shared with Live Test Two only.", "onedrive-private.txt": "Only the OneDrive's owner",
	} {
		id, ok := files[name]
		switch {
		case !ok:
			t.Errorf("no files row for %s", name)
		case !strings.Contains(string(put[id].Text), want):
			t.Errorf("%s's document = %.80q, want %q in it", name, put[id].Text, want)
		}
	}

	// Who reads each file, as shared.
	a, err := kind.Audiences(ctx, src)
	if err != nil {
		t.Fatalf("Audiences: %v", err)
	}
	readers := func(item string) string {
		aud, ok := a.Items[item]
		switch {
		case !ok:
			return "unknown"
		case aud.Kind() == AudienceEveryone:
			return "everyone"
		}
		var out []string
		for _, e := range aud.Members() {
			out = append(out, strings.TrimSuffix(e.String(), "@"+domain))
		}
		return strings.Join(out, " ")
	}
	alphaMembers := strings.Join(slices.Sorted(slices.Values([]string{"lt-one", "lt-two", "lt-three",
		strings.TrimSuffix(admin, "@"+domain)})), " ")
	withFour := strings.Join(slices.Sorted(slices.Values(append(strings.Fields(alphaMembers), "lt-four"))), " ")
	for name, want := range map[string]string{
		"alpha-plan.pdf": alphaMembers, "alpha-spec.docx": alphaMembers, "alpha-public.txt": alphaMembers,
		"alpha-notes.md": withFour, "alpha-readme.txt": withFour,
		"beta-report.pdf": "lt-four lt-three", "beta-memo.docx": "lt-four lt-three",
		"onedrive-draft.md": "lt-one lt-two", "onedrive-private.txt": "lt-one",
	} {
		if got := readers(files[name]); got != want {
			t.Errorf("readers of %s = %q, want %q", name, got, want)
		}
	}

	// Teams: LT Alpha alone, its four channels, Leads' members, and the
	// finished days' documents, each channel's read by its members.
	if len(sinks["teams"].rows) != 1 || sinks["teams"].rows[0]["team_id"] != alpha {
		t.Errorf("teams = %v", sinks["teams"].rows)
	}
	channels := map[string]string{} // channel_id by name
	for _, ch := range sinks["channels"].rows {
		channels[ch["display_name"].(string)] = ch["channel_id"].(string)
	}
	for _, name := range []string{"General", "Design", "Ops", "Leads"} {
		if channels[name] == "" {
			t.Errorf("no channel %s: %v", name, channels)
		}
	}
	var leads []string
	for _, m := range sinks["channel_members"].rows {
		if m["channel_id"] == channels["Leads"] {
			leads = append(leads, strings.TrimSuffix(fmt.Sprint(m["email"]), "@"+domain))
		}
	}
	if slices.Sort(leads); strings.Join(leads, " ") != "lt-one lt-two" {
		t.Errorf("Leads' members = %v", leads)
	}
	if got := readers(alpha); got != alphaMembers || readers(channels["General"]) != alphaMembers || readers(channels["Leads"]) != "lt-one lt-two" {
		t.Errorf("readers of LT Alpha %q, General %q, Leads %q", got, readers(channels["General"]), readers(channels["Leads"]))
	}
	if _, ok := a.Items[beta]; ok {
		t.Errorf("LT Beta, which the app isn't in, has readers: %v", a.Items[beta])
	}
	general := m365DayID(channels["General"], "2026-12-01")
	inWindow := time.Since(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)) < (m365TeamsHistoryDays-1)*24*time.Hour
	if inWindow {
		for id, want := range map[string][]string{
			general: {"[Q1 plan]", "Kickoff for the **Q1 plan**", "2026-12-02 10:00", "Late reply: the plan looks good.", "Budget numbers"},
			m365DayID(channels["Leads"], "2026-12-02"):  {"#Leads", "(private)", "Private: the renewal lead is warm.", "I will call them tomorrow."},
			m365DayID(channels["Design"], "2026-12-05"): {"Mockups uploaded"},
		} {
			for _, w := range want {
				if !strings.Contains(string(put[id].Text), w) {
					t.Errorf("day %s = %q, want %q in it", id, put[id].Text, w)
				}
			}
		}
		if n := len(slices.DeleteFunc(slices.Clone(sinks["messages"].rows), func(m map[string]any) bool {
			return m["channel_day_id"] != general
		})); n < 5 {
			t.Errorf("%s has %d message rows, want at least 5", general, n)
		}
	} else {
		t.Logf("the fixture's messages are past the %d-day window: re-seed them to check the days", m365TeamsHistoryDays)
	}

	// A wrong secret is the credential rejected; an app without User.Read.All,
	// GroupMember.Read.All or Team.ReadBasic.All is told which to grant.
	t.Run("credentials and permissions", func(t *testing.T) {
		_, err := kind.Discover(ctx, source(creds.ClientID, strings.Repeat("x", 40), false, false))
		var auth *AuthError
		if !errors.As(err, &auth) {
			t.Errorf("a wrong secret: %v, want an AuthError", err)
		}
		if creds.PartialID == "" {
			t.Skip("no partial app")
		}
		_, err = kind.Discover(ctx, source(creds.PartialID, creds.PartialSecret, false, true))
		if !strings.Contains(m365Refusal(err), "reading Teams needs the Team.ReadBasic.All application permission") {
			t.Errorf("Teams without Team.ReadBasic.All: %v", err)
		}
		_, err = kind.Discover(ctx, source(creds.PartialID, creds.PartialSecret, true, false))
		if !strings.Contains(m365Refusal(err), "reading OneDrive needs the User.Read.All application permission") {
			t.Errorf("OneDrive without User.Read.All: %v", err)
		}
		pd, err := kind.Discover(ctx, source(creds.PartialID, creds.PartialSecret, false, false))
		if err != nil {
			t.Fatal(err)
		}
		why := map[string]string{}
		for _, u := range pd.Unavailable {
			why[u.Name] = u.Reason
		}
		if why["users"] != "needs User.Read.All" || why["groups"] != "needs GroupMember.Read.All" || !slices.Contains(tableNames(pd), "files") {
			t.Errorf("partial app: tables %v, unavailable %v", tableNames(pd), pd.Unavailable)
		}
	})

	if writer == nil {
		t.Log("FOUNDRY_LIVE_M365_WRITER is not set: no changes")
		return
	}

	// The changes: an edit, a delete and a sharing change of the test's
	// files, and a reply to Ops' thread of 3 December.
	writer.upload(ctx, alphaDrive.ID, liveMD, "# Live\n\nEdited by the live test "+run+".\n")
	writer.remove(ctx, alphaDrive.ID, txtID)
	writer.invite(ctx, alphaDrive.ID, mdID, email("lt-four"))
	lead := m365LiveRoot(ctx, t, c, alpha, channels["Ops"], "Lead list for December.")
	reply := writer.reply(ctx, alpha, channels["Ops"], lead, "Live reply "+run)
	ops := m365DayID(channels["Ops"], "2026-12-03")

	mdFile, txtFile := m365FileID(alphaDrive.ID, mdID), m365FileID(alphaDrive.ID, txtID)
	cursor := m365LiveChanges(ctx, t, kind, src, tables, start.Cursor, func(w *googleChanges) bool {
		edited := slices.ContainsFunc(w.puts, func(d Document) bool { return d.ExternalID == mdFile && strings.Contains(string(d.Text), run) })
		replied := !inWindow || slices.ContainsFunc(w.puts, func(d Document) bool {
			return d.ExternalID == ops && strings.Contains(string(d.Text), "Live reply "+run)
		})
		return edited && replied && slices.Contains(w.log, "delete files "+txtFile)
	})
	if a, err = kind.Audiences(ctx, src); err != nil || !strings.Contains(readers(mdFile), "lt-four") {
		t.Errorf("readers of %s after the invite = %q, %v", liveMD, readers(mdFile), err)
	}

	// (a) The reply moved its thread, started before Teams' own events of
	// the channel's creation, to the top of the list, though its root's
	// lastModifiedDateTime stays the time it was sent. (In the General
	// channel of a team created in migration mode, as LT Alpha was, Graph
	// keeps imported threads where they were: a reply doesn't move them.)
	var page struct{ Value []m365Message }
	if err := c.get(ctx, "/teams/"+alpha+"/channels/"+url.PathEscape(channels["Ops"])+"/messages?$top=50",
		"Ops", m365MessagesRSC, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Value) == 0 || page.Value[0].ID != lead || page.Value[0].Modified != page.Value[0].Created {
		t.Errorf("(a) Ops' threads are %+v, want %s first, unmodified", page.Value, lead)
	}

	// (c) A deleted reply is still listed, with deletedDateTime; the change
	// read writes its day without it.
	writer.deleteReply(ctx, alpha, channels["Ops"], lead, reply)
	m365LiveChanges(ctx, t, kind, src, tables, cursor, func(w *googleChanges) bool {
		return !inWindow || slices.ContainsFunc(w.puts, func(d Document) bool {
			return d.ExternalID == ops && !strings.Contains(string(d.Text), "Live reply "+run)
		})
	})
	var replies struct{ Value []m365Message }
	if err := c.get(ctx, "/teams/"+alpha+"/channels/"+url.PathEscape(channels["Ops"])+"/messages/"+lead+"/replies",
		"the lead list's replies", m365MessagesRSC, &replies); err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(replies.Value, func(m m365Message) bool { return m.ID == reply }); i < 0 || replies.Value[i].Deleted == "" {
		t.Errorf("(c) the deleted reply is not listed with deletedDateTime: %+v", replies.Value)
	}
}

// m365LiveRoot is the id of the thread of channel whose root's text has
// prefix, as Graph lists it.
func m365LiveRoot(ctx context.Context, t *testing.T, c *m365Client, team, channel, prefix string) string {
	t.Helper()
	var page struct{ Value []m365Message }
	if err := c.get(ctx, "/teams/"+team+"/channels/"+url.PathEscape(channel)+"/messages?$top=50", "a channel", m365MessagesRSC, &page); err != nil {
		t.Fatal(err)
	}
	for _, m := range page.Value {
		if strings.HasPrefix(m365TeamsMarkdown(m.Body), prefix) {
			return m.ID
		}
	}
	t.Fatalf("no thread starts %q", prefix)
	return ""
}

// m365LiveChanges reads changes from cursor until seen says they show what
// the test changed, every 15 seconds for up to 5 minutes (Graph's delta and
// channel lists lag the writes), and returns the cursor after them.
func m365LiveChanges(ctx context.Context, t *testing.T, kind *m365Kind, src Source, tables []Table, cursor json.RawMessage,
	seen func(*googleChanges) bool) json.RawMessage {
	t.Helper()
	all := &googleChanges{}
	var followed []Table
	for _, table := range tables {
		if kind.Capture(src, table.Name) == CaptureCursor {
			followed = append(followed, table)
		}
	}
	for deadline := time.Now().Add(5 * time.Minute); ; {
		w := &googleChanges{googleDocs: googleDocs{held: map[string]string{}}}
		next, err := kind.Changes(ctx, src, followed, cursor, w)
		if errors.Is(err, ErrCursorExpired) {
			// A site came or went meanwhile (a deleted team's site lingers in
			// getAllSites, its library listed one read and gone the next): the
			// syncer reads in full; here, read on from a cursor of now, whose
			// Teams part reads back ChangeOverlap.
			t.Logf("Changes: %v; taking a new cursor", err)
			start, err := kind.Start(ctx, src, tables)
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			cursor = start.Cursor
			continue
		}
		if err != nil {
			t.Fatalf("Changes: %v", err)
		}
		if len(w.resets) > 0 {
			t.Fatalf("Changes reset %v", w.resets)
		}
		cursor = next
		all.log, all.puts = append(all.log, w.log...), append(all.puts, w.puts...)
		if seen(all) {
			t.Logf("changes: %q, %d documents", all.log, len(all.puts))
			return cursor
		}
		if time.Now().After(deadline) {
			t.Fatalf("the changes never showed: %q, %d documents", all.log, len(all.puts))
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(15 * time.Second):
		}
	}
}

// m365LiveWriter makes the test's changes: files as its app, Teams messages
// as its user.
type m365LiveWriter struct {
	t                     *testing.T
	tenant, id, secret    string
	user, password        string
	appToken, userToken   string
	appExpiry, userExpiry time.Time
}

func m365LiveWriterOf(t *testing.T, tenant string) *m365LiveWriter {
	raw := os.Getenv("FOUNDRY_LIVE_M365_WRITER")
	if raw == "" {
		return nil
	}
	var w struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		User         string `json:"user"`
		Password     string `json:"password"`
	}
	if err := json.Unmarshal([]byte(raw), &w); err != nil {
		t.Fatalf("FOUNDRY_LIVE_M365_WRITER: %v", err)
	}
	return &m365LiveWriter{t: t, tenant: tenant, id: w.ClientID, secret: w.ClientSecret, user: w.User, password: w.Password}
}

func (w *m365LiveWriter) token(ctx context.Context, asUser bool) string {
	w.t.Helper()
	held, expiry := &w.appToken, &w.appExpiry
	form := url.Values{"client_id": {w.id}, "client_secret": {w.secret}, "scope": {m365Scope}, "grant_type": {"client_credentials"}}
	if asUser {
		held, expiry = &w.userToken, &w.userExpiry
		form = url.Values{"client_id": {w.id}, "scope": {m365Scope}, "grant_type": {"password"}, "username": {w.user}, "password": {w.password}}
	}
	if time.Until(*expiry) > 5*time.Minute {
		return *held
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://login.microsoftonline.com/"+w.tenant+"/oauth2/v2.0/token",
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if body, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK || json.Unmarshal(body, &tok) != nil {
		w.t.Fatalf("the writer's token: HTTP %d %s", res.StatusCode, body)
	}
	*held, *expiry = tok.AccessToken, time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second)
	return *held
}

// call sends one request to Graph and decodes a JSON answer into out.
func (w *m365LiveWriter) call(ctx context.Context, asUser bool, method, path, contentType string, body []byte, out any) {
	w.t.Helper()
	req, _ := http.NewRequestWithContext(ctx, method, "https://graph.microsoft.com/v1.0"+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+w.token(ctx, asUser))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		w.t.Fatalf("%s %s: HTTP %d %s", method, path, res.StatusCode, answer)
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			w.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
}

// upload writes text to name at drive's root and returns its item id.
func (w *m365LiveWriter) upload(ctx context.Context, drive, name, text string) string {
	var item struct{ ID string }
	w.call(ctx, false, http.MethodPut, "/drives/"+drive+"/root:/"+name+":/content", "text/plain", []byte(text), &item)
	return item.ID
}

// remove deletes item, if it is still there.
func (w *m365LiveWriter) remove(ctx context.Context, drive, item string) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodDelete, "https://graph.microsoft.com/v1.0/drives/"+drive+"/items/"+item, nil)
	req.Header.Set("Authorization", "Bearer "+w.token(ctx, false))
	if res, err := http.DefaultClient.Do(req); err == nil {
		res.Body.Close()
	}
}

// invite shares item with a reader, sending no mail.
func (w *m365LiveWriter) invite(ctx context.Context, drive, item, reader string) {
	body, _ := json.Marshal(map[string]any{"recipients": []any{map[string]string{"email": reader}}, "roles": []string{"read"},
		"requireSignIn": true, "sendInvitation": false})
	w.call(ctx, false, http.MethodPost, "/drives/"+drive+"/items/"+item+"/invite", "application/json", body, nil)
}

// reply posts text as a reply to root in channel, as the user.
func (w *m365LiveWriter) reply(ctx context.Context, team, channel, root, text string) string {
	body, _ := json.Marshal(map[string]any{"body": map[string]string{"contentType": "text", "content": text}})
	var m struct{ ID string }
	w.call(ctx, true, http.MethodPost, "/teams/"+team+"/channels/"+url.PathEscape(channel)+"/messages/"+root+"/replies", "application/json", body, &m)
	return m.ID
}

// deleteReply deletes the user's reply, as Teams' Delete does.
func (w *m365LiveWriter) deleteReply(ctx context.Context, team, channel, root, reply string) {
	w.call(ctx, true, http.MethodPost, "/teams/"+team+"/channels/"+url.PathEscape(channel)+"/messages/"+root+"/replies/"+reply+"/softDelete",
		"", nil, nil)
}
