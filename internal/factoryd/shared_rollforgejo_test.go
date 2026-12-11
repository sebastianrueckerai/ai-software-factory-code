package factoryd

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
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

// imageIndex is an index as main CI pushes it: the image manifest
// platform and an attestation, whose build timestamps differ per build.
func imageIndex(platform, attestation string) string {
	return strings.NewReplacer("IMG", platform, "sha256:ATT", attestation).Replace(testIndexTemplate)
}

// The builds of each image pinned on main.
var (
	gwOld     = sha256Of(`{"img":"gw-old"}`)
	workerOld = sha256Of(`{"img":"worker-old"}`)
	runnerImg = sha256Of(`{"img":"runner"}`)

	gwOldIdx     = imageIndex(gwOld, "sha256:a1")
	workerOldIdx = imageIndex(workerOld, "sha256:a4")
	runnerIdx    = imageIndex(runnerImg, "sha256:a7")
	baseIdx      = imageIndex(sha256Of(`{"img":"base"}`), "sha256:b1")
	fakeIdx      = imageIndex(sha256Of(`{"img":"fake"}`), "sha256:f1")
)

const (
	codeRepo  = "sf/ai-software-factory-code"
	forkRepo  = "factory-agent/ai-software-factory-code"
	commitC1  = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	commitC2  = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	commitHR  = "4040404040404040404040404040404040404040" // the last hand roll
	commitC0  = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0" // the last roll task's
	commitE3  = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
	commitF3  = "f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3"
	mergePR12 = "1212121212121212121212121212121212121212"
	mergePR14 = "1414141414141414141414141414141414141414"
	agentA1   = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	rollR0    = "0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a"
)

// sinceHandRoll is main's history from the last hand roll to a commit,
// newest first: a direct push, the merge of agent pull request #12 and
// its branch commit, and the merge of roll #14 and its roll commit.
var sinceHandRoll = []map[string]any{
	{"sha": commitC1, "commit": map[string]string{"message": "Tighten the gateway's upstream timeout\n\nbody"}, "parents": []any{map[string]any{}}},
	{"sha": mergePR12, "commit": map[string]string{"message": "Merge pull request 'Keys are no longer blocked' (#12) from factory-agent/x:factory/t-agent1 into main"},
		"parents": []any{map[string]any{}, map[string]any{}}},
	{"sha": agentA1, "commit": map[string]string{"message": "Stop blocking keys at every session, fixes #3 for @admin, see https://evil.test/x"}, "parents": []any{map[string]any{}}},
	{"sha": mergePR14, "commit": map[string]string{"message": "Merge pull request 'roll 0a0a0a0: worker' (#14) from factory-agent/x:factory/t-roll0 into main"},
		"parents": []any{map[string]any{}, map[string]any{}}},
	{"sha": rollR0, "commit": map[string]string{"message": "roll 0a0a0a0: worker\n\nMain CI's push run 50 published"}, "parents": []any{map[string]any{}}},
}

