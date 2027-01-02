package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"math"

	"go.temporal.io/sdk/activity"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The ways a trip asks a card's standing question again: a run's restart,
// and the heal pass's find of a card that waits with no live ask.
const (
	AgainAskless = "askless"
)

// TripAttempt is one attempt of a trip's activity: its id, the run's and
// the activity's, and its number, 1 for the first.
type TripAttempt struct {
	ID string
	N  int32
}

// resolver is one row of rung 0: it fires on a case's kind and facts and
// returns the resolution it took, or nil. Took says what it found and did
// in plain words, for the human whose case it takes (Retake). A row that
// holds its case in place of a resolution has Hold instead: it sets the
// case's wake itself and answers held, and its error hands the case up
// with why. Needs names the readers of the card's facts (tripFacts) the row
// and its action read: one of them unread keeps the row from firing, and
// no other reader does. Back says the row may take a stop that came back
// after rung 0 resolved prior, a case of its kind and key; a row with none
// takes no stop that came back.
type resolver struct {
	Name  string
	Needs []string
	Back  func(prior cases.Case, f cases.CaseFacts) bool
	Fire  func(ctx context.Context, r *ladder, c cases.Case, f cases.CaseFacts) (*cases.Resolution, error)
	Took  func(c cases.Case, f cases.CaseFacts, res cases.Resolution) string
	Hold  func(ctx context.Context, r *ladder, c cases.Case) (held bool, err error)
}

// rung0 is rung 0's table, in the order its rows are tried on a case whose
// kind names them (cases.KindTable). Act carries a row's resolution out on rung
// 0: it checks the action table again, runs what lives outside the run and
// records the step. It is set in init: a row's run reaches Climb, whose
// check of a case's cause reads the table.
var rung0 []resolver

func init() {
	rung0 = []resolver{
		// an open pull request whose head is green and approved goes to the
		// approval again: no session is asked for
		{Name: "route_approval", Needs: []string{"events", cases.PartialTimeline, "checks"}, Fire: func(_ context.Context, _ *ladder, c cases.Case, f cases.CaseFacts) (*cases.Resolution, error) {
			return rungZeroTakes(f, cases.Resolution{Action: cases.ActRouteApproval}), nil
		}, Took: func(_ cases.Case, f cases.CaseFacts, _ cases.Resolution) string {
			found := "every check on head " + textutil.ShortSHA(f.Head) + " is green"
			if f.Kind != casekinds.CasePolicyClass {
				found += ", its newest review approved it"
			}
			return found + " and it still merges into main, so the factory sent it to the approval"
		}},
		// a red head's checks run again, once per head (RerunOnHead)
		{Name: "rerun_checks", Needs: []string{"checks", cases.PartialTimeline, "cases"}, Fire: func(_ context.Context, _ *ladder, c cases.Case, f cases.CaseFacts) (*cases.Resolution, error) {
			return rungZeroTakes(f, cases.Resolution{Action: cases.ActRerunChecks}), nil
		}, Took: func(_ cases.Case, f cases.CaseFacts, _ cases.Resolution) string {
			return "a check on head " + textutil.ShortSHA(f.Head) + " failed, so the factory ran the checks again"
		}},
		// the check-in found a red check's cause outside the repository:
		// the head's red checks run again once (RerunOnHead), and a red
		// again is the human's (humanOnly)
		{Name: "rerun_outside", Needs: []string{"checks", cases.PartialTimeline, "cases"}, Fire: func(_ context.Context, _ *ladder, c cases.Case, f cases.CaseFacts) (*cases.Resolution, error) {
			if kind, _ := c.Facts["reason_kind"].(string); kind != sessionfacts.CheckOutside {
				return nil, nil
			}
			return rungZeroTakes(f, cases.Resolution{Action: cases.ActRerunChecks}), nil
		}, Took: func(_ cases.Case, f cases.CaseFacts, _ cases.Resolution) string {
			return "the check-in found the cause of the red check outside the repository, so the factory ran the red checks of head " + textutil.ShortSHA(f.Head) + " again"
		}},
		// a checks wait's stop whose checks are green, or whose jobs a runner
		// took after none had: the wait runs again, each once per head
		// (WaitedOnHead, Back): a wait on green checks that stops again is no
		// wait's to end
		{Name: "wait_checks", Needs: []string{"checks", "cases"}, Back: func(prior cases.Case, f cases.CaseFacts) bool {
			return f.Checks == "green" && prior.Resolution.Args["runner"] == true
		}, Fire: func(_ context.Context, _ *ladder, c cases.Case, f cases.CaseFacts) (*cases.Resolution, error) {
			switch {
			case f.Checks == "green":
				return rungZeroMay(f, cases.Resolution{Action: cases.ActWaitChecks})
			case runnerCame(c, f):
				return rungZeroMay(f, cases.Resolution{Action: cases.ActWaitChecks, Args: map[string]any{"runner": true}})
			}
			return nil, nil
		}, Took: func(_ cases.Case, f cases.CaseFacts, _ cases.Resolution) string {
			if f.Checks != "green" {
				return "a runner took the jobs of the checks on head " + textutil.ShortSHA(f.Head) + ", so the factory resumed the checks wait"
			}
			return "every check on head " + textutil.ShortSHA(f.Head) + " is green, so the factory resumed the checks wait"
		}},
		// a day's, a month's or a project's cap: the run's own wait (capWait)
		// ends it once the cap no longer binds a session or its period turns,
		// and the same check (capLift) resumes the card here when it reads so
		// first, its words the check's; a case that names no model has no
		// session to weigh and waits for the run
		{Name: "cap_wait", Needs: roomNeeds, Fire: func(ctx context.Context, r *ladder, c cases.Case, f cases.CaseFacts) (*cases.Resolution, error) {
			model, _ := c.Facts["model"].(string)
			if model == "" {
				return nil, nil
			}
			var decision string
			for d, k := range cases.CapWaitKinds {
				if k == c.Kind {
					decision = d
				}
			}
			lift, err := r.capLift(ctx, activityio.CapCheck{TaskID: c.TaskID, Model: model, Decision: decision, Turned: !time.Now().Before(money.CapTurn(decision, c.OpenedAt))})
			if err != nil || !lift.Resume {
				return nil, err
			}
			return rungZeroMay(f, cases.Resolution{Action: cases.ActResume, Note: lift.Why, Moments: lift.Moments})
		}, Took: func(_ cases.Case, _ cases.CaseFacts, res cases.Resolution) string { return res.Note }},
		// a provider's refusal of the card's model: a call on the model the
		// gateway allowed since the stop opened, whichever card made it,
		// says the provider answers again, and the card resumes; a stop that
		// came back after that stays with the human (firing)
		{Name: "provider_answers", Needs: roomNeeds, Fire: func(ctx context.Context, r *ladder, c cases.Case, f cases.CaseFacts) (*cases.Resolution, error) {
			model, _ := c.Facts["model"].(string)
			if model == "" {
				return nil, nil
			}
			at, err := r.store.ModelAnsweredSince(ctx, model, c.OpenedAt)
			if err != nil || at.IsZero() {
				return nil, err
			}
			var said kernel.Moments
			note := "a call on " + model + " answered at " + said.Say(at, carddigest.ResetLayout(at, time.Now())) + ", so the provider answers again"
			return rungZeroMay(f, cases.Resolution{Action: cases.ActResume, Note: note, Moments: said})
		}, Took: func(_ cases.Case, _ cases.CaseFacts, res cases.Resolution) string { return res.Note }},
		// a card whose pods did not start, or whose sessions the platform
		// ended: a session of any card that started since the stop, with no
		// session the platform ended since, says sessions run again, and the
		// card resumes
		{Name: "sessions_run", Needs: roomNeeds, Fire: func(ctx context.Context, r *ladder, c cases.Case, f cases.CaseFacts) (*cases.Resolution, error) {
			n, err := r.store.SessionsStartedSince(ctx, c.OpenedAt)
			if err != nil || n == 0 {
				return nil, err
			}
			if deaths, err := r.store.PlatformDeaths(ctx, c.OpenedAt); err != nil || len(deaths) > 0 {
				return nil, err
			}
			return rungZeroMay(f, cases.Resolution{Action: cases.ActResume, Note: textutil.Plural(n, "session", "sessions") + " started since the stop and the platform ended none, so sessions run again"})
		}, Took: func(_ cases.Case, _ cases.CaseFacts, res cases.Resolution) string { return res.Note }},
		// a failed dependency outside a plan is filed again once, and a retry
		// that failed in turn goes to the human; one filed again outside the
		// case puts the card back in the wait on what replaced it
		{Name: "retry_dependency", Needs: []string{"dependencies"}, Fire: func(_ context.Context, _ *ladder, c cases.Case, f cases.CaseFacts) (*cases.Resolution, error) {
			if _, ok := cases.RetriedAs(f, c.StateKey); ok {
				return rungZeroMay(f, cases.Resolution{Action: cases.ActRetry, Args: map[string]any{"task_id": c.StateKey}})
			}
			d := caseDep(c, f)
			switch {
			case d == nil:
				return nil, nil
			case planFailedCase(c, f, d) && d.Status != "failed":
				return &cases.Resolution{Action: cases.ActWithdraw, Note: fmt.Sprintf("plan #%d runs again, so the case ended", d.Issue)}, nil
			case planFailedCase(c, f, d) && !d.Retried:
			case f.Plan != "" || d.RetryOf != "" || d.Retried:
				return nil, nil
			}
			return rungZeroMay(f, cases.Resolution{Action: cases.ActRetry, Args: map[string]any{"task_id": d.TaskID}})
		}, Took: func(c cases.Case, f cases.CaseFacts, res cases.Resolution) string {
			if as, ok := cases.RetriedAs(f, c.StateKey); ok {
				return "the failed dependency was filed again as " + as + ", so the card waits for that one"
			}
			if d := caseDep(c, f); planFailedCase(c, f, d) {
				return cmp.Or(res.Note, fmt.Sprintf("plan #%d failed, so the factory started its last step again", d.Issue))
			}
			return fmt.Sprintf("dependency #%d failed, so the factory filed it again", caseDep(c, f).Issue)
		}},
		// inside a plan, the failed dependency's work goes to the plan's planner
		{Name: "impasse", Needs: []string{"dependencies"}, Fire: func(_ context.Context, _ *ladder, c cases.Case, f cases.CaseFacts) (*cases.Resolution, error) {
			d := caseDep(c, f)
			// an ended plan's wait is a choice between the card and the plan
			if f.Plan == "" || d == nil || planFailedCase(c, f, d) || f.Planner && f.Final != "" {
				return nil, nil
			}
			return rungZeroMay(f, cases.Resolution{Action: cases.ActReplan, Args: map[string]any{"task_id": d.TaskID}})
		}, Took: func(c cases.Case, f cases.CaseFacts, _ cases.Resolution) string {
			return fmt.Sprintf("dependency #%d failed, so the factory gave its work to the plan's planner", caseDep(c, f).Issue)
		}},
		// the monitor's issue_open_after_end, which the monitor raises only
		// where Finish closes the issue: rung 0 closes it on the ended card, as
		// the heal closes it
		{Name: "close_ended", Fire: func(_ context.Context, _ *ladder, c cases.Case, f cases.CaseFacts) (*cases.Resolution, error) {
			if c.Facts["flag"] != "issue_open_after_end" || f.Final == "" {
				return nil, nil
			}
			return rungZeroMay(f, cases.Resolution{Action: cases.ActClose})
		}, Took: func(cases.Case, cases.CaseFacts, cases.Resolution) string {
			return "the card ended, so the factory closed its issue"
		}},
		// the monitor's wait_over_bound on a rung that did not answer: the
		// card's steps past their bound end as ExpireSteps ends one, and that
		// ends the case, with no face: the steps' hand-up is the record
		{Name: "expire_step", Fire: func(ctx context.Context, r *ladder, c cases.Case, _ cases.CaseFacts) (*cases.Resolution, error) {
			if c.Facts["flag"] != "wait_over_bound" || c.Facts["wait"] != "rung_answer" {
				return nil, nil
			}
			ended, err := r.expireCardSteps(ctx, c.TaskID)
			if err != nil || len(ended) == 0 {
				return nil, err
			}
			what := "step"
			if len(ended) > 1 {
				what = "steps"
			}
			return &cases.Resolution{Action: cases.ActWithdraw, Note: "ended the overdue " + what + ": " + textutil.AndList(ended)}, nil
		}, Took: func(_ cases.Case, _ cases.CaseFacts, res cases.Resolution) string { return res.Note }},
		// a plan's criteria case whose gate last judged another head than
		// main's: the gate runs once more on main, and the case waits for it
		{Name: "rerun_criteria_gate", Hold: func(ctx context.Context, r *ladder, c cases.Case) (bool, error) {
			return r.rerunCriteriaGate(ctx, c)
		}},
		// a criteria gate that waits for its plan's proofs: the case waits at
		// rung 0 while the prover may still store one, and the gate runs
		// again once none will come
		{Name: "wait_on_proofs", Hold: func(ctx context.Context, r *ladder, c cases.Case) (bool, error) {
			return r.waitOnProofs(ctx, c)
		}},
		// a stop that would ask a human what the chat's open ask about the
		// card or its plan asks already: the card waits on that ask, and goes
		// on with its answer
		{Name: "wait_on_ask", Hold: func(ctx context.Context, r *ladder, c cases.Case) (bool, error) {
			return r.waitOnAsk(ctx, c)
		}},
		// the architect switched the case's rule off for the card's plan: the
		// card waits on the switch, and goes on once it merged
		{Name: "wait_on_switch", Hold: func(ctx context.Context, r *ladder, c cases.Case) (bool, error) {
			return r.waitOnSwitch(ctx, c)
		}},
	}
}

