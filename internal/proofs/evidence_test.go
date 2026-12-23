package proofs_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// chat is the check-in's model: it answers each call with the next scripted response and keeps what it was asked.
type chat struct {
	mu      sync.Mutex
	answers []factoryd.CheckinResponse
	gots    []factoryd.CheckinRequest
}

func (c *chat) Call(_ context.Context, _, _ string, in factoryd.CheckinRequest) (factoryd.CheckinResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gots = append(c.gots, in)
	if len(c.gots) > len(c.answers) {
		return factoryd.CheckinResponse{}, errors.New("provider refused")
	}
	return c.answers[len(c.gots)-1], nil
}

func (c *chat) inputs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, g := range c.gots {
		out = append(out, g.Input)
	}
	return out
}

// liveWorkflows is a workflow client whose every task runs and which takes any signal.
type liveWorkflows struct{ factoryd.Workflows }

func (liveWorkflows) Alive(context.Context, string) (bool, error) { return true, nil }
func (liveWorkflows) Signal(context.Context, string, string, activityio.TaskSignal) error {
	return nil
}
func (liveWorkflows) Reopen(context.Context, string, string, activityio.TaskSignal) error { return nil }

const reviewFinding = "TasksByPR is undefined"

// checkinRig is a card at its session cap with one review finding open on its head, whose pull request holds
// a.go and b.go and whose main holds a.go, with the check-in model ch. The first rung of the ladder judges it.
type checkinRig struct {
	*rig
	ch             *chat
	id, head, main string
}

func newCheckinRig(t *testing.T, ch *chat, findings ...string) *checkinRig {
	if len(findings) == 0 {
		findings = []string{reviewFinding}
	}
	t.Helper()
	r := newRig(t, false)
	r.cfg.Workflows = liveWorkflows{}
	r.build()
	r.runner.Checkin = ch
	ctx := context.Background()
	r.fj.Commit(r.repo, "main", "main's a", map[string]string{"a.go": "package a\n\nfunc Sym() {}\n"})
	head := r.fj.Commit(r.repo, "card", "the card's b", map[string]string{"a.go": "package a\n\nfunc Sym() {}\n", "b.go": "package a\nvar _ = Sym\nvar onlyHead = 0\n"})
	// the store outlives the rig and holds one task per pull request number: take the number of the rig
	for r.fj.AddIssue(r.repo, r.fj.BotUser, "filler", "").Number < 100+r.n {
	}
	pr := r.fj.AddPull(r.repo, r.repo, "card", "main", r.fj.BotUser, "the card")
	g := &checkinRig{rig: r, ch: ch, id: "c-" + r.task, head: head, main: r.fj.Branch(r.repo, "main")}
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: g.id, Kind: "agent", Track: "direct", Status: "running", Repository: r.repo, Objective: "x",
		IssueNumber: pr.Number, PRNumber: pr.Number, Process: "maintenance", RequiredCapabilities: []string{"coder"}, BudgetEUR: 5, SHA: head}); err != nil {
		t.Fatal(err)
	}
	r.fj.AddStatus(r.repo, head, "ci / check", "success")
	if err := r.f.CreateCommitStatus(ctx, "sf", "repo", head, forge.CommitStatus{State: "success", Context: "pr / test", Description: "TestSlugTrims passed."}); err != nil {
		t.Fatal(err)
	}
	for _, e := range []kernel.Event{
		{Kind: kernel.EventGateHead, Detail: map[string]any{"gate": gateresults.GateMerge, "head": head}},
		{Kind: kernel.EventModelReview, Detail: map[string]any{"commit": head, "round": 1, "reviewed": true, "verdict": "concerns"}},
	} {
		e.Repository, e.TaskID, e.IssueNumber, e.Actor, e.Via = r.repo, g.id, pr.Number, kernel.FactoryDecider, kernel.ViaFactoryd
		if _, err := r.pg.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	tl := &factoryd.Timeline{Objects: r.objects, Events: r.pg, Store: r.pg}
	if err := tl.Append(ctx, g.id, "model_review", map[string]any{"commit": head, "verdict": "concerns", "findings": findings}); err != nil {
		t.Fatal(err)
	}
	return g
}

