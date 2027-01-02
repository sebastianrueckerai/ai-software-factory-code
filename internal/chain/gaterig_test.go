package chain_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const (
	repoFull          = "sf/repo"
	gateProjectsUser  = "factory-projects"
	gateProjectsToken = "projects-tok"
)

var cards atomic.Int64

// rig is a card of sf/repo on a Postgres store, a fake Forgejo that holds
// the repository with main and the card's branch, and a fake object store
// for its timeline.
type gateRig struct {
	t       *testing.T
	pg      *factoryd.PGStore
	fj      *forgetest.Forgejo
	f       *forge.Forgejo
	objects *objects.S3
	runner  *factoryd.Runner
	cfg     factoryd.RunnerConfig
	n       int64  // the rig's number, unique in the package
	repo    string // the card's repository, owner/name
	task    string
	head    string // the card's head commit, on its branch
}

// newRig builds the rig; with cluster the runner reads the death records of
// CI runner pods from the store.
func newGateRig(t *testing.T, cluster bool) *gateRig { return newGateRigIn(t, cluster, repoFull) }

// newRigIn builds the rig with the card on repository full, which is the
// project's only when it is repoFull.
func newGateRigIn(t *testing.T, cluster bool, full string) *gateRig {
	t.Helper()
	ctx := context.Background()
	pg := factorydtest.Store(t, "chain")
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Projects = map[string]policy.ProjectConfig{"repo": {Repository: repoFull, Objects: policy.ObjectsFactory}}
	v, _, err := pg.RecordPolicy(ctx, "chainchecks", tree)
	if err != nil {
		t.Fatal(err)
	}
	fj := forgetest.New(t)
	fj.AddUser(gateProjectsUser, "projects-pw")
	fj.AddToken(gateProjectsToken, gateProjectsUser)
	fj.AddRepo(full, map[string]string{"README.md": "repo\n"})
	fj.Grant(full, fj.BotUser, "write")
	fj.Grant(full, gateProjectsUser, "write")
	head := fj.Commit(full, "card", "the card's work", map[string]string{"x.go": "package x\n"})
	store := objectstest.New(t)
	obj := &objects.S3{Endpoint: store.URL, Region: store.Region, Bucket: store.Bucket, AccessKey: store.AccessKey, SecretKey: store.SecretKey}
	r := &gateRig{t: t, pg: pg, fj: fj, objects: obj, head: head, repo: full, n: cards.Add(1),
		f: &forge.Forgejo{BaseURL: fj.URL, PublicURL: "https://git.example", BotUser: fj.BotUser, BotPassword: fj.BotPassword, ProjectsToken: gateProjectsToken}}
	r.cfg = factorydtest.Config(func() policy.Version { return v })
	r.cfg.ChecksPoll = 20 * time.Millisecond
	if cluster {
		r.cfg.Cluster = pg
	}
	r.build()
	r.task = fmt.Sprintf("t-chainchecks-%d", r.n)
	if err := pg.CreateTask(ctx, kernel.Task{ID: r.task, Kind: "agent", Track: "direct", Status: "running", Repository: full, Objective: "fix it", BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	return r
}

// build makes the runner of the rig's configuration and Forgejo client.
func (r *gateRig) build() {
	r.t.Helper()
	runner, err := factoryd.NewRunner(r.cfg, r.pg, nil, r.f, nil, r.objects, &factoryd.SupervisorModel{})
	if err != nil {
		r.t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	r.t.Cleanup(runner.WaitRungs)
	r.runner = runner
}

// status reports a check on the card's head as Forgejo Actions does: its
// target is the path of the run's job, relative to the host.
func (r *gateRig) status(state, check, target string) { r.statusAt(r.head, state, check, target) }

// statusAt reports a check on commit sha. forgetest.AddStatus names an
// absolute target of run 1, so the status is posted with its target
// through the fake's statuses route. It reports a failure with Errorf, so
// a goroutine that plays CI may call it.
func (r *gateRig) statusAt(sha, state, check, target string) {
	body, _ := json.Marshal(map[string]string{"state": state, "context": check, "target_url": target, "description": state})
	req, err := http.NewRequest(http.MethodPost, r.fj.URL+"/api/v1/repos/"+r.repo+"/statuses/"+sha, bytes.NewReader(body))
	if err != nil {
		r.t.Error(err)
		return
	}
	req.Header.Set("Authorization", "token "+gateProjectsToken)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Error(err)
		return
	}
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		r.t.Errorf("status %s: %d", check, res.StatusCode)
	}
}

// run adds run index of the card's head with its jobs, each log keyed by
// attempt.
func (r *gateRig) run(index int64, jobs ...forgetest.Job) *forgetest.Run {
	r.t.Helper()
	return r.fj.AddRun(r.repo, forgetest.Run{Index: index, Status: "failure", CommitSHA: r.head}, jobs...)
}

// edit changes job id under the fake's lock.
func (r *gateRig) edit(id int64, fn func(j *forgetest.Job)) {
	repo := r.fj.Repo(r.repo)
	r.fj.Edit(func() {
		for _, run := range repo.Actions.Runs {
			for _, j := range run.Jobs {
				if j.ID == id {
					fn(j)
				}
			}
		}
	})
}

// requests counts the requests whose method and path are those given.
func (r *gateRig) requests(method, path string) int {
	n := 0
	for _, q := range r.fj.Requests() {
		if q.Method == method && q.Path == path {
			n++
		}
	}
	return n
}

// activity runs activity name on the runner, the activity's context a child
// of ctx.
func (r *gateRig) activity(ctx context.Context, name string, args ...any) (converter.EncodedValue, error) {
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	env.SetWorkerOptions(worker.Options{BackgroundActivityContext: ctx})
	r.runner.RegisterActivities(env)
	return env.ExecuteActivity(name, args...)
}

// waitOnce runs the checks wait on the card's head once, at most a minute.
func (r *gateRig) waitOnce() activityio.ChecksResult {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	val, err := r.activity(ctx, stepnames.ActivityWaitChecks, r.task, r.head, false)
	var res activityio.ChecksResult
	if err != nil || val.Get(&res) != nil {
		r.t.Fatalf("WaitChecks: %v", err)
	}
	return res
}

// waitChecks runs the checks wait on the card's head, and
// again after a re-run it asked for, as the workflow does.
func (r *gateRig) waitChecks() activityio.ChecksResult {
	r.t.Helper()
	for {
		before, res := r.allReruns(), r.waitOnce()
		if res.State != activityio.ChecksHeld || r.allReruns() == before {
			return res
		}
	}
}

// allReruns counts the re-runs asked of Forgejo.
func (r *gateRig) allReruns() (n int) {
	for _, q := range r.fj.Requests() {
		if q.Method == http.MethodPost && strings.HasSuffix(q.Path, "/rerun") {
			n++
		}
	}
	return n
}

// headChecks reads the card's head once.
func (r *gateRig) headChecks() activityio.ChecksResult {
	r.t.Helper()
	val, err := r.activity(context.Background(), stepnames.ActivityHeadChecks, r.task, r.head)
	var res activityio.ChecksResult
	if err != nil || val.Get(&res) != nil {
		r.t.Fatalf("HeadChecks: %v", err)
	}
	return res
}

// after plays CI: fn runs once Forgejo has served the n-th request of method
// and path.
func (r *gateRig) after(n int, method, path string, fn func()) {
	var served atomic.Int64
	r.fj.After(method+" "+path, func(*http.Request, int) {
		if served.Add(1) == int64(n) {
			fn()
		}
	})
}

// rerunPath is the path of the rerun of job id.
func (r *gateRig) rerunPath(id int64) string {
	return fmt.Sprintf("/api/v1/repos/%s/actions/jobs/%d/rerun", r.repo, id)
}

// uuid is the registration UUID of the rig's n-th runner.
func (r *gateRig) uuid(n int) string { return fmt.Sprintf("00000000-0000-4000-%04d-%012d", r.n, n) }

// openedBy is a job log whose opening line, as forgejo-runner 13 writes it,
// names the runner of UUID runner, before body.
func openedBy(runner, body string) string {
	return "2026-11-23T10:00:00.0000000Z Runner " + runner + " (version:v13.2.1) received task 7 of job check, triggered by event: pull_request\n" + body
}

// death stores the death record of the CI runner pod of UUID runner.
func (r *gateRig) death(runner string, rec kube.DeathRecord) {
	if err := r.pg.PutPodDeath(context.Background(), kube.PodDeath{Kind: "ci", Runner: runner, Record: rec}); err != nil {
		r.t.Error(err)
	}
}

// timelineStep is the last line of the card's timeline of step.
func (r *gateRig) timelineStep(step string) map[string]any {
	r.t.Helper()
	body, err := r.objects.Get(context.Background(), "sessions/"+r.task+"/timeline.jsonl")
	if err != nil {
		r.t.Fatal(err)
	}
	var last map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(body), []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(line, &m) == nil && m["step"] == step {
			last = m
		}
	}
	if last == nil {
		r.t.Fatalf("the timeline has no %s step:\n%s", step, body)
	}
	return last
}

