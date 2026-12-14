package roll_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A commit that changed the control-plane image in both manifests rolls both
// Deployments: each gets its row, its times and its metrics as soon as it is
// live on the new image, the one still rolling is waited for. A watcher started
// again finds the rows and emits nothing twice.
func TestAnImageRollIsRecordedForEachDeploymentWhenItIsLive(t *testing.T) {
	w := newGrWatch(t, time.Hour)
	pins := grOldPins()
	pins.factoryd, pins.gateway = grNew, grNew
	sha := w.roll(pins, "2026-09-28T10:05:40Z")
	gw := grRegistry + "factory-gateway@" + grNew
	w.deploy("factoryd", grDeployment("2026-09-28T08:00:00Z", "2026-09-28T08:02:00Z", grRegistry+"factory-gateway@"+grOld))
	w.deploy("factory-gateway", grDeployment("2026-09-28T10:07:11Z", "2026-09-28T10:08:02Z", gw))

	w.step()

	gateway := factoryd.Roll{SHA: sha, Image: "gateway", Deployment: "factory-gateway",
		PushedAt: grT("2026-09-28T10:05:40Z"), AppliedAt: grT("2026-09-28T10:07:11Z"), LiveAt: grT("2026-09-28T10:08:02Z")}
	if got := w.rows(); !reflect.DeepEqual(got, map[string]factoryd.Roll{sha + "/gateway": gateway}) {
		t.Fatalf("rows after the gateway went live %+v", got)
	}

	w.deploy("factoryd", grDeployment("2026-09-28T10:07:10Z", "", gw))
	w.step()
	if got := w.rows(); len(got) != 1 {
		t.Fatalf("factoryd recorded while still rolling: %+v", got)
	}

	w.deploy("factoryd", grDeployment("2026-09-28T10:07:10Z", "2026-09-28T10:09:50Z", gw))
	w.steps(2)

	factorydRoll := factoryd.Roll{SHA: sha, Image: "factoryd", Deployment: "factoryd",
		PushedAt: grT("2026-09-28T10:05:40Z"), AppliedAt: grT("2026-09-28T10:07:10Z"), LiveAt: grT("2026-09-28T10:09:50Z")}
	if got, want := w.rows(), map[string]factoryd.Roll{sha + "/gateway": gateway, sha + "/factoryd": factorydRoll}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %+v, want %+v", got, want)
	}
	for _, line := range []string{
		" roll " + sha + " factory-gateway live (gateway): push to apply 91 s, apply to ready 51 s\n",
		" roll " + sha + " factoryd live (factoryd): push to apply 90 s, apply to ready 160 s\n",
	} {
		if !strings.Contains(w.logs.String(), line) {
			t.Fatalf("log %q lacks %q", w.logs.String(), line)
		}
	}
	for name, want := range map[string]map[string]grPoint{
		"factory.roll.duration": {"deployment=factory-gateway": {1, 142}, "deployment=factoryd": {1, 250}},
		"factory.roll.apply":    {"deployment=factory-gateway": {1, 91}, "deployment=factoryd": {1, 90}},
		"factory.roll.ready":    {"deployment=factory-gateway": {1, 51}, "deployment=factoryd": {1, 160}},
	} {
		if got := w.reader(name); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s %v, want %v", name, got, want)
		}
	}
	reads := w.reads("factoryd") + w.reads("factory-gateway")
	w.step()
	if got := w.reads("factoryd") + w.reads("factory-gateway"); got != reads {
		t.Fatalf("a recorded roll read the Deployments again: %d reads, had %d", got, reads)
	}

	w.restart(time.Hour)
	w.steps(2)

	if got := w.rows(); len(got) != 2 {
		t.Fatalf("rows after a restart %+v, want the two as they were", got)
	}
	for _, name := range []string{"factory.roll.duration", "factory.roll.apply", "factory.roll.ready"} {
		if got := w.reader(name); len(got) != 0 {
			t.Fatalf("%s emitted %v again after a restart", name, got)
		}
	}
}

