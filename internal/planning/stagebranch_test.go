package planning_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// stageCards are plan id's cards by key.
func (w *world) stageCards(id string) map[string]kernel.Task {
	w.t.Helper()
	cards, err := w.pg.PlanCards(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]kernel.Task{}
	for _, c := range cards {
		out[c.PlanKey] = c
	}
	return out
}

// A confirmed stage's cards file on the stage's branch, a retry stays there, and the last card alone
// merges into main. Its merge brings the work of every card of the stage to main with one commit.
func TestAStagesCardsFileOnItsBranchAndLandWithItsLastCard(t *testing.T) {
	w := newWorld(t)
	w.withCompletion()
	p := w.newPlanTask("alice")
	n := p.store(testPlan())
	w.confirmSpec(p.id, n)
	w.mustRequest(p.id, n)
	branch := "stage-" + p.id + "-r1"
	cards := w.stageCards(p.id)
	if len(cards) != len(testPlan().Cards) {
		t.Fatalf("%d cards filed, want %d", len(cards), len(testPlan().Cards))
	}
	for key, c := range cards {
		into := branch
		if key == "integration" {
			into = "main"
		}
		if c.BaseBranch() != branch || c.MergesInto() != into {
			t.Errorf("card %s starts at %s and merges into %s, want %s and %s", key, c.BaseBranch(), c.MergesInto(), branch, into)
		}
	}
	w.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = $1`, cards["links-api"].ID)
	if _, err := w.runner.RetryCard(t.Context(), cards["links-api"].ID, "alice"); err != nil {
		t.Fatal(err)
	}
	retry := w.task(plans.RetryID(cards["links-api"].ID))
	if retry.BaseBranch() != branch || retry.Integration {
		t.Errorf("the retry starts at %s, integration %t; want %s and false", retry.BaseBranch(), retry.Integration, branch)
	}
	for _, id := range []string{cards["foundation"].ID, retry.ID, cards["redirects"].ID} {
		w.exec(`UPDATE tasks SET status = 'merged', merge_commit = 'on-the-branch', pr_number = 5, finished_at = now() WHERE id = $1`, id)
	}
	last := cards["integration"].ID
	w.exec(`UPDATE tasks SET status = 'in-review', merge_commit = 'the-stages-merge', pr_number = 9 WHERE id = $1`, last)
	if err := w.activity(stepnames.ActivityFinish, nil, last, "done", "merged"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{cards["foundation"].ID, retry.ID, cards["redirects"].ID, last} {
		if c := w.task(id); c.OffMain() || c.MergeCommit != "the-stages-merge" || c.Status != w.task(last).Status {
			t.Errorf("card %s is %s on %s by %s; want it on main by the stage's merge, as the last card", c.PlanKey, c.Status, c.BaseBranch(), c.MergeCommit)
		}
	}
	if _, open, err := w.pg.StageBranch(t.Context(), p.id); err != nil || open {
		t.Errorf("the stage's branch is still open: %t, %v", open, err)
	}
}

const plancBranch = "stage-" + plancTask + "-r1"

// plancStage is a plan whose stage's branch exists, with the work of its foundation in base.go and
// of links-api in api.go merged into it.
func plancStage(t *testing.T) *world {
	t.Helper()
	w := plancWorld(t)
	w.f.AddUser(gateresults.MergeUser, "")
	w.f.AddToken("merge-tok", gateresults.MergeUser)
	w.f.Grant(repo, gateresults.MergeUser, "write")
	w.fj.Seeded = map[string]string{"": "merge-tok", policy.SecretMerge: "merge-tok"}
	if ref := w.plancFiled(testPlan()); len(ref.Filed) != 4 {
		t.Fatalf("the children: %+v", ref)
	}
	w.f.SetBranch(repo, plancBranch, w.f.Branch(repo, "main"))
	if err := w.pg.SetStageMain(t.Context(), plancBranch, time.Now()); err != nil {
		t.Fatal(err)
	}
	w.plancMergeInto(plancBranch, "merged", "foundation", "base.go", "package base\n")
	w.plancMergeInto(plancBranch, "merged", "links-api", "api.go", "package api\n")
	return w
}

// holds are those of files that branch of repo holds.
func (w *world) holds(repo, branch string, files ...string) []string {
	var out []string
	for _, f := range files {
		if _, ok := w.f.File(repo, branch, f); ok {
			out = append(out, f)
		}
	}
	return out
}

// However a plan closes, no card of it starts or merges from then on, and the next pass ends the open
// ones. Main stays as it was, and the salvage branch keeps the work that only the stage's branch held.
func TestAClosedPlanStopsItsCardsAndDropsItsStagesBranch(t *testing.T) {
	const secret = "hook-secret"
	for name, closes := range map[string]func(*testing.T, *world, string){
		"on the console": func(t *testing.T, w *world, _ string) {
			if _, _, _, err := w.runner.CloseHeldPlan(t.Context(), plancTask, "alice", "not needed", true); err != nil {
				t.Fatal(err)
			}
		},
		"in Forgejo": func(t *testing.T, w *world, integration string) {
			var met []gateresults.CriterionVerdict
			for _, c := range testPlan().Criteria {
				met = append(met, gateresults.CriterionVerdict{Criterion: c.ID, Verdict: "waived", Evidence: "not needed", Kind: c.Kind})
			}
			if err := w.pg.PutCriteriaVerdicts(t.Context(), integration, factoryd.CriteriaSourceApprover, "alice", met); err != nil {
				t.Fatal(err)
			}
			if _, err := w.pg.EnsureProjectRows(t.Context(), []string{"linkshort"}); err != nil {
				t.Fatal(err)
			}
			if err := w.pg.SetProjectTokens(t.Context(), "linkshort", factoryd.ProjectTokens{MergeToken: "merge-tok"}); err != nil {
				t.Fatal(err)
			}
			w.f.AddUser("alice", "")
			w.f.Grant(repo, "alice", "write")
			w.f.Close(repo, 1, "alice")
			body := []byte(`{"action":"closed","issue":{"number":1,"user":{"login":"alice"}},"repository":{"full_name":"` + repo + `"},"sender":{"login":"alice"}}`)
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write(body)
			req := httptest.NewRequest(http.MethodPost, "/webhooks/forgejo", bytes.NewReader(body))
			req.Header.Set("X-Forgejo-Event-Type", "issues")
			req.Header.Set("X-Forgejo-Signature", hex.EncodeToString(mac.Sum(nil)))
			rec := httptest.NewRecorder()
			(&intake.Intake{Store: w.pg, Forgejo: w.fj, Workflows: w.wf, BotUser: w.f.BotUser, Secret: secret, Projects: w.pg, Filings: w.pg,
				Policy: func() policy.Tree { return w.version.Tree }, Timeline: w.runner.Timeline()}).ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || w.task(plancTask).Status != "closed" {
				t.Fatalf("the close answers %d %s, and the plan is %s", rec.Code, rec.Body, w.task(plancTask).Status)
			}
			if got := w.f.Issue(repo, 1).Labels; !slices.Equal(got, []string{"plan", "state/closed"}) {
				t.Errorf("the plan's issue is labelled %q, want plan and state/closed", got)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := plancStage(t)
			stood, main := w.f.Branch(repo, plancBranch), w.f.Branch(repo, "main")
			cards := w.plancCards()
			queued, integration := cards["redirects"], cards["integration"]
			w.f.SetBranch(repo, "last", stood)
			head := w.f.Commit(repo, "last", "the stage", map[string]string{"last.go": "package last\n"})
			pull := w.f.AddPull(repo, "", "last", "main", w.f.BotUser, "the stage").Number
			w.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, plancTask)
			w.f.Issue(repo, 1).Labels = append(w.f.Issue(repo, 1).Labels, "plan", "state/done")
			w.exec(`UPDATE tasks SET status = 'in-review', plan_revision = 1, pr_number = $2 WHERE id = $1`, integration.ID, pull)
			event := fmt.Sprintf(`{"number":%d}`, pull)
			checks := w.f.AddRun(repo, forgetest.Run{Event: "pull_request", CommitSHA: head, EventPayload: event, Status: "running"})
			closes(t, w, integration.ID)

			bounded := factoryd.BoundedWorkflows{Workflows: w.wf, Store: w.pg, Timelines: w.objects, Policy: func() policy.Tree { return w.version.Tree }}
			before := w.wf.startedIDs()
			if err := bounded.Start(t.Context(), queued.ID); err != nil {
				t.Fatal(err)
			}
			if k := w.task(queued.ID); len(w.wf.startedIDs()) != len(before) || k.QueueReason != "waits on #1, the plan, which closed: the card stops" {
				t.Errorf("the runs %q became %q, the queued card's reason is %q; want it held for its plan's close", before, w.wf.startedIDs(), k.QueueReason)
			}
			var res gateresults.MergeResult
			if err := w.activity(stepnames.ActivityMerge, &res, integration.ID, pull, head, "alice", "", []string(nil)); err != nil {
				t.Fatal(err)
			}
			if res.Merged || res.Paused != "waits on #1, the plan, which closed: the card stops" {
				t.Errorf("the merge into main answers %+v, want it held for the plan's close", res)
			}

			w.runner.CriteriaPass(t.Context())
			w.runner.StageBranchPass(t.Context())
			for key, why := range map[string]string{
				"redirects": "plan #1 closed, and this card stops with it", "integration": "plan #1 closed, and this card stops with it",
				"foundation": "plan #1 closed before the stage of this card merged into main", "links-api": "plan #1 closed before the stage of this card merged into main",
			} {
				if c := w.task(cards[key].ID); c.Status != "closed" || c.ClosingReason != why {
					t.Errorf("card %s ends %s for %q, want closed for %q", key, c.Status, c.ClosingReason, why)
				}
			}
			if is := w.f.Issue(repo, pull); is.State != "closed" || is.Pull.Merged {
				t.Errorf("the pull request into main is %s, merged %t; want it closed", is.State, is.Pull.Merged)
			}
			if checks.Status != "cancelled" || checks.Cancels != 1 {
				t.Errorf("the pull request's run is %s after %d cancels, want cancelled by one", checks.Status, checks.Cancels)
			}
			if got := w.f.Branch(repo, "main"); got != main {
				t.Errorf("main moved from %s to %s", main, got)
			}
			if got, kept := w.f.Branch(repo, plancBranch), w.f.Branch(w.f.BotUser+"/linkshort", "salvage/"+plancTask); got != "" || kept != stood {
				t.Errorf("the stage's branch is at %q and the salvage branch at %q, want the first gone and the second at %s", got, kept, stood)
			}
			if _, open, err := w.pg.StageBranch(t.Context(), plancTask); err != nil || open {
				t.Errorf("the stage is still open: %t, %v", open, err)
			}
			w.runner.CriteriaPass(t.Context())
			w.runner.StageBranchPass(t.Context())
			for _, want := range []string{
				fmt.Sprintf("This plan is closed. These cards stop with it and do not merge: #%d, #%d.", queued.IssueNumber, integration.IssueNumber),
				fmt.Sprintf("This plan closed before its stage merged into main. Main does not take the work of these cards: #%d, #%d. The branch salvage/%s of %s/linkshort keeps it.",
					cards["foundation"].IssueNumber, cards["links-api"].IssueNumber, plancTask, w.f.BotUser),
			} {
				said := 0
				for _, c := range w.f.Issue(repo, 1).Comments {
					if strings.HasPrefix(c.Body, want) {
						said++
					}
				}
				if said != 1 {
					t.Errorf("the plan's issue says %d times %q, want once; it has %+v", said, want, w.f.Issue(repo, 1).Comments)
				}
			}
		})
	}
}

// Retry files no new card of a closed plan, which would stop at once.
func TestACardOfAClosedPlanTakesNoRetry(t *testing.T) {
	w := plancStage(t)
	failed := w.plancCards()["redirects"]
	w.setStatus(failed.ID, "failed")
	w.setStatus(plancTask, "done")
	if err := w.pg.EndClosed(t.Context(), plancTask, []string{"done"}, "closed in Forgejo by ana"); err != nil {
		t.Fatal(err)
	}
	_, err := w.runner.RetryCard(t.Context(), failed.ID, "ana")
	want := fmt.Sprintf("Card #%d belongs to plan #1, which is closed, so no card of it starts again: file the work as a new card if it is still needed.", failed.IssueNumber)
	if no := factoryd.ErrNoRetry(""); !errors.As(err, &no) || string(no) != want {
		t.Errorf("the retry answers %v, want the refusal %q", err, want)
	}
	if got := w.task(failed.ID); got.Status != "failed" {
		t.Errorf("the card is %s, want it left failed", got.Status)
	}
}

// The salvage branch takes the stage's last head. Work that it kept before and that head lacks stays on a
// branch of its own.
func TestAStageThatEndsKeepsTheWorkSavedBefore(t *testing.T) {
	w := plancStage(t)
	bot := w.f.BotUser + "/linkshort"
	if err := w.fj.EnsureFork(t.Context(), kernel.Repo{Owner: "linkshort", Name: "linkshort"}); err != nil {
		t.Fatal(err)
	}
	earlier := w.f.Commit(bot, "salvage/"+plancTask, "work of a stage that was made again", map[string]string{"earlier.go": "package earlier\n"})
	stood := w.f.Branch(repo, plancBranch)
	w.setStatus(plancTask, "done")
	if err := w.pg.EndClosed(t.Context(), plancTask, []string{"done"}, "closed in Forgejo by ana"); err != nil {
		t.Fatal(err)
	}
	w.runner.CriteriaPass(t.Context())
	w.runner.StageBranchPass(t.Context())
	if got := w.f.Branch(bot, "salvage/"+plancTask); got != stood {
		t.Errorf("the salvage branch is at %q, want the stage's last head %s", got, stood)
	}
	if got := w.f.Branch(bot, "salvage/"+plancTask+"."+earlier[:8]); got != earlier {
		t.Errorf("the work saved before is at %q, want %s", got, earlier)
	}
}

// A replan that takes the plan's work off main drops the branch of the running stage, with no pause
// and no revert on main, which holds none of the work. The stage's next start makes the branch again.
func TestAnOffMainReplanDropsTheRunningStagesBranch(t *testing.T) {
	w := plancStage(t)
	stood, main := w.f.Branch(repo, plancBranch), w.f.Branch(repo, "main")
	cards := w.plancCards()
	w.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, plancTask)
	w.exec(`UPDATE tasks SET status = 'in-review', plan_revision = 1 WHERE id = $1`, cards["integration"].ID)
	w.exec(`UPDATE tasks SET status = 'closing', plan_revision = 1 WHERE id = $1`, cards["redirects"].ID)
	if _, err := w.runner.Replan(t.Context(), plancTask, factoryd.ReplanAsk{By: "ana", Comment: "start again", OffMain: true}); err != nil {
		t.Fatal(err)
	}
	stopped := func() plans.ReplanWait {
		t.Helper()
		var wait plans.ReplanWait
		if err := w.activity(stepnames.ActivityReplanStopped, &wait, plancTask); err != nil {
			t.Fatal(err)
		}
		return wait
	}
	// a card that still ends works on the branch, so the branch and the planner wait for it
	if wait := stopped(); wait.Stopped || !slices.Equal(wait.Open, []string{cards["redirects"].ID}) || w.f.Branch(repo, plancBranch) != stood {
		t.Fatalf("while a card ends: %+v, the branch at %q; want the planner to wait for it and the branch at %s", wait, w.f.Branch(repo, plancBranch), stood)
	}
	w.exec(`UPDATE tasks SET status = 'closed', finished_at = now() WHERE id = $1`, cards["redirects"].ID)
	if wait := stopped(); !wait.Stopped {
		t.Fatalf("once no card works: %+v, want the planner to run", wait)
	}
	if got := w.f.Branch(repo, plancBranch); got != "" {
		t.Errorf("the stage's branch is still at %s", got)
	}
	if got := w.f.Branch(w.f.BotUser+"/linkshort", "salvage/"+plancTask); got != stood {
		t.Errorf("the salvage branch is at %q, want the stage's last head %s", got, stood)
	}
	for _, key := range []string{"foundation", "links-api"} {
		if c := w.task(cards[key].ID); c.RevertedAt == nil || c.Status != "closed" {
			t.Errorf("card %s is %s, reverted at %v; want it closed and off the branch", key, c.Status, c.RevertedAt)
		}
	}
	if c := w.task(cards["integration"].ID); c.Status != "closed" {
		t.Errorf("the integration card, whose pull request holds the stage, is %s; want it stopped", c.Status)
	}
	if _, paused, err := w.pg.QueuePause(t.Context(), repo); err != nil || paused || w.f.Branch(repo, "main") != main {
		t.Errorf("main's queue is paused %t, %v, main at %s; want main untouched at %s", paused, err, w.f.Branch(repo, "main"), main)
	}
	if b, open, err := w.pg.StageBranch(t.Context(), plancTask); err != nil || !open || b.Branch != plancBranch || b.MainAt != nil || b.Dropping {
		t.Errorf("the stage's branch %+v, open %t, %v; want it open and to be made again", b, open, err)
	}
}

// again is testPlan with a new card in the place of key, and takeOff named to come off main.
func again(key string, takeOff ...string) plans.Plan {
	p := testPlan()
	i := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == key })
	p.Cards[i].Key = key + "-2"
	if key == "links-api" {
		p.Criteria[0].ID, p.Criteria[0].Replaces = "links_crud_2", "links_crud"
		p.Cards[1].Acceptance[0].Criterion = "links_crud_2"
		p.Cards[2].DependsOn = []string{"links-api-2"}
	}
	p.TakeOffMain, p.TakeOffReasons = takeOff, map[string]string{}
	for _, k := range takeOff {
		p.TakeOffReasons[k] = "its work breaks the redirects"
	}
	return p
}

// A revision takes a card off whose work is on the stage's branch alone by a revert on that branch:
// main, its queue and the stage's other cards stay as they were.
func TestARevisionTakesACardOffItsStagesBranch(t *testing.T) {
	w := plancStage(t)
	main, api := w.f.Branch(repo, "main"), w.plancCards()["links-api"].ID
	w.plancReplan(1, "the api is wrong", map[string]any{"off_main": true})
	if res, err := w.plancFileReplan(again("links-api", "links-api")); err != nil || res.Revision != 2 || len(res.Findings) > 0 {
		t.Fatalf("revision 2: %+v, %v", res, err)
	}
	w.confirmSpec(plancTask, 2)
	// a filing that stops once the revert is on the branch: the card's work is off, and a card that waits
	// for it asks nobody while the revision that may carry the work on has not filed
	w.f.FailTimes("POST /api/v1/repos/{owner}/{repo}/issues", 1, http.StatusInternalServerError, `{"message":"down"}`)
	if ref, err := w.requestPlan(plancTask, 2); err == nil {
		t.Fatalf("the filing with no Forgejo to file on: %+v, want an error", ref)
	}
	if c := w.task(api); c.Status != "closed" || c.RevertedAt == nil {
		t.Fatalf("the card is %s, reverted at %v; want it closed and off the branch", c.Status, c.RevertedAt)
	}
	if d := w.depsAsk(w.plancCards()["redirects"].ID); !slices.Equal(d.Waiting, []int64{w.task(api).IssueNumber}) || d.Ended != nil {
		t.Fatalf("the card that waits for the work: %+v, want it to wait on and ask nothing", d)
	}
	for range 2 { // a filing run again reverts nothing again
		w.plancFileRevision2()
		if got := w.holds(repo, plancBranch, "base.go", "api.go"); !slices.Equal(got, []string{"base.go"}) {
			t.Fatalf("the stage's branch holds %q, want the foundation's file alone", got)
		}
	}
	if w.task(api).RevertedAt == nil || w.f.Branch(repo, "main") != main || len(w.plancRevertCards()) != 0 {
		t.Errorf("reverted %v, main at %s, revert cards %q; want the card marked, main at %s and no revert card", w.task(api).RevertedAt, w.f.Branch(repo, "main"), w.plancRevertCards(), main)
	}
	next := w.plancCards()["links-api-2"]
	if next.BaseBranch() != plancBranch {
		t.Errorf("the new card starts at %s, want the stage's branch", next.BaseBranch())
	}
	if d := w.depsAsk(w.plancCards()["redirects"].ID); !slices.Equal(d.Waiting, []int64{next.IssueNumber}) || d.Ended != nil {
		t.Errorf("the card that waits for the work: %+v, want it to wait for the new card #%d", d, next.IssueNumber)
	}
}

// The filing stopped once the card was marked off the branch and before it ended. The next one ends it: a
// card that stayed merged would count as work that the stage holds.
func TestAFilingThatStoppedEndsTheCardItTookOff(t *testing.T) {
	w := plancStage(t)
	api := w.plancCards()["links-api"].ID
	w.plancReplan(1, "the api is wrong", map[string]any{"off_main": true})
	if res, err := w.plancFileReplan(again("links-api", "links-api")); err != nil || len(res.Findings) > 0 {
		t.Fatalf("revision 2: %+v, %v", res, err)
	}
	w.confirmSpec(plancTask, 2)
	w.exec(`CREATE FUNCTION no_end() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'down'; END $$`)
	w.exec(`CREATE TRIGGER no_end BEFORE UPDATE OF status ON tasks FOR EACH ROW WHEN (NEW.status = 'closed') EXECUTE FUNCTION no_end()`)
	t.Cleanup(func() { w.exec(`DROP FUNCTION IF EXISTS no_end CASCADE`) })
	if ref, err := w.requestPlan(plancTask, 2); err == nil || w.task(api).Status != "merged" || w.task(api).RevertedAt == nil {
		t.Fatalf("the filing that cannot end the card: %+v, %v, the card %s; want an error and the card marked alone", ref, err, w.task(api).Status)
	}
	w.exec(`DROP FUNCTION no_end CASCADE`)
	w.plancFileRevision2()
	if c := w.task(api); c.Status != "closed" {
		t.Errorf("the card is %s, want closed", c.Status)
	}
}

// A card whose revert on the stage's branch conflicts with later work goes back to the planner,
// which gets the action that fits, and the branch stays as it was.
func TestATakeOffThatConflictsOnTheStagesBranchGoesBack(t *testing.T) {
	w := plancStage(t)
	w.plancMergeInto(plancBranch, "merged", "redirects", "base.go", "package base\n\nfunc Redirect() {}\n")
	stood := w.f.Branch(repo, plancBranch)
	w.plancReplan(1, "the layout is wrong", map[string]any{"off_main": true})
	if res, err := w.plancFileReplan(again("foundation", "foundation")); err != nil || res.Revision != 2 || len(res.Findings) > 0 {
		t.Fatalf("revision 2: %+v, %v", res, err)
	}
	w.confirmSpec(plancTask, 2)
	ref, err := w.requestPlan(plancTask, 2)
	if err != nil || len(ref.Refused) != 1 || !strings.HasPrefix(ref.Refused[0], "the revision takes foundation off, and later work of the stage changed the same lines") {
		t.Fatalf("the filing: %+v, %v; want it refused for the conflict", ref, err)
	}
	if got := w.f.Branch(repo, plancBranch); got != stood || w.task(w.plancCards()["foundation"].ID).RevertedAt != nil {
		t.Errorf("the stage's branch moved from %s to %s, or the card is marked", stood, got)
	}
}

// One merge brought a stage to main, so its cards come off main together: a revision that names one
// of them is told the others, and one that names them all takes the merge off once.
func TestACardOfAMergedStageComesOffMainWithItsStage(t *testing.T) {
	w := plancStage(t)
	w.plancMergeInto(plancBranch, "merged", "redirects", "redirects.go", "package redirects\n")
	cards := w.plancCards()
	w.f.SetBranch(repo, "the-stage", w.f.Branch(repo, plancBranch))
	w.f.Commit(repo, "the-stage", "integration", map[string]string{"acceptance/links_test.go": "package acceptance\n"})
	is := w.f.AddPull(repo, "", "the-stage", "main", w.f.BotUser, "the stage")
	if err := w.fj.MergePullRequestAsBot(t.Context(), "linkshort", "linkshort", is.Number, w.f.Branch(repo, "the-stage"), forge.Attribution{}, "the stage"); err != nil {
		t.Fatal(err)
	}
	merge := w.f.Branch(repo, "main")
	w.exec(`UPDATE tasks SET status = 'merged', finished_at = now(), plan_revision = 1, pr_number = $2, merge_commit = $3 WHERE id = $1`, cards["integration"].ID, is.Number, merge)
	if err := w.pg.LandStage(t.Context(), plancBranch, merge, nil); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE tasks SET status = 'done' WHERE status = 'merged'`)

	p := again("links-api", "links-api")
	p.Cards[3].Key = "integration-2"
	w.plancReplan(1, "the api is wrong", map[string]any{"off_main": true})
	const want = "plan: the revision takes links-api off main, and one merge brought links-api to main with its whole stage, so only the whole stage comes off. " +
		"Take off foundation, redirects too, or leave links-api out and put a card that removes its work"
	if res, err := w.plancFileReplan(p); err != nil || !slices.Equal(res.Findings, []string{want}) {
		t.Fatalf("the take-off of one card: %+v, %v; want the finding %q", res, err, want)
	}

	if _, err := w.runner.RevertGroup(t.Context(), w.task(plancTask), slices.Collect(maps.Values(w.plancCards())), "the api is wrong"); err != nil {
		t.Fatal(err)
	}
	pulls := w.plancOpenPulls()
	if named := fmt.Sprintf("newest first: #%d %s.", cards["integration"].IssueNumber, merge); len(pulls) != 1 || !strings.Contains(pulls[0], named) {
		t.Errorf("pull requests %q, want one that names the stage's one merge: %q", pulls, named)
	}
	if got := w.holds(w.f.BotUser+"/linkshort", "factory/"+w.plancRevertCards()[0], "base.go", "api.go", "redirects.go", "acceptance/links_test.go"); len(got) != 0 {
		t.Errorf("the revert leaves %q on main", got)
	}
}

