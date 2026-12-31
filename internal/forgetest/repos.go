package forgetest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

// Repo is one repository of the fake. Its git data lives in the store;
// the rest is here.
type Repo struct {
	Owner, Name   string
	Private       bool
	Fork          bool
	Parent        string // "owner/name" of a fork's parent
	HasActions    bool
	DefaultBranch string
	// CreatedAt is when the repository was made, by the real clock.
	CreatedAt time.Time
	// SizeKiB is what the API answers as the repository's size.
	SizeKiB       int64
	Collaborators map[string]string // login -> read, write or admin
	Hooks         []Hook
	Protections   map[string]map[string]any // by rule name, the fields as sent
	Secrets       map[string]string
	Keys          []DeployKey
	Mirrors       []PushMirror
	Labels        []Label
	Issues        []*Issue // issues and pull requests, by number - 1
	Statuses      map[string][]Status
	Actions       Actions
	// Migrated is the migration body that made the repository.
	Migrated map[string]any
}

// Full is "owner/name".
func (r *Repo) Full() string { return r.Owner + "/" + r.Name }

// Hook is a repository webhook.
type Hook struct {
	ID     int64             `json:"id"`
	Type   string            `json:"type"`
	Active bool              `json:"active"`
	Events []string          `json:"events"`
	Config map[string]string `json:"config"`
}

// DeployKey is a repository's deploy key.
type DeployKey struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Key      string `json:"key"`
	ReadOnly bool   `json:"read_only"`
}

// PushMirror is a repository's push mirror.
type PushMirror struct {
	RemoteName    string `json:"remote_name"`
	RemoteAddress string `json:"remote_address"`
	LastUpdate    string `json:"last_update"`
	LastError     string `json:"last_error"`
	BranchFilter  string `json:"branch_filter"`
}

// Label is a repository label.
type Label struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

