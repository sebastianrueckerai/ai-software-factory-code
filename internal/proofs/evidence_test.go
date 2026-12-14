package proofs_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
func (liveWorkflows) Signal(context.Context, string, string, factoryd.TaskSignal) error {
	return nil
}
func (liveWorkflows) Reopen(context.Context, string, string, factoryd.TaskSignal) error { return nil }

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
		{Kind: factoryd.EventGateHead, Detail: map[string]any{"gate": factoryd.GateMerge, "head": head}},
		{Kind: factoryd.EventModelReview, Detail: map[string]any{"commit": head, "round": 1, "reviewed": true, "verdict": "concerns"}},
	} {
		e.Repository, e.TaskID, e.IssueNumber, e.Actor, e.Via = r.repo, g.id, pr.Number, factoryd.FactoryDecider, factoryd.ViaFactoryd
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
func (g *checkinRig) climb(t *testing.T) []factoryd.CaseStep {
	t.Helper()
	in := factoryd.Stop{Reason: "the session cap", Kind: factoryd.CaseSessionCap}.Input()
	in.TaskID, in.Head = g.id, g.head
	val, err := g.activity(context.Background(), factoryd.ActivityOpenTrip, in)
	if err != nil {
		t.Fatal(err)
	}
	var out factoryd.TripOutcome
	if err := val.Get(&out); err != nil {
		t.Fatal(err)
	}
	var steps []factoryd.CaseStep
	await(t, "rung 1's step to end", func() bool {
		steps, _ = g.pg.CaseSteps(context.Background(), out.CaseID)
		c, _ := g.pg.CaseByID(context.Background(), out.CaseID)
		return len(steps) > 1 && steps[len(steps)-1].EndedAt != nil && c.Status == factoryd.CaseResolved
	})
	return steps
}

// confirmed is a verdict that keeps its finding and needs no evidence.
var confirmed = map[string]any{"verdict": "confirmed"}

// extendWith is the rung's answer that gives each finding its verdict and extends the card by a session, which
// resolves the case.
func extendWith(verdicts map[string]any) factoryd.CheckinResponse {
	return factoryd.CheckinResponse{ToolName: factoryd.CheckinAnswerTool, ToolArgs: map[string]any{
		"decision": "extend", "reason_kind": "gate_stop", "note": "go on", "draw": map[string]any{"sessions": 1, "money": true},
		"verdicts":       verdicts,
		"recommendation": map[string]any{"action": "successor", "grounds": "one more session would do"}}}
}

// verdictOn is the answer that gives verdict v on the one review finding.
func verdictOn(v map[string]any) factoryd.CheckinResponse {
	return extendWith(map[string]any{factoryd.FindingID(reviewFinding): v})
}

func dropped(ev map[string]any) map[string]any {
	return map[string]any{"verdict": "dropped", "evidence": ev, "why": "the evidence settles it"}
}

// Rung 1 reads a verdict's evidence in the card's checkout by the rules the pod reads the clone with. Each claim
// of absence is refused by name when the ref holds what the evidence says is absent, and the refusal comes back
// to the model with the claim's repair.
func TestRung1ReadsFileEvidenceInTheCheckout(t *testing.T) {
	for _, c := range []struct {
		name string
		ev   map[string]any
		// out is the evidence the verdict keeps, or refusal the line the repair call ends in; %h and %m are the
		// short commits of the head and of main.
		out, refusal string
	}{
		{"a line at the head", map[string]any{"kind": "line", "path": "b.go", "line": 2.0, "ref": "head"}, "b.go:2 at head %h: var _ = Sym", ""},
		{"a path the head lacks", map[string]any{"kind": "absent", "path": "c.go", "ref": "head"}, "c.go is absent at head %h", ""},
		{"a text no line of main holds", map[string]any{"kind": "text_absent", "text": "onlyHead", "ref": "main"}, `no line of the tree at main %m holds "onlyHead" as a whole word`, ""},
		{"a text no line of a file holds", map[string]any{"kind": "text_absent", "path": "a.go", "text": "onlyHead", "ref": "head"}, `no line of a.go at head %h holds "onlyHead" as a whole word`, ""},
		{"a part of a word", map[string]any{"kind": "text_absent", "text": "only", "ref": "head"}, `no line of the tree at head %h holds "only" as a whole word`, ""},
		{"a path the head holds", map[string]any{"kind": "absent", "path": "a.go", "ref": "head"}, "", "a.go is at head %h: a file"},
		{"a text a line holds", map[string]any{"kind": "text_absent", "text": "onlyHead", "ref": "head"}, "", `a line at head %h holds "onlyHead": b.go:3:var onlyHead = 0`},
		{"a text a line of the file holds", map[string]any{"kind": "text_absent", "path": "b.go", "text": "onlyHead", "ref": "head"}, "", `a line of b.go at head %h holds "onlyHead"`},
		{"a line past the file's end", map[string]any{"kind": "line", "path": "a.go", "line": 9.0, "ref": "head"}, "", "a.go has 3 lines at head %h, not 9"},
		{"a check at the head", map[string]any{"kind": "check", "check": "pr / test"}, `check "pr / test" at %h: success, TestSlugTrims passed`, ""},
		{"a check by another case keeps its own name", map[string]any{"kind": "check", "check": "CI / CHECK"}, `check "ci / check" at %h: success`, ""},
		{"a check the head lacks", map[string]any{"kind": "check", "check": "pr / lint"}, "", `the head %h holds no check named "pr / lint"; its checks are ci / check and pr / test`},
		{"a file the ref lacks", map[string]any{"kind": "line", "path": "c.go", "line": 1.0, "ref": "head"}, "", "c.go is no file at head %h"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ch := &chat{}
			g := newCheckinRig(t, ch)
			sub := strings.NewReplacer("%h", g.head[:7], "%m", g.main[:7])
			ch.answers = []factoryd.CheckinResponse{verdictOn(dropped(c.ev)), verdictOn(confirmed)}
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
				t.Fatalf("calls %d, did %+v; want one call and the verdict kept on %q", len(inputs), did, sub.Replace(c.out))
			}
		})
	}
}

