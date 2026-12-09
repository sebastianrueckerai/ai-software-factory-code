package factoryd

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// templateForgejo is a scripted Forgejo for the template pass: main of
// demo-app/demo-app, factory-projects' fork of it with its branches, the
// pull requests and their comments. Every write records its call and
// credential, every contents call the paths it wrote.
type templateForgejo struct {
	mu       sync.Mutex
	main     map[string]string
	branches map[string]map[string]string // the fork's, by name; nil: no fork
	base     map[string]string            // main's files the branch last took
	prs      []*templatePR
	closes   int
	comments []string
	failNext bool // the next comment answers 500
	written  []string
	writes   []string
	// issues are the card issues POST /issues made, in order; closedIssues
	// their numbers once PATCH .../issues/N said closed.
	issues       []templateIssue
	closedIssues []int64
	// labels are each issue's labels by number, as PUT .../labels left them.
	labels map[int64][]string

	// the next branch delete (failDelete) or pull request close
	// (failClose) answers 500
	failDelete, failClose bool
}

type templateIssue struct {
	number int64
	title  string
	body   string
	labels []string
	state  string
}

type templatePR struct {
	number            int64
	head, state, body string
	merged            bool
	closed            int // its place in the order of closes
}

// closePR closes pull request n as a person on Forgejo does, merged or not.
func (s *templateForgejo) closePR(n int64, merged bool) {
	s.closes++
	s.prs[n-1].state, s.prs[n-1].merged, s.prs[n-1].closed = "closed", merged, s.closes
}

// conflicts reports whether main and branch b changed a path differently
// since the branch last took main.
func (s *templateForgejo) conflicts(b map[string]string) bool {
	theirs := changed(s.base, b)
	return slices.ContainsFunc(changed(s.base, s.main), func(f string) bool { return slices.Contains(theirs, f) && s.main[f] != b[f] })
}

func blobOf(content string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(content)))[:12] }

// changed are the paths whose content differs between a and b.
func changed(a, b map[string]string) []string {
	var out []string
	for _, p := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(slices.Collect(maps.Keys(a)), slices.Collect(maps.Keys(b)))))) {
		va, ina := a[p]
		vb, inb := b[p]
		if va != vb || ina != inb {
			out = append(out, p)
		}
	}
	return out
}

func (s *templateForgejo) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		by := r.Header.Get("Authorization")
		if u, _, ok := r.BasicAuth(); ok {
			by = "basic " + u
		}
		if r.Method != http.MethodGet {
			s.writes = append(s.writes, r.Method+" "+r.URL.Path+" by "+by)
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			body = map[string]any{}
		}
		const up, fk = "/api/v1/repos/demo-app/demo-app", "/api/v1/repos/factory-projects/demo-app"
		p, q := r.URL.Path, r.URL.Query()
		branch := s.branches[q.Get("ref")]
		pr := func() *templatePR {
			var n int64
			fmt.Sscanf(strings.TrimPrefix(p, up+"/pulls/"), "%d", &n)
			fmt.Sscanf(strings.TrimPrefix(p, up+"/issues/"), "%d", &n)
			return s.prs[n-1]
		}
		file := func(files map[string]string, path string) {
			c, ok := files[path]
			dir := slices.ContainsFunc(slices.Collect(maps.Keys(files)), func(f string) bool { return strings.HasPrefix(f, path+"/") })
			switch {
			case dir:
				json.NewEncoder(w).Encode([]any{})
			case !ok:
				http.NotFound(w, r)
			default:
				json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(c)), "encoding": "base64", "sha": blobOf(c)})
			}
		}
		switch {
		case r.Method == http.MethodDelete && strings.HasPrefix(p, fk+"/branches/") && s.failDelete:
			s.failDelete = false
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodPatch && strings.HasPrefix(p, up+"/pulls/") && body["state"] == "closed" && s.failClose:
			s.failClose = false
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodGet && strings.HasPrefix(p, up+"/contents/") && q.Get("ref") == "main":
			file(s.main, strings.TrimPrefix(p, up+"/contents/"))
		case r.Method == http.MethodGet && strings.HasPrefix(p, fk+"/contents/") && branch != nil:
			file(branch, strings.TrimPrefix(p, fk+"/contents/"))
		case r.Method == http.MethodGet && p == up+"/pulls" &&
			(q.Get("state") == "open" || q.Get("state") == "closed" && q.Get("sort") == "recentclose" && q.Get("poster") == "factory-projects"):
			out := []map[string]any{}
			for _, pr := range slices.SortedFunc(slices.Values(s.prs), func(a, b *templatePR) int { return b.closed - a.closed }) {
				if pr.state == q.Get("state") && q.Get("page") == "1" {
					out = append(out, map[string]any{"number": pr.number, "state": pr.state, "body": pr.body, "merged": pr.merged,
						"mergeable": !s.conflicts(s.branches[pr.head]),
						"head":      map[string]any{"ref": pr.head, "repo": map[string]string{"full_name": "factory-projects/demo-app"}}})
				}
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && p == up+"/pulls":
			head, _ := strings.CutPrefix(body["head"].(string), "factory-projects:")
			if body["base"] != "main" || s.branches[head] == nil || body["title"] != "Template update" {
				t.Errorf("pull request %v", body)
			}
			s.prs = append(s.prs, &templatePR{number: int64(len(s.prs) + 1), head: head, state: "open", body: body["body"].(string)})
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"number":%d}`, len(s.prs))
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/files"):
			out := []map[string]string{}
			for _, f := range changed(s.base, s.branches[pr().head]) {
				if q.Get("page") == "1" {
					out = append(out, map[string]string{"filename": f})
				}
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/update") && q.Get("style") == "merge":
			b := s.branches[pr().head]
			if s.conflicts(b) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			for _, f := range changed(s.base, s.main) {
				if c, ok := s.main[f]; ok {
					b[f] = c
				} else {
					delete(b, f)
				}
			}
			s.base = maps.Clone(s.main)
		case r.Method == http.MethodPatch && strings.HasPrefix(p, up+"/pulls/"):
			if v, ok := body["body"].(string); ok {
				pr().body = v
			}
			if body["state"] == "closed" && pr().state == "open" {
				s.closePR(pr().number, false)
			}
			if body["state"] == "open" && pr().state == "closed" {
				pr().state, pr().closed = "open", 0
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodPost && p == up+"/issues":
			n := int64(len(s.issues) + 1)
			labels, _ := body["labels"].([]any)
			names := make([]string, 0, len(labels))
			for _, l := range labels {
				names = append(names, fmt.Sprint(l))
			}
			s.issues = append(s.issues, templateIssue{number: n, title: body["title"].(string), body: body["body"].(string), labels: names, state: "open"})
			if s.labels == nil {
				s.labels = map[int64][]string{}
			}
			s.labels[n] = slices.Clone(names)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"number":%d,"html_url":"http://x%s"}`, n, p)
		case r.Method == http.MethodPut && strings.HasSuffix(p, "/labels"):
			var pl struct {
				Labels []string `json:"labels"`
			}
			json.Unmarshal(raw, &pl) // #nosec G104 -- test stub
			var n int64
			if _, err := fmt.Sscanf(strings.TrimPrefix(p, up+"/issues/"), "%d/labels", &n); err != nil {
				t.Errorf("labels path %s: %v", p, err)
			}
			s.issues[n-1].labels = pl.Labels
			s.labels[n] = slices.Clone(pl.Labels)
			io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && strings.HasPrefix(p, up+"/issues/") && strings.HasSuffix(p, "/dependencies"):
			io.WriteString(w, `[]`)
		case r.Method == http.MethodPatch && strings.HasPrefix(p, up+"/issues/") && strings.Count(p, "/") == 7:
			if body["state"] == "closed" {
				var n int64
				fmt.Sscanf(strings.TrimPrefix(p, up+"/issues/"), "%d", &n)
				s.issues[n-1].state = "closed"
				s.closedIssues = append(s.closedIssues, n)
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/labels"):
			n := int64(len(s.issues))
			fmt.Sscanf(strings.TrimPrefix(p, up+"/issues/"), "%d/labels", &n)
			out := make([]map[string]string, len(s.issues[n-1].labels))
			for i, name := range s.issues[n-1].labels {
				out[i] = map[string]string{"name": name}
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && strings.HasPrefix(p, up+"/issues/") && strings.HasSuffix(p, "/comments"):
			var n int64
			fmt.Sscanf(strings.TrimPrefix(p, up+"/issues/"), "%d", &n)
			out := []map[string]any{}
			for _, c := range s.comments {
				if rest, ok := strings.CutPrefix(c, fmt.Sprintf("#%d by ", n)); ok {
					by, text, _ := strings.Cut(rest, ": ")
					out = append(out, map[string]any{"body": text, "user": map[string]string{"login": strings.TrimPrefix(by, "basic ")}})
				}
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && strings.HasPrefix(p, up+"/issues/") && strings.HasSuffix(p, "/comments") && s.failNext:
			s.failNext = false
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodPost && strings.HasPrefix(p, up+"/issues/") && strings.HasSuffix(p, "/comments"):
			var n int64
			fmt.Sscanf(strings.TrimPrefix(p, up+"/issues/"), "%d", &n)
			s.comments = append(s.comments, fmt.Sprintf("#%d by %s: %s", n, by, body["body"]))
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]int{"id": 1})
		case r.Method == http.MethodGet && p == fk && s.branches == nil:
			http.NotFound(w, r)
		case r.Method == http.MethodGet && p == fk || r.Method == http.MethodPost && p == up+"/forks":
			if s.branches == nil {
				s.branches = map[string]map[string]string{"main": maps.Clone(s.main)}
				w.WriteHeader(http.StatusAccepted)
			}
			json.NewEncoder(w).Encode(map[string]any{"fork": true, "private": true, "parent": map[string]string{"full_name": "demo-app/demo-app"}})
		case p == fk+"/sync_fork" && r.Method == http.MethodGet:
			behind := 0
			if len(changed(s.main, s.branches["main"])) > 0 {
				behind = 1
			}
			fmt.Fprintf(w, `{"allowed":true,"commits_behind":%d}`, behind)
		case p == fk+"/sync_fork" && r.Method == http.MethodPost:
			s.branches["main"] = maps.Clone(s.main)
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(p, fk+"/branches/"):
			name := strings.TrimPrefix(p, fk+"/branches/")
			if s.branches[name] == nil {
				http.NotFound(w, r)
				return
			}
			if r.Method == http.MethodDelete {
				delete(s.branches, name)
				for _, pr := range s.prs {
					if pr.head == name && pr.state == "open" {
						s.closePR(pr.number, false)
					}
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"id": "b"}})
		case r.Method == http.MethodPost && p == fk+"/contents":
			from, _ := body["branch"].(string)
			b := s.branches[from]
			if nb, _ := body["new_branch"].(string); nb != "" {
				b = maps.Clone(b)
				s.branches[nb], s.base = b, maps.Clone(s.main)
			}
			for _, op := range body["files"].([]any) {
				op := op.(map[string]any)
				path, content := op["path"].(string), ""
				if c, err := base64.StdEncoding.DecodeString(op["content"].(string)); err == nil {
					content = string(c)
				}
				old, exists := b[path]
				if create := op["operation"] == "create"; create == exists || !create && op["sha"] != blobOf(old) {
					t.Errorf("%v of %s with sha %v, exists %v", op["operation"], path, op["sha"], exists)
				}
				if b[path] = content; op["operation"] == "delete" {
					delete(b, path)
				}
				if m, ok := s.main[path]; !strings.HasPrefix(path, ".forgejo/") && !strings.HasPrefix(path, "deploy/") && !strings.HasPrefix(path, "factory/") && (m != b[path] || ok != (op["operation"] != "delete")) {
					t.Errorf("the pass wrote %s other than main has it", path)
				}
				s.written = append(s.written, path)
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"sha": "c"}})
		default:
			t.Errorf("unexpected %s %s by %s", r.Method, r.URL, by)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// templateRig is demo-app, ready, on template ts-go, with main holding
