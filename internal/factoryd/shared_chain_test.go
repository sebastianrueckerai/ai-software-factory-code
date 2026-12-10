package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type fakeChainRun struct {
	repo   string
	pr     int64
	sha    string
	run    int64
	index  int64
	status string
	// updated is the row's last change, as the store's now() stamps it;
	// a test wires s.chainNow to the poller's clock where it matters
	updated time.Time
	// the head row's stall ladder, kept while its commit stays
	rerunAt   time.Time
	dismissed bool
}

func (s *fakeStore) ChainHead(ctx context.Context, repository string) (int64, error) {
	var head int64
	for _, c := range s.chain {
		if c.repo == repository && c.run > head {
			head = c.run
		}
	}
	return head, nil
}

func (s *fakeStore) RecordChainRun(ctx context.Context, repository string, pr int64, sha string, run, index int64, status string) error {
	for i, c := range s.chain {
		if c.repo != repository || c.pr != pr {
			continue
		}
		if c.run >= run {
			return nil
		}
		if index == 0 {
			index = c.index
		}
		s.chain[i] = fakeChainRun{repo: repository, pr: pr, sha: sha, run: run, index: index, status: status, updated: s.stamp()}
		return nil
	}
	s.chain = append(s.chain, fakeChainRun{repo: repository, pr: pr, sha: sha, run: run, index: index, status: status, updated: s.stamp()})
	return nil
}

func (s *fakeStore) RecordChainHead(ctx context.Context, repository, sha string, run, index int64, status string) error {
	for i, c := range s.chain {
		if c.repo != repository || c.pr != 0 {
			continue
		}
		if c.run > run || (c.run == run && c.sha == sha && c.status == status) ||
			(c.status == "stalled" && status == "pending" && c.run == run && c.sha == sha) {
			return nil
		}
		if index == 0 {
			index = c.index
		}
		row := fakeChainRun{repo: repository, pr: 0, sha: sha, run: run, index: index, status: status, updated: s.stamp()}
		if c.sha == sha {
			row.rerunAt, row.dismissed = c.rerunAt, c.dismissed
		}
		s.chain[i] = row
		return nil
	}
	s.chain = append(s.chain, fakeChainRun{repo: repository, pr: 0, sha: sha, run: run, index: index, status: status, updated: s.stamp()})
	return nil
}

func (s *fakeStore) ChainGreen(ctx context.Context, repository string) (int64, error) {
	var green int64
	for _, c := range s.chain {
		if c.repo == repository && c.status == "success" && c.run > green {
			green = c.run
		}
	}
	return green, nil
}

func (s *fakeStore) RecordChainGreen(ctx context.Context, repository, sha string, run, index int64) error {
	row := fakeChainRun{repo: repository, pr: -1, sha: sha, run: run, index: index, status: "success", updated: s.stamp()}
	for i, c := range s.chain {
		if c.repo == repository && c.pr == -1 {
			if c.run < run {
				s.chain[i] = row
			}
			return nil
		}
	}
	s.chain = append(s.chain, row)
	return nil
}

// UnmappedChainRuns mirrors PGStore's read: the rows without a forge
// number, by repository.
func (s *fakeStore) UnmappedChainRuns(ctx context.Context) (map[string][]int64, error) {
	out := map[string][]int64{}
	for _, c := range s.chain {
		if c.index == 0 && c.run > 0 {
			out[c.repo] = append(out[c.repo], c.run)
		}
	}
	return out, nil
}

func (s *fakeStore) SetChainRunIndex(ctx context.Context, repository string, runID, index int64) error {
	for i, c := range s.chain {
		if c.repo == repository && c.run == runID {
			s.chain[i].index = index
		}
	}
	return nil
}

