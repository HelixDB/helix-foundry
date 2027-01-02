package connector

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	githubTokenRE = regexp.MustCompile(`^(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})$`)
	githubRepoRE  = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)
)

const (
	githubAPIVersion = "2022-11-28"
	// maxGitHubRepos bounds one connector: with none named, one that can read
	// more syncs the ones pushed to last (pickRepos).
	maxGitHubRepos          = 100
	maxGitHubPages          = 10_000
	defaultGitHubReviewDays = 90
)

var githubObjects = []saasTable{
	{"repositories", "repository_id"},
	{"users", "user_id"},
	{"labels", "label_id"},
	{"milestones", "milestone_id"},
	// A pull request is an issue on GitHub, so both are keyed by repository and number.
	{"issues", "issue_key"},
	{"pull_requests", "issue_key"},
	{"issue_comments", "comment_id"},
	{"pull_request_reviews", "review_id"},
}

// githubProbes is the repository list that proves an object readable; a
// fine-grained token reads issues and pull requests under separate permissions.
var githubProbes = map[string]string{
	"users":                "/assignees",
	"labels":               "/labels",
	"milestones":           "/milestones",
	"issues":               "/issues",
	"pull_requests":        "/pulls",
	"issue_comments":       "/issues/comments",
	"pull_request_reviews": "/pulls",
}

var githubForeignKeys = func() map[string][]ForeignKey {
	fks := referencedBy(githubObjects, map[string][]string{
		"labels":               {"repository_id"},
		"milestones":           {"repository_id"},
		"issues":               {"repository_id", "milestone_id", "user_id"},
		"pull_requests":        {"issue_key", "repository_id", "milestone_id", "user_id"},
		"issue_comments":       {"issue_key", "repository_id", "user_id"},
		"pull_request_reviews": {"issue_key", "repository_id", "user_id"},
	})
	// A sub-issue names its parent issue.
	fks["issues"] = append(fks["issues"], foreignKey("parent_issue_key", "issues", "issue_key"))
	return fks
}()

// GitHubSettings choose what a GitHub connector reads.
type GitHubSettings struct {
	// Repos are owner/name; empty reads every repository the token can, or,
	// signed in, every one of Helix Foundry's installations the user can: of
	// more than maxGitHubRepos, the ones pushed to last.
	Repos []string `json:"repos,omitempty"`
	// ReviewDays limits reviews to pull requests updated in the last this many
	// days: reviews are listed one pull request at a time.
	ReviewDays int `json:"review_days"`
}

type githubKind struct {
	base string
	http *http.Client
	// install is where to install Helix Foundry's GitHub App, which a
	// signed-in connector reads through; empty names no link.
	install string
}

var _ Identifier = (*githubKind)(nil)

type githubRepo struct {
	ID       int64
	FullName string
	// pushedAt is its last push, in GitHub's RFC 3339 UTC, which sorts as
	// text; only a listed repository has it, and one never pushed to hasn't.
	pushedAt string
}

// listedRepo is a repository as GitHub's lists hold it.
func listedRepo(row map[string]any) githubRepo {
	pushed, _ := row["pushed_at"].(string)
	return githubRepo{ID: int64Of(row["id"]), FullName: fmt.Sprint(row["full_name"]), pushedAt: pushed}
}

func (k *githubKind) Name() string        { return "github" }
func (k *githubKind) DisplayName() string { return "GitHub" }

func (k *githubKind) Prepare(src Source) (json.RawMessage, error) {
	// A token the broker vended has no format of ours to check.
	if !src.SignIn && !githubTokenRE.MatchString(strings.TrimSpace(src.Secret)) {
		return nil, invalid("enter a GitHub personal access token (github_pat_… or ghp_…)")
	}
	var s GitHubSettings
	if err := json.Unmarshal(orEmpty(src.Settings), &s); err != nil {
		return nil, invalid("GitHub settings are malformed")
	}
	seen := map[string]bool{}
	var repos []string
	for _, repo := range s.Repos {
		repo = strings.TrimSpace(repo)
		if !githubRepoRE.MatchString(repo) {
			return nil, invalid("%q is not a repository; write it as owner/name", repo)
		}
		if !seen[strings.ToLower(repo)] {
			seen[strings.ToLower(repo)] = true
			repos = append(repos, repo)
		}
	}
	if len(repos) > maxGitHubRepos {
		return nil, invalid("choose at most %d repositories", maxGitHubRepos)
	}
	s.Repos = repos
	switch {
	case s.ReviewDays == 0:
		s.ReviewDays = defaultGitHubReviewDays
	case s.ReviewDays < 1 || s.ReviewDays > 365:
		return nil, invalid("review days must be between 1 and 365")
	}
	return json.Marshal(s)
}

