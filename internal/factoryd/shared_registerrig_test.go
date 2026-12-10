package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// forgejoState is a scripted Forgejo holding what registration makes: the
// organisation demo-app owned by factory-projects, its repository
// demo-app/demo-app, the CI user in team ci, tokens, and everything the
// projects token keeps on the repository. Every write records its path
// and credential.
type forgejoState struct {
	mu            sync.Mutex
	org, repo     bool
	orgOwner      string
	users         map[string]bool
	team          []string // ci team members; nil: no team
	fork          map[string]any
	hooks         []map[string]any
	nextHook      int64
	hookCalls     []string // each hook write: POST, or DELETE and the id
	version       string   // the server's answer to /version; "": 15.0.9, "error": a 500
	hookSecret    string
	collabs       map[string]string
	protection    map[string]map[string]any // branch -> its protection
	branches      map[string]string         // branch -> head
	keys          []map[string]any
	labels        []string
	secrets       map[string]string
	tokens        map[int64][2]string // id -> user, name
	nextToken     int64
	minted        []string
	writes        []string
	hookReads     []string // the credential of each hooks list
	projectsAdmin bool     // factory-projects sees the repository as admin
	emails        map[string]string
	teamUnits     map[string]string
	seeds         []seedCommit
	orgBasic      string // the basic auth, user:password, of the organisation's create

	files         map[string]bool // main's paths
	migrated      []map[string]any
	migrateFail   string        // a migrate's 500 answer; "": it works
	migrateGate   chan struct{} // a migrate answers once it closes, the fake's lock free meanwhile; nil: at once
	created       time.Time     // the repository's creation, as Forgejo answers it
	repoRead      func()        // runs, under the lock, before each admin read of the repository
	source        []string      // the migrated repository's paths; none: it is empty
	sourceBranch  string        // and its default branch
	defaultBranch string

	// what removal deletes (roadmap 272): the repository's push mirrors
	// (the GitHub export), the organisation's packages, the two forks and
	// the CI user.
	mirrors    []map[string]any    // the repository's push mirrors
	packages   []map[string]string // type/name/version of the org's
	sfPackages []map[string]string // type/name/version of sf's, the sandbox images
	forks      map[string]bool     // owner -> its fork of demo-app exists
	ciUserGone bool                // the CI user is deleted
	orgGone    bool                // the organisation is deleted
	failDelete string              // a delete whose path holds it answers 500; "": none
}

// seedCommit is one contents call: its branch, message, credential and
// each file's operation and decoded content by path.
type seedCommit struct {
	branch, message, by string
	ops                 map[string]string
	files               map[string]string
}

func newForgejoState() *forgejoState {
	return &forgejoState{users: map[string]bool{"factory-projects": true, "factory-merge": true, "factory-gate": true, "factory-chat": true, "factory-agent": true, "sebastian": true},
		collabs: map[string]string{}, protection: map[string]map[string]any{}, branches: map[string]string{}, secrets: map[string]string{}, tokens: map[int64][2]string{}, projectsAdmin: true,
		files: map[string]bool{}}
}