// main's files, and a Registrar on the scripted Forgejo. A path outside
// .forgejo/ and deploy/ is only ever written back to main's. The rig files
// no cards: its Registrar has no card store (roadmap 187), so it reads as
// it did before the pass had one.
func templateRig(t *testing.T, main map[string]string) (*templateForgejo, *Registrar, *memProjects) {
	fj, reg, store, _, _ := templateCardRig(t, main, false)
	return fj, reg, store
}

// templateCardRig is templateRig's project and scripted Forgejo with the
// card side wired: a fakeStore for the tasks, a fakeWorkflows recording
// the runs it starts, and a Timeline over an in-memory object store. With
// cards false the Registrar keeps no card store at all. Its pull requests
// are the bot's own, so the pass files each card by itself; its issues get
// the labels factoryd mirrors onto them.
func templateCardRig(t *testing.T, main map[string]string, cards bool) (*templateForgejo, *Registrar, *memProjects, *fakeStore, *fakeWorkflows) {
	t.Helper()
	fj := &templateForgejo{main: main}
	srv := fj.server(t)
	p := demoProject()
	p.Template, p.ReadyAt = "ts-go", time.Now()
	p.TemplateFiles = map[string]string{
		".forgejo/workflows/ci.yml":         "image: [[.Image]]\nsmoke: [[.Name]]-smoke\n",
		".forgejo/workflows/pr.yml":         "name: pr\n",
		"deploy/smoke.sh":                   "curl [[.Name]]\n",
		"deploy/base/kustomization.yaml":    "resources: []\n",
		"deploy/staging/kustomization.yaml": "namespace: [[index .Namespaces \"deploy/staging\"]]\n",
		"AGENTS.md":                         "# [[.Name]]\n",
		"cmd/server/main.go":                "package main\n",
	}
	store := &memProjects{m: map[string]Project{"demo-app": p}}
	tasks, wf := newFakeStore(), &fakeWorkflows{}
	f := &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw", ProjectsToken: "projects-tok", HTTP: srv.Client()}
	// the scripted pull requests are factory-projects', so a pass without a
	// card store files no card by itself and reads as it did before
	// roadmap 187.
	reg := &Registrar{Forgejo: f, Store: store, RegistryHost: "git.aisoftwarefactory.world", ProjectsUser: "factory-projects",
		Policy: func() policy.Tree { return testTree(testPolicyYAML) }}
	if cards {
		reg.Cards, reg.Workflows, reg.Timeline = tasks, wf, &Timeline{Objects: &fakeObjectStore{}}
	}
	return fj, reg, store, tasks, wf
}

