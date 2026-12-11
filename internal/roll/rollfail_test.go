package roll_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// rtSQL runs up now and down when the test ends: a failure of the store that
// only the statement it breaks sees.
func (w *rtWorld) rtSQL(up, down string) {
	w.t.Helper()
	ctx := context.Background()
	if _, err := w.store.DB().ExecContext(ctx, up); err != nil {
		w.t.Fatalf("%s: %v", up, err)
	}
	w.t.Cleanup(func() { _, _ = w.store.DB().ExecContext(ctx, down) })
}

// rtBreak makes every statement on table fail until the test ends.
func (w *rtWorld) rtBreak(table string) {
	w.t.Helper()
	w.rtSQL(`ALTER TABLE `+table+` RENAME TO `+table+`_x`, `ALTER TABLE `+table+`_x RENAME TO `+table)
}

// rtBefore runs fn(n) before the fake answers the nth request match accepts,
// so a test can change the world between two calls of one activity.
func (w *rtWorld) rtBefore(match func(r *http.Request) bool, fn func(n int)) {
	w.t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if match(r) {
			mu.Lock()
			n++
			c := n
			mu.Unlock()
			fn(c)
		}
		w.f.ServeHTTP(rw, r)
	}))
	w.t.Cleanup(srv.Close)
	w.fj.BaseURL = srv.URL
	w.t.Cleanup(func() { w.fj.BaseURL = w.f.URL })
}

// mergedRollWithRetiree leaves a merged roll and a failed roll card older
// than it that it retires.
func (w *rtWorld) mergedRollWithRetiree() {
	w.t.Helper()
	ctx := context.Background()
	w.rtFailedAttempts("aaaaaaa9", 1)
	if _, err := w.store.PGStore.SettleRollRequests(ctx); err != nil {
		w.t.Fatal(err)
	}
	w.rtTask("t-good", factoryd.SourceRoll, "running")
	w.rtReq("bbbbbbb9", 9, factoryd.RollOpened, "t-good")
	if err := w.store.MarkRollsCommitted(ctx, "t-good", []string{"bbbbbbb9"}, "h"); err != nil {
		w.t.Fatal(err)
	}
	w.rtSetStatus("t-good", "done")
	if _, err := w.store.PGStore.SettleRollRequests(ctx); err != nil {
		w.t.Fatal(err)
	}
}

// A store that cannot say which cards a merged roll retires leaves them
// open; the roller logs it and the next poll tries again.
func TestARetireeReadThatFailsIsLoggedAndTriedAgain(t *testing.T) {
	for name, up := range map[string][2]string{
		"the merged roll":   {`ALTER TABLE roll_requests ALTER COLUMN settled_at TYPE text USING settled_at::text`, `ALTER TABLE roll_requests ALTER COLUMN settled_at TYPE timestamptz USING settled_at::timestamptz`},
		"the retired cards": {`ALTER TABLE intake_events RENAME TO intake_events_x`, `ALTER TABLE intake_events_x RENAME TO intake_events`},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRtWorld(t)
			w.mergedRollWithRetiree()
			w.rtSQL(up[0], up[1])
			w.polls(2)
			if n := strings.Count(w.logged(), "read the cards a merged roll retires"); n < 1 {
				t.Fatalf("the failed read was not logged: %s", w.logged())
			}
		})
	}
}

// A card whose close Forgejo refuses stays open, logged, and closes with a
// later poll.
func TestARetiredCardWhoseCloseFailsClosesOnALaterPoll(t *testing.T) {
	w := newRtWorld(t)
	w.mergedRollWithRetiree()
	w.f.FailTimes("PATCH /api/v1/repos/{owner}/{repo}/issues/{n}", 5, http.StatusInternalServerError, `{"message":"down"}`)
	w.polls(1)
	if !strings.Contains(w.logged(), "which roll card") {
		t.Fatalf("the refused close was not logged: %s", w.logged())
	}
}

