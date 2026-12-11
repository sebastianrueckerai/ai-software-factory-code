package factoryd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	workerImage   = "git.example/sf/opencode-worker@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	rolledCommit  = "c0dec0dec0dec0dec0dec0dec0dec0dec0dec0de"
	configCommit  = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	gitBase       = "http://forgejo-http.forgejo.svc.cluster.local:3000"
	staleLog      = "agentdoc: stale; a regeneration moves:\n  ../design/docs/agents/coding.md: changed\n  ../design/docs/agents/old.md: gone\n  ../design/docs/agents/raw/coding.json: new\n  ../design/docs/card-flow.md: changed\n"
	codeRepoURL   = gitBase + "/sf/ai-software-factory-code.git"
	designRepoURL = gitBase + "/sf/ai-software-factory.git"
)

const (
	codeRepoAPI = "/api/v1/repos/sf/ai-software-factory-code"
	codeForkAPI = "/api/v1/repos/factory-agent/ai-software-factory-code"
)

// bumpForge is the code repository and the bot's fork as the bump pass
// uses them, its issues codeIssues'. Each call joins the shared log.
type bumpForge struct {
	mu      sync.Mutex
	log     *[]string
	main    map[string]string // main's files at m1
	commits []map[string]any  // POST /contents on the fork
	pulls   []map[string]any  // POST /pulls
	patches []map[string]any  // PATCH /pulls/2400
	deleted []string          // DELETE of a fork branch
	// lacks are the store's paths that answer 404; storeCode, when set,
	// answers every store read
	lacks     map[string]bool
	storeCode int
	// prs, when set, are the repository's pull requests by number, which
	// the forge reads, lists, closes and opens (the next numbered after
	// the highest), with each one's comments: the trial loop's world
	prs map[int64]*forgePR
}

// forgePR is a pull request of the bump forge: open or closed, merged
// with its merge commit, who closed it, its head branch and its comments.
type forgePR struct {
	state, closer, commit, ref string
	merged                     bool
	comments                   []string
}

// pull answers a call on the forge's pull requests p, true when it did.
func (f *bumpForge) pull(w http.ResponseWriter, r *http.Request, p string, in map[string]any) bool {
	rest, ok := strings.CutPrefix(p, codeRepoAPI+"/")
	if f.prs == nil || !ok {
		return false
	}
	answer := func(status int, v any) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v) // #nosec G104 -- test stub
	}
	wire := func(n int64, pr *forgePR) map[string]any {
		return map[string]any{"number": n, "state": pr.state, "merged": pr.merged, "merge_commit_sha": pr.commit, "html_url": fmt.Sprintf("https://git.example/pulls/%d", n),
			"base": map[string]string{"ref": "main"}, "head": map[string]any{"ref": pr.ref, "sha": fmt.Sprintf("h%d", n), "repo": map[string]string{"full_name": "factory-agent/ai-software-factory-code"}}}
	}
	if rest == "pulls" && r.Method == http.MethodGet {
		open := []map[string]any{}
		for _, n := range slices.Sorted(maps.Keys(f.prs)) {
			if pr := f.prs[n]; pr.state == "open" && r.URL.Query().Get("page") == "1" {
				open = append(open, wire(n, pr))
			}
		}
		answer(http.StatusOK, open)
		return true
	}
	if rest == "pulls" && r.Method == http.MethodPost {
		n := slices.Max(slices.Collect(maps.Keys(f.prs))) + 1
		head, _ := in["head"].(string)
		_, ref, _ := strings.Cut(head, ":")
		f.prs[n] = &forgePR{state: "open", ref: ref}
		f.pulls = append(f.pulls, in)
		answer(http.StatusCreated, wire(n, f.prs[n]))
		return true
	}
	kind, num, _ := strings.Cut(rest, "/")
	num, sub, _ := strings.Cut(num, "/")
	n, err := strconv.ParseInt(num, 10, 64)
	pr, known := f.prs[n]
	if err != nil || !known || kind != "pulls" && kind != "issues" {
		return false
	}
	switch {
	case kind == "pulls" && sub == "" && r.Method == http.MethodGet:
		answer(http.StatusOK, wire(n, pr))
	case kind == "pulls" && sub == "" && r.Method == http.MethodPatch:
		if in["state"] == "closed" {
			pr.state, pr.closer = "closed", "factory-agent"
		}
		f.patches = append(f.patches, in)
		answer(http.StatusCreated, wire(n, pr))
	case kind == "issues" && sub == "" && r.Method == http.MethodGet:
		answer(http.StatusOK, map[string]any{"number": n, "state": pr.state})
	case kind == "issues" && sub == "" && r.Method == http.MethodPatch:
		pr.state, pr.closer = "closed", "factory-agent"
		answer(http.StatusCreated, map[string]any{"number": n, "state": pr.state})
	case kind == "issues" && sub == "timeline":
		events := []map[string]any{}
		if pr.closer != "" && r.URL.Query().Get("page") == "1" {
			events = append(events, map[string]any{"type": "close", "user": map[string]string{"login": pr.closer}, "created_at": "2026-12-06T08:00:00Z"})
		}
		answer(http.StatusOK, events)
	case kind == "issues" && sub == "comments" && r.Method == http.MethodGet:
		list := []map[string]any{}
		for i, c := range pr.comments {
			list = append(list, map[string]any{"id": i + 1, "body": c, "user": map[string]string{"login": "factory-agent"}, "created_at": "2026-12-06T08:00:00Z"})
		}
		answer(http.StatusOK, list)
	case kind == "issues" && sub == "comments" && r.Method == http.MethodPost:
		body, _ := in["body"].(string)
		pr.comments = append(pr.comments, body)
		answer(http.StatusCreated, map[string]any{"id": len(pr.comments)})
	default:
		return false
	}
	return true
}