// templateWant is what stage15Main lacks: ci.yml's smoke job and the
// missing smoke script.
func templateWant(t *testing.T, p Project, r *Registrar) map[string][]byte {
	t.Helper()
	rendered, err := policy.RenderTemplate(p.TemplateFiles, r.templateData(p))
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{".forgejo/workflows/ci.yml": []byte(rendered[".forgejo/workflows/ci.yml"]), "deploy/smoke.sh": []byte(rendered["deploy/smoke.sh"])}
}

// The card a template update pull request gets (roadmap 187): opening one
// files a task of source template-update with the pull request linked,
// labels its issue and starts its run.
func TestTemplateUpdateFilesCard(t *testing.T) {
	fj, reg, store, tasks, wf := templateCardRig(t, stage15Main(), true)
	p := store.m["demo-app"]
	c, err := reg.openTemplateUpdate(context.Background(), p, templateWant(t, p, reg), templateUpdateBody(p.Template, map[string]string{".forgejo/workflows/ci.yml": "differs", "deploy/smoke.sh": "missing"}))
	if err != nil {
		t.Fatal(c, err)
	}
	if len(fj.prs) != 1 || !strings.HasPrefix(string(c), "created pull request #1") {
		t.Fatalf("pull requests %+v, change %q", fj.prs, c)
	}
	var got []Task
	for _, row := range tasks.tasks {
		got = append(got, row)
	}
	if len(got) != 1 {
		t.Fatalf("tasks %v, want the open pass's one card", got)
	}
	row := got[0]
	if row.Source != SourceTemplateUpdate || row.PRNumber != 1 || row.IssueNumber != 1 || row.Repository != "demo-app/demo-app" ||
		row.Status != "queued" || row.Track != "direct" || row.Process != "" {
		t.Fatalf("stored row = %+v, want a queued direct-track card with no process of pull request #1 and issue #1", row)
	}
	if len(wf.started) != 1 || wf.started[0] != row.ID {
		t.Fatalf("started %v, want the card's run", wf.started)
	}
	if len(fj.issues) != 1 || fj.issues[0].title != "Update the project from its template ts-go" ||
		!strings.HasPrefix(fj.issues[0].body, "Why: The template ts-go changed since the project took it, and the project lacks the changes.\n\n") ||
		!strings.Contains(fj.issues[0].body, "factoryd opened pull request #1 (Template update) for template ts-go") ||
		!strings.Contains(fj.issues[0].body, "The card's merge merges the pull request.") {
		t.Fatalf("issues %+v", fj.issues)
	}
	if want := []string{"improvement", "state/queued"}; !slices.Equal(fj.issues[0].labels, want) {
		t.Errorf("labels %v, want %v", fj.issues[0].labels, want)
	}

}

// keepTemplateUpdate with a card already on the pull request files no
// second task; one that came before roadmap 187 gets its card.
func TestTemplateUpdateKeepDoesNotRefile(t *testing.T) {
	fj, reg, store, tasks, _ := templateCardRig(t, stage15Main(), true)
	ctx := context.Background()
	p := store.m["demo-app"]
	want := templateWant(t, p, reg)
	if _, err := reg.openTemplateUpdate(ctx, p, want, templateUpdateBody(p.Template, map[string]string{".forgejo/workflows/ci.yml": "differs", "deploy/smoke.sh": "missing"})); err != nil {
		t.Fatal(err)
	}
	fork := reg.Forgejo.Fork(p.Repo())
	body := templateUpdateBody(p.Template, map[string]string{"deploy/smoke.sh": "missing"})
	prOf := func(pr *templatePR) PullRequestRef {
		return PullRequestRef{Number: pr.number, Head: pr.head, HeadRepo: fork.String(), State: pr.state, Base: "main", Mergeable: true, Body: pr.body}
	}
	f := reg.Forgejo.As(reg.ProjectsUser, reg.Forgejo.ProjectsToken)
	for i := 0; i < 2; i++ {
		if _, err := reg.keepTemplateUpdate(ctx, f, p, prOf(fj.prs[0]), want, body); err != nil {
			t.Fatal(err)
		}
	}
	if len(tasks.tasks) != 1 || len(fj.issues) != 1 {
		t.Fatalf("tasks %d, issues %d, want the one card of the first pass", len(tasks.tasks), len(fj.issues))
	}
	// a pull request that came before roadmap 187 has no card: keep files it
	orphan := &templatePR{number: 2, head: TemplateUpdateBranch, state: "open", body: body}
	fj.prs = append(fj.prs, orphan)
	if _, err := reg.keepTemplateUpdate(ctx, f, p, prOf(orphan), want, body); err != nil {
		t.Fatal(err)
	}
	if len(tasks.tasks) != 2 || len(fj.issues) != 2 {
		t.Fatalf("tasks %d, issues %d, want the orphan pull request filed a card", len(tasks.tasks), len(fj.issues))
	}
	if _, ok, err := tasks.TaskByPR(ctx, "demo-app/demo-app", 2); err != nil || !ok {
		t.Fatalf("card by pull request #2: %v %v", ok, err)
	}
}

// failTemplateCard fails pull request #1's card id as finding 224's
// cards failed: its run ends it, and Finish closes the pull request as
// the bot; reviewed says whether its run took it to in-review first.
func failTemplateCard(t *testing.T, fj *templateForgejo, tasks *fakeStore, id string, reviewed bool) {
	t.Helper()
	if reviewed {
		tasks.events = append(tasks.events, Event{TaskID: id, Kind: EventTaskStatus, Detail: map[string]any{"status": "in-review", "gate": GateApproval}})
	}
	if err := tasks.TransitionTask(context.Background(), id, []string{"queued"}, "failed"); err != nil {
		t.Fatal(err)
	}
	fj.closePR(1, false)
}

// templatePass runs reg's template pass and fails t unless it filed want
// cards.
func templatePass(t *testing.T, reg *Registrar, want int) {
	t.Helper()
	if cards, err := reg.TemplateUpdates(context.Background()); cards != want || err != nil {
		t.Fatalf("the pass filed %d cards (%v), want %d", cards, err, want)
	}
}

// templateCards are the ids of pull request #1's cards, newest first.
func templateCards(t *testing.T, tasks *fakeStore) []string {
	t.Helper()
	cards, err := tasks.TasksByPR(context.Background(), "demo-app/demo-app", 1)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range cards {
		ids = append(ids, c.ID)
	}
	return ids
}

