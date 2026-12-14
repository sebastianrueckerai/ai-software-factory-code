package planning_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const (
	questFork       = "factory-agent/linkshort"
	questStartLine  = "this card's branch: finish what it holds, make it build green, and land it."
	questBranchPost = "POST /api/v1/repos/factory-agent/linkshort/branches basic factory-agent"
	questIssuePost  = "POST /api/v1/repos/linkshort/linkshort/issues basic factory-agent"
)

// questFinish ends card id with its base sha, as a card that started and
// stopped leaves it.
func questFinish(w *world, id, sha string) {
	w.t.Helper()
	if _, err := w.pg.DB().ExecContext(context.Background(), `UPDATE tasks SET status = 'closed', sha = $2, plan_revision = 1, finished_at = now() WHERE id = $1`, id, sha); err != nil {
		w.t.Fatal(err)
	}
}

// questContinuing files plan t-plan, closes card links-api on base sha b0,
// leaves branch factory/<its id> in the fork when keep is set and files
// revision 2, which adds a card starting from the work from names.
func questContinuing(w *world, keep bool, from string) (kernel.Task, string) {
	w.t.Helper()
	if ref := questFiled(w, questPlan()); len(ref.Filed) != 4 {
		w.t.Fatalf("the children: %+v", ref)
	}
	old := w.cardsByKey()["links-api"]
	questFinish(w, old.ID, "b0")
	var head string
	if keep {
		w.f.AddRepo(questFork, map[string]string{"README.md": "hi\n"})
		head = w.f.Commit(questFork, "factory/"+old.ID, "the half", map[string]string{"half.go": "package half\n"})
	}
	p := questPlan()
	p.Cards[2].DependsOn = []string{"foundation"}
	p.Cards = append(append(slices.Clone(p.Cards[:1]), p.Cards[2:]...), factoryd.PlanCard{Key: "links-again", Role: factoryd.RoleFeature, Title: "Links again", Why: "So the plan's feature gets built.",
		Summary: "It builds the card's part of the plan. Its acceptance tests check it.", Brief: "Finish the links.", From: from,
		Directories: []string{"internal/links"}, Acceptance: []factoryd.PlanItem{{Criterion: "links_crud", Text: "TestAgain in internal/links: the list answers 200"}}})
	if res := questAmend(w, p); len(res.Findings) != 0 || res.Revision != 2 {
		w.t.Fatalf("the amendment: %+v", res)
	}
	questRequestRevision(w, 2)
	return old, head
}

func questBranchOf(t *testing.T, w *world, id string) string {
	t.Helper()
	sha, err := w.fj.BranchHeadSHA(context.Background(), "factory-agent", "linkshort", "factory/"+id)
	if err != nil {
		return ""
	}
	return sha
}

func TestRequestPlanContinuesTheOldCardsBranchOnTheNewCardBeforeItsIssue(t *testing.T) {
	w := newWorld(t)
	old, head := questContinuing(w, true, "links-api")
	card := w.cardsByKey()["links-again"]
	start := "Starts from the work of #" + strings.TrimSpace(strings.Repeat(" ", 0)) + strconv.FormatInt(old.IssueNumber, 10) + " (links-api), on " + questStartLine
	if card.SHA != "b0" || questBranchOf(t, w, card.ID) != head {
		t.Fatalf("links-again filed at %q, its branch at %q; want the old base b0 and its head %s", card.SHA, questBranchOf(t, w, card.ID), head)
	}
	if !strings.Contains(card.Objective, start) || !strings.Contains(w.f.Issue("linkshort/linkshort", card.IssueNumber).Body, start) {
		t.Fatalf("the brief and the issue lack %q:\n%s", start, card.Objective)
	}
	calls := w.f.Calls()
	if b := slices.Index(calls, questBranchPost); b < 0 || slices.Index(calls[b:], questIssuePost) < 0 {
		t.Fatalf("the branch was not in place before the issue: %q", calls)
	}
}

func TestRequestPlanStartsFromMainWhenTheOldCardsBranchIsGone(t *testing.T) {
	w := newWorld(t)
	old, _ := questContinuing(w, false, "links-api")
	card := w.cardsByKey()["links-again"]
	gone := "The branch of #" + strconv.FormatInt(old.IssueNumber, 10) + " is gone: start from main."
	if card.SHA != "" || !strings.Contains(card.Objective, gone) || strings.Contains(card.Objective, "Starts from") {
		t.Fatalf("links-again without the branch filed at %q with:\n%s", card.SHA, card.Objective)
	}
	if got := questBranchOf(t, w, card.ID); got != "" {
		t.Fatalf("a gone branch was continued: %s", got)
	}
}