// expireCardSteps ends card taskID's in-progress steps past their due as
// ExpireSteps ends them, handed up with its words, and names each: the
// rung that did not answer and its bound, or the choice it took since,
// after which the card still waits. A step its rung ended meanwhile keeps
// its own end.
func (r *ladder) expireCardSteps(ctx context.Context, taskID string) ([]string, error) {
	expired := []cases.CaseStep{}
	open, err := r.store.OpenCasesOf(ctx, taskID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var ended []string
	for _, c := range open {
		steps, err := r.store.CaseSteps(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		for _, st := range steps {
			if st.Outcome != cases.StepInProgress || st.DueAt == nil || !st.DueAt.Before(now) {
				continue
			}
			took := tookSince(steps, st)
			found := stepExpired(st.Found, st.Rung, took, st.StartedAt, *st.DueAt)
			err := r.store.EndCaseStep(ctx, cases.CaseStep{ID: st.ID, Outcome: cases.StepHandedUp, Found: found, Did: st.Did, Decision: st.Decision, Grounds: st.Grounds, CostEUR: st.CostEUR})
			if errors.Is(err, kernel.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			st.Found = found
			expired = append(expired, st)
			words := fmt.Sprintf("%s did not answer within %s", casekinds.Who(st.Rung), textutil.DurationText(st.DueAt.Sub(st.StartedAt).Round(time.Minute)))
			if took != "" {
				words = expiredWords(st.Rung, took, st.DueAt.Sub(st.StartedAt))
			}
			ended = append(ended, words)
		}
	}
	return ended, r.ClimbExpired(ctx, expired)
}

// rungZeroTakes is res when the action table lets rung 0 take res on facts
// f, else nil.
func rungZeroTakes(f cases.CaseFacts, res cases.Resolution) *cases.Resolution {
	a, ok := cases.ActionByName(res.Action)
	if !ok || a.Refusal(f, 0, res) != "" {
		return nil
	}
	return &res
}

// rowRefused is why the action table refuses rung 0 the answer of a row
// whose own fact holds: the case's reason is gone and the case stands.
type rowRefused string

func (e rowRefused) Error() string { return string(e) }

// rungZeroMay is res when the action table lets rung 0 take res on facts
// f, else its refusal as a rowRefused: for a row whose own fact says the
// case's reason is gone, so a refusal is worth a step.
func rungZeroMay(f cases.CaseFacts, res cases.Resolution) (*cases.Resolution, error) {
	a, ok := cases.ActionByName(res.Action)
	if !ok {
		return nil, nil
	}
	if why := a.Refusal(f, 0, res); why != "" {
		return nil, rowRefused(why)
	}
	return &res, nil
}

// roomNeeds are the readers a session's room is weighed on (sessionRoom).
var roomNeeds = []string{"live session", "config", "floor"}

// runnerCame says checks wait stop c found no runner on its jobs, and one
// took a job since.
func runnerCame(c cases.Case, f cases.CaseFacts) bool {
	return c.Facts["no_runner"] == true && f.Checks == "pending" && !f.NoRunner
}

// tries says row is tried on case c: the kind table names it for c's kind.
func (row resolver) tries(c cases.Case) bool {
	return slices.Contains(cases.KindRow(c.Kind).Rung0, row.Name)
}

// caseDep is the dependency a case of a dependency kind is about, the one
// its state key names, and nil for any other case.
func caseDep(c cases.Case, f cases.CaseFacts) *cases.DepFact {
	if c.Kind != casekinds.CaseDependencyFailed && c.Kind != casekinds.CaseDependencyClosed {
		return nil
	}
	i := slices.IndexFunc(f.Dependencies, func(d cases.DepFact) bool { return d.TaskID == c.StateKey })
	if i < 0 {
		return nil
	}
	return &f.Dependencies[i]
}

// planFailedCase says case c, with its dependency d, is a failed plan's
// case on itself (failedPlan): its dependency is the plan.
func planFailedCase(c cases.Case, f cases.CaseFacts, d *cases.DepFact) bool {
	return c.Kind == casekinds.CaseDependencyFailed && d != nil && d.TaskID == c.TaskID && d.TaskID == f.Plan
}

// OpenTrip is the one function every trip calls. It reads the card's
// facts and opens the stop's case. A live case with the stop's key at the
// human, or with rung 1 at work on it, is the repeat guard: the stop came
// again, a step says so, and the card waits on that case, with no new face
// and no second conversation. On a fresh case rung 0 runs, and the first
// row that fires resolves the case through Act. With none the case climbs
// (climb): to rung 1 when it judges, else to the human. A
// trip that asks again (in.Again) waits on the card's newest live ask,
// climbs it when it has no face yet, and with none opens the stop the card
// asked last as its own case again, which climbs (healedTrip). An attempt
// after the first takes what the attempts before left (retriedTrip). A
// trip that read the key live (in.Live) finishes that case and opens no
// other (tripOpen).
func (r *ladder) OpenTrip(ctx context.Context, in cases.TripInput, at TripAttempt) (cases.TripOutcome, error) {
	t, _, err := r.Task(ctx, in.TaskID)
	if err != nil {
		return cases.TripOutcome{}, err
	}
	if in.Again != "" {
		return r.healedTrip(ctx, t, in, at.ID)
	}
	note, err := r.planDraftNote(ctx, t.ID, in.Kind)
	if err != nil {
		return cases.TripOutcome{}, err
	}
	f, err := r.tripFacts(ctx, t, in.Head, in.Model)
	if err != nil {
		return cases.TripOutcome{}, err
	}
	f.Death = in.Death
	c, ofCard, err := r.tripCase(ctx, t, f, in)
	if err != nil {
		return cases.TripOutcome{}, err
	}
	r.atCaseOf(ctx, &f, t, c)
	if note != "" {
		c.Facts["plan_draft"] = note
	}
	if at.N > 1 {
		if out, ok, err := r.retriedTrip(ctx, t, ofCard, at.ID); ok || err != nil {
			return out, err
		}
	}
	if at.ID != "" {
		c.Facts["trip"] = at.ID
	}
	c, opened, err := r.tripOpen(ctx, c, in.Live)
	if err != nil || c.ID == 0 {
		return cases.TripOutcome{}, err
	}
	if !opened {
		if have, _ := c.Facts["plan_draft"].(string); have != note {
			if err := r.store.SetCaseFact(ctx, c.ID, "plan_draft", note); err != nil {
				return cases.TripOutcome{}, err
			}
			if err := r.refreshDraftInfo(ctx, t.ID, have, note); err != nil {
				return cases.TripOutcome{}, err
			}
		}
	}
	if !opened && c.Status == cases.CaseAtHuman {
		return r.waitsAtHuman(ctx, t, c, "the same stop again: "+c.Problem)
	}
	if !opened {
		if out, ok, err := r.waitsOnRung(ctx, c); ok || err != nil {
			return out, err
		}
	}
	res, found, err := r.rungZero(ctx, t, c, f, ofCard)
	if err != nil || res != nil || found == "" {
		// found "": a row holds the case at rung 0 until the wake it set
		return cases.TripOutcome{CaseID: c.ID, Resolution: res}, err
	}
	return r.Climb(ctx, t, c, f, 0, found)
}

// tripOpen opens case c, or answers the live case on its key and false.
// A trip that read the key live (live) opens none: with the case ended
// since, it answers the zero case.
func (r *ladder) tripOpen(ctx context.Context, c cases.Case, live bool) (cases.Case, bool, error) {
	if !live {
		return r.store.OpenCase(ctx, c)
	}
	open, err := r.store.OpenCasesOf(ctx, c.TaskID)
	if i := slices.IndexFunc(open, func(o cases.Case) bool { return o.Kind == c.Kind && o.StateKey == c.StateKey }); i >= 0 {
		return open[i], false, err
	}
	return cases.Case{}, false, err
}

// waitsOnRung is the trip that finds case c open with rung 1 or rung 2 at
// work on it: a step of rung 0 says the same stop came again, and the case
// stays with that rung, which starts no second conversation.
func (r *ladder) waitsOnRung(ctx context.Context, c cases.Case) (cases.TripOutcome, bool, error) {
	rung, err := r.rungWorks(ctx, c)
	if err != nil || rung == 0 {
		return cases.TripOutcome{}, false, err
	}
	if err := r.tripStep(ctx, c.ID, "the same stop again: "+c.Problem); err != nil {
		return cases.TripOutcome{}, false, err
	}
	return cases.TripOutcome{CaseID: c.ID, Rung: rung}, true, nil
}

// Climb is the one way a case goes from rung from to the next: from rung 0,
// after rung 0 found found and handed the case up, to rung 1, which works
// on it in the background, unless a human alone decides it, the project's
// rungs do not judge at its autonomy, the case is one rung 1 may not
// answer, no check-in model is set, or rung 1 judged the stop before (a
// moment's own human answer is its step); from rung 1, or after any of
// those, to rung 2, the factory agent's wake turn, at every autonomy
// level, unless the case is the human's alone, the judgment budget is
// spent or unreadable or rung 2 worked the case already; from rung 2, or
// after any of those, to the human, with the recommendation the rung
// before made, and a case no rung judged with the agent's view saying why.
// An update card's case reaches the human only as the merge approval of a
// project that keeps it (humanMerges): closeUpdate ends any other.
// The card keeps its status while a rung works: only the face moves it. A
// case at the human climbs nowhere, but rung 2's hand-up on it faces it
// again, unless no rung judged it, and its face stands.
func (r *ladder) Climb(ctx context.Context, t kernel.Task, c cases.Case, f cases.CaseFacts, from int, found string) (cases.TripOutcome, error) {
	if c.Kind == casekinds.CaseWakeReply {
		// the reply text stands in the human's thread already: a read that
		// did not answer leaves it there
		return cases.TripOutcome{CaseID: c.ID, Rung: 2}, r.store.WithdrawCase(ctx, c.ID, "no reader answered")
	}
	var unjudged *HandUp
	if from == 0 {
		if err := r.tripStep(ctx, c.ID, found); err != nil {
			return cases.TripOutcome{}, err
		}
		if c.Kind == casekinds.CaseArchitecture {
			if started, err := r.startArchitect(ctx, t, c); err != nil || started {
				return cases.TripOutcome{CaseID: c.ID, Rung: 1}, r.cardHeld(ctx, c, err)
			}
		}
		if r.rungOneJudges(t, c, f) {
			var err error
			if unjudged, err = r.spentJudgment(ctx, t, c); err != nil {
				return cases.TripOutcome{}, err
			}
			if unjudged == nil {
				limit := r.cfg.Policy().EscalationOf(t.Repository).Rung1Runs
				started, atLimit, err := r.startRung1(ctx, t, c, limit)
				if err != nil {
					return cases.TripOutcome{CaseID: c.ID}, r.cardHeld(ctx, c, err)
				}
				if started {
					return cases.TripOutcome{CaseID: c.ID, Rung: 1}, nil
				}
				if atLimit {
					if unjudged, err = r.CountReached(ctx, c, limit); err != nil {
						return cases.TripOutcome{}, err
					}
				} else if rung, err := r.rungWorks(ctx, c); err != nil || rung == 1 {
					return cases.TripOutcome{CaseID: c.ID, Rung: 1}, err
				}
			}
		}
		if cases.KindRow(c.Kind).NoRung1 == cases.CheckinJudged {
			if err := r.momentStep(ctx, c); err != nil {
				return cases.TripOutcome{}, err
			}
		}
	}
	live, err := r.store.CaseByID(ctx, c.ID)
	if err != nil {
		return cases.TripOutcome{}, err
	}
	again := live.Status == cases.CaseAtHuman && from == 2
	if live.Status != cases.CaseOpen && !again {
		return cases.TripOutcome{CaseID: c.ID, Comment: live.CommentID, Rung: 3}, nil
	}
	if res, err := r.causeGone(ctx, live); err != nil || res != nil {
		return cases.TripOutcome{CaseID: c.ID, Resolution: res}, err
	}
	if from < 2 && (unjudged == nil || unjudged.Mark != markJudgmentSpent && unjudged.Mark != markCapRefused) {
		started, spent, err := r.startRung2(ctx, t, live, &f)
		if err != nil || started {
			return cases.TripOutcome{CaseID: c.ID, Rung: 2}, r.cardHeld(ctx, live, err)
		}
		unjudged = cmp.Or(spent, unjudged)
	}
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return cases.TripOutcome{}, err
	}
	reason, choices := cases.FaceOf(live)
	up := HandedUpBy(steps, from, found)
	if unjudged == nil {
		if unjudged, up, err = r.refusedUp(ctx, live, steps, up); err != nil {
			return cases.TripOutcome{}, err
		}
	}
	if again && unjudged != nil {
		return cases.TripOutcome{CaseID: c.ID, Comment: live.CommentID, Rung: 3}, nil
	}
	if !again && (t.Source == kernel.SourceBump && !r.humanMerges(t, live) || t.Source == kernel.SourcePart && live.Kind == casekinds.CaseMonitorFlag) {
		return r.closeUpdate(ctx, t, live, f, unjudged != nil && unjudged.Mark != "")
	}
	switch {
	case unjudged != nil && unjudged.Mark == "" && up != nil:
		// a rung judged the case: the face is its own, with a line for the rung that is missing
		up.Note = unjudged.Note
	case unjudged != nil:
		if up != nil {
			unjudged.Action, unjudged.Grounds, unjudged.ActionRung = up.Action, up.Grounds, up.ActionRung
		}
		up = unjudged
	}
	out, err := r.Face(ctx, t, live, cases.Stop{Reason: reason, Again: askedAgainOf(live)}, tripNext(live), choices, up)
	if err == nil && out.Comment != 0 && runHears(t, live) && !caseBesideRun(live, t) {
		// the trip may have returned without a comment (rung 1 held it):
		// the run learns this face's. A run that has the comment ignores it.
		// off the caller's path: the bounded retries may take long
		r.rungs.Add(1)
		go func() {
			defer r.rungs.Done()
			r.signalFaced(metrics.Detached(ctx), t.ID, live, out.Comment)
		}()
	}
	return out, err
}

// cardHeld is the climb of case c that StartCardRung refused because a
// rung works on another case of its card (err): the card gets one judgment
// at a time. A monitor's flag rides on that case and ends, since its judge
// reads the flag on the card's digest; any other case waits at rung 0, a
// step saying on what, and climbs again at its wake once that rung's step
// has ended. A case at the human stays as it is: the retake pass gives it
// to rung 2 again. Any other err is answered as it is.
func (r *ladder) cardHeld(ctx context.Context, c cases.Case, err error) error {
	var held ErrCardRungHeld
	if !errors.As(err, &held) {
		return err
	}
	if c.Status != cases.CaseOpen {
		return nil
	}
	on := fmt.Sprintf("case %d, which rung %d judges", held.Step.CaseID, held.Step.Rung)
	if c.Kind == casekinds.CaseMonitorFlag {
		return CaseEnded(r.store.WithdrawCase(ctx, c.ID, "the flag rides on "+on+": its judge reads the flag on the card's digest"))
	}
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return err
	}
	found := "waits on " + on + ": the card gets one judgment at a time"
	if !slices.ContainsFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 0 && s.Found == found }) {
		if _, err := r.store.AppendCaseStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 0, Actor: kernel.FactoryDecider, Found: found, Outcome: cases.StepHandedUp}); err != nil {
			return err
		}
	}
	until := time.Now().Add(askRecheck)
	return CaseEnded(r.store.SetCaseWake(ctx, c.ID, 0, nil, &until))
}