// The branch of an integration card that started holds the stage as it was then, so a revision that
// changes what the stage holds stops that card and files a new one.
func TestAChangedStageGetsANewIntegrationCard(t *testing.T) {
	w := plancStage(t)
	w.exec(`UPDATE tasks SET status = 'running', plan_revision = 1 WHERE id = $1`, w.plancCards()["integration"].ID)
	w.plancReplan(1, "the layout is wrong", map[string]any{"off_main": true})
	const want = "card integration is the integration card and started: its branch holds the stage as it was before this revision. " +
		"plan_drop integration with stops_running true to stop it, and put a new integration card"
	if res, err := w.runner.FilePart(t.Context(), plancTask, "planner-revert", json.RawMessage(`{"cards":[{"key":"foundation","reason":"its layout is wrong"}]}`)); err != nil || len(res.Findings) > 0 {
		t.Fatalf("the take-off: %+v, %v", res, err)
	}
	card := testPlan().Cards[0]
	raw, err := json.Marshal(map[string]any{"key": "foundation-2", "role": card.Role, "title": card.Title, "why": card.Why, "summary": card.Summary,
		"directories": card.Directories, "acceptance": card.Acceptance, "rung": "cheap"})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := w.runner.FileAnswer(t.Context(), plancTask, policy.ToolPutCard, raw); err != nil || len(res.Findings) > 0 {
		t.Fatalf("the new card: %+v, %v", res, err)
	}
	res, err := w.runner.FilePart(t.Context(), plancTask, "planner-replan", json.RawMessage(`{}`))
	if err != nil || !slices.ContainsFunc(res.Findings, func(f string) bool { return strings.HasSuffix(f, want) }) {
		t.Fatalf("revision 2: %+v, %v; want the finding %q", res, err, want)
	}
}

