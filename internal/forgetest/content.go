package forgetest

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (f *Forgejo) branchJSON(r *Repo, name string) map[string]any {
	sha := f.git.branch(r.Full(), name)
	c, _ := f.git.commit(r.Full(), sha)
	rule, protected := r.Protections[name]
	return map[string]any{"name": name, "protected": protected, "required_approvals": rule["required_approvals"],
		"commit": map[string]any{"id": sha, "message": c.Message, "url": f.URL + "/" + r.Full() + "/commit/" + sha}}
}

// commitJSON is a commit as the API answers it; files lists the paths it
// changes against its first parent.
func (f *Forgejo) commitJSON(r *Repo, c commit, files bool) map[string]any {
	parents := []map[string]any{}
	for _, p := range c.Parents {
		parents = append(parents, map[string]any{"sha": p, "url": f.URL + "/api/v1/repos/" + r.Full() + "/git/commits/" + p})
	}
	out := map[string]any{"sha": c.SHA, "url": f.URL + "/api/v1/repos/" + r.Full() + "/git/commits/" + c.SHA,
		"html_url": f.URL + "/" + r.Full() + "/commit/" + c.SHA, "created": c.CommitDate,
		"commit": map[string]any{"message": c.Message, "tree": map[string]string{"sha": c.Tree},
			"author":    map[string]string{"name": c.Author, "email": c.AuthorEmail, "date": c.AuthorDate},
			"committer": map[string]string{"name": c.Committer, "email": c.CommitterEmail, "date": c.CommitDate}},
		"author": f.userByEmail(c.AuthorEmail), "committer": f.userByEmail(c.CommitterEmail), "parents": parents}
	if files {
		var fs []map[string]string
		for _, p := range f.git.changed(r.Full(), c.SHA) {
			fs = append(fs, map[string]string{"filename": p})
		}
		out["files"] = fs
	}
	return out
}

func (f *Forgejo) userByEmail(email string) any {
	for _, u := range f.users {
		if u.Email == email {
			return userJSON(u.Login)
		}
	}
	return nil
}

func (f *Forgejo) contentJSON(r *Repo, ref, p string) (any, bool) {
	if len(f.git.branches(r.Full())) == 0 {
		return []any{}, true
	}
	sha := f.git.rev(r.Full(), ref)
	if sha == "" {
		return nil, false
	}
	if b, blob, ok := f.git.read(r.Full(), sha, p); ok {
		return map[string]any{"name": path.Base(p), "path": p, "sha": blob, "type": "file", "size": len(b),
			"encoding": "base64", "content": base64.StdEncoding.EncodeToString(b)}, true
	}
	es, ok := f.git.tree(r.Full(), sha, p, false)
	if !ok {
		return nil, false
	}
	list := []map[string]any{}
	for _, e := range es {
		kind := map[string]string{"blob": "file", "tree": "dir"}[e.Type]
		list = append(list, map[string]any{"name": e.Path, "path": strings.TrimPrefix(p+"/"+e.Path, "/"), "sha": e.SHA, "type": kind})
	}
	return list, true
}

