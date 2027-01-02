package upkeep_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The finder files one queued card for each part behind the lists, in the
// parts' order, with no pull request. The same lists again file none.
func TestTheFinderFilesACardForEachPartBehind(t *testing.T) {
	r := newFollowRig(t, followBehind())
	res := r.mustRun("cron")
	if want := "filed litellm 1.102.4 → 1.108.17, cache 3@000000000000 → 3@888888888888"; res.Outcome != "filed" || res.Note != want {
		t.Fatalf("result = %+v, want %q", res, want)
	}
	cards := r.cards()
	if len(cards) != 2 {
		t.Fatalf("%d cards, want 2", len(cards))
	}
	for i, title := range []string{"Move litellm from 1.102.4 to 1.108.17", "Move cache 3 to a new digest"} {
		c := cards[i]
		if got, _, _ := strings.Cut(c.Objective, "\n\n"); got != title || c.Source != kernel.SourcePart || c.Kind != "agent" || c.Status != "queued" || c.PRNumber != 0 || len(c.RequiredCapabilities) != 0 {
			t.Errorf("card %+v, want a queued card of no class titled %q", c, title)
		}
	}
	followWant(t, cards[0].Objective, "This card moves the part litellm from 1.102.4 to 1.108.17. The factory opens the pull request, merges it and tests the cluster. "+
		"When a test fails, the factory puts 1.102.4 back and closes this card.")
	if strings.Contains(cards[0].Objective, "makes a backup") {
		t.Error("the card of a move that a revert undoes speaks of a backup")
	}
	if res := r.mustRun("cron"); res.Outcome != "no change" || len(r.cards()) != 2 {
		t.Fatalf("the same lists again: %+v and %d cards", res, len(r.cards()))
	}
}

// The references of a part may be digests alone: its card's title then names the
// version of their lines, and its text the digests.
func TestACardOfDigestsIsTitledByTheVersionOfTheirLines(t *testing.T) {
	files, chart := followLists(), ""
	for i, image := range []string{"charts/cert-manager", "cert-manager-controller", "cert-manager-acmesolver", "cert-manager-startupapicheck", "cert-manager-cainjector", "cert-manager-webhook"} {
		files["upstream-images.txt"] += "quay.io/jetstack/" + image + ":v1.22.0@sha256:" + followZeros(string("abcdef"[i])) + "\n"
		chart += "# pin quay.io/jetstack/" + image + "\nref: {digest: \"sha256:" + followZeros(string("123456"[i])) + "\"}\n"
	}
	files["k8s/platform/cert-manager/helmrelease.yaml"] = chart
	files[followCache] = followRegistryAt("0")
	r := newFollowRig(t, files, func(parts []policy.Part) {
		parts[0].Name, parts[0].Paths = "cert-manager", []string{"k8s/platform/cert-manager"}
	})
	r.mustRun("cron")
	cards := r.cards()
	if len(cards) != 2 {
		t.Fatalf("%d cards, want cert-manager's and the cache's", len(cards))
	}
	title, body, _ := strings.Cut(cards[0].Objective, "\n\n")
	if title != "Move cert-manager to v1.22.0" {
		t.Errorf("title %q", title)
	}
	followWant(t, body, "sha256:111111111111", "sha256:ffffffffffff")
}

