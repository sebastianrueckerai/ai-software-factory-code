package factoryd

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// thinRig runs card under a test policy that names the label model for
// the thin-issue check at its default bound; ll is the gateway.
func thinRig(t *testing.T, card Task, ll *fakeLiteLLM) (*Runner, *fakeStore, *fakeObjectStore) {
	t.Helper()
	objects := &fakeObjectStore{}
	r, _, store := newTestRunner(t, card, newFakeKube(), objects)
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	r.supervisor.Timeline = r.timeline
	v := r.cfg.Policy()
	v.Document.Labels = map[string]policy.LabelStep{policy.PurposeThinIssue: {}}
	r.cfg.Policy = func() policy.Version { return v }
	return r, store, objects
}

func thinIssue(t *testing.T, r *Runner) string {
	t.Helper()
	val, err := execActivity(t, r, ActivityThinIssue, "t1")
	return getInto[string](t, val, err)
}

// wantThinQuestion is the thin-issue step's paragraph, its question
// last.
const wantThinQuestion = "You screen issues before a coding agent starts on them. An issue is thin when it reports a problem but gives the agent nothing " +
	"to reproduce or find it by: no steps to follow, no statement of what was expected against what happened, and no place in the product or code. " +
	"A feature, a plan, a chore or a version bump is never thin, and neither is a fault report that names its cause, its error text or its place. " +
	"Is this issue a thin fault report?"

// A thin issue, the label model's yes at 0.9 over the default 0.7: the
// check answers the fixed question to the author, with no chat call, and
// its step keeps who said so. The question is the step's paragraph, yes
// and no in that order, the state the card's issue.
func TestThinIssueAsksTheAuthorOfAThinIssue(t *testing.T) {
	ll := &fakeLiteLLM{labels: []string{`{"choice":"true","p":0.9}`}}
	card := sizingCard()
	card.Objective = "The page is broken\n\nIt does not work."
	r, _, objects := thinRig(t, card, ll)
	if got := thinIssue(t, r); got != thinIssueAsk {
		t.Fatalf("ask = %q, want %q", got, thinIssueAsk)
	}
	want := gateway.LabelIn{Question: wantThinQuestion, Choices: []gateway.Choice{
		{Name: "true", Means: "thin: it reports a fault and gives nothing to reproduce or find it by"},
		{Name: "false", Means: "not thin: anything else"},
	}, Input: json.RawMessage(`{"repository":"sf/r","issue":"The page is broken\n\nIt does not work."}`)}
	if len(ll.labelCalls) != 1 || !reflect.DeepEqual(ll.labelCalls[0], want) || ll.labelPurposes[0] != policy.PurposeThinIssue || len(ll.chats) != 0 {
		t.Fatalf("label calls %+v under %v, %d chat calls; want one %+v under thin-issue and no chat", ll.labelCalls, ll.labelPurposes, len(ll.chats), want)
	}
	step := timelineStep(t, objects, "t1", StepThinIssue)
	delete(step, "time")
	delete(step, "step")
	if want := map[string]any{"thin": true, "model": "label", "p": 0.9, "reason": "p 0.90"}; !reflect.DeepEqual(step, want) {
		t.Fatalf("thin-issue step %v, want %v", step, want)
	}
}

// A report that names its error is no thin issue: the label model's no at
// 0.95 asks nothing.
func TestThinIssueLetsAReproducibleIssueRun(t *testing.T) {
	r, _, objects := thinRig(t, sizingCard(), &fakeLiteLLM{labels: []string{`{"choice":"false","p":0.95}`}})
	if got := thinIssue(t, r); got != "" {
		t.Fatalf("ask = %q, want none", got)
	}
	if step := timelineStep(t, objects, "t1", StepThinIssue); step["thin"] != false || step["reason"] != "p 0.95" {
		t.Fatalf("thin-issue step %v, want not thin at 0.95", step)
	}
}

// A label below its bound never stands alone: the class's review model
// answers the same question, and the line names it and the label in
// words.
func TestThinIssueAsksTheChatModelBelowTheBound(t *testing.T) {
	ll := &fakeLiteLLM{labels: []string{`{"choice":"true","p":0.6}`}, arguments: []string{`{"thin":false}`}}
	r, _, objects := thinRig(t, sizingCard(), ll)
	if got := thinIssue(t, r); got != "" {
		t.Fatalf("ask = %q, want the chat model's no", got)
	}
	if step := timelineStep(t, objects, "t1", StepThinIssue); step["thin"] != false || step["model"] != "big" || step["p"] != 0.6 ||
		step["reason"] != "by big: label thin p 0.60 below 0.70" {
		t.Fatalf("thin-issue step %v, want not thin by big below the bound", step)
	}
	if len(ll.chats) != 1 || ll.purposes[0] != policy.PurposeThinIssue {
		t.Fatalf("chat calls %d under %v, want one under thin-issue", len(ll.chats), ll.purposes)
	}
}

// The check is recorded once and first: a retry answers from its step
// with no call, and a card that carries a pull request is not checked.
func TestThinIssueAnswersFromItsStep(t *testing.T) {
	ll := &fakeLiteLLM{labels: []string{`{"choice":"true","p":0.9}`}}
	r, _, _ := thinRig(t, sizingCard(), ll)
	for range 2 {
		if got := thinIssue(t, r); got != thinIssueAsk {
			t.Fatalf("ask = %q, want %q", got, thinIssueAsk)
		}
	}
	if len(ll.labelCalls) != 1 {
		t.Fatalf("%d label calls, want the first check's alone", len(ll.labelCalls))
	}
	carry := sizingCard()
	carry.CarryPR = 12
	ll = &fakeLiteLLM{}
	r, _, objects := thinRig(t, carry, ll)
	if got := thinIssue(t, r); got != "" || len(ll.labelCalls)+len(ll.chats) != 0 {
		t.Fatalf("a carried pull request's card: ask %q after %d calls, want none", got, len(ll.labelCalls)+len(ll.chats))
	}
	if step := timelineStep(t, objects, "t1", StepThinIssue); step["thin"] != false || step["reason"] != "the card carries pull request #12, whose work exists" {
		t.Fatalf("thin-issue step %v, want the carried pull request's", step)
	}
}