func (f *bumpForge) handler(t *testing.T, issues http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		*f.log = append(*f.log, r.Method+" "+r.URL.Path)
		// the body stays readable for the issue API
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var in map[string]any
		json.Unmarshal(raw, &in) // #nosec G104 -- test stub
		answer := func(status int, v any) {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(v) // #nosec G104 -- test stub
		}
		if f.pull(w, r, r.URL.Path, in) {
			return
		}
		switch p := r.URL.Path; {
		case p == codeRepoAPI+"/branches/main":
			answer(http.StatusOK, map[string]any{"name": "main", "commit": map[string]string{"id": "m1"}})
		case strings.HasPrefix(p, codeRepoAPI+"/raw/") && (r.URL.Query().Get("ref") == "m1" || r.URL.Query().Get("ref") == "main"):
			body, ok := f.main[strings.TrimPrefix(p, codeRepoAPI+"/raw/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Write([]byte(body)) // #nosec G104 -- test stub
		case p == codeForkAPI && r.Method == http.MethodGet:
			answer(http.StatusOK, map[string]any{"fork": true, "private": true, "has_actions": false, "parent": map[string]string{"full_name": "sf/ai-software-factory-code"}})
		case p == codeForkAPI+"/sync_fork":
			answer(http.StatusOK, map[string]any{"allowed": false, "commits_behind": 0})
		case strings.HasPrefix(p, codeForkAPI+"/contents/") && r.URL.Query().Get("ref") == "main":
			file := strings.TrimPrefix(p, codeForkAPI+"/contents/")
			answer(http.StatusOK, map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(f.main[file])), "encoding": "base64", "sha": "blob-" + file})
		case p == codeForkAPI+"/contents" && r.Method == http.MethodPost:
			f.commits = append(f.commits, in)
			answer(http.StatusCreated, map[string]any{"commit": map[string]string{"sha": "b1"}})
		case p == codeRepoAPI+"/pulls" && r.Method == http.MethodGet:
			answer(http.StatusOK, []any{})
		case p == codeRepoAPI+"/pulls" && r.Method == http.MethodPost:
			f.pulls = append(f.pulls, in)
			answer(http.StatusCreated, map[string]any{"number": 2400, "html_url": "https://git.example/sf/ai-software-factory-code/pulls/2400"})
		case p == codeRepoAPI+"/pulls/2400" && r.Method == http.MethodGet:
			answer(http.StatusOK, map[string]any{"number": 2400, "state": "open", "head": map[string]any{"sha": "c7", "ref": "factory/x"}})
		case p == codeRepoAPI+"/issues/71" && r.Method == http.MethodGet:
			answer(http.StatusOK, map[string]any{"number": 71, "state": "open"})
		case strings.HasPrefix(p, codeForkAPI+"/git/commits/") || strings.HasPrefix(p, codeRepoAPI+"/git/commits/"):
			answer(http.StatusOK, map[string]any{"sha": p[strings.LastIndex(p, "/")+1:], "commit": map[string]any{"message": "Update the fixed versions of outside software every week"}})
		case p == codeRepoAPI+"/pulls/2400" && r.Method == http.MethodPatch:
			f.patches = append(f.patches, in)
			answer(http.StatusCreated, map[string]any{"number": 2400})
		case strings.HasPrefix(p, "/v2/upstream/") || strings.HasPrefix(p, "/api/packages/upstream/"):
			switch {
			case f.storeCode != 0:
				w.WriteHeader(f.storeCode)
			case f.lacks[p]:
				w.WriteHeader(http.StatusNotFound)
			default:
				w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("0", 64))
			}
		case strings.HasPrefix(p, codeForkAPI+"/branches/"):
			if r.Method == http.MethodDelete {
				f.deleted = append(f.deleted, strings.TrimPrefix(p, codeForkAPI+"/branches/"))
				w.WriteHeader(http.StatusNoContent)
				return
			}
			answer(http.StatusOK, map[string]any{"name": "x", "commit": map[string]string{"id": "b1"}})
		default:
			f.mu.Unlock()
			issues(w, r)
			f.mu.Lock()
		}
	}
}

