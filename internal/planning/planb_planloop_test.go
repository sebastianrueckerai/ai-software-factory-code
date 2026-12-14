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
)

const planbSessionTime = 5 * time.Minute

var planbNoFence = "plan: no fenced json block in the last message"

// planbAsked is the comment of writer alice on the plan, as the signal carries it.
func planbAsked(id int64, body string) factoryd.TaskSignal {
	return factoryd.TaskSignal{Author: "alice", Body: body, Comment: id}
}

func planbWriter(body string) string { return "writer alice asked for changes to the plan: " + body }

// planbEqual compares the findings each planner session was given with want.
func planbEqual(got, want [][]string) bool {
	return slices.EqualFunc(got, want, func(a, b []string) bool { return slices.Equal(a, b) || (len(a) == 0 && len(b) == 0) })
}

// planbIgnored are the human comments the run's timeline records as ignored, as "id why".
func (w *world) planbIgnored(id string) []string {
	var out []string
	for _, s := range w.planbSteps(id, "signal") {
		if s["signal"] == factoryd.SignalHumanComment && s["ignored"] != nil {
			out = append(out, fmt.Sprintf("%v %v", s["comment"], s["ignored"]))
		}
	}
	return out
}

// An invalid plan goes back to the planner as its findings. A writer's comment on
// the waiting plan asks for a new revision, unless it is older than the plan. The
// issue's close ends the task closed before any card is filed.
func TestPlanLoopSendsFindingsAndWritersCommentsBackAndEndsOnTheClose(t *testing.T) {
	w := newWorld(t)
	plan := w.planbPlanTask("alice")
	r := w.planbRunOf(plan.ID)
	r.planner(planbSessionTime, planbSays(planbNoFence), r.planbStores(planbPlanN(1)), r.planbStores(planbPlanN(2)))
	r.signalAfter(2*time.Hour, factoryd.SignalHumanComment, planbAsked(7003, "split the web card"))
	r.signalAfter(3*time.Hour, factoryd.SignalHumanComment, planbAsked(1, "a redelivered old remark"))
	r.signalAfter(4*time.Hour, factoryd.SignalIssueClosed, factoryd.TaskSignal{Author: "alice"})
	if final := r.run(); final != "closed" {
		t.Fatalf("final %q, want closed", final)
	}
	if got := w.planbFinal(plan.ID); got != "closed: "+factoryd.ReasonIssueClosed+" before the plan filed its cards" {
		t.Errorf("final %q", got)
	}
	want := [][]string{nil, {planbNoFence}, {planbWriter("split the web card")}}
	if got := r.planbGiven(); !planbEqual(got, want) {
		t.Errorf("planner sessions were given %q, want %q", got, want)
	}
	if got := w.planbPlanSteps(plan.ID); !slices.Equal(got, []string{"approval_requested 1", "approval_requested 2"}) {
		t.Errorf("plan steps %q, want both revisions asked about", got)
	}
	if got := w.planbIgnored(plan.ID); !slices.Equal(got, []string{"1 older than the plan or question the planner answered"}) {
		t.Errorf("ignored comments %q", got)
	}
}