// The card that lands a stage ended, and the stage's work waits on its branch. No plan closes over that and
// no next stage starts: the plan asks its human once, and Close closes the plan's issue.
func TestAStageThatNoCardLandsAsksAHuman(t *testing.T) {
	for _, end := range []string{"closed", "failed"} {
		t.Run(end, func(t *testing.T) {
			w := plancStage(t)
			cards := w.plancCards()
			last := cards["integration"]
			w.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, plancTask)
			w.exec(`UPDATE tasks SET status = 'closed', finished_at = now() WHERE id = $1`, cards["redirects"].ID)
			w.exec(`UPDATE tasks SET status = $2, finished_at = now() WHERE id = $1`, last.ID, end)
			for range 2 {
				w.runner.CriteriaPass(t.Context())
			}
			open, err := w.pg.OpenCasesOf(t.Context(), plancTask)
			if err != nil {
				t.Fatal(err)
			}
			if len(open) != 1 || open[0].Kind != casekinds.CaseDependencyFailed || open[0].StateKey != last.ID {
				t.Fatalf("the plan's cases %+v, want one about the integration card", open)
			}
			if p := w.task(plancTask); p.Status != "done" || w.f.Branch(repo, plancBranch) == "" {
				t.Fatalf("the plan is %s and the branch at %q, want both to wait for the answer", p.Status, w.f.Branch(repo, plancBranch))
			}
			if end == "failed" {
				return // Close ends the failed card first, as for any plan
			}
			if _, err := w.runner.Act(t.Context(), factoryd.ActInput{TaskID: plancTask, CaseID: open[0].ID, By: "ana", Rung: 3, Res: cases.Resolution{Action: cases.ActClose}}); err != nil {
				t.Fatal(err)
			}
			if is := w.f.Issue(repo, w.task(plancTask).IssueNumber); is.State != "closed" {
				t.Errorf("the plan's issue is %s, want closed: intake ends the plan by it", is.State)
			}
		})
	}
}

