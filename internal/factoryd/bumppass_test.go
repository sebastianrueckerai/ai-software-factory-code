package factoryd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// The update pass runs the project's commands at main in the update pod, commits the changed
// files on the bot's fork at the new card's branch and copies what they add into the store before
// the pull request opens. It files the routine's agent card with the pull request on its row.
func TestRoutineRunBumpFilesTheCardOfItsPullRequest(t *testing.T) {
	b := newBumpRun(t, bumped)
	res, err := b.r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue})
	if err != nil {
		t.Fatal(err)
	}
	card := onlyTask(t, b.store)
	// a link to a host the repository's text may not name is defanged; the
	// card's text is the lookup's report alone, with no routine brief
	text := strings.Replace(strings.TrimSpace(bumped.text), "https://ghcr.io/", "hxxps://ghcr[.]io/", 1)
	if card.Kind != "agent" || card.Source != SourceBump || card.PRNumber != 2400 || card.IssueNumber != 71 || card.Track != policy.TrackDirect ||
		card.Objective != "Update the fixed versions of outside software every week\n\n"+text {
		t.Fatalf("card %+v", card)
	}
	if want := (RoutineRunResult{Outcome: "filed", Note: "moved node v24.22.2 → v24.22.3", TaskID: card.ID, Issue: 71}); res.Bump == nil ||
		!reflect.DeepEqual(res.Bump.Card, BumpFiled{TaskID: card.ID, Issue: 71, PR: 2400, Moves: bumped.units}) || res.Outcome != want.Outcome || res.Note != want.Note || res.TaskID != want.TaskID || res.Issue != want.Issue {
		t.Errorf("result %+v, want %+v with the combined card for the loop", res, want)
	}
	if summary := "Summary: The factory's update moved 1 unit in this card's pull request. Its checks and review judge it, and no agent works on it. When a check still fails after one re-run, the factory closes the pull request.\n"; len(b.issues.issues) != 1 || !strings.Contains(b.issues.issues[0], summary) {
		t.Errorf("issues %q, want the summary %q", b.issues.issues, summary)
	}
	if !slices.Equal(b.wf.started, []string{card.ID}) {
		t.Errorf("started %v, want the card's run", b.wf.started)
	}
	branch := "factory/" + card.ID
	if len(b.forge.commits) != 1 || b.forge.commits[0]["branch"] != "main" || b.forge.commits[0]["new_branch"] != branch {
		t.Fatalf("commits %v, want one on the fork's main into %s", b.forge.commits, branch)
	}
	got := map[string]string{}
	for _, f := range b.forge.commits[0]["files"].([]any) {
		f := f.(map[string]any)
		content, _ := base64.StdEncoding.DecodeString(f["content"].(string))
		got[f["path"].(string)] = f["operation"].(string) + " " + f["sha"].(string) + " " + string(content)
	}
	if want := map[string]string{"upstream-files.txt": "update blob-upstream-files.txt " + bumped.files["upstream-files.txt"], "go.mod": "update blob-go.mod " + bumped.files["go.mod"]}; !maps.Equal(got, want) {
		t.Errorf("committed %v, want %v", got, want)
	}
	if len(b.forge.pulls) != 1 || b.forge.pulls[0]["head"] != "factory-agent:"+branch || b.forge.pulls[0]["base"] != "main" ||
		b.forge.pulls[0]["title"] != "Update the fixed versions of outside software every week" || b.forge.pulls[0]["body"] != text {
		t.Errorf("pulls %v", b.forge.pulls)
	}
	if len(b.forge.patches) != 1 || b.forge.patches[0]["body"] != text+"\n\nCloses #71\n\nOpened by the factory for card #71." {
		t.Errorf("the pull request's body names no card: %v", b.forge.patches)
	}
	// the copy gets the head's lists and main's scripts
	for key, want := range map[string]string{"upstream-files.txt": bumped.files["upstream-files.txt"], "go.mod": bumped.files["go.mod"],
		"go.sum": "main's go.sum\n", "upstream-copy": "main's scripts/upstream-copy\n", "upstream-files": "main's scripts/upstream-files\n"} {
		if b.copied[key] != want {
			t.Errorf("the copy's %s = %q, want %q", key, b.copied[key], want)
		}
	}
	// after the copy the store answers for the new pin, before the pull
	// request opens
	at := func(entry string) int { return slices.Index(b.log, entry) }
	read := "HEAD /api/packages/upstream/generic/node/v24.22.3/node-v24.22.3-linux-x64.tar.xz"
	if !(at("update pod") >= 0 && at("update pod") < at("copy pod") && at("copy pod") < at(read) && at(read) < at("POST "+codeRepoAPI+"/pulls")) {
		t.Errorf("log %q: want the update, the copy, the store's answer for the new pin, then the pull request", b.log)
	}
	// the combined card's update moves every unit, with no pin refused
	if !slices.Equal(b.only, []string{""}) || !slices.Equal(b.refused, []string{"{}"}) {
		t.Errorf("names %q, refused %q: want every unit and none refused", b.only, b.refused)
	}
	if run := b.store.routineRuns[codeProject+"/weekly-bump"][0]; run.Outcome != "filed" || run.TaskID != card.ID || run.Note != "moved node v24.22.2 → v24.22.3" {
		t.Errorf("run %+v: want it filed with the card and the unit it moved in its note", run)
	}
}