// Discover checks the token, resolves the repositories and probes the first
// one for each object's permission. A 410 is a feature that repository
// turned off, such as issues, which says nothing of the token's permission
// for the others: Sync reads it as an empty list. Signed in, a token that reaches no
// installation of Helix Foundry's GitHub App reads nothing until it is
// installed.
func (k *githubKind) Discover(ctx context.Context, src Source) (Discovery, error) {
	var s GitHubSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return Discovery{}, invalid("GitHub settings are malformed")
	}
	status, _, err := k.get(ctx, src.Secret, "/user", nil)
	if err != nil {
		return Discovery{}, err
	}
	if err := githubStatus(status, "/user"); err != nil {
		return Discovery{}, err
	}
	found, err := k.repos(ctx, src, s.Repos)
	if err != nil {
		return Discovery{}, err
	}
	repos := pickRepos(found)
	switch {
	case len(repos) == 0 && src.SignIn:
		return Discovery{}, invalid("Helix Foundry can't see any repository this GitHub sign-in reads: %s, then Sync now",
			k.installWhere("an account or organization"))
	case len(repos) == 0:
		return Discovery{}, refused(nil, "this token cannot read any repository; grant it repositories and test again")
	}
	readable, err := probeAll(ctx, uniqueValues(githubProbes), func(ctx context.Context, path string) (bool, error) {
		status, _, err := k.get(ctx, src.Secret, "/repos/"+repos[0].FullName+path, url.Values{"per_page": {"1"}})
		switch {
		case err != nil:
			return false, err
		case status == http.StatusGone:
			return true, nil
		case status == http.StatusForbidden || status == http.StatusNotFound:
			return false, nil
		}
		return true, githubStatus(status, path)
	})
	if err != nil {
		return Discovery{}, err
	}
	d := saasDiscovery(githubObjects, func(name string) bool {
		return name == "repositories" || readable[githubProbes[name]]
	}, githubForeignKeys)
	for i := range d.Tables {
		// Reviews are read for pull requests updated within review_days only.
		d.Tables[i].Windowed = WindowedTable("github", d.Tables[i].Name)
	}
	if len(found) > len(repos) {
		d.Warnings = append(d.Warnings, fmt.Sprintf("this connection can read %d repositories and syncs at most %d: it reads the %d pushed to last; "+
			"list repositories in its settings to choose others", len(found), maxGitHubRepos, maxGitHubRepos))
	}
	return d, nil
}

func (k *githubKind) Hint(secret string) string {
	secret = strings.TrimSpace(secret)
	if strings.HasPrefix(secret, "github_pat_") {
		return keyHint(secret, 2)
	}
	return keyHint(secret, 1)
}

func (k *githubKind) Sync(ctx context.Context, src Source, table Table, w RowWriter) (Table, error) {
	s, repos, err := k.resolve(ctx, src)
	if err != nil {
		return table, err
	}
	seenUsers := map[any]bool{}
	for _, repo := range repos {
		if err := k.syncRepo(ctx, src.Secret, s, repo, table.Name, seenUsers, w); err != nil {
			return table, err
		}
	}
	return table, nil
}

// Identity is the login of the user the token reads as, and their number.
func (k *githubKind) Identity(ctx context.Context, src Source) (string, string, error) {
	status, body, err := k.get(ctx, src.Secret, "/user", nil)
	if err != nil {
		return "", "", err
	}
	if err := githubStatus(status, "/user"); err != nil {
		return "", "", err
	}
	var user struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	}
	if err := json.Unmarshal(body, &user); err != nil || user.Login == "" {
		return "", "", fmt.Errorf("decode github /user: no login (%v)", err)
	}
	id := ""
	if user.ID != 0 {
		id = strconv.FormatInt(user.ID, 10)
	}
	return user.Login, id, nil
}

// resolve reads the prepared settings and the repositories to read with them:
// the ones a full read's Start bound src to, else the ones the settings name
// or the credential reads (pickRepos).
func (k *githubKind) resolve(ctx context.Context, src Source) (GitHubSettings, []githubRepo, error) {
	var s GitHubSettings
	if err := json.Unmarshal(src.Settings, &s); err != nil {
		return s, nil, invalid("GitHub settings are malformed")
	}
	if src.github != nil {
		return s, src.github, nil
	}
	found, err := k.repos(ctx, src, s.Repos)
	return s, pickRepos(found), err
}

