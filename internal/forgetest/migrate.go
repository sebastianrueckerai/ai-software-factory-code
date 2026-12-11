package forgetest

import (
	"net/http"
	"strings"
	"sync"
)

// hook is what Before runs for a pattern.
type hook struct {
	mu sync.Mutex
	n  int
	fn func(n int)
}

func (h *hook) ServeHTTP(http.ResponseWriter, *http.Request) {
	h.mu.Lock()
	h.n++
	n, fn := h.n, h.fn
	h.mu.Unlock()
	if fn != nil {
		fn(n)
	}
}

// Before runs fn(n) for the nth request that pattern matches, before the
// fake serves it and outside its lock: fn may wait, or change the fake
// with its own calls. A second Before for a pattern replaces fn and keeps
// the count.
func (f *Forgejo) Before(pattern string, fn func(n int)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hooks == nil {
		f.hooks, f.hooked = http.NewServeMux(), map[string]*hook{}
	}
	h := f.hooked[pattern]
	if h == nil {
		h = &hook{}
		f.hooked[pattern] = h
		f.hooks.Handle(pattern, h)
	}
	h.mu.Lock()
	h.fn = fn
	h.mu.Unlock()
}

// MigrateFrom makes the fake's migrate copy a repository named by a
// clone_addr of the form https://github.com/<owner>/<name>.git from g, with
// every branch and g's default branch. A token g does not know is refused
// the way Forgejo refuses it: the error carries the address with the token
// in it, and the empty repository stays.
func (f *Forgejo) MigrateFrom(g *GitHub) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sources = append(f.sources, g)
}

// migrateClone fills repo from the source that holds opt's clone_addr, and
// answers the error's message, "" when it copied or no source is set.
func (f *Forgejo) migrateClone(repo *Repo, opt map[string]any) string {
	addr, _ := opt["clone_addr"].(string)
	token, _ := opt["auth_token"].(string)
	remote, ok := strings.CutSuffix(strings.TrimPrefix(addr, "https://github.com/"), ".git")
	if len(f.sources) == 0 || !ok {
		return ""
	}
	for _, g := range f.sources {
		g.mu.Lock()
		src, known := g.repos[remote], g.tokens[token] != ""
		if src == nil || !known {
			g.mu.Unlock()
			continue
		}
		_, err := f.git.run(f.git.dir(repo.Full()), nil, nil, "fetch", "-q", g.git.dir(remote), "+refs/heads/*:refs/heads/*")
		repo.DefaultBranch = src.DefaultBranch
		g.mu.Unlock()
		if err != nil {
			return err.Error()
		}
		return ""
	}
	return "clone: https://oauth2:" + token + "@github.com/" + remote + ".git: authentication failed"
}
