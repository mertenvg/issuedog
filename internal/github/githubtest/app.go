package githubtest

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v92/github"
)

// Request is one request the fake answered: its method, its path below the
// repo (or from the root, as /app and /graphql), its query, its status,
// whether it was conditional (If-None-Match), and its Authorization header,
// such as "token <installation token>" or "Bearer <the App's JWT>".
type Request struct {
	Method, Path, Query string
	Status              int
	Conditional         bool
	Authorization       string
}

// Requests returns every request so far, in order.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// Mint is one installation token the fake minted: the installation it was
// for, the repositories its request named, nil if it named none, and the
// token it answered.
type Mint struct {
	InstallationID int64
	Repositories   []string
	Token          string
}

// Mints returns every installation token minted so far, oldest first.
func (f *Fake) Mints() []Mint {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.mints)
}

// URL is the API root, for github.Config.BaseURL.
func (f *Fake) URL() string { return f.srv.URL }

// Transport carries requests to the fake, for github.Config.Transport. It is
// the fake's own, not http.DefaultTransport, so that closing one fake's
// server, which closes its transport's idle connections, can't break
// another test's requests when tests run in parallel.
func (f *Fake) Transport() http.RoundTripper { return f.srv.Client().Transport }

// SetPermission gives login a role on the repo, such as "admin", "write" or
// "read", for the permission endpoint. A login with none gets a 404.
func (f *Fake) SetPermission(login, role string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.perms == nil {
		f.perms = map[string]string{}
	}
	f.perms[strings.ToLower(login)] = role
}

// RemovePermission removes login from the repo's collaborators, as the
// owner can: the permission endpoint then answers 404 for them, and their
// comments' authorAssociation is NONE.
func (f *Fake) RemovePermission(login string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.perms, strings.ToLower(login))
}

// AddRepoLabel creates a repo label, as the owner would by hand.
func (f *Fake) AddRepoLabel(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.labels = append(f.labels, &gogithub.Label{Name: name})
}

// RepoLabels returns the repo's label names, oldest first.
func (f *Fake) RepoLabels() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for _, l := range f.labels {
		names = append(names, l.GetName())
	}
	return names
}

// Close closes an issue, with a closed event that names no actor (CloseBy).
// It stays listed among its parent's sub-issues, as on GitHub.
func (f *Fake) Close(number int) {
	f.t.Helper()
	f.CloseBy(number, "")
}

// Reopen reopens a closed issue, with a reopened event that names no actor
// (ReopenBy).
func (f *Fake) Reopen(number int) {
	f.t.Helper()
	f.ReopenBy(number, "")
}

// DeleteIssue deletes the newest issue the fake has, and its comments,
// after which its paths answer 404. Its links go with it, as GitHub would
// drop them: its sub-issues have no parent after it, and no blocked-by
// link or LinkSubIssue listing names it, on either side, so no listing
// names it. It moves no other issue's updated_at, as GitHub isn't known
// to. As on GitHub, its number is never given again: the next issue filed
// gets the one after the last filed (fileIssue). A fake with no issue to
// delete fails the test, as an issue number the fake hasn't got does
// (fakeNumberIssue).
func (f *Fake) DeleteIssue() {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.issues) == 0 {
		f.fakeFail("githubtest: no issue to delete: the fake has 0")
		return
	}
	n := f.issues[len(f.issues)-1].GetNumber()
	f.issues = f.issues[:len(f.issues)-1]
	f.comments = slices.DeleteFunc(f.comments, func(c *comment) bool { return c.issue == n })
	for _, is := range f.issues {
		if is.parent == n {
			is.parent = 0
		}
		is.blockedBy = slices.DeleteFunc(is.blockedBy, func(b int) bool { return b == n })
	}
	delete(f.linked, n)
	for parent, subs := range f.linked {
		f.linked[parent] = slices.DeleteFunc(subs, func(l linked) bool { return l.number == n && strings.EqualFold(l.repo, f.repo) })
	}
}

// AnswerOnce answers the next request that match accepts with status alone,
// as a proxy or a glitch might, without serving it.
func (f *Fake) AnswerOnce(match func(Request) bool, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answerOnce = func(r Request) int {
		if !match(r) {
			return 0
		}
		f.answerOnce = nil
		return status
	}
}

// BeforeRequest runs do, once, just before the fake answers the next request
// that match accepts (only its Method, Path and Query are set), as when
// something changes while a list pages. do may call the fake's methods. It
// runs off the test's goroutine, so a helper it calls with something the
// fake hasn't got fails the test with Errorf, not Fatalf, and ends do, and
// the request is answered with a 500 instead (fakeFail).
func (f *Fake) BeforeRequest(match func(Request) bool, do func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.beforeReq = func(r Request) func() {
		if !match(r) {
			return nil
		}
		f.beforeReq = nil
		return do
	}
}

// handleApp registers GET /app, the App's installation on a repo, the issue
// list, the repo labels and the permission endpoint.
func (f *Fake) handleApp() {
	f.mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			send(w, http.StatusUnauthorized, message("GET /app needs the App's JWT"))
			return
		}
		f.serve(w, r, false, func(*call) (int, any) {
			return http.StatusOK, gogithub.App{ID: new(int64(1)), Slug: &f.slug, Name: &f.slug}
		})
	})
	f.mux.HandleFunc("GET /repos/{owner}/{name}/installation", f.repoInstallation)
	f.handle("GET /issues", f.listIssues)
	f.handle("GET /labels", func(c *call) (int, any) { return page(c, f.labels) })
	f.handle("POST /labels", f.createLabel)
	f.handle("GET /collaborators/{user}/permission", f.permission)
}