// planbEscalates is a planner answer that stops to ask a human.
func planbEscalates(ask string, startFailed bool) planbAnswer {
	return func(planbSession) factoryd.PlanResult {
		return factoryd.PlanResult{Escalate: ask, StartFailed: startFailed, EscalateKind: factoryd.CaseOther}
	}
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

// A planner that stops to ask a human, by its own escalate or the gate supervisor's,
// puts the question on the card, and the answer goes to the next session. The
// issue's close while a session runs ends the task before another one.
func TestPlanLoopPutsAPlannersQuestionToAHumanAndTakesTheAnswer(t *testing.T) {
	w := newWorld(t)
	plan := w.planbPlanTask("alice")
	ask := "The session stopped (agent_escalation, escalate): which login does the spec mean?"
	r := w.planbRunOf(plan.ID)
	r.planner(planbSessionTime, planbEscalates(ask, false), planbSays("plan: 1 cards; this process allows 2 to 12"))
	r.signalAfter(time.Hour, factoryd.SignalHumanComment, planbAsked(602, "magic links"))
	r.signalAfter(time.Hour+planbSessionTime+time.Minute, factoryd.SignalIssueClosed, factoryd.TaskSignal{Author: "alice"})
	if final := r.run(); final != "closed" {
		t.Fatalf("final %q, want closed", final)
	}
	if got := w.planbFinal(plan.ID); got != "closed: "+factoryd.ReasonIssueClosed+" without merge" {
		t.Errorf("final %q", got)
	}
	if got := w.planbAsks(plan.ID); !slices.Equal(got, []string{ask}) {
		t.Errorf("questions put to a human %q, want %q", got, []string{ask})
	}
	if want := [][]string{nil, {planbWriter("magic links")}}; !planbEqual(r.planbGiven(), want) {
		t.Errorf("planner sessions were given %q, want %q", r.planbGiven(), want)
	}
}

// A planner session that could not start asks a human at once and costs
// the task no attempt: after the session the answer starts, the task carries
// one session's.
func TestPlanLoopChargesNothingForASessionThatCouldNotStart(t *testing.T) {
	w := newWorld(t)
	plan := w.planbPlanTask("alice")
	ask := "The session could not start (image pull): push the worker image or correct its reference"
	r := w.planbRunOf(plan.ID)
	r.planner(planbSessionTime, planbEscalates(ask, true), r.planbStores(planbPlanN(1)))
	r.signalAfter(time.Hour, factoryd.SignalHumanComment, planbAsked(602, "the image is pushed"))
	r.signalAfter(2*time.Hour, factoryd.SignalIssueClosed, factoryd.TaskSignal{Author: "alice"})
	if final := r.run(); final != "closed" {
		t.Fatalf("final %q, want closed", final)
	}
	if got := w.planbFinal(plan.ID); got != "closed: "+factoryd.ReasonIssueClosed+" before the plan filed its cards" {
		t.Errorf("final %q", got)
	}
	if got := w.planbAsks(plan.ID); len(got) < 1 || got[0] != ask || len(r.sessions) != 2 {
		t.Errorf("questions %q after %d sessions, want %q first and two sessions", got, len(r.sessions), ask)
	}
	if u := w.task(plan.ID).Usage; u.Attempts != 1 {
		t.Errorf("usage %+v, want one attempt: the session that could not start cost none", u)
	}
}

// planbCapAsks is what the card's ask at the session cap says.
func planbCapAsks(finding string) string {
	return factoryd.CapReachedLadder + "\nlast: the planner filed no plan\n- " + finding
}

// Every planner session counts against the session cap. At the cap the card waits for
// a human with the findings, and a closed issue ends the task. A plain comment adds
// no session, an extend runs one more, and a resolution and its comment are one answer.
func TestPlanLoopAsksAtTheSessionCapAndTakesAnExtend(t *testing.T) {
	const finding = "plan: card web: size huge: split it; a card is one package, one page or one set of endpoints"
	keep := planbWriter("keep the web card small")
	goOn := planbWriter("one more go")
	keepAt := func(r *planbRun) {
		r.signalAfter(time.Hour, factoryd.SignalHumanComment, planbAsked(610, "keep the web card small"))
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
			r.signalAfter(2*time.Hour, factoryd.SignalHumanComment, planbAsked(611, "one more go"))
		}, 3 * time.Hour, []string{keep, goOn}, 3, time.Hour + 30*time.Second},
		{"a plain comment, then an extend with its note, its comment's webhook copy after it", func(r *planbRun) {
			keepAt(r)
			r.resolveAt(2*time.Hour, "one more go", 611, 0)
			r.signalAfter(2*time.Hour+time.Second, factoryd.SignalHumanComment, factoryd.TaskSignal{Author: "sebastian", Body: "one more go", Comment: 611})
		}, 3 * time.Hour, []string{keep, "writer sebastian asked for changes to the plan: one more go"}, 3, time.Hour + 30*time.Second},
		{"a plain comment, then an extend with its note, its comment's webhook copy before it", func(r *planbRun) {
			keepAt(r)
			r.signalAfter(2*time.Hour, factoryd.SignalHumanComment, factoryd.TaskSignal{Author: "sebastian", Body: "one more go", Comment: 611})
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
			r.signalAfter(tc.closed, factoryd.SignalIssueClosed, factoryd.TaskSignal{Author: "alice"})
			if final := r.run(); final != "closed" {
				t.Fatalf("final %q, want closed", final)
			}
			if got := w.planbFinal(plan.ID); got != "closed: "+factoryd.ReasonIssueClosed+" before the plan filed its cards" {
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
			if asks := r.at[factoryd.ActivityOpenTrip]; len(asks) != tc.asks {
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

// planbGrants are the grants the card's run recorded, as "by sessions agent-time".
func (w *world) planbGrants(id string) []string {
	var out []string
	for _, e := range w.planbEvents(id, factoryd.EventCardExtended) {
		out = append(out, fmt.Sprintf("%s %v %vs", e.Actor, e.Detail["sessions"], e.Detail["agent_time_s"]))
	}
	return out
}

// After the session cap, a revision waits for a human. A person's change request or
// comment buys one more planner session as the person's grant, with no cap ask. The
// project agent's request buys nothing. A person's Confirm files the cards with no grant.
func TestPlanLoopAtTheCapGrantsAHumansAnswerOrCommentOneSession(t *testing.T) {
	for _, tc := range []struct {
		name     string
		answer   func(r *planbRun)
		final    string
		filed    string
		sessions int
		findings [][]string
		asks     []string
		grants   []string
		extra    int
	}{
		{"a human's answer grants a session", func(r *planbRun) { r.answerAt(time.Hour, "sebastian", factoryd.DecisionRevise, "split the web card") },
			"done", "done: plan revision 4 filed 4 cards", 1, [][]string{nil}, nil, []string{"sebastian 1 0s"}, 1},
		{"the agent's answer asks", func(r *planbRun) {
			r.answerAt(time.Hour, factoryd.ChatUser, factoryd.DecisionRevise, "split the web card")
		},
			"closed", "closed: " + factoryd.ReasonIssueClosed + " before the plan filed its cards", 0, nil, []string{factoryd.CapReachedLadder + "\nlast: no session answered a plan"}, nil, 0},
		{"a human's comment grants a session", func(r *planbRun) {
			r.signalAfter(time.Hour, factoryd.SignalHumanComment, planbAsked(710, "split the API"))
		}, "done", "done: plan revision 4 filed 4 cards", 1, [][]string{{planbWriter("split the API")}}, nil, []string{"alice 1 0s"}, 1},
		{"a human's confirm files with no session", func(r *planbRun) { r.answerAt(time.Hour, "sebastian", factoryd.DecisionConfirm, "") },
			"done", "done: plan revision 3 filed 4 cards, as its answers confirmed it", 0, nil, nil, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			plan := w.planbWaiting(3)
			r := w.planbRunOf(plan.ID)
			r.planner(planbSessionTime, r.planbStores(planbPlanN(4)))
			tc.answer(r)
			r.signalAfter(3*time.Hour, factoryd.SignalIssueClosed, factoryd.TaskSignal{Author: "sebastian"})
			if final := r.run(); final != tc.final || w.planbFinal(plan.ID) != tc.filed {
				t.Fatalf("final %q, %q; want %q, %q", final, w.planbFinal(plan.ID), tc.final, tc.filed)
			}
			if len(r.sessions) != tc.sessions || tc.findings != nil && !planbEqual(r.planbGiven(), tc.findings) {
				t.Fatalf("planner sessions %q, want %d given %q", r.planbGiven(), tc.sessions, tc.findings)
			}
			if asks := w.planbAsks(plan.ID); !slices.Equal(asks, tc.asks) {
				t.Fatalf("questions put to a human %q, want %q", asks, tc.asks)
			}
			if grants := w.planbGrants(plan.ID); !slices.Equal(grants, tc.grants) {
				t.Fatalf("grants %q, want %q", grants, tc.grants)
			}
			if got := w.task(plan.ID).Usage.ExtraAttempts; got != tc.extra {
				t.Fatalf("extra sessions %d, want %d", got, tc.extra)
			}
		})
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
		w.runner = r
	}
	ctx := context.Background()
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Track: policy.TrackPlan, Source: factoryd.SourceWebhook,
		Repository: repo, IssueNumber: 1, Status: "queued", BudgetEUR: 2, SpentEUR: 1.9, Process: "spec"})
	if err := w.objects.Put(ctx, "sessions/t-plan/timeline.jsonl", []byte("")); err != nil {
		t.Fatal(err)
	}
	var res factoryd.PlanResult
	if err := w.activity(factoryd.ActivityRunPlan, &res, "t-plan", "factory/big", int64(7), []string(nil),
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