// An update that moves no unit files nothing and copies nothing.
func TestRoutineRunBumpWithNoMoveFilesNothing(t *testing.T) {
	b := newBumpRun(t, updated{})
	res, err := b.r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue})
	if err != nil {
		t.Fatal(err)
	}
	if want := (RoutineRunResult{Outcome: "no change", Note: "no unit moved"}); res != want {
		t.Errorf("result %+v, want %+v", res, want)
	}
	if len(b.store.tasks) != 0 || len(b.forge.pulls) != 0 || slices.Contains(b.log, "copy pod") {
		t.Errorf("tasks %v, pulls %v, log %q: want nothing filed or copied", b.store.tasks, b.forge.pulls, b.log)
	}
}

// A card whose filing fails takes its pull request and branch with it: no
// pull request stands without a card to answer its checks.
func TestRoutineRunBumpClosesThePullRequestOfACardItCouldNotFile(t *testing.T) {
	b := newBumpRun(t, bumped)
	b.store.createFails = 1
	_, err := b.r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue})
	if err == nil {
		t.Fatal("no error")
	}
	if len(b.forge.patches) != 1 || b.forge.patches[0]["state"] != "closed" {
		t.Errorf("patches %v, want the pull request closed", b.forge.patches)
	}
	// the branch is deleted before the commit, so a retry starts from main,
	// and again with the pull request
	branch := "factory/" + bumpTaskID(codeProject, "weekly-bump", 1, "")
	if !slices.Equal(b.forge.deleted, []string{branch, branch}) {
		t.Errorf("deleted %v, want the card's branch %s twice", b.forge.deleted, branch)
	}
}

// A workflow file the pod hands back is refused for good: the pod's answer
// is data, and no update changes a workflow directory.
func TestRoutineRunUpdateRefusesAWorkflowFile(t *testing.T) {
	res := bumped
	res.files = maps.Clone(bumped.files)
	res.files[".forgejo/workflows/pr.yml"] = "on: push\n"
	b := newBumpRun(t, res)
	_, err := b.r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue})
	if !isTerminal(err) || !strings.Contains(err.Error(), "the update changed .forgejo/workflows/pr.yml under .forgejo/, which no update changes: the apply command leaves .forgejo/ as it is") || len(b.forge.commits) != 0 {
		t.Errorf("err %v, commits %v", err, b.forge.commits)
	}
}

// The pins of gosec and crane, as the weekly bump moves them, and the
// lines main's scripts print when the store does not take their copies.
const (
	gosecLine  = "gosec v2.30.1 gosec_2.30.1_linux_amd64.tar.gz https://github.com/securego/gosec/releases/download/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz 5e3f43c2a1e3b2f8b0c6d0e4a2a1b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4\n"
	craneLine  = "crane v0.22.2 go-containerregistry_Linux_x86_64.tar.gz https://github.com/google/go-containerregistry/releases/download/v0.22.2/go-containerregistry_Linux_x86_64.tar.gz 0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda1\n"
	gosecPath  = "/api/packages/upstream/generic/gosec/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz"
	cranePath  = "/api/packages/upstream/generic/crane/v0.22.2/go-containerregistry_Linux_x86_64.tar.gz"
	copyFailed = "upstream-files: https://github.com/securego/gosec/releases/download/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz: the upload failed\n" +
		"upstream-files: https://github.com/google/go-containerregistry/releases/download/v0.22.2/go-containerregistry_Linux_x86_64.tar.gz: the upload failed\n" +
		"finding: upstream-files: https://github.com/securego/gosec/releases/download/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz: the upload failed\n" +
		"finding: upstream-files: https://github.com/google/go-containerregistry/releases/download/v0.22.2/go-containerregistry_Linux_x86_64.tar.gz: the upload failed\n"
)

