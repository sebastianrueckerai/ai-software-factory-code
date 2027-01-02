package forgetest

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Pull is the pull request side of an Issue.
type Pull struct {
	Head, HeadRepo, Base string // HeadRepo is "owner/name"
	HeadSHA, MergeBase   string
	Mergeable            bool
	Merged               bool
	MergedAt             time.Time
	MergedBy             string
	MergeCommit          string
	Reviews              []Review
	checked              string // the head and base the mergeable check ran on
}

// Review is a submitted review.
type Review struct {
	User, State, CommitID, Body string
	// Dismissed: a push came after the approval, and the rule dismisses those
	Dismissed bool
}

// AddPull opens a pull request on full from branch head of headRepo
// ("" for full itself) into base, as user.
func (f *Forgejo) AddPull(full, headRepo, head, base, user, title string) *Issue {
	f.mu.Lock()
	defer f.mu.Unlock()
	is, status, msg := f.openPull(f.repos[full], cmpOr(headRepo, full), head, base, user, title, "")
	if is == nil {
		f.fatalf("pull request %s:%s into %s: %d %s", headRepo, head, base, status, msg)
	}
	return is
}

func (f *Forgejo) openPull(r *Repo, headRepo, head, base, user, title, body string) (*Issue, int, string) {
	from := f.repos[headRepo]
	switch {
	case from == nil || f.git.branch(headRepo, head) == "":
		return nil, http.StatusNotFound, "head branch does not exist [" + head + "]"
	case f.git.branch(r.Full(), base) == "":
		return nil, http.StatusNotFound, "base branch does not exist [" + base + "]"
	case headRepo == r.Full() && head == base:
		return nil, http.StatusUnprocessableEntity, "head and base are the same branch"
	}
	for _, is := range r.Issues {
		if is.Pull != nil && is.State == "open" && is.Pull.HeadRepo == headRepo && is.Pull.Head == head && is.Pull.Base == base {
			return nil, http.StatusConflict, "pull request already exists for these targets"
		}
	}
	is := f.addIssueLocked(r, user, title, body, nil)
	is.Pull = &Pull{Head: head, HeadRepo: headRepo, Base: base}
	f.refreshPull(r, is)
	return is, 0, ""
}

// refreshPulls brings every open pull request's head up to its branch,
// as Forgejo does on a push.
func (f *Forgejo) refreshPulls() {
	for _, r := range f.repos {
		for _, is := range r.Issues {
			if is.Pull != nil && is.State == "open" {
				f.refreshPull(r, is)
			}
		}
	}
}

func (f *Forgejo) refreshPull(r *Repo, is *Issue) {
	p := is.Pull
	head := f.git.branch(p.HeadRepo, p.Head)
	if head == "" {
		return
	}
	if head != p.HeadSHA {
		if err := f.git.fetch(r.Full(), p.HeadRepo, head, "refs/pull/"+itoa(is.Number)+"/head"); err != nil {
			f.fatalf("%v", err)
		}
		p.HeadSHA = head
		if r.Protections[p.Base]["dismiss_stale_approvals"] == true {
			for i := range p.Reviews {
				p.Reviews[i].Dismissed = p.Reviews[i].State == "APPROVED"
			}
		}
	}
	base := f.git.branch(r.Full(), p.Base)
	if key := head + " " + base; key != p.checked {
		p.checked = key
		p.MergeBase, _ = f.git.git(r.Full(), "merge-base", base, head)
		_, conflict, err := f.git.merge(r.Full(), base, head, "check")
		p.Mergeable = err == nil && !conflict
	}
}

func (f *Forgejo) pullJSON(r *Repo, is *Issue) map[string]any {
	p := is.Pull
	if is.State == "open" {
		f.refreshPull(r, is)
	}
	out := f.issueJSON(r, is)
	delete(out, "pull_request")
	out["merged"], out["mergeable"], out["merge_base"] = p.Merged, p.Mergeable, p.MergeBase
	out["merge_commit_sha"], out["merged_by"], out["merged_at"] = nil, nil, nil
	if p.Merged {
		out["merge_commit_sha"], out["merged_by"], out["merged_at"] = p.MergeCommit, userJSON(p.MergedBy), p.MergedAt
	}
	out["base"] = map[string]any{"ref": p.Base, "sha": f.git.branch(r.Full(), p.Base), "repo": map[string]string{"full_name": r.Full()}}
	out["head"] = map[string]any{"ref": p.Head, "sha": p.HeadSHA, "repo": map[string]string{"full_name": p.HeadRepo}}
	return out
}

