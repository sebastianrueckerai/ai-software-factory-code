package console

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type fakeProjects struct {
	rows []kernel.Project
}

// Projects answers a fresh slice, as the store does: coderProjects
// filters its answer in place.
func (f *fakeProjects) Projects(context.Context) ([]kernel.Project, error) {
	return slices.Clone(f.rows), nil
}

// projectRows are the factory's code (seed, coder), the demo app (factory,
// registered), the infra repository (seed, agents none) and a row whose
// file is gone.
func projectRows() []kernel.Project {
	return []kernel.Project{
		{Name: "ai-software-factory-code", Repository: "sf/code", MergeRule: "human", Objects: "seed", Agents: "coder", File: true,
			Process: "maintenance", Tracks: testProcesses()["maintenance"].Tracks,
			Namespaces: []string{"factory"}, Tokens: policy.SeedTokens{Read: policy.SecretCIRegistrar, Actions: policy.SecretCIRegistrar, Merge: policy.SecretMerge}},
		{Name: "ai-software-factory-infra", Repository: "sf/infra", MergeRule: "human", Objects: "seed", Agents: "none", File: true,
			Tokens: policy.SeedTokens{Read: policy.SecretConfig}},
		{Name: "demo-app", Repository: "demo-app/demo-app", MergeRule: "auto", Objects: "factory", Agents: "coder", File: true,
			Process: "maintenance", Tracks: testProcesses()["maintenance"].Tracks,
			Namespaces:   []string{"demo-staging", "demo-prod"},
			Environments: []kernel.Environment{{Namespace: "demo-staging", Path: "deploy/staging", Hostname: "demo-staging.aisoftwarefactory.world"}},
			Quota:        policy.Quota{CPU: "2", Memory: "4Gi", Storage: "10Gi"}, GitToken: "secret-git-token", MergeToken: "secret-merge-token", GateToken: "secret-gate-token",
			ChatToken: "secret-chat-token"},
		{Name: "gone", PullToken: "secret-pull-token"},
	}
}

// infraFake is the infra repository sf/infra in front of the rig's
// Forgejo: a proxy that answers infra's contents, pull request and merge
// calls and passes every other call on.
type infraFake struct {
	mu          sync.Mutex
	pull        map[string]any // GET pulls/<its number>; nil: 404
	pullAuth    []string
	revoked     string // the Forgejo token whose every call answers 401
	contents    []recorded
	pulls       []recorded
	pullsStatus int              // the pull request's opening; 0: 201
	pullsBody   string           // the refused opening's body
	open        []map[string]any // GET pulls?state=open
	// branches, when set, are infra's branches besides main with their
	// heads: a commit makes its new branch with a head of its own, a new
	// branch that exists is refused, a deleted one goes; unset, no branch
	// exists. branchReads are the reads' Authorization, branchDeletes the
	// deletions, branchStatus their answer, 0: 204.
	branches      map[string]string
	branchReads   []string
	branchDeletes []recorded
	branchStatus  int
	// contentsAfter answers a commit once its branch is made; 0: 201
	contentsAfter int
	// racers, when set, holds the first branch reads until all of them
	// came, so the filings behind them pass the branch check together
	racers *barrier
	// merges and closes are the calls on a pull request, its path theirs;
	// closeStatus answers a close, 0: 201
	merges, closes []recorded
	// approvals are the gate's, as "number head body", and approveErr its
	// answer; reviews are the reviews sent as the human
	approvals   []string
	approveErr  error
	reviews     []recorded
	closeStatus int
	mergeStatus int
	mergeBody   string
	// mergeStatuses answers the merge calls in order, then mergeStatus.
	mergeStatuses []int
	// contentsStatus answers the contents calls; 0: 201
	contentsStatus int
	// files are main's files a GET contents reads, by path, and reads
	// the Authorization of each read; shas, when set, answer a file's
	// GET with its blob sha in place of blob1. shaOnRead, when set,
	// overrides that sha on the nth read of infra's contents (1-based
	// across every read): a test moves a file between one read and the
	// next, as a second writer landing in the gap between a guard's
	// check and its write does.
	files     map[string]string
	shas      map[string]string
	shaOnRead func(read int) string
	reads     []string
}

