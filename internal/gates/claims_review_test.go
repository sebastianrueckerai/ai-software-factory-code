package gates_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g8normal is the gate results a review reads: the change is of the normal
// class and needs a person's approval.
func g8normal() factoryd.GateResults {
	return factoryd.GateResults{Policy: factoryd.PolicyGate{Class: "normal", Outcome: policy.OutcomeRequiresApproval}}
}

func TestTheReviewDropsAFindingTheRepositoryContradictsAndTurnsTheVerdict(t *testing.T) {
	r := newRig(t, nil)
	// the diff defines Sym; the review falsely claims it is defined nowhere
	// zmany.go sorts after sym.go, so its 250 mentions of Sym sit past
	// the grep's 200-hit cap and the declaration stays among the hits
	head := r.fj.Commit(repoFull, "card", "define Sym", map[string]string{"sym.go": "package x\n\nfunc Sym() {}\n",
		"zmany.go": "package x\n\n" + strings.Repeat("// Sym\n", 250)})
	r.gateway.answer(`{"verdict":"concerns","summary":"Sym is missing","findings":["sym.go: Sym is never defined"],"claims":[{"finding":0,"kind":"undefined","symbol":"Sym"}],"strict_improvement":false}`)
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), head, g8normal(), []factoryd.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "approve" || rv.TurnedFrom != "concerns" || len(rv.Findings) != 0 || len(rv.Claims) != 0 {
		t.Fatalf("review = %+v, want the false finding dropped and the concerns turned", rv)
	}
	want := factoryd.Dropped{Finding: "sym.go: Sym is never defined", Kind: factoryd.ClaimUndefined, Symbol: "Sym", Evidence: "sym.go:3 at head: func Sym() {}"}
	if len(rv.Dropped) != 1 || rv.Dropped[0] != want {
		t.Fatalf("dropped = %+v, want %+v", rv.Dropped, want)
	}
	step := r.timelineStep("model_review")
	if step["verdict"] != "approve" || step["turned_from"] != "concerns" {
		t.Fatalf("model_review step = %v, want the turn on record", step)
	}
	if d, _ := step["dropped"].([]any); len(d) != 1 {
		t.Fatalf("model_review step = %v, want the drop on record", step)
	}
	cm := r.comments()
	if len(cm) != 1 || !strings.Contains(cm[0], "Dropped by code, the repository contradicts it (sym.go:3 at head: func Sym() {}): sym.go: Sym is never defined") ||
		!strings.Contains(cm[0], "the model's own verdict was **concerns**") {
		t.Fatalf("comments = %q", cm)
	}
}

func TestTheReviewKeepsAFindingItsClaimCannotBeCheckedAgainst(t *testing.T) {
	r := newRig(t, nil)
	r.fj.FailTimes("GET /"+repoFull+".git/info/refs", 1, 500, "down")
	r.gateway.answer(`{"verdict":"concerns","summary":"s","findings":["sym.go: Sym is never defined"],"claims":[{"finding":0,"kind":"undefined","symbol":"Sym"}],"strict_improvement":false}`)
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, g8normal(), []factoryd.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rv.Findings) != 1 || len(rv.Dropped) != 0 || len(rv.Claims) != 0 || rv.Verdict != "concerns" || rv.TurnedFrom != "" {
		t.Fatalf("review = %+v, want the finding kept, the claims spent and the verdict standing", rv)
	}
}

// g8claimLine is a test-outcome claim's pod report: the run of the claim's
// fixed argv on the head.