// repoInstallation serves the App's installation on a repo
// (GET /repos/{owner}/{repo}/installation), which, like GET /app, needs the
// App's JWT: installation 1, a Client's (Client), for the fake's own repo,
// named in any case, and a 404 for any other, as for a repo the App isn't
// installed on.
func (f *Fake) repoInstallation(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		send(w, http.StatusUnauthorized, message("GET /repos/{owner}/{repo}/installation needs the App's JWT"))
		return
	}
	f.serve(w, r, false, func(*call) (int, any) {
		if !strings.EqualFold(r.PathValue("owner")+"/"+r.PathValue("name"), f.repo) {
			return http.StatusNotFound, message("Not Found")
		}
		return http.StatusOK, gogithub.Installation{ID: new(int64(1)), AppID: new(AppID), AppSlug: &f.slug}
	})
}

// logged adds each request to the log once it's answered. One whose
// BeforeRequest hook a helper's failure ended is answered with a 500
// (fakeHookRun).
func (f *Fake) logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := Request{Method: r.Method, Path: strings.TrimPrefix(r.URL.Path, "/repos/"+f.repo), Query: r.URL.RawQuery}
		f.mu.Lock()
		var do func()
		if f.beforeReq != nil {
			do = f.beforeReq(req)
		}
		status := 0
		if f.answerOnce != nil {
			status = f.answerOnce(req)
		}
		f.mu.Unlock()
		var hookErr error
		if do != nil {
			hookErr = f.fakeHookRun(do)
		}
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		switch {
		case hookErr != nil:
			send(rec, http.StatusInternalServerError, message(hookErr.Error()))
		case status != 0:
			send(rec, status, message(http.StatusText(status)))
		default:
			next.ServeHTTP(rec, r)
		}
		req.Status, req.Conditional, req.Authorization = rec.status, r.Header.Get("If-None-Match") != "", r.Header.Get("Authorization")
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, req)
	})
}

// recorder keeps the status a handler sent.
type recorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *recorder) WriteHeader(status int) {
	if !r.wrote {
		r.status, r.wrote = status, true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	r.wrote = true
	n, err := r.ResponseWriter.Write(b)
	if err != nil {
		return n, fmt.Errorf("githubtest: write a reply: %w", err)
	}
	return n, nil
}

// listIssues serves the repo's issues and pull requests, open ones unless
// state= says otherwise, from since= on, by creator= alone if given, in any
// case, by number or, for sort=updated, by update in direction=, each with its issue_dependencies_summary
// (withDependencies). A transferred issue isn't listed (transfer.go).
// A sub-issue is listed with its parent's URL as its parent_issue_url, as
// GitHub lists it, and an issue with no parent with none. An open pull
// request the fake opened has its head read again first, and a head that
// moved since, as by a push, moves its updated_at, as on GitHub
// (pullFollow).
func (f *Fake) listIssues(c *call) (int, any) {
	q := c.r.URL.Query()
	var from time.Time
	if s := q.Get("since"); s != "" {
		var err error
		if from, err = parseSince(s); err != nil {
			return http.StatusUnprocessableEntity, message(err.Error())
		}
	}
	state := q.Get("state")
	if state == "" {
		state = "open"
	}
	out := []gogithub.Issue{}
	for _, is := range f.issues {
		if err := f.pullFollow(c.r.Context(), is); err != nil {
			return http.StatusInternalServerError, message(err.Error())
		}
		creator := q.Get("creator")
		if is.listed() && (state == "all" || is.GetState() == state) && !is.GetUpdatedAt().Before(from) &&
			(creator == "" || strings.EqualFold(is.GetUser().GetLogin(), creator)) {
			listed := f.withDependencies(is)
			if is.parent != 0 {
				listed.ParentIssueURL = new(fmt.Sprintf("%s/repos/%s/issues/%d", f.srv.URL, f.repo, is.parent))
			}
			out = append(out, listed)
		}
	}
	if q.Get("sort") == "updated" {
		slices.SortStableFunc(out, func(a, b gogithub.Issue) int { return a.GetUpdatedAt().Compare(b.GetUpdatedAt().Time) })
		if q.Get("direction") != "asc" {
			slices.Reverse(out)
		}
	}
	return page(c, out)
}

// createLabel creates a repo label, or answers 422 if one has the name.
func (f *Fake) createLabel(c *call) (int, any) {
	var l gogithub.Label
	if status, msg := c.decode(&l); msg != nil {
		return status, msg
	}
	if slices.ContainsFunc(f.labels, func(x *gogithub.Label) bool { return strings.EqualFold(x.GetName(), l.GetName()) }) {
		return http.StatusUnprocessableEntity, message("Validation Failed: already_exists")
	}
	f.labels = append(f.labels, &l)
	return http.StatusCreated, l
}

// discAssociation is login's authorAssociation with the repo, as GitHub
// gives it on a comment or an issue: OWNER for the repo's owner,
// COLLABORATOR for a login SetPermission gave a role, else NONE, a bot's
// included. The caller holds f.mu.
func (f *Fake) discAssociation(login string) string {
	owner, _, _ := strings.Cut(f.repo, "/")
	_, collaborator := f.perms[strings.ToLower(login)]
	switch {
	case strings.HasSuffix(login, "[bot]"):
		return "NONE"
	case strings.EqualFold(login, owner):
		return "OWNER"
	case collaborator:
		return "COLLABORATOR"
	}
	return "NONE"
}

// permission answers with the role SetPermission gave, as both the
// permission and the role name.
func (f *Fake) permission(c *call) (int, any) {
	login := c.r.PathValue("user")
	role, ok := f.perms[strings.ToLower(login)]
	if !ok {
		return http.StatusNotFound, message("Not Found")
	}
	return http.StatusOK, gogithub.RepositoryPermissionLevel{Permission: &role, RoleName: &role, User: user(login)}
}