// A group moves only when the store holds the copy of each new pin. The lookup runs again
// with the refused groups held, and the pull request carries the second lookup's files, text and the copy's findings.
func TestRoutineRunBumpHoldsTheGroupsWhoseCopiesTheStoreLacks(t *testing.T) {
	node := bumped.files["upstream-files.txt"]
	nodeMove := bumped.units[0]
	first := updated{files: map[string]string{"upstream-files.txt": gosecLine + craneLine + node},
		units: []Move{{Group: "gosec v2.30.0", From: "v2.30.0", To: "v2.30.1"}, {Group: "crane v0.22.1", From: "v0.22.1", To: "v0.22.2"}, nodeMove}}
	second := updated{files: map[string]string{"upstream-files.txt": node}, units: []Move{nodeMove}, text: "Moved:\n- node v24.22.2 → v24.22.3\n"}
	b := newBumpRun(t, first, second)
	b.copyLog = []string{copyFailed}
	b.forge.lacks[gosecPath], b.forge.lacks[cranePath] = true, true
	if _, err := b.RoutineRun(t); err != nil {
		t.Fatal(err)
	}
	if want := []string{"{}", `{"crane/v0.22.2/go-containerregistry_Linux_x86_64.tar.gz":"the copy before the pull request did not make it",` +
		`"gosec/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz":"the copy before the pull request did not make it"}`}; !slices.Equal(b.refused, want) {
		t.Errorf("refused %q, want %q: the second lookup refuses the two new pins the store lacks, not node's", b.refused, want)
	}
	if want := []string{"update pod", "copy pod", "update pod", "copy pod", "POST " + codeRepoAPI + "/pulls"}; !slices.Equal(slices.DeleteFunc(slices.Clone(b.log), func(e string) bool {
		return e != "update pod" && e != "copy pod" && e != "POST "+codeRepoAPI+"/pulls"
	}), want) {
		t.Errorf("log %q, want %q", b.log, want)
	}
	if b.copied["upstream-files.txt"] != node {
		t.Errorf("the second copy got %q, want the second lookup's list", b.copied["upstream-files.txt"])
	}
	head := strings.TrimSpace(second.text) + "\n\nThe copy into the store before the checks could not copy:\n- "
	if len(b.forge.pulls) != 1 || !strings.HasPrefix(b.forge.pulls[0]["body"].(string), head) || strings.Count(b.forge.pulls[0]["body"].(string), "\n- ") != 1+2 {
		t.Errorf("pulls %v, want the second lookup's text and the first copy's two findings", b.forge.pulls)
	}
	got := ""
	for _, f := range b.forge.commits[0]["files"].([]any) {
		if f := f.(map[string]any); f["path"] == "upstream-files.txt" {
			content, _ := base64.StdEncoding.DecodeString(f["content"].(string))
			got = string(content)
		}
	}
	if got != node {
		t.Errorf("committed %q, want the second lookup's list", got)
	}
}

// When the store lacks the only new pin after the copy, the second run of
// the update moves nothing: the run ends with no change, and its note
// names the refused pin with why and the copy's findings.
func TestRoutineRunBumpWhoseOnlyNewPinTheStoreLacksNamesIt(t *testing.T) {
	b := newBumpRun(t, updated{files: map[string]string{"upstream-files.txt": gosecLine}, units: []Move{{Group: "gosec v2.30.0", From: "v2.30.0", To: "v2.30.1"}}}, updated{})
	b.copyLog = []string{"upstream-files: https://github.com/securego/gosec/releases/download/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz: the upload failed\nfinding: upstream-files: https://github.com/securego/gosec/releases/download/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz: the upload failed\n"}
	b.forge.lacks[gosecPath] = true
	res, err := b.RoutineRun(t)
	if err != nil {
		t.Fatal(err)
	}
	note := "no unit moved. The store lacks these new pins after the copy, so their units stay: " +
		"gosec/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz (the copy before the pull request did not make it). " +
		"The copy's findings: upstream-files: https://github.com/securego/gosec/releases/download/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz: the upload failed."
	if want := (RoutineRunResult{Outcome: "no change", Note: note}); res != want {
		t.Errorf("result %+v, want %+v", res, want)
	}
	if run := b.store.routineRuns[codeProject+"/weekly-bump"][0]; run.Outcome != "no change" || run.Note != note {
		t.Errorf("run %+v: want its record to name the refused pin", run)
	}
	if len(b.forge.pulls) != 0 || len(b.refused) != 2 {
		t.Errorf("pulls %v, refused %q: want no pull request and two lookups", b.forge.pulls, b.refused)
	}
}

