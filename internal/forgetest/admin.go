package forgetest

import (
	"crypto/rand"
	"encoding/hex"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// sessionCookie is the web session's cookie, which Forgejo sets Secure.
const sessionCookie = "i_like_forgejo"

// admin answers whether the caller is a site admin, and refuses with 403
// when not.
func (f *Forgejo) admin(w http.ResponseWriter, r *http.Request) bool {
	login := ""
	if u, _, ok := r.BasicAuth(); ok {
		login = u
	} else if tok := f.token(r); tok != nil {
		login = tok.User
	}
	if u := f.users[login]; u == nil || !u.Admin {
		apiError(w, http.StatusForbidden, "reqSiteAdmin")
		return false
	}
	return true
}

func (f *Forgejo) routeAdmin() {
	m := f.routes
	m.HandleFunc("GET /api/v1/users/{user}", func(w http.ResponseWriter, r *http.Request) {
		u := f.users[r.PathValue("user")]
		if u == nil {
			apiError(w, http.StatusNotFound, "user redirect does not exist [name: "+r.PathValue("user")+"]")
			return
		}
		writeJSON(w, http.StatusOK, accountJSON(u))
	})
	m.HandleFunc("GET /api/v1/admin/users", func(w http.ResponseWriter, r *http.Request) {
		if !f.admin(w, r) {
			return
		}
		var out []map[string]any
		for _, login := range slices.Sorted(maps.Keys(f.users)) {
			out = append(out, accountJSON(f.users[login]))
		}
		page(f, w, r, out)
	})
	// Without purge Forgejo refuses a user that owns a repository or a package
	// or is in an organisation. A purge deletes what the user owns, and each
	// organisation whose last owner it is.
	m.HandleFunc("DELETE /api/v1/admin/users/{user}", func(w http.ResponseWriter, r *http.Request) {
		if !f.admin(w, r) {
			return
		}
		login := r.PathValue("user")
		u := f.users[login]
		if u == nil {
			apiError(w, http.StatusNotFound, "user redirect does not exist [name: "+login+"]")
			return
		}
		if r.URL.Query().Get("purge") == "true" {
			maps.DeleteFunc(f.repos, func(full string, _ *Repo) bool { return strings.HasPrefix(full, login+"/") })
			for _, o := range f.orgsOf(login) {
				if o.Owner == login {
					delete(f.orgs, o.Name)
					maps.DeleteFunc(f.repos, func(full string, _ *Repo) bool { return strings.HasPrefix(full, o.Name+"/") })
					maps.DeleteFunc(f.teams, func(_ int64, t *Team) bool { return t.Org == o.Name })
				}
			}
			for _, t := range f.teams {
				t.Members = slices.DeleteFunc(t.Members, func(m string) bool { return m == login })
			}
			delete(f.packages, login)
		}
		refused := ""
		switch {
		case f.ownsRepos(login):
			refused = "user still has ownership of repositories"
		case len(f.orgsOf(login)) > 0:
			refused = "user still has membership of organizations"
		case len(f.packages[login]) > 0:
			refused = "user still has ownership of packages"
		}
		if refused != "" {
			apiError(w, http.StatusUnprocessableEntity, refused+" [uid: "+itoa(u.ID)+"]")
			return
		}
		maps.DeleteFunc(f.tokens, func(_ string, t *Token) bool { return t.User == login })
		delete(f.users, login)
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("GET /api/v1/users/{user}/orgs", func(w http.ResponseWriter, r *http.Request) {
		if f.users[r.PathValue("user")] == nil {
			apiError(w, http.StatusNotFound, "user redirect does not exist [name: "+r.PathValue("user")+"]")
			return
		}
		caller := f.users[f.caller(r)]
		var out []map[string]any
		for _, o := range f.orgsOf(r.PathValue("user")) {
			if o.Visibility == "public" || caller != nil && (caller.Admin || caller.Login == r.PathValue("user")) {
				out = append(out, map[string]any{"name": o.Name, "username": o.Name, "visibility": o.Visibility})
			}
		}
		page(f, w, r, out)
	})
	m.HandleFunc("POST /api/v1/admin/users", func(w http.ResponseWriter, r *http.Request) {
		if !f.admin(w, r) {
			return
		}
		var opt struct {
			Username           string `json:"username"`
			Email              string `json:"email"`
			Password           string `json:"password"`
			FullName           string `json:"full_name"`
			MustChangePassword *bool  `json:"must_change_password"`
			Visibility         string `json:"visibility"`
		}
		if decode(r, &opt) != nil || opt.Username == "" || opt.Email == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Username Email]: Required")
			return
		}
		if f.users[opt.Username] != nil {
			apiError(w, http.StatusUnprocessableEntity, "user already exists [name: "+opt.Username+"]")
			return
		}
		u := &User{ID: f.userID(), FullName: opt.FullName, Login: opt.Username, Email: opt.Email, Password: opt.Password, MustChangePassword: opt.MustChangePassword == nil || *opt.MustChangePassword,
			Visibility: cmpOr(opt.Visibility, "public")}
		f.users[u.Login] = u
		writeJSON(w, http.StatusCreated, accountJSON(u))
	})
	m.HandleFunc("POST /api/v1/admin/users/{user}/orgs", func(w http.ResponseWriter, r *http.Request) {
		if !f.admin(w, r) {
			return
		}
		var opt struct {
			Username   string `json:"username"`
			Visibility string `json:"visibility"`
		}
		if decode(r, &opt) != nil || opt.Username == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Username]: Required")
			return
		}
		if f.users[r.PathValue("user")] == nil {
			apiError(w, http.StatusNotFound, "user does not exist")
			return
		}
		if f.orgs[opt.Username] != nil {
			apiError(w, http.StatusUnprocessableEntity, "user already exists [name: "+opt.Username+"]")
			return
		}
		f.orgs[opt.Username] = &Org{Name: opt.Username, Owner: r.PathValue("user"), Visibility: cmpOr(opt.Visibility, "public")}
		writeJSON(w, http.StatusCreated, map[string]any{"username": opt.Username, "visibility": opt.Visibility})
	})
	m.HandleFunc("GET /api/v1/orgs/{org}", func(w http.ResponseWriter, r *http.Request) {
		o := f.orgs[r.PathValue("org")]
		if o == nil {
			apiError(w, http.StatusNotFound, "org does not exist")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"username": o.Name, "visibility": o.Visibility})
	})
	m.HandleFunc("GET /api/v1/users/{user}/orgs/{org}/permissions", func(w http.ResponseWriter, r *http.Request) {
		o := f.orgs[r.PathValue("org")]
		if o == nil {
			apiError(w, http.StatusNotFound, "org does not exist")
			return
		}
		owner, member := o.Owner == r.PathValue("user"), slices.Contains(f.orgsOf(r.PathValue("user")), o)
		if !member && o.Visibility != "public" {
			apiError(w, http.StatusNotFound, "The target couldn't be found.")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"is_owner": owner, "is_admin": owner, "can_read": true, "can_write": member, "can_create_repository": owner})
	})
	m.HandleFunc("GET /api/v1/orgs/{org}/teams", func(w http.ResponseWriter, r *http.Request) {
		if f.orgs[r.PathValue("org")] == nil {
			apiError(w, http.StatusNotFound, "org does not exist")
			return
		}
		var teams []*Team
		for _, t := range f.teams {
			if t.Org == r.PathValue("org") {
				teams = append(teams, t)
			}
		}
		slices.SortFunc(teams, func(a, b *Team) int { return int(a.ID - b.ID) })
		page(f, w, r, teams)
	})
	m.HandleFunc("POST /api/v1/orgs/{org}/teams", func(w http.ResponseWriter, r *http.Request) {
		o := f.orgs[r.PathValue("org")]
		if o == nil {
			apiError(w, http.StatusNotFound, "org does not exist")
			return
		}
		var t Team
		if decode(r, &t) != nil || t.Name == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Name]: Required")
			return
		}
		t.ID, t.Org = f.id(), o.Name
		f.teams[t.ID] = &t
		writeJSON(w, http.StatusCreated, &t)
	})
	team := func(w http.ResponseWriter, r *http.Request) *Team {
		t := f.teams[pathInt(r, "id")]
		if t == nil {
			apiError(w, http.StatusNotFound, "team does not exist")
		}
		return t
	}
	m.HandleFunc("GET /api/v1/teams/{id}/repos", func(w http.ResponseWriter, r *http.Request) {
		if t := team(w, r); t != nil {
			var out []map[string]string
			for _, full := range t.Repos {
				out = append(out, map[string]string{"full_name": full})
			}
			page(f, w, r, out)
		}
	})
	m.HandleFunc("GET /api/v1/teams/{id}/members", func(w http.ResponseWriter, r *http.Request) {
		if t := team(w, r); t != nil {
			var out []map[string]any
			for _, login := range t.Members {
				out = append(out, userJSON(login))
			}
			page(f, w, r, out)
		}
	})
	m.HandleFunc("GET /api/v1/teams/{id}/members/{user}", func(w http.ResponseWriter, r *http.Request) {
		if t := team(w, r); t != nil {
			if !slices.Contains(t.Members, r.PathValue("user")) {
				apiError(w, http.StatusNotFound, "user is not a member")
				return
			}
			writeJSON(w, http.StatusOK, userJSON(r.PathValue("user")))
		}
	})
	m.HandleFunc("PUT /api/v1/teams/{id}/members/{user}", func(w http.ResponseWriter, r *http.Request) {
		if t := team(w, r); t != nil {
			if f.users[r.PathValue("user")] == nil {
				apiError(w, http.StatusNotFound, "user does not exist")
				return
			}
			if !slices.Contains(t.Members, r.PathValue("user")) {
				t.Members = append(t.Members, r.PathValue("user"))
			}
			w.WriteHeader(http.StatusNoContent)
		}
	})

	// A user's tokens: only the user, with its password, or a site admin
	// acting as the user with sudo, may list, mint and delete them.
	tokenUser := func(w http.ResponseWriter, r *http.Request) string {
		login := r.PathValue("user")
		if f.caller(r) != login {
			apiError(w, http.StatusForbidden, "only the user may manage its tokens")
			return ""
		}
		if _, _, ok := r.BasicAuth(); !ok {
			apiError(w, http.StatusUnauthorized, "auth required")
			return ""
		}
		return login
	}
	m.HandleFunc("GET /api/v1/users/{user}/tokens", func(w http.ResponseWriter, r *http.Request) {
		login := tokenUser(w, r)
		if login == "" {
			return
		}
		var out []map[string]any
		for _, t := range f.tokensOf(login) {
			out = append(out, map[string]any{"id": t.ID, "name": t.Name, "scopes": t.Scopes, "token_last_eight": t.Secret[max(len(t.Secret)-8, 0):]})
		}
		page(f, w, r, out)
	})
	m.HandleFunc("POST /api/v1/users/{user}/tokens", func(w http.ResponseWriter, r *http.Request) {
		login := tokenUser(w, r)
		if login == "" {
			return
		}
		var opt struct {
			Name         string   `json:"name"`
			Scopes       []string `json:"scopes"`
			Repositories []struct {
				Owner, Name string
			} `json:"repositories"`
		}
		if decode(r, &opt) != nil || opt.Name == "" {
			apiError(w, http.StatusUnprocessableEntity, "[Name]: Required")
			return
		}
		for _, t := range f.tokensOf(login) {
			if t.Name == opt.Name {
				apiError(w, http.StatusBadRequest, "access token name has been used already")
				return
			}
		}
		b := make([]byte, 20)
		_, _ = rand.Read(b) // crypto/rand does not fail
		t := &Token{ID: f.id(), Name: opt.Name, Secret: hex.EncodeToString(b), User: login, Scopes: opt.Scopes}
		var repos []map[string]any
		for _, rp := range opt.Repositories {
			full := rp.Owner + "/" + rp.Name
			if f.repos[full] == nil {
				apiError(w, http.StatusNotFound, "repository does not exist ["+full+"]")
				return
			}
			t.Repositories = append(t.Repositories, full)
			repos = append(repos, map[string]any{"id": len(full), "name": rp.Name, "full_name": full})
		}
		f.tokens[t.Secret] = t
		writeJSON(w, http.StatusCreated, map[string]any{"id": t.ID, "name": t.Name, "sha1": t.Secret, "token_last_eight": t.Secret[32:],
			"scopes": t.Scopes, "repositories": repos})
	})
	m.HandleFunc("DELETE /api/v1/users/{user}/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		login := tokenUser(w, r)
		if login == "" {
			return
		}
		for secret, t := range f.tokens {
			if t.User == login && (itoa(t.ID) == r.PathValue("id") || t.Name == r.PathValue("id")) {
				delete(f.tokens, secret)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		apiError(w, http.StatusNotFound, "access token does not exist")
	})
}

