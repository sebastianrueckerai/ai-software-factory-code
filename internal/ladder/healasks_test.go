package ladder_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// waitingCard is a card at the human whose one ask ended endedAgo ago.
func (w *world) waitingCard(id string, endedAgo time.Duration) (kernel.Task, factoryd.Case) {
	w.t.Helper()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the card stopped", "work")
	w.card(id, "waiting-human", func(t *kernel.Task) { t.IssueNumber = issue.Number })
	c := w.humanCase(id, factoryd.CaseSessionCap, askedCap)
	w.record(id, factoryd.EventQuestionAnswered, "sebastian", factoryd.ViaChat, map[string]any{
		"action": factoryd.ActExtend, "agent_time_s": 1800, "comment": int64(27002)})
	c = w.caseByID(c.ID)
	if c.Status != factoryd.CaseResolved {
		w.t.Fatalf("the cap case = %+v, want it resolved by the answer", c)
	}
	w.exec(`UPDATE cases SET resolved_at = now() - make_interval(secs => $2) WHERE id = $1`, c.ID, endedAgo.Seconds())
	task, _, err := w.pg.Task(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return task, c
}

type approvalsDown struct{ *factoryd.PGStore }

func (approvalsDown) ApprovalRequests(context.Context, string) ([]factoryd.ApprovalRequest, error) {
	return nil, errors.New("the approval requests cannot be read")
}

func (w *world) healPass(store factoryd.Store) {
	w.t.Helper()
	tree := w.tree
	factoryd.HealPass(w.t.Context(), store, w.wf, &factoryd.Intake{Store: w.pg, Forgejo: w.f, Workflows: w.wf, BotUser: w.fj.BotUser,
		Policy: func() policy.Tree { return tree }}, nil, func(context.Context, string) (bool, error) { return false, nil }, w.r)
}

func (w *world) commentsOn(issue int64) []string {
	var out []string
	for _, c := range w.fj.Issue(demoRepo, issue).Comments {
		out = append(out, c.Body)
	}
	return out
}

func (w *world) liveKinds(id string) []factoryd.CaseKind {
	var out []factoryd.CaseKind
	for _, c := range w.openCases(id) {
		out = append(out, c.Kind)
	}
	return out
}

// A card that waits on a human with no ask gets its ask back, once and in
// one face, after the wait outlasts the bound; a live ask of any kind, a wait
// inside the bound, a plan whose requests cannot be read, and a flag's end
// each keep the card as it is, and a lone monitor flag does not count as an
// ask.
func TestAWaitWithNoAskIsAskedAgainOnceAndNoSoonerThanItsBound(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	bound := w.tree.WaitsOf(demoRepo).AtHuman
	old := bound + 5*time.Minute

	_, ended := w.waitingCard("t-askless", old)
	w.healPass(w.pg)
	live := w.openCases("t-askless")
	if len(live) != 1 || live[0].ID == ended.ID || live[0].Facts["asked_again"] != "askless" {
		t.Fatalf("the healed card's live asks = %+v, want one fresh case asking again after the wait with no ask", live)
	}
	w.healPass(w.pg)
	if again := w.openCases("t-askless"); len(again) != 1 || again[0].ID != live[0].ID {
		t.Fatalf("a second pass left %+v, want the same ask", again)
	}

	w.waitingCard("t-fresh", bound/2)
	w.waitingCard("t-asked", old)
	w.openCase(factoryd.CaseAgentEscalate, "t-asked", "which file?")
	w.waitingCard("t-plan", old)
	w.exec(`UPDATE tasks SET track = 'plan' WHERE id = 't-plan'`)
	w.planRevisions("t-plan", 1)
	w.planAsk("t-plan", "Which database?", 1, 1, "")
	w.waitingCard("t-merge", old)
	w.openMerge("t-merge", "abc1479")
	w.waitingCard("t-newerflag", bound/2)
	flag := w.openCase(factoryd.CaseMonitorFlag, "t-newerflag", "Monitor flag: wait_over_bound")
	if err := w.pg.WithdrawCase(ctx, flag.ID, "the flag settled"); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE cases SET resolved_at = now() - interval '2 hours' WHERE id = $1`, flag.ID)

	w.waitingCard("t-flag", old)
	w.openCase(factoryd.CaseMonitorFlag, "t-flag", "Monitor flag: wait_over_bound")

	blind, _ := w.waitingCard("t-blind", old)
	w.exec(`UPDATE tasks SET track = 'plan' WHERE id = 't-blind'`)
	w.planRevisions("t-blind", 1)
	if _, _, err := w.pg.PutPlanConfirmation(ctx, "t-blind", 1, factoryd.PlanQuestion{Text: "Does the spec hold?"}); err != nil {
		t.Fatal(err)
	}
	w.planAsk("t-blind", "Does the spec hold?", 1, 1, factoryd.QuestionConfirmation)
	for _, c := range w.openCases("t-blind") {
		if err := w.pg.WithdrawCase(ctx, c.ID, "withdrawn while the plan waited"); err != nil {
			t.Fatal(err)
		}
		w.exec(`UPDATE cases SET resolved_at = now() - interval '10 minutes' WHERE id = $1`, c.ID)
	}
	w.openApprovalPlan("t-blind", 1)

	w.healPass(approvalsDown{w.pg})
	if n := len(w.openCases("t-blind")); n != 0 || len(w.commentsOn(blind.IssueNumber)) != 0 {
		t.Errorf("t-blind: with its requests unreadable the pass asked %v, posted %q; want nothing", w.liveKinds("t-blind"), w.commentsOn(blind.IssueNumber))
	}
	w.healPass(w.pg)
	for _, c := range []struct {
		id   string
		want int
	}{{"t-fresh", 0}, {"t-asked", 1}, {"t-plan", 1}, {"t-merge", 1}, {"t-newerflag", 0}} {
		if n := len(w.openCases(c.id)); n != c.want {
			t.Errorf("%s: live cases = %v, want %d", c.id, w.liveKinds(c.id), c.want)
		}
	}
	got := w.liveKinds("t-flag")
	if len(got) != 2 || !slices.Contains(got, factoryd.CaseMonitorFlag) {
		t.Errorf("t-flag: live kinds %v, want the flag and one new ask", got)
	}

	w.healPass(w.pg)
	restored := w.openCases("t-blind")
	if len(restored) != 1 || restored[0].Kind != factoryd.CasePlanConfirmation || !strings.HasSuffix(restored[0].StateKey, "@r1") ||
		restored[0].OwnerRung != 0 || restored[0].NextWakeAt == nil || len(w.commentsOn(blind.IssueNumber)) != 0 {
		t.Fatalf("t-blind: live cases %+v, comments %q; want revision 1's confirmation open at rung 0 with its own ask and no face", restored, w.commentsOn(blind.IssueNumber))
	}
}

// The heal's new case names the case whose ask it asks again, so the run
// that waits on the old one hears its answer.
func TestTheHealsCaseNamesTheCaseItAsksAgain(t *testing.T) {
	w := newWorld(t)
	_, first := w.waitingCard("t-again", w.tree.WaitsOf(demoRepo).AtHuman+time.Minute)
	w.healPass(w.pg)
	healed := w.openCases("t-again")
	if len(healed) != 1 {
		t.Fatalf("live cases = %+v, want the one ask again", healed)
	}
	if again, _ := healed[0].Facts["asks_again"].(float64); int64(again) != first.ID || healed[0].ID == first.ID {
		t.Fatalf("the healed case %d, facts %v; want a new case asking case %d again", healed[0].ID, healed[0].Facts, first.ID)
	}
}

func (w *world) openApprovalPlan(taskID string, revision int) {
	w.t.Helper()
	spec, err := json.Marshal(factoryd.PlanSpec{Revision: revision, SHA256: "a"})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.pg.OpenApproval(w.t.Context(), factoryd.ApprovalRequest{Kind: factoryd.ApprovalPlan, TaskID: taskID, Project: demoRepo, Spec: spec}); err != nil {
		w.t.Fatal(err)
	}
}
