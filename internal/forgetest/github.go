package forgetest

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// GitHub is a fake of the GitHub REST API the factory's exports call, and
// of GitHub's git over HTTP, on one server: the API at URL, git at
// URL/<owner>/<name>.git.
type GitHub struct {
	URL string

	t        testing.TB
	git      *store
	mu       sync.Mutex
	tokens   map[string]string // token -> login
	repos    map[string]*GitHubRepo
	requests []Request
	handlers *http.ServeMux
	routes   *http.ServeMux
}

// GitHubRepo is a repository on the fake GitHub.
type GitHubRepo struct {
	Full, DefaultBranch string
	SizeKiB             int64
	Pulls               []*GitHubPull
}

// GitHubPull is a pull request on the fake GitHub.
type GitHubPull struct {
	Number                  int64
	Title, Head, Base, Body string
	State                   string // open or closed
	Merged                  bool
}

// NewGitHub starts a fake GitHub that the test's end stops.
func NewGitHub(t testing.TB) *GitHub {
	t.Helper()
	g := &GitHub{t: t, git: newStore(t), tokens: map[string]string{}, repos: map[string]*GitHubRepo{},
		handlers: http.NewServeMux(), routes: http.NewServeMux()}
	g.route()
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	g.URL = srv.URL
	return g
}

// AddToken makes token a credential of login, for the API and for git.
func (g *GitHub) AddToken(token, login string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tokens[token] = login
}

// AddRepo creates full with one commit of files on its default branch main.
func (g *GitHub) AddRepo(full string, files map[string]string) *GitHubRepo {
	return g.AddRepoOn(full, "main", files)
}

// AddRepoOn creates full with one commit of files on its default branch;
// without files the repository has no commit.
func (g *GitHub) AddRepoOn(full, branch string, files map[string]string) *GitHubRepo {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.git.init(full, branch); err != nil {
		g.t.Fatalf("forgetest: %v", err)
	}
	r := &GitHubRepo{Full: full, DefaultBranch: branch, SizeKiB: 23}
	g.repos[full] = r
	if len(files) > 0 {
		var cs []change
		for _, p := range sortedKeys(files) {
			cs = append(cs, change{Path: p, Content: []byte(files[p])})
		}
		sha, err := g.git.write(full, "", cs, "Initial commit", "", "")
		if err == nil {
			err = g.git.setRef(full, "refs/heads/"+branch, sha)
		}
		if err != nil {
			g.t.Fatalf("forgetest: %v", err)
		}
	}
	return r
}

// Repo is the repository full, or nil.
func (g *GitHub) Repo(full string) *GitHubRepo {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.repos[full]
}

// Commit commits files (an empty content deletes one) on branch of full
// and answers the commit.
func (g *GitHub) Commit(full, branch, message string, files map[string]string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var cs []change
	for _, p := range sortedKeys(files) {
		c := change{Path: p, Content: []byte(files[p])}
		if files[p] == "" {
			c.Content = nil
		}
		cs = append(cs, c)
	}
	sha, err := g.git.write(full, g.git.branch(full, branch), cs, message, "", "")
	if err == nil {
		err = g.git.setRef(full, "refs/heads/"+branch, sha)
	}
	if err != nil {
		g.t.Fatalf("forgetest: %v", err)
	}
	return sha
}

// SetBranch points branch of full at sha, which full must hold.
func (g *GitHub) SetBranch(full, branch, sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.git.setRef(full, "refs/heads/"+branch, sha); err != nil {
		g.t.Fatalf("forgetest: %v", err)
	}
}

// Branch is the head of branch in full, "" when there is none.
func (g *GitHub) Branch(full, branch string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.git.branch(full, branch)
}

// Orphan commits files as a new history with no parent, and answers it.
func (g *GitHub) Orphan(full, message string, files map[string]string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var cs []change
	for _, p := range sortedKeys(files) {
		cs = append(cs, change{Path: p, Content: []byte(files[p])})
	}
	sha, err := g.git.write(full, "", cs, message, "", "")
	if err != nil {
		g.t.Fatalf("forgetest: %v", err)
	}
	return sha
}

// Handle answers the requests that pattern matches with h, in place of
// the fake. The request is recorded first.
func (g *GitHub) Handle(pattern string, h http.HandlerFunc) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.handlers.HandleFunc(pattern, h)
}

