package digest_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// stored is detail as the events table gives it back: through JSON.
func stored(t *testing.T, detail map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// A case's face is the one its ask stored, whatever its facts say now: the
// ask, the why line, the story, the answers with their labels and effects,
// the suggestion with who made it and why, and the agent's view.
func TestCaseFaceReadsTheStoredFace(t *testing.T) {
	card := kernel.Task{ID: "t1", Kind: "agent", IssueNumber: 1, Objective: "Count the skipped rows"}
	c := factoryd.Case{ID: 3, Kind: factoryd.CaseSessionCap, Facts: map[string]any{}}
	f := factoryd.CaseFacts{Kind: factoryd.CaseSessionCap, SessionCap: 3, Attempts: 3, BudgetEUR: 2, SpentEUR: 1.48}
	face := factoryd.FaceOf(c, factoryd.Facts{CaseFacts: f, Card: card, Recommend: factoryd.Recommendation{Action: factoryd.ActClose, By: "the factory agent", Grounds: "no session fixes the two findings"}})
	detail := factoryd.FaceKeys(face)
	detail["info"] = "The factory agent found: two findings stand."
	got := factoryd.CaseFace(factoryd.Case{ID: 3, Kind: factoryd.CaseSessionCap, Problem: "an older ask"}, card, factoryd.CaseAsk{Detail: stored(t, detail)})
	if got.Ask != face.Ask || got.Why != face.Why || got.Story != face.Story || got.Info != "The factory agent found: two findings stand." {
		t.Errorf("face = %+v, want the stored %+v", got, face)
	}
	if got.Preselected != factoryd.ActClose || got.Source != "the factory agent" || got.Recommendation != "no session fixes the two findings" {
		t.Errorf("suggestion %q by %q on %q, want the stored close", got.Preselected, got.Source, got.Recommendation)
	}
	if want := offersOf(face.Answers); !reflect.DeepEqual(got.Offers, want) {
		t.Errorf("offers = %+v, want %+v", got.Offers, want)
	}
	if got.Offers[0].Value != factoryd.ActClose || got.Offers[0].Label != "End the card" {
		t.Errorf("the first offer = %+v, want the suggested close in the vocabulary's words", got.Offers[0])
	}
}

// A case whose ask stored no face, a request's case, is faced by the
// register on the case's own facts, its suggestion the ask row's.
func TestCaseFaceWithoutAStoredFaceReadsTheRegister(t *testing.T) {
	c := factoryd.Case{Kind: factoryd.CaseMergeApproval, Facts: map[string]any{"class": "migration", "pr": 9, "checks": "green", "pr_open": true}}
	card := kernel.Task{ID: "t1", Kind: "agent", IssueNumber: 4}
	ask := factoryd.CaseAsk{Detail: map[string]any{"preselected": map[string]any{"action": factoryd.ActApproveMerge}, "recommended_by": "the factory agent"}}
	got := factoryd.CaseFace(c, card, ask)
	want := factoryd.FaceOf(c, factoryd.Facts{CaseFacts: factoryd.FactsOf(c), Card: card, Recommend: factoryd.Recommendation{Action: factoryd.ActApproveMerge, By: "the factory agent"}})
	if got.Ask != want.Ask || got.Why != want.Why || got.Story != want.Story || !reflect.DeepEqual(got.Offers, offersOf(want.Answers)) {
		t.Errorf("face = %+v, want the register's %+v", got, want)
	}
	if got.Why != "The change alters the database, and the factory's rules let only a human merge it." {
		t.Errorf("why = %q, want the risk class named", got.Why)
	}
	if got.Preselected != factoryd.ActApproveMerge || got.Source != "the factory agent" {
		t.Errorf("suggestion %q by %q, want the ask row's", got.Preselected, got.Source)
	}
}

// A monitor flag on a wait for dependencies names, as what is left, what
// each dependency waits on, its since beside its words; a flag on any
// other wait names none.
func TestCaseFaceOfADependencyWaitNamesThePlansOwnWait(t *testing.T) {
	since := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	c := factoryd.Case{Kind: factoryd.CaseMonitorFlag, Facts: map[string]any{"flag": "wait_over_bound", "wait": "dependency",
		"dependencies": []any{map[string]any{"issue": 31, "status": "waiting-human", "plan": true, "ask": "Confirm the plan?", "since": since}}}}
	want := `The card waits on plan #31, which waits on a human to answer "Confirm the plan?" since 2026-11-01 08:00 UTC.`
	face := factoryd.CaseFace(c, kernel.Task{ID: "t1"}, factoryd.CaseAsk{})
	if got := face.Story.Left; got != want {
		t.Errorf("Left = %q, want %q", got, want)
	}
	if want := (kernel.Moments{{At: since, Layout: kernel.LayoutStamp}}); !reflect.DeepEqual(face.Moments, want) {
		t.Errorf("moments = %+v, want the since beside its words, %+v", face.Moments, want)
	}
	c.Facts["dependencies"] = []any{map[string]any{"issue": 5, "status": "running", "since": since}}
	if got, want := factoryd.CaseFace(c, kernel.Task{ID: "t1"}, factoryd.CaseAsk{}).Story.Left, "The card waits on card #5, which is running since 2026-11-01 08:00 UTC."; got != want {
		t.Errorf("Left = %q, want %q", got, want)
	}
	c.Facts["wait"] = "gate"
	if got := factoryd.CaseFace(c, kernel.Task{ID: "t1"}, factoryd.CaseAsk{}).Story.Left; strings.Contains(got, "waits on card") {
		t.Errorf("Left = %q, want no dependency sentence for a gate wait", got)
	}
}

// An agent's words that read as an answer of the vocabulary leave its
// answers: the face's "End the card" stays the card's own end, never a
// session that reads the words.
func TestAnAgentsWordsNeverStandForTheCardsOwnAnswer(t *testing.T) {
	c := factoryd.Case{Kind: factoryd.CaseAgentEscalate, Facts: map[string]any{"reason": factoryd.AgentAsks + "Ship A or B?", "choices": []any{"Ship A", "end the card.", "Not now"}}}
	room := factoryd.CaseFacts{Attempts: 1, SessionCap: 3, AgentTimeCapS: 7200, SessionLeastS: 300, BudgetEUR: 2, LeftEUR: 1.5, FloorEUR: 0.3}
	face := factoryd.FaceOf(c, factoryd.Facts{CaseFacts: room, Card: kernel.Task{ID: "t1", Kind: "agent"}})
	var keys []string
	for _, a := range face.Answers {
		keys = append(keys, a.Key())
	}
	if want := []string{"say:Ship A", factoryd.ActNote, factoryd.ActClose}; !reflect.DeepEqual(keys, want) {
		t.Errorf("answers %v, want %v", keys, want)
	}
}

// A merge whose model review approved its head suggests the merge, by the
// model review, on a line composed from the review's facts. Red checks, a
// review with concerns and a review that did not run suggest nothing.
func TestAMergeSuggestsWhatItsReviewApproved(t *testing.T) {
	request := func(spec factoryd.MergeSpec) factoryd.ApprovalRequest {
		b, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		return factoryd.ApprovalRequest{ID: 4, Kind: factoryd.ApprovalMerge, TaskID: "t-m", Project: "sf/r", PRNumber: 9, Spec: b}
	}
	approved := factoryd.Review{Verdict: "approve", Summary: "Adds the column safely."}
	for name, c := range map[string]struct {
		spec factoryd.MergeSpec
		want string
	}{
		"approved":    {factoryd.MergeSpec{RiskClass: "high", HeadSHA: "abc123", Review: approved, VerdictSummary: approved.Summary}, factoryd.ActApproveMerge},
		"red checks":  {factoryd.MergeSpec{RiskClass: "high", HeadSHA: "abc123", Review: approved, VerdictSummary: approved.Summary, RedChecks: true}, ""},
		"concerns":    {factoryd.MergeSpec{RiskClass: "high", HeadSHA: "abc123", Review: factoryd.Review{Verdict: "concerns", Summary: "The column lacks a default."}}, ""},
		"did not run": {factoryd.MergeSpec{RiskClass: "high", HeadSHA: "abc123", Review: factoryd.Review{Verdict: "approve", Note: "the review did not run"}}, ""},
	} {
		k, err := factoryd.RequestCase(request(c.spec))
		if err != nil {
			t.Fatal(err)
		}
		face := factoryd.CaseFace(k, kernel.Task{ID: "t-m", Kind: "agent"}, factoryd.CaseAsk{})
		if face.Preselected != c.want || c.want != "" && (face.Source != "the model review" || face.Recommendation != "It approved the change with no finding.") {
			t.Errorf("%s: suggests %q by %q on %q, want %q by the model review", name, face.Preselected, face.Source, face.Recommendation, c.want)
		}
	}
}

// offersOf are answers as an ask row stores them: the key, the label and the effect of each.
func offersOf(answers []factoryd.Answer) []factoryd.AskOffer {
	out := []factoryd.AskOffer{}
	for _, a := range answers {
		out = append(out, factoryd.AskOffer{Value: a.Key(), Label: a.Label, Effect: a.Effect})
	}
	return out
}