// A later commit that changes one image rolls only the Deployments that carry
// it, whatever it leaves be: the gateway the worker's roll does not restart is
// not read. A commit that changed no image records nothing and says so.
func TestALaterCommitRollsOnlyTheImagesItChanged(t *testing.T) {
	w := newGrWatch(t, time.Hour)
	w.f.Commit(grCode, "main", "docs only", map[string]string{"k8s/notes.md": "# notes\n"})
	w.deploy("factoryd", grDeployment("2026-09-28T11:00:05Z", "2026-09-28T11:01:00Z", grRegistry+"factory-gateway@"+grOld,
		grRegistry+"ci-runner@"+grRunner, grRegistry+"opencode-worker@"+grWorkerNew))

	w.steps(2)

	if len(w.rows()) != 0 || w.reads("factoryd") != 0 || !strings.Contains(w.logs.String(), "changed no image") {
		t.Fatalf("a commit that changed no image: rows %v, reads %d, log %q", w.rows(), w.reads("factoryd"), w.logs.String())
	}

	pins := grOldPins()
	pins.worker = grWorkerNew
	sha := w.roll(pins, "2026-09-28T11:00:00Z")
	w.steps(2)

	want := map[string]factoryd.Roll{sha + "/worker": {SHA: sha, Image: "worker", Deployment: "factoryd",
		PushedAt: grT("2026-09-28T11:00:00Z"), AppliedAt: grT("2026-09-28T11:00:05Z"), LiveAt: grT("2026-09-28T11:01:00Z")}}
	if got := w.rows(); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %+v, want %+v", got, want)
	}
	if w.reads("factory-gateway") != 0 {
		t.Fatal("the gateway, which the worker's roll does not restart, was read")
	}
	if got := w.reader("factory.roll.duration"); !reflect.DeepEqual(got, map[string]grPoint{"deployment=factoryd": {1, 60}}) {
		t.Fatalf("roll duration %v, want one factoryd sample of 60 s", got)
	}
}

// The commit that adds a target's manifest rolls that target: its parent held
// no manifest of it, so nothing was pinned before.
func TestACommitThatAddsATargetsManifestRollsIt(t *testing.T) {
	without := grOldPins().files()
	delete(without, "k8s/fake-provider.yaml")
	w := newGrWatchOn(t, time.Hour, without)
	sha := w.roll(grOldPins(), "2026-12-09T10:00:00Z")
	w.deploy("fake-provider", grDeployment("2026-12-09T10:01:00Z", "2026-12-09T10:01:30Z", grRegistry+"fake-provider@"+grFakeProv))

	w.steps(2)

	want := map[string]factoryd.Roll{sha + "/fake-provider": {SHA: sha, Image: "fake-provider", Deployment: "fake-provider",
		PushedAt: grT("2026-12-09T10:00:00Z"), AppliedAt: grT("2026-12-09T10:01:00Z"), LiveAt: grT("2026-12-09T10:01:30Z")}}
	if got := w.rows(); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %+v, want %+v", got, want)
	}
}

// Without a push run there is no push time: nothing is recorded or emitted.
func TestARollWithoutAPushRunRecordsNothing(t *testing.T) {
	w := newGrWatch(t, time.Hour)
	pins := grOldPins()
	pins.gateway = grNew
	w.roll(pins, "")
	w.deploy("factory-gateway", grDeployment("2026-09-28T10:07:11Z", "2026-09-28T10:08:02Z", grRegistry+"factory-gateway@"+grNew))

	w.steps(3)

	if got := w.rows(); len(got) != 0 {
		t.Fatalf("recorded %v", got)
	}
	for _, name := range []string{"factory.roll.duration", "factory.roll.apply", "factory.roll.ready"} {
		if got := w.reader(name); len(got) != 0 {
			t.Fatalf("%s emitted %v", name, got)
		}
	}
	if !strings.Contains(w.logs.String(), "no push run for the commit") {
		t.Errorf("log %q, want the missing push run named", w.logs.String())
	}
}