// A class that names no review model cannot answer the check below the
// bound: a standing label still decides, and a label under the bound
// lets the card run as filed at once, its step naming why.
func TestThinIssueWithoutAReviewModel(t *testing.T) {
	for _, tc := range []struct {
		label, ask, reason string
	}{
		{`{"choice":"true","p":0.9}`, thinIssueAsk, "p 0.90"},
		{`{"choice":"true","p":0.6}`, "", "the card's classes name no model for thin-issue, which answers below the label's bound"},
	} {
		ll := &fakeLiteLLM{labels: []string{tc.label}}
		r, _, objects := thinRig(t, sizingCard(), ll)
		v := r.cfg.Policy()
		coder := v.Document.Classes[policy.ClassCoder]
		coder.ReviewModel = ""
		v.Document.Classes = map[string]policy.Class{policy.ClassCoder: coder}
		r.cfg.Policy = func() policy.Version { return v }
		if got := thinIssue(t, r); got != tc.ask || len(ll.labelCalls) != 1 || len(ll.chats) != 0 {
			t.Fatalf("%s: ask %q after %d label and %d chat calls, want %q after one label call", tc.label, got, len(ll.labelCalls), len(ll.chats), tc.ask)
		}
		if step := timelineStep(t, objects, "t1", StepThinIssue); step["reason"] != tc.reason {
			t.Fatalf("%s: thin-issue step %v, want the reason %q", tc.label, step, tc.reason)
		}
	}
}

// An issue the label model cannot read whole is not sent to it: the
// chat model answers, and the label step says why.
func TestThinIssueOverTheLabelsBoundAsksTheChatModel(t *testing.T) {
	ll := &fakeLiteLLM{arguments: []string{`{"thin":false}`}}
	card := sizingCard()
	card.Objective = "The cache\n\n" + strings.Repeat("a log line ", 9000)
	r, _, objects := thinRig(t, card, ll)
	if got := thinIssue(t, r); got != "" {
		t.Fatalf("ask = %q, want the chat model's no", got)
	}
	if len(ll.labelCalls) != 0 || len(ll.chats) != 1 {
		t.Fatalf("%d label and %d chat calls, want the chat model's one", len(ll.labelCalls), len(ll.chats))
	}
	if step := timelineStep(t, objects, "t1", StepLabel); step["model"] != "big" ||
		step["outcome"] != "label not asked: the request is over 98304 bytes, the most the label model reads" {
		t.Fatalf("label step %v, want big answering for the request's size", step)
	}
}

// A chat call that fails on its rung's two tries is retried by the
// activity: the failed attempt records no label step, so the retry's is
// the card's one.
func TestThinIssueRetryRecordsOneLabelStep(t *testing.T) {
	ll := &fakeLiteLLM{labels: []string{`{"choice":"true","p":0.6}`, `{"choice":"true","p":0.6}`}, statuses: []int{http.StatusBadRequest, http.StatusBadRequest}, arguments: []string{"", "", `{"thin":false}`}}
	r, _, _ := thinRig(t, sizingCard(), ll)
	if _, err := execActivity(t, r, ActivityThinIssue, "t1"); err == nil {
		t.Fatal("the first attempt answered, want the chat call's failure")
	}
	if got := thinIssue(t, r); got != "" {
		t.Fatalf("ask = %q, want the chat model's no", got)
	}
	var labels []map[string]any
	for _, l := range timelineLines(t, r, "t1") {
		if l["step"] == StepLabel {
			labels = append(labels, l)
		}
	}
	if len(labels) != 1 || labels[0]["outcome"] != "label thin p 0.60 below 0.70" {
		t.Fatalf("label steps %v, want the retry's one", labels)
	}
}

// A check whose every rung gives no yes or no lets the card run as filed
// and files the step's repair card for a human, which its step names.
func TestThinIssueWithNoAnswerFilesTheRepairCard(t *testing.T) {
	ll := &fakeLiteLLM{labels: []string{`{"choice":"true","p":0.6}`}, content: "it is thin"}
	r, store, objects := thinRig(t, sizingCard(), ll)
	if got := thinIssue(t, r); got != "" {
		t.Fatalf("ask = %q, want the card to run as filed", got)
	}
	want := "the check's answer is no yes or no: step thin-issue on card t1: no answer of its shape after 3 calls, the last on premium: answered in text, not through the answer tool; " +
		"a human card asks for the step's repair"
	if step := timelineStep(t, objects, "t1", StepThinIssue); step["thin"] != false || step["reason"] != want {
		t.Fatalf("thin-issue step %v, want the reason %q", step, want)
	}
	var repairs []Task
	for _, k := range store.tasks {
		if k.Source == SourceAnswerRepair {
			repairs = append(repairs, k)
		}
	}
	if len(repairs) != 1 || !strings.HasPrefix(repairs[0].Objective, "Fix the thin-issue step's answers, then close this card\n\n") ||
		!strings.Contains(repairs[0].Objective, "Meanwhile each issue runs as filed, its author not asked how to reproduce its fault.") {
		t.Fatalf("repair cards %+v, want the thin-issue step's one", repairs)
	}
}