// UnsettledChainCommits mirrors PGStore's read: the commits of shas with
// a carry row not yet success.
func (s *fakeStore) UnsettledChainCommits(ctx context.Context, repository string, shas []string) (map[string]bool, error) {
	s.unsettledReads++
	out := map[string]bool{}
	for _, c := range s.chain {
		if c.repo == repository && c.pr > 0 && c.status != "success" && slices.Contains(shas, c.sha) {
			out[c.sha] = true
		}
	}
	return out, nil
}

func (s *fakeStore) RefreshChainStatus(ctx context.Context, repository, sha, status string) error {
	for i, c := range s.chain {
		if c.repo == repository && c.pr > 0 && c.sha == sha && c.status != status {
			s.chain[i].status = status
			s.chain[i].updated = s.stamp()
		}
	}
	return nil
}

// RecordChainStall marks repository's head row of sha stalled, moving no
// stamp: the row keeps the time its pending was first recorded.
func (s *fakeStore) ResolveChainAlerts(ctx context.Context, repository string) error {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	for i, b := range s.alerts {
		if (b.Kind == AlertChainRed || b.Kind == AlertChainStalled) && b.Fingerprint == repository && b.Verdict == "" {
			s.alerts[i].Verdict = VerdictReal
			s.alerts[i].ResolvedBy = "factoryd"
		}
	}
	return nil
}

func (s *fakeStore) RecordChainStall(ctx context.Context, repository, sha string) error {
	for i, c := range s.chain {
		if c.repo == repository && c.pr == 0 && c.sha == sha && c.status == "pending" {
			s.chain[i].status = "stalled"
		}
	}
	return nil
}

// ChainHeadSince is the head row's last change: zero where no test wired
// the fake's clock.
func (s *fakeStore) ChainHeadSince(ctx context.Context, repository, sha string) (time.Time, bool, error) {
	for _, c := range s.chain {
		if c.repo == repository && c.pr == 0 && c.sha == sha {
			return c.updated, true, nil
		}
	}
	return time.Time{}, false, nil
}

// ChainCard is repository's newest card of source.
func (s *fakeStore) ChainCard(ctx context.Context, repository, source string) (Task, bool, error) {
	var newest Task
	ok := false
	for _, t := range s.tasks {
		if t.Repository == repository && t.Source == source && (!ok || t.CreatedAt.After(newest.CreatedAt)) {
			newest, ok = t, true
		}
	}
	return newest, ok, nil
}

// ChainLadder is the head row of sha's stall ladder.
func (s *fakeStore) ChainLadder(ctx context.Context, repository, sha string) (ChainLadder, error) {
	for _, c := range s.chain {
		if c.repo == repository && c.pr == 0 && c.sha == sha {
			return ChainLadder{RerunAt: c.rerunAt, Dismissed: c.dismissed}, nil
		}
	}
	return ChainLadder{}, nil
}

// MarkChainRerun stamps the head row of sha re-run at the fake's clock,
// which a test that re-runs wires.
func (s *fakeStore) MarkChainRerun(ctx context.Context, repository, sha string) error {
	if s.chainNow == nil {
		panic("fixture: a re-run stamps the head row; wire chainNow")
	}
	for i, c := range s.chain {
		if c.repo == repository && c.pr == 0 && c.sha == sha {
			s.chain[i].rerunAt = s.stamp()
		}
	}
	return nil
}

// DismissChainStall mirrors PGStore's: the head row of sha dismissed,
// the open chain_stalled row resolved noise by the member; a head moved
// on or concluded refuses.
func (s *fakeStore) DismissChainStall(ctx context.Context, repository, sha, by string) error {
	for i, c := range s.chain {
		if c.repo != repository || c.pr != 0 {
			continue
		}
		switch {
		case c.sha != sha:
			return ErrStallGone{Head: c.sha}
		case c.status != "pending" && c.status != "stalled":
			return ErrStallGone{Head: c.sha, Verdict: verdictWord(c.status)}
		}
		s.chain[i].dismissed = true
	}
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	for i, a := range s.alerts {
		if a.Kind == AlertChainStalled && a.Fingerprint == repository && a.Verdict == "" {
			s.alerts[i].Verdict, s.alerts[i].ResolvedBy = VerdictNoise, by
		}
	}
	return nil
}

