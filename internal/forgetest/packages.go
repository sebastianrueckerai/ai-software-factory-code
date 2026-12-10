package forgetest

import (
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
	m.HandleFunc("DELETE /api/v1/packages/{owner}/{type}/{name}/{version}", func(w http.ResponseWriter, r *http.Request) {
		if !f.admin(w, r) {
			return
		}
		owner := r.PathValue("owner")
		i := slices.IndexFunc(f.packages[owner], func(p Package) bool {
			return p.Type == r.PathValue("type") && p.Name == r.PathValue("name") && p.Version == r.PathValue("version")
		})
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
