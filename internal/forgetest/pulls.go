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
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/pulls/{n}/commits", func(w http.ResponseWriter, r *http.Request) {
		repo, is := f.pullOf(w, r, "read")
		if is == nil {
			return
		}
		var out []map[string]any
		for _, sha := range f.git.list(repo.Full(), is.Pull.HeadSHA, "^"+is.Pull.MergeBase) {
			c, _ := f.git.commit(repo.Full(), sha)
			out = append(out, f.commitJSON(repo, c, r.URL.Query().Get("files") != "false"))
		}
		page(f, w, r, out)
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
		case opt.HeadCommitID != "" && opt.HeadCommitID != p.HeadSHA:
			apiError(w, http.StatusConflict, "head out of date")
			return
		case !p.Mergeable:
			apiError(w, http.StatusMethodNotAllowed, "Please try again later")
			return
		}
		if why := f.protected(repo, is, login); why != "" {
			apiError(w, http.StatusMethodNotAllowed, why)
			return
		}
		head := p.Base
		if p.HeadRepo != repo.Full() {
			head = p.HeadRepo + ":" + p.Head
		} else {
			head = p.Head
		}
		message := cmpOr(strings.TrimSpace(opt.Title), "Merge pull request '"+is.Title+"' (#"+itoa(is.Number)+") from "+head+" into "+p.Base)
		if msg := strings.TrimSpace(opt.Message); msg != "" {
			message += "\n\n" + msg
		}
		sha, conflict, err := f.git.merge(repo.Full(), f.git.branch(repo.Full(), p.Base), p.HeadSHA, message)
		if err == nil && !conflict {
			err = f.git.setRef(repo.Full(), "refs/heads/"+p.Base, sha)
		}
		switch {
		case err != nil:
			apiError(w, http.StatusInternalServerError, err.Error())
			return
		case conflict:
			apiError(w, http.StatusConflict, "Merge conflict")
			return
		}
		p.Merged, p.MergedAt, p.MergedBy, p.MergeCommit = true, f.now(), login, sha
		f.setState(is, "closed", login)
		f.refreshPulls()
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
	// The update merges the base into the head branch, on the head's
	// repository: a branch that holds the base already stays, and a
	// conflict answers 409.
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{n}/update", func(w http.ResponseWriter, r *http.Request) {
		repo, is := f.pullOf(w, r, "read")
		if is == nil {
			return
		}
		p := is.Pull
		if is.State != "open" {
			apiError(w, http.StatusUnprocessableEntity, "the pull request is closed")
			return
		}
		if rank := map[string]int{"write": 2, "admin": 3, "owner": 3}; rank[f.permission(f.caller(r), f.repos[p.HeadRepo])] < 2 {
			apiError(w, http.StatusForbidden, "user may not update the head branch")
			return
		}
		f.refreshPull(repo, is)
		base := f.git.branch(repo.Full(), p.Base)
		if len(f.git.list(repo.Full(), base, "^"+p.HeadSHA)) == 0 {
			w.WriteHeader(http.StatusOK)
			return
		}
		if err := f.git.fetch(p.HeadRepo, repo.Full(), base, "refs/forgetest/base"); err != nil {
			apiError(w, http.StatusInternalServerError, err.Error())
			return
		}
		sha, conflict, err := f.git.merge(p.HeadRepo, p.HeadSHA, base, "Merge branch '"+p.Base+"' into "+p.Head)
		if err == nil && !conflict {
			err = f.git.setRef(p.HeadRepo, "refs/heads/"+p.Head, sha)
		}
		switch {
		case err != nil:
			apiError(w, http.StatusInternalServerError, err.Error())
		case conflict:
			apiError(w, http.StatusConflict, "merge conflict")
		default:
			f.refreshPulls()
			w.WriteHeader(http.StatusOK)
		}
	})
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
			if rv.State == "APPROVED" && (rule["dismiss_stale_approvals"] != true || rv.CommitID == is.Pull.HeadSHA) {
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