// Finding 224's cards: a template update card that failed before any gate
// judged its pull request, and whose failure closed it, is no person's
// close. The next pass reopens that pull request as the bot
// that closed it and files its card again; no second pull request opens,
// and the failed card closes as factoryd's, naming its successor. Once per
// pull request: a second card that fails the same way leaves the close
// standing until the template's next change.
func TestTemplateUpdateRefilesACardItsFailureClosed(t *testing.T) {
	fj, reg, _, tasks, wf := templateCardRig(t, stage15Main(), true)
	templatePass(t, reg, 1)
	first := templateCards(t, tasks)
	if len(first) != 1 {
		t.Fatalf("cards %v, want the opening pass's one", first)
	}
	failTemplateCard(t, fj, tasks, first[0], false)
	writes, logs := len(fj.writes), captureLog(t)
	templatePass(t, reg, 1)
	cards := templateCards(t, tasks)
	if len(fj.prs) != 1 || fj.prs[0].state != "open" || len(cards) != 2 || cards[1] != first[0] {
		t.Fatalf("pull requests %+v, cards %v: want #1 reopened with a second card", fj.prs, cards)
	}
	again := tasks.tasks[cards[0]]
	if again.Source != SourceTemplateUpdate || again.Status != "queued" || again.IssueNumber != 2 || !slices.Equal(wf.started, []string{first[0], again.ID}) {
		t.Fatalf("card %+v, started %v: want a queued card on issue #2 whose run started", again, wf.started)
	}
	if want := "project demo-app: template update: reopened pull request #1: card " + first[0] + " failed before any gate judged it, filed again\n"; !strings.Contains(logs.String(), want) {
		t.Fatalf("log:\n%s\nwant %q", logs, want)
	}
	if !slices.Contains(fj.writes[writes:], "PATCH /api/v1/repos/demo-app/demo-app/pulls/1 by basic factory-agent") {
		t.Fatalf("writes %q, want the bot's reopen", fj.writes[writes:])
	}
	if fj.issues[0].state != "closed" || !slices.Contains(fj.comments, "#1 by basic factory-agent: Filed again as #2.") ||
		!slices.ContainsFunc(tasks.intakeEvents, func(e IntakeEvent) bool { return e.TaskID == first[0] && e.Kind == IntakeFactoryClosed }) {
		t.Fatalf("issues %+v, comments %q, intake events %+v: want the failed card closed as factoryd's", fj.issues, fj.comments, tasks.intakeEvents)
	}
	templatePass(t, reg, 0)
	if len(templateCards(t, tasks)) != 2 || len(fj.issues) != 2 || len(fj.prs) != 1 {
		t.Fatalf("cards %v, issues %d, pull requests %d: the kept pull request has its card", templateCards(t, tasks), len(fj.issues), len(fj.prs))
	}
	failTemplateCard(t, fj, tasks, again.ID, false)
	templatePass(t, reg, 0)
	if fj.prs[0].state != "closed" || len(templateCards(t, tasks)) != 2 || len(fj.issues) != 2 ||
		!strings.Contains(logs.String(), "project demo-app: template update: waiting: #1 closed unmerged; the template's next change reopens it\n") {
		t.Fatalf("pull requests %+v, cards %v\n%s: want the second failure's close to stand", fj.prs, templateCards(t, tasks), logs)
	}
}

// A card that reached its gates was judged there, by a gate or a person:
// the close its failure made stands, and no pass reopens the
// pull request or files its card again.
func TestTemplateUpdateJudgedCloseStands(t *testing.T) {
	fj, reg, _, tasks, _ := templateCardRig(t, stage15Main(), true)
	ctx := context.Background()
	reg.TemplateUpdates(ctx)
	failTemplateCard(t, fj, tasks, templateCards(t, tasks)[0], true)
	writes, logs := len(fj.writes), captureLog(t)
	reg.TemplateUpdates(ctx)
	if len(fj.writes) != writes || fj.prs[0].state != "closed" || len(templateCards(t, tasks)) != 1 || fj.issues[0].state != "open" ||
		!strings.Contains(logs.String(), "project demo-app: template update: waiting: #1 closed unmerged; the template's next change reopens it\n") {
		t.Fatalf("writes %q, pull requests %+v, issues %+v\n%s", fj.writes[writes:], fj.prs, fj.issues, logs)
	}
}

// An open pull request whose one card failed before its gates, as a pass
// that stopped between its reopen and its filing leaves it, gets the card
// it is due from keepTemplateUpdate.
func TestTemplateUpdateKeepFilesTheDueCard(t *testing.T) {
	fj, reg, _, tasks, _ := templateCardRig(t, stage15Main(), true)
	templatePass(t, reg, 1)
	first := templateCards(t, tasks)[0]
	failTemplateCard(t, fj, tasks, first, false)
	fj.prs[0].state = "open"
	templatePass(t, reg, 1)
	if cards := templateCards(t, tasks); len(cards) != 2 || cards[1] != first || tasks.tasks[cards[0]].Status != "queued" || fj.issues[0].state != "closed" {
		t.Fatalf("cards %v, issues %+v: want the due card filed and the failed one closed", cards, fj.issues)
	}
}

// A card the policy gate refused as forbidden to agents, as it refused a
// factory pull request's before it knew one for no agent's change, failed
// by factoryd's rule, not by a verdict on the pull request: whatever cards
// came before it, the next pass reopens the pull request and files it
// once more, read from the refusal on its timeline. The card filed then is
// never refused so: when it fails, the close stands.
func TestTemplateUpdateRefilesACardRefusedAsForbiddenToAgents(t *testing.T) {
	fj, reg, _, tasks, wf := templateCardRig(t, stage15Main(), true)
	ctx := context.Background()
	reg.TemplateUpdates(ctx)
	failTemplateCard(t, fj, tasks, templateCards(t, tasks)[0], false)
	reg.TemplateUpdates(ctx)
	refused := templateCards(t, tasks)[0]
	failTemplateCard(t, fj, tasks, refused, true)
	if err := reg.Timeline.Append(ctx, refused, "final", map[string]any{"state": "failed",
		"reason": "policy: policy version 656: risk class forbidden is forbidden to agents: .forgejo/workflows/ci.yml"}); err != nil {
		t.Fatal(err)
	}
	writes, logs := len(fj.writes), captureLog(t)
	reg.TemplateUpdates(ctx)
	cards := templateCards(t, tasks)
	if len(fj.prs) != 1 || fj.prs[0].state != "open" || len(cards) != 3 || cards[1] != refused {
		t.Fatalf("pull requests %+v, cards %v: want #1 reopened with a third card", fj.prs, cards)
	}
	again := tasks.tasks[cards[0]]
	if again.Source != SourceTemplateUpdate || again.Status != "queued" || again.IssueNumber != 3 || wf.started[len(wf.started)-1] != again.ID {
		t.Fatalf("card %+v, started %v: want a queued card on issue #3 whose run started", again, wf.started)
	}
	if want := "project demo-app: template update: reopened pull request #1: card " + refused + " was refused as forbidden to agents, which a factory pull request is not, filed again\n"; !strings.Contains(logs.String(), want) {
		t.Fatalf("log:\n%s\nwant %q", logs, want)
	}
	if !slices.Contains(fj.writes[writes:], "PATCH /api/v1/repos/demo-app/demo-app/pulls/1 by basic factory-agent") {
		t.Fatalf("writes %q, want the bot's reopen", fj.writes[writes:])
	}
	if fj.issues[1].state != "closed" || !slices.Contains(fj.comments, "#2 by basic factory-agent: Filed again as #3.") ||
		!slices.ContainsFunc(tasks.intakeEvents, func(e IntakeEvent) bool { return e.TaskID == refused && e.Kind == IntakeFactoryClosed }) {
		t.Fatalf("issues %+v, comments %q, intake events %+v: want the refused card closed as factoryd's", fj.issues, fj.comments, tasks.intakeEvents)
	}
	reg.TemplateUpdates(ctx)
	if len(templateCards(t, tasks)) != 3 || len(fj.issues) != 3 || len(fj.prs) != 1 {
		t.Fatalf("cards %v, issues %d, pull requests %d: the kept pull request has its card", templateCards(t, tasks), len(fj.issues), len(fj.prs))
	}
	failTemplateCard(t, fj, tasks, again.ID, true)
	if err := reg.Timeline.Append(ctx, again.ID, "final", map[string]any{"state": "failed", "reason": "factory pull request: checks failed: the checks failed on c9"}); err != nil {
		t.Fatal(err)
	}
	reg.TemplateUpdates(ctx)
	if fj.prs[0].state != "closed" || len(templateCards(t, tasks)) != 3 || len(fj.issues) != 3 ||
		!strings.Contains(logs.String(), "project demo-app: template update: waiting: #1 closed unmerged; the template's next change reopens it\n") {
		t.Fatalf("pull requests %+v, cards %v\n%s: want the new card's failure to stand", fj.prs, templateCards(t, tasks), logs)
	}
}

