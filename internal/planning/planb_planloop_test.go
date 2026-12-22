package planning_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const planbSessionTime = 5 * time.Minute

// planbAsked is the comment of writer alice on the plan, as the signal carries it.
func planbAsked(id int64, body string) activityio.TaskSignal {
	return activityio.TaskSignal{Author: "alice", Body: body, Comment: id}
}

func planbWriter(body string) string { return "writer alice asked for changes to the plan: " + body }

// planbEqual compares the findings each planner session was given with want.
func planbEqual(got, want [][]string) bool {
	return slices.EqualFunc(got, want, func(a, b []string) bool { return slices.Equal(a, b) || (len(a) == 0 && len(b) == 0) })
}

// planbAsks are the questions put to a human on the cards of task id, as each case's reason.
func (w *world) planbAsks(id string) []string {
	w.t.Helper()
	cases, err := w.pg.CasesOf(context.Background(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, c := range cases {
		if c.Facts["reason"] != nil {
			out = append(out, fmt.Sprint(c.Facts["reason"]))
		}
	}
	return out
}

// planbCapAsks is what the card's ask at the session cap says.
func planbCapAsks(finding string) string {
	return taskflow.CapReachedLadder + "\nlast: the planner filed no plan\n- " + finding
}

// Every planner session counts against the session cap. At the cap the card waits for
// a human with the findings, and a closed issue ends the task. A plain comment adds
// no session, an extend runs one more, and a resolution and its comment are one answer.
func TestPlanLoopAsksAtTheSessionCapAndTakesAnExtend(t *testing.T) {
	const finding = "plan: card web: size huge: split it; a card is one package, one page or one set of endpoints"
	keep := planbWriter("keep the web card small")
	goOn := planbWriter("one more go")
	keepAt := func(r *planbRun) {
		r.signalAfter(time.Hour, stepnames.SignalHumanComment, planbAsked(610, "keep the web card small"))
	}
	for _, tc := range []struct {
		name   string
		answer func(r *planbRun)
		closed time.Duration
		fourth []string // the fourth session's findings; nil: no fourth session
		asks   int      // the times the card asked
		again  time.Duration
	}{
		{"a plain comment", keepAt, 2 * time.Hour, nil, 2, time.Hour + 30*time.Second},
		{"a plain comment, then an extend", func(r *planbRun) {
			keepAt(r)
			r.raiseAt(2*time.Hour, 1)
			r.signalAfter(2*time.Hour, stepnames.SignalHumanComment, planbAsked(611, "one more go"))
		}, 3 * time.Hour, []string{keep, goOn}, 3, time.Hour + 30*time.Second},
		{"a plain comment, then an extend with its note, its comment's webhook copy after it", func(r *planbRun) {
			keepAt(r)
			r.resolveAt(2*time.Hour, "one more go", 611, 0)
			r.signalAfter(2*time.Hour+time.Second, stepnames.SignalHumanComment, activityio.TaskSignal{Author: "sebastian", Body: "one more go", Comment: 611})
		}, 3 * time.Hour, []string{keep, "writer sebastian asked for changes to the plan: one more go"}, 3, time.Hour + 30*time.Second},
		{"a plain comment, then an extend with its note, its comment's webhook copy before it", func(r *planbRun) {
			keepAt(r)
			r.signalAfter(2*time.Hour, stepnames.SignalHumanComment, activityio.TaskSignal{Author: "sebastian", Body: "one more go", Comment: 611})
			r.resolveAt(2*time.Hour+time.Second, "one more go", 611, 0)
		}, 3 * time.Hour, []string{keep, "writer sebastian asked for changes to the plan: one more go"}, 3, time.Hour + 30*time.Second},
		{"an extend by its case's resolution alone", func(r *planbRun) {
			r.resolveAt(time.Hour, "", 0, 0)
		}, 2 * time.Hour, []string{finding}, 2, 0},
		{"an extend made while the third session ran", func(r *planbRun) {
			r.raiseAt(12*time.Minute, 1)
		}, 2 * time.Hour, []string{finding}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			plan := w.planbPlanTask("alice")
			r := w.planbRunOf(plan.ID)
			r.planner(planbSessionTime, planbSays(finding))
			tc.answer(r)
			r.signalAfter(tc.closed, stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "alice"})
			if final := r.run(); final != "closed" {
				t.Fatalf("final %q, want closed", final)
			}
			if got := w.planbFinal(plan.ID); got != "closed: "+alerts.ReasonIssueClosed+" before the plan filed its cards" {
				t.Fatalf("final %q", got)
			}
			sessions := 3
			if tc.fourth != nil {
				sessions = 4
			}
			given := r.planbGiven()
			if len(given) != sessions || tc.fourth != nil && !slices.Equal(given[3], tc.fourth) {
				t.Fatalf("planner sessions were given %q, want %d, a fourth with %q", given, sessions, tc.fourth)
			}
			if asks := r.at[stepnames.ActivityOpenTrip]; len(asks) != tc.asks {
				t.Fatalf("the card asked at %v, want %d asks", asks, tc.asks)
			} else if tc.again != 0 && asks[1] != tc.again {
				t.Fatalf("asked again %s after the start, want %s", asks[1], tc.again)
			}
			if got := w.planbAsks(plan.ID); len(got) == 0 || got[0] != planbCapAsks(finding) {
				t.Fatalf("the question put to a human %q, want %q", got, planbCapAsks(finding))
			}
			if u := w.task(plan.ID).Usage; u.Attempts != sessions || u.ExtraAttempts != 0 || u.RaisedSessions != sessions-3 {
				t.Fatalf("usage %+v, want %d attempts, none granted, %d raised", u, sessions, sessions-3)
			}
		})
	}
}