func (f *Forgejo) pullOf(w http.ResponseWriter, r *http.Request, need string) (*Repo, *Issue) {
	repo, is := f.issueOf(w, r, need)
	if is != nil && is.Pull == nil {
		apiError(w, http.StatusNotFound, "pull request does not exist")
		return nil, nil
	}
	return repo, is
}

func (f *Forgejo) routePulls() {
	m := f.routes
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/pulls", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		q := r.URL.Query()
		var pulls []*Issue
		for _, is := range repo.Issues {
			if is.Pull != nil && (q.Get("state") == "all" || is.State == cmpOr(q.Get("state"), "open")) &&
				(q.Get("poster") == "" || is.User == q.Get("poster")) {
				pulls = append(pulls, is)
			}
		}
		slices.SortStableFunc(pulls, func(a, b *Issue) int {
			switch q.Get("sort") {
			case "recentclose":
				return b.ClosedAt.Compare(a.ClosedAt)
			case "recentupdate":
				return b.UpdatedAt.Compare(a.UpdatedAt)
			}
			return int(b.Number - a.Number)
		})
		var out []map[string]any
		for _, is := range pulls {
			out = append(out, f.pullJSON(repo, is))
		}
		page(f, w, r, out)
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		var opt struct {
			Head, Base, Title, Body string
		}
		if decode(r, &opt) != nil || opt.Title == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Title]: Required")
			return
		}
		headRepo, head := repo.Full(), opt.Head
		if owner, branch, ok := strings.Cut(opt.Head, ":"); ok {
			headRepo, head = owner+"/"+repo.Name, branch
		}
		is, status, msg := f.openPull(repo, headRepo, head, opt.Base, f.caller(r), opt.Title, opt.Body)
		if is == nil {
			apiError(w, status, msg)
			return
		}
		writeJSON(w, http.StatusCreated, f.pullJSON(repo, is))
	})
	// /pulls/{n}, /pulls/{n}.diff and /pulls/{base}/{owner}/{name}:{head}
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/pulls/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		rest := r.PathValue("rest")
		if n, err := strconv.ParseInt(strings.TrimSuffix(rest, ".diff"), 10, 64); err == nil {
			is := f.issue(repo, n)
			if is == nil || is.Pull == nil {
				apiError(w, http.StatusNotFound, "pull request does not exist")
				return
			}
			if strings.HasSuffix(rest, ".diff") {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				_, _ = w.Write([]byte(f.git.diff(repo.Full(), is.Pull.MergeBase, is.Pull.HeadSHA))) // a failed write reaches the client as a cut body
				return
			}
			writeJSON(w, http.StatusOK, f.pullJSON(repo, is))
			return
		}
		base, head, _ := strings.Cut(rest, "/")
		headRepo, branch, ok := strings.Cut(head, ":")
		if !ok {
			headRepo, branch = repo.Full(), head
		}
		for i := len(repo.Issues) - 1; i >= 0; i-- {
			if p := repo.Issues[i].Pull; p != nil && p.Base == base && p.HeadRepo == headRepo && p.Head == branch {
				writeJSON(w, http.StatusOK, f.pullJSON(repo, repo.Issues[i]))
				return
			}
		}
		apiError(w, http.StatusNotFound, "pull request does not exist")
	})
	m.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/pulls/{n}", func(w http.ResponseWriter, r *http.Request) {
		repo, is := f.pullOf(w, r, "write")
		if is == nil {
			return
		}
		var opt struct {
			Title, Body, State *string
		}
		if decode(r, &opt) != nil {
			apiError(w, http.StatusUnprocessableEntity, "invalid body")
			return
		}
		if opt.Title != nil {
			is.Title = *opt.Title
		}
		if opt.Body != nil {
			is.Body = *opt.Body
		}
		if opt.State != nil && !is.Pull.Merged {
			f.setState(is, *opt.State, f.caller(r))
		}
		writeJSON(w, http.StatusCreated, f.pullJSON(repo, is))
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/pulls/{n}/files", func(w http.ResponseWriter, r *http.Request) {
		repo, is := f.pullOf(w, r, "read")
		if is == nil {
			return
		}
		page(f, w, r, f.git.files(repo.Full(), is.Pull.MergeBase, is.Pull.HeadSHA))
	})
	// The merge: the head must be the one the caller judged, the pull
	// request mergeable, and a protected base's approvals, status checks
	// and merge whitelist met.
	// the update merges the base into the head branch, which the caller
	// must write: Forgejo answers 403 to a user with no write right on the
	// head's repository
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{n}/update", func(w http.ResponseWriter, r *http.Request) {
		repo, is := f.pullOf(w, r, "write")
		if is == nil {
			return
		}
		p := is.Pull
		if perm := f.permission(f.caller(r), f.repos[p.HeadRepo]); perm == "none" || perm == "read" {
			apiError(w, http.StatusForbidden, "")
			return
		}
		f.refreshPull(repo, is)
		sha, conflict, err := f.git.merge(repo.Full(), p.HeadSHA, f.git.branch(repo.Full(), p.Base), "Merge branch '"+p.Base+"' into "+p.Head)
		if err == nil && !conflict {
			if err = f.git.fetch(p.HeadRepo, repo.Full(), sha, "refs/forgetest/updated"); err == nil {
				if err = f.git.setRef(p.HeadRepo, "refs/heads/"+p.Head, sha); err == nil {
					err = f.git.deleteRef(p.HeadRepo, "refs/forgetest/updated")
				}
			}
		}
		switch {
		case err != nil:
			apiError(w, http.StatusInternalServerError, err.Error())
		case conflict:
			apiError(w, http.StatusConflict, "Merge conflict")
		default:
			f.refreshPulls()
			w.WriteHeader(http.StatusOK)
		}
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{n}/merge", func(w http.ResponseWriter, r *http.Request) {
		repo, is := f.pullOf(w, r, "write")
		if is == nil {
			return
		}
		var opt struct {
			Do           string `json:"Do"`
			HeadCommitID string `json:"head_commit_id"`
			Title        string `json:"MergeTitleField"`
			Message      string `json:"MergeMessageField"`
		}
		if decode(r, &opt) != nil || opt.Do != "merge" {
			apiError(w, http.StatusUnprocessableEntity, "[Do]: only merge is supported")
			return
		}
		p := is.Pull
		f.refreshPull(repo, is)
		login := f.caller(r)
		switch {
		case p.Merged:
			apiError(w, http.StatusMethodNotAllowed, "The PR is already merged")
			return
		case is.State != "open":
			apiError(w, http.StatusMethodNotAllowed, "The PR is closed")
			return
		case !p.Mergeable:
			apiError(w, http.StatusMethodNotAllowed, "Please try again later")
			return
		}
		if why := f.protected(repo, is, login); why != "" {
			apiError(w, http.StatusMethodNotAllowed, why)
			return
		}
		// Forgejo judges the protection before the head, and an empty head
		// fits every head
		if opt.HeadCommitID != "" && opt.HeadCommitID != p.HeadSHA {
			apiError(w, http.StatusConflict, "head out of date")
			return
		}
		if status, why := f.mergePull(repo, is, login, opt.Title, opt.Message); status != http.StatusOK {
			apiError(w, status, why)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{n}/reviews", func(w http.ResponseWriter, r *http.Request) {
		repo, is := f.pullOf(w, r, "read")
		if is == nil {
			return
		}
		var opt struct {
			Event    string `json:"event"`
			CommitID string `json:"commit_id"`
			Body     string `json:"body"`
		}
		if decode(r, &opt) != nil || !slices.Contains([]string{"APPROVED", "REQUEST_CHANGES", "COMMENT"}, opt.Event) {
			apiError(w, http.StatusUnprocessableEntity, "invalid review event")
			return
		}
		login := f.caller(r)
		if opt.Event != "COMMENT" && login == is.User {
			apiError(w, http.StatusUnprocessableEntity, "approve your own pull is not allowed")
			return
		}
		f.refreshPull(repo, is)
		rv := Review{User: login, State: opt.Event, CommitID: cmpOr(opt.CommitID, is.Pull.HeadSHA), Body: opt.Body}
		is.Pull.Reviews = append(is.Pull.Reviews, rv)
		writeJSON(w, http.StatusOK, map[string]any{"id": f.id(), "state": rv.State, "commit_id": rv.CommitID, "body": rv.Body, "user": userJSON(login)})
	})
}