func accountJSON(u *User) map[string]any {
	return map[string]any{"id": u.ID, "login": u.Login, "full_name": u.FullName, "email": u.Email, "is_admin": u.Admin, "visibility": u.Visibility}
}

// orgsOf are the organisations that login owns or is in a team of, by name.
func (f *Forgejo) orgsOf(login string) []*Org {
	var out []*Org
	for _, name := range slices.Sorted(maps.Keys(f.orgs)) {
		in := f.orgs[name].Owner == login
		for _, t := range f.teams {
			in = in || t.Org == name && slices.Contains(t.Members, login)
		}
		if in {
			out = append(out, f.orgs[name])
		}
	}
	return out
}

func (f *Forgejo) tokensOf(login string) []*Token {
	var out []*Token
	for _, t := range f.tokens {
		if t.User == login {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b *Token) int { return int(a.ID - b.ID) })
	return out
}

// routeWeb answers the web pages the factory reads: the login form, and an
// Actions job's page and log, which a signed-in session reads. A job page
// without an attempt redirects to its latest attempt.
func (f *Forgejo) routeWeb() {
	m := f.routes
	m.HandleFunc("POST /user/login", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm() // an unreadable form signs no one in
		u := f.users[r.PostForm.Get("user_name")]
		if u == nil || u.Password != r.PostForm.Get("password") {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>Username or password is incorrect.</html>")) // a failed write reaches the client as a cut body
			return
		}
		b := make([]byte, 16)
		_, _ = rand.Read(b) // crypto/rand does not fail
		session := hex.EncodeToString(b)
		f.sessions[session] = u.Login
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: session, Path: "/", Secure: true, HttpOnly: true}) // #nosec G124 -- a test fake's session cookie
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>home</html>")) // a failed write reaches the client as a cut body
	})
	m.HandleFunc("GET /{owner}/{repo}/actions/runs/{run}/jobs/{job}/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err != nil || f.sessions[c.Value] == "" {
			http.Redirect(w, r, "/user/login?redirect_to="+url.QueryEscape(r.URL.Path), http.StatusSeeOther)
			return
		}
		repo := f.repos[r.PathValue("owner")+"/"+r.PathValue("repo")]
		if repo == nil || f.permission(f.sessions[c.Value], repo) == "none" {
			http.NotFound(w, r)
			return
		}
		var job *Job
		for _, run := range repo.Actions.Runs {
			if itoa(run.Index) == r.PathValue("run") {
				if i := int(pathInt(r, "job")); i < len(run.Jobs) {
					job = run.Jobs[i]
				}
			}
		}
		if job == nil {
			http.NotFound(w, r)
			return
		}
		rest := strings.Split(r.PathValue("rest"), "/")
		switch {
		case rest[0] == "":
			http.Redirect(w, r, strings.TrimSuffix(r.URL.Path, "/")+"/attempt/"+itoa(job.Attempt), http.StatusSeeOther) // #nosec G710 -- a test fake redirecting within its own job pages
		case len(rest) == 2 && rest[0] == "attempt":
			_, _ = w.Write([]byte("<html>job " + job.Name + "</html>")) // a failed write reaches the client as a cut body
		case len(rest) == 3 && rest[0] == "attempt" && rest[2] == "logs":
			log, ok := job.Logs[rest[1]]
			if !ok {
				http.NotFound(w, r)
				return
			}
			serveLog(w, r, log)
		default:
			http.NotFound(w, r)
		}
	})
}