// A move from the part's data step on is listed as waiting for its restore
// proof, in the note and in Monday's report, until the project file says
// that a restore was proven. Then its card says what comes before it.
func TestADataMoveWaitsForItsRestoreProof(t *testing.T) {
	r := newFollowRig(t, followBehind(), func(parts []policy.Part) { parts[0].Data = policy.DataMinor })
	monday := time.Date(2026, 3, 9, 4, 30, 0, 0, time.UTC)
	res, err := r.runner.RoutineRun(context.Background(), activityio.RoutineRunInput{Project: followProject, Routine: "follow", Trigger: "cron", Due: monday})
	if err != nil || res.Outcome != "reported" || len(r.cards()) != 1 {
		t.Fatalf("result = %+v, %v with %d cards; want a report and the cache's card", res, err, len(r.cards()))
	}
	followWant(t, res.Note, "not tried: litellm 1.102.4 → 1.108.17 (waits for its restore proof)")
	events, err := r.pg.ProjectEvents(context.Background(), followRepo, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	poke := ""
	for _, e := range events {
		if e.Kind == kernel.EventRoutineRan {
			poke, _ = e.Detail["poke"].(string)
		}
	}
	followWant(t, poke, "- litellm 1.102.4 → 1.108.17: waits for its restore proof")

	// A patch waits only for a part whose every version step is guarded.
	for level, want := range map[string]string{policy.DataPatch: "not tried: litellm 1.108.16 → 1.108.17 (waits for its restore proof)", policy.DataMinor: ""} {
		files := followBehind()
		files[followLitellm] = followLitellmAt("1.108.16", "0")
		r = newFollowRig(t, files, func(parts []policy.Part) { parts[0].Data = level })
		res, err = r.runner.RoutineRun(context.Background(), activityio.RoutineRunInput{Project: followProject, Routine: "follow", Trigger: "cron", Due: monday})
		if err != nil || !strings.Contains(res.Note, want) || strings.Contains(res.Note, "restore proof") != (want != "") {
			t.Errorf("a patch with data: %s: note %q, %v; want %q", level, res.Note, err, want)
		}
	}

	r = newFollowRig(t, followBehind(), func(parts []policy.Part) {
		parts[0].Data, parts[0].Restore = policy.DataMinor, policy.RestoreProven
	})
	c, opened := r.open("litellm")
	if !opened.Data || opened.Nodes {
		t.Fatalf("opened = %+v, want a move that can change data", opened)
	}
	followWant(t, c.Objective, "A revert alone may not undo this version. The factory first starts no new session and no new check, waits for the running ones and makes a backup.")
}

func TestAPartWaitsForThePartItNeeds(t *testing.T) {
	r := newFollowRig(t, followBehind(), func(parts []policy.Part) { parts[1].Needs = "litellm" })
	res := r.mustRun("cron")
	if want := "filed litellm 1.102.4 → 1.108.17; not tried: cache 3@000000000000 → 3@888888888888 (waits for the part litellm, which moves first)"; res.Note != want {
		t.Fatalf("note = %q, want %q", res.Note, want)
	}
	r.fj.Commit(followRepo, "main", "litellm moved", map[string]string{followLitellm: followLitellmAt("1.108.17", "d")})
	if res := r.mustRun("cron"); !strings.HasPrefix(res.Note, "filed cache ") {
		t.Fatalf("note = %q, want the cache's card", res.Note)
	}
}

// A card's start opens a pull request with exactly the program's changes,
// cut from the main of that moment. Its text closes no issue, since the card
// ends after its judgment. A second attempt answers the same one.
func TestAPartsCardOpensItsPullRequest(t *testing.T) {
	r := newFollowRig(t, followBehind())
	c, opened := r.open("litellm")
	if opened.PR.Number == 0 || c.PRNumber != opened.PR.Number || opened.Data {
		t.Fatalf("opened %+v, card %+v", opened, c)
	}
	if got, _ := r.fj.File(followFork, sessionfacts.TaskBranch(c), followLitellm); got != followLitellmAt("1.108.17", "d") {
		t.Fatalf("the file = %q", got)
	}
	pr := r.pull(opened.PR.Number)
	followWant(t, pr.Body, "- ghcr.io/berriai/litellm: 1.102.4 to 1.108.17", "The maker's release notes: https://example.org/litellm/releases")
	if strings.Contains(pr.Body, "Closes #") {
		t.Fatalf("the pull request closes the card's issue at its merge: %q", pr.Body)
	}
	again := must[taskflow.PartOpened](t)(step[taskflow.PartOpened](t, r, taskflow.ActivityPartOpen, c.ID))
	if again.PR.Number != opened.PR.Number {
		t.Fatalf("a second attempt opened #%d beside #%d", again.PR.Number, opened.PR.Number)
	}
}

// Without the project of the canary no part moves: nothing could judge it.
func TestAPartDoesNotMoveWithoutTheCanaryProject(t *testing.T) {
	r := newFollowRig(t, followBehind())
	r.mustRun("cron")
	c := r.card("litellm")
	r.exec(`UPDATE projects SET ready_at = NULL WHERE name = 'canary'`)
	_, err := step[taskflow.PartOpened](t, r, taskflow.ActivityPartOpen, c.ID)
	if err == nil || !strings.Contains(err.Error(), "no project canary is ready") {
		t.Fatalf("err = %v, want the missing project named", err)
	}
}

// The merge takes the head the factory pushed and no other.
func TestAMergeIsRefusedWhenTheBranchWasPushedAfterTheMove(t *testing.T) {
	r := newFollowRig(t, followBehind())
	c, opened := r.open("litellm")
	head := r.pull(opened.PR.Number).HeadSHA
	pushed := r.fj.Commit(followFork, sessionfacts.TaskBranch(c), "pushed", map[string]string{"extra.txt": "x\n"})
	landed := must[taskflow.PartLanded](t)(step[taskflow.PartLanded](t, r, taskflow.ActivityPartLand, c.ID))
	want := "is " + textutil.ShortSHA(pushed) + ", and the pass pushed " + textutil.ShortSHA(head)
	if !strings.Contains(landed.Why, want) || r.pull(opened.PR.Number).Merged {
		t.Fatalf("landed = %+v, want a refusal with %q", landed, want)
	}
}

// Every project pauses until no session runs. Sessions that outlast 4 hours
// put the move off: the card's mark leaves the version to the next run. From
// the fourth night on the wait is 8 hours, until a move of the part passes.
func TestSessionsPutADataMoveOff(t *testing.T) {
	r := newFollowRig(t, followBehind(), func(parts []policy.Part) {
		parts[0].Data, parts[0].Restore = policy.DataMinor, policy.RestoreProven
	})
	c, _ := r.open("litellm")
	pause := func(quietAfter time.Duration) string {
		t.Helper()
		r.exec(`DELETE FROM factory_pause`)
		var start time.Time
		r.mu.Lock()
		r.busy = func() []string {
			if start.IsZero() {
				start = time.Now()
			}
			if time.Since(start) >= quietAfter {
				return nil
			}
			return []string{"factory-agents-t-1"}
		}
		r.mu.Unlock()
		return must[string](t)(step[string](t, r, taskflow.ActivityPartPause, c.ID))
	}
	const late = "Sessions or checks still ran after 4 hours, so the factory did not start the move. The next run tries it again"
	if why := pause(4*time.Hour - time.Minute); why != "" {
		t.Fatalf("a night that is quiet before 4 hours: %q, want the move to start", why)
	}
	if p, err := r.pg.Pause(context.Background()); err != nil || p.CardID != c.ID || p.Part != "litellm" {
		t.Fatalf("pause %+v, %v; want the card's", p, err)
	}
	for night := 1; night <= 3; night++ {
		if why := pause(5 * time.Hour); why != late {
			t.Fatalf("night %d: %q, want %q", night, why, late)
		}
		// each night has a card of its own
		r.exec(`UPDATE tasks SET status = 'closed', finished_at = now() WHERE id = $1`, c.ID)
		if err := r.runner.BumpDrop(context.Background(), c.ID, true); err != nil {
			t.Fatal(err)
		}
		if drops, err := r.pg.BumpDrops(context.Background(), followProject, "follow"); err != nil || len(drops) != 0 {
			t.Fatalf("night %d dropped %v, %v", night, drops, err)
		}
		c, _ = r.open("litellm")
	}
	if why := pause(5 * time.Hour); why != "" {
		t.Fatalf("the fourth night waits longer than 5 hours, got %q", why)
	}
	if n, err := r.pg.PutOffs(context.Background(), followRepo, "litellm"); err != nil || n != 3 {
		t.Fatalf("%d nights, %v; want 3", n, err)
	}
	if res := r.mustRun("cron"); !strings.Contains(res.Note, "not started yet: litellm 1.102.4 → 1.108.17 (put off 3 times, since sessions or checks still ran)") {
		t.Fatalf("note = %q, want the nights counted", res.Note)
	}
	r.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, c.ID)
	if n, err := r.pg.PutOffs(context.Background(), followRepo, "litellm"); err != nil || n != 0 {
		t.Fatalf("%d nights after a move that passed, %v; want 0", n, err)
	}
}

