package factoryd

import (
	"encoding/json"
	"strings"
	"testing"
)

// A failed card's poke is made from the reason its issue comment carries:
// Finish records it on the task_ended event, and the poke names it without
// the gate's code word, "policy", within a notice's 160 characters (155).
func TestFinishRecordsTheIssueCommentsReason(t *testing.T) {
	fj := &prForgejo{labels: map[int64][]string{4: {"agent", "state/running"}}}
	task := prTask
	task.Kind = "agent"
	r, _, objects := newActivityRunner(t, task, fj)
	reason := "policy: policy version 669: risk class forbidden is forbidden to agents: .forgejo/workflows/ci.yml, .forgejo/workflows/pr.yml"
	if _, err := execActivity(t, r, ActivityFinish, "t1", "failed", reason); err != nil {
		t.Fatal(err)
	}
	if want := "This card failed: " + reason; len(fj.comments) != 1 || fj.comments[0] != want {
		t.Fatalf("the issue's comments = %q, want %q", fj.comments, want)
	}
	b, err := objects.Get(t.Context(), "sessions/t1/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var detail map[string]any
	for line := range strings.Lines(string(b)) {
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err == nil && e["event"] == EventTaskEnded {
			detail = e
		}
	}
	if detail["reason"] != reason {
		t.Fatalf("the task_ended row's reason = %v, want %q", detail["reason"], reason)
	}
	m, ok := PokeOf(Event{Kind: EventTaskEnded, TaskID: "t1", Detail: detail}, task, Task{})
	if want := "#4 (Add a make check target) failed: policy version 669: risk class forbidden is forbidden to agents: .forgejo/workflows/ci.yml, .forgejo/workflows/pr.yml."; !ok || m.Content != want {
		t.Fatalf("the poke = %+v, %t, want %q", m, ok, want)
	}
}

// busyLine is the chat's line as the poker sees it: a turn runs in the
// inbox of each login busy marks, and landed holds the queued rows handed
// to land there.
type busyLine struct {
	busy   map[string]bool
	landed map[string][]int64
}

func (l *busyLine) Behind(_, login string, _ int64) (bool, func(...int64)) {
	return l.busy[login], func(ids ...int64) {
		if l.busy[login] {
			l.landed[login] = append(l.landed[login], ids...)
		}
	}
}

// criteriaAskRow is the ask row the face of plan's criteria case of kind
// writes as it reaches the human: open its open promises, unchecked those
// nothing judged, of the plan's count.
func criteriaAskRow(plan Task, kind string, open, unchecked []string, of int) map[string]any {
	return faceAskRow(plan, OnOpen(Case{ID: 7, TaskID: plan.ID, Kind: CasePlanCriteria, Status: CaseAtHuman, Facts: map[string]any{"approval": 30, "approval_kind": kind}}, open, unchecked, of))
}

// mergeAskRow is the ask row the face of card's merge case writes as it
// reaches the human, the case as the request of spec for pull request 612
// opens it.
func mergeAskRow(card Task, spec MergeSpec) map[string]any {
	b, _ := json.Marshal(spec)
	c, err := RequestCase(ApprovalRequest{ID: 31, Kind: ApprovalMerge, TaskID: card.ID, PRNumber: 612, Spec: b})
	if err != nil {
		panic(err)
	}
	c.ID, c.Status = 8, CaseAtHuman
	return faceAskRow(card, c)
}

// faceAskRow is the ask row the face of case c on card writes as it reaches
// the human, as AskHuman writes it and the store reads it back, choices
// the case's own.
func faceAskRow(card Task, c Case, choices ...string) map[string]any {
	same := func(s string) string { return s }
	face := FaceRow(c, card, FactsOf(c), "", nil, same, same)
	ask, _ := face["ask"].(string)
	b, _ := json.Marshal(AskRow(c, card, c.Problem, ask, 0, face, choices, nil, same))
	var read map[string]any
	_ = json.Unmarshal(b, &read)
	return read
}