// bumpRun is the code project's runner with the weekly bump of pass
// update, main's files at m1, the update pod that hands back res, then each
// of more in turn, and records the pins refused to it and the units it was
// given, and whose copy records the files it got and prints copyLog's
// next, and the shared log of the forge's calls and the pods' runs.
type bumpRun struct {
	r       *Runner
	store   *fakeStore
	issues  *codeIssues
	wf      *fakeWorkflows
	forge   *bumpForge
	copied  map[string]string
	copyLog []string
	refused []string
	only    []string
	log     []string
}

// bumpDue is the due time every bump run of these tests takes: a
// Wednesday morning, far from the weekly routine's own slot of 0 6 * * 0.
// A test that read time.Now() turned main's nightly red every Sunday,
// because a run starting within bumpEndMargin of the next slot gets a
// bound that lies before its own start.
var bumpDue = time.Date(2026, 3, 11, 9, 0, 0, 0, time.UTC)

// codeUpdate is the code repository's factory/update.yaml at main.
const codeUpdate = "list: [upstream-bump, list]\napply: [upstream-bump, apply]\negress: [proxy.golang.org]\npins: [upstream-files.txt]\n"

func newBumpRun(t *testing.T, res updated, more ...updated) *bumpRun {
	t.Helper()
	b := &bumpRun{}
	results := append([]updated{res}, more...)
	b.r, b.store, b.issues, b.wf = routineRunner(t, routineTree(t))
	b.r.cfg.WorkerImage, b.r.cfg.GitBaseURL = workerImage, "http://forgejo-http.forgejo.svc:3000"
	b.store.runStart = bumpDue
	b.forge = &bumpForge{log: &b.log, main: map[string]string{policy.UpdatePath: codeUpdate}, lacks: map[string]bool{}}
	for _, p := range slices.Concat(upstreamHeadFiles, upstreamScripts) {
		b.forge.main[p] = "main's " + p + "\n"
	}
	srv := httptest.NewServer(b.forge.handler(t, b.issues.handler(t)))
	t.Cleanup(srv.Close)
	b.r.forgejo = &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	u := newUpdatePod(t)
	podKube(u).run = func(secret map[string]string) (string, int32) {
		b.forge.mu.Lock()
		defer b.forge.mu.Unlock()
		if _, update := secret["list"]; !update {
			b.log = append(b.log, "copy pod")
			b.copied = secret
			if len(b.copyLog) == 0 {
				return "", 0
			}
			out := b.copyLog[0]
			b.copyLog = b.copyLog[1:]
			return out, 1
		}
		b.log = append(b.log, "update pod")
		b.refused = append(b.refused, secret["refused"])
		b.only = append(b.only, secret["names"])
		res := results[0]
		if len(results) > 1 {
			results = results[1:]
		}
		return updateLog(t, res), 0
	}
	b.r.Upstream = u
	return b
}