// The job node-update moves Kubernetes only once every node runs the Talos that
// main names, so a move before that would hold the pause for hours.
func TestKubernetesMovesOnlyOnceEveryNodeRunsMainsTalos(t *testing.T) {
	const pins = "k8s/platform/node-update/versions-talos.env"
	files := followBehind()
	files["upstream-images.txt"] += "factory.talos.dev/installer/d9ff:v1.15.0@sha256:" + followZeros("e") + "\n"
	files[pins] = "# pin factory.talos.dev/installer/d9ff\nTALOS=factory.talos.dev/installer/d9ff:v1.15.0@sha256:" + followZeros("e") + "\n"
	r := newFollowRig(t, files, func(parts []policy.Part) {
		parts[0].Name, parts[0].NodeJob = "kubernetes", true
		parts[2] = policy.Part{Name: "talos", Paths: []string{pins}, NodeJob: true}
	})
	r.mustRun("cron")
	c := r.card("kubernetes")
	r.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, c.ID)
	r.maps.nodes = []kube.NodeState{{Name: "sf-1", OS: "Talos (v1.15.0)"}, {Name: "sf-2", OS: "Talos (v1.14.2)"}}
	const why = "the node sf-2 runs Talos (v1.14.2), and main names Talos v1.15.0. Kubernetes moves only once every node runs that Talos, so the next run tries this move again. The log of the job node-update says what keeps the node back"
	if _, err := step[taskflow.PartOpened](t, r, taskflow.ActivityPartOpen, c.ID); err == nil || !strings.Contains(err.Error(), why) || !strings.Contains(err.Error(), "retryable: false") {
		t.Fatalf("the open = %v, want %q", err, why)
	}
	r.maps.nodes[1].OS = "Talos (v1.15.0)"
	if opened := must[taskflow.PartOpened](t)(step[taskflow.PartOpened](t, r, taskflow.ActivityPartOpen, c.ID)); opened.PR.Number == 0 || !opened.Nodes {
		t.Fatalf("opened = %+v once every node runs main's Talos", opened)
	}
}