// pickRepos is the repositories of found one connector reads, by name: of
// more than maxGitHubRepos, the ones pushed to last.
func pickRepos(found []githubRepo) []githubRepo {
	repos := slices.Clone(found)
	if len(repos) > maxGitHubRepos {
		slices.SortFunc(repos, func(a, b githubRepo) int {
			return cmp.Or(cmp.Compare(b.pushedAt, a.pushedAt), cmp.Compare(a.ID, b.ID))
		})
		repos = repos[:maxGitHubRepos]
	}
	slices.SortFunc(repos, func(a, b githubRepo) int {
		return cmp.Compare(strings.ToLower(a.FullName), strings.ToLower(b.FullName))
	})
	return repos
}

func (k *githubKind) syncRepo(ctx context.Context, token string, s GitHubSettings, repo githubRepo, table string,
	seenUsers map[any]bool, w RowWriter) error {
	path := "/repos/" + repo.FullName
	write := func(row map[string]any) error { return w.Write(normalizeGitHub(table, repo, row)) }
	created := url.Values{"state": {"all"}, "sort": {"created"}, "direction": {"asc"}}
	switch table {
	case "repositories":
		status, body, err := k.get(ctx, token, path, nil)
		if err != nil {
			return err
		}
		if err := githubStatus(status, path); err != nil {
			return err
		}
		var row map[string]any
		if err := json.Unmarshal(body, &row); err != nil {
			return fmt.Errorf("decode github %s: %w", path, err)
		}
		return write(row)
	case "users":
		return k.pages(ctx, token, path+"/assignees", nil, func(row map[string]any) error {
			if seenUsers[row["id"]] {
				return nil
			}
			seenUsers[row["id"]] = true
			return write(row)
		})
	case "labels":
		return k.pages(ctx, token, path+"/labels", nil, write)
	case "milestones":
		return k.pages(ctx, token, path+"/milestones", url.Values{"state": {"all"}}, write)
	case "issues":
		return k.pages(ctx, token, path+"/issues", created, write)
	case "pull_requests":
		return k.pages(ctx, token, path+"/pulls", created, write)
	case "issue_comments":
		// By update time from the start, as a change read lists them: GitHub
		// refuses this list past its page 300. A comment comes twice where
		// two pages meet, or when it is edited during the read, which the
		// next change read has; a snapshot holds a key once.
		seen := map[int64]bool{}
		return k.pagesSince(ctx, token, path+"/issues/comments", nil, time.Unix(0, 0), func(row map[string]any) error {
			id := int64Of(row["id"])
			if seen[id] {
				return nil
			}
			seen[id] = true
			return write(row)
		})
	case "pull_request_reviews":
		return k.syncReviews(ctx, token, s, repo, write)
	}
	return invalid("GitHub has no object %q", table)
}

// errStopPaging ends a list early without failing it.
var errStopPaging = errors.New("stop paging")

// syncReviews lists the reviews of each pull request updated within ReviewDays.
func (k *githubKind) syncReviews(ctx context.Context, token string, s GitHubSettings, repo githubRepo, write func(map[string]any) error) error {
	path := "/repos/" + repo.FullName
	cutoff := time.Now().AddDate(0, 0, -s.ReviewDays)
	var numbers []int64
	recent := url.Values{"state": {"all"}, "sort": {"updated"}, "direction": {"desc"}}
	err := k.pages(ctx, token, path+"/pulls", recent, func(pr map[string]any) error {
		updated, _ := time.Parse(time.RFC3339, fmt.Sprint(pr["updated_at"]))
		if updated.Before(cutoff) {
			return errStopPaging
		}
		numbers = append(numbers, int64Of(pr["number"]))
		return nil
	})
	if err != nil {
		return err
	}
	return k.reviews(ctx, token, repo, numbers, write)
}