// spentJudgment is the hand-up of a case that goes to the human with no
// rung 1 conversation because the judgment budget is spent: the one money
// case is filed, the case says so, and a step of rung 0 says why. Nil when
// rung 1 may take the case: money is left, or rung 1 judged it already.
func (r *ladder) spentJudgment(ctx context.Context, t kernel.Task, c cases.Case) (*HandUp, error) {
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil || slices.ContainsFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 1 }) {
		return nil, err
	}
	if _, _, ok := r.cfg.Policy().ProjectOf(t.Repository); !ok {
		return r.unreadJudgment(ctx, t, c, steps)
	}
	return r.judgmentSpent(ctx, t, c, r.callModel(t, policy.PurposeCheckin))
}

// unreadJudgment is the hand-up of case c of card t, whose repository names
// no project, so no judgment budget can be read and no rung judges it.
func (r *ladder) unreadJudgment(ctx context.Context, t kernel.Task, c cases.Case, steps []cases.CaseStep) (*HandUp, error) {
	found := r.scrub(fmt.Sprintf("%s: repository %s names no project, so its judgment budget cannot be read", markJudgmentUnread, t.Repository))
	seen := r.scrub(fmt.Sprintf("The factory agent did not judge it: %s names no project, so the factory cannot read its judgment budget.", t.Repository))
	return r.notJudged(ctx, c, steps, markJudgmentUnread, found, seen)
}

// notJudged is the hand-up of case c, which no rung judged, with mark,
// which says why: a step of rung 0 found found, and the agent's view on
// the face says seen.
func (r *ladder) notJudged(ctx context.Context, c cases.Case, steps []cases.CaseStep, mark, found, seen string) (*HandUp, error) {
	return &HandUp{Found: seen, Mark: mark}, r.stepOnce(ctx, c, steps, mark, found)
}

// refusedUp is the hand-up of case c, whose rung steps are among steps,
// after the model provider refused a rung's calls: a rung asked again that
// worked the case is no refused rung (JudgeAgain); with every rung 1 and
// rung 2 step refused, no rung judged it and the case is marked (unjudged);
// with a rung that judged beside a refused one, the face is the judging
// rung's work with a line for the refused rung. up, the hand-up the steps
// make, stays with no refused step or none that judged.
func (r *ladder) refusedUp(ctx context.Context, c cases.Case, steps []cases.CaseStep, up *HandUp) (unjudged, face *HandUp, err error) {
	var refused []cases.CaseStep
	kept := slices.DeleteFunc(slices.Clone(steps), func(s cases.CaseStep) bool {
		if (s.Rung == 1 || s.Rung == 2) && strings.HasPrefix(s.Found, markProviderRefused) {
			refused = append(refused, s)
			return true
		}
		return false
	})
	refused = slices.DeleteFunc(refused, func(s cases.CaseStep) bool {
		return slices.ContainsFunc(kept, func(k cases.CaseStep) bool { return k.Rung == s.Rung })
	})
	switch {
	case len(refused) == 0:
		return nil, up, nil
	case !slices.ContainsFunc(kept, func(s cases.CaseStep) bool { return s.Rung == 1 || s.Rung == 2 }):
		last := refused[len(refused)-1]
		// the provider's own words stay in the steps, which the card's life shows
		seen := rungName(last.Rung) + " did not judge it: the model provider refused. The provider's words are in the card's life."
		unjudged, err = r.notJudged(ctx, c, steps, markProviderRefused, last.Found, seen)
		return unjudged, up, err
	case !slices.ContainsFunc(kept, func(s cases.CaseStep) bool {
		return (s.Rung == 1 || s.Rung == 2) && s.Outcome == cases.StepHandedUp && !strings.Contains(s.Found, expiredMark)
	}):
		return nil, up, nil
	}
	face = HandedUpBy(kept, 0, "")
	face.Note = rungName(refused[len(refused)-1].Rung) + " did not judge it: the model provider refused."
	return nil, face, nil
}

// rungName is how a face names the rung that works a case below the human.
func rungName(rung int) string {
	if rung == 2 {
		return "The factory agent"
	}
	return "The check-in"
}

// noJudgmentLine is the face's line for a case a rung judged but the rung
// above could not, for want of money.
const noJudgmentLine = "The factory agent did not judge it: the judgment budget is spent."

// judgmentSpent is spentJudgment's path in full, for the rung whose calls run
// on model: nil when the chat task holds the money one call needs. A case no
// rung judged is marked; one a rung judged is not, and the hand-up carries
// noJudgmentLine instead.
func (r *ladder) judgmentSpent(ctx context.Context, t kernel.Task, c cases.Case, model string) (*HandUp, error) {
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	chat, err := r.JudgmentTask(ctx, t)
	if err != nil {
		return nil, err
	}
	var need attemptNeed
	if r.cfg.Prices != nil {
		if need, err = r.needOf(ctx, r.cfg.Policy(), t, model, false); err != nil {
			return nil, err
		}
	}
	left := chat.BudgetEUR - chat.EnforcedSpent()
	if left > 0 && left >= need.eur {
		return r.capRefusesJudgment(ctx, c, steps, chat, model)
	}
	r.FileJudgmentCard(ctx, t, chat)
	if slices.ContainsFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 1 && s.Outcome == cases.StepHandedUp && s.Decision != "" }) {
		stepFound := fmt.Sprintf("%s The chat task %s has %s of %s EUR left.", noJudgmentLine, chat.ID, textutil.EUR(left), textutil.EUR(chat.BudgetEUR))
		return &HandUp{Note: noJudgmentLine}, r.stepOnce(ctx, c, steps, noJudgmentLine, stepFound)
	}
	found := fmt.Sprintf("%s: the chat task %s has %s of %s EUR left", markJudgmentSpent, chat.ID, textutil.EUR(left), textutil.EUR(chat.BudgetEUR))
	seen := fmt.Sprintf("%s The project's judgment budget has %s of %s EUR left this month.", noJudgmentLine, textutil.EUR(left), textutil.EUR(chat.BudgetEUR))
	return r.notJudged(ctx, c, steps, markJudgmentSpent, found, seen)
}

// capRefusesJudgment is the hand-up of case c when a cap refuses the
// cheapest call a rung would make on model for chat task chat, as the
// gateway holds the call: against the day's, the month's and the
// project's month headroom. A case no rung judged is marked; one rung 1
// judged carries the line instead. Nil when the caps leave the call room,
// or no price or headroom is read: the rung then runs, and its own call
// meets the caps at the gateway.
func (r *ladder) capRefusesJudgment(ctx context.Context, c cases.Case, steps []cases.CaseStep, chat kernel.Task, model string) (*HandUp, error) {
	if r.cfg.Prices == nil {
		return nil, nil
	}
	n, err := r.needOf(ctx, r.cfg.Policy(), chat, model, false)
	if err != nil || n.unread != "" {
		return nil, err
	}
	_, free, err := r.store.Free(ctx, n.req, time.Now())
	if err != nil {
		log.Printf("case %d: the caps of the rungs' call on %s: %s", c.ID, chat.ID, r.scrub(err.Error()))
		return nil, nil
	}
	_, err = policy.FitResource(free, policy.HoldRequest{TaskID: chat.ID, Kind: policy.KindModel, Ref: n.req.Ref, Project: n.req.Project, EUR: n.eur})
	var refused *policy.Refusal
	if !errors.As(err, &refused) {
		return nil, err
	}
	o, capped := money.CapOpenings[refused.Decision]
	if !capped {
		return nil, nil
	}
	line := "The factory agent did not judge it: the " + o.Name + " refuses its model calls too."
	if slices.ContainsFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 1 && s.Outcome == cases.StepHandedUp && s.Decision != "" }) {
		return &HandUp{Note: line}, r.stepOnce(ctx, c, steps, line, line+" "+r.scrub(refused.Reason))
	}
	return r.notJudged(ctx, c, steps, markCapRefused, markCapRefused+": "+r.scrub(refused.Reason), line)
}

// stepOnce appends found as a step of rung 0 on case c unless one of steps
// begins with prefix already: a retried trip adds none.
func (r *ladder) stepOnce(ctx context.Context, c cases.Case, steps []cases.CaseStep, prefix, found string) error {
	if slices.ContainsFunc(steps, func(s cases.CaseStep) bool {
		return s.Rung == 0 && (strings.HasPrefix(s.Found, prefix) || strings.HasPrefix(s.Found, markJudgmentSpent) || strings.HasPrefix(s.Found, noJudgmentLine))
	}) {
		return nil
	}
	_, err := r.store.AppendCaseStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 0, Actor: kernel.FactoryDecider, Found: found, Outcome: cases.StepHandedUp})
	return err
}

// FileJudgmentCard files the judgment budget's money card. A failure does
// not hold the case from its human: the chat's stop at this budget is
// recorded, which the card loop files from on its own.
func (r *ladder) FileJudgmentCard(ctx context.Context, t kernel.Task, chat kernel.Task) {
	if r.ChatBudget == nil {
		return
	}
	p, ok, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err == nil && !ok {
		err = fmt.Errorf("project of %s: %w", t.Repository, kernel.ErrNotFound)
	}
	if err == nil {
		if err = r.ChatBudget.File(ctx, p, chat); err == nil {
			return
		}
	}
	log.Printf("task %s: the judgment budget's card: %s", t.ID, r.scrub(err.Error()))
	stops, serr := r.store.TaskEventsOfKind(ctx, chat.ID, kernel.EventChatBudgetSpent, 1)
	if serr == nil && len(stops) > 0 {
		if at, _ := stops[0].Detail["budget_eur"].(float64); at >= chat.BudgetEUR {
			return
		}
	}
	now := time.Now()
	spent7, err := r.store.TaskSpendSince(ctx, chat.ID, now.Add(-7*24*time.Hour))
	if err != nil {
		log.Printf("task %s: read the chat spend: %s", t.ID, r.scrub(err.Error()))
	}
	if _, err := r.store.Record(ctx, kernel.Event{Repository: t.Repository, TaskID: chat.ID, Kind: kernel.EventChatBudgetSpent, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
		Detail: map[string]any{"budget_eur": chat.BudgetEUR, "spent_eur": chat.EnforcedSpent(), "suggest_eur": SuggestFund(spent7, now)}}); err != nil {
		log.Printf("task %s: record the judgment budget's stop: %s", t.ID, r.scrub(err.Error()))
	}
}

// CountReached is the hand-up of a case rung 1 may not take because its
// card has had the per-card count of rung 1 runs.
func (r *ladder) CountReached(ctx context.Context, c cases.Case, limit int) (*HandUp, error) {
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	found := fmt.Sprintf("rung 1 reached its per-card count of %d on this card", limit)
	seen := fmt.Sprintf("The check-in did not look at this ask: it already ran %d times on this card, the most it may.", limit)
	return &HandUp{Found: seen, Mark: found}, r.stepOnce(ctx, c, steps, found, found)
}

// FacedTries and facedBackoff bound the retries of a case_faced signal.
const FacedTries = 4

var FacedBackoff = time.Second

// signalFaced tells card taskID's run the comment of case c's face: a
// failed send is tried again, with a doubling pause, up to facedTries times
// or until ctx ends, and one that delivers ends the signal's pending row,
// which the heal pass sends again until one does.
func (r *ladder) signalFaced(ctx context.Context, taskID string, c cases.Case, comment int64) {
	sig := facedSignal(c, comment)
	pause := FacedBackoff
	for try := 1; ; try++ {
		err := r.cfg.Workflows.Signal(ctx, taskID, stepnames.SignalCaseFaced, sig)
		if err == nil {
			r.settleSignal(ctx, c.ID, stepnames.SignalCaseFaced)
			return
		}
		log.Printf("task %s: signal %s of case %d (try %d): %s", taskID, stepnames.SignalCaseFaced, c.ID, try, r.scrub(err.Error()))
		if try == FacedTries {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		pause *= 2
	}
}

// WaitRungs waits until the rung work running in the background has ended:
// the rung 1 conversations, the architect's, and the faced signals.
func (r *ladder) WaitRungs() { r.rungs.Wait() }

// rungTwoFlags are the monitor flags that skip rung 1 and go to rung 2:
// one about the board, not one card's work, and one a model judged
// already, the review model's judgment of a plan's proof.
var rungTwoFlags = []string{"queued_over_bound", "proof_cannot_pass"}

// rungTwoFlag says case c is a monitor flag of rungTwoFlags.
func rungTwoFlag(c cases.Case) bool {
	flag, _ := c.Facts["flag"].(string)
	return c.Kind == casekinds.CaseMonitorFlag && slices.Contains(rungTwoFlags, flag)
}

// rungTwoTakes reports whether rung 2 takes case c: at every autonomy
// level, where below autonomous its answer is a proposal the human
// confirms (Proposes), every kind the kind table gives rung 2 a part in, but
// a plan's question none of whose choices stays inside what was asked. A
// case only a human decides is taken for its analysis alone.
func rungTwoTakes(c cases.Case) bool {
	return cases.KindRow(c.Kind).Rung2 != cases.Rung2Nothing && !cardfaces.NoneInside(c)
}

// startRung2 hands case c to rung 2 as a step in progress due after the
// rung's bound, the case's wake on rung 2 (StartRungStep), and a
// case_climbed row the Waker wakes the factory agent on, which names the
// actions rung 2 has on offer on facts f, read here when f is nil
// (WakeAgain weighs them). It starts nothing,
// started false, for a case rung 2 does not take or one it worked already
// (rungTwoWorked), nor one whose card's other case a rung works on
// (ErrCardRungHeld); a judgment budget that is spent, or unreadable on a
// repository that names no project, starts nothing either and answers the
// case's unjudged hand-up (spent).
func (r *ladder) startRung2(ctx context.Context, t kernel.Task, c cases.Case, f *cases.CaseFacts) (started bool, spent *HandUp, err error) {
	if !rungTwoTakes(c) {
		return false, nil, nil
	}
	lock, _ := r.caseLocks.LoadOrStore(c.ID, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return false, nil, err
	}
	if worked, err := r.rungTwoWorked(ctx, steps); err != nil || worked {
		return false, nil, err
	}
	if _, _, ok := r.cfg.Policy().ProjectOf(t.Repository); !ok {
		spent, err = r.unreadJudgment(ctx, t, c, steps)
		return false, spent, err
	}
	if spent, err = r.judgmentSpent(ctx, t, c, policy.Big); err != nil || spent != nil {
		return false, spent, err
	}
	if f == nil {
		read, err := r.FactsAtCase(ctx, t, c)
		if err != nil {
			return false, nil, err
		}
		f = &read
	}
	due := time.Now().Add(r.cfg.Policy().WaitsOf(t.Repository).RungAnswer)
	if _, _, err := r.store.StartCardRung(ctx, t.ID, 0, cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress, DueAt: &due}); err != nil {
		return false, nil, err
	}
	r.recordClimb(ctx, t, c, *f)
	return true, nil, nil
}