func (f *Forgejo) routeGit() {
	m := f.routes
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/branches", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		var out []map[string]any
		for _, b := range f.git.branches(repo.Full()) {
			out = append(out, f.branchJSON(repo, b))
		}
		page(f, w, r, out)
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/branches/{branch...}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		if f.git.branch(repo.Full(), r.PathValue("branch")) == "" {
			apiError(w, http.StatusNotFound, "branch does not exist")
			return
		}
		writeJSON(w, http.StatusOK, f.branchJSON(repo, r.PathValue("branch")))
	})
	m.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/branches/{branch...}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "write")
		if repo == nil {
			return
		}
		name := r.PathValue("branch")
		switch {
		case f.git.branch(repo.Full(), name) == "":
			apiError(w, http.StatusNotFound, "branch does not exist")
		case name == repo.DefaultBranch:
			apiError(w, http.StatusForbidden, "can not delete the default branch")
		case repo.Protections[name] != nil:
			apiError(w, http.StatusForbidden, "branch protected")
		default:
			if err := f.git.deleteRef(repo.Full(), "refs/heads/"+name); err != nil {
				apiError(w, http.StatusInternalServerError, err.Error())
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/branches", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "write")
		if repo == nil {
			return
		}
		var opt struct {
			New    string `json:"new_branch_name"`
			Old    string `json:"old_branch_name"`
			OldRef string `json:"old_ref_name"`
		}
		if decode(r, &opt) != nil || opt.New == "" {
			apiError(w, http.StatusUnprocessableEntity, "[NewBranchName]: Required")
			return
		}
		from := f.git.branch(repo.Full(), cmpOr(opt.Old, repo.DefaultBranch))
		if opt.OldRef != "" {
			from = f.git.rev(repo.Full(), opt.OldRef)
		}
		switch {
		case from == "":
			apiError(w, http.StatusNotFound, "old branch does not exist")
		case f.git.branch(repo.Full(), opt.New) != "":
			apiError(w, http.StatusConflict, "The branch already exists.")
		default:
			if err := f.git.setRef(repo.Full(), "refs/heads/"+opt.New, from); err != nil {
				apiError(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusCreated, f.branchJSON(repo, opt.New))
		}
	})

	// The commit list: sha (a ref, the default branch by default), not (a
	// ref whose history is left out), path, page and limit, newest first.
	// A path no listed commit touched answers 404 FileCommitsCount, as
	// Forgejo 17.0.1 does.
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/commits", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		q := r.URL.Query()
		head := f.git.rev(repo.Full(), cmpOr(q.Get("sha"), repo.DefaultBranch))
		if head == "" {
			apiError(w, http.StatusNotFound, "object does not exist")
			return
		}
		args := []string{head}
		if not := q.Get("not"); not != "" {
			sha := f.git.rev(repo.Full(), not)
			if sha == "" {
				apiError(w, http.StatusNotFound, "object does not exist")
				return
			}
			args = append(args, "^"+sha)
		}
		if p := q.Get("path"); p != "" {
			args = append(args, "--", p)
		}
		shas := f.git.list(repo.Full(), args...)
		if q.Get("path") != "" && len(shas) == 0 {
			apiError(w, http.StatusNotFound, "FileCommitsCount")
			return
		}
		files := q.Get("files") != "false"
		var out []map[string]any
		for _, sha := range shas {
			c, _ := f.git.commit(repo.Full(), sha)
			out = append(out, f.commitJSON(repo, c, files))
		}
		page(f, w, r, out)
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/git/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		sha := f.git.rev(repo.Full(), r.PathValue("sha"))
		if sha == "" {
			apiError(w, http.StatusNotFound, "object does not exist")
			return
		}
		c, _ := f.git.commit(repo.Full(), sha)
		writeJSON(w, http.StatusOK, f.commitJSON(repo, c, r.URL.Query().Get("files") != "false"))
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/raw/{path...}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		ref := cmpOr(r.URL.Query().Get("ref"), repo.DefaultBranch)
		b, _, ok := f.git.read(repo.Full(), ref, r.PathValue("path"))
		if !ok {
			apiError(w, http.StatusNotFound, "file does not exist")
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(b) // a failed write reaches the client as a cut body
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		out, ok := f.contentJSON(repo, cmpOr(r.URL.Query().Get("ref"), repo.DefaultBranch), r.PathValue("path"))
		if !ok {
			apiError(w, http.StatusNotFound, "object does not exist")
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	// One commit of several files: create needs an absent file, update and
	// delete the blob sha of the file they change. An empty repository
	// takes its first commit on branch. An empty list of files is an empty
	// commit; Forgejo's Required refuses only a missing list.
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/contents", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "write")
		if repo == nil {
			return
		}
		var opt struct {
			Branch    string `json:"branch"`
			NewBranch string `json:"new_branch"`
			Message   string `json:"message"`
			Files     []struct {
				Operation string `json:"operation"`
				Path      string `json:"path"`
				Content   string `json:"content"`
				SHA       string `json:"sha"`
			} `json:"files"`
		}
		if decode(r, &opt) != nil || opt.Files == nil {
			apiError(w, http.StatusUnprocessableEntity, "[Files]: Required")
			return
		}
		branch := cmpOr(opt.Branch, repo.DefaultBranch)
		parent := f.git.branch(repo.Full(), branch)
		empty := len(f.git.branches(repo.Full())) == 0
		if parent == "" && !empty {
			apiError(w, http.StatusNotFound, "branch does not exist ["+branch+"]")
			return
		}
		target := branch
		if opt.NewBranch != "" {
			if f.git.branch(repo.Full(), opt.NewBranch) != "" {
				apiError(w, http.StatusConflict, "branch already exists ["+opt.NewBranch+"]")
				return
			}
			target = opt.NewBranch
		}
		var changes []change
		for _, file := range opt.Files {
			_, blob, exists := f.git.read(repo.Full(), parent, file.Path)
			if parent == "" {
				exists = false
			}
			content, err := base64.StdEncoding.DecodeString(file.Content)
			if err != nil {
				apiError(w, http.StatusUnprocessableEntity, "invalid base64 content")
				return
			}
			switch {
			case file.Operation == "create" && exists:
				apiError(w, http.StatusUnprocessableEntity, "repository file already exists [path: "+file.Path+"]")
				return
			case file.Operation != "create" && !exists:
				apiError(w, http.StatusNotFound, "repository file does not exist [path: "+file.Path+"]")
				return
			case file.Operation != "create" && file.SHA != blob:
				apiError(w, http.StatusConflict, "sha does not match [given: "+file.SHA+", expected: "+blob+"]")
				return
			case file.Operation == "delete":
				changes = append(changes, change{Path: file.Path})
			default:
				changes = append(changes, change{Path: file.Path, Content: append([]byte{}, content...)})
			}
		}
		u := f.users[f.caller(r)]
		name, email := "", ""
		if u != nil {
			name, email = u.Login, u.Email
		}
		sha, err := f.git.write(repo.Full(), parent, changes, opt.Message, name, email)
		if err == nil {
			err = f.git.setRef(repo.Full(), "refs/heads/"+target, sha)
		}
		if err != nil {
			apiError(w, http.StatusInternalServerError, err.Error())
			return
		}
		f.refreshPulls()
		c, _ := f.git.commit(repo.Full(), sha)
		var files []any
		for _, file := range opt.Files {
			files = append(files, map[string]any{"path": file.Path, "content": file.Content, "encoding": "base64"})
		}
		writeJSON(w, http.StatusCreated, map[string]any{"commit": f.commitJSON(repo, c, false), "files": files})
	})
	// A tree, paged by TreeItems entries; total_count counts them all.
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/git/trees/{sha}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		sha := f.git.rev(repo.Full(), r.PathValue("sha"))
		if sha == "" {
			sha = f.git.treeRev(repo.Full(), r.PathValue("sha"))
		}
		es, ok := f.git.tree(repo.Full(), sha, "", r.URL.Query().Get("recursive") == "true")
		if sha == "" || !ok {
			apiError(w, http.StatusNotFound, "object does not exist")
			return
		}
		p, _ := strconv.Atoi(r.URL.Query().Get("page"))
		p = max(p, 1)
		from := min((p-1)*f.TreeItems, len(es))
		to := min(from+f.TreeItems, len(es))
		writeJSON(w, http.StatusOK, map[string]any{"sha": sha, "tree": append([]entry{}, es[from:to]...),
			"truncated": len(es) > f.TreeItems, "page": p, "total_count": len(es)})
	})
	// compare base...head, head a ref of this repository or
	// "owner:ref" of its fork owner holds: the commits head has that base
	// lacks, oldest first.
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/compare/{basehead...}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		base, head, ok := strings.Cut(r.PathValue("basehead"), "...")
		if !ok {
			apiError(w, http.StatusNotFound, "no ... in the comparison")
			return
		}
		from := repo
		if owner, ref, ok := strings.Cut(head, ":"); ok {
			from, head = f.repos[owner+"/"+repo.Name], ref
		}
		if from == nil {
			apiError(w, http.StatusNotFound, "head repository does not exist")
			return
		}
		headSHA, baseSHA := f.git.rev(from.Full(), head), f.git.rev(repo.Full(), base)
		if headSHA == "" || baseSHA == "" {
			apiError(w, http.StatusNotFound, "object does not exist")
			return
		}
		if from != repo {
			if err := f.git.fetch(repo.Full(), from.Full(), headSHA, "refs/forgetest/compare"); err != nil {
				apiError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		shas := f.git.list(repo.Full(), "--reverse", headSHA, "^"+baseSHA)
		commits := []map[string]any{}
		for _, sha := range shas {
			c, _ := f.git.commit(repo.Full(), sha)
			commits = append(commits, f.commitJSON(repo, c, false))
		}
		writeJSON(w, http.StatusOK, map[string]any{"total_commits": len(commits), "commits": commits})
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/commits/{ref}/status", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		sha := f.git.rev(repo.Full(), r.PathValue("ref"))
		latest := map[string]Status{}
		var order []string
		for _, s := range repo.Statuses[sha] {
			if _, ok := latest[s.Context]; !ok {
				order = append(order, s.Context)
			}
			latest[s.Context] = s
		}
		statuses, state := []Status{}, ""
		rank := map[string]int{"success": 1, "pending": 2, "warning": 2, "failure": 3, "error": 4}
		for _, c := range order {
			statuses = append(statuses, latest[c])
			if rank[latest[c].State] > rank[state] {
				state = latest[c].State
			}
		}
		if len(statuses) > 0 && state == "" {
			state = "success"
		}
		writeJSON(w, http.StatusOK, map[string]any{"sha": sha, "state": state, "statuses": statuses, "total_count": len(statuses)})
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/commits/{ref}/statuses", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		sha := f.git.rev(repo.Full(), r.PathValue("ref"))
		all := slices.Concat(repo.Statuses[sha], jobStatuses(repo, sha))
		slices.SortStableFunc(all, func(a, b Status) int { return a.CreatedAt.Compare(b.CreatedAt) })
		// as Forgejo 17: highestindex and oldest put the oldest first, and
		// leastindex, recentupdate and no word at all the newest
		if s := r.URL.Query().Get("sort"); s != "highestindex" && s != "oldest" {
			slices.Reverse(all)
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		from := min(len(all), max(page-1, 0)*50)
		writeJSON(w, http.StatusOK, append([]Status{}, all[from:min(len(all), from+50)]...))
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/statuses/{sha}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "write")
		if repo == nil {
			return
		}
		var opt struct {
			State       string `json:"state"`
			Context     string `json:"context"`
			Description string `json:"description"`
			TargetURL   string `json:"target_url"`
		}
		if decode(r, &opt) != nil || !slices.Contains([]string{"pending", "success", "error", "failure", "warning"}, opt.State) {
			apiError(w, http.StatusUnprocessableEntity, "invalid state")
			return
		}
		s := Status{State: opt.State, Context: cmpOr(opt.Context, "default"), Description: opt.Description, TargetURL: opt.TargetURL}
		f.addStatusLocked(repo, r.PathValue("sha"), s)
		writeJSON(w, http.StatusCreated, s)
	})
}

