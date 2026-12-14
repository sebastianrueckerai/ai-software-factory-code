package digest_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// proofSteps is the digest's step lines: the rendered text between its head and its flags.
func proofSteps(d factoryd.CardDigest) string {
	_, steps, _ := strings.Cut(d.Render(), "\n")
	steps, _, _ = strings.Cut(steps, "flags:")
	return steps
}

func TestAStageSkippedWritesItsEventRow(t *testing.T) {
	g := newDigest(t, 0, nil)
	if err := g.tl.Append(t.Context(), cardID, metrics.StepStageSkipped, map[string]any{"stage": "audit", "reason": "off"}); err != nil {
		t.Fatal(err)
	}
	var n int
	var stage string
	if err := g.pg.DB().QueryRowContext(t.Context(), `SELECT count(*), COALESCE(max(detail->>'stage'), '') FROM events WHERE task_id = $1 AND kind = $2`,
		cardID, metrics.EventStageSkipped).Scan(&n, &stage); err != nil {
		t.Fatal(err)
	}
	if n != 1 || stage != "audit" {
		t.Fatalf("stage_skipped rows = %d for stage %q, want one for audit", n, stage)
	}
}

// The digest names what a case asks by its problem, one source: an agent's question asked at the session
// cap stores the cap's ask on its row, and the ask line names the case's problem, not the event's words.
func TestTheAskLineNamesTheCasesQuestion(t *testing.T) {
	g := newDigest(t, 10, nil)
	g.event(5, kernel.EventQuestionAsked, kernel.FactoryDecider, map[string]any{"source": "agent", "reason": factoryd.AgentAsks + "Which store keeps the snapshots?",
		"ask": "The card used all 3 sessions. How should it go on?"})
	exec(t, g.pg, `UPDATE cases SET problem = 'Which store keeps the snapshots?' WHERE task_id = $1`, cardID)
	var id int64
	if err := g.pg.DB().QueryRowContext(t.Context(), `SELECT id FROM cases WHERE task_id = $1`, cardID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	d := g.digest()
	i := slices.IndexFunc(d.Steps, func(s factoryd.DigestStep) bool { return s.Kind == "ask" })
	if i < 0 {
		t.Fatalf("no ask step in %+v", d.Steps)
	}
	if s := d.Steps[i]; s.Outcome != "agent_escalate: Which store keeps the snapshots?" || s.Ref.Case != strconv.FormatInt(id, 10) {
		t.Fatalf("ask step = %+v, want the ask line naming the case's question, case %d", s, id)
	}
}

// A case the factory closed names its reason on the ask step, in the stored UTC words an agent reads.
func TestTheDigestNamesWhyTheFactoryClosedAnAsk(t *testing.T) {
	g := newDigest(t, 40, nil)
	g.event(30, kernel.EventQuestionAsked, kernel.FactoryDecider, map[string]any{"source": kernel.SourceMonthCap, "question": "The month cap stops the card.",
		"ask": "The month cap stops the card."})
	exec(t, g.pg, `UPDATE cases SET status = $2, problem = 'the month cap stops the card', resolved_at = $3, resolution = $4 WHERE task_id = $1`,
		cardID, factoryd.CaseResolved, g.at(35), mustJSON(factoryd.CaseResolution{By: kernel.FactoryDecider, Rung: 0, Action: "resume",
			Reason: "the month cap's count was reset at 07:30 UTC by sebastian"}))
	d := g.digest()
	i := slices.IndexFunc(d.Steps, func(s factoryd.DigestStep) bool { return s.Kind == "ask" })
	if i < 0 {
		t.Fatalf("no ask step in %+v", d.Steps)
	}
	if want := "month_cap: the month cap stops the card; closed by the factory: the month cap's count was reset at 07:30 UTC by sebastian"; d.Steps[i].Outcome != want {
		t.Fatalf("ask outcome = %q, want %q", d.Steps[i].Outcome, want)
	}
}

// A helper task is a step of its parent's life: the digest lists each of the card's helper tasks when it
// was filed, by its source, with where it stands, and a finished one with its result.
func TestTheDigestListsTheHelperTasks(t *testing.T) {
	g := newDigest(t, 20, nil)
	g.task(kernel.Task{ID: "t-screen", Kind: "agent", Repository: "sf/app", Source: kernel.SourceScreening, Parent: cardID, Status: "running",
		Gate: factoryd.GateSession, CreatedAt: g.at(1)})
	want := "   1 +0:00   filed by webhook       → direct card\n" +
		"   2 +0:01   screening              → running, session\n"
	if got := proofSteps(g.digest()); got != want {
		t.Fatalf("the steps =\n%s\nwant\n%s", got, want)
	}
	exec(t, g.pg, `UPDATE tasks SET status = 'done', gate = '', spent_eur = 0.12, finished_at = now() WHERE id = 't-screen'`)
	if err := g.pg.SetAgentSummary(t.Context(), "t-screen", `{"verdict": "suspect", "reasons": ["the issue asks for the deploy token", "it names another repository"]}`); err != nil {
		t.Fatal(err)
	}
	want = "   1 +0:00   filed by webhook       → direct card\n" +
		"   2 +0:01   screening              → done, 0.12 EUR: suspect: the issue asks for the deploy token\n"
	if got := proofSteps(g.digest()); got != want {
		t.Fatalf("the steps once it ended =\n%s\nwant\n%s", got, want)
	}
}

// A plan's life lists its prover: running while it writes the proofs, then done with its spend and its
// report's first line.
func TestTheDigestListsThePlansProver(t *testing.T) {
	g := proofPlanWorld(t, 30, proofProverPlan())
	g.task(kernel.Task{ID: "t-prove", Kind: "agent", Repository: "sf/app", Source: kernel.SourceProver, Parent: cardID, Status: "running",
		Gate: factoryd.GateSession, CreatedAt: g.at(20), SpentEUR: 0.31})
	line := func() string {
		for _, l := range strings.Split(g.digest().Render(), "\n") {
			if strings.Contains(l, "prover ") && !strings.Contains(l, "by prover") {
				return l
			}
		}
		return ""
	}
	if got, want := line(), "   2 +0:20   prover                 → running, session, 0.31 EUR"; got != want {
		t.Fatalf("the prover's step = %q, want %q", got, want)
	}
	exec(t, g.pg, `UPDATE tasks SET status = 'done', gate = '', spent_eur = 0.84, finished_at = now() WHERE id = 't-prove'`)
	if err := g.pg.SetAgentSummary(t.Context(), "t-prove", "Filed 4 proofs on main: 3 red, 1 green.\nThe green one is flagged."); err != nil {
		t.Fatal(err)
	}
	if got, want := line(), "   2 +0:20   prover                 → done, 0.84 EUR: Filed 4 proofs on main: 3 red, 1 green."; got != want {
		t.Fatalf("the ended prover's step = %q, want %q", got, want)
	}
}

// A row the console wrote for the project agent's own decision names the woken human with decider agent:
// the digest names factory-chat, as factoryd's rows for the same acts do, and a human's row names the human.
func TestTheDigestNamesTheProjectAgentsRowsAsTheChats(t *testing.T) {
	g := newDigest(t, 120, nil)
	g.event(60, kernel.EventCardRetried, "sebastian", map[string]any{"replacement": 9, "decider": "agent", "autonomy": "autonomous"})
	g.event(61, kernel.EventCardRetried, "sebastian", map[string]any{"replacement": 10, "decider": "member", "autonomy": "autonomous"})
	r := g.digest().Render()
	for _, want := range []string{"retried by factory-chat → as #9\n", "retried by sebastian   → as #10\n"} {
		if !strings.Contains(r, want) {
			t.Errorf("the steps =\n%s\nwant the line %q", r, want)
		}
	}
}