// ChainHeldIssues mirrors PGStore's: the issue numbers of the merged
// cards ChainCovered does not name, ascending.
func (s *fakeStore) ChainHeldIssues(ctx context.Context, repository string) ([]int64, error) {
	covered, _ := s.ChainCovered(ctx, repository)
	var out []int64
	for _, t := range s.tasks {
		if t.Repository == repository && t.Status == "merged" && t.PRNumber > 0 && t.IssueNumber > 0 && covered[t.ID] == 0 {
			out = append(out, t.IssueNumber)
		}
	}
	slices.Sort(out)
	return out, nil
}

// ChainCarriedIssues are the issue numbers of the cards whose change
// repository's head at sha carried, ascending.
func (s *fakeStore) ChainCarriedIssues(ctx context.Context, repository, sha string) ([]int64, error) {
	var out []int64
	for _, c := range s.chain {
		if c.repo != repository || c.sha != sha || c.pr <= 0 {
			continue
		}
		for _, t := range s.tasks {
			if t.Repository == repository && t.PRNumber == c.pr && t.IssueNumber > 0 && !slices.Contains(out, t.IssueNumber) {
				out = append(out, t.IssueNumber)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// ChainCovered mirrors PGStore's read: every merged card with a pull
// request the repository's newest green run covers, named by the forge
// number that run speaks. The cover test compares ids, as the store's SQL
// does; the value is the greatest green number, as max(run_index) is.
func (s *fakeStore) ChainCovered(ctx context.Context, repository string) (map[string]int64, error) {
	greenAt, greenNumber := int64(0), int64(0)
	for _, c := range s.chain {
		if c.repo != repository || c.status != "success" {
			continue
		}
		if c.run > greenAt {
			greenAt = c.run
		}
		if c.index > greenNumber {
			greenNumber = c.index
		}
	}
	covered := map[string]int64{}
	for _, t := range s.tasks {
		if t.Repository != repository || t.Status != "merged" || t.PRNumber <= 0 {
			continue
		}
		mine, carried := int64(0), false
		for _, c := range s.chain {
			if c.repo != repository || c.pr != t.PRNumber {
				continue
			}
			carried = true
			if mine == 0 || c.run < mine {
				mine = c.run
			}
		}
		if carried && greenAt >= mine && mine > 0 {
			covered[t.ID] = greenNumber
		}
	}
	return covered, nil
}

func (s *fakeStore) Projects(ctx context.Context) ([]Project, error) {
	return s.projects, nil
}

// MergedCardCommits mirrors PGStore's read: the card of each of shas
// that has a pull request and a recorded merge commit.
func (s *fakeStore) MergedCardCommits(ctx context.Context, repository string, shas []string) (map[string]int64, error) {
	out := map[string]int64{}
	for _, t := range s.tasks {
		if t.Repository == repository && t.PRNumber > 0 && t.MergeCommit != "" && slices.Contains(shas, t.MergeCommit) {
			out[t.MergeCommit] = t.PRNumber
		}
	}
	return out, nil
}

// UncarriedMerged mirrors PGStore's read: the merged cards with a pull
// request and no carry row, the merge commit or none.
func (s *fakeStore) UncarriedMerged(ctx context.Context, repository string) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if t.Repository != repository || t.Status != "merged" || t.PRNumber <= 0 {
			continue
		}
		carried := false
		for _, c := range s.chain {
			carried = carried || c.repo == repository && c.pr == t.PRNumber
		}
		if !carried {
			if t.FinishedAt == nil { // the database's tasks_final_finished_at check refuses such a row
				panic("fixture " + t.ID + ": merged without finished_at")
			}
			out = append(out, t)
		}
	}
	return out, nil
}

// ResolveChainUncarried mirrors PGStore's: the repository's open
// chain_uncarried rows no standing fingerprint names are resolved real.
func (s *fakeStore) ResolveChainUncarried(ctx context.Context, repository string, standing []string) error {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	for i, a := range s.alerts {
		if a.Kind == AlertChainUncarried && a.Source == repository && a.Verdict == "" && !slices.Contains(standing, a.Fingerprint) {
			s.alerts[i].Verdict = VerdictReal
			s.alerts[i].ResolvedBy = "factoryd"
		}
	}
	return nil
}

// chainForgejo plays Forgejo for the chain poller: every project
// repository's push runs, the compares that map a run's carry, its
// commit statuses and its workflow files.
type chainForgejo struct {
	mu         sync.Mutex
	runs       map[string][]map[string]any               // repository -> its push runs, newest first
	carries    map[string]map[string][]map[string]any    // repository -> compare base...head -> its commits
	comps      map[string][]map[string]any               // repository -> its default-branch commits, newest first, a companion's
	statuses   map[string]map[string][]map[string]string // repository -> sha -> the statuses reported on it
	workflows  map[string][]string                       // repository -> its workflow files; one the map does not name has ci.yml
	invisible  map[string]bool                           // repositories the projects token cannot see: every call answers 404
	issues     []string                                  // "title\n\nbody" of every issue filed
	noteFail   int                                       // the status a comment's posting answers; 0 is 201
	closeFail  int                                       // the status an issue's close answers; 0 closes it
	open       map[string][]map[string]any               // repository -> its open issues
	status     []string                                  // the sha of every combined status read
	reads      []string                                  // "repository dir" of every workflow-list read
	failing    map[string]bool                           // "base...head" compares that answer 500
	statusFail map[string]bool                           // shas whose combined status answers 500 once
	statusGone map[string]bool                           // shas whose combined status answers 404
	compares   int                                       // the range and holds reads served, a range counted once
	rerun      int                                       // the status a run's or a job's re-run answers; 0 is 204
	reruns     []string                                  // "repository run" of every re-run asked
	jobs       map[int64][]map[string]any                // run id -> its jobs (actionJob); a run it does not name answers 404
	jobReruns  []string                                  // "repository job" of every job re-run asked
	comments   []string                                  // "repository#issue body" of every comment posted
	closed     []string                                  // "repository#issue" of every issue closed
	labelled   []string                                  // "repository#issue label..." of every label set
	runReads   []string                                  // the repository of every run list read
	under      map[string]string                         // commit under k8s/ alone -> its first parent; any other changes main.go below parent-of-<commit>
	commitGets []string                                  // the sha of every single-commit read
}

func (f *chainForgejo) srv(t *testing.T) *Forgejo {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		reply := func(v any) { json.NewEncoder(w).Encode(v) }
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/")
		owner, rest, ok := strings.Cut(rest, "/")
		name, after, ok2 := strings.Cut(rest, "/")
		if !ok || owner == "" || name == "" {
			t.Errorf("call outside a repository: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		repo := owner + "/" + name
		p := ""
		if ok2 {
			p = "/" + after
		}
		switch {
		case p == "/actions/runs":
			if r.URL.Query().Get("event") != "push" {
				t.Errorf("runs query %v", r.URL.Query())
			}
			f.runReads = append(f.runReads, repo)
			runs := f.runs[repo]
			// limit and page slice the list, as the forge's runs API does
			if q := r.URL.Query(); q.Get("limit") != "" {
				n, err := strconv.Atoi(q.Get("limit"))
				page := 1
				if v, perr := strconv.Atoi(q.Get("page")); perr == nil {
					page = v
				}
				if err == nil && n > 0 {
					if lo := (page - 1) * n; lo >= len(runs) {
						runs = nil
					} else if hi := lo + n; hi < len(runs) {
						runs = runs[lo:hi]
					} else {
						runs = runs[lo:]
					}
				}
			}
			reply(map[string]any{"workflow_runs": runs})
		case r.Method == "GET" && p == "/commits" && r.URL.Query().Get("not") != "":
			q := r.URL.Query()
			if q.Get("page") != "2" { // a range is one count however many pages it takes
				f.compares++
			}
			base, head := q.Get("not"), q.Get("sha")
			if f.failing[base+"..."+head] {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			if q.Get("limit") == "1" { // holds: one commit head has that base lacks
				if base == head {
					reply([]any{})
				} else {
					reply([]map[string]any{{"sha": head}})
				}
				return
			}
			reply(pageOf(q, f.carries[repo][base+"..."+head]))
		case r.Method == "GET" && p == "/commits":
			reply(f.comps[repo])
		case strings.HasPrefix(p, "/git/commits/"):
			sha := strings.TrimPrefix(p, "/git/commits/")
			f.commitGets = append(f.commitGets, sha)
			if parent, ok := f.under[sha]; ok {
				reply(map[string]any{"parents": []map[string]string{{"sha": parent}}, "files": []map[string]string{{"filename": "k8s/factoryd.yaml"}}})
				return
			}
			reply(map[string]any{"parents": []map[string]string{{"sha": "parent-of-" + sha}}, "files": []map[string]string{{"filename": "main.go"}}})
		case strings.HasPrefix(p, "/commits/") && strings.HasSuffix(p, "/status"):
			sha := strings.TrimSuffix(strings.TrimPrefix(p, "/commits/"), "/status")
			f.status = append(f.status, sha)
			if f.statusFail[sha] {
				delete(f.statusFail, sha)
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			if f.statusGone[sha] {
				http.NotFound(w, r)
				return
			}
			state := "success"
			for _, s := range f.statuses[repo][sha] {
				if s["status"] == "failure" {
					state = "failure"
				}
			}
			reply(map[string]any{"state": state, "statuses": f.statuses[repo][sha]})
		case r.Method == "GET" && p == "/issues":
			open := []map[string]any{}
			if r.URL.Query().Get("page") == "1" {
				open = append(open, f.open[repo]...)
			}
			reply(open)
		case r.Method == "POST" && p == "/issues":
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			f.issues = append(f.issues, in["title"]+"\n\n"+in["body"])
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{"number": 30 + len(f.issues)})
		case r.Method == "PUT" && strings.HasSuffix(p, "/labels"):
			var in struct {
				Labels []string `json:"labels"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			f.labelled = append(f.labelled, repo+"#"+strings.TrimSuffix(strings.TrimPrefix(p, "/issues/"), "/labels")+" "+strings.Join(in.Labels, " "))
			reply([]any{})
		case r.Method == "POST" && strings.HasPrefix(p, "/actions/runs/") && strings.HasSuffix(p, "/rerun"):
			f.reruns = append(f.reruns, repo+" "+strings.TrimSuffix(strings.TrimPrefix(p, "/actions/runs/"), "/rerun"))
			w.WriteHeader(cmp.Or(f.rerun, http.StatusNoContent))
		case r.Method == "GET" && strings.HasPrefix(p, "/actions/runs/") && strings.HasSuffix(p, "/jobs"):
			var id int64
			fmt.Sscan(strings.TrimSuffix(strings.TrimPrefix(p, "/actions/runs/"), "/jobs"), &id)
			jobs, ok := f.jobs[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			reply(jobs)
		case r.Method == "POST" && strings.HasPrefix(p, "/actions/jobs/") && strings.HasSuffix(p, "/rerun"):
			f.jobReruns = append(f.jobReruns, repo+" "+strings.TrimSuffix(strings.TrimPrefix(p, "/actions/jobs/"), "/rerun"))
			w.WriteHeader(cmp.Or(f.rerun, http.StatusNoContent))
		case r.Method == "GET" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/comments"):
			prefix := repo + "#" + strings.TrimSuffix(strings.TrimPrefix(p, "/issues/"), "/comments") + " "
			out := []map[string]any{}
			for i, c := range f.comments {
				if body, ok := strings.CutPrefix(c, prefix); ok {
					out = append(out, map[string]any{"id": i + 1, "body": body})
				}
			}
			reply(out)
		case r.Method == "POST" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/comments") && f.noteFail != 0:
			http.Error(w, "refused", f.noteFail)
		case r.Method == "POST" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/comments"):
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			f.comments = append(f.comments, repo+"#"+strings.TrimSuffix(strings.TrimPrefix(p, "/issues/"), "/comments")+" "+in["body"])
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{"id": len(f.comments)})
		case r.Method == "GET" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/dependencies"):
			reply([]any{})
		case r.Method == "PATCH" && strings.HasPrefix(p, "/issues/") && f.closeFail != 0:
			http.Error(w, "refused", f.closeFail)
		case r.Method == "PATCH" && strings.HasPrefix(p, "/issues/"):
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			if in["state"] == "closed" {
				f.closed = append(f.closed, repo+"#"+strings.TrimPrefix(p, "/issues/"))
			}
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{})
		case p == "/contents/.forgejo/workflows" || p == "/contents/.gitea/workflows":
			if f.invisible[repo] {
				http.NotFound(w, r)
				return
			}
			f.reads = append(f.reads, repo+" "+p)
			files, named := f.workflows[repo]
			if !named {
				files = []string{"ci.yml"}
			}
			var out []map[string]any
			for _, name := range files {
				out = append(out, map[string]any{"name": name, "type": "file"})
			}
			reply(out)
		case r.Method == "GET" && p == "":
			if f.invisible[repo] {
				http.NotFound(w, r)
				return
			}
			reply(map[string]any{"name": repo})
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
}

const demoRepo = "sf/demo-app"

var demoCommit = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"

// askedQuestion is the question the newest ask of card id carries, as its
// question_asked row holds it.
func askedQuestion(t *testing.T, s *fakeStore, id string) HumanQuestion {
	t.Helper()
	events := s.events
	for _, e := range slices.Backward(events) {
		if e.TaskID == id && e.Kind == EventQuestionAsked {
			if q := questionOfAsk(e.Detail); q != nil {
				return *q
			}
		}
	}
	t.Fatalf("card %s asks nothing: %+v", id, events)
	return HumanQuestion{}
}

// noAgents is repository's seed project on agents none: no process and
// no tracks, as the tree holds the infra project.
func noAgents(repository string) Project {
	p := seedProject(repository)
	p.Agents, p.Process, p.Tracks = policy.AgentsNone, "", policy.Tracks{}
	return p
}

// stamp is the time the fake's chain writes carry: zero, the clock a
// test that cares about the head row's stamps wires.
func (s *fakeStore) stamp() time.Time {
	if s.chainNow != nil {
		return s.chainNow()
	}
	return time.Time{}
}

// ciHub scripts the Forgejo Actions runner-registrar API (task 41): the
// repo-scoped jobs search, ephemeral registration, listing, and deletion
// endpoints, authenticated by the registrar's own bearer-style token
// header, never the bot user's basic auth.
type ciHub struct {
	mu         sync.Mutex
	jobs       []CIJob
	runners    map[int64]string // id → name, currently registered
	registered []string         // registration name, in call order
	deleted    []int64
	nextID     int64
	wantToken  string
	failJobs   bool // the job list answers 500
}

func (h *ciHub) srv(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.wantToken != "" && r.Header.Get("Authorization") != "token "+h.wantToken {
			t.Errorf("ci call %s %s: auth = %q, want the registrar token", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/actions/runners/jobs"):
			if h.failJobs {
				http.Error(w, "the job list is down", http.StatusInternalServerError)
				return
			}
			label := r.URL.Query().Get("labels")
			matched := make([]CIJob, 0, len(h.jobs))
			for _, j := range h.jobs {
				if label == "" || slices.Contains(j.RunsOn, label) {
					// Forgejo names each job's attempt
					j.Handle = cmp.Or(j.Handle, fmt.Sprintf("attempt-%d", j.ID))
					matched = append(matched, j)
				}
			}
			body, _ := json.Marshal(matched)
			w.Write(body)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/actions/runners"):
			refs := make([]CIRunnerRef, 0, len(h.runners))
			for id, name := range h.runners {
				refs = append(refs, CIRunnerRef{ID: id, Name: name})
			}
			sort.Slice(refs, func(i, j int) bool { return refs[i].ID < refs[j].ID })
			body, _ := json.Marshal(refs)
			w.Write(body)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/actions/runners"):
			var in struct {
				Name      string `json:"name"`
				Ephemeral bool   `json:"ephemeral"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			if !in.Ephemeral {
				t.Errorf("runner %q registered without ephemeral: true", in.Name)
			}
			h.nextID++
			h.registered = append(h.registered, in.Name)
			if h.runners == nil {
				h.runners = map[int64]string{}
			}
			h.runners[h.nextID] = in.Name
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d,"uuid":"uuid-%d","token":"tok-%d"}`, h.nextID, h.nextID, h.nextID)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/actions/runners/"):
			var id int64
			fmt.Sscanf(r.URL.Path, "/api/v1/repos/sf/ai-software-factory-code/actions/runners/%d", &id)
			if _, ok := h.runners[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(h.runners, id)
			h.deleted = append(h.deleted, id)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected ci call %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

var codeCIRepos = []CIRepo{{Repo: Repo{Owner: "sf", Name: "ai-software-factory-code"}, Token: "registrar-tok"}}

// newTestCISpawner wires a spawner against a scripted registrar and a fake
// cluster carrying the same source pull secret the agent-sandbox tests seed.
func newTestCISpawner(t *testing.T, kube *fakeKube, hub *ciHub) *CISpawner {
	t.Helper()
	hub.wantToken = "registrar-tok"
	srv := hub.srv(t)
	forgejo := &Forgejo{BaseURL: srv.URL, Seeded: testSeeded}
	kube.sourceData["factory/forgejo-registry"] = map[string]string{".dockerconfigjson": "{}"}
	builds, _, _ := newTestBuildVMs(t, 2)
	builds.collector.OwnerDone = CIOwnerDone(kube)
	builds.collector.ReleaseAttempts = 1 // as cmd/factoryd wires it
	builds.collector.RetryWait = time.Hour
	cfg := testCIConfig()
	cfg.Placer = &Placer{Kube: kube, Repos: cfg.Repos}
	spawner, err := NewCISpawner(cfg, forgejo, kube, builds)
	if err != nil {
		t.Fatal(err)
	}
	return spawner
}

func testCIConfig() CIConfig {
	return CIConfig{
		FactoryNamespace: "factory",
		Repos:            func(context.Context) ([]CIRepo, error) { return codeCIRepos, nil },
		Label:            "pr-untrusted",
		RunnerImage:      "reg/runner@sha256:abc",
		PullSecret:       "forgejo-registry",
		GitBaseURL:       "http://forgejo-http.forgejo.svc.cluster.local:3000",
		PollInterval:     time.Millisecond,
		JobTimeout:       60 * time.Minute,
	}
}

func waitChecksOf(t *testing.T, r *Runner) ChecksResult {
	t.Helper()
	r.cfg.ChecksPoll = time.Millisecond
	var res ChecksResult
	val, err := execActivity(t, r, ActivityWaitChecks, "t1", "c1")
	if err != nil || val.Get(&res) != nil {
		t.Fatalf("WaitChecks: %v", err)
	}
	return res
}
