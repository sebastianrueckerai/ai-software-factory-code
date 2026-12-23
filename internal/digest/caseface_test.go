package digest_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// An agent's words that read as an answer of the vocabulary leave its
// answers: the face's "End the card" stays the card's own end, never a
// session that reads the words.
func TestAnAgentsWordsNeverStandForTheCardsOwnAnswer(t *testing.T) {
	c := cases.Case{Kind: casekinds.CaseAgentEscalate, Facts: map[string]any{"reason": sessionfacts.AgentAsks + "Ship A or B?", "choices": []any{"Ship A", "end the card.", "Not now"}}}
	room := cases.CaseFacts{Attempts: 1, SessionCap: 3, AgentTimeCapS: 7200, SessionLeastS: 300, BudgetEUR: 2, LeftEUR: 1.5, FloorEUR: 0.3}
	face := factoryd.FaceOf(c, cases.Facts{CaseFacts: room, Card: kernel.Task{ID: "t1", Kind: "agent"}})
	var keys []string
	for _, a := range face.Answers {
		keys = append(keys, a.Key())
	}
	if want := []string{"say:Ship A", cases.ActNote, cases.ActClose}; !reflect.DeepEqual(keys, want) {
		t.Errorf("answers %v, want %v", keys, want)
	}
}

// A merge whose model review approved its head suggests the merge, by the
// model review, on a line composed from the review's facts. Red checks, a
// review with concerns and a review that did not run suggest nothing.
func TestAMergeSuggestsWhatItsReviewApproved(t *testing.T) {
	request := func(spec factoryd.MergeSpec) kernel.ApprovalRequest {
		b, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		return kernel.ApprovalRequest{ID: 4, Kind: kernel.ApprovalMerge, TaskID: "t-m", Project: "sf/r", PRNumber: 9, Spec: b}
	}
	approved := gateresults.Review{Verdict: "approve", Summary: "Adds the column safely."}
	for name, c := range map[string]struct {
		spec factoryd.MergeSpec
		want string
	}{
		"approved":    {factoryd.MergeSpec{RiskClass: "high", HeadSHA: "abc123", Review: approved, VerdictSummary: approved.Summary}, cases.ActApproveMerge},
		"red checks":  {factoryd.MergeSpec{RiskClass: "high", HeadSHA: "abc123", Review: approved, VerdictSummary: approved.Summary, RedChecks: true}, ""},
		"concerns":    {factoryd.MergeSpec{RiskClass: "high", HeadSHA: "abc123", Review: gateresults.Review{Verdict: "concerns", Summary: "The column lacks a default."}}, ""},
		"did not run": {factoryd.MergeSpec{RiskClass: "high", HeadSHA: "abc123", Review: gateresults.Review{Verdict: "approve", Note: "the review did not run"}}, ""},
	} {
		k, err := factoryd.RequestCase(request(c.spec))
		if err != nil {
			t.Fatal(err)
		}
		face := factoryd.CaseFace(k, kernel.Task{ID: "t-m", Kind: "agent"}, cases.CaseAsk{})
		if face.Preselected != c.want || c.want != "" && (face.Source != "the model review" || face.Recommendation != "It approved the change with no finding.") {
			t.Errorf("%s: suggests %q by %q on %q, want %q by the model review", name, face.Preselected, face.Source, face.Recommendation, c.want)
		}
	}
}

// A session cap after a grant that bought nothing still offers a human
// more room, and its line says the last grant bought nothing, at the
// moment the face keeps for the reader's zone.
func TestACapAfterAGrantThatBoughtNothingOffersRoomWithTheFact(t *testing.T) {
	at := time.Date(2026, 12, 22, 6, 40, 0, 0, time.UTC)
	f := cases.CaseFacts{Kind: casekinds.CaseSessionCap, Attempts: 3, SessionCap: 3, AgentTimeS: 1800, AgentTimeCapS: 3600,
		BudgetEUR: 10, SpentEUR: 3, LeftEUR: 7, CeilingEUR: 20, MonthLeftEUR: 50, Head: "abc1234", Checks: "red",
		LastDrawAt: &at, DrawHead: "abc1234", DrawChecks: "red", DrawFromSessions: 2}
	face := factoryd.FaceOf(cases.Case{Kind: casekinds.CaseSessionCap}, cases.Facts{CaseFacts: f, Card: kernel.Task{ID: "t1", Kind: "agent"}})
	const want = "Gives the card more sessions' worth, and it goes on. " +
		"The last grant at 06:40 UTC bought nothing, with no push since and the head, the checks and the findings unchanged."
	i := slices.IndexFunc(slices.Concat(face.Answers, face.Over, face.More), func(a cases.Answer) bool { return a.Key() == cases.ActExtend })
	if i < 0 {
		t.Fatal("the face offers no extend")
	}
	if got := slices.Concat(face.Answers, face.Over, face.More)[i].Effect; got != want {
		t.Errorf("the extend's line %q, want %q", got, want)
	}
	if !slices.ContainsFunc(face.Moments, func(m kernel.Moment) bool { return m.At.Equal(at) }) {
		t.Errorf("the face keeps moments %v, want 06:40 among them", face.Moments)
	}
}

// The prover's stop of case 14620, its facts as the case stored them: its
// money funds no opening, so its face offers Give more room, the close of
// the proof writing and a note, and no resume; the ask of 2026-12-23
// offered the close and the note alone.
func TestAProversStopThatLacksMoneyOffersRoomOnItsFace(t *testing.T) {
	const measured = `{"report": true, "attempts": 0, "autonomy": "full auto", "left_eur": 0.445702, "floor_eur": 0.6, "model": "factory/big",
		"pool_left": {"eur": 59.88, "sessions": 25, "agent_time": "120h0m0s"}, "spent_eur": 4.674298, "budget_eur": 5.12, "own_time_s": 11400,
		"reserve_eur": 0.4, "session_cap": 3, "agent_time_s": 0, "ceiling_eur": 15, "card_draw_left": {"eur": 3.88, "sessions": 2, "agent_time": "4h0m0s"},
		"month_left_eur": 378.91, "session_least_s": 300, "agent_time_cap_s": 11400}`
	var f cases.CaseFacts
	if err := json.Unmarshal([]byte(measured), &f); err != nil {
		t.Fatal(err)
	}
	c := cases.Case{Kind: casekinds.CaseOther, Facts: map[string]any{"reason": "The prover's run ended with 10 of the plan's 39 proofs not stored.", "report": true}}
	face := factoryd.FaceOf(c, cases.Facts{CaseFacts: f, Card: kernel.Task{ID: "t-9132756498e9", Kind: "agent", Source: kernel.SourceProver, Parent: "t-baefd7577205"}})
	var keys []string
	for _, a := range face.Answers {
		keys = append(keys, a.Key())
	}
	if !slices.Contains(keys, cases.ActExtend) || slices.Contains(keys, cases.ActResume) {
		t.Errorf("answers %v, want Give more room and no resume", keys)
	}
}