// climb opens the trip of the session cap and returns the steps of its case once rung 1's has ended.
func (g *checkinRig) climb(t *testing.T) []cases.CaseStep {
	t.Helper()
	in := cases.Stop{Reason: "the session cap", Kind: casekinds.CaseSessionCap}.Input()
	in.TaskID, in.Head = g.id, g.head
	val, err := g.activity(context.Background(), stepnames.ActivityOpenTrip, in)
	if err != nil {
		t.Fatal(err)
	}
	var out cases.TripOutcome
	if err := val.Get(&out); err != nil {
		t.Fatal(err)
	}
	var steps []cases.CaseStep
	await(t, "rung 1's step to end", func() bool {
		steps, _ = g.pg.CaseSteps(context.Background(), out.CaseID)
		c, _ := g.pg.CaseByID(context.Background(), out.CaseID)
		return len(steps) > 1 && steps[len(steps)-1].EndedAt != nil && c.Status == cases.CaseResolved
	})
	return steps
}

// extendWith is the rung's answer that refutes the findings given and extends the card by a session, which
// resolves the case.
func extendWith(refutations ...map[string]any) factoryd.CheckinResponse {
	args := map[string]any{
		"decision": "extend", "reason_kind": "gate_stop", "note": "go on", "draw": map[string]any{"sessions": 1, "money": true},
		"recommendation": map[string]any{"action": "successor", "grounds": "one more session would do"}}
	if len(refutations) > 0 {
		args["refutations"] = refutations
	}
	return factoryd.CheckinResponse{ToolName: factoryd.CheckinAnswerTool, ToolArgs: args}
}

// refuting is the refutation of the finding finding on the evidence ev.
func refuting(finding string, ev ...any) map[string]any {
	return map[string]any{"finding": carddigest.FindingID(finding), "evidence": ev, "why": "the evidence settles it"}
}

// refuteReview is the answer that refutes the one review finding on the evidence ev.
func refuteReview(ev ...any) factoryd.CheckinResponse {
	return extendWith(refuting(reviewFinding, ev...))
}

// Rung 1 reads a refutation's evidence in the card's checkout by the rules the pod reads the clone with. A
// refutation whose evidence or why is not whole, and each claim of absence the ref contradicts, is refused by
// name, and the refusal comes back to the model with the claim's repair.
func TestRung1ReadsFileEvidenceInTheCheckout(t *testing.T) {
	line := map[string]any{"kind": "line", "path": "b.go", "line": 2.0, "ref": "head"}
	for _, c := range []struct {
		name     string
		evidence []any
		// out is the evidence the refutation keeps, or refusal the line the repair call ends in; %h and %m are the
		// short commits of the head and of main.
		out, refusal string
	}{
		{"a line at the head", []any{line}, "b.go:2 at head %h: var _ = Sym", ""},
		{"a text no line of main holds", []any{map[string]any{"kind": "text_absent", "text": "onlyHead", "ref": "main"}}, `no line of the tree at main %m holds "onlyHead" as a whole word`, ""},
		{"a path the head holds", []any{map[string]any{"kind": "absent", "path": "a.go", "ref": "head"}}, "", "a.go is at head %h: a file"},
		{"a line past the file's end", []any{map[string]any{"kind": "line", "path": "a.go", "line": 9.0, "ref": "head"}}, "", "a.go has 3 lines at head %h, not 9"},
		{"a check the head lacks", []any{map[string]any{"kind": "check", "check": "pr / lint"}}, "", `the head %h holds no check named "pr / lint"; its checks are ci / check and pr / test`},
		{"no kind", []any{map[string]any{"path": "b.go", "line": 2.0, "ref": "head"}}, "", "`evidence` names the kind \"\""},
		{"a line with no path", []any{map[string]any{"kind": "line", "line": 2.0, "ref": "head"}}, "", "`evidence` names no `path`"},
		{"line 0", []any{map[string]any{"kind": "line", "path": "b.go", "line": 0.0, "ref": "head"}}, "", "`evidence` names `line` 0"},
		{"a commit as the ref", []any{map[string]any{"kind": "line", "path": "b.go", "line": 2.0, "ref": "abc1234"}}, "", "`evidence` names `ref` \"abc1234\""},
		{"a text_absent with no text", []any{map[string]any{"kind": "text_absent", "ref": "main"}}, "", "`evidence` names no `text`"},
		{"a path outside the repository", []any{map[string]any{"kind": "absent", "path": "../b.go", "ref": "head"}}, "", `the ` + "`path`" + ` "../b.go", which is no path inside the repository`},
		{"evidence that is not one object", []any{"b.go:2"}, "", "`evidence` is not one object"},
		{"no evidence", []any{}, "", "a refutation carries the evidence that shows the finding wrong"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ch := &chat{}
			g := newCheckinRig(t, ch)
			sub := strings.NewReplacer("%h", g.head[:7], "%m", g.main[:7])
			ch.answers = []factoryd.CheckinResponse{refuteReview(c.evidence...), extendWith()}
			steps := g.climb(t)
			inputs := ch.inputs()
			if c.refusal != "" {
				if len(inputs) != 2 || !strings.Contains(inputs[1], sub.Replace(c.refusal)) {
					t.Fatalf("the model was asked %d times, the repair call %q; want a repair call holding %q", len(inputs), inputs[len(inputs)-1], sub.Replace(c.refusal))
				}
				return
			}
			did := steps[len(steps)-1].Did
			if len(inputs) != 1 || len(did) == 0 || did[0].Args["evidence"] != sub.Replace(c.out) {
				t.Fatalf("calls %d, did %+v; want one call and the refutation kept on %q", len(inputs), did, sub.Replace(c.out))
			}
		})
	}
}