// The card's Retry the roll fails whole when the store cannot read, delete or
// count: nothing is closed and the card can be pressed again.
func TestRetryRollFailsWholeWhenTheStoreCannot(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(w *rtWorld){
		"reading the failed rolls": func(w *rtWorld) { w.rtBreak("roll_requests") },
		"deleting a failed roll": func(w *rtWorld) {
			w.rtSQL(`CREATE OR REPLACE FUNCTION rt_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`, `DROP FUNCTION IF EXISTS rt_refuse() CASCADE`)
			w.rtSQL(`CREATE TRIGGER rt_refuse BEFORE DELETE ON roll_requests FOR EACH ROW EXECUTE FUNCTION rt_refuse()`, `DROP TRIGGER IF EXISTS rt_refuse ON roll_requests`)
		},
		"reading the open plans": func(w *rtWorld) { w.rtBreak("events") },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			w := newRtWorld(t)
			w.rtFailedAttempts("aaaaaaa6", 3)
			w.polls(1)
			card := w.rtCards(factoryd.SourceRollFailed)[0]
			breakIt(w)
			if err := factoryd.RetryRoll(ctx, w.store.PGStore, w.fj, card); err == nil {
				t.Fatal("RetryRoll succeeded with the store failing")
			}
		})
	}
}

// armKube fails the next n requests to the cluster once the roller reads
// main's runs, after its poll's own resume went through.
func (w *rtWorld) armKube(n int) {
	w.t.Helper()
	var once sync.Once
	w.rtBefore(func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/actions/runs") }, func(int) {
		once.Do(func() {
			faults := make([]kubetest.Fault, n)
			for i := range faults {
				faults[i] = kubetest.Status(http.StatusForbidden, "no")
			}
			w.kube.Fail(faults...)
		})
	})
}

// A resume Flux refuses after the poll's own went through ends the poll
// before the roll is filed: the commit stays unjudged and the roller logs it.
func TestAResumeRefusedWhileFilingFilesNoRoll(t *testing.T) {
	w := newRtWorld(t)
	sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
	w.armKube(1)
	w.polls(1)
	if _, ok := w.request(sha); ok {
		t.Fatalf("a roll was filed with the resume refused\nlog: %s", w.logged())
	}
	if !strings.Contains(w.logged(), "could not be resumed") {
		t.Fatalf("log: %s", w.logged())
	}
}