// reviews lists the reviews of each numbered pull request, tied to it by issue_key.
func (k *githubKind) reviews(ctx context.Context, token string, repo githubRepo, numbers []int64, write func(map[string]any) error) error {
	for _, number := range numbers {
		key := githubIssueKey(repo.ID, number)
		err := k.pages(ctx, token, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo.FullName, number), nil, func(row map[string]any) error {
			row["issue_key"] = key
			return write(row)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// repos resolves the chosen repositories, or lists every one the credential
// reads: a key's own (/user/repos), or, signed in, those of Helix Foundry's
// installations the user can reach (installedRepos). Signed in, a chosen
// repository the GitHub App can't see is one to install it on: installing
// it, then syncing, resumes the connector. An organization that uninstalls
// or suspends the app reads the same way, which signing in again wouldn't
// fix.
func (k *githubKind) repos(ctx context.Context, src Source, chosen []string) ([]githubRepo, error) {
	token := src.Secret
	if len(chosen) == 0 && src.SignIn {
		return k.installedRepos(ctx, token)
	}
	var out []githubRepo
	if len(chosen) == 0 {
		err := k.pages(ctx, token, "/user/repos", url.Values{"sort": {"full_name"}}, func(row map[string]any) error {
			out = append(out, listedRepo(row))
			return nil
		})
		return out, err
	}
	for _, name := range chosen {
		status, body, err := k.get(ctx, token, "/repos/"+name, nil)
		if err != nil {
			return nil, err
		}
		switch {
		case (status == http.StatusForbidden || status == http.StatusNotFound) && src.SignIn:
			owner, _, _ := strings.Cut(name, "/")
			return nil, invalid("Helix Foundry can't see the GitHub repository %s: %s, then Sync now", name, k.installWhere(owner))
		case status == http.StatusForbidden || status == http.StatusNotFound:
			return nil, invalid("GitHub has no repository %s that this token can read", name)
		}
		if err := githubStatus(status, "/repos/"+name); err != nil {
			return nil, err
		}
		var repo struct {
			ID       int64  `json:"id"`
			FullName string `json:"full_name"`
		}
		if err := json.Unmarshal(body, &repo); err != nil {
			return nil, fmt.Errorf("decode github repository %s: %w", name, err)
		}
		out = append(out, githubRepo{ID: repo.ID, FullName: repo.FullName})
	}
	return out, nil
}

// installedRepos lists the repositories of Helix Foundry's installations the
// signed-in user can reach (/user/installations, then each one's
// repositories): not every repository the user can see, which takes in
// public ones they only contribute to. A suspended installation reads
// nothing.
func (k *githubKind) installedRepos(ctx context.Context, token string) ([]githubRepo, error) {
	var installations []int64
	err := k.list(ctx, token, "/user/installations", nil, "installations", func(row map[string]any) error {
		if row["suspended_at"] == nil {
			installations = append(installations, int64Of(row["id"]))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	seen := map[int64]bool{}
	var out []githubRepo
	for _, installation := range installations {
		err := k.list(ctx, token, fmt.Sprintf("/user/installations/%d/repositories", installation), nil, "repositories",
			func(row map[string]any) error {
				if repo := listedRepo(row); !seen[repo.ID] {
					seen[repo.ID] = true
					out = append(out, repo)
				}
				return nil
			})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// installWhere says to install Helix Foundry's GitHub App on where, with
// its link when there is one. Every message that says to install it opens
// with "Helix Foundry can't see ": the site knows an install problem by
// those words (src/web/areas/data/github-install.ts), so keep them.
func (k *githubKind) installWhere(where string) string {
	if k.install == "" {
		return "install Helix Foundry's GitHub App on " + where
	}
	return "install Helix Foundry's GitHub App on " + where + " (" + k.install + ")"
}

// pages lists a GitHub collection 100 rows at a time. A 410 is a feature the
// repository turned off, such as issues, and lists nothing.
func (k *githubKind) pages(ctx context.Context, token, path string, query url.Values, each func(map[string]any) error) error {
	return k.list(ctx, token, path, query, "", each)
}

// list pages a collection as pages does: an array, or, with field, the
// array an object holds in that field, as GitHub's installation lists do.
// Each page is the one the last page's Link header names: a repository's
// issues take no page number past 10,000 of them, only the cursor in that
// link.
func (k *githubKind) list(ctx context.Context, token, path string, query url.Values, field string, each func(map[string]any) error) error {
	q := url.Values{"per_page": {"100"}, "page": {"1"}}
	for key, values := range query {
		q[key] = values
	}
	target := path + "?" + q.Encode()
	for page := 1; target != ""; page++ {
		if page > maxGitHubPages {
			return fmt.Errorf("github %s: more than %d pages", path, maxGitHubPages)
		}
		status, header, body, err := k.fetch(ctx, token, target)
		if err != nil {
			return err
		}
		if status == http.StatusGone {
			return nil
		}
		if err := githubStatus(status, path); err != nil {
			return err
		}
		var rows []map[string]any
		if field != "" {
			var wrapped map[string]json.RawMessage
			if err := json.Unmarshal(body, &wrapped); err != nil {
				return fmt.Errorf("decode github %s page: %w", path, err)
			}
			body = wrapped[field]
		}
		if err := json.Unmarshal(body, &rows); err != nil {
			return fmt.Errorf("decode github %s page: %w", path, err)
		}
		for _, row := range rows {
			if err := each(row); errors.Is(err, errStopPaging) {
				return nil
			} else if err != nil {
				return err
			}
		}
		if target, err = k.nextPage(header); err != nil {
			return fmt.Errorf("github %s page %d: %w", path, page, err)
		}
	}
	return nil
}

var githubNextRE = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// nextPage is the path and query of the page a list answer's Link header
// names next, "" on the last one. It is read on GitHub's own host alone, so
// the token never follows a link off it.
func (k *githubKind) nextPage(header http.Header) (string, error) {
	link := githubNextRE.FindStringSubmatch(strings.Join(header.Values("Link"), ", "))
	if link == nil {
		return "", nil
	}
	next, ok := strings.CutPrefix(link[1], k.base+"/")
	if !ok {
		return "", errors.New("its next page is on another host")
	}
	return "/" + next, nil
}

// githubLeastWait is the least wait GitHub asks for when a rate limit names
// no time.
const githubLeastWait = time.Minute

// githubSecondary says a 403's body is GitHub's secondary rate limit, which
// may come with no Retry-After and requests still left.
func githubSecondary(body []byte) bool { return bytes.Contains(body, []byte("secondary rate limit")) }

// get reads path with query (fetch), for a caller that needs no header.
func (k *githubKind) get(ctx context.Context, token, path string, query url.Values) (int, []byte, error) {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	status, _, body, err := k.fetch(ctx, token, path)
	return status, body, err
}

// fetch sends one GitHub request for target, a path and its query. A token
// whose rate limit is spent is refused with the time it resets, so the sync
// retries rather than failing for good; a limit that names no time is refused
// as lifting in githubLeastWait.
func (k *githubKind) fetch(ctx context.Context, token, target string) (int, http.Header, []byte, error) {
	status, header, body, err := fetchLimited(ctx, k.http, githubLeastWait, githubSecondary, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodGet, k.base+target, nil)
		if err == nil {
			req.Header = http.Header{
				"Authorization":        {"Bearer " + strings.TrimSpace(token)},
				"Accept":               {"application/vnd.github+json"},
				"X-Github-Api-Version": {githubAPIVersion},
			}
		}
		return req, err
	})
	if err != nil {
		return 0, nil, nil, refused(err, "could not reach GitHub; try again")
	}
	limited := status == http.StatusForbidden || status == http.StatusTooManyRequests
	switch {
	case limited && header.Get("X-Ratelimit-Remaining") == "0":
		resets := "later"
		if epoch, err := strconv.ParseInt(header.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
			resets = "at " + time.Unix(epoch, 0).UTC().Format("15:04 UTC")
		}
		return 0, nil, nil, refused(rateLimitOf(header), "this token has used up its GitHub rate limit; it resets %s", resets)
	// A secondary limit that outlasts fetch's retries must not read as a missing permission.
	case status == http.StatusTooManyRequests || limited && (header.Get("Retry-After") != "" || githubSecondary(body)):
		lifts := rateLimitOf(header)
		if lifts == nil {
			lifts = &RateLimitError{Until: time.Now().Add(githubLeastWait)}
		}
		return 0, nil, nil, refused(lifts, "GitHub is limiting how fast this token can make requests; try again in a few minutes")
	}
	return status, header, body, nil
}

// withinHost follows a redirect only on the host of the first request, such
// as GitHub's redirect from a renamed repository, so the token never leaves it.
func withinHost(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 || req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
		return http.ErrUseLastResponse
	}
	return nil
}

func githubStatus(status int, path string) error {
	switch {
	case status == http.StatusUnauthorized:
		return refused(&AuthError{Provider: "GitHub"}, "GitHub rejected this token; check it and enter it again")
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return refused(nil, "this token cannot read %s; check its repository access and permissions", path)
	case status >= 300:
		return refused(nil, "GitHub returned HTTP %d for %s", status, path)
	}
	return nil
}

func githubIssueKey(repositoryID, number int64) string {
	return fmt.Sprintf("%d#%d", repositoryID, number)
}

// githubDropped are fields that only describe the API or repeat another table.
var githubDropped = map[string]bool{
	"node_id": true, "_links": true, "permissions": true, "reactions": true, "repository": true,
	"performed_via_github_app": true, "assignee": true, "requested_teams": true, "organization": true,
	"parent": true, "source": true, "template_repository": true, "security_and_analysis": true,
	"auto_merge": true, "sub_issues_summary": true, "issue_dependencies_summary": true, "pull_request": true,
}

// normalizeGitHub renames id to the table's key, adds the repository, keeps
// the ids of nested users, labels and milestones, and drops API links.
func normalizeGitHub(table string, repo githubRepo, row map[string]any) map[string]any {
	out := make(map[string]any, len(row))
	for field, value := range row {
		switch {
		case githubDropped[field], strings.HasSuffix(field, "_url") && field != "html_url":
		case field == "id":
			out[githubIDColumn[table]] = value
		case field == "user", field == "creator", field == "owner", field == "merged_by", field == "closed_by":
			out[field+"_id"], out[field+"_login"] = nil, nil
			if u, ok := value.(map[string]any); ok {
				out[field+"_id"], out[field+"_login"] = u["id"], u["login"]
			}
		case field == "assignees", field == "requested_reviewers":
			out[strings.TrimSuffix(field, "s")+"_logins"] = githubField(value, "login")
		case field == "labels":
			out["label_ids"], out["label_names"] = githubField(value, "id"), githubField(value, "name")
		case field == "milestone":
			out["milestone_id"] = nil
			if m, ok := value.(map[string]any); ok {
				out["milestone_id"] = m["id"]
			}
		case field == "head", field == "base":
			if ref, ok := value.(map[string]any); ok {
				out[field+"_ref"], out[field+"_sha"] = ref["ref"], ref["sha"]
			}
		case field == "license":
			out["license"] = nil
			if l, ok := value.(map[string]any); ok {
				out["license"] = l["spdx_id"]
			}
		default:
			out[field] = value
		}
	}
	if table != "repositories" && table != "users" {
		out["repository_id"] = repo.ID
	}
	switch table {
	case "issues":
		out["is_pull_request"] = row["pull_request"] != nil
		out["issue_key"] = githubIssueKey(repo.ID, int64Of(row["number"]))
		out["parent_issue_key"] = githubParentKey(repo, row["parent_issue_url"])
	case "pull_requests":
		out["issue_key"] = githubIssueKey(repo.ID, int64Of(row["number"]))
	case "issue_comments":
		number, _ := strconv.ParseInt(lastSegment(fmt.Sprint(row["issue_url"])), 10, 64)
		out["issue_key"] = githubIssueKey(repo.ID, number)
	}
	return out
}

// githubParentKey is the issue_key of the parent a sub-issue's
// parent_issue_url names, when the parent is in the same repository; a
// parent in another repository has an id this row doesn't know, so it is
// null, as is an issue with no parent.
func githubParentKey(repo githubRepo, parentURL any) any {
	u, ok := parentURL.(string)
	if !ok {
		return nil
	}
	rest, ok := strings.CutSuffix(u, "/"+lastSegment(u))
	number, err := strconv.ParseInt(lastSegment(u), 10, 64)
	if !ok || err != nil || !strings.HasSuffix(strings.ToLower(rest), "/repos/"+strings.ToLower(repo.FullName)+"/issues") {
		return nil
	}
	return githubIssueKey(repo.ID, number)
}

// githubIDColumn is the column each table's GitHub id lands in; issues and
// pull requests keep theirs beside the issue_key they are keyed by.
var githubIDColumn = map[string]string{
	"repositories": "repository_id", "users": "user_id", "labels": "label_id", "milestones": "milestone_id",
	"issues": "issue_id", "pull_requests": "pull_request_id", "issue_comments": "comment_id",
	"pull_request_reviews": "review_id",
}

// githubField collects one field of each object in a list.
func githubField(list any, field string) []any {
	items, _ := list.([]any)
	out := make([]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m[field])
		}
	}
	return out
}

func lastSegment(s string) string { return s[strings.LastIndexByte(s, '/')+1:] }

// int64Of reads a JSON number as an integer.
func int64Of(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}