// A render that changed since a card was refused as forbidden to agents
// deletes the branch its closed pull request left, and the next pass opens
// a new pull request with its card: the refused card, due one, closes as
// factoryd's, its issue naming the new pull request and card.
func TestTemplateUpdateNewPullRequestClosesTheRefusedCard(t *testing.T) {
	fj, reg, store, tasks, _ := templateCardRig(t, stage15Main(), true)
	ctx := context.Background()
	reg.TemplateUpdates(ctx)
	refused := templateCards(t, tasks)[0]
	failTemplateCard(t, fj, tasks, refused, true)
	if err := reg.Timeline.Append(ctx, refused, "final", map[string]any{"state": "failed",
		"reason": "policy: policy version 656: risk class forbidden is forbidden to agents: .forgejo/workflows/ci.yml"}); err != nil {
		t.Fatal(err)
	}
	p := store.m["demo-app"]
	p.TemplateFiles = maps.Clone(p.TemplateFiles)
	p.TemplateFiles["deploy/smoke.sh"] = "curl -f [[.Name]]\n"
	store.m["demo-app"] = p
	reg.TemplateUpdates(ctx)
	if fj.branches[TemplateUpdateBranch] != nil || len(fj.prs) != 1 || fj.issues[0].state != "open" {
		t.Fatalf("branch %v, pull requests %+v, issues %+v: want the branch deleted, nothing else yet", fj.branches[TemplateUpdateBranch], fj.prs, fj.issues)
	}
	reg.TemplateUpdates(ctx)
	cards := templateCards(t, tasks)
	if len(fj.prs) != 2 || fj.prs[1].state != "open" || len(cards) != 1 || len(fj.issues) != 2 {
		t.Fatalf("pull requests %+v, cards of #1 %v, issues %d: want #2 open with its card on issue #2", fj.prs, cards, len(fj.issues))
	}
	if fj.issues[0].state != "closed" || !slices.Contains(fj.comments, "#1 by basic factory-agent: Pull request #2 replaces #1. Its card is #2.") ||
		!slices.ContainsFunc(tasks.intakeEvents, func(e IntakeEvent) bool { return e.TaskID == refused && e.Kind == IntakeFactoryClosed }) {
		t.Fatalf("issues %+v, comments %q, intake events %+v: want the refused card closed as factoryd's", fj.issues, fj.comments, tasks.intakeEvents)
	}
}

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL): a card's
// row is inserted with its pull request; a pull request's cards come newest
// first, TaskByPR is the newest, and only a card whose status moved to
// in-review reached the gates (cardDue).
func TestPGStoreTasksByPRAndReachedReview(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	at := time.Date(2026, 10, 13, 20, 19, 0, 0, time.UTC)
	for i, c := range []struct {
		id string
		pr int64
	}{{"t-new", 9}, {"t-old", 9}, {"t-other", 10}} {
		if err := s.CreateTask(ctx, Task{ID: c.id, Kind: "agent", Status: "queued", Repository: "sf/r", Source: SourceTemplateUpdate,
			PRNumber: c.pr, CreatedAt: at.Add(-time.Duration(i) * time.Minute), Track: "direct"}); err != nil {
			t.Fatal(err)
		}
	}
	cards, err := s.TasksByPR(ctx, "sf/r", 9)
	if err != nil || len(cards) != 2 || cards[0].ID != "t-new" || cards[1].ID != "t-old" || cards[1].PRNumber != 9 {
		t.Fatalf("TasksByPR(sf/r, 9) = %+v, %v; want t-new, then t-old", cards, err)
	}
	if card, ok, err := s.TaskByPR(ctx, "sf/r", 9); err != nil || !ok || card.ID != "t-new" {
		t.Fatalf("TaskByPR(sf/r, 9) = %s, %v, %v; want the newest, t-new", card.ID, ok, err)
	}
	if err := s.MarkStarted(ctx, "t-old"); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionTask(ctx, "t-old", []string{"running"}, "in-review"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"t-old", "t-new"} {
		if err := s.TransitionTask(ctx, id, []string{"queued", "in-review"}, "failed"); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]bool{"t-old": true, "t-new": false} {
		if got, err := s.ReachedReview(ctx, id); err != nil || got != want {
			t.Errorf("ReachedReview(%s) = %v, %v; want %v", id, got, err, want)
		}
	}
}

// closeTemplateUpdate closes the card's issue as well: the close ends the
// card as an approver's would.
func TestTemplateUpdateCloseClosesCard(t *testing.T) {
	fj, reg, store, tasks, _ := templateCardRig(t, stage15Main(), true)
	ctx := context.Background()
	p := store.m["demo-app"]
	if _, err := reg.openTemplateUpdate(ctx, p, templateWant(t, p, reg), templateUpdateBody(p.Template, map[string]string{".forgejo/workflows/ci.yml": "differs", "deploy/smoke.sh": "missing"})); err != nil {
		t.Fatal(err)
	}
	repo := p.Repo()
	if len(tasks.tasks) != 1 {
		t.Fatalf("tasks %v", tasks.tasks)
	}
	for _, row := range tasks.tasks {
		if row.IssueNumber != 1 {
			t.Fatalf("card %+v, want issue #1", row)
		}
	}
	c, err := reg.closeTemplateUpdate(ctx, reg.Forgejo.As(reg.ProjectsUser, reg.Forgejo.ProjectsToken), repo, 1, "main's files equal the template's")
	if err != nil {
		t.Fatal(c, err)
	}
	if !slices.Equal(fj.closedIssues, []int64{1}) || fj.issues[0].state != "closed" {
		t.Fatalf("closed issues %v, issues %+v", fj.closedIssues, fj.issues)
	}
	comments := []string{"#1 by basic factory-agent: Closing pull request #1: main's files equal the template's. This card ends with it.",
		"#1 by basic factory-agent: Closing this pull request: main's files equal the template's."}
	if fj.prs[0].state != "closed" || !slices.Equal(fj.comments, comments) {
		t.Fatalf("pull request %+v, comments %q; want %q", fj.prs[0], fj.comments, comments)
	}
	want := []string{"PATCH /api/v1/repos/demo-app/demo-app/issues/1 by basic factory-agent",
		"POST /api/v1/repos/demo-app/demo-app/issues/1/comments by basic factory-agent",
		"DELETE /api/v1/repos/factory-projects/demo-app/branches/factory/template-update by token projects-tok",
		"PATCH /api/v1/repos/demo-app/demo-app/pulls/1 by token projects-tok"}
	if got := fj.writes[len(fj.writes)-4:]; !slices.Equal(got, want) {
		t.Fatalf("writes %q\nwant %q: the card closes first, then the comment comes before the branch's delete and the pull request's close", got, want)
	}
}