// ProtectMain gives main of full the protection of the factory's own
// repositories: factory-merge alone merges, after one approval, which
// factory-gate may give. Their tokens are merge-tok and gate-tok.
func (f *Forgejo) ProtectMain(full string) {
	for user, token := range map[string]string{"factory-merge": "merge-tok", "factory-gate": "gate-tok"} {
		f.AddUser(user, "pw")
		f.AddToken(token, user)
		f.Grant(full, user, "write")
	}
	repo := f.Repo(full)
	f.Edit(func() {
		repo.Protections["main"] = map[string]any{"enable_merge_whitelist": true, "merge_whitelist_usernames": []any{"factory-merge"},
			"enable_approvals_whitelist": true, "approvals_whitelist_username": []any{"factory-gate"}, "required_approvals": float64(1),
			"dismiss_stale_approvals": true, "ignore_stale_approvals": true}
	})
}

// Merge merges pull request number of full at its head as the bot, whatever
// main's protection asks: a merge that a test starts from.
func (f *Forgejo) Merge(full string, number int64, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	repo := f.repos[full]
	is := f.issue(repo, number)
	f.refreshPull(repo, is)
	if status, why := f.mergePull(repo, is, f.BotUser, "", message); status != http.StatusOK {
		f.fatalf("merge of %s#%d: %d %s", full, number, status, why)
	}
}