// requestApproval opens the card's merge request on its head, its checks
// red or not, and answers the spec the request holds.
func (r *gateRig) requestApproval(red bool) factoryd.MergeSpec {
	r.t.Helper()
	in := gateresults.ApprovalInput{PR: gateresults.PullRequest{Number: 9}, Commit: r.head,
		Gates: gateresults.GateResults{Policy: gateresults.PolicyGate{Class: "high", PolicyVersion: 7}}, RedChecks: red}
	if _, err := r.activity(context.Background(), stepnames.ActivityRequestApproval, r.task, in); err != nil {
		r.t.Fatalf("RequestApproval: %v", err)
	}
	pending, err := r.pg.ApprovalRequests(context.Background(), "pending")
	if err != nil {
		r.t.Fatal(err)
	}
	for _, a := range pending {
		if a.TaskID == r.task {
			var spec factoryd.MergeSpec
			if err := json.Unmarshal(a.Spec, &spec); err != nil {
				r.t.Fatal(err)
			}
			return spec
		}
	}
	r.t.Fatalf("no pending request of %s among %+v", r.task, pending)
	return factoryd.MergeSpec{}
}

// logLines is go test output as Forgejo serves a job's log: every line
// after a timestamp.
func logLines(lines ...string) string {
	var b strings.Builder
	for i, l := range lines {
		fmt.Fprintf(&b, "2026-11-10T10:48:4%d.1723690Z %s\n", i%10, l)
	}
	return b.String()
}