// A comment Forgejo refuses leaves the pull request open, so the next call
// still finds it and ends it with its one comment.
func TestTemplateUpdateCommentsBeforeItCloses(t *testing.T) {
	fj, reg, store, _, _ := templateCardRig(t, stage15Main(), false)
	ctx := context.Background()
	p := store.m["demo-app"]
	if _, err := reg.openTemplateUpdate(ctx, p, templateWant(t, p, reg), templateUpdateBody(p.Template, map[string]string{".forgejo/workflows/ci.yml": "differs"})); err != nil {
		t.Fatal(err)
	}
	f := reg.Forgejo.As(reg.ProjectsUser, reg.Forgejo.ProjectsToken)
	fj.failNext = true
	if _, err := reg.closeTemplateUpdate(ctx, f, p.Repo(), 1, "main's files equal the template's"); err == nil {
		t.Fatal("the refused comment ended the close without an error")
	}
	if fj.prs[0].state != "open" || len(fj.comments) != 0 {
		t.Fatalf("after the refused comment: pull request %q, comments %q; want open and none", fj.prs[0].state, fj.comments)
	}
	if _, err := reg.closeTemplateUpdate(ctx, f, p.Repo(), 1, "main's files equal the template's"); err != nil {
		t.Fatal(err)
	}
	want := []string{"#1 by basic factory-agent: Closing this pull request: main's files equal the template's."}
	if fj.prs[0].state != "closed" || !slices.Equal(fj.comments, want) {
		t.Fatalf("after the retry: pull request %q, comments %q; want closed and %q", fj.prs[0].state, fj.comments, want)
	}
}

// A close Forgejo refuses after the comment, at the branch's delete or at
// the pull request's close, fails the call: the next call posts no second
// comment and closes the pull request.
func TestTemplateUpdateCommentsOnceWhenTheCloseFails(t *testing.T) {
	for _, step := range []string{"the branch's delete", "the pull request's close"} {
		fj, reg, store, _, _ := templateCardRig(t, stage15Main(), false)
		ctx := context.Background()
		p := store.m["demo-app"]
		if _, err := reg.openTemplateUpdate(ctx, p, templateWant(t, p, reg), templateUpdateBody(p.Template, map[string]string{".forgejo/workflows/ci.yml": "differs"})); err != nil {
			t.Fatal(err)
		}
		f := reg.Forgejo.As(reg.ProjectsUser, reg.Forgejo.ProjectsToken)
		fj.failDelete, fj.failClose = step == "the branch's delete", step == "the pull request's close"
		want := []string{"#1 by basic factory-agent: Closing this pull request: main's files equal the template's."}
		if _, err := reg.closeTemplateUpdate(ctx, f, p.Repo(), 1, "main's files equal the template's"); err == nil {
			t.Fatalf("%s refused: the close ended without an error", step)
		}
		if !slices.Equal(fj.comments, want) {
			t.Fatalf("%s refused: comments %q, want %q", step, fj.comments, want)
		}
		if _, err := reg.closeTemplateUpdate(ctx, f, p.Repo(), 1, "main's files equal the template's"); err != nil {
			t.Fatalf("%s refused, the next call: %v", step, err)
		}
		if fj.prs[0].state != "closed" || !slices.Equal(fj.comments, want) {
			t.Errorf("%s refused, after the next call: pull request %q, comments %q; want closed and %q once", step, fj.prs[0].state, fj.comments, want)
		}
	}
}

// The close of a template update's card is factoryd's recorded close,
// its comment saying why, and confirmed: the bot's close of the issue ends
// the card (issueClosed). On a project without agents the card is human,
// and factory-projects' close of the pull request ends it (endPRCard)
// with no second comment on its issue.
func TestTemplateUpdateCloseRecordsItsIntent(t *testing.T) {
	fj, reg, store, tasks, wf := templateCardRig(t, stage15Main(), true)
	ctx := context.Background()
	p := store.m["demo-app"]
	if _, err := reg.openTemplateUpdate(ctx, p, templateWant(t, p, reg), templateUpdateBody(p.Template, map[string]string{".forgejo/workflows/ci.yml": "differs"})); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.closeTemplateUpdate(ctx, reg.Forgejo.As(reg.ProjectsUser, reg.Forgejo.ProjectsToken), p.Repo(), 1, "main's files equal the template's"); err != nil {
		t.Fatal(err)
	}
	var card Task
	for _, row := range tasks.tasks {
		card = row
	}
	const comment = "Closing pull request #1: main's files equal the template's. This card ends with it."
	i := slices.IndexFunc(tasks.intakeEvents, func(e IntakeEvent) bool { return e.Kind == IntakeFactoryClosed })
	if i < 0 || tasks.intakeEvents[i].TaskID != card.ID || tasks.intakeEvents[i].CommentID != 1 || tasks.intakeEvents[i].Body != comment ||
		!tasks.confirmedCloses[[2]any{card.ID, int64(1)}] {
		t.Fatalf("intake events %+v, confirmed %v; want card %s's close of #1 recorded with %q and confirmed", tasks.intakeEvents, tasks.confirmedCloses, card.ID, comment)
	}
	onIssue := func() []string {
		return slices.DeleteFunc(slices.Clone(fj.comments), func(c string) bool { return !strings.Contains(c, "This card ends") })
	}
	if want := []string{"#1 by basic factory-agent: " + comment}; !slices.Equal(onIssue(), want) {
		t.Fatalf("the issue's comments %q, want %q", onIssue(), want)
	}

	card.Kind, card.Status = "human", "waiting-human"
	tasks.tasks[card.ID] = card
	in := &Intake{Store: tasks, Forgejo: reg.Forgejo, Workflows: wf, BotUser: "factory-agent", Timeline: reg.Timeline}
	if err := in.prDecided(ctx, card, 1, false, "factory-projects", ViaWebhook); err != nil {
		t.Fatal(err)
	}
	if got := tasks.tasks[card.ID].Status; got != "closed" || !slices.Equal(onIssue(), []string{"#1 by basic factory-agent: " + comment}) {
		t.Fatalf("human card %s, the issue's comments %q; want closed and the one comment", got, onIssue())
	}
}

// the rendered files of templateRig's template
const (
	renderedCI    = "image: git.aisoftwarefactory.world/demo-app/demo-app\nsmoke: demo-app-smoke\n"
	renderedSmoke = "curl demo-app\n"
)