// A store that does not answer for a new pin after the copy fails the run
// with its answer, and no pull request opens.
func TestRoutineRunBumpWhoseStoreDoesNotAnswerOpensNothing(t *testing.T) {
	b := newBumpRun(t, bumped)
	b.forge.storeCode = http.StatusBadGateway
	b.r.sleep = func(context.Context, time.Duration) error { return nil }
	_, err := b.RoutineRun(t)
	if err == nil || !strings.HasPrefix(err.Error(), "the store did not answer for generic/node/v24.22.3/node-v24.22.3-linux-x64.tar.xz after the copy, in 3 tries: ") || len(b.forge.pulls) != 0 {
		t.Errorf("err %v, pulls %v: want the store's answer and no pull request", err, b.forge.pulls)
	}
}

// A copy that fails as a whole moves no pin: the routine's run fails with
// why, and no pull request opens.
func TestRoutineRunBumpWhoseCopyFailsOpensNothing(t *testing.T) {
	b := newBumpRun(t, bumped)
	podKube(b.r.Upstream).run = func(secret map[string]string) (string, int32) {
		if _, update := secret["list"]; !update {
			return "crane: command not found\n", 127
		}
		return updateLog(t, bumped), 0
	}
	_, err := b.RoutineRun(t)
	if err == nil || !strings.HasPrefix(err.Error(), "the copy into the store before the pull request: the upstream copy pod failed with exit 127") || len(b.forge.pulls) != 0 {
		t.Errorf("err %v, pulls %v: want the copy's failure and no pull request", err, b.forge.pulls)
	}
}

// A store that lacks a new pin after the copy of each of bumpRounds runs
// of the update moves nothing: the run fails with the pin, why and the
// copies' findings, and no pull request opens.
func TestRoutineRunBumpWhoseCopiesKeepFailingOpensNothing(t *testing.T) {
	var results []updated
	var logs []string
	for _, v := range []string{"v24.22.3", "v24.22.4"} {
		results = append(results, updated{files: map[string]string{"upstream-files.txt": "node " + v + " node-" + v + "-linux-x64.tar.xz https://nodejs.org/dist/" + v + "/node-" + v + "-linux-x64.tar.xz " + strings.Repeat("a", 64) + "\n"},
			units: []Move{{Group: "node v24.22.2", From: "v24.22.2", To: v}}})
		logs = append(logs, "finding: upstream-files: https://nodejs.org/dist/"+v+"/node-"+v+"-linux-x64.tar.xz: the upload failed\n")
	}
	b := newBumpRun(t, results[0], results[1:]...)
	b.copyLog = logs
	b.forge.lacks["/api/packages/upstream/generic/node/v24.22.3/node-v24.22.3-linux-x64.tar.xz"] = true
	b.forge.lacks["/api/packages/upstream/generic/node/v24.22.4/node-v24.22.4-linux-x64.tar.xz"] = true
	_, err := b.RoutineRun(t)
	if want := "after the copy into the store of each of 2 runs of the update the store lacks a new pin, so no unit moves: node/v24.22.4/node-v24.22.4-linux-x64.tar.xz (the copy before the pull request did not make it). " +
		"The copy's findings: upstream-files: https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz: the upload failed, upstream-files: https://nodejs.org/dist/v24.22.4/node-v24.22.4-linux-x64.tar.xz: the upload failed"; err == nil || !strings.Contains(err.Error(), want) || len(b.forge.pulls) != 0 || len(b.refused) != 2 {
		t.Errorf("err %v, pulls %v, refused %q: want %q, no pull request and two lookups", err, b.forge.pulls, b.refused, want)
	}
}

// RoutineRun runs the weekly bump once, by its cron.
func (b *bumpRun) RoutineRun(t *testing.T) (RoutineRunResult, error) {
	return b.r.RoutineRun(t.Context(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue})
}

// An adapt card's pin files are the pins of factory/update.yaml at main,
// and a main with no such file has none.
func TestAdaptPinFilesAreTheUpdateFilesPins(t *testing.T) {
	b := newBumpRun(t, bumped)
	repo := Repo{Owner: "sf", Name: "ai-software-factory-code"}
	if pins, err := b.r.pinFiles(t.Context(), repo); err != nil || !slices.Equal(pins, []string{"upstream-files.txt"}) {
		t.Errorf("pins %q %v, want the update file's", pins, err)
	}
	delete(b.forge.main, policy.UpdatePath)
	if pins, err := b.r.pinFiles(t.Context(), repo); err != nil || pins != nil {
		t.Errorf("pins %q %v, want none", pins, err)
	}
}