// envSignals is the workflow client that hands a signal to the test's run.
type envSignals struct {
	factoryd.Workflows
	r *planbRun
}

func (e envSignals) Signal(_ context.Context, _, name string, sig activityio.TaskSignal) error {
	e.r.env.SignalWorkflow(name, sig)
	return nil
}

// The third session files revision 2 with a question, and the project
// agent's answer is not the recommended choice: the plan needs one more
// planner round, an agent's answer grants no session, the cap is reached,
// and the ask says so, not that the revision waits for its answers.
func TestPlanLoopsCapAfterAnswersThatChangeTheRevisionNamesThePendingRound(t *testing.T) {
	const finding = "plan: card web: size huge: split it; a card is one package, one page or one set of endpoints"
	w := newWorld(t)
	plan := w.planbPlanTask("alice")
	w.planbEarlier(plan.ID)
	p := testPlan()
	p.Questions = []plans.PlanQuestion{{Text: "How long are the links kept?", Choices: []string{"30 days", "A year"}, Recommended: "A year",
		Grounds: "a year covers a campaign", Changes: []string{"Links go after 30 days.", "Links stay a year."}}}
	r := w.planbRunOf(plan.ID)
	r.planner(planbSessionTime, planbSays(finding), planbSays(finding), r.planbStores(p))
	r.env.RegisterDelayedCallback(func() {
		ctx := context.Background()
		qs, err := w.pg.PlanQuestions(ctx, plan.ID, 2)
		if err != nil || len(qs) == 0 {
			t.Errorf("revision 2's questions %+v, %v", qs, err)
			return
		}
		for i, q := range qs {
			decision, answer := "", "30 days"
			if q.Kind == plans.QuestionConfirmation {
				decision, answer = plans.DecisionConfirm, ""
			}
			if err := factoryd.AnswerPlan(ctx, w.pg, envSignals{r: r}, plan.ID, 2, i+1, decision, answer, kernel.ChatUser); err != nil {
				t.Errorf("answer %d: %v", i+1, err)
			}
		}
	}, time.Hour)
	r.signalAfter(2*time.Hour, stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "alice"})
	if final := r.run(); final != "closed" {
		t.Fatalf("final %q, want closed", final)
	}
	const want = taskflow.CapReachedLadder + "\nlast: plan revision 2 is answered and its answers change it: one more planner session revises it with them"
	if got := w.planbAsks(plan.ID); len(got) != 1 || !strings.HasPrefix(got[0], want) {
		t.Fatalf("the questions put to a human %q, want one that starts %q", got, want)
	}
}

// planbPrices is a fixed price book, so the session floor reads a cost.
type planbPrices struct{}

func (planbPrices) Price(_ context.Context, _ string) (policy.Price, error) {
	return policy.Price{In: 3e-6, CacheRead: 3e-7, Out: 1.5e-5, MaxOutput: 32768}, nil
}

// A planner session the card's money cannot fund never opens: RunPlan
// escalates before any session runs, naming the raise on the card.
func TestReportSessionRefusesAnOpeningTheBudgetCannotPay(t *testing.T) {
	w := newWorld(t)
	w.cfg.Policy = func() policy.Version { return w.version }
	w.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return w.version, true, nil }
	w.version.Document.Budget.SessionFloorFrontierEUR = 5
	w.version.Document.Budget.SessionFloorCheapEUR = 5
	w.cfg.Prices = planbPrices{}
	if r, err := factoryd.NewRunner(w.cfg, w.pg, w.kubeC, w.fj,
		&factoryd.Completion{Store: w.pg, Forgejo: w.fj, LiteLLM: litellmKeys(t)}, w.objects, &factoryd.SupervisorModel{}); err != nil {
		t.Fatal(err)
	} else {
		// the next test empties the database and restarts its ids: work left
		// running here would write into that test's cases
		t.Cleanup(r.WaitRungs)
		w.runner = r
	}
	ctx := context.Background()
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Track: policy.TrackPlan, Source: kernel.SourceWebhook,
		Repository: repo, IssueNumber: 1, Status: "queued", BudgetEUR: 2, SpentEUR: 1.9, Process: "spec"})
	if err := w.objects.Put(ctx, "sessions/t-plan/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	var res plans.PlanResult
	if err := w.activity(plans.ActivityRunPlan, &res, "t-plan", "factory/big", int64(7), []string(nil),
		time.Duration(0), time.Duration(0), []string(nil), []int64(nil), time.Duration(0), false); err != nil {
		t.Fatal(err)
	}
	if !res.StartFailed || res.Revision != 0 || len(res.Findings) != 0 {
		t.Fatalf("the run = %+v, want a start that failed with no revision and no findings", res)
	}
	if !strings.Contains(res.Escalate, "Raise the budget and answer") || !strings.Contains(res.Escalate, "session floor") {
		t.Fatalf("the ask %q, want the money ask naming the raise and the floor", res.Escalate)
	}
	sessions, err := w.pg.RecentSessions(ctx, "t-plan", time.Now().Add(time.Minute), 3)
	if err != nil || len(sessions) != 0 {
		t.Fatalf("sessions %v, %v, want none opened", sessions, err)
	}
}