// Requests are the requests received so far.
func (g *GitHub) Requests() []Request {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

// Calls are the API requests received, as "METHOD path auth" lines.
func (g *GitHub) Calls() []string {
	var out []string
	for _, r := range g.Requests() {
		if !strings.Contains(r.Path, ".git/") {
			out = append(out, strings.TrimSpace(r.Method+" "+r.Path+" "+r.Auth))
		}
	}
	return out
}

func (g *GitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	req := Request{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.Query(), Body: body, Header: r.Header.Clone()}
	if u, _, ok := r.BasicAuth(); ok {
		req.Auth = "basic " + u
	} else if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		req.Auth = "bearer " + v
	}
	g.mu.Lock()
	g.requests = append(g.requests, req)
	h, pattern := g.handlers.Handler(r)
	g.mu.Unlock()
	if pattern != "" {
		h.ServeHTTP(w, r)
		return
	}
	if strings.Contains(r.URL.Path, ".git/") {
		g.serveGit(w, r)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	v, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if g.tokens[v] == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "Bad credentials", "status": "401"})
		return
	}
	g.routes.ServeHTTP(w, r)
}

func (g *GitHub) serveGit(w http.ResponseWriter, r *http.Request) {
	full, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), ".git/")
	g.mu.Lock()
	u, pw, ok := r.BasicAuth()
	allowed := ok && g.repos[full] != nil && g.tokens[pw] != "" && g.tokens[pw] == u
	g.mu.Unlock()
	if !allowed {
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		http.Error(w, "Invalid username or token.", http.StatusUnauthorized)
		return
	}
	g.git.serve(w, r)
}

func (g *GitHub) repoOf(w http.ResponseWriter, r *http.Request) *GitHubRepo {
	repo := g.repos[r.PathValue("owner")+"/"+r.PathValue("repo")]
	if repo == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found", "status": "404"})
	}
	return repo
}

func (g *GitHub) route() {
	m := g.routes
	m.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		if repo := g.repoOf(w, r); repo != nil {
			writeJSON(w, http.StatusOK, map[string]any{"full_name": repo.Full, "default_branch": repo.DefaultBranch, "size": repo.SizeKiB})
		}
	})
	m.HandleFunc("GET /repos/{owner}/{repo}/commits", func(w http.ResponseWriter, r *http.Request) {
		repo := g.repoOf(w, r)
		if repo == nil {
			return
		}
		head := g.git.branch(repo.Full, repo.DefaultBranch)
		if head == "" {
			writeJSON(w, http.StatusConflict, map[string]string{"message": "Git Repository is empty.", "status": "409"})
			return
		}
		writeJSON(w, http.StatusOK, []map[string]string{{"sha": head}})
	})
	m.HandleFunc("POST /repos/{owner}/{repo}/pulls", func(w http.ResponseWriter, r *http.Request) {
		repo := g.repoOf(w, r)
		if repo == nil {
			return
		}
		var opt struct {
			Title, Head, Base, Body string
		}
		if decode(r, &opt) != nil || opt.Title == "" {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed", "status": "422"})
			return
		}
		if g.git.branch(repo.Full, opt.Head) == "" || g.git.branch(repo.Full, opt.Base) == "" {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed", "status": "422"})
			return
		}
		p := &GitHubPull{Number: int64(len(repo.Pulls) + 1), Title: opt.Title, Head: opt.Head, Base: opt.Base, Body: opt.Body, State: "open"}
		repo.Pulls = append(repo.Pulls, p)
		writeJSON(w, http.StatusCreated, map[string]any{"number": p.Number, "html_url": "https://github.com/" + repo.Full + "/pull/" + itoa(p.Number)})
	})
	m.HandleFunc("GET /repos/{owner}/{repo}/pulls/{n}", func(w http.ResponseWriter, r *http.Request) {
		repo := g.repoOf(w, r)
		if repo == nil {
			return
		}
		n := pathInt(r, "n")
		if n < 1 || int(n) > len(repo.Pulls) {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found", "status": "404"})
			return
		}
		p := repo.Pulls[n-1]
		writeJSON(w, http.StatusOK, map[string]any{"number": p.Number, "state": p.State, "merged": p.Merged})
	})
}

// Edit runs fn while no request is served, for a test that reads or
// changes the fake's state directly.
func (g *GitHub) Edit(fn func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fn()
}