func TestARefutedTestClaimCannotHoldTheReview(t *testing.T) {
	r, c := g8podRig(t, nil)
	r.gateway.answer(`{"verdict":"concerns","summary":"the untouched tests still fail","findings":["internal/x: TestY, TestZ and TestW still fail at head","internal/x: TestV fails at the base"],"claims":[
		{"finding":0,"kind":"test","symbol":"TestY","package":"internal/x","ref":"head","outcome":"fail"},
		{"finding":0,"kind":"test","symbol":"TestZ","package":"internal/x","ref":"head","outcome":"fail"},
		{"finding":0,"kind":"test","symbol":"TestW","package":"internal/x","ref":"head","outcome":"fail"},
		{"finding":1,"kind":"test","symbol":"TestV","package":"internal/x","ref":"base","outcome":"fail"}],"strict_improvement":false}`)
	for range 4 {
		c.script(g8reports(0, "ok  \tinternal/x\t0.01s"))
	}
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, g8normal(), []factoryd.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "approve" || rv.TurnedFrom != "concerns" || len(rv.Findings) != 0 || len(rv.Dropped) != 2 {
		t.Fatalf("review = %+v, want both findings dropped and the concerns turned", rv)
	}
	for _, name := range []string{"TestY", "TestZ", "TestW"} {
		ev := "go test -run " + name + " internal/x at head (" + r.head + "): exit 0, the test did not fail:"
		if !strings.Contains(rv.Dropped[0].Evidence, ev) {
			t.Fatalf("drop evidence = %q, want %s's run named", rv.Dropped[0].Evidence, name)
		}
	}
	if c.created() != 4 {
		t.Fatalf("pods = %d, want one settling run a kept claim", c.created())
	}
	// a base claim's pod checks out the task's stamped base and overlays
	// the claimed package's tests over it
	spec := c.spec(3)
	for _, want := range []string{
		`{"name":"CHECKOUT_SHA","value":"` + r.base + `"}`,
		`{"name":"OVERLAY_PKG","value":"internal/x"}`,
		`{"name":"REPRO_ARGV","value":"[\"go\",\"test\",\"-count=1\",\"-timeout\",\"0\",\"-run\",\"^TestV$\",\"./internal/x\"]"}`,
	} {
		if !strings.Contains(spec, want) {
			t.Fatalf("base pod spec lacks %s: %s", want, spec)
		}
	}
	if !strings.Contains(rv.Dropped[1].Evidence, "at base ("+r.base+"): exit 0, the test did not fail") {
		t.Fatalf("base drop evidence = %q, want the run at the stamped base", rv.Dropped[1].Evidence)
	}
	// the head pod runs the claim's fixed argv, no shell, at the head
	spec = c.spec(1)
	for _, want := range []string{
		`{"name":"REPRO_ARGV","value":"[\"go\",\"test\",\"-count=1\",\"-timeout\",\"0\",\"-run\",\"^TestZ$\",\"./internal/x\"]"}`,
		`{"name":"REPO_SHA","value":"` + r.head + `"}`,
	} {
		if !strings.Contains(spec, want) {
			t.Fatalf("pod spec lacks %s: %s", want, spec)
		}
	}
	if strings.Contains(spec, "REPRO_COMMAND") {
		t.Fatalf("pod spec carries a shell command: %s", spec)
	}
}

func TestAnUnsettledTestClaimIsCarriedToTheNextRoundAndSettledThere(t *testing.T) {
	r, c := g8podRig(t, nil)
	r.gateway.answer(
		`{"verdict":"concerns","summary":"the untouched tests still fail","findings":["internal/x: TestY still fails at head"],"claims":[{"finding":0,"kind":"test","symbol":"TestY","package":"internal/x","ref":"head","outcome":"fail"}],"strict_improvement":false}`,
		`{"verdict":"concerns","summary":"still","findings":["internal/x: TestY still fails at head"],"claims":[{"finding":0,"kind":"test","symbol":"TestY","package":"internal/x","ref":"head","outcome":"fail"}],"strict_improvement":false}`)
	// round one: the run settles nothing (the named test is not there),
	// so the claim rides the review to the next round
	c.script(g8reports(0, "ok  \tinternal/x\t0.01s [no tests to run]"))
	first, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, g8normal(), []factoryd.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if first.Verdict != "concerns" || len(first.Findings) != 1 || len(first.Unsettled) != 1 || len(first.Pending) != 1 {
		t.Fatalf("round one = %+v, want the finding kept, unsettled, and the claim carried", first)
	}
	if want := (factoryd.PendingClaim{Claim: factoryd.Claim{Finding: 0, Kind: factoryd.ClaimTestOutcome, Symbol: "TestY", Package: "internal/x", Ref: factoryd.RefHead, Outcome: factoryd.OutcomeFail}, Finding: "internal/x: TestY still fails at head"}); first.Pending[0] != want {
		t.Fatalf("pending = %+v, want %+v", first.Pending[0], want)
	}
	if u := first.Unsettled[0]; !strings.HasPrefix(u, "internal/x: TestY still fails at head: TestY in internal/x at head is unsettled: no such test at that ref") {
		t.Fatalf("unsettled = %q", u)
	}
	cm := r.comments()
	if len(cm) != 1 || !strings.Contains(cm[0], "Not settled by a run: internal/x: TestY still fails at head") {
		t.Fatalf("comments = %q", cm)
	}

	// round two on a new head: the carried claim runs before the model
	// call and refutes the re-filed finding; the cache answers the
	// re-filed claim, so the round runs one pod in all
	head2 := r.fj.Commit(repoFull, "card", "more work", map[string]string{"y.go": "package x\n"})
	c.script(g8reports(0, "ok  \tinternal/x\t0.01s"))
	second, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), head2, g8normal(), []factoryd.Review{first}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if second.Verdict != "approve" || second.TurnedFrom != "concerns" || len(second.Findings) != 0 || len(second.Dropped) != 1 || len(second.Pending) != 0 {
		t.Fatalf("round two = %+v, want the re-filed finding dropped on the carried run and the concerns turned", second)
	}
	if ev := second.Dropped[0].Evidence; !strings.HasPrefix(ev, "go test -run TestY internal/x at head ("+head2+"): exit 0, the test did not fail:") {
		t.Fatalf("drop evidence = %q, want the carried run's", ev)
	}
	if c.created() != 2 {
		t.Fatalf("pods = %d, want one a round: the carried run, the re-filed claim answered from it", c.created())
	}
	// the round-two input carries what the carried run showed, and no
	// pending claims
	var in struct {
		CarriedRuns []map[string]any `json:"carried_runs"`
		Pending     []any            `json:"pending"`
	}
	calls := r.gateway.asked()
	if len(calls) != 2 {
		t.Fatalf("model calls = %d, want one a round", len(calls))
	}
	if err := json.Unmarshal([]byte(calls[1].user), &in); err != nil {
		t.Fatal(err)
	}
	if len(in.CarriedRuns) != 1 || len(in.Pending) != 0 {
		t.Fatalf("round-two input carried %v pending %v, want the one carried run and no pending", in.CarriedRuns, in.Pending)
	}
	if out, _ := in.CarriedRuns[0]["outcome"].(string); !strings.HasPrefix(out, "go test -run TestY internal/x at head ("+head2+"): exit 0") {
		t.Fatalf("carried outcome = %q", out)
	}
}