// The same refusal on a commit that changes no image and waits for Flux.
func TestAResumeRefusedWhileAQueuedCommitWaitsEndsThePoll(t *testing.T) {
	w := newRtWorld(t)
	ctx := context.Background()
	if err := w.store.CreateTask(ctx, factoryd.Task{ID: "t-plan", IssueNumber: 41, Repository: rtCode, Kind: "agent", Track: "plan", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.CreateTask(ctx, factoryd.Task{ID: "t-c", Source: factoryd.SourcePlan, Parent: "t-plan", PlanKey: "a", Repository: rtCode, Kind: "agent", Track: "direct", Status: "in-review"}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.SetGate(ctx, "t-c", factoryd.GateMergeQueue, time.Now()); err != nil {
		t.Fatal(err)
	}
	sha := w.push("docs", map[string]string{"README.md": "more\n"}, "success", true)
	w.publishCommit(sha, w.pins)
	w.armKube(2)
	w.polls(1)
	if _, ok := w.request(sha); ok {
		t.Fatalf("the commit was judged\nlog: %s", w.logged())
	}
	if !strings.Contains(w.logged(), "could not be resumed") {
		t.Fatalf("log: %s", w.logged())
	}
}

// A Kustomization Flux answers with garbage is logged once as unreadable and
// counts as not applied yet.
func TestAnUnreadableKustomizationCountsAsNotAppliedAndIsLoggedOnce(t *testing.T) {
	w := newRtWorld(t)
	w.kube.Put(rtKustomization, `{"spec":{"suspend":false},"status":"garbled"}`)
	ctx := context.Background()
	if err := w.store.CreateTask(ctx, factoryd.Task{ID: "t-plan", IssueNumber: 41, Repository: rtCode, Kind: "agent", Track: "plan", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.CreateTask(ctx, factoryd.Task{ID: "t-c", Source: factoryd.SourcePlan, Parent: "t-plan", PlanKey: "a", Repository: rtCode, Kind: "agent", Track: "direct", Status: "in-review"}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.SetGate(ctx, "t-c", factoryd.GateMergeQueue, time.Now()); err != nil {
		t.Fatal(err)
	}
	sha := w.push("docs", map[string]string{"README.md": "more\n"}, "success", true)
	w.publishCommit(sha, w.pins)
	w.polls(3)
	if n := strings.Count(w.logged(), "the factory's Kustomization could not be read"); n != 1 {
		t.Fatalf("logged %d times: %s", n, w.logged())
	}
	if _, ok := w.request(sha); ok {
		t.Fatal("judged with Flux unreadable")
	}
}

// A failing queue-pause read ends the poll with its error, logged.
func TestAFailingMainStateReadEndsThePoll(t *testing.T) {
	w := newRtWorld(t)
	w.push("broken", map[string]string{"a.go": "package a\n"}, "failure", false)
	w.rtBreak("queue_pauses")
	w.polls(2)
	if !strings.Contains(w.logged(), "roller: ") || !strings.Contains(w.logged(), "queue_pauses") {
		t.Fatalf("the failed read was not logged: %s", w.logged())
	}
}

// A hold with no run on main, or whose newest commit is Deploy now's, marks
// nothing.
func TestAHoldMarksNothingWithoutARunOrForDeployNowsCommit(t *testing.T) {
	w := newRtWorld(t)
	w.rtOpenPlan("t-plan", 40)
	w.polls(1)
	sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
	if err := w.store.SetDeployNow(context.Background(), rtCode, sha, time.Now(), factoryd.Event{}); err != nil {
		t.Fatal(err)
	}
	w.polls(1)
	if st, d := w.status(sha); strings.Contains(d, "held:") {
		t.Fatalf("Deploy now's commit was marked held: %q %q", st, d)
	}
}

// Deploy now's window ends once its commit's roll merged and Flux applied
// it: the next poll clears it.
func TestDeployNowEndsOnceItsRollMergedAndFluxAppliedIt(t *testing.T) {
	w := newRtWorld(t)
	w.rtOpenPlan("t-plan", 40)
	sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
	ctx := context.Background()
	if err := w.store.SetDeployNow(ctx, rtCode, sha, time.Now(), factoryd.Event{}); err != nil {
		t.Fatal(err)
	}
	w.polls(2)
	r, ok := w.request(sha)
	if !ok || r.State != factoryd.RollOpened {
		t.Fatalf("Deploy now's commit did not roll: %+v %v\nlog: %s", r, ok, w.logged())
	}
	if err := w.store.MarkRollsCommitted(ctx, r.TaskID, []string{sha}, "h"); err != nil {
		t.Fatal(err)
	}
	w.rtSetStatus(r.TaskID, "done")
	w.kube.Put(rtKustomization, `{"spec":{"suspend":true},"status":{"lastAppliedRevision":"main@sha1:`+sha+`"}}`)
	w.polls(2)
	var got string
	if err := w.store.DB().QueryRowContext(ctx, `SELECT deploy_now FROM releases WHERE repository = $1`, rtCode).Scan(&got); err != nil || got != "" {
		t.Fatalf("deploy_now = %q, %v; want cleared\nlog: %s", got, err, w.logged())
	}
}

// A refused suspend is noted once on the hold's ask.
func TestARefusedSuspendIsNotedOnceOnTheHoldsAsk(t *testing.T) {
	w := newRtWorld(t)
	w.rtOpenPlan("t-plan", 40)
	is := w.f.AddIssue(rtCode, w.f.BotUser, "Production is held", "body")
	if err := w.store.CreateTask(context.Background(), factoryd.Task{ID: "t-ask", IssueNumber: is.Number, Repository: rtCode, Kind: "human", Source: factoryd.SourceProductionHeld, Status: "waiting-human"}); err != nil {
		t.Fatal(err)
	}
	w.kube.Fail(kubetest.Status(http.StatusForbidden, "no"), kubetest.Status(http.StatusForbidden, "no"), kubetest.Status(http.StatusForbidden, "no"))
	w.polls(3)
	if got := len(w.f.Issue(rtCode, is.Number).Comments); got != 1 {
		t.Fatalf("%d notes on the ask, want one\nlog: %s", got, w.logged())
	}
}

// A refused card of an older run closes when a newer roll merged.
func TestAMergedRollClosesTheRefusedCardOfAnOlderRun(t *testing.T) {
	w := newRtWorld(t)
	ctx := context.Background()
	w.rtTask("t-ref", factoryd.SourceRollRefused, "waiting-human")
	w.rtReq("ccccccc1", 2, factoryd.RollRefused, "t-ref")
	w.rtTask("t-good", factoryd.SourceRoll, "running")
	w.rtReq("ddddddd1", 9, factoryd.RollOpened, "t-good")
	if err := w.store.MarkRollsCommitted(ctx, "t-good", []string{"ddddddd1"}, "h"); err != nil {
		t.Fatal(err)
	}
	w.rtSetStatus("t-good", "done")
	w.polls(2)
	if !strings.Contains(w.logged(), "card ") || !strings.Contains(w.logged(), "closes") {
		t.Fatalf("log: %s", w.logged())
	}
	events, _ := w.store.IntakeEvents(ctx, "t-ref")
	if !strings.Contains(w.logged(), "merged: card") || len(events) == 0 {
		t.Fatalf("the refused card was not closed: %+v\nlog: %s", events, w.logged())
	}
}

// Retry the roll says the roll starts once no plan is open on main only
// while a plan is open, in the log and in the card's closing comment.
func TestRetryRollSaysWhenOnlyWhileAPlanIsOpen(t *testing.T) {
	for name, open := range map[string]bool{"a plan is open": true, "no plan is open": false} {
		t.Run(name, func(t *testing.T) {
			w := newRtWorld(t)
			w.rtFailedAttempts("aaaaaaa7", 3)
			w.polls(1)
			card := w.rtCards(factoryd.SourceRollFailed)[0]
			if open {
				w.rtOpenPlan("t-plan", 40)
			}
			if err := factoryd.RetryRoll(context.Background(), w.store.PGStore, w.fj, card); err != nil {
				t.Fatal(err)
			}
			events, err := w.store.IntakeEvents(context.Background(), card.ID)
			if err != nil {
				t.Fatal(err)
			}
			said := false
			for _, e := range events {
				if e.Kind == factoryd.IntakeFactoryClosed {
					said = strings.Contains(e.Body, " once no plan is open on main")
				}
			}
			if logged := strings.Contains(w.logged(), "the roll starts again once no plan is open on main"); logged != open {
				t.Fatalf("the log names the wait = %v, want %v: %s", logged, open, w.logged())
			}
			if said != open {
				t.Fatalf("the closing comment names the wait = %v, want %v: %+v", said, open, events)
			}
		})
	}
}

// A run newer than the open roll waits while the roll's pull request is not
// open yet: it folds in once the pull request is.
func TestARunWaitsWhileTheOpenRollHasNoPullRequestYet(t *testing.T) {
	w := newRtWorld(t)
	_, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	second := w.push("two", map[string]string{"b.go": "package b\n"}, "success", true)
	w.publishCommit(second, w.pins.with(2, "att-2", "factory-gateway"))
	w.polls(2)
	if _, ok := w.request(second); ok {
		t.Fatal("the run folded in before the roll's pull request opened")
	}
	if _, err := w.rollCommit(task); err != nil {
		t.Fatal(err)
	}
	w.openPull(task)
	w.polls(2)
	if r, ok := w.request(second); !ok || r.TaskID != task {
		t.Fatalf("the run did not fold in once the pull request opened: %+v %v", r, ok)
	}
}

// A main whose factoryd.yaml names no FACTORY_COMMIT cannot be judged: the
// roller logs what to restore and files nothing.
func TestAMainWithoutAPinnedCommitFilesNothingAndSaysWhatToRestore(t *testing.T) {
	w := newRtWorld(t)
	cur, _ := w.f.File(rtCode, "main", "k8s/factoryd.yaml")
	cur = strings.ReplaceAll(cur, "FACTORY_COMMIT", "FACTORY_COMMIT_GONE")
	w.f.Commit(rtCode, "main", "oops", map[string]string{"k8s/factoryd.yaml": cur})
	sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
	w.polls(2)
	if _, ok := w.request(sha); ok {
		t.Fatal("a roll was filed")
	}
	if !strings.Contains(w.logged(), "names no FACTORY_COMMIT of 40 hex digits: restore the pin the roll writes") {
		t.Fatalf("log: %s", w.logged())
	}
}

// A carried pull request whose title Forgejo cannot read still lists, by
// number, and the roll is filed.
func TestACarriedPullRequestWhoseTitleFailsToReadStillListsByNumber(t *testing.T) {
	w := newRtWorld(t)
	w.f.Commit(rtCode, "b-keys", "Keys", map[string]string{"keys.go": "package keys\n"})
	pr := w.f.AddPull(rtCode, "", "b-keys", "main", w.f.BotUser, "Keys").Number
	merge := w.f.Commit(rtCode, "main", "Merge pull request 'Keys' (#"+strconv.FormatInt(pr, 10)+") from factory-agent/x:factory/t-agent1 into main", map[string]string{"keys.go": "package keys\n"})
	w.rtTask("t-keys", factoryd.SourcePlan, "merged")
	if _, err := w.store.DB().ExecContext(context.Background(), `UPDATE tasks SET pr_number = $2, merge_commit = $3, finished_at = now() WHERE id = $1`, "t-keys", pr, merge); err != nil {
		t.Fatal(err)
	}
	sha := w.push("direct", map[string]string{"b.go": "package b\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "a", "factory-gateway"))
	w.f.Fail("GET /api/v1/repos/{owner}/{repo}/pulls/{rest...}", http.StatusInternalServerError, `{"message":"down"}`)
	w.polls(2)
	task, ok, _ := w.store.OpenRollTask(context.Background(), rtCode)
	if !ok {
		t.Fatalf("no roll filed\nlog: %s", w.logged())
	}
	if !strings.Contains(task.Objective, "#"+strconv.FormatInt(pr, 10)) {
		t.Fatalf("the roll does not list pull request #%d:\n%s", pr, task.Objective)
	}
	if !strings.Contains(w.logged(), "title:") {
		t.Fatalf("log: %s", w.logged())
	}
}

// A commit that carries nothing the roller can list says none found.
func TestARollThatCarriesNoListableCommitSaysNoneFound(t *testing.T) {
	w := newRtWorld(t)
	w.f.Commit(rtCode, "main", "roll abcdef0: hand\n\nMain CI's push run 98 published", rtManifests(w.pins, w.r0))
	sha := w.push("roll abcdef1: next\n\nMain CI's push run 99 published", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "a", "factory-gateway"))
	w.polls(2)
	task, ok, _ := w.store.OpenRollTask(context.Background(), rtCode)
	if !ok || !strings.Contains(task.Objective, "none found") {
		t.Fatalf("task = %+v, %v\nlog: %s", task.Objective, ok, w.logged())
	}
}

// A failing project read, filing or refusal forgets the request, so the next
// poll judges the commit again.
func TestAFailureWhileFilingForgetsTheRequestAndTheNextPollFilesIt(t *testing.T) {
	cases := map[string]func(w *rtWorld){
		"a missing project": func(w *rtWorld) { w.rtBreak("projects") },
		"a refused issue": func(w *rtWorld) {
			w.f.FailTimes("POST /api/v1/repos/{owner}/{repo}/issues", 1, http.StatusInternalServerError, `{"message":"down"}`)
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			w := newRtWorld(t)
			sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
			w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
			breakIt(w)
			w.polls(1)
			if _, ok := w.request(sha); ok {
				t.Fatalf("a request stayed after the failure\nlog: %s", w.logged())
			}
		})
	}
}

// rtRefuseInserts makes the store refuse a new task of source.
func (w *rtWorld) rtRefuseInserts(source string) {
	w.t.Helper()
	w.rtSQL(`CREATE OR REPLACE FUNCTION rt_refuse_task() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`, `DROP FUNCTION IF EXISTS rt_refuse_task() CASCADE`)
	w.rtSQL(`CREATE TRIGGER rt_refuse_task BEFORE INSERT ON tasks FOR EACH ROW WHEN (NEW.source = '`+source+`') EXECUTE FUNCTION rt_refuse_task()`, `DROP TRIGGER IF EXISTS rt_refuse_task ON tasks`)
}

// A refusal whose card the store cannot file leaves no request, so every poll
// judges the commit again.
func TestARefusalWhoseCardFailsLeavesNoRequest(t *testing.T) {
	w := newRtWorld(t)
	sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	next := w.pins.with(1, "a", "factory-gateway")
	for _, img := range rtImages {
		w.pushImage(factoryd.ShortSHA(sha), img, next[img])
	}
	w.rtRefuseInserts("roll-refused")
	w.polls(2)
	if _, ok := w.request(sha); ok {
		t.Fatalf("a request stayed\nlog: %s", w.logged())
	}
}

func (w *rtWorld) forkRepo() factoryd.Repo {
	return w.fj.Fork(factoryd.Repo{Owner: "sf", Name: "ai-software-factory-code"})
}

// resetBranch cuts the roll's branch on the fork again at sha and forgets
// what the store recorded of its commits, as a run that died after cutting
// leaves it.
func (w *rtWorld) resetBranch(task, sha string) {
	w.t.Helper()
	ctx := context.Background()
	fork := w.forkRepo()
	if err := w.fj.DeleteBranch(ctx, fork.Owner, fork.Name, "factory/"+task); err != nil {
		w.t.Fatal(err)
	}
	if err := w.fj.CreateBranchAt(ctx, fork, "factory/"+task, sha); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.store.DB().ExecContext(ctx, `UPDATE roll_requests SET committed = false, head = NULL WHERE task_id = $1`, task); err != nil {
		w.t.Fatal(err)
	}
}

func (w *rtWorld) taskBase(task string) string {
	w.t.Helper()
	t, _, err := w.store.Task(context.Background(), task)
	if err != nil {
		w.t.Fatal(err)
	}
	return t.SHA
}

// A branch the roller cut and wrote nothing to is cut anew by the next
// RollCommit, which writes the commit.
func TestRollCommitWritesOnABranchThatHoldsNoCommit(t *testing.T) {
	w := newRtWorld(t)
	_, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	if _, err := w.rollCommit(task); err != nil {
		t.Fatal(err)
	}
	w.resetBranch(task, w.taskBase(task))
	head, err := w.rollCommit(task)
	if err != nil || head == w.taskBase(task) {
		t.Fatalf("RollCommit = %q, %v; want a written commit", head, err)
	}
}

// A commit that is not the roll's write, whether it changes another file or
// the roll's files to other content, is refused for good.
func TestRollCommitRefusesAnUnrecordedCommitThatIsNotItsWrite(t *testing.T) {
	cases := map[string]map[string]string{
		"another file":       {"extra.txt": "x\n"},
		"other roll content": {"k8s/deployment.yaml": "kind: Nothing\n"},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			w := newRtWorld(t)
			_, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
			if _, err := w.rollCommit(task); err != nil {
				t.Fatal(err)
			}
			w.resetBranch(task, w.taskBase(task))
			w.f.Commit(w.f.BotUser+"/ai-software-factory-code", "factory/"+task, "a stranger's", files)
			_, err := w.rollCommit(task)
			if err == nil || !strings.Contains(err.Error(), "a roll adopts only the commit it writes on its cut") {
				t.Fatalf("RollCommit = %v", err)
			}
		})
	}
}

// Two commits of a stranger on the branch are no empty commit on the written
// one: they are refused like any other.
func TestRollCommitRefusesTwoStrangerCommitsOnItsWrite(t *testing.T) {
	w := newRtWorld(t)
	_, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	if _, err := w.rollCommit(task); err != nil {
		t.Fatal(err)
	}
	fork := w.f.BotUser + "/ai-software-factory-code"
	w.f.Commit(fork, "factory/"+task, "one", map[string]string{"x.txt": "1\n"})
	w.f.Commit(fork, "factory/"+task, "two", map[string]string{"y.txt": "2\n"})
	if _, err := w.rollCommit(task); err == nil || !strings.Contains(err.Error(), "a roll adopts only the commit it writes on its cut") {
		t.Fatalf("RollCommit = %v", err)
	}
}

// A manifest naming two FACTORY_COMMIT values cannot be set to the cut: the
// roll ends for good, naming the count.
func TestRollCommitRefusesAMainWithTwoPinnedCommits(t *testing.T) {
	w := newRtWorld(t)
	cur, _ := w.f.File(rtCode, "main", "k8s/factoryd.yaml")
	extra := "        - name: FACTORY_COMMIT\n          value: \"" + w.c0 + "\"\n"
	cur = strings.Replace(cur, "        - name: FACTORY_COMMIT\n", extra+"        - name: FACTORY_COMMIT\n", 1)
	w.f.Commit(rtCode, "main", "two pins", map[string]string{"k8s/factoryd.yaml": cur})
	_, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	_, err := w.rollCommit(task)
	if err == nil || !strings.Contains(err.Error(), "2 FACTORY_COMMIT values, want exactly 1") {
		t.Fatalf("RollCommit = %v", err)
	}
}

// A refused note on the hold's ask is the poll's error, logged.
func TestAFailedNoteOnTheHoldsAskIsLogged(t *testing.T) {
	w := newRtWorld(t)
	w.rtOpenPlan("t-plan", 40)
	is := w.f.AddIssue(rtCode, w.f.BotUser, "Production is held", "body")
	if err := w.store.CreateTask(context.Background(), factoryd.Task{ID: "t-ask", IssueNumber: is.Number, Repository: rtCode, Kind: "human", Source: factoryd.SourceProductionHeld, Status: "waiting-human"}); err != nil {
		t.Fatal(err)
	}
	w.kube.Fail(kubetest.Status(http.StatusForbidden, "no"), kubetest.Status(http.StatusForbidden, "no"))
	w.f.Fail("POST /api/v1/repos/{owner}/{repo}/issues/{n}/comments", http.StatusInternalServerError, `{"message":"down"}`)
	w.polls(1)
	if !strings.Contains(w.logged(), "note the refused suspend on the hold's ask") {
		t.Fatalf("log: %s", w.logged())
	}
}

// A roll whose branch head the store wrote earlier, not its newest, is cut
// again with the freed requests; a branch or store that fails in between
// fails the call, and the next one writes.
func TestRollCommitAfterARebaseFailsWholeWhenTheReadAgainFails(t *testing.T) {
	cases := map[string]func(w *rtWorld, task string){
		"the branch is gone": func(w *rtWorld, task string) {
			fork := w.forkRepo()
			_ = w.fj.DeleteBranch(context.Background(), fork.Owner, fork.Name, "factory/"+task)
		},
		"the store fails": func(w *rtWorld, task string) { w.rtBreak("roll_requests") },
	}
	for name, hit := range cases {
		t.Run(name, func(t *testing.T) {
			w := newRtWorld(t)
			_, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
			head1, err := w.rollCommit(task)
			if err != nil {
				t.Fatal(err)
			}
			w.openPull(task)
			second := w.push("two", map[string]string{"b.go": "package b\n"}, "success", true)
			w.publishCommit(second, w.pins.with(2, "att-2", "factory-gateway"))
			w.polls(2)
			head2, err := w.rollCommit(task)
			if err != nil || head2 == head1 {
				t.Fatalf("second RollCommit = %q, %v", head2, err)
			}
			if _, err := w.store.DB().ExecContext(context.Background(), `UPDATE roll_requests SET head = $2 WHERE task_id = $1 AND run_id = (SELECT min(run_id) FROM roll_requests WHERE task_id = $1)`, task, head1); err != nil {
				t.Fatal(err)
			}
			fork := w.forkRepo()
			if err := w.fj.DeleteBranch(context.Background(), fork.Owner, fork.Name, "factory/"+task); err != nil {
				t.Fatal(err)
			}
			if err := w.fj.CreateBranchAt(context.Background(), fork, "factory/"+task, head1); err != nil {
				t.Fatal(err)
			}
			w.rtBefore(func(r *http.Request) bool {
				return r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/branches/factory/"+task)
			}, func(n int) {
				if n == 2 {
					hit(w, task)
				}
			})
			if _, err := w.rollCommit(task); err == nil {
				t.Fatal("RollCommit succeeded")
			}
		})
	}
}

// A main commit pushed between the judge and the write that removes a pin a
// roll bumps ends the roll through the moved-files rule, before the manifest
// is edited: every request a cut can carry already passed the pin check at
// main's files, which the cut equals.
func TestRollCommitEndsWhenMainLostAPinTheRollBumps(t *testing.T) {
	w := newRtWorld(t)
	sha, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	cur, _ := w.f.File(rtCode, "main", "k8s/deployment.yaml")
	i := strings.Index(cur, "@sha256:")
	cut := cur[:i] + ":latest" + cur[i+len("@sha256:")+64:]
	pushed := w.f.Commit(rtCode, "main", "unpin the gateway", map[string]string{"k8s/deployment.yaml": cut})
	w.f.AddStatus(rtCode, pushed, "ci / lint (push)", "success")
	_, err := w.rollCommit(task)
	if err == nil || !strings.Contains(err.Error(), "main changed k8s/deployment.yaml") {
		t.Fatalf("RollCommit = %v", err)
	}
	if _, ok := w.request(sha); ok {
		t.Fatal("the request stayed after the roll ended")
	}
}