// mergePull merges is into its base as login and answers the API's status,
// with why when it is no 200.
func (f *Forgejo) mergePull(repo *Repo, is *Issue, login, title, text string) (status int, why string) {
	p := is.Pull
	head := p.Head
	if p.HeadRepo != repo.Full() {
		head = p.HeadRepo + ":" + p.Head
	}
	message := cmpOr(strings.TrimSpace(title), "Merge pull request '"+is.Title+"' (#"+itoa(is.Number)+") from "+head+" into "+p.Base)
	if text = strings.TrimSpace(text); text != "" {
		message += "\n\n" + text
	}
	sha, conflict, err := f.git.merge(repo.Full(), f.git.branch(repo.Full(), p.Base), p.HeadSHA, message)
	if err == nil && !conflict {
		err = f.git.setRef(repo.Full(), "refs/heads/"+p.Base, sha)
	}
	switch {
	case err != nil:
		return http.StatusInternalServerError, err.Error()
	case conflict:
		return http.StatusConflict, "Merge conflict"
	}
	p.Merged, p.MergedAt, p.MergedBy, p.MergeCommit = true, f.now(), login, sha
	f.setState(is, "closed", login)
	f.refreshPulls()
	return http.StatusOK, ""
}

// protected answers why the base branch's protection refuses login's
// merge of is, "" when it allows it.
func (f *Forgejo) protected(r *Repo, is *Issue, login string) string {
	rule, ok := r.Protections[is.Pull.Base]
	if !ok {
		return ""
	}
	if rule["enable_merge_whitelist"] == true && !slices.Contains(anyStrings(rule["merge_whitelist_usernames"]), login) {
		return "User not allowed to merge PR"
	}
	if need, _ := rule["required_approvals"].(float64); need > 0 {
		var got float64
		for _, rv := range is.Pull.Reviews {
			if rule["enable_approvals_whitelist"] == true && !slices.Contains(anyStrings(rule["approvals_whitelist_username"]), rv.User) {
				continue
			}
			// an approval of an older head that came after the push counts, unless
			// the rule ignores stale ones
			if rv.State == "APPROVED" && !rv.Dismissed && (rule["ignore_stale_approvals"] != true || rv.CommitID == is.Pull.HeadSHA) {
				got++
			}
		}
		if got < need {
			return "Does not have enough approvals"
		}
	}
	if rule["enable_status_check"] == true {
		latest := map[string]string{}
		for _, s := range r.Statuses[is.Pull.HeadSHA] {
			latest[s.Context] = s.State
		}
		for _, c := range anyStrings(rule["status_check_contexts"]) {
			if latest[c] != "success" {
				return "Not all required status checks successful"
			}
		}
	}
	return ""
}

func anyStrings(v any) []string {
	var out []string
	if list, ok := v.([]any); ok {
		for _, s := range list {
			if s, ok := s.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}