func TestRequestPlanContinuesTheCutPlansOwnBranchForAFromOfThePlansIssue(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	if ref := questFiled(w, questPlan()); len(ref.Filed) != 4 {
		t.Fatalf("the children: %+v", ref)
	}
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET sha = 'p0' WHERE id = 't-plan'`); err != nil {
		t.Fatal(err)
	}
	w.f.AddRepo(questFork, map[string]string{"README.md": "hi\n"})
	head := w.f.Commit(questFork, "factory/t-plan", "the half", map[string]string{"half.go": "package half\n"})
	tl := &factoryd.Timeline{Objects: w.objects, Events: w.pg, Store: w.pg}
	if err := tl.Append(ctx, "t-plan", "replan", map[string]any{"origin": factoryd.ReplanCut, "card": "t-plan", "work": "the half"}); err != nil {
		t.Fatal(err)
	}
	p := questPlan()
	p.Cards = append(slices.Clone(p.Cards), factoryd.PlanCard{Key: "cli", Role: factoryd.RoleFeature, Title: "CLI", Why: "So the plan's feature gets built.",
		Summary: "It builds the card's part of the plan. Its acceptance tests check it.", Brief: "Land the cut work.", From: "#1",
		Directories: []string{"internal/links"}, Acceptance: []factoryd.PlanItem{{Criterion: "links_crud", Text: "TestCLI in internal/links: the command runs"}}})
	if res := questAmend(w, p); len(res.Findings) != 0 || res.Revision != 2 {
		t.Fatalf("the amendment: %+v", res)
	}
	questRequestRevision(w, 2)
	card := w.cardsByKey()["cli"]
	if card.SHA != "p0" || questBranchOf(t, w, card.ID) != head ||
		!strings.Contains(card.Objective, "Starts from the work of #1, on "+questStartLine) {
		t.Fatalf("cli filed at %q, its branch at %q, with:\n%s", card.SHA, questBranchOf(t, w, card.ID), card.Objective)
	}
}

// A revision's card that continues an old card goes on with its raises:
// sessions, agent time and the raised ceiling, a card_extended row naming
// the old card, its issue and no pool. One whose ceiling stays at the
// policy's passes none on, and a card for a human inherits nothing.
func TestRequestPlanCarriesTheRaisesOfTheCardItContinues(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ceiling  float64
		dirs     []string
		inherit  bool
		ceiling_ float64
	}{
		{"a raised ceiling", 9, nil, true, 9},
		{"the policy's ceiling", 5, nil, true, 0},
		{"the branch is gone", 9, nil, true, 9},
		{"a card for a human", 9, []string{".forgejo/workflows/pr.yml"}, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := roundsContinuing(t, tc.ceiling)
			ui2 := w.roundsContinueFromUi(t, tc.dirs)
			if ui2.Usage.RaisedSessions != map[bool]int{true: 1, false: 0}[tc.inherit] ||
				ui2.Usage.RaisedTime != map[bool]time.Duration{true: 30 * time.Minute, false: 0}[tc.inherit] ||
				ui2.CeilingEUR != tc.ceiling_ {
				t.Errorf("the new card: %d sessions, %s of agent time, ceiling %.2f; want %d sessions, %s, ceiling %.2f",
					ui2.Usage.RaisedSessions, ui2.Usage.RaisedTime, ui2.CeilingEUR,
					map[bool]int{true: 1, false: 0}[tc.inherit], map[bool]time.Duration{true: 30 * time.Minute, false: 0}[tc.inherit], tc.ceiling_)
			}
			rows, err := w.pg.TaskEvents(context.Background(), ui2.ID, 100)
			if err != nil {
				t.Fatal(err)
			}
			var extended []kernel.Event
			for _, e := range rows {
				if e.Kind == factoryd.EventCardExtended {
					extended = append(extended, e)
				}
			}
			if !tc.inherit {
				if len(extended) != 0 {
					t.Errorf("card_extended rows %+v, want none for a card for a human", extended)
				}
				return
			}
			old := w.cardsByKey()["ui"]
			issue, _ := extended[0].Detail["inherited_issue"].(float64)
			if len(extended) != 1 || extended[0].Detail["inherited_from"] != old.ID ||
				extended[0].Detail["pool"] != false || issue != 31 {
				t.Errorf("card_extended rows %+v, want one naming the old card (#31) with pool false", extended)
			}
		})
	}
}