// recordClimb writes the case_climbed row that hands case c of card t to
// rung 2's wake, naming the actions rung 2 has on offer on facts f; a
// case its ask's choices answer names none, as no action decides it.
func (r *ladder) recordClimb(ctx context.Context, t kernel.Task, c cases.Case, f cases.CaseFacts) {
	row := map[string]any{"case_id": c.ID, "rung": 2, "kind": string(c.Kind), "problem": textutil.Truncate(r.scrub(c.Problem), 300)}
	if !answersByChoices(c) {
		row["offers"] = kernel.NonNil(rungTwoOffers(c, f))
	}
	r.timeline.RecordRow(ctx, t.ID, kernel.EventCaseClimbed, kernel.FactoryDecider, kernel.ViaFactoryd, row)
}

// rungTwoWorked says rung 2 worked the case of steps already: it holds a
// step of rung 2 that did not choose to wait (waitStep), unless every such step is the model provider's refusal
// and a call on big answered since the newest one, which gives the case to
// rung 2 again.
func (r *ladder) rungTwoWorked(ctx context.Context, steps []cases.CaseStep) (bool, error) {
	refused, ok := refusedRungTwo(steps)
	if !ok {
		return slices.ContainsFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 2 && !waitStep(s) }), nil
	}
	since := refused.StartedAt
	if refused.EndedAt != nil {
		since = *refused.EndedAt
	}
	at, err := r.store.ModelAnsweredSince(ctx, policy.Big, since)
	return at.IsZero(), err
}

// refusedRungTwo is the newest step of rung 2 among steps when every step
// of rung 2 is the model provider's refusal: a refused step is no judgment,
// however many there are. False with none, or with one that judged.
func refusedRungTwo(steps []cases.CaseStep) (cases.CaseStep, bool) {
	two := slices.DeleteFunc(slices.Clone(steps), func(s cases.CaseStep) bool { return s.Rung != 2 || waitStep(s) })
	if len(two) == 0 || slices.ContainsFunc(two, func(s cases.CaseStep) bool { return !strings.HasPrefix(s.Found, markProviderRefused) }) {
		return cases.CaseStep{}, false
	}
	return two[len(two)-1], true
}

// rungTwoMissed says rung 2 did not judge the case of steps for a cause
// they name: every step of rung 2 is the model provider's refusal, or it
// has none and a step of rung 0 says no rung could judge the case
// (notJudgedMarks) or the factory agent could not, for want of money or
// under a cap.
func rungTwoMissed(steps []cases.CaseStep) bool {
	if _, ok := refusedRungTwo(steps); ok {
		return true
	}
	return !slices.ContainsFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 2 && !waitStep(s) }) && slices.ContainsFunc(steps, func(s cases.CaseStep) bool {
		return s.Rung == 0 && (climbed([]cases.CaseStep{s}) || strings.HasPrefix(s.Found, rungName(2)+" did not judge it: "))
	})
}

// JudgeAgain gives case c, at the human because rung 2 did not judge it
// (rungTwoMissed), to rung 2 again through startRung2, which weighs
// whether the cause is gone: a call on big answered since the provider
// refused rung 2's newest step, or the judgment budget and the caps leave
// its call room. A cause that stands writes nothing; a budget or a cap that
// keeps a due ask off leaves its steps as they are. The case stays at the human while rung 2
// works it: rung 2's answer ends it through Act, its hand-up faces the human
// again (Climb). A card that cannot wait for a human is the heal pass's.
func (r *ladder) JudgeAgain(ctx context.Context, c cases.Case) error {
	if !rungTwoTakes(c) {
		return nil
	}
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil || !rungTwoMissed(steps) {
		return err
	}
	if c, err = r.store.CaseByID(ctx, c.ID); err != nil || c.Status != cases.CaseAtHuman {
		return CaseEnded(err)
	}
	t, _, err := r.Task(ctx, c.TaskID)
	if err != nil {
		return err
	}
	if !slices.Contains(OpenStatuses, t.Status) && !OutlivesCard(c, t) {
		return nil
	}
	_, _, err = r.startRung2(ctx, t, c, nil)
	return CaseEnded(r.cardHeld(ctx, c, err))
}

// rungOneJudges reports whether rung 1 takes the case c, on facts f.
func (r *ladder) rungOneJudges(t kernel.Task, c cases.Case, f cases.CaseFacts) bool {
	if human, _ := humanOnly(c, f); human || cases.KindRow(c.Kind).NoRung1 != "" || rungTwoFlag(c) {
		return false
	}
	return r.cfg.Policy().EscalationOf(t.Repository).Judges(f.Autonomy) && r.Checkin != nil && r.callModel(t, policy.PurposeCheckin) != ""
}

// momentStep records a moment's own human answer on case c as rung 1's
// step handed up, once: the check-in already judged the stop.
func (r *ladder) momentStep(ctx context.Context, c cases.Case) error {
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil || slices.ContainsFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 1 }) {
		return err
	}
	reason, _ := c.Facts["reason"].(string)
	_, err = r.store.AppendCaseStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 1, Actor: kernel.CheckinDecider, Outcome: cases.StepHandedUp,
		Decision: cases.RungHandUp, Grounds: textutil.Truncate(r.scrub(reason), 1200)})
	return err
}

// HandUp is what the rung before the human made of the case: the action it
// recommends with its grounds, and what it found.
type HandUp struct {
	Action, Grounds, Found string
	// Rung is the rung that handed the case up, ActionRung the rung whose
	// recommendation Action is, and Actor who took that rung's step
	Rung, ActionRung int
	Actor            string
	// Before is what the rung below an expired one found, for the face to
	// carry beside the expiry
	Before string
	// Note is a line the face adds, for a rung that could not judge the case
	Note string
	// Mark, when set, says why no rung judged the case: the agent's view
	// names what the factory found
	Mark string
	// Reason is the reason rung 2's hand-up named at full auto
	// (HandUpReasons), "" for none
	Reason string
	// Preselected is the action rung 2 proposed, with its arguments and
	// fund: the face offers it preselected
	Preselected *cases.CaseAction
}

// recommendation is the face's recommendation line for hand-up up, masked
// and fenced as agent text: "" when the rung recommended no action or gave
// no grounds. recommendedBy names its writer.
func (r *ladder) recommendation(t kernel.Task, up *HandUp) string {
	return up.recommendation(func(s string) string { return r.untrusted(t, s) }, r.scrub)
}

// recommendation is up's recommendation line: its grounds, scrubbed and
// fenced, "" when the rung recommended no action or gave no grounds. The
// face names the action by its answer's label.
func (up *HandUp) recommendation(fence, scrub func(string) string) string {
	if up.Action == "" || strings.TrimSpace(up.Grounds) == "" {
		return ""
	}
	return fence(scrub(up.Grounds))
}

// recommendedBy is who wrote the recommendation of hand-up up.
func recommendedBy(up *HandUp) string {
	if up.ActionRung == 2 {
		return "the factory agent"
	}
	return "the check-in"
}

// HandedUpBy is the hand-up of the rungs from rung from up (from rung 1 for
// a case that climbs from rung 0 after rung 1 judged it already): the
// newest step of one that ended handed up, with found as it climbed; nil for
// a case no rung above 0 handed up.
func HandedUpBy(steps []cases.CaseStep, from int, found string) *HandUp {
	up := &HandUp{Found: found, Rung: from}
	// a moment's own hand-up answers the case: the first checkin step that
	// stored the hand-up is the hand-up — its grounds the found, no action of
	// its own — outranking the action rows around it
	for k := 0; k < len(steps); k++ {
		s := &steps[k]
		if s.Outcome != cases.StepHandedUp || s.Rung < max(from, 1) || s.Rung >= 3 || s.Decision != cases.RungHandUp {
			continue
		}
		up.Rung = s.Rung
		up.Found = cmp.Or(s.Found, s.Grounds)
		return up
	}
	var first *cases.CaseStep
	for k := len(steps) - 1; k >= 0; k-- {
		s := &steps[k]
		if s.Outcome != cases.StepHandedUp || s.Rung < max(from, 1) || s.Rung >= 3 {
			continue
		}
		first = s
		break
	}
	if first == nil {
		if from == 0 {
			return nil
		}
		return up
	}
	up.Rung, up.Actor, up.Reason = first.Rung, first.Actor, first.Reason
	if from == 0 {
		// rung 0 climbs after a rung judged the case already: what that
		// rung found is the face's, not rung 0's
		up.Found = first.Found
	}
	if first.Decision == cases.RungHandUp {
		// a moment's own human answer: its reason is what it found
		up.Found = cmp.Or(first.Found, first.Grounds)
		return up
	}
	// a rung that gave no recommendation (one that did not answer) leaves the
	// newest one the rungs below it made, and what it found
	if unanswered(first.Found) || strings.Contains(first.Found, expiredMark) {
		for k := len(steps) - 1; k >= 0; k-- {
			s := steps[k]
			if s.Outcome != cases.StepHandedUp || s.Rung != 1 {
				continue
			}
			if s.Decision == cases.RungHandUp {
				up.Before = cmp.Or(s.Found, s.Grounds)
			} else {
				up.Before = s.Found
			}
			if up.Before != "" {
				break
			}
		}
	}
	for k := len(steps) - 1; k >= 0; k-- {
		s := steps[k]
		if s.Outcome == cases.StepHandedUp && s.Rung >= 1 && s.Rung < 3 && s.Decision != cases.RungHandUp && s.Decision != "" {
			up.Action, up.Grounds, up.ActionRung = s.Decision, s.Grounds, s.Rung
			if i := slices.IndexFunc(s.Did, func(a cases.CaseAction) bool { return a.Result == resultProposed || a.Result == resultRecommended }); i >= 0 {
				up.Preselected = &s.Did[i]
			}
			break
		}
	}
	return up
}

// rungTwoUnanswered opens the Found of rung 2's step when the factory
// agent's turn ended with the case unanswered; why it ended follows.
const rungTwoUnanswered = "The factory agent did not answer: "

// RungTwoStopped is the Found of rung 2's step when the factory agent's
// turn stopped on its refused actions with the case unanswered.
const RungTwoStopped = rungTwoUnanswered + "the factory refused every action it tried."

// RungTwoUnanswered is the Found of rung 2's step when the factory agent's
// turn ended for why with the case unanswered.
func RungTwoUnanswered(why string) string { return rungTwoUnanswered + why }

// unanswered says found is a rung 2 step's Found of a turn that ended with
// its case unanswered.
func unanswered(found string) bool { return strings.HasPrefix(found, rungTwoUnanswered) }

// CaseTurnLine is the line a wake of the factory agent on a case states
// its turn's time with, limits.case_turn_time.
func CaseTurnLine(turn time.Duration) string {
	return "This turn has " + textutil.DurationText(turn) + "; past it, its last call may only end the case."
}

// foundLine is what the rung before the human found, as the face reads it:
// an expired step and a stopped turn say that the rung did not answer, no
// finding.
func foundLine(up *HandUp) string {
	if up.Rung == 2 && unanswered(up.Found) {
		return up.Found
	}
	if _, bound, ok := strings.Cut(up.Found, expiredMark); ok && up.Rung == 2 {
		return "The factory agent did not answer within " + bound + "."
	}
	if waits := stillWaits(up.Found); waits != "" && up.Rung == 2 {
		return "The factory agent " + waits
	}
	switch {
	case up.Mark != "":
		return up.Found
	case up.Rung == 2:
		return "The factory agent found:\n\n" + cardfaces.Quoted(up.Found)
	case up.Actor == kernel.ArchitectDecider:
		return "The architect found:\n\n" + cardfaces.Quoted(up.Found)
	}
	return "The check-in found:\n\n" + cardfaces.Quoted(up.Found)
}

// tookAndWaits is what expiredWords writes for a rung whose choice kept the
// card waiting.
var tookAndWaits = regexp.MustCompile(`rung \d took (\S+) and the card still waits after (\S+)$`)

// stillWaits says, of a step that found found, that its rung took a choice
// and the card still waits, the choice by its label; "" for any other step.
func stillWaits(found string) string {
	m := tookAndWaits.FindStringSubmatch(found)
	if m == nil {
		return ""
	}
	return "took “" + cmp.Or(cases.LabelOf(m[1]), strings.ReplaceAll(m[1], "_", " ")) + "”, and the card still waits after " + m[2] + "."
}

// StepWords is case step s as the card's life names it: who took it and
// what came of it, and the words it found, which are its writer's; an
// expired step says its decider did not answer.
func StepWords(s cases.CaseStep) (lead, found string) {
	if unanswered(s.Found) {
		return s.Found, ""
	}
	who := cmp.Or(deciderLead(s.Actor), "A human")
	if _, bound, ok := strings.Cut(s.Found, expiredMark); ok {
		return who + " did not answer within " + bound + ".", ""
	}
	if waits := stillWaits(s.Found); waits != "" {
		return who + " " + waits, ""
	}
	next := []string{"the check-in", "the factory agent", "a human"}[min(max(s.Rung, 0), 2)]
	did := map[string]string{cases.StepInProgress: "is weighing it", cases.StepResolved: "answered it", cases.StepHandedUp: "passed it to " + next,
		cases.StepWithdrawn: "stopped when the ask was withdrawn"}[s.Outcome]
	lead = who + " " + cmp.Or(did, "took a step")
	if s.Found = strings.TrimSpace(s.Found); s.Found != "" {
		return lead + ", and found: ", s.Found
	}
	return lead + ".", ""
}

// beforeLine is what rung 1 found under rung 2's expiry: its finding, or that
// it too did not answer.
func beforeLine(found string) string {
	if _, bound, ok := strings.Cut(found, expiredMark); ok {
		return "The check-in did not answer within " + bound + "."
	}
	return "The check-in found:\n\n" + cardfaces.Quoted(found)
}

// errNoWait refuses a face of a card in status, which cannot wait for a
// human.
type errNoWait struct{ status string }

func (e errNoWait) Error() string {
	return "the card is " + e.status + ", so no run waits on a human's answer"
}