// After a try that it gave up the job node-update starts nothing for a day, so a
// move before that would hold the pause for nothing. Nothing opens and nothing is
// dropped.
func TestAMoveOfTheNodesWaitsForTheirJobsNextTry(t *testing.T) {
	r := newFollowRig(t, followBehind(), func(parts []policy.Part) { parts[0].NodeJob = true })
	r.mustRun("cron")
	c := r.card("litellm")
	r.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, c.ID)
	// the bubble's clock starts at 2000-01-01T00:00:00Z, which is 946684800
	r.maps.put("node-update/state", map[string]string{"phase": "idle", "retry_after": "946688400"})
	const why = "the job node-update starts nothing before 2000-01-01T01:00:00Z, since it gave up its last try. The next run tries this move again"
	if _, err := step[taskflow.PartOpened](t, r, taskflow.ActivityPartOpen, c.ID); err == nil || !strings.Contains(err.Error(), why) || !strings.Contains(err.Error(), "retryable: false") {
		t.Fatalf("the open = %v, want %q", err, why)
	}
	if drops, err := r.pg.BumpDrops(t.Context(), followProject, "follow"); err != nil || len(drops) != 0 {
		t.Fatalf("drops %v, %v; want none", drops, err)
	}
	r.maps.put("node-update/state", map[string]string{"phase": "idle", "retry_after": "946684800"})
	if opened := must[taskflow.PartOpened](t)(step[taskflow.PartOpened](t, r, taskflow.ActivityPartOpen, c.ID)); opened.PR.Number == 0 {
		t.Fatalf("opened = %+v once the time passed", opened)
	}
}

// A move of the nodes pauses every project as a data move does, and its card
// and the pause name the nodes. The end of the move lifts the pause while the
// card still waits for a human.
func TestAMoveOfTheNodesPausesTheFactory(t *testing.T) {
	r := newFollowRig(t, followBehind(), func(parts []policy.Part) { parts[0].NodeJob = true })
	c, opened := r.open("litellm")
	if !opened.Nodes || opened.Data {
		t.Fatalf("opened = %+v, want a move of the nodes", opened)
	}
	followWant(t, c.Objective, "This move restarts the nodes. The factory first starts no new session and no new check, and waits for the running ones. "+
		"The job node-update then moves one node after the other. After a failure it takes back at most the node that failed: every other node that runs 1.108.17 keeps it.",
		"When a test fails, the factory puts the pin of 1.102.4 back and closes this card.")
	if why := must[string](t)(step[string](t, r, taskflow.ActivityPartPause, c.ID)); why != "" {
		t.Fatalf("the pause on an idle cluster: %q", why)
	}
	if p, err := r.pg.Pause(t.Context()); err != nil || p.CardID != c.ID || p.Part != "the nodes (litellm)" || p.Repository != followRepo {
		t.Fatalf("pause %+v, %v; want the card's for the nodes", p, err)
	}
	must[struct{}](t)(step[struct{}](t, r, taskflow.ActivityPartUnpause, c.ID))
	if p, err := r.pg.Pause(t.Context()); err != nil || p.CardID != "" {
		t.Fatalf("pause %+v, %v; want none while the card is open", p, err)
	}
	if len(r.maps.writes) != 0 {
		t.Fatalf("part-guard was asked %v for a move with no stored data", r.maps.writes)
	}
}

// A drop of a part's version names the cause and the return, and the finder
// files no card for it again.
func TestAReturnedVersionDropsWithItsCause(t *testing.T) {
	r := newFollowRig(t, followBehind())
	c, _ := r.open("litellm")
	if err := r.runner.Timeline.WriteRow(context.Background(), c.ID, kernel.EventBumpClosed, "factoryd", kernel.ViaFactoryd,
		map[string]any{"close": factoryd.UpdateClose{Why: "the canary did not merge. The factory put 1.102.4 back."}}); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.BumpDrop(context.Background(), c.ID, true); err != nil {
		t.Fatal(err)
	}
	r.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = $1`, c.ID)
	res := r.mustRun("cron")
	if want := "no new move; not tried: litellm 1.102.4 → 1.108.17 (the canary did not merge. The factory put 1.102.4 back.)"; res.Note != want {
		t.Fatalf("note = %q, want %q", res.Note, want)
	}
}
