// Package forgetest is a fake Forgejo over HTTP for tests, and a fake of the
// GitHub API the factory's exports call. Its repositories are real git
// repositories, so a commit list, a compare, a merge or a fetch answers as
// git does; issues, pull requests, labels, statuses, tokens, users, teams
// and the Actions records are kept in memory. Every request is recorded with
// its credential, and a test answers any route itself with Handle.
package forgetest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Forgejo is one fake Forgejo.
type Forgejo struct {
	URL string
	// BotUser and BotPassword are the factory's bot, AdminUser and
	// AdminPassword the site admin; New creates both users.
	BotUser, BotPassword     string
	AdminUser, AdminPassword string
	// Version is what /api/v1/version answers.
	Version string
	// MaxItems is MAX_RESPONSE_ITEMS, the most items one page holds;
	// DefaultItems the page size without a limit; TreeItems the entries
	// of one page of a git tree.
	MaxItems, DefaultItems, TreeItems int
	// Runners are the runners of an organisation or the instance, which every
	// repository's list shows; Edit changes them.
	Runners []*Runner

	t        testing.TB
	git      *store
	mu       sync.Mutex
	requests []Request
	handlers *http.ServeMux
	specs    map[string]http.HandlerFunc // what Handle set, by pattern
	routes   *http.ServeMux
	users    map[string]*User
	tokens   map[string]*Token // by secret
	repos    map[string]*Repo  // by "owner/name"
	orgs     map[string]*Org
	teams    map[int64]*Team
	packages map[string][]Package // by owner
	held     map[string]bool      // owners whose downloads HoldDownloads holds
	sessions map[string]string    // web session cookie -> login
	attach   map[string][]byte
	nextID   int64
	nextUser int64
	hooks    *http.ServeMux // what Before set, by pattern
	afters   *http.ServeMux // what After set, by pattern
	afterOf  map[string]*after
	hooked   map[string]*hook
	sources  []*GitHub
	clock    time.Time
}

// User is a Forgejo account.
type User struct {
	ID                     int64 // never used again after a purge
	Login, Email, Password string
	FullName               string
	Admin                  bool
	MustChangePassword     bool
	Visibility             string
}

// Token is an access token of a user.
type Token struct {
	ID           int64
	Name, Secret string
	User         string
	Scopes       []string
	Repositories []string // "owner/name"; empty: every repository
}

// Org is an organization and its owner.
type Org struct {
	Name, Owner, Visibility string
}

// Team is an organization's team.
type Team struct {
	ID                      int64             `json:"id"`
	Name                    string            `json:"name"`
	Org                     string            `json:"-"`
	Permission              string            `json:"permission"`
	IncludesAllRepositories bool              `json:"includes_all_repositories"`
	Units                   []string          `json:"units"`
	UnitsMap                map[string]string `json:"units_map"`
	Members                 []string          `json:"-"`
	Repos                   []string          `json:"-"` // "owner/name"
}

// Request is one request the fake received.
type Request struct {
	Method string
	Path   string // the path as sent, escaped
	Query  url.Values
	// Auth is "basic <user>", "token <secret>" or "" for none.
	Auth   string
	Body   []byte
	Header http.Header
}

// String is "METHOD path?query auth".
func (r Request) String() string {
	s := r.Method + " " + r.Path
	if len(r.Query) > 0 {
		s += "?" + r.Query.Encode()
	}
	if r.Auth != "" {
		s += " " + r.Auth
	}
	return s
}

// New starts a fake Forgejo that the test's end stops.
func New(t testing.TB) *Forgejo {
	t.Helper()
	f := &Forgejo{BotUser: "factory-agent", BotPassword: "bot-pw", AdminUser: "forgejo-admin", AdminPassword: "admin-pw",
		Version: "17.0.1+gitea-1.22.0", MaxItems: 50, DefaultItems: 30, TreeItems: 1000,
		t: t, git: newStore(t), handlers: http.NewServeMux(), routes: http.NewServeMux(),
		users: map[string]*User{}, tokens: map[string]*Token{}, repos: map[string]*Repo{}, orgs: map[string]*Org{},
		teams: map[int64]*Team{}, sessions: map[string]string{}, attach: map[string][]byte{},
		clock: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	f.users[f.BotUser] = &User{ID: f.userID(), Login: f.BotUser, Email: f.BotUser + "@factory.local", Password: f.BotPassword}
	f.users[f.AdminUser] = &User{ID: f.userID(), Login: f.AdminUser, Email: f.AdminUser + "@factory.local", Password: f.AdminPassword, Admin: true}
	f.route()
	srv := httptest.NewUnstartedServer(f)
	// No keep-alives: a session in a synctest bubble cannot carry a
	// connection's idle reader in an IO wait across a bubble wait.
	srv.Config.SetKeepAlivesEnabled(false)
	srv.Start()
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

// Handle answers the requests that pattern (a net/http ServeMux pattern)
// matches with h, in place of the fake. The request is recorded first.
func (f *Forgejo) Handle(pattern string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.specs == nil {
		f.specs = map[string]http.HandlerFunc{}
	}
	f.specs[pattern] = h
	f.handlers.HandleFunc(pattern, h)
}

// Unhandle ends what Handle or Fail set for pattern: its requests reach
// the fake again.
func (f *Forgejo) Unhandle(pattern string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.specs, pattern)
	f.handlers = http.NewServeMux()
	for p, h := range f.specs {
		f.handlers.HandleFunc(p, h)
	}
}

// Fail answers the requests that pattern matches with the status and body.
func (f *Forgejo) Fail(pattern string, status int, body string) {
	f.Handle(pattern, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body) // a failed write reaches the client as a cut body
	})
}