// Face is the human's Face of case c: the question asked (askHuman), the
// case at the human through the door (ToHuman) and its next move the
// human's. The door is asked first, on the case as it stands now, so a case
// it refuses gets no comment. A card that cannot wait for a human gets no
// Face, and the case ends. s is the stop the face asks: its reason, and
// Again for a case that asks its card's question again with no face of its
// own (askedAgainOf).
func (r *ladder) Face(ctx context.Context, t kernel.Task, c cases.Case, s cases.Stop, next string, choices []string, up *HandUp) (cases.TripOutcome, error) {
	live, err := r.store.CaseByID(ctx, c.ID)
	if err != nil {
		return cases.TripOutcome{}, err
	}
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return cases.TripOutcome{}, err
	}
	if err := doorRefusal(live, climbed(steps)); err != nil {
		return cases.TripOutcome{}, err
	}
	comment, err := r.AskHuman(ctx, t, c, s.Reason, s.Again, next, choices, up)
	if no := (errNoWait{}); errors.As(err, &no) {
		return cases.TripOutcome{CaseID: c.ID, Rung: 3}, CaseEnded(r.store.WithdrawCase(ctx, c.ID, no.Error()))
	}
	if err != nil {
		return cases.TripOutcome{}, err
	}
	if err := r.store.ToHuman(ctx, c.ID); err != nil {
		return cases.TripOutcome{}, err
	}
	return cases.TripOutcome{CaseID: c.ID, Comment: comment, Rung: 3}, nil
}