// A human merged the integration card's pull request in Forgejo from a head that lacks work of the stage.
// The cards it brought are on main, as a repair card reads them, the others stay on the branch, and the plan
// asks once, naming both.
func TestAMergeThatBringsLessThanTheStageLandsWhatItBrought(t *testing.T) {
	for name, landed := range map[string][]string{"nothing": nil, "one card": {"foundation"}, "the stage": {"foundation", "links-api"}} {
		t.Run(name, func(t *testing.T) {
			w := plancStage(t)
			cards := w.plancCards()
			head := w.f.Branch(repo, "main")
			if n := len(landed); n > 0 {
				head = w.task(cards[landed[n-1]].ID).MergeCommit
			}
			w.f.SetBranch(repo, "the-stage", head)
			w.f.Commit(repo, "the-stage", "integration", map[string]string{"last.txt": "last\n"})
			is := w.f.AddPull(repo, "", "the-stage", "main", w.f.BotUser, "the stage")
			if err := w.fj.MergePullRequestAsBot(t.Context(), "linkshort", "linkshort", is.Number, w.f.Branch(repo, "the-stage"), forge.Attribution{}, "the stage"); err != nil {
				t.Fatal(err)
			}
			last, merge := cards["integration"].ID, w.f.Branch(repo, "main")
			w.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, plancTask)
			w.exec(`UPDATE tasks SET status = 'closed', finished_at = now() WHERE id = $1`, cards["redirects"].ID)
			w.exec(`UPDATE tasks SET status = 'in-review', merge_commit = $2, pr_number = $3 WHERE id = $1`, last, merge, is.Number)
			if err := w.activity(stepnames.ActivityFinish, nil, last, "done", "merged"); err != nil {
				t.Fatal(err)
			}
			whole := len(landed) == 2
			for _, key := range []string{"foundation", "links-api"} {
				if c := w.task(cards[key].ID); c.OffMain() == slices.Contains(landed, key) || (c.MergeCommit == merge) != slices.Contains(landed, key) {
					t.Errorf("card %s is on %s by %s, want it on main %t", key, c.BaseBranch(), c.MergeCommit, slices.Contains(landed, key))
				}
			}
			if c := w.task(last); c.OffMain() {
				t.Error("the integration card, which merged into main, is not on main")
			}
			if _, runs, err := w.pg.StageBranch(t.Context(), plancTask); err != nil || runs == whole {
				t.Errorf("the stage runs %t, %v; want it to end %t", runs, err, whole)
			}
			for range 2 {
				w.runner.CriteriaPass(t.Context())
			}
			open, err := w.pg.OpenCasesOf(t.Context(), plancTask)
			if err != nil {
				t.Fatal(err)
			}
			asks := slices.DeleteFunc(open, func(c cases.Case) bool { return c.Kind != casekinds.CaseDependencyFailed })
			if whole {
				if len(asks) != 0 {
					t.Fatalf("the plan asks %+v, want nothing about the stage", asks)
				}
				return
			}
			if len(asks) != 1 || asks[0].StateKey != last {
				t.Fatalf("the plan asks %+v, want once about the stage", asks)
			}
			reason, _ := asks[0].Facts["reason"].(string)
			lacks, brought := "Main lacks the work of #"+strconv.FormatInt(cards["links-api"].IssueNumber, 10)+" (links-api), which the branch "+plancBranch+" alone holds.", "The merge brought the work of #"+strconv.FormatInt(cards["foundation"].IssueNumber, 10)+" (foundation)."
			if landed == nil && !strings.Contains(reason, "Main lacks the work of #2 (foundation) and #3 (links-api), which the branch") || landed != nil && (!strings.Contains(reason, lacks) || !strings.Contains(reason, brought)) {
				t.Errorf("the question is %q (%v), want what main lacks and what it holds", reason, asks[0].Facts)
			}
		})
	}
}