// barrier holds the first n callers of wait until all n came; later ones
// pass at once.
type barrier struct {
	mu  sync.Mutex
	n   int
	all chan struct{}
}

func (b *barrier) wait() {
	b.mu.Lock()
	if b.n == 0 {
		b.mu.Unlock()
		return
	}
	if b.n--; b.n == 0 {
		close(b.all)
	}
	b.mu.Unlock()
	<-b.all
}

type recorded struct {
	auth, path string
	body       map[string]any
}

func withInfra(t *testing.T, r *rig) *infraFake {
	t.Helper()
	f := &infraFake{mergeStatus: http.StatusOK}
	next, err := url.Parse(cmp.Or(r.c.cfg.ForgejoURL, r.fg.srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(next)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		f.mu.Lock()
		racers := f.racers
		f.mu.Unlock()
		if racers != nil && req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v1/repos/sf/infra/branches/") {
			racers.wait()
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.revoked != "" && req.Header.Get("Authorization") == "Bearer "+f.revoked {
			http.Error(w, `{"message":"token is required"}`, http.StatusUnauthorized)
			return
		}
		rec := func() recorded {
			var body map[string]any
			json.NewDecoder(req.Body).Decode(&body)
			return recorded{auth: req.Header.Get("Authorization"), path: req.URL.Path, body: body}
		}
		number, merge := strings.CutSuffix(strings.TrimPrefix(req.URL.Path, "/api/v1/repos/sf/infra/pulls/"), "/merge")
		numbered := strings.HasPrefix(req.URL.Path, "/api/v1/repos/sf/infra/pulls/") && strings.Trim(number, "0123456789") == ""
		switch {
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v1/repos/sf/infra/contents/") && f.files != nil:
			key := strings.TrimPrefix(req.URL.Path, "/api/v1/repos/sf/infra/contents/")
			text, ok := f.files[key]
			if !ok {
				http.NotFound(w, req)
				return
			}
			f.reads = append(f.reads, req.Header.Get("Authorization"))
			sha := cmp.Or(f.shas[key], "blob1")
			if f.shaOnRead != nil {
				if s := f.shaOnRead(len(f.reads)); s != "" {
					sha = s
				}
			}
			json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(text)), "sha": sha})
		case req.Method == http.MethodPost && req.URL.Path == "/api/v1/repos/sf/infra/contents":
			c := rec()
			f.contents = append(f.contents, c)
			if f.contentsStatus != 0 {
				w.WriteHeader(f.contentsStatus)
				return
			}
			sha := fmt.Sprintf("c0ffee%d", len(f.contents))
			if branch, _ := c.body["new_branch"].(string); f.branches != nil {
				if f.branches[branch] != "" {
					http.Error(w, `{"message":"branch already exists"}`, http.StatusUnprocessableEntity)
					return
				}
				f.branches[branch] = sha
			}
			if f.contentsAfter != 0 {
				w.WriteHeader(f.contentsAfter)
				return
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"sha": sha}})
		case req.Method == http.MethodPost && req.URL.Path == "/api/v1/repos/sf/infra/pulls":
			f.pulls = append(f.pulls, rec())
			if f.pullsStatus != 0 {
				w.WriteHeader(f.pullsStatus)
				w.Write([]byte(f.pullsBody))
				return
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"number":12}`))
		case req.Method == http.MethodGet && req.URL.Path == "/api/v1/repos/sf/infra/pulls" && req.URL.Query().Get("state") == "open":
			f.pullAuth = append(f.pullAuth, req.Header.Get("Authorization"))
			json.NewEncoder(w).Encode(append([]map[string]any{}, f.open...))
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v1/repos/sf/infra/branches/"):
			f.branchReads = append(f.branchReads, req.Header.Get("Authorization"))
			name := strings.TrimPrefix(req.URL.Path, "/api/v1/repos/sf/infra/branches/")
			if f.branches[name] == "" {
				http.Error(w, `{"message":"branch does not exist"}`, http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"name": name, "commit": map[string]string{"id": f.branches[name]}})
		case req.Method == http.MethodDelete && strings.HasPrefix(req.URL.Path, "/api/v1/repos/sf/infra/branches/"):
			f.branchDeletes = append(f.branchDeletes, rec())
			if f.branchStatus != 0 {
				w.WriteHeader(f.branchStatus)
				return
			}
			delete(f.branches, strings.TrimPrefix(req.URL.Path, "/api/v1/repos/sf/infra/branches/"))
			w.WriteHeader(http.StatusNoContent)
		case req.Method == http.MethodGet && numbered && !merge:
			f.pullAuth = append(f.pullAuth, req.Header.Get("Authorization"))
			if f.pull == nil || fmt.Sprint(f.pull["number"]) != number {
				http.Error(w, `{"message":"pull request does not exist"}`, http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(f.pull)
		case req.Method == http.MethodPatch && numbered && !merge:
			f.closes = append(f.closes, rec())
			if f.closeStatus != 0 {
				w.WriteHeader(f.closeStatus)
				return
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{}`))
		case req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/api/v1/repos/sf/infra/pulls/") && strings.HasSuffix(req.URL.Path, "/reviews"):
			f.reviews = append(f.reviews, rec())
			w.Write([]byte(`{}`))
		case req.Method == http.MethodPost && numbered && merge:
			f.merges = append(f.merges, rec())
			status := f.mergeStatus
			if len(f.mergeStatuses) > 0 {
				status, f.mergeStatuses = f.mergeStatuses[0], f.mergeStatuses[1:]
			}
			w.WriteHeader(status)
			w.Write([]byte(f.mergeBody))
		case strings.HasPrefix(req.URL.Path, "/api/v1/repos/sf/infra/"):
			t.Errorf("unexpected infra call %s %s", req.Method, req.URL.Path)
			http.NotFound(w, req)
		default:
			proxy.ServeHTTP(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	r.c.cfg.ForgejoURL = srv.URL
	r.c.cfg.InfraRepo = kernel.Repo{Owner: "sf", Name: "infra"}
	r.c.cfg.InfraToken = "config-token"
	r.c.cfg.ApproveInfra = func(_ context.Context, number int64, head, body string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.approvals = append(f.approvals, fmt.Sprintf("%d %s %s", number, head, body))
		return f.approveErr
	}
	return f
}