// jobStatuses are the statuses that Forgejo's Actions wrote on sha as the jobs
// of its runs started and ended.
func jobStatuses(repo *Repo, sha string) (out []Status) {
	for _, run := range repo.Actions.Runs {
		if run.CommitSHA != sha {
			continue
		}
		for i, j := range run.Jobs {
			s := Status{Context: "ci / " + j.Name + " (" + run.Event + ")", TargetURL: fmt.Sprintf("/%s/actions/runs/%d/jobs/%d", repo.Full(), run.Index, i)}
			if !j.Started.IsZero() {
				s.State, s.Description, s.CreatedAt = "pending", "Has started running", j.Started
				out = append(out, s)
			}
			if done(j.Status) && !j.NoEnd {
				s.State, s.Description, s.CreatedAt = "failure", "", j.Stopped
				if j.Stopped.IsZero() { // long ago, where the test names no time
					s.CreatedAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
				}
				if j.Status == "success" || j.Status == "skipped" {
					s.State = j.Status
				}
				out = append(out, s)
			}
		}
	}
	return out
}

// AddStatus adds a commit status to sha of full.
func (f *Forgejo) AddStatus(full, sha, context, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addStatusLocked(f.repos[full], sha, Status{Context: context, State: state, TargetURL: f.URL + "/" + full + "/actions/runs/1/jobs/0"})
}