// ClimbExpired climbs the case of each step that ended expired, from the
// step's rung, when its case is still open: the rung did not answer.
func (r *ladder) ClimbExpired(ctx context.Context, steps []cases.CaseStep) error {
	var errs []error
	for _, st := range steps {
		c, err := r.store.CaseByID(ctx, st.CaseID)
		if err != nil || c.Status != cases.CaseOpen {
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		t, _, err := r.Task(ctx, c.TaskID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !slices.Contains(OpenStatuses, t.Status) && !OutlivesCard(c, t) {
			// no run waits on a human here: the heal pass ends the case
			continue
		}
		head, _ := c.Facts["head"].(string)
		model, _ := c.Facts["model"].(string)
		f, err := r.tripFacts(ctx, t, head, model)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		r.atCaseOf(ctx, &f, t, c)
		if _, err := r.Climb(ctx, t, c, f, st.Rung, st.Found); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// rungZero runs rung 0 on fresh case c of card t: first a row that holds
// its case, which reads what it needs itself; then the first row that
// fires (firing), which Act carries out on rung 0. It answers the
// resolution taken, or nil and what rung 0 found, "" for a case a row
// holds: a row Act refused or failed, or a hold that failed, hands the
// case up with why, so rung 0 never keeps the human from being asked.
func (r *ladder) rungZero(ctx context.Context, t kernel.Task, c cases.Case, f cases.CaseFacts, ofCard []cases.Case) (*cases.Resolution, string, error) {
	for _, row := range rung0 {
		if row.Hold == nil || !row.tries(c) {
			continue
		}
		held, err := row.Hold(ctx, r, c)
		switch {
		case ctx.Err() != nil:
			return nil, "", ctx.Err()
		case err != nil:
			return nil, row.Name + " failed: " + r.scrub(err.Error()), nil
		case held:
			return nil, "", nil
		}
	}
	row, res, found, err := r.firing(ctx, c, f, ofCard)
	if err != nil || res == nil {
		return nil, found, err
	}
	_, err = r.Act(ctx, ActInput{TaskID: t.ID, CaseID: c.ID, By: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Rung: 0, Res: *res})
	var refused ErrActRefused
	var noRetry ErrNoRetry
	switch {
	case ctx.Err() != nil:
		return nil, "", ctx.Err()
	case errors.As(err, &refused), errors.As(err, &noRetry):
		return nil, row.Name + " was refused: " + err.Error(), nil
	case err != nil:
		return nil, row.Name + " failed: " + err.Error(), nil
	}
	return res, "", nil
}

// firing is the first row of rung0 tried on case c that fires on facts f,
// with its resolution. A row is not tried while a reader it needs is unread
// (Needs), nor when rung 0 resolved a case of c's kind and key before,
// for the stop came back, unless the row takes such a stop (Back). With
// none it answers what rung 0 found: "no resolver fits" when no row's fact
// holds, else what kept each row from the case.
func (r *ladder) firing(ctx context.Context, c cases.Case, f cases.CaseFacts, ofCard []cases.Case) (resolver, *cases.Resolution, string, error) {
	var priors []cases.Case
	for _, e := range ofCard {
		if e.ID != c.ID && e.Kind == c.Kind && e.StateKey == c.StateKey && e.Status == cases.CaseResolved && e.Resolution != nil && e.Resolution.Rung == 0 {
			priors = append(priors, e)
		}
	}
	var kept, unread, blind []string
	for _, row := range rung0 {
		if row.Fire == nil || !row.tries(c) {
			continue
		}
		if i := slices.IndexFunc(priors, func(e cases.Case) bool { return row.Back == nil || !row.Back(e, f) }); i >= 0 {
			kept = append(kept, "rung 0 took this stop with "+priors[i].Resolution.Action+" before, and it came back")
			continue
		}
		if miss := slices.DeleteFunc(slices.Clone(row.Needs), func(n string) bool { return !slices.Contains(f.Partial, n) }); len(miss) > 0 {
			unread, blind = append(unread, miss...), append(blind, row.Name)
			continue
		}
		res, err := row.Fire(ctx, r, c, f)
		var refused rowRefused
		if errors.As(err, &refused) {
			kept = append(kept, row.Name+" was refused: "+string(refused))
			continue
		}
		if err != nil || res != nil {
			return row, res, "", err
		}
	}
	if len(blind) > 0 {
		slices.Sort(unread)
		kept = append(kept, "facts read partly: "+textutil.AndList(slices.Compact(unread))+", which "+textutil.AndList(blind)+" would read")
	}
	if kept = slices.Compact(kept); len(kept) > 0 {
		return resolver{}, nil, strings.Join(kept, "; "), nil
	}
	return resolver{}, nil, noRowFits, nil
}

// noRowFits is what rung 0 finds on a case none of whose rows' facts hold.
const noRowFits = "no resolver fits"

// FiresOn says rung 0 tries a row that fires on a case of kind k.
func FiresOn(k casekinds.CaseKind) bool {
	return slices.ContainsFunc(rung0, func(row resolver) bool { return row.Fire != nil && row.tries(cases.Case{Kind: k}) })
}

// causeGone is the check a case climbing to the next rung meets first:
// rung 0's firing rows run on it again (Retake), so a case whose cause
// went while a rung held it climbs no further. A case whose answer lock is
// held is skipped: only Act holds it in a climb, for rung 2's proposal,
// and the retake pass checks that case once it is at the human. A check
// that fails climbs on, as rung 0 does, so it never keeps the human from
// being asked.
func (r *ladder) causeGone(ctx context.Context, c cases.Case) (*cases.Resolution, error) {
	if !FiresOn(c.Kind) {
		return nil, nil
	}
	unlock, free := r.TryLockCase(c.ID)
	if !free {
		return nil, nil
	}
	unlock()
	res, err := r.Retake(ctx, c)
	if err != nil && ctx.Err() == nil {
		log.Printf("case %d: the check of its cause before its climb: %s", c.ID, r.scrub(err.Error()))
		return nil, nil
	}
	return res, err
}

// Retake runs rung 0 again on case c, on the facts Act reads: the first
// row that fires (firing) takes the case through Act on rung 0, its note
// the row's words (Took), and answers the resolution taken; from the
// human, that is a withdrawal of its question. A row that something kept
// from the case, and an answer Act refuses, leave one step of rung 0 per
// cause that says why the case still stands (keptStep). Nothing that fires
// and an answer that came first write nothing and answer nil.
func (r *ladder) Retake(ctx context.Context, c cases.Case) (*cases.Resolution, error) {
	t, _, err := r.Task(ctx, c.TaskID)
	if err != nil {
		return nil, err
	}
	f, err := r.FactsAtCase(ctx, t, c)
	if err != nil {
		return nil, err
	}
	cases, err := r.store.CasesOf(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	row, res, found, err := r.firing(ctx, c, f, cases)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, r.keptStep(ctx, c.ID, found)
	}
	res.Note = row.Took(c, f, *res)
	_, err = r.Act(ctx, ActInput{TaskID: t.ID, CaseID: c.ID, By: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Rung: 0, Res: *res})
	var refused ErrActRefused
	var noRetry ErrNoRetry
	var ended ErrCaseEnded
	switch {
	case errors.As(err, &ended):
		return nil, nil
	case errors.As(err, &refused), errors.As(err, &noRetry):
		return nil, r.keptStep(ctx, c.ID, row.Name+" was refused: "+err.Error())
	case err != nil:
		return nil, err
	}
	return res, nil
}

// keptStep is rung 0's step on case id that says what kept a row from it,
// found, appended once per case and cause; a case no row's fact holds on
// gets none.
func (r *ladder) keptStep(ctx context.Context, id int64, found string) error {
	if found == noRowFits {
		return nil
	}
	steps, err := r.store.CaseSteps(ctx, id)
	if err != nil || slices.ContainsFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 0 && s.Found == found }) {
		return err
	}
	_, err = r.store.AppendCaseStep(ctx, cases.CaseStep{CaseID: id, Rung: 0, Actor: kernel.FactoryDecider, Found: found, Outcome: cases.StepHandedUp})
	return err
}

// askedAgainOf is how case c asks its card's standing question again
// (AgainRestart, AgainAskless) when it has no face of its own, "" for a
// case with a stop of its own.
func askedAgainOf(c cases.Case) string {
	if cases.FactString(c, "face") != "" {
		return ""
	}
	return cases.FactString(c, "asked_again")
}

// healedTrip is the trip, of id trip, that asks card t's standing question
// again (in.Again): the card's newest live ask
// (NewestAskCase) at the human waits on with a step and no new face. One
// with no face yet climbs on the facts it was opened with. With none, the
// stop the card asked last (restartedStop) opens its own case again, as
// its trip opened it, and the case names the case whose question it asks
// again (asks_again): that ask's, else the card's newest ask case. Either
// way the case takes the reason's step of rung 0, a trip under the gate's
// mark (runGrants), and climbs from rung 0 with no resolver: the stop's
// own rung 0 ran when it was first asked.
func (r *ladder) healedTrip(ctx context.Context, t kernel.Task, in cases.TripInput, trip string) (cases.TripOutcome, error) {
	found := askedAgainFound(in.Again)
	c, err := r.store.NewestAskCase(ctx, t.ID)
	if err != nil {
		return cases.TripOutcome{}, err
	}
	if c.Status == cases.CaseAtHuman {
		return r.waitsAtHuman(ctx, t, c, found)
	}
	head, model := in.Head, in.Model
	if c.ID != 0 {
		head, _ = c.Facts["head"].(string)
		model, _ = c.Facts["model"].(string)
	}
	f, err := r.tripFacts(ctx, t, head, model)
	if err != nil {
		return cases.TripOutcome{}, err
	}
	if c.ID == 0 {
		stop, again, err := r.restartedStop(ctx, t, in)
		if err != nil {
			return cases.TripOutcome{}, err
		}
		redo := stop.Input()
		redo.TaskID, redo.Choices, redo.Head = t.ID, in.Choices, in.Head
		redo.Extra = map[string]any{"asked_again": in.Again}
		maps.Copy(redo.Extra, stop.Facts)
		var ofCard []cases.Case
		if c, ofCard, err = r.tripCase(ctx, t, f, redo); err != nil {
			return cases.TripOutcome{}, err
		}
		if again == 0 {
			for _, e := range ofCard {
				if cases.AnsweredOnCard(e.Kind) {
					again = max(again, e.ID)
				}
			}
		}
		if again != 0 {
			c.Facts["asks_again"] = again
		}
		if trip != "" {
			c.Facts["trip"] = trip
		}
		if c, _, err = r.store.OpenCase(ctx, c); err != nil {
			return cases.TripOutcome{}, err
		}
	}
	r.atCaseOf(ctx, &f, t, c)
	if err := r.tripStep(ctx, c.ID, found); err != nil {
		return cases.TripOutcome{}, err
	}
	if out, ok, err := r.waitsOnRung(ctx, c); ok || err != nil {
		return out, err
	}
	return r.Climb(ctx, t, c, f, 0, found)
}

// refreshDraftInfo swaps the draft note have in the info of the question
// the card's newest ask put for note, so the face shows the draft as it is
// now.
func (r *ladder) refreshDraftInfo(ctx context.Context, taskID, have, note string) error {
	asks, err := r.store.AskAnchors(ctx, taskID)
	if err != nil {
		return err
	}
	for i := len(asks) - 1; i >= 0; i-- {
		if asks[i].Comment == 0 || asks[i].Shaped == nil {
			continue
		}
		var paras []string
		if info := asks[i].Shaped.Info; info != "" {
			paras = strings.Split(info, "\n\n")
		}
		if at := slices.Index(paras, have); have != "" && at >= 0 {
			paras = slices.Delete(paras, at, at+1)
			if note != "" {
				paras = slices.Insert(paras, at, note)
			}
		} else if note != "" {
			paras = append(paras, note)
		}
		return r.store.SetQuestionInfo(ctx, taskID, asks[i].Comment, strings.Join(paras, "\n\n"))
	}
	return nil
}

// restartedStop is the stop card t asked last, which trip in asks again,
// and the case that asked it: its newest ask's words, with that case's
// kind, the facts of its kind and the typed facts of its question, else
// in's own reason asking again as a case of kind other, and 0 for the case.
func (r *ladder) restartedStop(ctx context.Context, t kernel.Task, in cases.TripInput) (cases.Stop, int64, error) {
	asks, err := r.store.AskAnchors(ctx, t.ID)
	if err != nil {
		return cases.Stop{}, 0, err
	}
	if i := len(asks) - 1; i >= 0 && strings.TrimSpace(asks[i].Body) != "" {
		c, err := r.store.CaseByID(ctx, asks[i].CaseID)
		if err != nil {
			return cases.Stop{}, 0, err
		}
		s := StopOfCase(c)
		s.Reason, s.Asked = asks[i].Body, asks[i].Facts
		return s, asks[i].CaseID, nil
	}
	return cases.Stop{Reason: in.Reason, Kind: casekinds.CaseOther, Again: in.Again}, 0, nil
}

// retriedTrip is what the attempts before trip's left on a case, ok false
// for nothing to take: the case they opened, when rung 0
// resolved it, with its resolution, or when it waits at the human, on
// which the card waits with no new step and no new face. It goes by the
// trip alone, not the key or the kind: rung 0's retry of a dependency moves
// the key the trip reads, and a retry that runs on a newer binary may read
// the stop as another kind than the attempt before it.
func (r *ladder) retriedTrip(ctx context.Context, t kernel.Task, ofCard []cases.Case, trip string) (cases.TripOutcome, bool, error) {
	i := slices.IndexFunc(ofCard, func(c cases.Case) bool { return c.Facts["trip"] == trip })
	if i < 0 {
		return cases.TripOutcome{}, false, nil
	}
	switch c := ofCard[i]; {
	case c.Status == cases.CaseResolved && c.Resolution != nil && c.Resolution.Rung == 0:
		return cases.TripOutcome{CaseID: c.ID, Resolution: &cases.Resolution{Action: c.Resolution.Action, Args: c.Resolution.Args, Note: c.Resolution.Reason}}, true, nil
	case c.Status == cases.CaseAtHuman:
		return cases.TripOutcome{CaseID: c.ID, Comment: c.CommentID, Rung: 3}, true, r.waitOnCase(ctx, t, c, c.CommentID)
	case c.Status == cases.CaseOpen:
		rung, err := r.rungWorks(ctx, c)
		return cases.TripOutcome{CaseID: c.ID, Rung: rung}, rung != 0, err
	}
	return cases.TripOutcome{}, false, nil
}

// tripStep is rung 0's step on case id that found found and handed the
// case up, appended once: not again when the case's last step is rung
// 0's with the same words, as a retried trip would write it.
func (r *ladder) tripStep(ctx context.Context, id int64, found string) error {
	steps, err := r.store.CaseSteps(ctx, id)
	if err != nil {
		return err
	}
	if n := len(steps); n > 0 && steps[n-1].Rung == 0 && steps[n-1].Found == found {
		return nil
	}
	_, err = r.store.AppendCaseStep(ctx, cases.CaseStep{CaseID: id, Rung: 0, Actor: kernel.FactoryDecider, Found: found, Outcome: cases.StepHandedUp})
	return err
}

// waitsAtHuman is the trip that finds case c at the human already: a step
// on rung 0 that found found and handed up, the card waiting on the human
// unless c sits beside its run, and the comment of the case's newest ask,
// which no new face follows.
func (r *ladder) waitsAtHuman(ctx context.Context, t kernel.Task, c cases.Case, found string) (cases.TripOutcome, error) {
	if err := r.tripStep(ctx, c.ID, found); err != nil {
		return cases.TripOutcome{}, err
	}
	if err := r.waitOnCase(ctx, t, c, c.CommentID); err != nil {
		return cases.TripOutcome{}, err
	}
	return cases.TripOutcome{CaseID: c.ID, Comment: c.CommentID, Rung: 3}, nil
}

// tripCase is the case trip in makes on card t with facts f, open until
// its face is written, with the card's cases, for OpenCase to open. The
// kind is in's (TripCase). The problem is the register's ask. The facts are
// f with the reason and in's extra facts, the money the card's for a stop
// on its own budget, with what the next opening needs at the floor. The
// case follows the card's newest ended one. A plan's wait (cases.PlanWaitCase)
// has no run that tries a failed trip again, so its case opens with a wake,
// which the rung or the human that takes the case replaces.
func (r *ladder) tripCase(ctx context.Context, t kernel.Task, f cases.CaseFacts, in cases.TripInput) (cases.Case, []cases.Case, error) {
	ofCard, err := r.store.CasesOf(ctx, t.ID)
	if err != nil {
		return cases.Case{}, nil, err
	}
	c, err := TripCase(t, f, in, r.Scrub.String)
	if err != nil {
		return cases.Case{}, nil, err
	}
	for _, e := range ofCard {
		if e.Status != cases.CaseOpen && e.Status != cases.CaseAtHuman {
			c.Follows = max(c.Follows, e.ID)
		}
	}
	if cases.PlanWaitCase(c, t) {
		until := time.Now().Add(askRecheck)
		c.NextWakeAt = &until
	}
	return c, ofCard, nil
}

// TripCase is the case trip in opens on card t with facts f, before it
// follows any case: tripCase's, its texts masked by scrub. A trip that
// names no kind opens none.
func TripCase(t kernel.Task, f cases.CaseFacts, in cases.TripInput, scrub func(string) string) (cases.Case, error) {
	if in.Kind == "" {
		return cases.Case{}, fmt.Errorf("task %s: the stop %q names no case kind", t.ID, textutil.Truncate(in.Reason, 80))
	}
	kind := HumanCardKind(in.Kind, t)
	b, err := json.Marshal(f)
	if err != nil {
		return cases.Case{}, err
	}
	var facts map[string]any
	if err := json.Unmarshal(b, &facts); err != nil {
		return cases.Case{}, err
	}
	maps.Copy(facts, in.Extra)
	if d := tripDep(kind, f); kind == casekinds.CaseDependencyClosed && d != nil && d.Why != "" {
		facts["closed_why"] = d.Why
	}
	facts["reason"] = textutil.Truncate(scrub(in.Reason), 300)
	if in.Again == "" {
		facts["face"] = textutil.Truncate(scrub(in.Reason), 4000)
	} else {
		facts["asked_again"] = in.Again
	}
	if len(in.Choices) > 0 {
		facts["choices"] = in.Choices
	}
	if in.Asked != nil {
		facts[cases.FactAsked] = *in.Asked
	}
	if in.CheckinStop != "" {
		facts["checkin_stop"] = in.CheckinStop
	}
	c := cases.Case{TaskID: t.ID, Repository: t.Repository, Kind: kind, Status: cases.CaseOpen, Facts: facts, Money: tripMoney(kind, f)}
	c.StateKey = cmp.Or(in.StateKey, tripKey(kind, in.Reason, in.Asked, f.Head, f))
	c.Problem = ownAsk(c, t)
	return c, nil
}

// tripKey is the state key of a trip's case of kind at reason: head for a
// stop at the head, the dependency's task id for a dependency's, the model
// for a provider's refusal, else the
// first line of the stop's reason (caseStateKey), never the face's words,
// so a change of the register's copy opens no second case.
func tripKey(kind casekinds.CaseKind, reason string, asked *casekinds.AskFacts, head string, f cases.CaseFacts) string {
	switch {
	case cases.KindRow(kind).Head && head != "":
		return head
	case kind == casekinds.CaseDependencyFailed || kind == casekinds.CaseDependencyClosed:
		if d := tripDep(kind, f); d != nil {
			return d.TaskID
		}
	case kind == casekinds.CaseProviderRefused && f.Model != "":
		return caseStateKey(kind, "model "+f.Model, "")
	case kind == casekinds.CaseArchitecture:
		return architectRule(reason)
	}
	if asked != nil && asked.Question != "" {
		return caseStateKey(kind, asked.Question, "")
	}
	return caseStateKey(kind, cases.EscalationQuestion(reason), "")
}

// tripDep is the dependency a trip of a dependency kind stops on, as the
// Dependencies activity names it: the first failed one with no
// replacement, the first closed one.
func tripDep(kind casekinds.CaseKind, f cases.CaseFacts) *cases.DepFact {
	i := slices.IndexFunc(f.Dependencies, func(d cases.DepFact) bool {
		if kind == casekinds.CaseDependencyFailed {
			return d.Status == "failed" && d.Replaced == ""
		}
		return d.Status == "closed"
	})
	if i < 0 {
		return nil
	}
	return &f.Dependencies[i]
}

// tripMoney is the money fact of a case of kind on facts f, nil for none:
// the card's budget and what is spent, and at a budget floor what one
// more session buys. The face reads the amount it names from the live
// facts (shortfall).
func tripMoney(kind casekinds.CaseKind, f cases.CaseFacts) *cases.CaseMoney {
	switch {
	case kind == casekinds.CaseBudgetFloor:
		buys := "one session"
		if f.Model != "" {
			buys += " on " + f.Model
		}
		return &cases.CaseMoney{Kind: "budget", BudgetEUR: f.BudgetEUR, SpentEUR: f.SpentEUR, Buys: buys}
	case cases.KindRow(kind).CardMoney:
		return &cases.CaseMoney{Kind: string(kind), BudgetEUR: f.BudgetEUR, SpentEUR: f.SpentEUR}
	}
	return nil
}

// replyNext is the last line of the face of case c when a reply moves the
// card on, as it does in a run from before the cases gate: a reply starts
// an attempt, except at a budget floor no answer can fund, and at a cap
// that turns on its own it starts one sooner.
func replyNext(c cases.Case) string {
	switch {
	case c.Facts[cases.FactLeftQueue] == true:
		return "Reply on this issue to put the pull request back at the end of the merge queue, request changes on it to send the task back to the agent, or close the issue to end the task."
	case cases.FactString(c, money.FactCapResumes) != "":
		return "The task resumes on its own as above. Reply on this issue to start a new attempt sooner with your comment as guidance, or close the issue to end the task."
	case c.Kind == casekinds.CaseBudgetFloor || cases.KindRow(c.Kind).SpendCap:
		// no answer can run: the card names why and the way out
		return "An answer starts an attempt only once the budget can fund a call, as above. Close this issue to end the task."
	}
	return "Reply on this issue to start a new attempt with your comment as guidance, or close the issue to end the task."
}

// noRoom is the face's line at a stop of case c whose card has no room
// for a session by its facts (CaseFacts.noSession, refund and waiting as
// there): a reply starts none, the task waits on a cap that binds first,
// or the line names the stop asked next and the answers c's face holds
// (boardMove). With a limit unread a reply may start none. "" when a
// session fits.
func noRoom(c cases.Case, refund, waiting bool) string {
	f := cases.RawFactsOf(c)
	var lead, asked string
	switch kind, read := f.NoSession(refund, waiting); {
	case !read:
		return "The card's limits could not be read, so a reply alone may start no attempt. " + boardMove(c) + " Close this issue to end the task."
	case kind == casekinds.CaseDayCap, kind == casekinds.CaseMonthCap, kind == casekinds.CaseProjectCap:
		// the cap wait's own question line: when it lifts, what raises it
		line := strings.ToUpper(f.CapWait[:1]) + f.CapWait[1:] + " A reply alone starts no attempt while the cap holds."
		if f.Unfunded() {
			line += " Once it lifts, the task asks the budget floor next."
		}
		return line
	case kind == casekinds.CaseBudgetFloor:
		lead, asked = "The card's budget no longer funds a session.", "budget floor"
	case kind == casekinds.CaseSessionCap:
		lead, asked = "The card's sessions are used up.", "session cap"
	case kind == casekinds.CaseAgentTimeCap:
		lead, asked = "The card's agent time is spent.", "agent-time cap"
	default:
		return ""
	}
	return lead + " A reply alone starts no attempt: the task asks the " + asked + " next. " + boardMove(c) + " Close this issue to end the task."
}

// boardMove is the issue's sentence of how case c is answered: every
// answer its face holds, by label, and the project chat.
func boardMove(c cases.Case) string {
	if press := boardAnswers(c); press != "" {
		return "Press " + press + " on the board, or tell the project chat how the card goes on."
	}
	return "Tell the project chat how the card goes on."
}

// boardAnswers names, for the issue, the answers the board shows on case
// c's face whose action is one of actions, every answer when actions
// names none: each by its label, with the amount its money field asks. ""
// when the face shows none of them. No issue line names an answer by hand.
func boardAnswers(c cases.Case, actions ...string) string {
	f := cases.Facts{CaseFacts: cases.FactsOf(c)}
	face := FaceOf(c, f)
	_, f = cardfaces.Facing(c, f)
	var names []string
	for _, a := range face.Answers {
		if len(actions) > 0 && !slices.Contains(actions, a.Action) {
			continue
		}
		name := "“" + a.Label + "”"
		for _, field := range a.Fields {
			if field.Kind != cases.FieldMoney || field.Default == nil {
				continue
			}
			if eur := field.Default(f); eur != "" && eur != textutil.EUR(0) {
				name += " (" + field.Label + ": " + eur + ")"
			}
		}
		names = append(names, name)
	}
	return orJoin(names)
}

// orJoin is names as one list: "a, b or c".
func orJoin(names []string) string {
	if n := len(names); n > 1 {
		return strings.Join(names[:n-1], ", ") + " or " + names[n-1]
	}
	return strings.Join(names, "")
}

// flagNext is the issue's line of monitor flag c: its card goes on beside
// it, or has ended, and offers, the answers on its face, by label.
func flagNext(c cases.Case, offers []cases.AskOffer) string {
	lead := "The card goes on meanwhile."
	switch c.Facts["flag"] {
	case "issue_open_after_end":
		lead = "This card has ended."
	case "proof_cannot_pass":
		lead = "The plan's cards go on meanwhile."
	}
	names := make([]string, len(offers))
	for i, o := range offers {
		names[i] = "“" + o.Label + "”"
	}
	return lead + " Press " + orJoin(names) + " on the board."
}

// tripNext is the last line of a trip's face for case c: at a cap or a
// budget floor, where a reply is a continue that asks again, every answer
// its face holds and the project chat (boardMove), for a
// monitor flag the answers on its face (flagNext; AskHuman names those of
// the face its row stores), and elsewhere a reply (replyNext).
func tripNext(c cases.Case) string {
	if cases.ChoiceKind(c.Kind) {
		return "This card is yours: answer with a choice on the card or reply to leave a note. No attempt starts. Close this issue to end it."
	}
	switch c.Kind {
	case casekinds.CaseMonitorFlag:
		return flagNext(c, cardfaces.OffersOfAnswers(FaceOf(c, cases.Facts{CaseFacts: cases.FactsOf(c)}).Answers))
	case casekinds.CaseRollRevert:
		return "Choose an answer of this card on the board. A reply alone changes nothing."
	case casekinds.CaseWakeReply:
		return "No attempt starts: the project agent reads a wake's reply in the chat."
	case casekinds.CaseSessionCap, casekinds.CaseAgentTimeCap, casekinds.CaseBudgetFloor:
		return boardMove(c) + " A reply alone starts no attempt. Close this issue to end the task."
	case casekinds.CaseCheckinFailed:
		const failed = "The factory's own check-in failed, not the card's work. "
		if no := noRoom(c, false, false); no != "" {
			return failed + no
		}
		return failed + "Reply on this issue to start a new attempt with your comment as guidance, or close the issue to end the task."
	case casekinds.CaseCheckinShare:
		if f := cases.RawFactsOf(c); f.PROpen && f.Head != "" {
			// a spend stop's reply verifies the open head, no session
			return "Reply on this issue to take the pull request's head through the gates again with your comment as guidance, or close the issue to end the task."
		}
		if no := noRoom(c, false, false); no != "" {
			return no
		}
	case casekinds.CaseCheckinHuman, casekinds.CasePolicyClass, casekinds.CasePodNeverStarted, casekinds.CaseProviderRefused, casekinds.CasePlatformFault,
		casekinds.CaseContentFilter, casekinds.CaseAgentEscalate, casekinds.CaseOther:
		if no := noRoom(c, false, false); no != "" {
			return no
		}
	case casekinds.CaseNoAnswer, casekinds.CaseImageWait:
		if no := noRoom(c, true, false); no != "" {
			return no
		}
	case casekinds.CaseDayCap, casekinds.CaseMonthCap, casekinds.CaseProjectCap:
		if no := noRoom(c, false, true); cases.FactString(c, money.FactCapResumes) != "" && no != "" {
			return "The task resumes on its own as above. " + no
		}
	case casekinds.CaseGateStop:
		if c.Facts[cases.FactLeftQueue] != true {
			return "Reply on this issue to run the gate again with your comment as guidance, or close the issue to end the task."
		}
	case casekinds.CaseFindingsRepeated:
		if no := noRoom(c, false, false); no != "" {
			return no
		}
		exits := "Answer on the board"
		if press := boardAnswers(c, cases.ActExtend, cases.ActReverify, cases.ActSuccessor); press != "" {
			exits = "Press " + press + " on the board"
		}
		return "A reply alone changes nothing: the stop repeats until the card's limits or the review's word change. " + exits + ", or close this issue to end the task."
	case casekinds.CaseScreeningSuspect:
		return "A human reads the screening first: reply on this issue to let the agent work on it, or close the issue to end the task."
	case casekinds.CaseWaitExpired, casekinds.CaseMergeApproval, casekinds.CasePlanCriteria, casekinds.CasePlanHeld, casekinds.CaseAgentRequestInfo:
		return "This stop is answered on its own form, not by a reply on this issue. Close this issue to end the task."
	case casekinds.CasePlanQuestion, casekinds.CasePlanConfirmation:
		return "A reply on this issue asks the planner for a new revision instead. Closing the issue ends the plan."
	case casekinds.CaseDependencyClosed, casekinds.CaseDependencyFailed:
		return "Reply on this issue to start the card anyway with your comment as guidance, or close the issue to end the task."
	}
	return replyNext(c)
}

// healedLine opens the comment of an ask the factory puts again after a
// restart: its face stands on the board as it was.
const healedLine = "The factory restarted while this card waited for a human. Its question on the board still stands."

// asklessLine opens the comment of an ask the heal pass puts again on a
// card that waited with no live ask.
const asklessLine = "This card waited for a human with no question open. The factory asks its question on the board again."

// askedAgainLine opens the comment of an ask the factory puts again
// (AgainRestart, AgainAskless), "" for any other ask.
func askedAgainLine(again string) string {
	switch again {
	case cases.AgainRestart:
		return healedLine
	case AgainAskless:
		return asklessLine
	}
	return ""
}

// IssueAsk opens the comment of ask row face on its card's issue with the
// face as the board shows it: the ask, the why line and the story, each
// in its paragraph, a writer's words quoted.
func IssueAsk(face map[string]any) string {
	ask, _ := face["ask"].(string)
	why, _ := face["why"].(string)
	story, _ := face["story"].(cardfaces.Story)
	var paras []string
	for _, l := range []string{ask, why, story.Planned, story.Happened, story.Left, story.Reason} {
		switch lead, words, ok := cardfaces.QuotedLine(l); {
		case ok:
			paras = append(paras, strings.TrimSpace(lead), cardfaces.Quoted(words))
		case l != "":
			paras = append(paras, l)
		}
	}
	return strings.Join(paras, "\n\n")
}

// QuotedWriter names, from a quoted lead, the writer it quotes and what
// it quotes: the agent's question, or a writer's view or reason.
func QuotedWriter(lead string) (writer, what string) {
	writer, rest, ok := strings.Cut(lead, "'s ")
	if !ok {
		return "The agent", "question"
	}
	return writer, strings.TrimSuffix(strings.TrimSuffix(rest, ": "), ", unchecked")
}

// endedAlsoOf is cases.EndedAlso of case c on card t.
func endedAlsoOf(c cases.Case, t kernel.Task) []string {
	flag, _ := c.Facts["flag"].(string)
	return cases.EndedAlso(c.Kind, t.Track == policy.TrackPlan, flag)
}

// OutlivesCard says case c stays live after card t ended: it is woken,
// climbed and faced on a card that cannot wait for a human.
func OutlivesCard(c cases.Case, t kernel.Task) bool {
	return c.Kind == casekinds.CaseMonitorFlag || c.Kind == casekinds.CasePlanCriteria || cases.PlanWaitCase(c, t)
}

// askHuman is a case's human face (architecture 6.6): state
// waiting-human, mirrored on the issue, a comment with the reason and
// next, the line that says what moves the card on, and a question_asked
// row, written before the wait, with its question and case c (none for the
// zero Case); the agent's choices, if any, ride on that row and the
// timeline's step. A monitor flag's case and a merge approval sit beside
// the card's run, a plan's question and confirmation beside the plan's
// wait for its answers, and a plan's case on its failed card and its
// criteria case beside the plan at rest: its face is the comment, the row
// and the alert, and moves no status, writes no ask the run reads and no
// timeline line. A criteria case's comment is its request's words; a
// merge's face posts none; a plan question's is its revision's one face
// comment (planFaceComment), and its row the planner's again. A case that
// asks its card's stop again (asked_again) says so above the stop. A stop
// that asks again (again: AgainRestart, AgainAskless) is a stop of its own
// on a case that has no face yet, and on a case at the human repeats the
// face it had (repeatFace); its row names how it asks again. It returns the
// comment's id: only later comments answer it.
func (r *ladder) AskHuman(ctx context.Context, t kernel.Task, c cases.Case, reason, again, next string, choices []string, up *HandUp) (int64, error) {
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return 0, activityio.TerminalError("%v", err)
	}
	if !OutlivesCard(c, t) {
		// a card that cannot wait for a human (final, merged, closing) has
		// no run to hear an answer: no comment asks one
		cur, ok, err := r.store.Task(ctx, t.ID)
		if err != nil {
			return 0, err
		}
		if ok && !slices.Contains(OpenStatuses, cur.Status) {
			return 0, errNoWait{cur.Status}
		}
	}
	body := askedAgainLine(again)
	note, err := r.planDraftNote(ctx, t.ID, c.Kind)
	if err != nil {
		return 0, err
	}
	question := cases.EscalationQuestion(reason)
	if a, ok := cases.AskedOf(c); ok && a.Question != "" {
		question = a.Question
	}
	held := r.heldAsk(ctx, t, c)
	var face map[string]any
	whole := (again == "" || c.Status == cases.CaseOpen) && c.Kind != casekinds.CaseScreeningSuspect
	if whole {
		// the register writes the face on the facts Act judges, as the case
		// reaches the human; a render reads it as stored
		f, err := r.FactsAtCase(ctx, t, c)
		if err != nil {
			log.Printf("task %s: the facts of case %d: %v", t.ID, c.ID, err)
			f = cases.FactsOf(c)
		}
		fence := func(s string) string { return r.untrusted(t, s) }
		page := c
		if planAsk(c) {
			if page, err = planPage(ctx, r.store, c); err != nil {
				log.Printf("task %s: the plan of case %d: %v", t.ID, c.ID, err)
			}
		}
		if page, err = r.withOffers(ctx, t, page); err != nil {
			return 0, err
		}
		if page.Facts["offers"] != nil && liveChoices(t) {
			if err := r.store.SetCaseFacts(ctx, c.ID, map[string]any{"offers": page.Facts["offers"]}); err != nil {
				return 0, err
			}
		}
		face = FaceRow(r.fencedChoices(t, page), t, f, note, up, fence, r.scrub)
		if slices.Contains(f.Partial, cases.PartialTimeline) {
			face[faceUnweighed] = true
		}
		question, _ = face["ask"].(string)
		// the face carries the agent's own words (a why line read from the
		// stop's reason): the comment is sanitised as every outbound text
		body = r.untrusted(t, IssueAsk(face))
		if line := askedAgainLine(cases.FactString(c, "asked_again")); line != "" && again == "" {
			// a case that asks its card's stop again says so above the stop
			body = line + "\n\n" + body
		}
		// the stop's evidence follows the face as the agent wrote it, fenced
		// so a mention rings no bell; the fence renders no link, so the
		// links the sanitiser keeps follow it
		safe := r.untrusted(t, reason)
		if _, details, ok := strings.Cut(safe, "\n\n"); ok && strings.TrimSpace(details) != "" {
			body += "\n\nWhat the factory saw:\n\n" + gateresults.Fenced(strings.TrimSpace(details))
		}
		if links := sanitize.Links(safe, r.linkHosts(t)); len(links) > 0 {
			body += "\n\nLinks:\n- " + strings.Join(links, "\n- ")
		}
		// the refusal the newest session ended on rides with the ask,
		// verbatim: the blocker reaches the human with no agent-side
		// reporting to lose it (card #1345). A prover's refusals name its
		// hold-outs, so its ask is factoryd's words alone.
		if t.Source != kernel.SourceProver && !planAsk(c) {
			if tool, refusal, ok := r.lastToolRefusal(ctx, t.ID); ok {
				view, _ := face["info"].(string)
				face["info"] = strings.TrimSpace(view + "\n\nThe session's last tool call (" + tool + ") was refused:\n\n" + gateresults.Fenced(refusal))
			}
		}
		if offers, ok := face["offers"].([]cases.AskOffer); ok && c.Kind == casekinds.CaseMonitorFlag {
			// the issue names the answers the inbox and the board offer
			next = flagNext(c, offers)
		}
	}
	body += "\n\n" + next
	if note != "" {
		body += "\n\n" + note
	}
	if c.Kind == casekinds.CaseScreeningSuspect {
		// the reasons go to the card only: they would teach the author
		body = screenedLine
	}
	if c.Kind == casekinds.CasePlanCriteria {
		// the plan's criteria in factoryd's own words, as its request wrote them
		body = reason
	}
	var id int64
	switch {
	case held != nil && whole && (t.IssueNumber == 0 || c.Status == cases.CaseOpen && cases.FactString(c, factFaceIssue) == strconv.FormatInt(t.IssueNumber, 10)):
		// factoryd's own human card: its issue is the face, the body asks,
		// and no comment repeats it
		if t, err = r.fileFace(ctx, t, c, repo, held, face); err != nil {
			return 0, err
		}
	case facesByComment(t, c):
		// rung 2 may face a case again: the comment before this one tells
		// its faces apart
		if id, err = r.forgejo.CommentMarked(ctx, repo.Owner, repo.Name, t.IssueNumber, body, fmt.Sprintf("ask %s case %d after %d", t.ID, c.ID, c.CommentID)); err != nil {
			return 0, err
		}
	}
	choices = r.untrustedChoices(t, choices)
	if again != "" {
		// the sentence asks nothing: the row names the question it asks again
		asks, err := r.store.AskAnchors(ctx, t.ID)
		if err != nil {
			log.Printf("task %s: the question a healed run asks again: %v", t.ID, err)
		}
		if len(asks) > 0 {
			question = cmp.Or(asks[len(asks)-1].Question, question)
		}
	}
	asked := AskRow(c, t, reason, question, id, face, choices, up, r.Scrub.String)
	if again != "" {
		asked["asked_again"] = again
	}
	for _, k := range []string{"source", "decider_line", "labels"} {
		// the held row's own: the poke's line, and the asker its refreshes find
		if v, ok := held[k]; ok {
			asked[k] = v
		}
	}
	if planAsk(c) && t.IssueNumber != 0 {
		if id, err = r.planFaceComment(ctx, t, repo, c, asked, next); err != nil {
			return 0, err
		}
		asked["comment"] = id
	}
	if !whole {
		r.repeatFace(ctx, t, c, asked)
	}
	// the ask's record comes before the wait: a card that waits on a human
	// has its ask row, so a failed write fails the step
	if err := r.timeline.WriteRow(ctx, t.ID, kernel.EventQuestionAsked, kernel.FactoryDecider, kernel.ViaFactoryd, asked); err != nil {
		return 0, err
	}
	return id, r.waitOnCase(ctx, t, c, id)
}

// untrustedChoices are choices sanitised as the reason is: a clicked one,
// agent text, is posted as the human's comment.
func (r *ladder) untrustedChoices(t kernel.Task, choices []string) []string {
	choices = slices.Clone(choices)
	for i, c := range choices {
		choices[i] = r.untrusted(t, c)
	}
	return choices
}

// waitOnCase has card t wait on the human at case c, asked with comment,
// and writes the face's escalated line once; a case beside the run moves
// no card and has no line.
func (r *ladder) waitOnCase(ctx context.Context, t kernel.Task, c cases.Case, comment int64) error {
	if caseBesideRun(c, t) {
		return nil
	}
	if err := r.waitOnHuman(ctx, t); err != nil {
		return err
	}
	reason, choices := cases.FaceOf(c)
	step := map[string]any{"reason": reason, "case": c.ID, "comment": comment}
	if len(choices) > 0 {
		step["choices"] = r.untrustedChoices(t, choices)
	}
	r.timeline.AppendNew(ctx, t.ID, "escalated", step, "case", "comment")
	return nil
}

// AskRow is the question_asked row of case c on card t: the comment id
// that asks, the reason, scrubbed by scrub, the case, or the case's kind
// when c is not opened yet, the face the register wrote (none for a healed
// or screened ask), the question, the agent's choices and the answer a rung preselected. A case
// beside the run, and a closed plan's ask, names its kind and flag: the
// card's own ask stays the card's, its thread seeds from that, and the
// settle reads the ask of an ended card's open issue and the closed
// plan's as open.
func AskRow(c cases.Case, t kernel.Task, reason, question string, comment int64, face map[string]any, choices []string, up *HandUp, scrub func(string) string) map[string]any {
	asked := map[string]any{"comment": comment, "reason": textutil.Truncate(scrub(reason), 300)}
	if c.ID != 0 {
		asked["case_id"] = c.ID
	} else if c.Kind != "" {
		asked["case_kind"] = string(c.Kind)
	}
	if caseBesideRun(c, t) || c.Kind == casekinds.CasePlanHeld {
		asked["case_kind"], asked["flag"] = string(c.Kind), c.Facts["flag"]
	}
	switch {
	case c.Kind == casekinds.CasePlanCriteria:
		asked["approval"] = c.Facts["approval"]
	case c.Kind == casekinds.CaseMergeApproval:
		// the promises a human judges first, which the inbox's message opens on
		asked["approval"], asked["open"] = c.Facts["approval"], c.Facts["open"]
	case planAsk(c):
		// the planner's row again, which the plan's answer settles by its
		// revision and index
		for _, k := range []string{"revision", "index", "kind", "recommended", "grounds", "offer_labels"} {
			if v, ok := c.Facts[k]; ok {
				asked[k] = v
			}
		}
	}
	maps.Copy(asked, face)
	asked["question"] = textutil.Truncate(question, 300)
	if len(choices) > 0 {
		asked["choices"] = choices
	}
	if up != nil && up.Preselected != nil {
		asked["preselected"] = up.Preselected.Preselected()
	}
	return asked
}

// FaceRow is the face an ask row of case c on card t stores: the
// register's face on facts f with up's recommendation, and as its info the
// agent's view, note before it. fence fences agent text, scrub masks
// secrets.
func FaceRow(c cases.Case, t kernel.Task, f cases.CaseFacts, note string, up *HandUp, fence, scrub func(string) string) map[string]any {
	rec := up.recommend(fence, scrub)
	if c.Kind == casekinds.CasePlanQuestion && rec.Action != "" {
		// a rung recommends a plan question's choice by its words
		rec.Action = cases.PlanPrefix + rec.Action
	}
	row := cardfaces.FaceKeys(FaceOf(c, cases.Facts{CaseFacts: f, Card: t, Recommend: rec}))
	if view := agentView(note, up, fence, scrub); view != "" {
		row["info"] = view
	}
	return row
}

// fencedChoices is case c with the agent's choices as a face shows them:
// sanitised as every agent text, since a press posts one as the human's
// answer.
func (r *ladder) fencedChoices(t kernel.Task, c cases.Case) cases.Case {
	raw := cardfaces.FactStrings(c, "choices")
	if len(raw) == 0 {
		return c
	}
	safe := make([]string, len(raw))
	for i, s := range raw {
		safe[i] = r.untrusted(t, s)
	}
	c.Facts = maps.Clone(c.Facts)
	c.Facts["choices"] = safe
	return c
}

// recommend is up's recommendation as a face takes it: the action rung 2
// proposed, else the one the rung below recommended, with its grounds;
// none for no hand-up. fence fences agent text, scrub masks secrets.
func (up *HandUp) recommend(fence, scrub func(string) string) cases.Recommendation {
	if up == nil {
		return cases.Recommendation{}
	}
	rec := cases.Recommendation{Action: up.Action, By: recommendedBy(up), Grounds: up.recommendation(fence, scrub)}
	if up.Preselected != nil {
		rec.Action, rec.Args = cardfaces.VerdictKey(up.Preselected.Action, up.Preselected.Args), up.Preselected.Args
	}
	if rec.Action == "" || rec.Action == cases.RungHandUp {
		return cases.Recommendation{}
	}
	return rec
}

// agentView is what the rungs below the human found on the case, the
// planner's note before it: the agent's view beside the face. fence fences
// agent text, scrub masks secrets.
func agentView(note string, up *HandUp, fence, scrub func(string) string) string {
	parts := []string{note}
	if up != nil {
		if up.Found != "" {
			parts = append(parts, fence(scrub(foundLine(up))))
			if up.Before != "" {
				parts = append(parts, fence(scrub(beforeLine(up.Before))))
			}
		}
		if words := handUpReasonWords[up.Reason]; words != "" {
			parts = append(parts, "The factory agent hands it to you: "+words+".")
		}
		parts = append(parts, up.Note)
	}
	return strings.TrimSpace(strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), "\n\n"))
}