// linkshortFile is section 5's file for the form linkshort, spec, ts-go,
// human, filed by sebastian on day, with the template's update routine,
// which the daily scan starts.
func linkshortFile(day string) string {
	return "# yaml-language-server: $schema=../schema/project.schema.json\n" +
		"# Filed from the console by sebastian on " + day + ".\n" +
		"repository: linkshort/linkshort\n" +
		"merge_rule: human\n" +
		"autonomy: manual\n" +
		"objects: factory\n" +
		"agents: coder\n" +
		"process: spec\n" +
		"template: ts-go\n" +
		"namespaces: [linkshort-staging]\n" +
		"environments:\n" +
		"  - {namespace: linkshort-staging, path: deploy/staging}\n" +
		"routines:\n" +
		"  - name: update\n" +
		"    title: Update the dependencies\n" +
		"    why: A dependency held at one version misses its makers' fixes, so each night the factory moves each one that has a newer version.\n" +
		"    schedule:\n" +
		"      - cron: \"0 1 * * *\"\n" +
		"    files: pull-request\n" +
		"    pass: update\n" +
		"    budget_eur: 5\n"
}

func linkshortForm(csrf string) url.Values {
	return url.Values{"csrf": {csrf}, "name": {"linkshort"}, "process": {"spec"}, "template": {"ts-go"}, "autonomy": {"manual"}}
}