func (f *Forgejo) addStatusLocked(r *Repo, sha string, s Status) {
	s.ID, s.CreatedAt = f.id(), f.now()
	r.Statuses[sha] = append(r.Statuses[sha], s)
}

// serveGit answers git's smart HTTP protocol at /<owner>/<name>.git/,
// to a caller with the password or a token of a user that may read, and
// for a push write, the repository.
func (f *Forgejo) serveGit(w http.ResponseWriter, r *http.Request) {
	full, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), ".git/")
	f.mu.Lock()
	repo, login := f.repos[full], ""
	if u, pw, ok := r.BasicAuth(); ok {
		if usr := f.users[u]; usr != nil && usr.Password == pw {
			login = u
		} else if tok := f.tokens[pw]; tok != nil && tok.User == u {
			login = u
		}
	}
	push := r.URL.Query().Get("service") == "git-receive-pack" || strings.HasSuffix(r.URL.Path, "/git-receive-pack")
	need := map[bool]string{true: "write", false: "read"}[push]
	rank := map[string]int{"none": 0, "read": 1, "write": 2, "admin": 3, "owner": 3}
	allowed := repo != nil && login != "" && rank[f.permission(login, repo)] >= rank[need]
	f.mu.Unlock()
	if !allowed {
		w.Header().Set("WWW-Authenticate", `Basic realm="forgetest"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	f.git.serve(w, r)
	if push && r.Method == http.MethodPost {
		f.mu.Lock()
		f.refreshPulls()
		f.mu.Unlock()
	}
}