// facesByComment says case c's face asks on card t's issue by a comment
// of its own: a merge's face posts none, a plan's ask has its revision's
// one face comment, and a card without an issue (a report task) has its
// question on the card alone.
func facesByComment(t kernel.Task, c cases.Case) bool {
	return t.IssueNumber != 0 && c.Kind != casekinds.CaseMergeApproval && !planAsk(c)
}

// heldAsk is the held question_asked row of case c of card t: factoryd's
// own human card's ask, which its face asks again; nil for any other case.
func (r *ladder) heldAsk(ctx context.Context, t kernel.Task, c cases.Case) map[string]any {
	if t.Kind != "human" || c.ID == 0 {
		return nil
	}
	events, err := r.store.TaskEventsOfKind(ctx, t.ID, kernel.EventQuestionAsked, 50)
	if err != nil {
		log.Printf("case %d: its held ask: %v", c.ID, err)
		return nil
	}
	for _, e := range events {
		if id, _ := sessionfacts.ToInt(e.Detail["case_id"]); int64(id) == c.ID && e.Detail["held"] == true && cases.QuestionOfAsk(e.Detail) != nil {
			return e.Detail
		}
	}
	return nil
}

// factFaceIssue is the fact of a case whose face is an issue of its own,
// the issue's number, stored before the card takes the issue.
const factFaceIssue = "face_issue"

