package roll_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// Deploy now's window ends once its commit's roll merged and Flux applied
// it: the next poll clears it.
func TestDeployNowEndsOnceItsRollMergedAndFluxAppliedIt(t *testing.T) {
	w := newRtWorld(t)
	w.rtOpenPlan("t-plan", 40)
	sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
	ctx := context.Background()
	if err := w.store.SetDeployNow(ctx, rtCode, sha, time.Now(), kernel.Event{}); err != nil {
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

// A refused card of an older run closes when a newer roll merged.
func TestAMergedRollClosesTheRefusedCardOfAnOlderRun(t *testing.T) {
	w := newRtWorld(t)
	ctx := context.Background()
	w.rtTask("t-ref", kernel.SourceRollRefused, "waiting-human")
	w.rtReq("ccccccc1", 2, factoryd.RollRefused, "t-ref")
	w.rtTask("t-good", kernel.SourceRoll, "running")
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

func (w *rtWorld) forkRepo() kernel.Repo {
	return w.fj.Fork(kernel.Repo{Owner: "sf", Name: "ai-software-factory-code"})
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