var bumped = updated{
	files: map[string]string{
		"upstream-files.txt": "node v24.22.3 node-v24.22.3-linux-x64.tar.xz https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz " + strings.Repeat("4", 64) + "\n",
		"go.mod":             "module m\n\ntoolchain go1.26.11\n",
	},
	units: []Move{{Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.3"}},
	text:  "Moved:\n- node v24.22.2 → v24.22.3\n\nNot resolved, kept as they were:\n- ghcr.io/cloudnative-pg/postgresql:18.7-system-trixie@sha256:6ebb: GET https://ghcr.io/v2/cloudnative-pg/postgresql/tags/list?n=1000: 429 Too Many Requests\n",
}

// RoutineRun runs the weekly bump once, by its cron.
func (b *bumpRun) RoutineRun(t *testing.T) (RoutineRunResult, error) {
	return b.r.RoutineRun(t.Context(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue})
}

const checkContext = "config-check / check (pull_request)"

// newUpdatePod is an upstream pod whose forge knows the bot, whose read
// token an update pod holds.
func newUpdatePod(t *testing.T) *UpstreamPod {
	t.Helper()
	u := newUpstreamPod(t)
	tokens(t, u).users["factory-agent"] = "factory-agent@factory.local"
	return u
}

// updated is what a fake update pod hands back: the units the list
// printed, the apply's text, and the files it changed and deleted.
type updated struct {
	units    []Move
	packages map[string][]ScanPackage
	text     string
	files    map[string]string
	gone     []string
}

// updateLog is what an update pod prints for u: a command's stderr, then
// the result between its markers.
func updateLog(t *testing.T, u updated) string {
	t.Helper()
	var units strings.Builder
	for _, m := range u.units {
		line := map[string]any{"name": m.Group, "from": m.From, "to": m.To}
		if p := u.packages[m.Group]; p != nil {
			line["packages"] = p
		}
		b, _ := json.Marshal(line)
		units.Write(append(b, '\n'))
	}
	entries := map[string]string{"./units": units.String(), "./text": u.text, "./changed": "", "./gone": strings.Join(u.gone, "\x00")}
	for _, p := range slices.Sorted(maps.Keys(u.files)) {
		entries["./changed"] += p + "\x00"
		entries["./files/"+p] = u.files[p]
	}
	return "go: downloading example.com/m v1.2.3\n" + updateResult + "\n" + tarB64(t, entries, nil) + updateEnd + "\n"
}

// tarB64 is files and links as the update program prints its result: a
// gzipped tar in base64 lines of 76.
func tarB64(t *testing.T, files, links map[string]string) string {
	t.Helper()
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	tw := tar.NewWriter(zw)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	for name, to := range links {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: to, Mode: 0o777}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	s := base64.StdEncoding.EncodeToString(z.Bytes())
	var b strings.Builder
	for len(s) > 76 {
		b.WriteString(s[:76] + "\n")
		s = s[76:]
	}
	return b.String() + s + "\n"
}

const (
	runnerImage  = "git.example/sf/ci-runner@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	storeHost    = "store.example"
	storeToken   = "store-token-123456"
	forgeAdminPw = "forge-admin-password-987654"
	forgeAdmin   = "forge-admin"
	goLine       = "docker.io/library/golang:1.26.11@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	nodeLine     = "node v24.22.3 node-v24.22.3-linux-x64.tar.xz https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

// tokenForgejo is the site admin's API for the copy's user, its team and its
// tokens: ensure, mint, list and revoke, with the admin's login checked.
type tokenForgejo struct {
	mu      sync.Mutex
	live    []tokenRec
	minted  []tokenRec
	revoked []string
	badAuth int
	next    int64
	users   map[string]string         // user -> email, as created
	teams   map[string]map[string]any // team name -> the body it was created with
	members map[string]bool           // user -> in the team
	srv     *httptest.Server
	// namespaceOf says whether the run named by a token's suffix has its
	// namespace: a token is minted into a run that exists
	namespaceOf func(suffix string) bool
	listFail    string // the user whose token list answers 500
	// database is the files of each version of the store's package
	// osv-database, deleted the versions the admin deleted
	database map[string][]string
	deleted  []string
}

type tokenRec struct {
	ID           int64
	Name         string
	Scopes       []string
	Repositories []Repo
	User         string `json:"-"`
}

func newTokenForgejo(t *testing.T) *tokenForgejo {
	t.Helper()
	f := &tokenForgejo{users: map[string]string{}, teams: map[string]map[string]any{}, members: map[string]bool{}}
	f.srv = httptest.NewServer(firstPage(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if u, p, _ := r.BasicAuth(); u != forgeAdmin || p != forgeAdminPw {
			f.badAuth++
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		path := r.URL.Path
		dbPath, dbCall := strings.CutPrefix(path, "/api/v1/packages/upstream/generic/"+databasePackage+"/")
		switch {
		case r.Method == http.MethodGet && path == "/api/v1/packages/upstream" && r.URL.Query().Get("q") == databasePackage:
			list := []PackageVersion{}
			for v := range f.database {
				list = append(list, PackageVersion{Type: "generic", Name: databasePackage, Version: v})
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodGet && dbCall && strings.HasSuffix(dbPath, "/files"):
			files, ok := f.database[strings.TrimSuffix(dbPath, "/files")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			list := []map[string]string{}
			for _, n := range files {
				list = append(list, map[string]string{"name": n})
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodDelete && dbCall:
			delete(f.database, dbPath)
			f.deleted = append(f.deleted, dbPath)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/users/") && !strings.Contains(path[len("/api/v1/users/"):], "/"):
			email, ok := f.users[path[len("/api/v1/users/"):]]
			if !ok {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"email":%q}`, email)
		case r.Method == http.MethodPost && path == "/api/v1/admin/users":
			var body struct{ Username, Email string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.users[body.Username] = body.Email
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodGet && path == "/api/v1/orgs/upstream/teams":
			var list []map[string]any
			for name, body := range f.teams {
				list = append(list, map[string]any{"id": 7, "name": name, "includes_all_repositories": body["includes_all_repositories"], "units_map": body["units_map"]})
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodPost && path == "/api/v1/orgs/upstream/teams":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.teams[body["name"].(string)] = body
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":7}`)
		case strings.HasPrefix(path, "/api/v1/teams/7/members/"):
			user := path[strings.LastIndex(path, "/")+1:]
			switch r.Method {
			case http.MethodGet:
				if !f.members[user] {
					http.NotFound(w, r)
				}
			case http.MethodPut:
				f.members[user] = true
				w.WriteHeader(http.StatusNoContent)
			}
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/tokens"):
			var body tokenRec
			_ = json.NewDecoder(r.Body).Decode(&body)
			suffix := body.Name
			for _, p := range []string{upstreamTokenPrefix, agentdocTokenPrefix, updateTokenPrefix, scanTokenPrefix, databaseTokenPrefix} {
				suffix = strings.TrimPrefix(suffix, p)
			}
			if f.namespaceOf != nil && !f.namespaceOf(suffix) {
				http.Error(w, "no namespace of this run", http.StatusConflict)
				return
			}
			f.next++
			body.ID = f.next
			body.User = strings.Split(path, "/")[4]
			f.live = append(f.live, body)
			f.minted = append(f.minted, body)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d,"sha1":%q}`, body.ID, storeToken)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/tokens"):
			user := strings.Split(path, "/")[4]
			if user == f.listFail {
				http.Error(w, "forgejo down", http.StatusInternalServerError)
				return
			}
			if _, ok := f.users[user]; !ok {
				http.NotFound(w, r)
				return
			}
			list := []tokenRec{}
			for _, t := range f.live {
				if t.User == user {
					list = append(list, t)
				}
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodDelete:
			// a token is the path's user's: another user's is not found
			id, _ := strconv.ParseInt(path[strings.LastIndex(path, "/")+1:], 10, 64)
			user := strings.Split(path, "/")[4]
			n := len(f.live)
			f.live = slices.DeleteFunc(f.live, func(t tokenRec) bool {
				if t.ID == id && t.User == user {
					f.revoked = append(f.revoked, t.Name)
					return true
				}
				return false
			})
			if len(f.live) == n {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// copyPodKube runs the copy pod in the test when its pod is created: run
// reads the pod's Secret as the pod's mount would and answers its log and
// exit.
type copyPodKube struct {
	*fakeKube
	run       func(secret map[string]string) (log string, exit int32)
	created   []string
	status    map[string]int32
	logs      map[string]string
	pending   bool // the pod never starts
	deleteErr error
	event     string // the pod's newest event
	diagnosis PodDiagnosis
}

func (k *copyPodKube) CreatePod(ctx context.Context, namespace, name string, pod map[string]any) error {
	if err := k.fakeKube.CreatePod(ctx, namespace, name, pod); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.created = append(k.created, namespace)
	if k.pending {
		return nil
	}
	log, exit := k.run(k.secrets[namespace+"/"+upstreamSecretName])
	k.logs[namespace], k.status[namespace] = log, exit
	return nil
}

// DeleteNamespace refuses a context that has ended, as the API client does.
func (k *copyPodKube) DeleteNamespace(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if k.deleteErr != nil {
		return k.deleteErr
	}
	return k.fakeKube.DeleteNamespace(ctx, name)
}

func (k *copyPodKube) PodStatus(ctx context.Context, namespace, name string) (string, int32, PodWait, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.pending {
		return "Pending", -1, PodWait{}, nil
	}
	exit, ok := k.status[namespace]
	if !ok {
		return "", -1, PodWait{}, kernel.ErrNotFound
	}
	if exit != 0 {
		return "Failed", exit, PodWait{}, nil
	}
	return "Succeeded", 0, PodWait{}, nil
}

func (k *copyPodKube) PodDiagnosis(ctx context.Context, namespace, name string) (PodDiagnosis, error) {
	if err := ctx.Err(); err != nil {
		return PodDiagnosis{}, err
	}
	return k.diagnosis, nil
}

func (k *copyPodKube) NewestPodEvent(ctx context.Context, namespace, name string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return k.event, nil
}

func (k *copyPodKube) PodLog(ctx context.Context, namespace, name string) (io.ReadCloser, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return io.NopCloser(strings.NewReader(k.logs[namespace])), nil
}

func (k *copyPodKube) PodLogTail(ctx context.Context, namespace, name string, lines int) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	all := strings.SplitAfter(k.logs[namespace], "\n")
	return strings.Join(all[max(0, len(all)-lines):], ""), nil
}

// newUpstreamPod is an UpstreamPod whose pod prints nothing and succeeds,
// with the site admin's login on a token API of its own.
func newUpstreamPod(t *testing.T) *UpstreamPod {
	t.Helper()
	k := &copyPodKube{fakeKube: newFakeKube(), status: map[string]int32{}, logs: map[string]string{}}
	k.sourceData["factory/forgejo-registry"] = map[string]string{".dockerconfigjson": "{}"}
	k.run = func(map[string]string) (string, int32) { return "", 0 }
	tf := newTokenForgejo(t)
	tokenServers[tf.srv.URL] = tf
	tf.namespaceOf = func(suffix string) bool {
		k.mu.Lock()
		defer k.mu.Unlock()
		_, ok := k.namespaces[upstreamNamespacePrefix+suffix]
		return ok
	}
	return &UpstreamPod{
		Kube: k, Namespace: "factory", PullSecret: "forgejo-registry", RunnerImage: runnerImage, StoreHost: storeHost,
		Forgejo: &Forgejo{BaseURL: tf.srv.URL, BotUser: "factory-agent"},
		OpenBao: &fakeKV{data: map[string]string{"username": forgeAdmin, "password": forgeAdminPw}},
		Poll:    time.Millisecond,
	}
}

func podKube(u *UpstreamPod) *copyPodKube { return u.Kube.(*copyPodKube) }

// tokens is the token API behind u.Forgejo.
func tokens(t *testing.T, u *UpstreamPod) *tokenForgejo {
	t.Helper()
	return tokenServers[u.Forgejo.BaseURL]
}

var tokenServers = map[string]*tokenForgejo{}
