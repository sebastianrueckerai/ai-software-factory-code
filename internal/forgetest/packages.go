package forgetest

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Package is one version of a package, as the package registry lists it.
type Package struct {
	Type      string    `json:"type"`
	Name      string    `json:"name"`
	Version   string    `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	files     []packageFile
}

type packageFile struct {
	Name string `json:"name"`
	Size int    `json:"size"`
	body string
}

// AddPackage publishes a version of the package name under owner, a user
// or an organization.
func (f *Forgejo) AddPackage(owner, typ, name, version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.packages == nil {
		f.packages = map[string][]Package{}
	}
	f.packages[owner] = append(f.packages[owner], Package{Type: typ, Name: name, Version: version, CreatedAt: f.now()})
}

// AddPackageFile gives the version of the package a file, which the files
// list shows and a download at /api/packages/<owner>/<type>/<name>/<version>/<file>
// serves with body. A version not yet published is published with it.
func (f *Forgejo) AddPackageFile(owner, typ, name, version, file, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.packageIndex(owner, typ, name, version)
	if i < 0 {
		if f.packages == nil {
			f.packages = map[string][]Package{}
		}
		f.packages[owner] = append(f.packages[owner], Package{Type: typ, Name: name, Version: version, CreatedAt: f.now()})
		i = len(f.packages[owner]) - 1
	}
	p := &f.packages[owner][i]
	p.files = append(p.files, packageFile{Name: file, Size: len(body), body: body})
}

// HoldDownloads makes every download of owner's packages answer 200, with
// the body of the file when one was added and empty otherwise: the
// generic and other packages at /api/packages/<owner>/ and the container
// manifests and blobs at /v2/<owner>/. A test that wants one to be missing
// or to answer a status fails its path with Fail.
func (f *Forgejo) HoldDownloads(owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[string]bool{}
	}
	f.held[owner] = true
}

func (f *Forgejo) packageIndex(owner, typ, name, version string) int {
	return slices.IndexFunc(f.packages[owner], func(p Package) bool {
		return p.Type == typ && p.Name == name && p.Version == version
	})
}

// Packages are owner's package versions, in the order published.
func (f *Forgejo) Packages(owner string) []Package {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.packages[owner])
}

// AddNamedToken makes secret a token of user named name.
func (f *Forgejo) AddNamedToken(name, secret, user string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens[secret] = &Token{ID: f.id(), Name: name, Secret: secret, User: user}
}

// ownerExists answers whether owner is a user or an organization.
func (f *Forgejo) ownerExists(owner string) bool {
	return f.users[owner] != nil || f.orgs[owner] != nil
}

// ownsRepos answers whether a repository of owner exists.
func (f *Forgejo) ownsRepos(owner string) bool {
	for _, r := range f.repos {
		if r.Owner == owner {
			return true
		}
	}
	return false
}

// download answers a read of a package file at /api/packages/<owner>/<type>/<name>/<version>/<file>
// or of a container object at /v2/<owner>/..., which no mux pattern can
// route beside the web routes.
func (f *Forgejo) download(w http.ResponseWriter, r *http.Request) {
	rest, api := strings.CutPrefix(r.URL.Path, "/api/packages/")
	if !api {
		rest = strings.TrimPrefix(r.URL.Path, "/v2/")
	}
	owner, path, _ := strings.Cut(rest, "/")
	if parts := strings.SplitN(path, "/", 4); api && len(parts) == 4 {
		if i := f.packageIndex(owner, parts[0], parts[1], parts[2]); i >= 0 {
			for _, pf := range f.packages[owner][i].files {
				if pf.Name == parts[3] {
					_, _ = io.WriteString(w, pf.body) // a failed write reaches the client as a cut body
					return
				}
			}
		}
	}
	if !f.held[owner] {
		http.NotFound(w, r)
	}
}

// routeRemoval is what a site admin removes a project's objects with:
// package versions, an organization, a user.
func (f *Forgejo) routeRemoval() {
	m := f.routes
	m.HandleFunc("GET /api/v1/packages/{owner}", func(w http.ResponseWriter, r *http.Request) {
		if !f.admin(w, r) {
			return
		}
		owner := r.PathValue("owner")
		if !f.ownerExists(owner) {
			apiError(w, http.StatusNotFound, "user redirect does not exist [name: "+owner+"]")
			return
		}
		q := r.URL.Query().Get("q")
		var out []Package
		for _, p := range f.packages[owner] {
			if strings.Contains(p.Name, q) {
				out = append(out, p)
			}
		}
		page(f, w, r, out)
	})
	m.HandleFunc("GET /api/v1/packages/{owner}/{type}/{name}/{version}/files", func(w http.ResponseWriter, r *http.Request) {
		if !f.admin(w, r) {
			return
		}
		i := f.packageIndex(r.PathValue("owner"), r.PathValue("type"), r.PathValue("name"), r.PathValue("version"))
		if i < 0 {
			apiError(w, http.StatusNotFound, "package does not exist")
			return
		}
		page(f, w, r, f.packages[r.PathValue("owner")][i].files)
	})
	m.HandleFunc("GET /api/v1/repos/{owner}/{repo}/archive/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(w, r, "read")
		if repo == nil {
			return
		}
		ref, ok := strings.CutSuffix(r.PathValue("ref"), ".tar.gz")
		if !ok {
			apiError(w, http.StatusBadRequest, "unknown archive format")
			return
		}
		b, ok := f.git.archive(repo.Full(), ref)
		if !ok {
			apiError(w, http.StatusNotFound, "The target couldn't be found.")
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(b) // a failed write reaches the client as a cut body
	})
	m.HandleFunc("DELETE /api/v1/packages/{owner}/{type}/{name}/{version}", func(w http.ResponseWriter, r *http.Request) {
		if !f.admin(w, r) {
			return
		}
		owner := r.PathValue("owner")
		i := f.packageIndex(owner, r.PathValue("type"), r.PathValue("name"), r.PathValue("version"))
		if i < 0 {
			apiError(w, http.StatusNotFound, "package does not exist")
			return
		}
		f.packages[owner] = slices.Delete(f.packages[owner], i, i+1)
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("DELETE /api/v1/orgs/{org}", func(w http.ResponseWriter, r *http.Request) {
		if !f.admin(w, r) {
			return
		}
		org := r.PathValue("org")
		switch {
		case f.orgs[org] == nil:
			apiError(w, http.StatusNotFound, "org does not exist")
		case f.ownsRepos(org):
			apiError(w, http.StatusUnprocessableEntity, "the organization still owns one or more repositories")
		default:
			delete(f.orgs, org)
			delete(f.packages, org)
			for id, t := range f.teams {
				if t.Org == org {
					delete(f.teams, id)
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}
	})
	m.HandleFunc("DELETE /api/v1/admin/users/{user}", func(w http.ResponseWriter, r *http.Request) {
		if !f.admin(w, r) {
			return
		}
		user := r.PathValue("user")
		switch {
		case f.users[user] == nil:
			apiError(w, http.StatusNotFound, "user does not exist")
		case f.ownsRepos(user):
			apiError(w, http.StatusUnprocessableEntity, "the user still owns one or more repositories")
		default:
			delete(f.users, user)
			delete(f.packages, user)
			for secret, t := range f.tokens {
				if t.User == user {
					delete(f.tokens, secret)
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}
	})
}