// Status is a commit status.
type Status struct {
	ID          int64     `json:"id"`
	State       string    `json:"status"`
	Context     string    `json:"context"`
	TargetURL   string    `json:"target_url"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

// AddRepo creates the repository full ("owner/name") owned by its owner,
// private. With files, main holds one commit of them; without, the
// repository is empty.
func (f *Forgejo) AddRepo(full string, files map[string]string) *Repo {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, err := f.newRepo(full, true, "main")
	if err != nil {
		f.fatalf("%v", err)
	}
	if files != nil {
		if _, err := f.commitLocked(r, "main", "initial", files); err != nil {
			f.fatalf("%v", err)
		}
	}
	return r
}

// Repo is the repository full, or nil.
func (f *Forgejo) Repo(full string) *Repo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.repos[full]
}

// Commit commits files on branch of full, on top of its head (a new
// branch starts from the default branch's head), and answers the commit.
func (f *Forgejo) Commit(full, branch, message string, files map[string]string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	sha, err := f.commitLocked(f.repos[full], branch, message, files)
	if err != nil {
		f.fatalf("%v", err)
	}
	return sha
}

// CommitAt is Commit with the commit dated at (RFC 3339).
func (f *Forgejo) CommitAt(full, branch, message string, files map[string]string, at string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.git.date = at
	defer func() { f.git.date = "" }()
	sha, err := f.commitLocked(f.repos[full], branch, message, files)
	if err != nil {
		f.fatalf("%v", err)
	}
	return sha
}

// CommitMerge puts a merge of parents, of any repository, on branch: the first
// parent's tree with files.
func (f *Forgejo) CommitMerge(full, branch, message string, files map[string]string, parents ...string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range parents {
		for from := range f.repos {
			if f.git.rev(full, p) == "" && f.git.rev(from, p) != "" {
				_ = f.git.fetch(full, from, p, "refs/forgetest/parent")
				_ = f.git.deleteRef(full, "refs/forgetest/parent")
			}
		}
	}
	var changes []change
	for path, content := range files {
		changes = append(changes, change{Path: path, Content: []byte(content)})
	}
	sha, err := f.git.write(full, parents[0], changes, message, "", "")
	if err != nil {
		f.fatalf("%v", err)
	}
	args := []string{"commit-tree", sha + "^{tree}", "-m", message}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	if sha, err = f.git.git(full, args...); err == nil {
		err = f.git.setRef(full, "refs/heads/"+branch, sha)
	}
	if err != nil {
		f.fatalf("%v", err)
	}
	f.refreshPulls()
	return sha
}

// Branch is the head of branch in full, "" when there is none.
func (f *Forgejo) Branch(full, branch string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.git.branch(full, branch)
}

// Branches are the branches of full.
func (f *Forgejo) Branches(full string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.git.branches(full)
}

// SetBranch points branch of full at sha, a commit full holds.
func (f *Forgejo) SetBranch(full, branch, sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.git.setRef(full, "refs/heads/"+branch, sha); err != nil {
		f.fatalf("%v", err)
	}
	f.refreshPulls()
}

// File is the content of path at ref in full.
func (f *Forgejo) File(full, ref, path string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _, ok := f.git.read(full, ref, path)
	return string(b), ok
}

// Parents are the parents of commit sha in full.
func (f *Forgejo) Parents(full, sha string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.git.commit(full, sha)
	if err != nil {
		f.fatalf("%v", err)
	}
	return c.Parents
}

// Message is the message of commit sha in full.
func (f *Forgejo) Message(full, sha string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.git.commit(full, sha)
	if err != nil {
		f.fatalf("%v", err)
	}
	return c.Message
}

// GitURL is the clone URL of full.
func (f *Forgejo) GitURL(full string) string { return f.URL + "/" + full + ".git" }

func (f *Forgejo) commitLocked(r *Repo, branch, message string, files map[string]string) (string, error) {
	parent := f.git.branch(r.Full(), branch)
	if parent == "" {
		parent = f.git.branch(r.Full(), r.DefaultBranch)
	}
	var cs []change
	for _, p := range sortedKeys(files) {
		cs = append(cs, change{Path: p, Content: []byte(files[p])})
	}
	sha, err := f.git.write(r.Full(), parent, cs, message, "", "")
	if err != nil {
		return "", err
	}
	if err := f.git.setRef(r.Full(), "refs/heads/"+branch, sha); err != nil {
		return "", err
	}
	f.refreshPulls()
	return sha, nil
}

func (f *Forgejo) newRepo(full string, private bool, branch string) (*Repo, error) {
	owner, name, _ := strings.Cut(full, "/")
	if f.repos[full] != nil {
		return nil, errf("repository %s exists", full)
	}
	if err := f.git.init(full, branch); err != nil {
		return nil, err
	}
	r := &Repo{Owner: owner, Name: name, Private: private, HasActions: true, DefaultBranch: branch, SizeKiB: 23,
		Collaborators: map[string]string{}, Protections: map[string]map[string]any{}, Secrets: map[string]string{},
		Statuses: map[string][]Status{}, CreatedAt: time.Now()}
	f.repos[full] = r
	return r, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// permission is login's access to r: none, read, write, admin or owner.
func (f *Forgejo) permission(login string, r *Repo) string {
	u := f.users[login]
	switch {
	case u != nil && u.Admin, r.Owner == login:
		return "owner"
	case f.orgs[r.Owner] != nil && f.orgs[r.Owner].Owner == login:
		return "owner"
	}
	rank := map[string]int{"none": 0, "read": 1, "write": 2, "admin": 3, "owner": 4}
	best := "none"
	if !r.Private && login != "" {
		best = "read"
	}
	raise := func(p string) {
		if rank[p] > rank[best] {
			best = p
		}
	}
	raise(r.Collaborators[login])
	for _, t := range f.teams {
		if t.Org == r.Owner && slices.Contains(t.Members, login) && (t.IncludesAllRepositories || slices.Contains(t.Repos, r.Full())) {
			raise(t.UnitsMap["repo.code"])
		}
	}
	return best
}

// repo answers the repository of the request's owner and repo with at
// least the access need (read, write or admin), or writes the refusal:
// 404 for one the caller cannot see, 403 for one it may not change.
func (f *Forgejo) repo(w http.ResponseWriter, r *http.Request, need string) *Repo {
	full := r.PathValue("owner") + "/" + r.PathValue("repo")
	repo := f.repos[full]
	if repo == nil {
		apiError(w, http.StatusNotFound, "The target couldn't be found.")
		return nil
	}
	if tok := f.token(r); tok != nil {
		if len(tok.Repositories) > 0 && !slices.Contains(tok.Repositories, full) {
			apiError(w, http.StatusNotFound, "The target couldn't be found.")
			return nil
		}
		// Forgejo takes the scope's level from the method (requiredScopeLevel)
		if r.Method != http.MethodGet && !tok.writes() {
			apiError(w, http.StatusForbidden, "token does not have at least one of required scope(s): [write:repository]")
			return nil
		}
	}
	rank := map[string]int{"none": 0, "read": 1, "write": 2, "admin": 3, "owner": 3}
	got := f.permission(f.caller(r), repo)
	if rank[got] == 0 {
		apiError(w, http.StatusNotFound, "The target couldn't be found.")
		return nil
	}
	if rank[got] < rank[need] {
		apiError(w, http.StatusForbidden, "user should have a permission to "+need+" the repository")
		return nil
	}
	return repo
}

func (f *Forgejo) token(r *http.Request) *Token {
	if _, v, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok {
		return f.tokens[v]
	}
	return nil
}

func (t *Token) writes() bool {
	if len(t.Scopes) == 0 {
		return true
	}
	return slices.ContainsFunc(t.Scopes, func(s string) bool { return s == "all" || strings.HasPrefix(s, "write:") })
}

func (f *Forgejo) repoJSON(r *Repo, login string) map[string]any {
	perm := f.permission(login, r)
	var parent any
	if r.Parent != "" {
		parent = map[string]any{"full_name": r.Parent}
	}
	return map[string]any{"id": len(r.Full()), "name": r.Name, "full_name": r.Full(), "owner": userJSON(r.Owner),
		"private": r.Private, "fork": r.Fork, "parent": parent, "has_actions": r.HasActions,
		"default_branch": r.DefaultBranch, "empty": len(f.git.branches(r.Full())) == 0, "size": r.SizeKiB,
		"html_url": f.URL + "/" + r.Full(), "clone_url": f.GitURL(r.Full()), "created_at": r.CreatedAt,
		"permissions": map[string]bool{"admin": perm == "admin" || perm == "owner", "push": perm != "read" && perm != "none", "pull": perm != "none"}}
}

func (f *Forgejo) routeRepos() {
	m := f.routes
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "read"); repo != nil {
			writeJSON(w, http.StatusOK, f.repoJSON(repo, f.caller(r)))
		}
	})
	m.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		var opt struct {
			HasActions    *bool   `json:"has_actions"`
			DefaultBranch *string `json:"default_branch"`
			Private       *bool   `json:"private"`
		}
		if decode(r, &opt) != nil {
			apiError(w, http.StatusUnprocessableEntity, "invalid body")
			return
		}
		if opt.HasActions != nil {
			repo.HasActions = *opt.HasActions
		}
		if opt.Private != nil {
			repo.Private = *opt.Private
		}
		if opt.DefaultBranch != nil {
			if f.git.branch(repo.Full(), *opt.DefaultBranch) == "" {
				apiError(w, http.StatusNotFound, "branch does not exist")
				return
			}
			repo.DefaultBranch = *opt.DefaultBranch
		}
		writeJSON(w, http.StatusOK, f.repoJSON(repo, f.caller(r)))
	})
	m.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "admin"); repo != nil {
			if err := os.RemoveAll(f.git.dir(repo.Full())); err != nil {
				apiError(w, http.StatusInternalServerError, err.Error())
				return
			}
			delete(f.repos, repo.Full())
			w.WriteHeader(http.StatusNoContent)
		}
	})
	create := func(w http.ResponseWriter, r *http.Request, owner string) {
		var opt struct {
			Name          string `json:"name"`
			Private       bool   `json:"private"`
			AutoInit      bool   `json:"auto_init"`
			DefaultBranch string `json:"default_branch"`
		}
		if decode(r, &opt) != nil || opt.Name == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Name]: Required")
			return
		}
		repo, err := f.newRepo(owner+"/"+opt.Name, opt.Private, cmpOr(opt.DefaultBranch, "main"))
		if err != nil {
			apiError(w, http.StatusConflict, "The repository with the same name already exists.")
			return
		}
		if opt.AutoInit {
			if _, err := f.commitLocked(repo, repo.DefaultBranch, "Initial commit", map[string]string{"README.md": "# " + opt.Name + "\n"}); err != nil {
				apiError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		writeJSON(w, http.StatusCreated, f.repoJSON(repo, f.caller(r)))
	}
	m.HandleFunc("POST /api/v1/orgs/{org}/repos", func(w http.ResponseWriter, r *http.Request) {
		org := f.orgs[r.PathValue("org")]
		if org == nil {
			apiError(w, http.StatusNotFound, "org does not exist")
			return
		}
		if login := f.caller(r); org.Owner != login && (f.users[login] == nil || !f.users[login].Admin) {
			apiError(w, http.StatusForbidden, "Given user is not owner of organization.")
			return
		}
		create(w, r, org.Name)
	})
	m.HandleFunc("POST /api/v1/repos/migrate", func(w http.ResponseWriter, r *http.Request) {
		if !f.admin(w, r) {
			return
		}
		var opt map[string]any
		if decode(r, &opt) != nil {
			apiError(w, http.StatusUnprocessableEntity, "invalid body")
			return
		}
		owner, _ := opt["repo_owner"].(string)
		name, _ := opt["repo_name"].(string)
		repo, err := f.newRepo(owner+"/"+name, opt["private"] == true, "main")
		if err != nil {
			apiError(w, http.StatusConflict, "The repository with the same name already exists.")
			return
		}
		repo.Migrated = opt
		if msg := f.migrateClone(repo, opt); msg != "" {
			apiError(w, http.StatusInternalServerError, msg)
			return
		}
		writeJSON(w, http.StatusCreated, f.repoJSON(repo, f.caller(r)))
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/forks", func(w http.ResponseWriter, r *http.Request) {
		up := f.repo(w, r, "read")
		if up == nil {
			return
		}
		var opt struct {
			Name string `json:"name"`
		}
		_ = decode(r, &opt) // an absent name keeps the upstream's
		full := f.caller(r) + "/" + cmpOr(opt.Name, up.Name)
		if f.repos[full] != nil {
			apiError(w, http.StatusConflict, "repository is already forked by user")
			return
		}
		if err := f.git.copy(up.Full(), full); err != nil {
			apiError(w, http.StatusInternalServerError, err.Error())
			return
		}
		owner, name, _ := strings.Cut(full, "/")
		fork := &Repo{Owner: owner, Name: name, Private: up.Private, Fork: true, Parent: up.Full(), HasActions: true,
			DefaultBranch: up.DefaultBranch, SizeKiB: up.SizeKiB, Collaborators: map[string]string{},
			Protections: map[string]map[string]any{}, Secrets: map[string]string{}, Statuses: map[string][]Status{}}
		f.repos[full] = fork
		writeJSON(w, http.StatusAccepted, f.repoJSON(fork, f.caller(r)))
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/sync_fork", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		behind, parentHead := 0, ""
		if repo.Parent != "" {
			parentHead = f.git.branch(repo.Parent, f.repos[repo.Parent].DefaultBranch)
			_ = f.git.fetch(repo.Full(), repo.Parent, parentHead, "refs/forgetest/parent")
			behind = len(f.git.list(repo.Full(), parentHead, "^"+f.git.branch(repo.Full(), repo.DefaultBranch)))
		}
		writeJSON(w, http.StatusOK, map[string]any{"allowed": repo.Parent != "", "commits_behind": behind, "base_commit": parentHead,
			"forked_commit": f.git.branch(repo.Full(), repo.DefaultBranch)})
	})
	// a fork's default branch moves to its parent's head, a fast-forward only
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/sync_fork", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "write")
		if repo == nil {
			return
		}
		if repo.Parent == "" {
			apiError(w, http.StatusBadRequest, "the repository is no fork")
			return
		}
		parentHead := f.git.branch(repo.Parent, f.repos[repo.Parent].DefaultBranch)
		if err := f.git.fetch(repo.Full(), repo.Parent, parentHead, "refs/forgetest/parent"); err != nil {
			apiError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if ahead := f.git.list(repo.Full(), f.git.branch(repo.Full(), repo.DefaultBranch), "^"+parentHead); len(ahead) > 0 {
			apiError(w, http.StatusConflict, "the fork has commits its parent lacks")
			return
		}
		if err := f.git.setRef(repo.Full(), "refs/heads/"+repo.DefaultBranch, parentHead); err != nil {
			apiError(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// collaborators and assignees
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/collaborators", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "read"); repo != nil {
			var users []map[string]any
			for _, login := range sortedKeys(repo.Collaborators) {
				users = append(users, userJSON(login))
			}
			page(f, w, r, users)
		}
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/collaborators/{user}", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "read"); repo != nil {
			if repo.Collaborators[r.PathValue("user")] == "" {
				apiError(w, http.StatusNotFound, "user is not a collaborator")
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/collaborators/{user}/permission", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "read"); repo != nil {
			login := r.PathValue("user")
			if f.users[login] == nil {
				apiError(w, http.StatusNotFound, "user does not exist")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"permission": f.permission(login, repo), "user": userJSON(login)})
		}
	})
	m.HandleFunc("PUT /api/v1/repos/{owner}/{repo}/collaborators/{user}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		var opt struct {
			Permission string `json:"permission"`
		}
		_ = decode(r, &opt) // an absent permission is write
		if f.users[r.PathValue("user")] == nil {
			apiError(w, http.StatusUnprocessableEntity, "user does not exist")
			return
		}
		repo.Collaborators[r.PathValue("user")] = cmpOr(opt.Permission, "write")
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/collaborators/{user}", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "admin"); repo != nil {
			delete(repo.Collaborators, r.PathValue("user"))
			w.WriteHeader(http.StatusNoContent)
		}
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/assignees", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		var users []map[string]any
		logins := sortedKeys(f.users)
		for _, login := range logins {
			if p := f.permission(login, repo); (p == "write" || p == "admin" || p == "owner") && !f.users[login].Admin {
				users = append(users, userJSON(login))
			}
		}
		writeJSON(w, http.StatusOK, users)
	})

	// hooks
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/hooks", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "admin"); repo != nil {
			page(f, w, r, repo.Hooks)
		}
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/hooks", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		var h Hook
		if decode(r, &h) != nil || h.Config["url"] == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Config]: url required")
			return
		}
		h.ID = f.id()
		delete(h.Config, "secret")
		repo.Hooks = append(repo.Hooks, h)
		writeJSON(w, http.StatusCreated, h)
	})
	m.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/hooks/{id}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		i := slices.IndexFunc(repo.Hooks, func(h Hook) bool { return h.ID == pathInt(r, "id") })
		if i < 0 {
			apiError(w, http.StatusNotFound, "hook does not exist")
			return
		}
		repo.Hooks = slices.Delete(repo.Hooks, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	})

	// branch protections
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/branch_protections/{name...}", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "admin"); repo != nil {
			p, ok := repo.Protections[r.PathValue("name")]
			if !ok {
				apiError(w, http.StatusNotFound, "branch protection does not exist")
				return
			}
			writeJSON(w, http.StatusOK, p)
		}
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/branch_protections", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		var p map[string]any
		if decode(r, &p) != nil {
			apiError(w, http.StatusUnprocessableEntity, "invalid body")
			return
		}
		name, _ := p["rule_name"].(string)
		if _, ok := repo.Protections[name]; ok {
			apiError(w, http.StatusForbidden, "Branch protection already exist")
			return
		}
		repo.Protections[name] = p
		writeJSON(w, http.StatusCreated, p)
	})
	m.HandleFunc("PATCH /api/v1/repos/{owner}/{repo}/branch_protections/{name...}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		p, ok := repo.Protections[r.PathValue("name")]
		if !ok {
			apiError(w, http.StatusNotFound, "branch protection does not exist")
			return
		}
		var edit map[string]any
		if decode(r, &edit) != nil {
			apiError(w, http.StatusUnprocessableEntity, "invalid body")
			return
		}
		for k, v := range edit {
			p[k] = v
		}
		writeJSON(w, http.StatusOK, p)
	})
	m.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/branch_protections/{name...}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		if _, ok := repo.Protections[r.PathValue("name")]; !ok {
			apiError(w, http.StatusNotFound, "branch protection does not exist")
			return
		}
		delete(repo.Protections, r.PathValue("name"))
		w.WriteHeader(http.StatusNoContent)
	})

	// Actions secrets, deploy keys, push mirrors
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/actions/secrets", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "admin"); repo != nil {
			var out []map[string]any
			for _, name := range sortedKeys(repo.Secrets) {
				out = append(out, map[string]any{"name": name})
			}
			page(f, w, r, out)
		}
	})
	m.HandleFunc("PUT /api/v1/repos/{owner}/{repo}/actions/secrets/{name}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		var opt struct {
			Data string `json:"data"`
		}
		if decode(r, &opt) != nil {
			apiError(w, http.StatusUnprocessableEntity, "invalid body")
			return
		}
		name := r.PathValue("name")
		if up := strings.ToUpper(name); strings.HasPrefix(up, "FORGEJO_") || strings.HasPrefix(up, "GITEA_") || strings.HasPrefix(up, "GITHUB_") {
			apiError(w, http.StatusBadRequest, "invalid secret name")
			return
		}
		_, existed := repo.Secrets[name]
		repo.Secrets[name] = opt.Data
		if existed {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	m.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/actions/secrets/{name}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		if _, ok := repo.Secrets[r.PathValue("name")]; !ok {
			apiError(w, http.StatusNotFound, "secret does not exist")
			return
		}
		delete(repo.Secrets, r.PathValue("name"))
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/keys", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "admin"); repo != nil {
			page(f, w, r, repo.Keys)
		}
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/keys", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		var k DeployKey
		if decode(r, &k) != nil || k.Key == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Key]: Required")
			return
		}
		k.ID = f.id()
		repo.Keys = append(repo.Keys, k)
		writeJSON(w, http.StatusCreated, k)
	})
	m.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/keys/{id}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		i := slices.IndexFunc(repo.Keys, func(k DeployKey) bool { return k.ID == pathInt(r, "id") })
		if i < 0 {
			apiError(w, http.StatusNotFound, "deploy key does not exist")
			return
		}
		repo.Keys = slices.Delete(repo.Keys, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/push_mirrors", func(w http.ResponseWriter, r *http.Request) {
		if repo := f.repo(w, r, "admin"); repo != nil {
			page(f, w, r, repo.Mirrors)
		}
	})
	m.HandleFunc("POST /api/v1/repos/{owner}/{repo}/push_mirrors", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		var pm PushMirror
		if decode(r, &pm) != nil {
			apiError(w, http.StatusUnprocessableEntity, "invalid body")
			return
		}
		pm.RemoteName, pm.LastUpdate = fmt.Sprintf("remote_mirror_%d", f.id()), "1970-01-01T00:00:00Z"
		repo.Mirrors = append(repo.Mirrors, pm)
		writeJSON(w, http.StatusOK, pm)
	})
	m.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/push_mirrors/{name}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "admin")
		if repo == nil {
			return
		}
		i := slices.IndexFunc(repo.Mirrors, func(pm PushMirror) bool { return pm.RemoteName == r.PathValue("name") })
		if i < 0 {
			apiError(w, http.StatusNotFound, "push mirror does not exist")
			return
		}
		repo.Mirrors = slices.Delete(repo.Mirrors, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	})

	m.HandleFunc("GET /attachments/{uuid}", func(w http.ResponseWriter, r *http.Request) {
		b, ok := f.attach[r.PathValue("uuid")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b) // a failed write reaches the client as a cut body
	})
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

var _ = json.Marshal

// Grant makes login a collaborator of full with permission (read, write
// or admin).
func (f *Forgejo) Grant(full, login, permission string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[full].Collaborators[login] = permission
}