// A cited line before the first is refused by name, never read.
func TestRung1RefusesACitedLineBeforeTheFirst(t *testing.T) {
	ch := &chat{}
	g := newCheckinRig(t, ch)
	ch.answers = []factoryd.CheckinResponse{
		verdictOn(dropped(map[string]any{"kind": "line", "path": "b.go", "line": -1.0, "ref": "head"})),
		verdictOn(confirmed)}
	g.climb(t)
	if inputs := ch.inputs(); len(inputs) != 2 || !strings.Contains(inputs[1], "A line number starts at 1") {
		t.Fatalf("calls %q; want the line refused as a shape fault", inputs)
	}
}

// Only a drop takes a finding out of the next session's work. A remark is a note on a finding that still stands,
// so the session keeps it as a confirmed one: the session's note leads with the findings that stay, the first as
// its one job.
func TestOnlyADropTakesAFindingOutOfTheNextSession(t *testing.T) {
	ch := &chat{}
	a, b, c := "the handler leaks the client", "the log names no user", "the test is slow"
	g := newCheckinRig(t, ch, a, b, c)
	ch.answers = []factoryd.CheckinResponse{extendWith(map[string]any{
		factoryd.FindingID(a): dropped(map[string]any{"kind": "absent", "path": "c.go", "ref": "head"}),
		factoryd.FindingID(b): confirmed,
		factoryd.FindingID(c): map[string]any{"verdict": "remark", "why": "a style preference"}})}
	steps := g.climb(t)
	want := "Your one job: " + b + "\nThen, in order:\n- " + c + "\n\ngo on"
	if got := steps[len(steps)-1].Grounds; got != want {
		t.Fatalf("the session's note = %q, want %q", got, want)
	}
}

// A check is read from Forgejo at the call: a read that fails refuses the citation, and the repair call says so.
func TestRung1RefusesACheckWhenForgejoCannotBeRead(t *testing.T) {
	ch := &chat{}
	g := newCheckinRig(t, ch)
	ch.answers = []factoryd.CheckinResponse{verdictOn(dropped(map[string]any{"kind": "check", "check": "pr / test"})), verdictOn(confirmed)}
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