func (s *forgejoState) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		by := r.Header.Get("Authorization")
		if u, _, ok := r.BasicAuth(); ok {
			by = "basic " + u
		}
		admin := by == "basic sebastian"
		if r.Method != http.MethodGet {
			s.writes = append(s.writes, r.Method+" "+r.URL.Path+" by "+by)
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		// refuseDelete answers 500 for every delete whose path holds
		// s.failDelete, whichever of the removal's objects it names —
		// a push mirror or a token like a fork — the partial-failure
		// rehearsal.
		refuseDelete := func() bool {
			if r.Method == http.MethodDelete && s.failDelete != "" && strings.Contains(r.URL.Path, s.failDelete) {
				w.WriteHeader(http.StatusInternalServerError)
				return true
			}
			return false
		}
		if refuseDelete() {
			return
		}
		list := func(v any) {
			if p := r.URL.Query().Get("page"); p != "" && p != "1" {
				io.WriteString(w, "[]")
				return
			}
			json.NewEncoder(w).Encode(v)
		}
		const repo = "/api/v1/repos/demo-app/demo-app"
		p := r.URL.Path
		switch {
		case p == "/api/v1/version":
			if s.version == "error" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprintf(w, `{"version":%q}`, cmp.Or(s.version, "15.0.9+gitea-1.22.0"))
		case p == "/api/v1/repos/other/other": // a second project, not made yet
			http.NotFound(w, r)
		// the site admin's
		case admin && r.Method == http.MethodGet && p == "/api/v1/orgs/demo-app":
			if !s.org {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, `{"username":"demo-app"}`)
		case admin && r.Method == http.MethodPost && p == "/api/v1/admin/users/factory-projects/orgs":
			if body["username"] != "demo-app" || body["visibility"] != "private" {
				t.Errorf("create org %v", body)
			}
			s.org, s.orgOwner = true, "factory-projects"
			u, pw, _ := r.BasicAuth()
			s.orgBasic = u + ":" + pw
			w.WriteHeader(http.StatusCreated)
		case admin && p == "/api/v1/users/factory-projects/orgs/demo-app/permissions":
			fmt.Fprintf(w, `{"is_owner":%v}`, s.orgOwner == "factory-projects")
		case admin && r.Method == http.MethodGet && p == repo:
			if s.repoRead != nil {
				s.repoRead()
			}
			if !s.repo {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"empty":%t,"created_at":%q}`, len(s.branches) == 0, s.created.UTC().Format(time.RFC3339))
		case admin && r.Method == http.MethodPost && p == "/api/v1/orgs/demo-app/repos":
			if body["name"] != "demo-app" || body["private"] != true || body["default_branch"] != "main" || body["auto_init"] != nil {
				t.Errorf("create repo %v", body)
			}
			s.repo = true
			w.WriteHeader(http.StatusCreated)
		case admin && r.Method == http.MethodPost && p == "/api/v1/repos/migrate":
			s.migrated = append(s.migrated, body)
			if s.repo {
				w.WriteHeader(http.StatusConflict)
				return
			}
			// Forgejo 15 makes the repository first and keeps it, empty, when it refuses
			s.repo, s.created = true, time.Now()
			if gate := s.migrateGate; gate != nil {
				s.mu.Unlock()
				<-gate
				s.mu.Lock()
			}
			if s.migrateFail != "" {
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, s.migrateFail)
				return
			}
			s.defaultBranch = s.sourceBranch
			for _, f := range s.source {
				s.files[f], s.branches[s.sourceBranch] = true, "1mp0rt"
			}
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{}`)
		case admin && r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/users/") && strings.Count(p, "/") == 4:
			user := strings.TrimPrefix(p, "/api/v1/users/")
			if !s.users[user] {
				http.NotFound(w, r)
				return
			}
			email := user + "@factory.local"
			if e, ok := s.emails[user]; ok {
				email = e
			}
			fmt.Fprintf(w, `{"login":%q,"email":%q}`, user, email)
		case admin && r.Method == http.MethodPost && p == "/api/v1/admin/users":
			if body["must_change_password"] != false || len(body["password"].(string)) < 32 {
				t.Errorf("create user %v", body["username"])
			}
			s.users[body["username"].(string)] = true
			w.WriteHeader(http.StatusCreated)
		case admin && r.Method == http.MethodGet && p == "/api/v1/orgs/demo-app/teams":
			if s.team == nil {
				list([]any{map[string]any{"id": 1, "name": "Owners"}})
				return
			}
			list([]any{map[string]any{"id": 1, "name": "Owners"}, map[string]any{"id": 7, "name": "ci", "includes_all_repositories": false,
				"units_map": s.teamUnits}})
		case admin && r.Method == http.MethodPost && p == "/api/v1/orgs/demo-app/teams":
			if !reflect.DeepEqual(body["units_map"], map[string]any{"repo.packages": "write"}) || body["includes_all_repositories"] != false {
				t.Errorf("create team %v", body)
			}
			s.team = []string{}
			s.teamUnits = map[string]string{"repo.code": "none", "repo.packages": "write"}
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":7}`)
		case admin && strings.HasPrefix(p, "/api/v1/teams/7/members/"):
			user := strings.TrimPrefix(p, "/api/v1/teams/7/members/")
			if r.Method == http.MethodPut {
				s.team = append(s.team, user)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if !slices.Contains(s.team, user) {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, `{}`)
		case admin && strings.HasSuffix(p, "/tokens") || admin && strings.Contains(p, "/tokens/"):
			user := strings.Split(p, "/")[4]
			if r.URL.Query().Get("sudo") != user {
				t.Errorf("token call without sudo=%s: %s", user, r.URL)
			}
			switch r.Method {
			case http.MethodGet:
				var out []map[string]any
				for id, un := range s.tokens {
					if un[0] == user {
						out = append(out, map[string]any{"id": id, "name": un[1]})
					}
				}
				list(nonNil(out))
			case http.MethodDelete:
				var id int64
				fmt.Sscanf(p[strings.LastIndex(p, "/")+1:], "%d", &id)
				delete(s.tokens, id)
				w.WriteHeader(http.StatusNoContent)
			case http.MethodPost:
				s.nextToken++
				s.tokens[s.nextToken] = [2]string{user, body["name"].(string)}
				s.minted = append(s.minted, fmt.Sprintf("%s %v %v %v", user, body["name"], body["scopes"], body["repositories"]))
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"id":%d,"sha1":"%s-%s"}`, s.nextToken, user, body["name"])
			}
		// the projects token's (and the bot's fork and labels)
		case r.Method == http.MethodGet && p == repo:
			if !s.repo || !s.projectsAdmin {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"permissions":{"admin":true},"default_branch":%q,"empty":%t}`, s.defaultBranch, len(s.branches) == 0)
		case p == repo && r.Method == http.MethodPatch:
			s.defaultBranch = body["default_branch"].(string)
			io.WriteString(w, `{}`)
		case strings.HasPrefix(p, repo+"/contents/") && r.Method == http.MethodGet:
			path := strings.TrimPrefix(p, repo+"/contents/")
			dir := slices.ContainsFunc(slices.Collect(maps.Keys(s.files)), func(f string) bool { return strings.HasPrefix(f, path+"/") })
			if !s.files[path] && !dir || r.URL.Query().Get("ref") != "main" {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, `{}`)
		case p == repo+"/hooks" && r.Method == http.MethodGet:
			s.hookReads = append(s.hookReads, by)
			if by == "token revoked-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if by != "token projects-tok" && by != "token registrar-tok" { // an admin's token only
				w.WriteHeader(http.StatusForbidden)
				return
			}
			list(s.hooks)
		case p == repo+"/hooks" && r.Method == http.MethodPost:
			s.nextHook++
			body["id"] = s.nextHook
			s.hookSecret = body["config"].(map[string]any)["secret"].(string)
			delete(body["config"].(map[string]any), "secret")
			s.hooks = append(s.hooks, body)
			s.hookCalls = append(s.hookCalls, "POST")
			w.WriteHeader(http.StatusCreated)
		case strings.HasPrefix(p, repo+"/hooks/") && r.Method == http.MethodDelete:
			id := strings.TrimPrefix(p, repo+"/hooks/")
			s.hookCalls = append(s.hookCalls, "DELETE "+id)
			n := len(s.hooks)
			if s.hooks = slices.DeleteFunc(s.hooks, func(h map[string]any) bool { return fmt.Sprint(h["id"]) == id }); len(s.hooks) == n {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(p, repo+"/collaborators/") && strings.HasSuffix(p, "/permission"):
			user := strings.TrimSuffix(strings.TrimPrefix(p, repo+"/collaborators/"), "/permission")
			perm := s.collabs[user]
			switch {
			case user == "sebastian": // a site admin reads as admin, collaborator or not
				perm = "admin"
			case perm == "":
				perm = "none"
			}
			fmt.Fprintf(w, `{"permission":%q}`, perm)
		case strings.HasPrefix(p, repo+"/collaborators/") && r.Method == http.MethodGet:
			if s.collabs[strings.TrimPrefix(p, repo+"/collaborators/")] == "" {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case p == repo+"/collaborators" && r.Method == http.MethodGet:
			var out []map[string]string
			for _, u := range slices.Sorted(maps.Keys(s.collabs)) {
				out = append(out, map[string]string{"login": u})
			}
			list(nonNil(out))
		case strings.HasPrefix(p, repo+"/collaborators/") && r.Method == http.MethodDelete:
			delete(s.collabs, strings.TrimPrefix(p, repo+"/collaborators/"))
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(p, repo+"/collaborators/") && r.Method == http.MethodPut:
			s.collabs[strings.TrimPrefix(p, repo+"/collaborators/")] = body["permission"].(string)
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(p, repo+"/branch_protections/") && r.Method == http.MethodGet:
			b, ok := s.protection[strings.TrimPrefix(p, repo+"/branch_protections/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(b)
		case p == repo+"/branch_protections" && r.Method == http.MethodPost:
			s.protection[body["rule_name"].(string)] = body
			w.WriteHeader(http.StatusCreated)
		case strings.HasPrefix(p, repo+"/branch_protections/") && r.Method == http.MethodPatch:
			name := strings.TrimPrefix(p, repo+"/branch_protections/")
			body["rule_name"] = name
			s.protection[name] = body
			json.NewEncoder(w).Encode(body)
		case strings.HasPrefix(p, repo+"/branches/") && r.Method == http.MethodGet:
			head, ok := s.branches[strings.TrimPrefix(p, repo+"/branches/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"commit":{"id":%q}}`, head)
		case p == repo+"/branches" && r.Method == http.MethodPost:
			head, ok := s.branches[body["old_branch_name"].(string)]
			if _, covered := s.protection[body["new_branch_name"].(string)]; covered { // Forgejo 15: its pre-receive hook refuses
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if !ok {
				http.NotFound(w, r)
				return
			}
			s.branches[body["new_branch_name"].(string)] = head
			w.WriteHeader(http.StatusCreated)
		case p == repo+"/contents" && r.Method == http.MethodPost:
			c := seedCommit{branch: body["branch"].(string), message: body["message"].(string), by: by, ops: map[string]string{}, files: map[string]string{}}
			for _, f := range body["files"].([]any) {
				f := f.(map[string]any)
				b, _ := base64.StdEncoding.DecodeString(f["content"].(string))
				c.ops[f["path"].(string)], c.files[f["path"].(string)] = f["operation"].(string), string(b)
			}
			_, has := s.branches[c.branch]
			if has && s.protection[c.branch] != nil || slices.ContainsFunc(slices.Collect(maps.Keys(c.files)), func(f string) bool { return s.files[f] }) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			for f := range c.files {
				s.files[f] = true
			}
			s.seeds = append(s.seeds, c)
			s.branches[c.branch] = "5eed"
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"commit":{"sha":"5eed"}}`)
		case p == repo+"/keys" && r.Method == http.MethodGet:
			list(nonNil(s.keys))
		case p == repo+"/keys" && r.Method == http.MethodPost:
			body["id"] = len(s.keys) + 1
			s.keys = append(s.keys, body)
			w.WriteHeader(http.StatusCreated)
		case strings.HasPrefix(p, repo+"/keys/") && r.Method == http.MethodDelete:
			s.keys = slices.DeleteFunc(s.keys, func(k map[string]any) bool { return fmt.Sprint(k["id"]) == p[len(repo+"/keys/"):] })
			w.WriteHeader(http.StatusNoContent)
		case p == "/api/v1/repos/factory-agent/demo-app" && r.Method == http.MethodGet:
			if s.fork == nil {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(s.fork)
		case p == repo+"/forks" && r.Method == http.MethodPost:
			s.fork = map[string]any{"fork": true, "private": true, "has_actions": false, "parent": map[string]string{"full_name": "demo-app/demo-app"}}
			w.WriteHeader(http.StatusAccepted)
			json.NewEncoder(w).Encode(s.fork)
		case p == repo+"/labels" && r.Method == http.MethodGet:
			var out []map[string]any
			for i, l := range s.labels {
				out = append(out, map[string]any{"id": i + 1, "name": l})
			}
			list(out)
		case p == repo+"/labels" && r.Method == http.MethodPost:
			s.labels = append(s.labels, body["name"].(string))
			w.WriteHeader(http.StatusCreated)
		case p == repo+"/actions/secrets" && r.Method == http.MethodGet:
			var out []map[string]string
			for _, n := range slices.Sorted(func(yield func(string) bool) {
				for k := range s.secrets {
					if !yield(k) {
						return
					}
				}
			}) {
				out = append(out, map[string]string{"name": n})
			}
			list(out)
		case strings.HasPrefix(p, repo+"/actions/secrets/") && r.Method == http.MethodPut &&
			strings.HasPrefix(strings.TrimPrefix(p, repo+"/actions/secrets/"), "FORGEJO_"):
			// Forgejo reserves the prefixes FORGEJO_, GITEA_ and GITHUB_
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"message":"invalid secret name"}`)
		case strings.HasPrefix(p, repo+"/actions/secrets/") && r.Method == http.MethodPut && body["data"] == "":
			// CreateOrUpdateSecretOption.Data is binding:"Required"
			w.WriteHeader(http.StatusUnprocessableEntity)
			io.WriteString(w, `[{"fieldNames":["Data"],"classification":"RequiredError","message":"Required"}]`)
		case strings.HasPrefix(p, repo+"/actions/secrets/") && r.Method == http.MethodPut:
			s.secrets[strings.TrimPrefix(p, repo+"/actions/secrets/")] = body["data"].(string)
			w.WriteHeader(http.StatusCreated)
		// what removal deletes (roadmap 272)
		case p == repo+"/push_mirrors" && r.Method == http.MethodGet:
			list(nonNil(s.mirrors))
		case strings.HasPrefix(p, repo+"/push_mirrors/") && r.Method == http.MethodDelete:
			name := strings.TrimPrefix(p, repo+"/push_mirrors/")
			s.mirrors = slices.DeleteFunc(s.mirrors, func(m map[string]any) bool { return m["remote_name"] == name })
			w.WriteHeader(http.StatusNoContent)
		case admin && r.Method == http.MethodGet && p == "/api/v1/packages/sf":
			var out []map[string]string
			for _, m := range s.sfPackages {
				if strings.Contains(m["name"], strings.ToLower(r.URL.Query().Get("q"))) {
					out = append(out, m)
				}
			}
			list(nonNil(out))
		case admin && r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/packages/sf/"):
			parts := strings.Split(strings.TrimPrefix(p, "/api/v1/packages/sf/"), "/")
			s.sfPackages = slices.DeleteFunc(s.sfPackages, func(m map[string]string) bool {
				return m["type"] == parts[0] && m["name"] == parts[1] && m["version"] == parts[2]
			})
			w.WriteHeader(http.StatusNoContent)
		case admin && r.Method == http.MethodGet && p == "/api/v1/packages/demo-app" && s.orgGone:
			http.NotFound(w, r)
		case admin && r.Method == http.MethodGet && p == "/api/v1/packages/demo-app":
			list(nonNil(s.packages))
		case admin && r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v1/packages/demo-app/"):
			parts := strings.Split(strings.TrimPrefix(p, "/api/v1/packages/demo-app/"), "/")
			s.packages = slices.DeleteFunc(s.packages, func(m map[string]string) bool {
				return m["type"] == parts[0] && m["name"] == parts[1] && m["version"] == parts[2]
			})
			w.WriteHeader(http.StatusNoContent)
		case admin && r.Method == http.MethodDelete && p == repo:
			if !s.repo {
				http.NotFound(w, r)
				return
			}
			s.repo, s.created = false, time.Time{}
			w.WriteHeader(http.StatusNoContent)
		case admin && r.Method == http.MethodDelete && (p == "/api/v1/repos/factory-agent/demo-app" || p == "/api/v1/repos/factory-projects/demo-app"):
			owner := strings.Split(p, "/")[4]
			if !s.forks[owner] {
				http.NotFound(w, r)
				return
			}
			s.forks[owner] = false
			if owner == "factory-agent" {
				s.fork = nil
			}
			w.WriteHeader(http.StatusNoContent)
		case admin && r.Method == http.MethodDelete && p == "/api/v1/orgs/demo-app":
			if !s.org || s.orgGone {
				http.NotFound(w, r)
				return
			}
			s.orgGone = true
			w.WriteHeader(http.StatusNoContent)
		case admin && r.Method == http.MethodDelete && p == "/api/v1/admin/users/ci-demo-app":
			if !s.users["ci-demo-app"] || s.ciUserGone {
				http.NotFound(w, r)
				return
			}
			s.ciUserGone = true
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s by %s", r.Method, r.URL, by)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakeProjectKube keeps applied objects by path; an apply of the same
// object changes nothing.
type fakeProjectKube struct {
	mu      sync.Mutex
	labels  map[string]map[string]string // a namespace the infra repository made -> its labels
	objects map[string]string
	secrets map[string]map[string]string
	meta    map[string]secretMeta
	deploys map[string][]DeploymentState
	changes []string
	deletes []string
	fail    string // an apply whose path holds it fails
}

func newFakeProjectKube() *fakeProjectKube {
	return &fakeProjectKube{objects: map[string]string{}, secrets: map[string]map[string]string{}, meta: map[string]secretMeta{}}
}

// secretMeta is an applied secret's type and labels; a secret set by hand
// in secrets has none, an unlabelled Opaque one.
type secretMeta struct {
	typ    string
	labels map[string]string
}

func (k *fakeProjectKube) Apply(_ context.Context, path string, obj map[string]any) (Change, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.fail != "" && strings.Contains(path, k.fail) {
		return "", errors.New("the API server refused")
	}
	b, _ := json.Marshal(obj)
	old, ok := k.objects[path]
	k.objects[path] = string(b)
	c := Created
	switch {
	case ok && old == string(b):
		return Unchanged, nil
	case ok:
		c = Updated
	}
	k.changes = append(k.changes, string(c)+" "+path)
	if strings.Contains(path, "/secrets/") {
		ns := strings.Split(path, "/")[4]
		name := path[strings.LastIndex(path, "/")+1:]
		data := map[string]string{}
		for key, v := range obj["data"].(map[string]string) {
			raw, _ := base64.StdEncoding.DecodeString(v)
			data[key] = string(raw)
		}
		k.secrets[ns+"/"+name] = data
		typ, _ := obj["type"].(string)
		if typ == "" {
			typ = "Opaque"
		}
		labels, _ := obj["metadata"].(map[string]any)["labels"].(map[string]string)
		k.meta[ns+"/"+name] = secretMeta{typ, labels}
	}
	return c, nil
}

// SecretsByLabels answers ns's secrets in no order, as a map ranges.
func (k *fakeProjectKube) SecretsByLabels(_ context.Context, ns string, labels map[string]string) ([]KubeSecret, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []KubeSecret
	for key, data := range k.secrets {
		in, name, _ := strings.Cut(key, "/")
		m, ok := k.meta[key]
		if !ok {
			m.typ = "Opaque"
		}
		if in == ns && !slices.ContainsFunc(slices.Collect(maps.Keys(labels)), func(l string) bool { return m.labels[l] != labels[l] }) {
			out = append(out, KubeSecret{Name: name, Type: m.typ, Data: maps.Clone(data)})
		}
	}
	return out, nil
}

// putSecret applies a secret of type typ with labels and data, as Flux or
// a hand would.
func (k *fakeProjectKube) putSecret(t *testing.T, ns, name, typ string, labels, data map[string]string) {
	t.Helper()
	b64 := map[string]string{}
	for key, v := range data {
		b64[key] = base64.StdEncoding.EncodeToString([]byte(v))
	}
	if _, err := k.Apply(context.Background(), "/api/v1/namespaces/"+ns+"/secrets/"+name, map[string]any{"type": typ,
		"metadata": map[string]any{"name": name, "namespace": ns, "labels": labels}, "data": b64}); err != nil {
		t.Fatal(err)
	}
}

func (k *fakeProjectKube) GetSecretData(_ context.Context, ns, name string) (map[string]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if d, ok := k.secrets[ns+"/"+name]; ok {
		return d, nil
	}
	return nil, kernel.ErrNotFound
}

func (k *fakeProjectKube) NamespaceLabel(_ context.Context, name, key string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	labels, ok := k.labels[name]
	if !ok {
		return "", kernel.ErrNotFound
	}
	return labels[key], nil
}

func (k *fakeProjectKube) Deployments(_ context.Context, ns string) ([]DeploymentState, error) {
	return k.deploys[ns], nil
}

// Delete removes the object at path and reports whether it was there, as
// remove-project does (roadmap 272); an object already gone is no error.
// A namespace's delete drops its label, so a second run lists it no more.
func (k *fakeProjectKube) Delete(_ context.Context, path string) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.fail != "" && strings.Contains(path, k.fail) {
		return false, errors.New("the API server refused")
	}
	if _, ok := k.objects[path]; !ok {
		return false, nil
	}
	k.deletes = append(k.deletes, path)
	delete(k.objects, path)
	if strings.Contains(path, "/secrets/") {
		key := strings.SplitN(strings.TrimPrefix(path, "/api/v1/namespaces/"), "/", 2)
		delete(k.secrets, key[0]+"/"+key[1])
		delete(k.meta, key[0]+"/"+key[1])
	}
	if strings.Count(path, "/") == 4 && strings.HasPrefix(path, "/api/v1/namespaces/") {
		delete(k.labels, path[strings.LastIndex(path, "/")+1:])
	}
	return true, nil
}

// NamespacesByLabel lists the namespaces whose labels carry key: value,
// sorted, as remove-project reads the project's (roadmap 272).
func (k *fakeProjectKube) NamespacesByLabel(_ context.Context, key, value string) ([]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []string
	for name, labels := range k.labels {
		if labels[key] == value {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (k *fakeProjectKube) object(t *testing.T, path string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(k.objects[path]), &out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return out
}

// memProjects holds the joined projects by name (as their files say) and
// which of them have a row.
type memProjects struct {
	mu      sync.Mutex
	m       map[string]Project
	rows    map[string]bool
	mirrors map[string]bool // projects with mirror rows
	images  map[string]int  // project -> its image_pins and image_builds rows
	// releases are the repositories with a releases row
	releases map[string]bool
	// the history a removal keeps (roadmap 272): the project's tasks and
	// its events, ledger, audit and chat rows.
	tasks   []Task
	history map[string]int // table -> its rows
}

func (s *memProjects) Projects(context.Context) ([]Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Project
	for _, p := range s.m {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Project) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (s *memProjects) Project(_ context.Context, name string) (Project, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.m[name]
	return p, ok, nil
}

// EnsureProjectRows gives a row to each name that has none.
func (s *memProjects) EnsureProjectRows(_ context.Context, names []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rows == nil {
		s.rows = map[string]bool{}
	}
	var created []string
	for _, n := range names {
		if !s.rows[n] {
			s.rows[n] = true
			created = append(created, n)
		}
	}
	return created, nil
}

func (s *memProjects) SetProjectTokens(_ context.Context, name string, t ProjectTokens) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.m[name]
	for _, f := range []struct{ from, to *string }{{&t.ReadTokenHash, &p.ReadTokenHash}, {&t.HookSecretHash, &p.HookSecretHash}, {&t.HostKeyHash, &p.HostKeyHash}, {&t.StagingHash, &p.StagingHash},
		{&t.PullToken, &p.PullToken}, {&t.GitToken, &p.GitToken}, {&t.MergeToken, &p.MergeToken}, {&t.GateToken, &p.GateToken}, {&t.ChatToken, &p.ChatToken}} {
		if *f.from != "" {
			*f.to = *f.from
		}
	}
	s.m[name] = p
	return nil
}

func (s *memProjects) SetProjectReady(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.m[name]; p.ReadyAt.IsZero() {
		p.ReadyAt = time.Now()
		s.m[name] = p
	}
	return nil
}

func (s *memProjects) ClaimReadToken(_ context.Context, name, hash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.m[name]
	if p.ReadTokenHash != "" {
		return false, nil
	}
	p.ReadTokenHash = hash
	s.m[name] = p
	return true, nil
}

func (s *memProjects) ForgetReadToken(_ context.Context, name, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.m[name]; p.ReadTokenHash == hash {
		p.ReadTokenHash = ""
		s.m[name] = p
	}
	return nil
}

// ProjectTasks are every card of repository, oldest first, as the store's
// does (roadmap 272).
func (s *memProjects) ProjectTasks(_ context.Context, repository string) ([]Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Task
	for _, t := range s.tasks {
		if t.Repository == repository {
			out = append(out, t)
		}
	}
	return out, nil
}

// EndProjectWork closes repository's running chat tasks, as the store's
// does; the fake holds no cases or plans.
func (s *memProjects) EndProjectWork(_ context.Context, repository, _ string, dry bool) (ProjectWork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var w ProjectWork
	for i, t := range s.tasks {
		if t.Repository == repository && t.Kind == KindChat && t.Status == "running" {
			w.Chats = append(w.Chats, t.ID)
			if !dry {
				s.tasks[i].Status = "closed"
			}
		}
	}
	return w, nil
}

// DeleteProject drops project's row only: its tasks and history stay.
func (s *memProjects) DeleteProject(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, name)
	delete(s.rows, name)
	return nil
}

// DeleteProjectMirrors drops project's mirror rows and says how many.
func (s *memProjects) DeleteProjectMirrors(_ context.Context, project string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mirrors == nil || !s.mirrors[project] {
		return 0, nil
	}
	delete(s.mirrors, project)
	return 1, nil
}

// DeleteProjectImages drops project's image rows and says how many.
func (s *memProjects) DeleteProjectImages(_ context.Context, project string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.images[project]
	delete(s.images, project)
	return int64(n), nil
}

// DeleteProjectRelease drops repository's releases row and says how many.
func (s *memProjects) DeleteProjectRelease(_ context.Context, repository string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.releases[repository] {
		return 0, nil
	}
	delete(s.releases, repository)
	return 1, nil
}

// RetireProjectRows moves repository's tasks to the retired key and says
// how many moved.
func (s *memProjects) RetireProjectRows(_ context.Context, _, repository string, at time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for i, t := range s.tasks {
		if t.Repository == repository {
			s.tasks[i].Repository += "@removed-" + at.UTC().Format("20060102T150405Z")
			n++
		}
	}
	return n, nil
}

// fakeKV is OpenBao's kv-v2 as the Registrar reads it.
type fakeKV struct {
	mu    sync.Mutex
	data  map[string]string
	err   error
	reads int
}

func (k *fakeKV) KV(_ context.Context, path string) (map[string]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.reads++
	if path != AdminSecret {
		return nil, fmt.Errorf("no secret at %s", path)
	}
	return maps.Clone(k.data), k.err
}

type registerRig struct {
	kv    *fakeKV
	fj    *forgejoState
	kube  *fakeProjectKube
	store *memProjects
	reg   *Registrar
	logs  *bytes.Buffer
	gh    *fakeGitHub
}

func newRegisterRig(t *testing.T) *registerRig {
	fj := newForgejoState()
	srv := fj.server(t)
	kube := newFakeProjectKube()
	store := &memProjects{m: map[string]Project{"demo-app": demoProject()}}
	f := &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw", ProjectsToken: "projects-tok", HTTP: srv.Client()}
	kv := &fakeKV{data: map[string]string{"username": "sebastian", "password": "admin-pw"}}
	reg := &Registrar{Forgejo: f, Kube: kube, Store: store, OpenBao: kv,
		Policy:     approversTree("sebastian"),
		WebhookURL: "http://factoryd.factory.svc.cluster.local:8080/webhooks/forgejo", WebhookSecret: "hook-secret",
		FactoryNamespace: "factory", PullSecret: "forgejo-registry", GitURL: "https://git.aisoftwarefactory.world",
		RegistryHost: "git.aisoftwarefactory.world", ProjectsUser: "factory-projects"}
	return &registerRig{kv: kv, fj: fj, kube: kube, store: store, reg: reg, logs: captureLog(t)}
}

// approversTree is a configuration whose policy names approvers and whose
// project files name none.
func approversTree(approvers ...string) func() policy.Tree {
	return func() policy.Tree { return policy.Tree{Document: policy.Document{Approvers: approvers}} }
}