// FailTimes answers the first n requests that pattern matches with the
// status and body, and the later ones as the fake does.
func (f *Forgejo) FailTimes(pattern string, n int, status int, body string) {
	var mu sync.Mutex
	f.Handle(pattern, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		fail := n > 0
		n--
		mu.Unlock()
		if !fail {
			f.serve(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body) // a failed write reaches the client as a cut body
	})
}

// Requests are the requests received so far.
func (f *Forgejo) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// Calls are the received requests as "METHOD path auth" lines, the query
// left out, of the methods given, or of every method but GET when none is.
func (f *Forgejo) Calls(methods ...string) []string {
	var out []string
	for _, r := range f.Requests() {
		if len(methods) == 0 && r.Method != http.MethodGet || slices.Contains(methods, r.Method) {
			line := r.Method + " " + r.Path
			if r.Auth != "" {
				line += " " + r.Auth
			}
			out = append(out, line)
		}
	}
	return out
}

// Reset forgets the requests received so far.
func (f *Forgejo) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}

// AddUser creates a user with a password.
func (f *Forgejo) AddUser(login, password string) *User {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := &User{ID: f.userID(), Login: login, Email: login + "@factory.local", Password: password}
	f.users[login] = u
	return u
}

// AddToken makes secret a token of user, valid for every repository.
func (f *Forgejo) AddToken(secret, user string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.tokens[secret] = &Token{ID: f.nextID, Name: "token-" + strconv.FormatInt(f.nextID, 10), Secret: secret, User: user}
}

// Tokens are the tokens of user, oldest first.
func (f *Forgejo) Tokens(user string) []Token {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Token
	for _, t := range f.tokens {
		if t.User == user {
			out = append(out, *t)
		}
	}
	slices.SortFunc(out, func(a, b Token) int { return int(a.ID - b.ID) })
	return out
}

// User is the user login, or nil.
func (f *Forgejo) User(login string) *User {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[login]
}

// Logins are the users whose login begins with prefix, sorted.
func (f *Forgejo) Logins(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for login := range f.users {
		if strings.HasPrefix(login, prefix) {
			out = append(out, login)
		}
	}
	slices.Sort(out)
	return out
}

// AddOrg creates an organization owned by owner.
func (f *Forgejo) AddOrg(name, owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.orgs[name] = &Org{Name: name, Owner: owner, Visibility: "private"}
}

// AddTeam creates a team of org.
func (f *Forgejo) AddTeam(org string, t Team) *Team {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	t.ID, t.Org = f.nextID, org
	f.teams[t.ID] = &t
	return &t
}

// Team is the team id, or nil.
func (f *Forgejo) Team(id int64) *Team {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.teams[id]
}

// Teams are org's teams.
func (f *Forgejo) Teams(org string) []Team {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Team
	for _, t := range f.teams {
		if t.Org == org {
			out = append(out, *t)
		}
	}
	slices.SortFunc(out, func(a, b Team) int { return int(a.ID - b.ID) })
	return out
}

// Org is the organization name, or nil.
func (f *Forgejo) Org(name string) *Org {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.orgs[name]
}

// AddAttachment serves body at /attachments/<uuid>.
func (f *Forgejo) AddAttachment(uuid string, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attach[uuid] = body
}