// grMergeRoll lands a pull request of two commits on main as a merge commit,
// as factory-merge does, and answers the merge commit and the pull request's number.
// The first commit rolls the control-plane image, the second the worker.
func grMergeRoll(t *testing.T, w *grWatch, pushed string) (merge string, number int64) {
	t.Helper()
	first := grOldPins()
	first.factoryd, first.gateway = grNew, grNew
	w.f.Commit(grCode, "roll", "roll the control plane", first.files())
	first.worker = grWorkerNew
	w.f.Commit(grCode, "roll", "roll the worker", first.files())
	is := w.f.AddPull(grCode, "", "roll", "main", w.f.BotUser, "roll")
	if err := w.c.MergePullRequestAsBot(t.Context(), "sf", "code", is.Number, w.f.Branch(grCode, "roll"), forge.Attribution{}, "roll"); err != nil {
		t.Fatal(err)
	}
	pr, err := w.c.PullRequestState(t.Context(), "sf", "code", is.Number)
	if err != nil {
		t.Fatal(err)
	}
	w.f.AddRun(grCode, forgetest.Run{CommitSHA: pr.MergeCommit, Event: "push", Status: "success", Created: grT(pushed)})
	return pr.MergeCommit, is.Number
}

func grRolledDeployments(w *grWatch, workerLive bool) {
	gw := grRegistry + "factory-gateway@" + grNew
	worker := grRegistry + "opencode-worker@" + grWorkerOld
	if workerLive {
		worker = grRegistry + "opencode-worker@" + grWorkerNew
	}
	w.deploy("factoryd", grDeployment("2026-09-29T12:01:00Z", "2026-09-29T12:02:00Z", gw, grRegistry+"ci-runner@"+grRunner, worker))
	w.deploy("factory-gateway", grDeployment("2026-09-29T12:01:01Z", "2026-09-29T12:01:30Z", gw))
}

// factory-merge lands a roll as a merge commit, and the path query answers the
// roll branch's tip. The watcher records the merge against its first parent for
// every target of both of the branch's commits, the push time that of the merge's
// run.
func TestTheMergeOfARollPullRequestIsRecordedForEveryTargetItChanged(t *testing.T) {
	w := newGrWatch(t, time.Hour)
	merge, _ := grMergeRoll(t, w, "2026-09-29T12:00:00Z")
	grRolledDeployments(w, true)

	w.steps(3)

	row := func(image, dep, applied, live string) factoryd.Roll {
		return factoryd.Roll{SHA: merge, Image: image, Deployment: dep, PushedAt: grT("2026-09-29T12:00:00Z"), AppliedAt: grT(applied), LiveAt: grT(live)}
	}
	want := map[string]factoryd.Roll{
		merge + "/factoryd": row("factoryd", "factoryd", "2026-09-29T12:01:00Z", "2026-09-29T12:02:00Z"),
		merge + "/worker":   row("worker", "factoryd", "2026-09-29T12:01:00Z", "2026-09-29T12:02:00Z"),
		merge + "/gateway":  row("gateway", "factory-gateway", "2026-09-29T12:01:01Z", "2026-09-29T12:01:30Z"),
	}
	if got := w.rows(); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %+v, want %+v", got, want)
	}
}