// fileFace files the issue of factoryd's own human card t, which has none,
// at its face: the held row's question, the card's own, with the rungs'
// view under its info, the face's answers by their labels and the face's
// recommendation, which names one of them, labelled with the row's labels
// and the wait on a human. A face that failed after its issue
// was filed takes that issue on again, linked or not. A routine's run follows its card to
// the issue.
func (r *ladder) fileFace(ctx context.Context, t kernel.Task, c cases.Case, repo kernel.Repo, held, face map[string]any) (kernel.Task, error) {
	q := *cases.QuestionOfAsk(held)
	str := func(k string) string { s, _ := face[k].(string); return s }
	q.Info = strings.TrimSpace(q.Info + "\n\n" + str("info"))
	offers, _ := face["offers"].([]cases.AskOffer)
	if len(offers) > 0 {
		// the issue lists the answers as the card labels them
		q.Choices = nil
		for _, o := range offers {
			q.Choices = append(q.Choices, cases.QuestionChoice{Value: o.Value, Label: o.Label})
		}
	}
	if rec := str("recommendation"); rec != "" {
		// the answer the face suggests, by its label, then its grounds
		q.Recommendation = rec
		pick, _ := face["preselected"].(map[string]any)
		if i := slices.IndexFunc(offers, func(o cases.AskOffer) bool { return o.Value == pick["action"] }); i >= 0 {
			q.Recommendation = "\u201c" + offers[i].Label + "\u201d: " + rec
		}
	}
	if t.IssueNumber == 0 {
		source := t.Source
		if source == kernel.SourceChat {
			source = "" // who asked in the chat is not read here
		}
		b := HumanCardText(q, "", source)
		asking := t
		asking.Status = "waiting-human"
		filed, _, err := fileOnIssue(ctx, r.forgejo, repo, b, stringsOf(held["labels"]), asking, func(f kernel.Task) (kernel.Task, error) {
			if err := r.store.SetCaseFact(ctx, c.ID, factFaceIssue, strconv.FormatInt(f.IssueNumber, 10)); err != nil {
				return f, err
			}
			return f, r.store.SetTaskIssue(ctx, f.ID, f.IssueNumber)
		})
		if err != nil {
			return t, err
		}
		t.IssueNumber = filed.IssueNumber
	}
	r.timeline.CardCreated(ctx, t, r.forgejo.BotUser)
	if RoutineSource(t.Source) {
		if err := r.store.RepointRoutineRun(ctx, t.ID, t.ID, t.IssueNumber); err != nil {
			log.Printf("task %s: the routine run's issue #%d: %v", t.ID, t.IssueNumber, err)
		}
	}
	return t, nil
}

// faceKeys are the keys of a question_asked row that make its face.
var faceKeys = []string{"ask", "why", "story", "info", "recommendation", "recommended_by", "choices", "offers", "preselected", "findings"}

// repeatFace fills the face keys asked lacks from the newest ask of case c
// that has them, so an ask repeated (a restart's) is a whole face too.
func (r *ladder) repeatFace(ctx context.Context, t kernel.Task, c cases.Case, asked map[string]any) {
	events, err := r.store.TaskEventsOfKind(ctx, t.ID, kernel.EventQuestionAsked, 20)
	if err != nil {
		log.Printf("task %s: the ask a repeated ask repeats: %v", t.ID, err)
		return
	}
	for _, e := range events {
		if id, _ := sessionfacts.ToInt(e.Detail["case_id"]); c.ID != 0 && int64(id) != c.ID {
			continue
		}
		if _, whole := e.Detail["story"]; !whole {
			continue
		}
		for _, k := range faceKeys {
			if v, ok := e.Detail[k]; ok {
				if _, have := asked[k]; !have {
					asked[k] = v
				}
			}
		}
		return
	}
}

// waitOnHuman has card t wait in waiting-human, mirrored on its issue: a
// card there already stays, its mirror finished for an attempt that died
// after the move.
func (r *ladder) waitOnHuman(ctx context.Context, t kernel.Task) error {
	// queued: the screening stage's suspect verdict, before any session;
	// waiting-deps: a dependency ended failed or closed; waiting-poster:
	// the author's answer screened suspect, or a cap reached on it;
	// waiting-image: the image did not come within imageWait;
	// waiting-agent: factoryd's own human card at its face;
	// waiting-human: an attempt beside this one moved it after t was read
	if t.Status != "waiting-human" {
		if err := r.store.TransitionTask(ctx, t.ID, []string{"queued", "waiting-deps", "running", "in-review", "waiting-poster", "waiting-image", "waiting-agent", "waiting-human"}, "waiting-human"); err != nil {
			return activityio.TerminalError("task %s is %s, cannot wait for a human: %v", t.ID, t.Status, err)
		}
	}
	forge.MirrorTaskState(ctx, r.forgejo, t, "waiting-human")
	if t.Kind != "human" {
		// a parked card holds no slot: the next queued card takes it; a
		// human card never held one
		PullQueued(ctx, r.store, r.cfg.Workflows)
	}
	return nil
}

// openTrip is OpenTrip's activity, on the activity's attempt.
func (r *ladder) openTrip(ctx context.Context, in cases.TripInput) (cases.TripOutcome, error) {
	info := activity.GetInfo(ctx)
	return r.OpenTrip(ctx, in, TripAttempt{ID: info.WorkflowExecution.RunID + "/" + info.ActivityID, N: info.Attempt})
}

// updateEnded, updateKept and updateAgain are the comments of an update card the
// factory closes instead of asking a human: on a stop of its own, on a change
// whose class the policy keeps with a human, and on a stop whose cause lies outside the card.
const (
	updateEnded = "The factory could not make this move pass, and no human is asked about an update. The factory closes this card and its pull request, and main keeps the old version. The update tries a version at most twice, then it waits for the next one."
	updateKept  = "The policy keeps a human on this change, and no human is asked about an update. The factory closes this card and its pull request, and main keeps the old version. The weekly report names the unit."
	updateAgain = "A cause outside this card stopped it, and no human is asked about an update. The factory closes this card and its pull request, and main keeps the old version for now. The update's next run tries the same version again."
)

// humanMerges says case c is the merge approval of a project whose autonomy
// gives it to a human: below full auto. That human chose to approve merges, so
// an update card waits for the approval as any card does.
func (r *ladder) humanMerges(t kernel.Task, c cases.Case) bool {
	return c.Kind == casekinds.CaseMergeApproval && r.autonomyOf(t) != policy.AutonomyFullAuto
}

// closeUpdate ends update card t instead of facing its case c to a human.
// A cause outside the card (CaseKindRow.Outside, or outside: no rung could
// judge the case) leaves the move to the next run. A monitor flag stops
// nothing, so its case ends and the card goes on.
func (r *ladder) closeUpdate(ctx context.Context, t kernel.Task, c cases.Case, f cases.CaseFacts, outside bool) (cases.TripOutcome, error) {
	out := cases.TripOutcome{CaseID: c.ID, Rung: 3}
	if c.Kind == casekinds.CaseMonitorFlag {
		return out, CaseEnded(r.store.WithdrawCase(ctx, c.ID, "the card is an update card, about which the factory asks no human"))
	}
	comment, end := updateEnded, UpdateClose{Again: outside || cases.KindRow(c.Kind).Outside}
	switch {
	case c.Kind == casekinds.CasePolicyClass || c.Kind == casekinds.CaseMergeApproval && f.KeepsHuman():
		comment, end = updateKept, UpdateClose{Why: "the policy keeps a human on that change"}
	case end.Again:
		comment = updateAgain
	}
	if err := CloseUpdateCard(ctx, r.store, r.forgejo, r.timeline, t, comment, end); err != nil {
		return cases.TripOutcome{}, err
	}
	return out, CaseEnded(r.store.WithdrawCase(ctx, c.ID, "the card is an update card: no rung solved the stop, so the factory closed the card"))
}

// UpdateClose is how the factory closed an update card: Again leaves the
// card's move to the update's next run, Why is the cause the reports
// name, "" for none, and PutOff the part whose move did not start, since
// sessions still ran.
type UpdateClose struct {
	Again  bool   `json:",omitempty"`
	Why    string `json:",omitempty"`
	PutOff string `json:",omitempty"`
}

// CloseUpdateCard closes update card t as the factory with comment, and
// records how (kernel.EventBumpClosed), which the card's end reads
// (BumpDrop): its run ends with the pull request closed and the branch
// deleted.
func CloseUpdateCard(ctx context.Context, store Store, forgejo *forge.Forgejo, tl *Timeline, t kernel.Task, comment string, end UpdateClose) error {
	if err := tl.WriteRow(ctx, t.ID, kernel.EventBumpClosed, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"close": end}); err != nil {
		return err
	}
	return CloseIssueAsFactory(ctx, store, forgejo, t, comment)
}

// OpenStatuses are the statuses of a card whose work is not over.
var OpenStatuses = []string{"queued", "running", "in-review", "waiting-human", "waiting-agent", "waiting-poster", "waiting-deps", "waiting-image"}

// RoutineSource tells a card a routine's run filed, of either source.
func RoutineSource(source string) bool {
	return source == kernel.SourceRoutine || kernel.IsUpdate(source)
}

// SuggestFund is the fund a chat stop suggests, in whole euros and at least 1:
// spent7, the chat task's spend over the last 7 days, as a daily rate over
// those days, or over the month's days so far when fewer (a day at
// least), carried to the next UTC month.
func SuggestFund(spent7 float64, now time.Time) float64 {
	now = now.UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	days := min(7, max(1, now.Sub(month).Hours()/24))
	left := month.AddDate(0, 1, 0).Sub(now).Hours() / 24
	return max(1, math.Ceil(spent7/days*left))
}

// ownAsk is case c's own question on card t, with no cap in front of it:
// the case's problem, as the rungs and the digest read it.
func ownAsk(c cases.Case, t kernel.Task) string {
	f := cases.Facts{CaseFacts: cases.FactsOf(c), Card: t, Case: c}
	return FaceSpecOf(c, f).Ask(f)
}

// screenedLine is all the issue of a suspect screening shows: its reasons
// would teach the author what to change (review M3).
const screenedLine = "The factory screened this report. A human looks at it first."