// a main seeded in Stage 15: its ci.yml has no smoke job, deploy/ no
// smoke.sh; its AGENTS.md and code are its own
func stage15Main() map[string]string {
	return map[string]string{
		".forgejo/workflows/ci.yml": "image: git.aisoftwarefactory.world/demo-app/demo-app\n", ".forgejo/workflows/pr.yml": "name: pr\n",
		"deploy/base/kustomization.yaml": "resources: []\n", "deploy/staging/kustomization.yaml": "namespace: demo-staging\n",
		"AGENTS.md": "# demo-app, our own words\n", "cmd/server/main.go": "package main // ours\n",
	}
}

// the pull request's change: the paths whose branch content differs from
// main's, with the branch's content
func (s *templateForgejo) proposed(branch string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for _, p := range changed(s.main, s.branches[branch]) {
		out[p] = s.branches[branch][p]
	}
	return out
}

func templateBody(lines ...string) string {
	return "Template ts-go, rendered for this project as registration seeds it, differs from main in these files:\n\n" + strings.Join(lines, "") +
		"\nfactoryd keeps this pull request to the template every hour and closes it once main equals it. It is a card: factoryd filed one for it, whose gates an approver's approval passes and whose merge merges this pull request.\n"
}

// A main without the smoke job gets one pull request from factory-projects'
// fork with exactly ci.yml and deploy/smoke.sh, by factory-projects; its
// own AGENTS.md and code stay out.
func TestTemplateUpdateOpensOnePullRequest(t *testing.T) {
	fj, reg, _ := templateRig(t, stage15Main())
	logs := captureLog(t)
	templatePass(t, reg, 0) // the rig keeps no card store
	want := map[string]string{".forgejo/workflows/ci.yml": renderedCI, "deploy/smoke.sh": renderedSmoke}
	if got := fj.proposed(TemplateUpdateBranch); !reflect.DeepEqual(got, want) {
		t.Errorf("proposed %q\nwant %q", got, want)
	}
	if !slices.Equal(fj.written, []string{".forgejo/workflows/ci.yml", "deploy/smoke.sh"}) {
		t.Errorf("written %v", fj.written)
	}
	if len(fj.prs) != 1 || fj.prs[0].head != TemplateUpdateBranch || fj.prs[0].state != "open" ||
		fj.prs[0].body != templateBody("- `.forgejo/workflows/ci.yml`: differs\n", "- `deploy/smoke.sh`: missing\n") {
		t.Errorf("pull requests %+v", fj.prs)
	}
	for _, w := range fj.writes {
		if !strings.HasSuffix(w, " by token projects-tok") {
			t.Errorf("write not by factory-projects: %s", w)
		}
	}
	if !strings.Contains(logs.String(), "project demo-app: template update: created pull request #1: .forgejo/workflows/ci.yml, deploy/smoke.sh\n") {
		t.Errorf("log:\n%s", logs)
	}
}

// A main without deploy/ gets the template's whole deploy/.
func TestTemplateUpdateAddsMissingDeploy(t *testing.T) {
	fj, reg, _ := templateRig(t, map[string]string{".forgejo/workflows/ci.yml": renderedCI, ".forgejo/workflows/pr.yml": "name: pr\n", "main.go": "package main\n"})
	reg.TemplateUpdates(context.Background())
	want := map[string]string{"deploy/smoke.sh": renderedSmoke, "deploy/base/kustomization.yaml": "resources: []\n", "deploy/staging/kustomization.yaml": "namespace: demo-staging\n"}
	if got := fj.proposed(TemplateUpdateBranch); !reflect.DeepEqual(got, want) {
		t.Errorf("proposed %q\nwant %q", got, want)
	}
	if len(fj.prs) != 1 || fj.prs[0].body != templateBody("- `deploy/base/kustomization.yaml`: deploy/ missing\n",
		"- `deploy/smoke.sh`: deploy/ missing\n", "- `deploy/staging/kustomization.yaml`: deploy/ missing\n") {
		t.Errorf("pull requests %+v", fj.prs)
	}
}

// A file of factory/ the template gained after the seed comes once, when
// main lacks it, and a main that has its own keeps it: the project owns it.
func TestTemplateUpdateBringsAMissingFactoryFile(t *testing.T) {
	for name, tc := range map[string]struct {
		update string
		want   map[string]string
		body   string
	}{
		"missing": {"", map[string]string{"factory/update.yaml": "list: [node, factory/update.mjs, list]\n"},
			templateBody("- `factory/update.yaml`: missing\n")},
		"its own": {"list: [make, list]\n", nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			main := stage15Main()
			main[".forgejo/workflows/ci.yml"], main["deploy/smoke.sh"] = renderedCI, "curl demo-app && authenticated_write\n"
			if tc.update != "" {
				main["factory/update.yaml"] = tc.update
			}
			fj, reg, store := templateRig(t, main)
			p := store.m["demo-app"]
			p.TemplateFiles["factory/update.yaml"] = "list: [node, factory/update.mjs, list]\n"
			store.m["demo-app"] = p
			reg.TemplateUpdates(context.Background())
			if tc.want == nil {
				if len(fj.writes) != 0 || fj.branches != nil || len(fj.prs) != 0 {
					t.Errorf("writes %v, fork %v, pull requests %+v", fj.writes, fj.branches, fj.prs)
				}
				return
			}
			if got := fj.proposed(TemplateUpdateBranch); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("proposed %q, want %q", got, tc.want)
			}
			if len(fj.prs) != 1 || fj.prs[0].body != tc.body {
				t.Errorf("pull requests %+v", fj.prs)
			}
		})
	}
}

// A main equal to the render gets nothing: no fork, no write. Its own
// deploy/smoke.sh, which the card that owns deploy/ filled, stays its own.
func TestTemplateUpdateLeavesEqualMain(t *testing.T) {
	main := stage15Main()
	main[".forgejo/workflows/ci.yml"], main["deploy/smoke.sh"] = renderedCI, "curl demo-app && authenticated_write\n"
	fj, reg, _ := templateRig(t, main)
	logs := captureLog(t)
	reg.TemplateUpdates(context.Background())
	if len(fj.writes) != 0 || fj.branches != nil {
		t.Errorf("writes %v, fork %v", fj.writes, fj.branches)
	}
	if !strings.Contains(logs.String(), "project demo-app: template update: no change\n") {
		t.Errorf("log:\n%s", logs)
	}
}