// A roll's merge older than the closed-pull-request page the list reads is still
// found: the newest roll task's recorded pull request is read first, by its number.
func TestARollsMergePastTheClosedPageIsFoundByItsRecordedPullRequest(t *testing.T) {
	w := newGrWatch(t, time.Hour)
	w.f.DefaultItems = 2
	merge, number := grMergeRoll(t, w, "2026-09-29T12:00:00Z")
	if err := w.s.CreateTask(t.Context(), kernel.Task{ID: "t-roll", Kind: "agent", Track: "direct", Source: factoryd.SourceRoll, Repository: grCode, Status: "queued", RiskClass: "standard", BudgetEUR: 1, Objective: "o"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.DB().Exec(`UPDATE tasks SET pr_number = $1 WHERE id = 't-roll'`, number); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		w.f.Commit(grCode, fmt.Sprintf("later-%d", i), "later", map[string]string{fmt.Sprintf("later-%d.txt", i): "x\n"})
		later := w.f.AddPull(grCode, "", fmt.Sprintf("later-%d", i), "main", w.f.BotUser, "later")
		if err := w.c.MergePullRequestAsBot(t.Context(), "sf", "code", later.Number, w.f.Branch(grCode, fmt.Sprintf("later-%d", i)), forge.Attribution{}, "later"); err != nil {
			t.Fatal(err)
		}
	}
	grRolledDeployments(w, true)

	w.steps(3)

	if got := w.rows(); len(got) != 3 || got[merge+"/gateway"].SHA != merge {
		t.Fatalf("rows %+v, want the three rolls of merge %s", got, merge)
	}
}

// Past its timeout the watcher only logs, once: it records nothing for the
// Deployment that never went live, posts no commit status, and changes no roll
// request, which the roll task's own bound and the settle decide.
func TestTheWatcherOnlyLogsAtItsDeadline(t *testing.T) {
	w := newGrWatch(t, time.Nanosecond)
	merge, _ := grMergeRoll(t, w, "2026-09-29T12:00:00Z")
	grRolledDeployments(w, false)

	w.steps(4)

	if rows := w.rows(); len(rows) != 1 || rows[merge+"/gateway"].Deployment != "factory-gateway" {
		t.Fatalf("rows %+v, want only the gateway's", rows)
	}
	if n := strings.Count(w.logs.String(), "not live within"); n != 1 {
		t.Fatalf("the deadline logged %d times, want once: %q", n, w.logs.String())
	}
	for _, call := range w.f.Calls("POST") {
		if strings.Contains(call, "/statuses/") {
			t.Errorf("call %q, want no commit status", call)
		}
	}
}

// Before its deadline the watcher waits for a Deployment still rolling: it
// records the one that is live, logs nothing of a timeout, and records the other
// when it goes live, posting no commit status.
func TestTheWatcherWaitsForADeploymentStillRolling(t *testing.T) {
	w := newGrWatch(t, time.Hour)
	merge, _ := grMergeRoll(t, w, "2026-09-29T12:00:00Z")
	grRolledDeployments(w, false)

	w.steps(2)

	if rows := w.rows(); len(rows) != 1 || rows[merge+"/gateway"].SHA != merge || strings.Contains(w.logs.String(), "not live within") {
		t.Fatalf("while factoryd rolls: rows %+v, log %q", rows, w.logs.String())
	}
	grRolledDeployments(w, true)
	w.steps(2)

	pushed := grT("2026-09-29T12:00:00Z")
	want := map[string]factoryd.Roll{
		merge + "/gateway":  {SHA: merge, Image: "gateway", Deployment: "factory-gateway", PushedAt: pushed, AppliedAt: grT("2026-09-29T12:01:01Z"), LiveAt: grT("2026-09-29T12:01:30Z")},
		merge + "/worker":   {SHA: merge, Image: "worker", Deployment: "factoryd", PushedAt: pushed, AppliedAt: grT("2026-09-29T12:01:00Z"), LiveAt: grT("2026-09-29T12:02:00Z")},
		merge + "/factoryd": {SHA: merge, Image: "factoryd", Deployment: "factoryd", PushedAt: pushed, AppliedAt: grT("2026-09-29T12:01:00Z"), LiveAt: grT("2026-09-29T12:02:00Z")},
	}
	if got := w.rows(); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %+v, want %+v", got, want)
	}
	for _, call := range w.f.Calls("POST") {
		if strings.Contains(call, "/statuses/") {
			t.Errorf("call %q, want no commit status", call)
		}
	}
}