// A project whose main holds no upstream-images.txt has nothing in the
// factory's store: its update copies nothing, and the pull request opens
// with the apply's text.
func TestRoutineRunUpdateOfAProjectWithoutStoreInputsCopiesNothing(t *testing.T) {
	b := newBumpRun(t, updated{units: []Move{{Group: "npm react", From: "19.1.0", To: "19.2.0"}}, files: map[string]string{"web/package.json": "{}\n"}})
	delete(b.forge.main, upstreamImagesPath)
	res, err := b.RoutineRun(t)
	if err != nil || res.Outcome != "filed" || res.Note != "moved npm react 19.1.0 → 19.2.0" {
		t.Fatalf("result %+v %v", res, err)
	}
	if slices.Contains(b.log, "copy pod") || len(b.forge.pulls) != 1 || b.forge.pulls[0]["body"] != "The update moves:\n- npm react 19.1.0 → 19.2.0" {
		t.Errorf("log %q, pulls %v: want no copy and the moves as the text", b.log, b.forge.pulls)
	}
}

// A main with no factory/update.yaml or a broken one stops the run for
// good, with what to change.
func TestRoutineRunUpdateWithoutItsFileSaysWhatToAdd(t *testing.T) {
	b := newBumpRun(t, bumped)
	delete(b.forge.main, policy.UpdatePath)
	if _, err := b.RoutineRun(t); !isTerminal(err) || !strings.Contains(err.Error(), "main m1 of sf/ai-software-factory-code holds no factory/update.yaml, which names the update's list and apply commands") {
		t.Errorf("err %v", err)
	}
	b.forge.main[policy.UpdatePath] = "list: [a]\n"
	if _, err := b.RoutineRun(t); !isTerminal(err) || !strings.Contains(err.Error(), "factory/update.yaml at main m1: update.yaml: apply is a command, 1 to 16 words") {
		t.Errorf("err %v", err)
	}
	if slices.Contains(b.log, "update pod") {
		t.Errorf("log %q: want no pod", b.log)
	}
}

// A unit the list printed that the trial does not name is no move of the
// trial: only the one unit moves alone.
func TestATrialMovesOnlyItsUnit(t *testing.T) {
	b := trialRun(t)
	other := updated{units: []Move{bumped.units[0], {Group: "go", From: "1.26.10", To: "1.26.11"}}, files: bumped.files}
	results := []updated{other}
	podKube(b.r.Upstream).run = func(secret map[string]string) (string, int32) {
		if _, update := secret["list"]; !update {
			return "", 0
		}
		b.only = append(b.only, secret["names"])
		return updateLog(t, results[0]), 0
	}
	f, err := b.r.BumpTrial(t.Context(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump"}, 4, "go", 2390)
	if err != nil || !reflect.DeepEqual(f.Moves, []Move{{Group: "go", From: "1.26.10", To: "1.26.11"}}) || !slices.Equal(b.only, []string{"go\n"}) {
		t.Errorf("filed %+v %v, names %q: want go alone", f, err, b.only)
	}
}

// A run the scan starts moves the units it names alone, and its card and
// pull request say first what the scan found.
func TestAScanStartedUpdateMovesTheUnitsItNames(t *testing.T) {
	two := updated{units: []Move{bumped.units[0], {Group: "go", From: "1.26.10", To: "1.26.11"}}, files: bumped.files, text: "Moved go."}
	b := newBumpRun(t, two)
	found := "The daily scan of main m1 found GO-2026-1 in Go stdlib 1.26.10, fixed in 1.26.11."
	res, err := b.r.RoutineRun(t.Context(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: TriggerScan, Due: bumpDue,
		Units: []string{"go"}, Found: found})
	if err != nil {
		t.Fatal(err)
	}
	if res.Bump == nil || !reflect.DeepEqual(res.Bump.Card.Moves, []Move{{Group: "go", From: "1.26.10", To: "1.26.11"}}) || !slices.Equal(b.only, []string{"go\n"}) {
		t.Fatalf("result %+v, names %q: want go alone", res, b.only)
	}
	if want := found + "\n\nMoved go."; len(b.forge.pulls) != 1 || b.forge.pulls[0]["body"] != want {
		t.Errorf("pulls %v, want the body %q", b.forge.pulls, want)
	}
	if card := onlyTask(t, b.store); !strings.HasPrefix(card.Objective, "Update the fixed versions of outside software every week\n\n"+found) {
		t.Errorf("objective %q, want it to start with what the scan found", card.Objective)
	}
}