func (f *Forgejo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	req := Request{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.Query(), Body: body, Header: r.Header.Clone()}
	if u, _, ok := r.BasicAuth(); ok {
		req.Auth = "basic " + u
	} else if scheme, v, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && (strings.EqualFold(scheme, "token") || strings.EqualFold(scheme, "bearer")) {
		req.Auth = "token " + v
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	h, pattern := f.handlers.Handler(r)
	hooks := f.hooks
	var done *after
	if f.afters != nil {
		if a, p := f.afters.Handler(r); p != "" {
			done = a.(*after)
		}
	}
	f.mu.Unlock()
	if done != nil {
		sw := &statusWriter{ResponseWriter: w}
		w = sw
		defer func() { done.run(r, sw.status) }()
	}
	if hooks != nil {
		if hook, p := hooks.Handler(r); p != "" {
			hook.ServeHTTP(w, r)
		}
	}
	if pattern != "" {
		h.ServeHTTP(w, r)
		return
	}
	f.serve(w, r)
}

// serve answers r as the fake does, past the handlers of Handle.
func (f *Forgejo) serve(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.Path, ".git/") {
		f.serveGit(w, r)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path != "/user/login" && !f.authenticate(w, r) {
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && (strings.HasPrefix(r.URL.Path, "/api/packages/") || strings.HasPrefix(r.URL.Path, "/v2/")) {
		f.download(w, r)
		return
	}
	f.routes.ServeHTTP(w, r)
}

// authenticate refuses a wrong password or an unknown token with 401.
func (f *Forgejo) authenticate(w http.ResponseWriter, r *http.Request) bool {
	if u, pw, ok := r.BasicAuth(); ok {
		if usr := f.users[u]; usr == nil || usr.Password != pw {
			apiError(w, http.StatusUnauthorized, "user's password is invalid ["+u+"]")
			return false
		}
		return true
	}
	if _, v, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && f.tokens[v] == nil {
		apiError(w, http.StatusUnauthorized, "token is required")
		return false
	}
	return true
}

// caller is the login a request acts as: its user, or with sudo the user
// a site admin names.
func (f *Forgejo) caller(r *http.Request) string {
	login := ""
	if u, _, ok := r.BasicAuth(); ok {
		login = u
	} else if _, v, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && f.tokens[v] != nil {
		login = f.tokens[v].User
	} else if c, err := r.Cookie(sessionCookie); err == nil {
		login = f.sessions[c.Value]
	}
	if sudo := r.URL.Query().Get("sudo"); sudo != "" && f.users[login] != nil && f.users[login].Admin {
		return sudo
	}
	return login
}

func (f *Forgejo) id() int64 {
	f.nextID++
	return f.nextID
}

func (f *Forgejo) userID() int64 {
	f.nextUser++
	return f.nextUser
}

// now is the fake's clock: each reading is a minute after the last, so
// what the fake makes has a strict order.
func (f *Forgejo) now() time.Time {
	f.clock = f.clock.Add(time.Minute)
	return f.clock
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // a failed write reaches the client as a cut body
}

// apiError answers Forgejo's error body.
func apiError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"message": message, "url": "https://forgejo.example/api/swagger"})
}

func decode(r *http.Request, v any) error {
	return json.NewDecoder(r.Body).Decode(v)
}

// page answers the items of the request's page: page counts from 1,
// limit is capped at MaxItems and defaults to DefaultItems, and a page
// past the end is an empty list. X-Total-Count carries the item count.
func page[T any](f *Forgejo, w http.ResponseWriter, r *http.Request, items []T) {
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	p = max(p, 1)
	if limit <= 0 {
		limit = f.DefaultItems
	}
	limit = min(limit, f.MaxItems)
	w.Header().Set("X-Total-Count", strconv.Itoa(len(items)))
	from := min((p-1)*limit, len(items))
	writeJSON(w, http.StatusOK, append([]T{}, items[from:min(from+limit, len(items))]...))
}

func userJSON(login string) map[string]any {
	if login == "" {
		return nil
	}
	return map[string]any{"id": len(login), "login": login, "username": login}
}

func pathInt(r *http.Request, name string) int64 {
	n, _ := strconv.ParseInt(r.PathValue(name), 10, 64)
	return n
}

func (f *Forgejo) fatalf(format string, args ...any) {
	f.t.Helper()
	f.t.Fatalf("forgetest: "+format, args...)
}

func (f *Forgejo) route() {
	for pattern, h := range map[string]http.HandlerFunc{
		"GET /api/v1/version": func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, map[string]string{"version": f.Version})
		},
	} {
		f.routes.HandleFunc(pattern, h)
	}
	f.routeRepos()
	f.routeGit()
	f.routeIssues()
	f.routePulls()
	f.routeActions()
	f.routeAdmin()
	f.routeRemoval()
	f.routeWeb()
}

// errf is a test's own failure in a fixture call.
func errf(format string, args ...any) error { return fmt.Errorf("forgetest: "+format, args...) }

// Edit runs fn while no request is served, for a test that reads or
// changes the fake's state directly.
func (f *Forgejo) Edit(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}