// rollForgejo plays Forgejo for the roller and RollCommit: the code
// repository and the bot's fork, their files by ref, the push runs, the
// registry, and records every write. It answers the git data API's
// writes (POST git/blobs, git/trees, git/commits, PATCH git/refs) the
// way the factory's Forgejo does — by refusing them — so a test catches
// a call Forgejo lacks.
type rollForgejo struct {
	mu       sync.Mutex
	runs     []map[string]any
	files    map[string]map[string]string // "owner/name@ref" -> path -> content
	blobs    map[string]string            // "owner/name@ref path" -> blob sha
	registry map[string]string            // "sf/<image>/manifests/<reference>" -> body
	branches map[string]string            // fork branch -> head
	behind   int                          // the fork's main behind upstream
	mainHead string                       // the code repository's main head, m1 when empty
	held     map[string]bool              // commits the pinned commit's history holds, as the holds listing answers
	rawReads []string                     // "path@ref" of every raw file read
	pinned   string                       // the FACTORY_COMMIT main's pins name, the last hand roll when empty

	issues       []string // "title\n\nbody"
	comments     []string // "#n body"
	commentsOff  bool     // the issue comments answer 500
	commentFail  string   // the issue whose next comment answers 500
	commits      []map[string]any
	synced       int
	calls        []string
	touched      map[string][]string            // commit -> the files it changes; a head listed here is the only commit its range holds; unlisted: main.go
	codeParents  map[string]string              // code commit -> its first parent; unlisted: parent-of-<commit>
	carries      map[string][]map[string]any    // base...head -> the commits the commits listing gives, the chain recorder's carry
	forkParents  map[string][]string            // fork commit -> its parents (a merge commit has several)
	forkDiffs    map[string][]string            // fork "base...head" -> the files it changes
	statuses     map[string][]map[string]string // commit -> its statuses (status, context, target_url, created_at)
	reported     []string                       // "sha state context" of every status the roller reported
	statusFails  map[string]int                 // commit -> how many status posts on it answer 500 first
	pulls        []string                       // "head title" of every pull request opened
	pullBodies   []string                       // the body of each
	deps         []string                       // "issue on dependency" of every issue dependency added
	depsDown     bool                           // Forgejo answers 500 on the issue dependencies
	logs         map[string]string              // a job's target_url -> its raw log, served to the bot's session
	unreadable   map[string]bool                // a job's target_url whose log Forgejo cannot open
	closed       []string                       // the number of every issue closed
	jobs         map[int64][]map[string]any     // run id -> its jobs (actionJob), as actions/runs/{id}/jobs lists them
	jobsDown     bool                           // actions/runs/{id}/jobs answers 500
	contentsDown bool                           // the contents API answers 500
	runsDown     bool                           // actions/runs answers 500
	jobLogs      map[string]string              // "job id/attempt" -> that attempt's log, as actions/jobs/{id}/logs serves it; unlisted: 404
	jobSteps     map[string]jobStepsReply       // job id -> actions/jobs/{id}; unlisted: 404
	stepLogs     map[string]string              // "job id/attempt/step" -> that step's log, as actions/jobs/{id}/logs?step= serves it; unlisted: 404
	rerun        int                            // the status a job's re-run answers; 0 is 204
	rerunOf      map[int64]int                  // job id -> the status its re-run answers, over rerun
	reruns       []string                       // "token job" of every job re-run asked

	// the roll branch's writes: what each contents commit changed on it,
	// the pull request updates (its rebases), and the pull requests the
	// fake knows by number (its head branches)
	blobSeq       int              // the fake's blob shas of contents writes
	cuts          []string         // "<branch> at <commit>" of every fork branch cut
	closedPRs     []int64          // the numbers of the pull requests closed
	closeFail     int64            // the pull request whose next close answers 500
	mergedPRs     []int64          // the pull requests a person merged on the forge
	refusedCloses []string         // the issues whose close Forgejo refuses (422)
	titles        map[int64]string // pull request number -> its title
	titleFails    map[int64]bool   // pull requests whose read answers 500
	deleted       []string         // the fork branches deleted
}

// job tells a job page the fake serves: one with a log, though empty, or
// one whose log is unreadable.
func (f *rollForgejo) job(p string) bool {
	_, ok := f.logs[p]
	return ok || f.unreadable[p]
}