// A second pass with the pull request open after the template changed and
// main moved merges main in and brings the branch to the new render: ci.yml
// back to main's, smoke.sh the new one, and what someone else put on the
// branch back to main's; no second pull request. A third pass writes
// nothing.
func TestTemplateUpdateKeepsItsPullRequest(t *testing.T) {
	fj, reg, store := templateRig(t, stage15Main())
	ctx := context.Background()
	reg.TemplateUpdates(ctx)
	p := store.m["demo-app"]
	p.TemplateFiles = maps.Clone(p.TemplateFiles)
	p.TemplateFiles[".forgejo/workflows/ci.yml"], p.TemplateFiles["deploy/smoke.sh"] = "image: [[.Image]]\n", "curl -f [[.Name]]\n"
	store.m["demo-app"] = p
	fj.main["cmd/server/main.go"] = "package main // ours, later\n"
	fj.branches[TemplateUpdateBranch]["README.md"], fj.branches[TemplateUpdateBranch]["AGENTS.md"] = "planted\n", "# planted\n"
	logs := captureLog(t)
	reg.TemplateUpdates(ctx)
	if got, want := fj.proposed(TemplateUpdateBranch), map[string]string{"deploy/smoke.sh": "curl -f demo-app\n"}; !reflect.DeepEqual(got, want) {
		t.Errorf("proposed %q\nwant %q", got, want)
	}
	if len(fj.prs) != 1 || fj.prs[0].state != "open" || fj.prs[0].body != templateBody("- `deploy/smoke.sh`: missing\n") {
		t.Errorf("pull requests %+v", fj.prs)
	}
	if !strings.Contains(logs.String(), "project demo-app: template update: updated pull request #1: .forgejo/workflows/ci.yml, AGENTS.md, deploy/smoke.sh, README.md\n") {
		t.Errorf("log:\n%s", logs)
	}
	writes := len(fj.writes)
	reg.TemplateUpdates(ctx)
	if len(fj.writes) != writes || len(fj.prs) != 1 {
		t.Errorf("a pass with nothing to change wrote %v", fj.writes[writes:])
	}
}

// Files on main that now equal the render close the open pull request:
// the bot's comment comes first, then its branch goes, then the close, so
// a failed comment leaves the pull request open for the next pass.
func TestTemplateUpdateClosesWhenMainEquals(t *testing.T) {
	fj, reg, _ := templateRig(t, stage15Main())
	ctx := context.Background()
	reg.TemplateUpdates(ctx)
	fj.main[".forgejo/workflows/ci.yml"] = renderedCI
	fj.main["deploy/smoke.sh"] = renderedSmoke
	writes, logs := len(fj.writes), captureLog(t)
	reg.TemplateUpdates(ctx)
	if want := []string{"POST /api/v1/repos/demo-app/demo-app/issues/1/comments by basic factory-agent",
		"DELETE /api/v1/repos/factory-projects/demo-app/branches/factory/template-update by token projects-tok",
		"PATCH /api/v1/repos/demo-app/demo-app/pulls/1 by token projects-tok"}; !slices.Equal(fj.writes[writes:], want) {
		t.Errorf("writes %q\nwant %q", fj.writes[writes:], want)
	}
	if fj.prs[0].state != "closed" || fj.branches[TemplateUpdateBranch] != nil {
		t.Errorf("pull request %+v, branch %v", fj.prs[0], fj.branches[TemplateUpdateBranch])
	}
	if want := []string{"#1 by basic factory-agent: Closing this pull request: main's files equal the template's."}; !slices.Equal(fj.comments, want) {
		t.Errorf("comments %q", fj.comments)
	}
	if !strings.Contains(logs.String(), "project demo-app: template update: closed pull request #1: main's files equal the template's\n") {
		t.Errorf("log:\n%s", logs)
	}
}

// A main that changes a file the branch changes, the template unchanged,
// conflicts with it: the pass closes the pull request, and the next pass
// opens a new one from main. A branch a merged pull request left is
// deleted, and the pass after opens the new pull request.
func TestTemplateUpdateStartsAnew(t *testing.T) {
	fj, reg, store := templateRig(t, stage15Main())
	ctx := context.Background()
	reg.TemplateUpdates(ctx)
	fj.main[".forgejo/workflows/ci.yml"] = "image: by hand\n"
	reg.TemplateUpdates(ctx)
	if want := []string{"#1 by basic factory-agent: Closing this pull request: main conflicts with its branch, and the next pass opens it anew from main."}; fj.prs[0].state != "closed" || len(fj.prs) != 1 || fj.branches[TemplateUpdateBranch] != nil || !slices.Equal(fj.comments, want) {
		t.Fatalf("pull requests %+v, comments %q", fj.prs, fj.comments)
	}
	reg.TemplateUpdates(ctx)
	if got, want := fj.proposed(TemplateUpdateBranch), map[string]string{".forgejo/workflows/ci.yml": renderedCI, "deploy/smoke.sh": renderedSmoke}; len(fj.prs) != 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("pull requests %+v, proposed %q", fj.prs, got)
	}
	// an approver merges #2; Forgejo keeps its branch
	for path, c := range fj.proposed(TemplateUpdateBranch) {
		fj.main[path] = c
	}
	fj.closePR(2, true)
	p := store.m["demo-app"]
	p.TemplateFiles = maps.Clone(p.TemplateFiles)
	p.TemplateFiles[".forgejo/workflows/ci.yml"] = "image: [[.Image]]\n"
	store.m["demo-app"] = p
	logs := captureLog(t)
	reg.TemplateUpdates(ctx)
	if len(fj.prs) != 2 || fj.branches[TemplateUpdateBranch] != nil ||
		!strings.Contains(logs.String(), "template update: waiting: deleted the branch factory-projects/demo-app:factory/template-update a closed pull request left; the next pass opens a new one\n") {
		t.Fatalf("pull requests %+v, branch %v\n%s", fj.prs, fj.branches[TemplateUpdateBranch], logs)
	}
	reg.TemplateUpdates(ctx)
	if got, want := fj.proposed(TemplateUpdateBranch), map[string]string{".forgejo/workflows/ci.yml": "image: git.aisoftwarefactory.world/demo-app/demo-app\n"}; len(fj.prs) != 3 || !reflect.DeepEqual(got, want) {
		t.Errorf("pull requests %+v, proposed %q", fj.prs, got)
	}
}

// An approver's close stands while the branch holds the
// render; no pass deletes or reopens it. A change of the render deletes the
// branch, and the next pass opens a new pull request.
func TestTemplateUpdateRespectsAClose(t *testing.T) {
	fj, reg, store := templateRig(t, stage15Main())
	ctx := context.Background()
	reg.TemplateUpdates(ctx)
	fj.closePR(1, false)
	writes, logs := len(fj.writes), captureLog(t)
	reg.TemplateUpdates(ctx)
	reg.TemplateUpdates(ctx)
	if len(fj.writes) != writes || len(fj.prs) != 1 || fj.branches[TemplateUpdateBranch] == nil ||
		strings.Count(logs.String(), "project demo-app: template update: waiting: #1 closed unmerged; the template's next change reopens it\n") != 2 {
		t.Fatalf("writes %v, pull requests %+v\n%s", fj.writes[writes:], fj.prs, logs)
	}
	p := store.m["demo-app"]
	p.TemplateFiles = maps.Clone(p.TemplateFiles)
	p.TemplateFiles["deploy/smoke.sh"] = "curl -f [[.Name]]\n"
	store.m["demo-app"] = p
	reg.TemplateUpdates(ctx)
	if fj.branches[TemplateUpdateBranch] != nil || len(fj.prs) != 1 {
		t.Fatalf("branch %v, pull requests %+v", fj.branches[TemplateUpdateBranch], fj.prs)
	}
	reg.TemplateUpdates(ctx)
	if got, want := fj.proposed(TemplateUpdateBranch), map[string]string{".forgejo/workflows/ci.yml": renderedCI, "deploy/smoke.sh": "curl -f demo-app\n"}; len(fj.prs) != 2 || fj.prs[1].state != "open" || !reflect.DeepEqual(got, want) {
		t.Errorf("pull requests %+v, proposed %q", fj.prs, got)
	}
}