// The form offers the tree's processes and templates to every console
// user; a file the loader's check refuses is not filed, and its lines show
// under the form with the human's choices kept.
func TestNewProjectRefusedByCheck(t *testing.T) {
	r := newRig(t)
	infra := withInfra(t, r)
	var checked []string
	r.c.cfg.CheckProject = func(_ context.Context, name string, file []byte) ([]string, error) {
		checked = append(checked, name, string(file))
		return []string{`projects/linkshort.yaml: process "spec": no file processes/spec.yaml (processes: maintenance)`,
			`projects/linkshort.yaml: template "ts-go": no directory templates/ts-go/ (templates: none)`}, nil
	}
	ck, s := r.loggedIn(t)
	form := r.do(httptest.NewRequest(http.MethodGet, "/settings/new", nil), ck)
	body := form.Body.String()
	for _, want := range []string{`<form method="post" action="/projects"`, `name="name"`, `pattern="[a-z0-9][a-z0-9\-]{0,35}[a-z0-9]"`,
		`<option value="maintenance">maintenance</option>`, `<option value="" selected>none</option>`,
		`<option value="manual" selected>manual</option>`, `<option value="full auto">full auto</option>`} {
		if form.Code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("GET /settings/new = %d, lacks %q", form.Code, want)
		}
	}
	today := time.Now().UTC().Format(time.DateOnly)
	rec := r.do(post("/projects", linkshortForm(s.csrf)), ck)
	body = rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST /projects = %d, want 422: %s", rec.Code, body)
	}
	if len(checked) != 2 || checked[0] != "linkshort" || checked[1] != linkshortFile(today) {
		t.Fatalf("checked %q, want linkshort and\n%s", checked, linkshortFile(today))
	}
	for _, want := range []string{`projects/linkshort.yaml: process &#34;spec&#34;: no file processes/spec.yaml (processes: maintenance)`,
		`projects/linkshort.yaml: template &#34;ts-go&#34;: no directory templates/ts-go/ (templates: none)`,
		`value="linkshort"`, `<form method="post" action="/projects"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the refused form lacks %q", want)
		}
	}
	for form, line := range map[string]string{
		"name=L":               "name: a DNS label of 2 to 37 lowercase letters, digits and dashes",
		"name=-x":              "name: a DNS label of 2 to 37 lowercase letters, digits and dashes",
		"autonomy=sometimes":   "autonomy: manual, assisted, autonomous or full auto",
		"autonomy=autonomous ": "autonomy: manual, assisted, autonomous or full auto",
		"process=":             "process: one of the configuration's processes",
		"template=../x":        "template: one of the configuration's templates, or none",
	} {
		k, v, _ := strings.Cut(form, "=")
		f := linkshortForm(s.csrf)
		f.Set(k, v)
		checked = nil
		rec := r.do(post("/projects", f), ck)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), html.EscapeString(line)) || checked != nil {
			t.Errorf("%s: %d, checked %v, want 422 with %q", form, rec.Code, checked != nil, line)
		}
	}
	infra.mu.Lock()
	defer infra.mu.Unlock()
	if len(infra.contents)+len(infra.pulls) != 0 {
		t.Errorf("a refused file was filed: %d contents, %d pulls", len(infra.contents), len(infra.pulls))
	}
}

// A file that passes goes to infra as the human: one create in a new
// branch project-<name> off main, the pull request, which the gate approves
// at the filing's commit, then the panel.
// Filing is spend: another writer gets 403 and nothing is filed.
func TestNewProjectOpensPullRequestAsHuman(t *testing.T) {
	r := newRig(t)
	infra := withInfra(t, r)
	r.c.cfg.CheckProject = func(context.Context, string, []byte) ([]string, error) { return nil, nil }
	ck, s := r.loggedIn(t)
	today := time.Now().UTC().Format(time.DateOnly)
	rec := r.do(post("/projects", linkshortForm(s.csrf)), ck)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/projects/linkshort/status" {
		t.Fatalf("POST /projects = %d to %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	infra.mu.Lock()
	contents, pulls, approvals := infra.contents, infra.pulls, infra.approvals
	infra.mu.Unlock()
	equal(t, "the gate's approvals", approvals, []string{"12 c0ffee1 The console checked this change of sebastian."})
	wantContents := map[string]any{"branch": "main", "new_branch": "project-linkshort",
		"message": "Project linkshort: add its file\n\nFactory-Role: console\nRequested-by: sebastian\n",
		"files": []any{map[string]any{"operation": "create", "path": "factory/projects/linkshort.yaml",
			"content": base64.StdEncoding.EncodeToString([]byte(linkshortFile(today)))}}}
	if len(contents) != 1 || contents[0].auth != "Bearer access-1" || !reflect.DeepEqual(contents[0].body, wantContents) {
		t.Fatalf("contents calls %v, want one as the human with %v", contents, wantContents)
	}
	wantPull := map[string]any{"head": "project-linkshort", "base": "main", "title": "Project linkshort"}
	if len(pulls) != 1 || pulls[0].auth != "Bearer access-1" || !reflect.DeepEqual(pulls[0].body, wantPull) {
		t.Fatalf("pull calls %v, want one as the human with %v", pulls, wantPull)
	}

	other := newRig(t)
	otherInfra := withInfra(t, other)
	other.c.cfg.CheckProject = func(context.Context, string, []byte) ([]string, error) {
		t.Error("a non-approver's file was checked")
		return nil, nil
	}
	other.fg.user, other.repoWriters["sf/code"] = "alice", []string{"sebastian", "alice"}
	other.forgetWriters()
	ock, os := other.loggedIn(t)
	if rec := other.do(post("/projects", linkshortForm(os.csrf)), ock); rec.Code != http.StatusForbidden {
		t.Errorf("POST /projects by a non-approver = %d, want 403", rec.Code)
	}
	if rec := other.do(httptest.NewRequest(http.MethodGet, "/settings/new", nil), ock); rec.Code != http.StatusOK {
		t.Errorf("GET /projects/new by a writer = %d, want 200", rec.Code)
	}
	otherInfra.mu.Lock()
	defer otherInfra.mu.Unlock()
	if len(otherInfra.contents)+len(otherInfra.pulls) != 0 {
		t.Error("a non-approver's file was filed")
	}
}

// A filing that the gate could not approve would never merge, so it is undone:
// its pull request closes and its branch goes.
func TestAFilingWithoutTheGatesApprovalIsUndone(t *testing.T) {
	r := newRig(t)
	infra := withInfra(t, r)
	r.c.cfg.CheckProject = func(context.Context, string, []byte) ([]string, error) { return nil, nil }
	infra.branches, infra.approveErr = map[string]string{}, errors.New("the factory holds no gate token")
	ck, s := r.loggedIn(t)
	rec := r.do(post("/projects", linkshortForm(s.csrf)), ck)
	infra.mu.Lock()
	defer infra.mu.Unlock()
	if rec.Code != http.StatusBadGateway || !strings.HasPrefix(rec.Body.String(), "The factory's gate could not approve sf/infra#12: ") || len(infra.closes) != 1 || len(infra.branches) != 0 {
		t.Fatalf("POST /projects = %d %q, %d closes, branches %v; want 502, the pull request closed and the branch gone", rec.Code, rec.Body, len(infra.closes), infra.branches)
	}
}

// Forgejo refuses a merge with no approval. The human's press approves a pull
// request that another account opened and merges it. Forgejo takes no approval of
// the human's own, so that one stays refused. A head that moved after the human
// read it gets no approval, and a merge names its head.
func TestAHumansMergeApprovesWhatAnotherAccountOpened(t *testing.T) {
	r := newRig(t)
	infra := withInfra(t, r)
	_, s := r.loggedIn(t)
	head := "c0ffee1"
	merge := func(author string, statuses ...int) error {
		infra.merges, infra.reviews, infra.mergeStatuses = nil, nil, statuses
		infra.pull = map[string]any{"number": 12, "user": map[string]string{"login": author}, "head": map[string]string{"sha": head}}
		return r.c.mergePull(t.Context(), s, r.c.cfg.InfraRepo, 12, "c0ffee1")
	}
	if err := merge("factory-agent", 405, 200); err != nil {
		t.Fatal(err)
	}
	if len(infra.merges) != 2 || len(infra.reviews) != 1 || infra.reviews[0].auth != "Bearer access-1" ||
		infra.reviews[0].body["event"] != "APPROVED" || infra.reviews[0].body["commit_id"] != "c0ffee1" {
		t.Fatalf("merges %+v, reviews %+v; want the refused merge, the human's approval of c0ffee1 and the merge", infra.merges, infra.reviews)
	}
	if err := merge("sebastian", 405, 405, 405, 405); apiStatus(err) != 405 || len(infra.reviews) != 0 {
		t.Fatalf("the own pull request: %v, reviews %+v; want it refused with none", err, infra.reviews)
	}
	head = "c0ffee2"
	if err := merge("factory-agent", 405, 409); apiStatus(err) != 409 || len(infra.reviews) != 0 {
		t.Fatalf("a head that moved: %v, reviews %+v; want 409 and no approval of the human", err, infra.reviews)
	}
	infra.merges = nil
	if err := r.c.mergePull(t.Context(), s, r.c.cfg.InfraRepo, 12, ""); err == nil || len(infra.merges) != 0 {
		t.Fatalf("no head: %v, merges %+v; want an error and no merge sent", err, infra.merges)
	}
}

// A failed filing deletes its branch project-<name> as the human, so the
// name can be filed again: with Forgejo refusing a branch that exists, the
// filing after a refused pull request makes its branch and opens its own.
func TestFailedFilingDeletesItsBranch(t *testing.T) {
	r := newRig(t)
	infra := withInfra(t, r)
	r.c.cfg.CheckProject = func(context.Context, string, []byte) ([]string, error) { return nil, nil }
	ck, s := r.loggedIn(t)
	infra.mu.Lock()
	infra.branches, infra.pullsStatus = map[string]string{}, http.StatusUnprocessableEntity
	infra.mu.Unlock()
	if rec := r.do(post("/projects", linkshortForm(s.csrf)), ck); rec.Code != http.StatusBadGateway {
		t.Fatalf("a refused pull request: POST /projects = %d %q, want 502", rec.Code, rec.Body.String())
	}
	infra.mu.Lock()
	infra.pullsStatus = 0
	deletes := slices.Clone(infra.branchDeletes)
	infra.mu.Unlock()
	if len(deletes) != 1 || deletes[0].path != "/api/v1/repos/sf/infra/branches/project-linkshort" || deletes[0].auth != "Bearer access-1" {
		t.Errorf("branch deletes %+v, want project-linkshort deleted as the human", deletes)
	}
	if rec := r.do(post("/projects", linkshortForm(s.csrf)), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("the second filing: POST /projects = %d %q, want 303", rec.Code, rec.Body.String())
	}
	infra.mu.Lock()
	defer infra.mu.Unlock()
	if len(infra.contents) != 2 || len(infra.pulls) != 2 || infra.branches["project-linkshort"] == "" {
		t.Errorf("%d contents and %d pull calls, branches %v; want two each and project-linkshort", len(infra.contents), len(infra.pulls), infra.branches)
	}
}