// A refutation takes no finding out of the next session's work: the review rules on it, so the session's note
// leads with every finding of the facts, the first as its one job, and the refutation lands on the card's
// timeline as one finding_answer step by the check-in, with the line code read.
func TestARefutationTakesNoFindingOutOfTheNextSession(t *testing.T) {
	ch := &chat{}
	a, b, c := "the handler leaks the client", "the log names no user", "the test is slow"
	g := newCheckinRig(t, ch, a, b, c)
	ch.answers = []factoryd.CheckinResponse{extendWith(refuting(a, map[string]any{"kind": "line", "path": "b.go", "line": 2.0, "ref": "head"}))}
	steps := g.climb(t)
	want := "Your one job: " + a + "\nThen, in order:\n- " + b + "\n- " + c + "\n\ngo on"
	if got := steps[len(steps)-1].Grounds; got != want {
		t.Fatalf("the session's note = %q, want %q", got, want)
	}
	tl, err := g.objects.Get(context.Background(), "sessions/"+g.id+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var stored []factoryd.FindingAnswerStep
	for _, l := range strings.Split(string(tl), "\n") {
		var s struct {
			Step string `json:"step"`
			factoryd.FindingAnswerStep
		}
		if json.Unmarshal([]byte(l), &s) == nil && s.Step == factoryd.StepFindingAnswer {
			stored = append(stored, s.FindingAnswerStep)
		}
	}
	read := "b.go:2 at head " + g.head[:7] + ": var _ = Sym"
	if len(stored) != 1 || stored[0].Finding != carddigest.FindingID(a) || stored[0].Text != a || stored[0].Answer != factoryd.FindingRefuted ||
		stored[0].By != kernel.CheckinDecider || !slices.Equal(stored[0].Read, []string{read}) {
		t.Fatalf("finding answers %+v; want one refutation of %q by the check-in with the line %q", stored, a, read)
	}
}

// A check is read from Forgejo at the call: a read that fails refuses the citation, and the repair call says so.
func TestRung1RefusesACheckWhenForgejoCannotBeRead(t *testing.T) {
	ch := &chat{}
	g := newCheckinRig(t, ch)
	ch.answers = []factoryd.CheckinResponse{refuteReview(map[string]any{"kind": "check", "check": "pr / test"}), extendWith()}
	status := "GET /api/v1/repos/sf/repo/commits/" + g.head + "/status"
	g.fj.Before(status, func(n int) {
		if n == 2 {
			g.fj.FailTimes(status, 1, 500, `{"message":"boom"}`)
		}
	})
	g.climb(t)
	inputs := ch.inputs()
	if len(inputs) != 2 || !strings.Contains(inputs[1], "cites no check that the head holds") || !strings.Contains(inputs[1], "boom") {
		t.Fatalf("the model was asked %d times, the repair call %q; want a repair call that names the failed read", len(inputs), inputs[len(inputs)-1])
	}
}