// A manifest that pins an image not exactly once (a tag without a digest, a second
// reference, none) is no roll: the watcher logs the refusal naming the file, and
// the same error again is logged once, not at each poll.
func TestAManifestThatDoesNotPinAnImageExactlyOnceIsRefusedOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		manifest string
		want     string
	}{
		"a tag without a digest": {"image: " + grRegistry + "factory-gateway:abc1234\n", "0 digest-pinned references to factory-gateway, want exactly 1"},
		"two references":         {"image: " + grRegistry + "factory-gateway@" + grNew + "\nimage: " + grRegistry + "factory-gateway@" + grOld + "\n", "2 digest-pinned references to factory-gateway, want exactly 1"},
		"none":                   {"kind: Deployment\n", "0 digest-pinned references to factory-gateway, want exactly 1"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newGrWatch(t, time.Hour)
			files := grOldPins().files()
			files["k8s/deployment.yaml"] = tc.manifest
			sha := w.f.Commit(grCode, "main", "roll", files)

			w.steps(3)

			line := "k8s/deployment.yaml at " + sha + ": " + tc.want
			if n := strings.Count(w.logs.String(), line); n != 1 {
				t.Errorf("log %q holds the refusal %d times, want %q once", w.logs.String(), n, line)
			}
			if got := w.rows(); len(got) != 0 {
				t.Errorf("rows %+v, want none", got)
			}
		})
	}
}

// A merged pull request whose head is not the commit the path query answered is
// no roll's: the watcher goes past it and records the commit as it stands.
func TestAMergedPullRequestOfAnotherHeadIsNotTheRollsMerge(t *testing.T) {
	w := newGrWatch(t, time.Hour)
	w.f.Commit(grCode, "other", "other work", map[string]string{"other.txt": "x\n"})
	other := w.f.AddPull(grCode, "", "other", "main", w.f.BotUser, "other")
	if err := w.c.MergePullRequestAsBot(t.Context(), "sf", "code", other.Number, w.f.Branch(grCode, "other"), forge.Attribution{}, "other"); err != nil {
		t.Fatal(err)
	}
	pins := grOldPins()
	pins.gateway = grNew
	sha := w.roll(pins, "2026-09-28T10:05:40Z")
	w.deploy("factory-gateway", grDeployment("2026-09-28T10:07:11Z", "2026-09-28T10:08:02Z", grRegistry+"factory-gateway@"+grNew))

	w.steps(2)

	want := map[string]factoryd.Roll{sha + "/gateway": {SHA: sha, Image: "gateway", Deployment: "factory-gateway",
		PushedAt: grT("2026-09-28T10:05:40Z"), AppliedAt: grT("2026-09-28T10:07:11Z"), LiveAt: grT("2026-09-28T10:08:02Z")}}
	if got := w.rows(); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %+v, want %+v", got, want)
	}
}

// A Deployment Flux never wrote is an error, not a roll: it is logged and nothing
// is recorded for it.
func TestADeploymentFluxNeverWroteIsNotRecorded(t *testing.T) {
	w := newGrWatch(t, time.Hour)
	pins := grOldPins()
	pins.gateway = grNew
	w.roll(pins, "2026-09-28T10:05:40Z")
	w.deploy("factory-gateway", `{"metadata":{"managedFields":[{"manager":"kubectl","time":"2020-01-01T00:00:00Z"}]},`+
		`"spec":{"template":{"spec":{"containers":[{"image":"`+grRegistry+`factory-gateway@`+grNew+`"}]}}},"status":{"conditions":[]}}`)

	w.steps(2)

	if got := w.rows(); len(got) != 0 || !strings.Contains(w.logs.String(), "deployment factory-gateway has no kustomize-controller entry") {
		t.Errorf("rows %+v, log %q; want nothing recorded and the entry named", got, w.logs.String())
	}
}