// A run that shows the outcome a claim asserts upholds the finding: it
// stays, with the run's own words on the review for the check-in to read.

// A sandbox that cannot start fails every claim's run: each finding stays,
// unsettled with the scrubbed reason, and its claim is carried.
func TestAReviewKeepsItsFindingsWhenTheSandboxCannotStart(t *testing.T) {
	r, c := g8podRig(t, nil)
	r.fj.FailTimes("POST /api/v1/users/"+r.fj.BotUser+"/tokens", 1, 500, "down")
	r.gateway.answer(`{"verdict":"concerns","summary":"s","findings":["internal/x: TestY fails at head"],"claims":[
		{"finding":0,"kind":"test","symbol":"TestY","package":"internal/x","ref":"head","outcome":"fail"}],"strict_improvement":false}`)
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, g8normal(), []factoryd.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rv.Findings) != 1 || len(rv.Dropped) != 0 || len(rv.Pending) != 1 || !strings.Contains(rv.Unsettled[0], "could not be run") {
		t.Fatalf("review = %+v, want the finding kept, unsettled, and the claim carried", rv)
	}
	if strings.Contains(rv.Unsettled[0], "gw-token") {
		t.Errorf("unsettled names the gateway token: %q", rv.Unsettled[0])
	}
	if c.created() != 0 {
		t.Fatalf("pods = %d, want none without a sandbox", c.created())
	}
}

// The head lacks a symbol on purpose when the diff removes its declaration: main's
// declaration and uses contradict nothing, so the finding stands.
func TestAClaimWhoseSymbolTheDiffRemovesIsNotContradictedByMain(t *testing.T) {
	r := newRig(t, nil)
	r.fj.Commit(repoFull, "main", "hold Gone", map[string]string{"gone.go": "package x\n\nfunc Gone() {}\n"})
	head := r.fj.Commit(repoFull, "card2", "the head lacks Gone on purpose", map[string]string{"gone.go": "package x\n"})
	pr := r.fj.AddPull(repoFull, repoFull, "card2", "main", r.fj.BotUser, "the removal").Number
	r.gateway.answer(`{"verdict":"concerns","summary":"Gone is missing","findings":["gone.go: Gone is never defined"],"claims":[{"finding":0,"kind":"undefined","symbol":"Gone"}],"strict_improvement":false}`)
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, factoryd.PullRequest{Number: pr, URL: r.fj.URL + "/" + repoFull + "/pulls/" + fmt.Sprint(pr)}, head, g8normal(), []factoryd.Review(nil), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rv.Findings) != 1 || len(rv.Dropped) != 0 || len(rv.Claims) != 0 || rv.Verdict != "concerns" {
		t.Fatalf("review = %+v, want the finding kept: main's Gone contradicts nothing the diff did not remove", rv)
	}
}