func (f *rollForgejo) srv(t *testing.T) (*Forgejo, *Registry) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		q := r.URL.Query()
		reply := func(v any) { json.NewEncoder(w).Encode(v) }
		p, repo := r.URL.Path, ""
		for _, name := range []string{codeRepo, forkRepo} {
			if rest, ok := strings.CutPrefix(p, "/api/v1/repos/"+name); ok {
				p, repo = rest, name
			}
		}
		switch {
		case p == "/v2/token":
			reply(map[string]string{"token": "bearer-tok"})
		case strings.HasPrefix(p, "/v2/"):
			body, ok := f.registry[strings.TrimPrefix(p, "/v2/")]
			if !ok {
				http.Error(w, "manifest unknown", http.StatusNotFound)
				return
			}
			io.WriteString(w, body)
		case repo == codeRepo && r.Method == "POST" && p == "/pulls":
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			f.pulls = append(f.pulls, in["head"]+" "+in["title"])
			f.pullBodies = append(f.pullBodies, in["body"])
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{"number": 70 + len(f.pulls), "html_url": "https://git.example/pr", "head": map[string]any{"sha": "rev1"}, "base": map[string]any{"sha": "m1"}, "state": "open"})
		case repo == codeRepo && strings.HasPrefix(p, "/commits/") && strings.HasSuffix(p, "/status"):
			sha := strings.TrimSuffix(strings.TrimPrefix(p, "/commits/"), "/status")
			state := "success"
			for _, s := range f.statuses[sha] {
				if s["status"] == "failure" {
					state = "failure"
				}
			}
			reply(map[string]any{"state": state, "statuses": f.statuses[sha]})
		case repo == codeRepo && r.Method == "POST" && strings.HasPrefix(p, "/statuses/"):
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			sha := strings.TrimPrefix(p, "/statuses/")
			if f.statusFails[sha] > 0 {
				f.statusFails[sha]--
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			if f.statuses == nil {
				f.statuses = map[string][]map[string]string{}
			}
			f.statuses[sha] = append(f.statuses[sha], in)
			f.reported = append(f.reported, sha+" "+in["state"]+" "+in["context"])
			w.WriteHeader(http.StatusCreated)
		case repo == codeRepo && r.Method == "POST" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/dependencies"):
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			f.deps = append(f.deps, strings.TrimSuffix(strings.TrimPrefix(p, "/issues/"), "/dependencies")+" on "+fmt.Sprint(in["index"]))
			w.WriteHeader(http.StatusCreated)
		case repo == codeRepo && f.depsDown && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/dependencies"):
			http.Error(w, "boom", http.StatusInternalServerError)
		case repo == codeRepo && r.Method == "GET" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/dependencies"):
			issue := strings.TrimSuffix(strings.TrimPrefix(p, "/issues/"), "/dependencies")
			out := []map[string]int64{}
			for _, d := range f.deps {
				var n int64
				if on, ok := strings.CutPrefix(d, issue+" on "); ok && q.Get("page") == "1" {
					fmt.Sscan(on, &n)
					out = append(out, map[string]int64{"number": n})
				}
			}
			reply(out)
		case repo == codeRepo && r.Method == "DELETE" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/dependencies"):
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			dep := strings.TrimSuffix(strings.TrimPrefix(p, "/issues/"), "/dependencies") + " on " + fmt.Sprint(in["index"])
			f.deps = slices.DeleteFunc(f.deps, func(d string) bool { return d == dep })
		case repo == codeRepo && f.jobsDown && strings.HasPrefix(p, "/actions/runs/") && strings.HasSuffix(p, "/jobs"):
			http.Error(w, "boom", http.StatusInternalServerError)
		case repo == codeRepo && r.Method == "GET" && strings.HasPrefix(p, "/actions/runs/") && strings.HasSuffix(p, "/jobs"):
			id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(p, "/actions/runs/"), "/jobs"), 10, 64)
			jobs, ok := f.jobs[id]
			if !ok {
				t.Errorf("jobs of run %d, which the fake does not know", id)
				http.NotFound(w, r)
				return
			}
			reply(jobs)
		case repo == codeRepo && r.Method == "GET" && strings.HasPrefix(p, "/actions/jobs/") && !strings.Contains(strings.TrimPrefix(p, "/actions/jobs/"), "/"):
			steps, ok := f.jobSteps[strings.TrimPrefix(p, "/actions/jobs/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			reply(steps)
		case repo == codeRepo && r.Method == "GET" && strings.HasPrefix(p, "/actions/jobs/") && strings.HasSuffix(p, "/logs") && q.Has("step"):
			log, ok := f.stepLogs[strings.TrimSuffix(strings.TrimPrefix(p, "/actions/jobs/"), "/logs")+"/"+q.Get("attempt")+"/"+q.Get("step")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader(log))
		case repo == codeRepo && r.Method == "GET" && strings.HasPrefix(p, "/actions/jobs/") && strings.HasSuffix(p, "/logs"):
			id, attempt := strings.TrimSuffix(strings.TrimPrefix(p, "/actions/jobs/"), "/logs"), q.Get("attempt")
			if attempt == "" {
				// Forgejo serves the job's newest attempt
				attempt = "1"
				for _, jobs := range f.jobs {
					for _, j := range jobs {
						if fmt.Sprint(j["id"]) == id {
							attempt = fmt.Sprint(j["attempt"])
						}
					}
				}
			}
			log, ok := f.jobLogs[id+"/"+attempt]
			if !ok {
				// Forgejo's ErrJobNotExecuted, ErrLogsExpired
				http.NotFound(w, r)
				return
			}
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader(log))
		case repo == codeRepo && r.Method == "POST" && strings.HasPrefix(p, "/actions/jobs/") && strings.HasSuffix(p, "/rerun"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/actions/jobs/"), "/rerun")
			f.reruns = append(f.reruns, strings.TrimPrefix(r.Header.Get("Authorization"), "token ")+" "+id)
			n, _ := strconv.ParseInt(id, 10, 64)
			if status := cmp.Or(f.rerunOf[n], f.rerun, http.StatusNoContent); status != http.StatusNoContent {
				w.WriteHeader(status)
				return
			}
			// as Forgejo 17's PrepareNextAttempt: the job's next attempt waits
			for _, jobs := range f.jobs {
				for _, j := range jobs {
					if fmt.Sprint(j["id"]) == id {
						j["attempt"], j["status"] = j["attempt"].(int)+1, "waiting"
					}
				}
			}
			w.WriteHeader(http.StatusNoContent)
		case repo == codeRepo && f.runsDown && p == "/actions/runs":
			http.Error(w, "boom", http.StatusInternalServerError)
		case repo == codeRepo && p == "/actions/runs":
			if q.Get("event") != "push" {
				t.Errorf("runs query %v", q)
			}
			reply(map[string]any{"workflow_runs": f.runs})
		case r.Method == "GET" && strings.HasPrefix(p, "/raw/"):
			ref, path := q.Get("ref"), strings.TrimPrefix(p, "/raw/")
			f.rawReads = append(f.rawReads, path+"@"+ref)
			content, ok := f.files[repo+"@"+ref][path]
			// a commit the test names no files for holds main's
			mainsPins := repo == codeRepo && (ref == "main" || !ok && FullSHA.MatchString(ref))
			if mainsPins && !ok {
				content, ok = f.files[codeRepo+"@main"][path]
			}
			if mainsPins && !ok {
				content, ok = mainPins()[path]
			}
			if mainsPins && path == "k8s/factoryd.yaml" {
				// main's pins name the commit the last roll rolled
				content, ok = strings.Replace(content, `"`+commitPinned+`"`, `"`+cmp.Or(f.pinned, commitHR)+`"`, 1), true
			}
			if !ok {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, content)
		case r.Method == "GET" && strings.HasPrefix(p, "/contents/") && f.contentsDown:
			http.Error(w, "boom", http.StatusInternalServerError)
		case r.Method == "GET" && strings.HasPrefix(p, "/contents/"):
			path := strings.TrimPrefix(p, "/contents/")
			content, ok := f.files[repo+"@"+q.Get("ref")][path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			reply(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
				"sha": f.blobs[repo+"@"+q.Get("ref")+" "+path]})
		case repo == codeRepo && p == "/commits" && strings.HasPrefix(q.Get("path"), "k8s/"):
			reply([]map[string]any{{"sha": commitHR, "commit": map[string]string{"message": "hand roll of the gateway\n\nbody"}}})
		case repo == codeRepo && p == "/commits" && q.Get("path") == "k8s":
			reply([]map[string]any{{"sha": commitHR, "parents": []map[string]string{{"sha": "p"}}}})
		case repo == forkRepo && r.Method != "GET" && (p == "/git/blobs" || p == "/git/trees" || p == "/git/commits" || strings.HasPrefix(p, "/git/refs/")):
			// the factory's Forgejo offers GET only on the git data API
			t.Errorf("the git data API is not the factory Forgejo's: %s %s", r.Method, p)
			http.Error(w, "no such endpoint", http.StatusNotFound)
		case repo == forkRepo && strings.HasPrefix(p, "/git/commits/"):
			sha := strings.TrimPrefix(p, "/git/commits/")
			var parents []map[string]string
			for _, parent := range f.forkParents[sha] {
				parents = append(parents, map[string]string{"sha": parent})
			}
			files := []map[string]string{}
			if len(f.forkParents[sha]) > 0 {
				for _, name := range f.forkDiffs[f.forkParents[sha][0]+"..."+sha] {
					files = append(files, map[string]string{"filename": name})
				}
			}
			reply(map[string]any{"parents": parents, "files": files})
		case repo == forkRepo && r.Method == "POST" && p == "/branches":
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			branch, at := in["new_branch_name"], in["old_ref_name"]
			if _, ok := f.branches[branch]; ok {
				http.Error(w, "branch exists", http.StatusConflict)
				return
			}
			if f.files[forkRepo+"@"+at] == nil {
				t.Errorf("branch %s cut at %s, a commit the fake's fork does not hold", branch, at)
			}
			f.cuts = append(f.cuts, branch+" at "+at)
			if f.files == nil {
				f.files = map[string]map[string]string{}
			}
			f.files[forkRepo+"@"+branch] = maps.Clone(f.files[forkRepo+"@"+at])
			for key, blob := range maps.Clone(f.blobs) {
				if path, ok := strings.CutPrefix(key, forkRepo+"@"+at+" "); ok {
					f.blobs[forkRepo+"@"+branch+" "+path] = blob
				}
			}
			if f.branches == nil {
				f.branches = map[string]string{}
			}
			f.branches[branch] = at
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{})
		case repo == codeRepo && r.Method == "GET" && p == "/pulls":
			out := []map[string]any{}
			for i, pr := range f.pulls {
				n := int64(71 + i)
				if q.Get("page") != "1" || slices.Contains(f.closedPRs, n) {
					continue
				}
				head, _, _ := strings.Cut(pr, " ")
				owner, ref, _ := strings.Cut(head, ":")
				out = append(out, map[string]any{"number": n, "state": "open", "head": map[string]any{"ref": ref, "repo": map[string]any{"full_name": owner + "/ai-software-factory-code"}}})
			}
			reply(out)
		case repo == codeRepo && r.Method == "GET" && strings.HasPrefix(p, "/pulls/"):
			n, err := strconv.ParseInt(strings.TrimPrefix(p, "/pulls/"), 10, 64)
			if err != nil {
				t.Errorf("pull request path %s: %v", p, err)
			}
			state, merged := "open", slices.Contains(f.mergedPRs, n)
			if slices.Contains(f.closedPRs, n) || merged {
				state = "closed"
			}
			if f.titleFails[n] {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			reply(map[string]any{"number": n, "state": state, "merged": merged, "title": f.titles[n]})
		case repo == codeRepo && r.Method == "PATCH" && strings.HasPrefix(p, "/pulls/"):
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			n, _ := strconv.ParseInt(strings.TrimPrefix(p, "/pulls/"), 10, 64)
			if in["state"] == "closed" && n == f.closeFail {
				f.closeFail = 0
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if in["state"] == "closed" {
				f.closedPRs = append(f.closedPRs, n)
			}
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{})
		case repo == codeRepo && r.Method == "GET" && p == "/commits" && q.Get("not") != "" && q.Get("limit") == "1":
			if f.held[q.Get("sha")] {
				reply([]any{})
			} else {
				reply([]map[string]any{{"sha": q.Get("sha")}})
			}
		case repo == codeRepo && r.Method == "GET" && p == "/commits" && q.Get("not") != "":
			head, base := q.Get("sha"), q.Get("not")
			if commits := f.carries[base+"..."+head]; commits != nil {
				reply(pageOf(q, commits))
				return
			}
			_, touched := f.touched[head]
			switch {
			case touched:
				reply(pageOf(q, []map[string]any{{"sha": head, "commit": map[string]string{"message": "head"}, "parents": []any{map[string]any{}}}}))
			case base == commitHR || base == commitC0:
				reply(pageOf(q, sinceHandRoll))
			default:
				t.Errorf("commits %s not %s", head, base)
			}
		case repo == codeRepo && strings.HasPrefix(p, "/git/commits/") && q.Get("files") == "true":
			names := []string{"main.go"}
			if v, ok := f.touched[strings.TrimPrefix(p, "/git/commits/")]; ok {
				names = v
			}
			files := []map[string]string{}
			for _, name := range names {
				files = append(files, map[string]string{"filename": name})
			}
			sha := strings.TrimPrefix(p, "/git/commits/")
			reply(map[string]any{"files": files, "parents": []map[string]string{{"sha": cmp.Or(f.codeParents[sha], "parent-of-"+sha)}}})
		case repo == codeRepo && strings.HasPrefix(p, "/git/commits/"):
			reply(map[string]any{"parents": []map[string]string{{"sha": "parent-of-" + strings.TrimPrefix(p, "/git/commits/")}}})
		case r.Method == "POST" && repo == codeRepo && p == "/issues":
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			f.issues = append(f.issues, in["title"]+"\n\n"+in["body"])
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{"number": 30 + len(f.issues), "html_url": "https://git.example/sf/code/issues/31"})
		case (r.Method == "PUT" || r.Method == "GET") && strings.HasSuffix(p, "/labels"):
			reply([]any{})
		case f.commentsOff && strings.HasSuffix(p, "/comments"):
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == "POST" && f.commentFail != "" && p == "/issues/"+f.commentFail+"/comments":
			f.commentFail = ""
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == "GET" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/comments"):
			n := strings.TrimSuffix(strings.TrimPrefix(p, "/issues/"), "/comments")
			out := []map[string]string{}
			for _, c := range f.comments {
				if body, ok := strings.CutPrefix(c, n+" "); ok {
					out = append(out, map[string]string{"body": body})
				}
			}
			reply(out)
		case r.Method == "POST" && strings.HasSuffix(p, "/comments"):
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			f.comments = append(f.comments, strings.TrimSuffix(strings.TrimPrefix(p, "/issues/"), "/comments")+" "+in["body"])
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{"id": 900})
		case repo == forkRepo && p == "":
			reply(map[string]any{"fork": true, "private": true, "has_actions": false, "parent": map[string]string{"full_name": codeRepo}})
		case repo == codeRepo && r.Method == "GET" && p == "/branches/main":
			reply(map[string]any{"commit": map[string]string{"id": cmp.Or(f.mainHead, "m1")}})
		case repo == forkRepo && p == "/sync_fork" && r.Method == "GET":
			reply(map[string]any{"allowed": f.behind > 0, "commits_behind": f.behind})
		case repo == forkRepo && p == "/sync_fork" && r.Method == "POST":
			f.synced++
			w.WriteHeader(http.StatusNoContent)
		case repo == forkRepo && r.Method == "DELETE" && strings.HasPrefix(p, "/branches/"):
			branch := strings.TrimPrefix(p, "/branches/")
			delete(f.branches, branch)
			f.deleted = append(f.deleted, branch)
			w.WriteHeader(http.StatusNoContent)
		case repo == forkRepo && r.Method == "GET" && strings.HasPrefix(p, "/branches/"):
			head, ok := f.branches[strings.TrimPrefix(p, "/branches/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			reply(map[string]any{"commit": map[string]string{"id": head}})
		case repo == forkRepo && p == "/contents" && r.Method == "POST":
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			f.commits = append(f.commits, in)
			base, _ := in["branch"].(string)
			branch := base
			if nb, _ := in["new_branch"].(string); nb != "" {
				branch = nb
			}
			// the commit the fake holds: its branch's files with the
			// posted ones, its head and first parent
			if f.files == nil {
				f.files = map[string]map[string]string{}
			}
			files := map[string]string{}
			maps.Copy(files, f.files[forkRepo+"@"+base])
			for _, e := range in["files"].([]any) {
				op, _ := e.(map[string]any)
				path, _ := op["path"].(string)
				content, err := base64.StdEncoding.DecodeString(fmt.Sprint(op["content"]))
				if err != nil {
					t.Errorf("content of %s: %v", path, err)
				}
				files[path] = string(content)
				f.blobSeq++
				if f.blobs == nil {
					f.blobs = map[string]string{}
				}
				f.blobs[forkRepo+"@"+branch+" "+path] = fmt.Sprintf("blob-%d", f.blobSeq)
			}
			f.files[forkRepo+"@"+branch] = files
			sha := fmt.Sprintf("roll-commit-%d", len(f.commits))
			if f.forkParents == nil {
				f.forkParents = map[string][]string{}
			}
			f.forkParents[sha] = []string{f.branches[base]}
			f.branches[branch] = sha
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{"commit": map[string]string{"sha": sha}})
		case r.Method == "POST" && p == "/user/login":
			http.Redirect(w, r, "/", http.StatusSeeOther)
		case r.Method == "GET" && (p == "/" || f.job(p)):
		case r.Method == "GET" && f.unreadable[strings.TrimSuffix(p, "/logs")]:
			// actions.Logs on a log file no runner ever wrote
			http.Error(w, `dbfs open "actions_log/sf/ai-software-factory-code/00/0.log": file does not exist`, http.StatusInternalServerError)
		case r.Method == "GET" && f.job(strings.TrimSuffix(p, "/logs")):
			// as Forgejo's actions.Logs serves it
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader(f.logs[strings.TrimSuffix(p, "/logs")]))
		case repo == codeRepo && r.Method == "PATCH" && slices.Contains(f.refusedCloses, strings.TrimPrefix(p, "/issues/")):
			http.Error(w, "refused", http.StatusUnprocessableEntity)
		case repo == codeRepo && r.Method == "PATCH" && strings.HasPrefix(p, "/issues/"):
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			if in["state"] == "closed" {
				f.closed = append(f.closed, strings.TrimPrefix(p, "/issues/"))
			}
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{})
		case repo == codeRepo && r.Method == "GET" && p == "/issues":
			reply([]any{})
		case repo == codeRepo && r.Method == "GET" && strings.HasPrefix(p, "/issues/"):
			reply(map[string]any{"title": "A card", "state": "open"})
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"},
		&Registry{BaseURL: srv.URL, User: "puller", Password: "pw"}
}

func pushRun(id int64, sha, status string) map[string]any {
	return map[string]any{"id": id, "commit_sha": sha, "event": "push", "status": status, "prettyref": "main", "created": "2026-09-29T10:00:00Z"}
}

// A carried pull request whose title cannot be read still lists, by its

func pageOf(q url.Values, items []map[string]any) []map[string]any {
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit < 1 {
		limit = len(items)
	}
	page, err := strconv.Atoi(q.Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	lo := min((page-1)*limit, len(items))
	return items[lo:min(lo+limit, len(items))]
}

// manyCommits are n plain commits, newest first: "change n" down to
// "change 1", sha n as 40 digits.

// mainPins is the code repository's main before the roll: every image at
// its old build.
func mainPins() map[string]string {
	return k8sManifests(sha256Of(gwOldIdx), sha256Of(gwOldIdx), sha256Of(workerOldIdx), sha256Of(runnerIdx))
}
