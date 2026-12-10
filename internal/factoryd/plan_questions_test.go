package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// questionPlan is testPlan with two open questions, of 3 and 2 choices.
func questionPlan() Plan {
	p := testPlan()
	p.Questions = []PlanQuestion{
		{Text: "How often does the checker probe a site?", Choices: []string{"30 seconds", "60 seconds", "5 minutes"}, Recommended: "60 seconds", Grounds: "a minute catches an outage soon enough",
			Changes: []string{"The checker probes twice a minute.", "The checker probes once a minute.", "The checker probes every five minutes."}},
		{Text: "How long are the results kept?", Choices: []string{"7 days", "30 days"}, Recommended: "30 days", Grounds: "a month covers a billing cycle",
			Changes: []string{"The results go after a week.", "The results stay a month."}},
	}
	return p
}

// A plan asks up to five questions, each with a bounded text, two to five distinct bounded
// choices and an origin of self_attack or none. A breach is a finding like a card's. The guide
// gives the field's format and one sentence on it, and nothing about when to ask.
func TestPlanQuestionsFormat(t *testing.T) {
	p, findings := readPlan(fencePlan(questionPlan()), testShape, testLimits, nil)
	rawWith, with, _ := planSHA(p)
	rawWithout, without, _ := planSHA(testPlan())
	if len(findings) != 0 || len(p.Questions) != 2 || len(p.Questions[0].Choices) != 3 || len(p.Questions[1].Choices) != 2 || with == without ||
		!strings.Contains(string(rawWith), `"questions":[{"text":"How often`) || strings.Contains(string(rawWithout), "questions") {
		t.Fatalf("questions %+v, findings %q; stored %s and %s", p.Questions, findings, rawWith, rawWithout)
	}
	change := func(edit func(p *Plan)) string {
		p := questionPlan()
		edit(&p)
		return fencePlan(p)
	}
	for name, tc := range map[string]struct {
		text string
		want []string
	}{
		"five questions":    {change(func(p *Plan) { p.Questions = slices.Repeat(p.Questions[:1], 5) }), nil},
		"six questions":     {change(func(p *Plan) { p.Questions = slices.Repeat(p.Questions[:1], 6) }), []string{"plan: 6 questions, want 0 to 5"}},
		"one choice":        {change(func(p *Plan) { p.Questions[0].Choices = []string{"60 seconds"} }), []string{"plan: question 1: 1 choices, want 2 to 5"}},
		"six choices":       {change(func(p *Plan) { p.Questions[1].Choices = []string{"a", "b", "c", "d", "e", "f"} }), []string{"plan: question 2: 6 choices, want 2 to 5"}},
		"choice at the cap": {change(func(p *Plan) { p.Questions[1].Choices[1] = strings.Repeat("c", 60) }), nil},
		"empty choice":      {change(func(p *Plan) { p.Questions[0].Choices[0] = "" }), []string{"plan: question 1: choice 1 is empty"}},
		"duplicate choices": {change(func(p *Plan) { p.Questions[0].Choices[2] = "30 seconds" }), []string{`plan: question 1: choice "30 seconds" is offered twice`}},
		"no text":           {change(func(p *Plan) { p.Questions[0].Text = "" }), []string{"plan: question 1: text empty"}},
		"an attack":         {change(func(p *Plan) { p.Questions[0].Origin = CatchSelfAttack }), nil},
		"unknown origin":    {change(func(p *Plan) { p.Questions[0].Origin = "attack" }), []string{`plan: question 1: origin "attack", want self_attack or none`}},
		"unknown field":     {"```json\n{\"summary\": \"s\", \"cards\": [], \"questions\": [{\"text\": \"q\", \"choices\": [\"a\", \"b\"], \"recommended\": \"a\", \"grounds\": \"g\", \"answer\": \"a\"}]}\n```", []string{`plan: json: unknown field "answer"`}},
	} {
		if got := validatePlan(tc.text, testShape, testLimits, nil); !slices.Equal(got, tc.want) {
			t.Errorf("%s: validatePlan = %q, want %q", name, got, tc.want)
		}
	}
	// The bounds (0 to 5 questions, 2 to 5 choices) are questionFindings'
	// findings, pinned by the table above, not the prose (roadmap 186).
}

// A question's recommended answer is one of its choices and its grounds
// are bounded in runes, not bytes, so the planner reads the bound and files
// again before the card fills the column.
func TestQuestionBoundsRefuseGroundsOverTheBound(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(q *PlanQuestion)
		want []string
	}{
		"no recommended":  {func(q *PlanQuestion) { q.Recommended = "" }, []string{"plan: question 1: no recommended answer: name one of its choices"}},
		"recommended off": {func(q *PlanQuestion) { q.Recommended = "both" }, []string{`plan: question 1: recommended "both" is not one of its choices`}},
		"no grounds":      {func(q *PlanQuestion) { q.Grounds = "" }, []string{"plan: question 1: grounds empty"}},
	} {
		qs := []PlanQuestion{{Text: "t", Choices: []string{"one", "two"}, Recommended: "two", Grounds: "g", Changes: []string{"One.", "Two."}}}
		tc.edit(&qs[0])
		if got := questionBounds(qs); !slices.Equal(got, tc.want) {
			t.Errorf("%s: findings %q, want %q", name, got, tc.want)
		}
	}
	long := []PlanQuestion{{Text: "t", Choices: []string{"a", "b"}, Recommended: "a", Grounds: strings.Repeat("g", 301), Changes: []string{"A.", "B."}}}
	if got, want := questionBounds(long), []string{"plan: question 1: grounds is over 300 characters"}; !slices.Equal(got, want) {
		t.Errorf("301 runes of grounds: findings %q, want %q", got, want)
	}
	long[0].Grounds = strings.Repeat("ü", 300)
	if got := questionBounds(long); len(got) != 0 {
		t.Errorf("300 runes of ü grounds: findings %q, want none", got)
	}
}

// A plan question's choice is a button a human presses: the last step's filing refuses
// one in the planner's own voice.
func TestQuestionBoundsRefuseAChoiceInTheFirstPerson(t *testing.T) {
	qs := []PlanQuestion{{Text: "t", Choices: []string{"Keep 7 days", "I keep 30 days; it is safer"}, Recommended: "Keep 7 days", Grounds: "g", Changes: []string{"A week.", "A month."}}}
	want := []string{`plan: question 1: choice "I keep 30 days; it is safer": The answer says "I". Name what happens, for example "Send the new pins to the agent".`}
	if got := questionBounds(qs); !slices.Equal(got, want) {
		t.Errorf("findings %q, want %q", got, want)
	}
}

// The last step's filing holds the question bound: a question over the bound is refused with
// the finding and nothing is stored. The same plan at the bound, counted in characters not
// bytes, files as revision 1.
func TestFilePlanBoundsAQuestion(t *testing.T) {
	plan := Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: "linkshort/linkshort",
		SHA: "abc123", IssueNumber: 1, Author: "alice", AuthorWriter: true, RequiredCapabilities: []string{"planner"}, BudgetEUR: 2,
		Objective: "Link shortener\n\nBuild a link shortener."}
	runner, _, _, store := soloRig(t, plan)
	v := fixtureVersion(t)
	runner.cfg.Policy = func() policy.Version { return v }
	ctx := context.Background()
	p := questionPlan()
	p.Questions[0].Grounds = strings.Repeat("g", 301)
	res, err := fileWholePlan(runner, ctx, "t-plan", planJSON(t, p))
	if want := []string{"plan: question 1: grounds is over 300 characters"}; err != nil || !slices.Equal(res.Findings, want) || res.Revision != 0 {
		t.Fatalf("301 characters: (%+v, %v), want the findings %q", res, err, want)
	}
	if _, ok, _ := store.PlanRevision(ctx, "t-plan", 0); ok {
		t.Fatal("a refused plan was stored")
	}
	p.Questions[0].Grounds = strings.Repeat("ü", 300)
	if res, err := fileWholePlan(runner, ctx, "t-plan", planJSON(t, p)); err != nil || res.Revision != 1 || len(res.Findings) != 0 {
		t.Fatalf("300 characters: (%+v, %v), want revision 1", res, err)
	}
}

// The store keeps a revision's questions in order and each answer once. The confirmation
// question appends after them once, and the newest revision whose confirmation is answered
// is the one later revisions are judged against.
func TestPGStorePlanQuestions(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "factoryd_plan_questions", "")
	if err := s.CreateTask(ctx, Task{ID: "t-plan", Status: "waiting-human", Kind: "agent", Repository: "sf/r", BudgetEUR: 1, Track: "plan", IssueNumber: 20}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddPlanRevision(ctx, "t-plan", json.RawMessage(`{"summary": "one"}`), "s1"); err != nil {
		t.Fatal(err)
	}
	asked := questionPlan().Questions
	for i := range asked { // the store keeps every planner's question as kind question
		asked[i].Kind = "question"
	}
	for i, want := range []bool{true, false} { // a healed RequestPlan puts them again
		if inserted, err := s.PutPlanQuestions(ctx, "t-plan", 1, asked); inserted != want || err != nil {
			t.Fatalf("put %d: inserted %v (%v), want %v", i+1, inserted, err, want)
		}
	}
	got, err := s.PlanQuestions(ctx, "t-plan", 1)
	if open, _ := s.OpenPlanQuestions(ctx, "t-plan", 1); err != nil || fmt.Sprint(got) != fmt.Sprint(asked) || open != 2 {
		t.Fatalf("questions %+v (%v), %d open; want %+v, 2 open", got, err, open, asked)
	}
	if got[0].Recommended != "60 seconds" || got[0].Grounds != "a minute catches an outage soon enough" || got[1].Recommended != "30 days" {
		t.Fatalf("recommended and grounds read back as %+v", got)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-old", Status: "waiting-human", Kind: "agent", Repository: "sf/r", BudgetEUR: 1, Track: "plan", IssueNumber: 21}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddPlanRevision(ctx, "t-old", json.RawMessage(`{"summary": "old"}`), "s0"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO plan_questions (task_id, revision, idx, text, choices, kind) VALUES ('t-old', 1, 1, 'Old?', '["a","b"]', 'question')`); err != nil {
		t.Fatal(err)
	}
	if old, err := s.PlanQuestions(ctx, "t-old", 1); err != nil || len(old) != 1 || old[0].Recommended != "" || old[0].Grounds != "" {
		t.Fatalf("a question stored before the columns reads %+v (%v), want empty recommended and grounds", old, err)
	}
	before := time.Now()
	if err := s.AnswerPlanQuestion(ctx, "t-plan", 1, 1, "", "60 seconds", "alice"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.PlanQuestions(ctx, "t-plan", 1)
	if q, open := got[0], must(s.OpenPlanQuestions(ctx, "t-plan", 1)); q.Answer != "60 seconds" || q.AnsweredBy != "alice" || open != 1 ||
		q.AnsweredAt.Before(before.Add(-time.Minute)) || q.AnsweredAt.After(time.Now().Add(time.Minute)) {
		t.Fatalf("answered %+v, %d open", q, open)
	}
	for _, tc := range []struct {
		revision, idx int
		want          error
	}{{1, 1, ErrAnswered}, {1, 3, kernel.ErrNotFound}, {2, 1, kernel.ErrNotFound}, {1, 2, nil}} {
		if err := s.AnswerPlanQuestion(ctx, "t-plan", tc.revision, tc.idx, "", "30 days", "bob"); !errors.Is(err, tc.want) {
			t.Fatalf("revision %d question %d: %v, want %v", tc.revision, tc.idx, err, tc.want)
		}
	}
	got, _ = s.PlanQuestions(ctx, "t-plan", 1)
	if open := must(s.OpenPlanQuestions(ctx, "t-plan", 1)); open != 0 || got[0].Answer != "60 seconds" || got[1].Answer != "30 days" || got[1].AnsweredBy != "bob" {
		t.Fatalf("questions %+v, %d open", got, open)
	}
	// The confirmation (piece 5): appended after the revision's questions,
	// once however often it runs, and its decision ends the asking for
	// every later revision.
	confirm := PlanQuestion{Text: "Confirmation of the spec and the criteria of plan revision 1."}
	for i, want := range []bool{true, false} {
		if idx, inserted, err := s.PutPlanConfirmation(ctx, "t-plan", 1, confirm); inserted != want || err != nil || (inserted && idx != 3) {
			t.Fatalf("confirmation put %d: idx %d inserted %v (%v), want inserted %v at idx 3", i+1, idx, inserted, err, want)
		}
	}
	if rev, answered, err := s.PlanConfirmed(ctx, "t-plan"); err != nil || answered || rev != 0 {
		t.Fatalf("answered %v at revision %d (%v), want not yet", answered, rev, err)
	}
	if err := s.AnswerPlanQuestion(ctx, "t-plan", 1, 3, DecisionConfirm, "", "alice"); err != nil {
		t.Fatal(err)
	}
	if rev, answered, err := s.PlanConfirmed(ctx, "t-plan"); err != nil || !answered || rev != 1 {
		t.Fatalf("answered %v at revision %d (%v), want revision 1", answered, rev, err)
	}
	if got, _ := s.PlanQuestions(ctx, "t-plan", 1); len(got) != 3 || got[2].Decision != DecisionConfirm {
		t.Fatalf("questions with the confirmation %+v", got)
	}
	if open := must(s.OpenPlanQuestions(ctx, "t-plan", 1)); open != 0 {
		t.Fatalf("%d open questions, want 0", open)
	}
	// a later revision's confirmation, asked again and answered, is the
	// newest answered
	if _, err := s.AddPlanRevision(ctx, "t-plan", json.RawMessage(`{"summary": "two"}`), "s2"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutPlanConfirmation(ctx, "t-plan", 2, confirm); err != nil {
		t.Fatal(err)
	}
	if rev, answered, err := s.PlanConfirmed(ctx, "t-plan"); err != nil || !answered || rev != 1 {
		t.Fatalf("revision 2 asked: answered %v at revision %d (%v), want revision 1", answered, rev, err)
	}
	if err := s.AnswerPlanQuestion(ctx, "t-plan", 2, 1, DecisionConfirm, "", "alice"); err != nil {
		t.Fatal(err)
	}
	if rev, answered, err := s.PlanConfirmed(ctx, "t-plan"); err != nil || !answered || rev != 2 {
		t.Fatalf("revision 2 answered: answered %v at revision %d (%v), want revision 2", answered, rev, err)
	}
	// a revise fixes nothing: revision 2 stays the confirmed one
	if _, err := s.AddPlanRevision(ctx, "t-plan", json.RawMessage(`{"summary": "three"}`), "s3"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutPlanConfirmation(ctx, "t-plan", 3, confirm); err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerPlanQuestion(ctx, "t-plan", 3, 1, DecisionRevise, "keep the slate clean", "alice"); err != nil {
		t.Fatal(err)
	}
	if rev, answered, err := s.PlanConfirmed(ctx, "t-plan"); err != nil || !answered || rev != 2 {
		t.Fatalf("revision 3 revised: confirmed %v at revision %d (%v), want revision 2", answered, rev, err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// RequestPlan lists a revision's questions in the plan comment, stores them sanitised, and
// records one question_asked row each. It writes them to the recording rule's ledger as the
// planner's catches, once however often it runs, and the approval request waits.
func TestRequestPlanAsksTheQuestions(t *testing.T) {
	p := questionPlan()
	p.Questions[1].Choices[1] = "30 days, see https://evil.example"
	p.Questions[1].Recommended = "30 days, see https://evil.example"
	p.Questions[1].Grounds = "see https://user:pass@host/x, Authorization: Bearer abcdef0123456789abcdef"
	p.Questions[0].Text = "How often, per https://user:pass@host/y?"
	r, store, _, fj := newPlanRunner(t, p)
	rec := &fakeEventRecorder{}
	r.timeline.Events = rec
	for range 2 {
		if _, err := execActivity(t, r, ActivityRequestPlan, "t-plan", 1, int64(7)); err != nil {
			t.Fatal(err)
		}
	}
	want := "| 3 | all_green | invariant | ./... | foundation, integration |\n\nQuestions:\n" +
		"1. How often, per hxxps://[redacted]@host/y? (choices: 30 seconds / 60 seconds / 5 minutes)\n" +
		"2. How long are the results kept? (choices: 7 days / 30 days, see hxxps://evil[.]example)\n\n<details>"
	if len(fj.comments) != 1 || !strings.Contains(fj.comments[0].body, want) {
		t.Fatalf("comments %d, the first:\n%s\nwant it to contain:\n%s", len(fj.comments), fj.comments[0].body, want)
	}
	var rows []string
	for _, e := range rec.rows {
		if e.TaskID == "t-plan" && e.Kind == EventQuestionAsked && e.Via == ViaFactoryd && e.Detail["kind"] == nil {
			rows = append(rows, fmt.Sprintf("%v %v %v %v | %v | %v", e.Detail["revision"], e.Detail["index"], e.Detail["question"], e.Detail["choices"], e.Detail["recommended"], e.Detail["grounds"]))
		}
	}
	if !slices.Equal(rows, []string{"1 1 How often, per hxxps://[redacted]@host/y? [30 seconds 60 seconds 5 minutes] | 60 seconds | a minute catches an outage soon enough",
		"1 2 How long are the results kept? [7 days 30 days, see hxxps://evil[.]example] | 30 days, see hxxps://evil[.]example | see hxxps://[redacted]@host/x, Authorization: Bearer [redacted]"}) {
		t.Fatalf("question_asked rows %q", rows)
	}
	if qs, _ := store.PlanQuestions(context.Background(), "t-plan", 1); len(qs) != 3 || qs[1].Choices[1] != "30 days, see hxxps://evil[.]example" ||
		!strings.HasPrefix(qs[2].Text, "Confirmation of the spec and the criteria of plan revision 1:") || len(qs[2].Choices) != 0 {
		t.Fatalf("stored questions %+v", qs)
	}
	if got := store.catches["t-plan 1 "+CatchQuestion+" "+FinderPlanner]; !slices.Equal(got,
		[]string{"How often, per hxxps://[redacted]@host/y?", "How long are the results kept?"}) {
		t.Fatalf("the recording rule's catches %q", got)
	}
	if len(store.approvals) != 1 || store.approvals[0].Kind != ApprovalPlan || store.approvals[0].Status != "pending" {
		t.Fatalf("approvals %+v", store.approvals)
	}
}

// The confirmation question shows the spec and the criteria to the humans in Needs you.
// Factoryd appends it to a revision with criteria, once however often the revision runs.
// It is asked until answered once, and a plan without criteria carries none.
func TestRequestPlanAsksTheConfirmation(t *testing.T) {
	ctx := context.Background()
	r, store, _, _ := newPlanRunner(t, questionPlan())
	rec := &fakeEventRecorder{}
	r.timeline.Events = rec
	for range 2 {
		if _, err := execActivity(t, r, ActivityRequestPlan, "t-plan", 1, int64(7)); err != nil {
			t.Fatal(err)
		}
	}
	want := "Confirmation of the spec and the criteria of plan revision 1: Confirm the plan fixes the spec and the criteria; " +
		"Ask for changes sends your words to the next planner round. The criteria are fixed only when this is confirmed.\n" +
		"Outcome: A link shortener: links with slugs that redirect and count clicks.\n" +
		"Glossary: slug: the short key a link gets; click: one redirect served\n" +
		"Criteria: links_crud (test), redirect_302 (test), all_green (invariant).\n" +
		"The whole plan is in the plan's comment on this issue."
	qs, _ := store.PlanQuestions(ctx, "t-plan", 1)
	if len(qs) != 3 || qs[2].Text != want || len(qs[2].Choices) != 0 {
		t.Fatalf("stored questions %+v, want the confirmation third:\n%s", qs, want)
	}
	var rows []string
	for _, e := range rec.rows {
		if e.TaskID == "t-plan" && e.Kind == EventQuestionAsked && e.Detail["kind"] == "confirmation" {
			rows = append(rows, fmt.Sprintf("%v %v %v", e.Detail["revision"], e.Detail["index"], e.Detail["kind"]))
		}
	}
	if !slices.Equal(rows, []string{"1 3 confirmation"}) {
		t.Fatalf("confirmation rows %q", rows)
	}
	if rev, answered, err := store.PlanConfirmed(ctx, "t-plan"); err != nil || answered || rev != 0 {
		t.Fatalf("answered %v at revision %d (%v), want not yet", answered, rev, err)
	}
	// the confirm ends the asking: revision 2, filed with the answers, asks
	// its questions again but no confirmation
	if err := store.AnswerPlanQuestion(ctx, "t-plan", 1, 3, DecisionConfirm, "", "alice"); err != nil {
		t.Fatal(err)
	}
	if rev, answered, err := store.PlanConfirmed(ctx, "t-plan"); err != nil || !answered || rev != 1 {
		t.Fatalf("answered %v at revision %d (%v), want revision 1", answered, rev, err)
	}
	p2 := questionPlan()
	p2.Summary = "Answered, the same plan again."
	raw, sha, _ := planSHA(p2)
	if _, err := store.AddPlanRevision(ctx, "t-plan", raw, sha); err != nil {
		t.Fatal(err)
	}
	if _, err := execActivity(t, r, ActivityRequestPlan, "t-plan", 2, int64(7)); err != nil {
		t.Fatal(err)
	}
	if qs, _ = store.PlanQuestions(ctx, "t-plan", 2); len(qs) != 2 {
		t.Fatalf("revision 2's questions %+v, want the planner's two only: the confirmation was answered once", qs)
	}
	for _, e := range rec.rows {
		if e.TaskID == "t-plan" && e.Kind == EventQuestionAsked && e.Detail["kind"] == "confirmation" && e.Detail["revision"] == 2 {
			t.Fatalf("revision 2 asked a confirmation: %+v", e.Detail)
		}
	}
	// no criteria, no confirmation: a plan this process gives no spec
	if err := r.AskConfirmation(ctx, store.tasks["t-plan"], 3, Plan{Summary: "s"}); err != nil {
		t.Fatal(err)
	}
	if qs, _ = store.PlanQuestions(ctx, "t-plan", 3); len(qs) != 0 {
		t.Fatalf("a plan without criteria asked %+v", qs)
	}
}

// The planner's one attack on its own draft reaches the recording rule's ledger under its
// own kind: a self_attack question is written as a self_attack catch, the plain questions
// as kind question.
func TestRequestPlanSplitsTheCatches(t *testing.T) {
	p := questionPlan()
	p.Questions[0].Origin = CatchSelfAttack
	r, store, _, _ := newPlanRunner(t, p)
	if _, err := execActivity(t, r, ActivityRequestPlan, "t-plan", 1, int64(7)); err != nil {
		t.Fatal(err)
	}
	if got := store.catches["t-plan 1 "+CatchSelfAttack+" "+FinderPlanner]; !slices.Equal(got, []string{"How often does the checker probe a site?"}) {
		t.Fatalf("the attack's catches %q", got)
	}
	if got := store.catches["t-plan 1 "+CatchQuestion+" "+FinderPlanner]; !slices.Equal(got, []string{"How long are the results kept?"}) {
		t.Fatalf("the plain catches %q", got)
	}
	if qs, _ := store.PlanQuestions(context.Background(), "t-plan", 1); qs[0].Origin != CatchSelfAttack || qs[1].Origin != "" {
		t.Fatalf("stored questions' origins %+v", qs)
	}
}

// signalLog keeps every signal with its payload, and every reopen; err
// fails each signal.
type signalLog struct {
	got []string
	err error
}

func (w *signalLog) Start(context.Context, string) error                    { return nil }
func (w *signalLog) StartRoutineRun(context.Context, RoutineRunInput) error { return nil }
func (w *signalLog) Reopen(_ context.Context, taskID, name string, _ TaskSignal) error {
	w.got = append(w.got, "reopen "+taskID+" "+name)
	return nil
}
func (w *signalLog) Signal(_ context.Context, taskID, name string, sig TaskSignal) error {
	if w.err != nil {
		return w.err
	}
	w.got = append(w.got, fmt.Sprintf("%s %s %s revision %d index %d", taskID, name, sig.Author, sig.Revision, sig.Index))
	return nil
}

// AnswerPlan stores a human's answer to a question of the newest revision and signals the
// plan's workflow. The last answer resolves the request as superseded. A second answer,
// an unknown question or a stale revision is refused before any signal.
func TestAnswerPlan(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	store.tasks["t-plan"] = Task{ID: "t-plan", Kind: "agent", Status: "waiting-human", Track: "plan", IssueNumber: 20, Repository: "linkshort/linkshort"}
	raw, sha, _ := planSHA(questionPlan())
	store.AddPlanRevision(ctx, "t-plan", raw, sha)
	store.PutPlanQuestions(ctx, "t-plan", 1, questionPlan().Questions)
	store.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalPlan, TaskID: "t-plan"})
	wf := &signalLog{}
	if err := AnswerPlan(ctx, store, wf, "t-plan", 1, 1, "", "60 seconds", "alice"); err != nil || store.approvals[0].Status != "pending" {
		t.Fatalf("the first answer: %v, approval %+v", err, store.approvals[0])
	}
	for idx, want := range map[int]error{1: ErrAnswered, 3: kernel.ErrNotFound} {
		if err := AnswerPlan(ctx, store, wf, "t-plan", 1, idx, "", "5 minutes", "bob"); !errors.Is(err, want) {
			t.Fatalf("question %d: %v, want %v", idx, err, want)
		}
	}
	if err := AnswerPlan(ctx, store, wf, "t-plan", 1, 2, "", "7 days", "bob"); err != nil {
		t.Fatal(err)
	}
	if a := store.approvals[0]; a.Status != "denied" || a.DecidedBy != FactoryDecider || a.DecisionNote != "superseded: the planner revises revision 1 with the answers" {
		t.Fatalf("the approval after the last answer %+v", a)
	}
	qs, _ := store.PlanQuestions(ctx, "t-plan", 1)
	if qs[0].Answer != "60 seconds" || qs[0].AnsweredBy != "alice" || !slices.Equal(wf.got, []string{"t-plan plan_answered alice revision 1 index 1",
		"t-plan plan_answered bob revision 1 index 2"}) {
		t.Fatalf("questions %+v, signals %q", qs, wf.got)
	}
	// revision 2 asks one question and waits: an answer to revision 1 is
	// stale; one whose signal fails is recorded all the same
	store.AddPlanRevision(ctx, "t-plan", json.RawMessage(`{"summary":"two"}`), "sha-2")
	store.PutPlanQuestions(ctx, "t-plan", 2, questionPlan().Questions[:1])
	store.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalPlan, TaskID: "t-plan"})
	if err := AnswerPlan(ctx, store, wf, "t-plan", 1, 2, "", "30 days", "bob"); err == nil || err.Error() != "the plan changed to revision 2; reload" || len(wf.got) != 2 {
		t.Fatalf("a stale revision: %v, signals %q", err, wf.got)
	}
	wf.err = errors.New("temporal down")
	err := AnswerPlan(ctx, store, wf, "t-plan", 2, 1, "", "60 seconds", "alice")
	if qs, _ := store.PlanQuestions(ctx, "t-plan", 2); !errors.Is(err, ErrAnswerUnsignalled) ||
		err.Error() != "the answer is recorded, but the plan's workflow was not signalled: temporal down" || qs[0].Answer != "60 seconds" || store.approvals[1].Status != "pending" {
		t.Fatalf("a failed signal: %v, questions %+v, approval %+v", err, qs, store.approvals[1])
	}

	r, rstore, _, fj, rwf := fileRig(t, questionPlan())
	rstore.PutPlanQuestions(ctx, "t-plan", 1, questionPlan().Questions)
	rstore.AnswerPlanQuestion(ctx, "t-plan", 1, 1, "", "60 seconds", "alice")
	rstore.AnswerPlanQuestion(ctx, "t-plan", 1, 2, "", "7 days", "bob")
	if ref := requestPlan(t, r); !ref.Answered || ref.Revision != 1 || ref.Filed != nil || ref.Refused != nil || ref.Comment != 0 {
		t.Fatalf("ref %+v, want revision 1 answered", ref)
	}
	if got, _, _ := rstore.Task(ctx, "t-plan"); fj.next != 1 || len(fj.comments) != 0 || len(rstore.approvals) != 0 || len(rwf.started) != 0 || got.Status != "running" {
		t.Fatalf("issues up to #%d, comments %d, approvals %+v, started %v, plan %s; want nothing done", fj.next, len(fj.comments), rstore.approvals, rwf.started, got.Status)
	}
}

// The planner session after the humans' answers gets them as the brief's answers in the
// questions' order, the decided confirmation's decision among them. Its plan_revision step
// names them.
func TestRunPlanTakesTheAnswers(t *testing.T) {
	ctx := context.Background()
	plan := Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: "linkshort/linkshort",
		SHA: "abc123", IssueNumber: 1, Author: "alice", AuthorWriter: true, RequiredCapabilities: []string{"planner"}, BudgetEUR: 2, Objective: "Uptime checker"}
	kube, objects := newFakeKube(), &fakeObjectStore{}
	runner, _, store := newTestRunner(t, plan, kube, objects)
	pinned := fixtureVersion(t)
	runner.cfg.PolicyVersion = func(_ context.Context, id int64) (policy.Version, bool, error) { return pinned, id == 7, nil }
	runner.cfg.Policy = func() policy.Version { return pinned }
	raw, sha, _ := planSHA(questionPlan())
	store.AddPlanRevision(ctx, "t-plan", raw, sha)
	store.PutPlanQuestions(ctx, "t-plan", 1, questionPlan().Questions)
	store.AnswerPlanQuestion(ctx, "t-plan", 1, 2, "", "30 days", "bob")
	store.AnswerPlanQuestion(ctx, "t-plan", 1, 1, "", "60 seconds", "alice")
	store.PutPlanConfirmation(ctx, "t-plan", 1, PlanQuestion{Text: "Confirm the plan?"})
	store.AnswerPlanQuestion(ctx, "t-plan", 1, 3, DecisionConfirm, "", "alice")
	var res PlanResult
	done := make(chan error)
	go func() {
		val, err := execRunPlan(t, runner, "t-plan", "factory/big", int64(7), []string(nil))
		if err == nil {
			err = val.Get(&res)
		}
		done <- err
	}()
	awaitPod(t, kube, done)
	answered := questionPlan()
	answered.Questions = nil // the answers are in; the plan is answered whole, changed
	answered.Summary = "Probe every 60 seconds, keep 30 days, then the plan as filed."
	b, err := json.Marshal(answered)
	if err != nil {
		t.Fatal(err)
	}
	if f, err := fileWholePlan(runner, ctx, "t-plan", string(b)); err != nil || f.Revision != 2 {
		t.Fatalf("the session's filing: %+v, %v", f, err)
	}
	kube.scriptPods(0, resultLine(true, "done"))
	if err := <-done; err != nil || res.Revision != 2 {
		t.Fatalf("RunPlan: %+v, %v", res, err)
	}
	env := podEnv(kube.podAt(0))
	want := `["How often does the checker probe a site?: 60 seconds","How long are the results kept?: 30 days","Confirm the plan?: confirm"]`
	if env["ANSWERS"] != want || !strings.Contains(env["FINDINGS"], "your last plan, revision 1") {
		t.Fatalf("ANSWERS %s, want %s; FINDINGS %s", env["ANSWERS"], want, env["FINDINGS"])
	}
	if step := timelineStep(t, objects, "t-plan", "plan_revision"); step["revision"] != float64(2) {
		t.Fatalf("plan_revision %v", step)
	}
}

// A question a human answered is settled: the planner's view of its last plan leaves it out,
// so the next revision does not ask it again, and its answer reaches every later planner
// session, by the newest answer when a question stood in two revisions. A confirmation
// counts for its own revision alone.
func TestRunPlanSettlesAnsweredQuestions(t *testing.T) {
	probe, kept := questionPlan().Questions[0], questionPlan().Questions[1]
	type answer struct {
		revision, idx int
		text          string
	}
	for _, tc := range []struct {
		name      string
		revisions [][]PlanQuestion
		answers   []answer
		view      []string // the question texts the view of the last revision holds
		want      []string
	}{
		{name: "one revision, one question open", revisions: [][]PlanQuestion{{probe, kept}},
			answers: []answer{{1, 1, "30 seconds"}, {1, 3, ""}},
			view:    []string{kept.Text},
			want:    []string{probe.Text + ": 30 seconds", "Confirm the plan?: confirm"}},
		{name: "an answer of revision 1 reaches revision 3", revisions: [][]PlanQuestion{{probe, kept}, {kept}},
			answers: []answer{{1, 1, "30 seconds"}, {1, 3, ""}, {2, 1, "7 days"}, {2, 2, ""}},
			want:    []string{kept.Text + ": 7 days", "Confirm the plan?: confirm", probe.Text + ": 30 seconds"}},
		{name: "a question asked twice counts by its newest answer", revisions: [][]PlanQuestion{{probe}, {kept, probe}},
			answers: []answer{{1, 1, "30 seconds"}, {1, 2, ""}, {2, 1, "7 days"}, {2, 2, "5 minutes"}, {2, 3, ""}},
			want:    []string{kept.Text + ": 7 days", probe.Text + ": 5 minutes", "Confirm the plan?: confirm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			plan := Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: "linkshort/linkshort",
				SHA: "abc123", IssueNumber: 1, Author: "alice", AuthorWriter: true, RequiredCapabilities: []string{"planner"}, BudgetEUR: 2, Objective: "Uptime checker"}
			kube, objects := newFakeKube(), &fakeObjectStore{}
			runner, _, store := newTestRunner(t, plan, kube, objects)
			pinned := fixtureVersion(t)
			runner.cfg.PolicyVersion = func(_ context.Context, id int64) (policy.Version, bool, error) { return pinned, id == 7, nil }
			runner.cfg.Policy = func() policy.Version { return pinned }
			for i, qs := range tc.revisions {
				p := questionPlan()
				p.Questions = qs
				raw, sha, _ := planSHA(p)
				store.AddPlanRevision(ctx, "t-plan", raw, sha)
				store.PutPlanQuestions(ctx, "t-plan", i+1, qs)
				store.PutPlanConfirmation(ctx, "t-plan", i+1, PlanQuestion{Text: "Confirm the plan?"})
			}
			for _, a := range tc.answers {
				decision := ""
				if a.text == "" {
					decision = DecisionConfirm
				}
				if err := store.AnswerPlanQuestion(ctx, "t-plan", a.revision, a.idx, decision, a.text, "alice"); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error)
			go func() {
				_, err := execRunPlan(t, runner, "t-plan", "factory/big", int64(7), []string(nil))
				done <- err
			}()
			awaitPod(t, kube, done)
			env := podEnv(kube.podAt(0))
			kube.scriptPods(0, resultLine(true, "no plan"))
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			var answers, findings []string
			if err := json.Unmarshal([]byte(env["ANSWERS"]), &answers); err != nil || !slices.Equal(answers, tc.want) {
				t.Errorf("ANSWERS %q (%v), want %q", answers, err, tc.want)
			}
			if err := json.Unmarshal([]byte(env["FINDINGS"]), &findings); err != nil || len(findings) != 1 {
				t.Fatalf("FINDINGS %q (%v), want the view of the last plan", env["FINDINGS"], err)
			}
			_, view, _ := strings.Cut(strings.TrimSuffix(findings[0], "\n```"), "```json\n")
			var last Plan
			if err := json.Unmarshal([]byte(view), &last); err != nil {
				t.Fatalf("the view %q: %v", findings[0], err)
			}
			var texts []string
			for _, q := range last.Questions {
				texts = append(texts, q.Text)
			}
			if !slices.Equal(texts, tc.view) {
				t.Errorf("the view's questions %q, want %q", texts, tc.view)
			}
		})
	}
}

// A revision that asks again a question a human answered on an earlier revision is refused
// with the answer named; the same revision without it is stored.
func TestFilePlanRefusesAnAnsweredQuestion(t *testing.T) {
	plan := Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: "linkshort/linkshort",
		SHA: "abc123", IssueNumber: 1, Author: "alice", AuthorWriter: true, RequiredCapabilities: []string{"planner"}, BudgetEUR: 2,
		Objective: "Link shortener\n\nBuild a link shortener."}
	runner, _, _, store := soloRig(t, plan)
	v := fixtureVersion(t)
	runner.cfg.Policy = func() policy.Version { return v }
	ctx := context.Background()
	p := questionPlan()
	if res, err := fileWholePlan(runner, ctx, "t-plan", planJSON(t, p)); err != nil || res.Revision != 1 {
		t.Fatalf("revision 1: (%+v, %v)", res, err)
	}
	store.PutPlanQuestions(ctx, "t-plan", 1, p.Questions)
	if err := store.AnswerPlanQuestion(ctx, "t-plan", 1, 1, "", "30 seconds", "alice"); err != nil {
		t.Fatal(err)
	}
	p.Spec.Outcome += " It probes every 30 seconds."
	res, err := fileWholePlan(runner, ctx, "t-plan", planJSON(t, p))
	if want := []string{`plan: question 1, "How often does the checker probe a site?", is answered: 30 seconds. Act on the answer and leave the question out`}; err != nil || !slices.Equal(res.Findings, want) || res.Revision != 0 {
		t.Fatalf("the answered question again: (%+v, %v), want the findings %q", res, err, want)
	}
	p.Questions = p.Questions[1:]
	if res, err := fileWholePlan(runner, ctx, "t-plan", planJSON(t, p)); err != nil || res.Revision != 2 || len(res.Findings) != 0 {
		t.Fatalf("without it: (%+v, %v), want revision 2", res, err)
	}
}

// On Postgres: the batch stores every answer in one statement; a second
// answer (ErrAnswered) or an unknown idx (ErrNotFound) in a batch stores
// none of it.
func TestPGStoreAnswerPlanQuestions(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "factoryd_plan_answers", "")
	for i, id := range []string{"t-plan", "t-plan-bad"} {
		if err := s.CreateTask(ctx, Task{ID: id, Status: "waiting-human", Kind: "agent", Repository: "sf/r", BudgetEUR: 1, Track: "plan", IssueNumber: int64(20 + i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddPlanRevision(ctx, "t-plan", json.RawMessage(`{"summary": "one"}`), "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutPlanQuestions(ctx, "t-plan", 1, questionPlan().Questions); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	if err := s.AnswerPlanQuestions(ctx, "t-plan", 1, []PlanAnswer{{Idx: 2, Text: "30 days"}, {Idx: 1, Text: "60 seconds"}}, "alice"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.PlanQuestions(ctx, "t-plan", 1)
	if open, _ := s.OpenPlanQuestions(ctx, "t-plan", 1); open != 0 || got[0].Answer != "60 seconds" || got[0].AnsweredBy != "alice" ||
		got[1].Answer != "30 days" || got[1].AnsweredAt.Before(before.Add(-time.Minute)) {
		t.Fatalf("questions %+v, %d open", got, open)
	}
	for name, tc := range map[string]struct {
		id       string
		revision int
		answers  []PlanAnswer
		want     error
	}{
		"answered already": {"t-plan", 1, []PlanAnswer{{Idx: 1, Text: "5 minutes"}}, ErrAnswered},
		"unknown idx":      {"t-plan", 1, []PlanAnswer{{Idx: 2, Text: "7 days"}, {Idx: 4, Text: "no"}}, kernel.ErrNotFound},
		"no such revision": {"t-plan", 2, []PlanAnswer{{Idx: 1, Text: "5 minutes"}}, kernel.ErrNotFound},
	} {
		if err := s.AnswerPlanQuestions(ctx, tc.id, tc.revision, tc.answers, "bob"); !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v, want %v", name, err, tc.want)
		}
	}
	got, _ = s.PlanQuestions(ctx, "t-plan", 1)
	if got[0].Answer != "60 seconds" || got[0].AnsweredBy != "alice" || got[1].Answer != "30 days" || got[1].AnsweredBy != "alice" {
		t.Fatalf("questions after the refusals %+v", got)
	}
	// a partial batch — one question answered, one still open — stores
	// neither, and a bad entry leaves no row of its own behind
	if _, err := s.AddPlanRevision(ctx, "t-plan-bad", json.RawMessage(`{"summary": "one"}`), "sb1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutPlanQuestions(ctx, "t-plan-bad", 1, questionPlan().Questions); err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerPlanQuestion(ctx, "t-plan-bad", 1, 1, "", "60 seconds", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerPlanQuestions(ctx, "t-plan-bad", 1, []PlanAnswer{{Idx: 1, Text: "5 minutes"}, {Idx: 2, Text: "7 days"}, {Idx: 9, Text: "no"}}, "carol"); !errors.Is(err, ErrAnswered) {
		t.Fatalf("a partial batch with a bad idx: %v, want ErrAnswered", err)
	}
	if got, _ := s.PlanQuestions(ctx, "t-plan-bad", 1); got[1].Answer != "" || got[0].Answer != "60 seconds" || got[0].AnsweredBy != "alice" {
		t.Fatalf("questions after the partial batch %+v", got)
	}
	if err := s.AnswerPlanQuestions(ctx, "t-plan-bad", 1, []PlanAnswer{{Idx: 2, Text: "7 days"}}, "carol"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.PlanQuestions(ctx, "t-plan-bad", 1); got[1].Answer != "7 days" || got[1].AnsweredBy != "carol" {
		t.Fatalf("the open question after the batch %+v", got[1])
	}
}

// AnswerPlanQuestions is the batch answer: one call stores every answer of
// the newest revision, signals the plan's workflow once per answer and,
// when no question stays open, resolves the plan's approval as superseded.
func TestAnswerPlanQuestionsBatch(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	store.tasks["t-plan"] = Task{ID: "t-plan", Kind: "agent", Status: "waiting-human", Track: "plan", IssueNumber: 20, Repository: "linkshort/linkshort"}
	raw, sha, _ := planSHA(questionPlan())
	store.AddPlanRevision(ctx, "t-plan", raw, sha)
	store.PutPlanQuestions(ctx, "t-plan", 1, questionPlan().Questions)
	store.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalPlan, TaskID: "t-plan"})
	wf := &signalLog{}
	if err := AnswerPlanQuestions(ctx, store, wf, "t-plan", 1, []PlanAnswer{{Idx: 1, Text: "60 seconds"}, {Idx: 2, Text: "7 days"}}, "alice"); err != nil {
		t.Fatal(err)
	}
	qs, _ := store.PlanQuestions(ctx, "t-plan", 1)
	if qs[0].Answer != "60 seconds" || qs[0].AnsweredBy != "alice" || qs[1].Answer != "7 days" || qs[1].AnsweredBy != "alice" ||
		!slices.Equal(wf.got, []string{"t-plan plan_answered alice revision 1 index 1", "t-plan plan_answered alice revision 1 index 2"}) {
		t.Fatalf("questions %+v, signals %q", qs, wf.got)
	}
	if a := store.approvals[0]; a.Status != "denied" || a.DecidedBy != FactoryDecider || a.DecisionNote != "superseded: the planner revises revision 1 with the answers" {
		t.Fatalf("the approval after the batch %+v", a)
	}
	if open, err := store.OpenPlanQuestions(ctx, "t-plan", 1); err != nil || open != 0 {
		t.Fatalf("%d open questions (%v), want 0", open, err)
	}
}

// A batch whose entries hold one already-answered question refuses the
// whole call with ErrAnswered and stores none.
func TestAnswerPlanQuestionsPartialError(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	store.tasks["t-plan"] = Task{ID: "t-plan", Kind: "agent", Status: "waiting-human", Track: "plan", IssueNumber: 20, Repository: "linkshort/linkshort"}
	raw, sha, _ := planSHA(questionPlan())
	store.AddPlanRevision(ctx, "t-plan", raw, sha)
	store.PutPlanQuestions(ctx, "t-plan", 1, questionPlan().Questions)
	store.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalPlan, TaskID: "t-plan"})
	if err := store.AnswerPlanQuestion(ctx, "t-plan", 1, 1, "", "60 seconds", "alice"); err != nil {
		t.Fatal(err)
	}
	wf := &signalLog{}
	err := AnswerPlanQuestions(ctx, store, wf, "t-plan", 1, []PlanAnswer{{Idx: 1, Text: "5 minutes"}, {Idx: 2, Text: "30 days"}}, "bob")
	if !errors.Is(err, ErrAnswered) || len(wf.got) != 0 {
		t.Fatalf("%v, signals %q, want ErrAnswered and none", err, wf.got)
	}
	qs, _ := store.PlanQuestions(ctx, "t-plan", 1)
	if qs[0].Answer != "60 seconds" || qs[0].AnsweredBy != "alice" || qs[1].Answer != "" || store.approvals[0].Status != "pending" {
		t.Fatalf("questions %+v, approval %+v", qs, store.approvals[0])
	}
	if open, err := store.OpenPlanQuestions(ctx, "t-plan", 1); err != nil || open != 1 {
		t.Fatalf("%d open questions (%v), want 1", open, err)
	}
}

// A batch with an idx no question of the revision has refuses the whole
// call with ErrNotFound and stores none.
func TestAnswerPlanQuestionsNotFound(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	store.tasks["t-plan"] = Task{ID: "t-plan", Kind: "agent", Status: "waiting-human", Track: "plan", IssueNumber: 20, Repository: "linkshort/linkshort"}
	raw, sha, _ := planSHA(questionPlan())
	store.AddPlanRevision(ctx, "t-plan", raw, sha)
	store.PutPlanQuestions(ctx, "t-plan", 1, questionPlan().Questions)
	store.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalPlan, TaskID: "t-plan"})
	wf := &signalLog{}
	err := AnswerPlanQuestions(ctx, store, wf, "t-plan", 1, []PlanAnswer{{Idx: 2, Text: "30 days"}, {Idx: 3, Text: "weekly"}}, "bob")
	if !errors.Is(err, kernel.ErrNotFound) || len(wf.got) != 0 {
		t.Fatalf("%v, signals %q, want ErrNotFound and none", err, wf.got)
	}
	qs, _ := store.PlanQuestions(ctx, "t-plan", 1)
	if qs[0].Answer != "" || qs[1].Answer != "" || store.approvals[0].Status != "pending" {
		t.Fatalf("questions %+v, approval %+v", qs, store.approvals[0])
	}
	if open, err := store.OpenPlanQuestions(ctx, "t-plan", 1); err != nil || open != 2 {
		t.Fatalf("%d open questions (%v), want 2", open, err)
	}
}

// The humans' answers send the planner back once none is open. The last answer starts
// exactly one planner session, an answer to a revision no longer waiting is ignored, and the
// revision the last answer leads to files its cards.
func TestPlanLoopAnswersSendThePlannerBack(t *testing.T) {
	h := newPlanHarness(t, PlanResult{Revision: 1, SHA256: "sha-1"}, PlanResult{Revision: 2, SHA256: "sha-2"}, PlanResult{Revision: 3, SHA256: "sha-3"})
	h.open, h.file = []int{1, 0, 0}, map[int]bool{3: true}
	start := h.env.Now()
	h.signalAfter(time.Hour, SignalPlanAnswered, TaskSignal{Author: "alice", Revision: 1, Index: 1})
	h.signalAfter(2*time.Hour, SignalPlanAnswered, TaskSignal{Author: "bob", Revision: 1, Index: 2})
	h.signalAfter(3*time.Hour, SignalPlanAnswered, TaskSignal{Author: "carol", Revision: 1, Index: 2})
	h.signalAfter(4*time.Hour, SignalPlanAnswered, TaskSignal{Author: "dave", Revision: 2, Index: 1})
	if final := h.run(t); final != "done" || h.finals[0][1] != "plan revision 3 filed 3 cards" {
		t.Fatalf("finals %v", h.finals)
	}
	if len(h.plans) != 3 || h.plans[1] != nil || h.plans[2] != nil || !slices.Equal(h.requests, []int{1, 1, 2, 2, 3}) || !slices.Equal(h.asked, []int{1, 1, 2}) {
		t.Fatalf("plans %q requests %v asked %v", h.plans, h.requests, h.asked)
	}
	var answered []string
	for _, s := range h.recorded {
		if s.step == "signal" && s.detail["signal"] == SignalPlanAnswered {
			waited := ""
			if started, err := time.Parse(time.RFC3339Nano, fmt.Sprint(s.detail["started"])); err == nil {
				waited = fmt.Sprintf(" waited from %s", started.Sub(start))
			}
			answered = append(answered, fmt.Sprintf("%v %v %v %v%s", s.detail["author"], s.detail["revision"], s.detail["index"], cmpOrAny(s.detail["ignored"]), waited))
		}
	}
	if want := []string{"alice 1 1  waited from 5m0s", "bob 1 2 ", "carol 1 2 the plan changed to revision 2", "dave 2 1  waited from 2h5m0s"}; !slices.Equal(answered, want) {
		t.Fatalf("recorded %q, want %q", answered, want)
	}
}

// An answer that arrives with the issue's close stays unread by the plan's
// wait and is drained when the run ends: no unhandled signal.
func TestPlanLoopDrainsAnAnswerAtTheEnd(t *testing.T) {
	h := newPlanHarness(t, PlanResult{Revision: 1, SHA256: "sha-1"})
	h.signalAfter(time.Hour, SignalIssueClosed, TaskSignal{Author: "alice"})
	h.signalAfter(time.Hour, SignalPlanAnswered, TaskSignal{Author: "bob", Revision: 1, Index: 1})
	if final := h.run(t); final != "closed" || strings.Contains(h.logs.String(), "unhandled signals") {
		t.Fatalf("finals %v, logs:\n%s", h.finals, h.logs)
	}
}

// A human's answer to a plan's question, posted by the console once stored, is no change
// request: intake records it as signalled and counts it as an escalation answer in whichever
// revision it answered. Any other comment on the plan is a change request.
func TestIntakeKnowsAPlanAnswer(t *testing.T) {
	ctx := context.Background()
	in, store, _ := newTestIntake(t)
	m, reader := testMetrics(t)
	in.Metrics = m
	store.tasks["t-plan"] = Task{ID: "t-plan", Repository: "sf/ai-software-factory-code", IssueNumber: 20, Status: "waiting-human", Kind: "agent", Track: policy.TrackPlan}
	raw, sha, _ := planSHA(questionPlan())
	store.AddPlanRevision(ctx, "t-plan", raw, sha)
	store.PutPlanQuestions(ctx, "t-plan", 1, questionPlan().Questions)
	store.AnswerPlanQuestion(ctx, "t-plan", 1, 1, "", "60 seconds", "sebastian")
	rec := &fakeEventRecorder{}
	in.Timeline = &Timeline{Objects: &fakeObjectStore{}, Events: rec, Store: store}
	comment := func(id int, body string) {
		b, _ := json.Marshal(map[string]any{"action": "created", "issue": map[string]any{"number": 20}, "repository": map[string]any{"full_name": "sf/ai-software-factory-code"},
			"comment": map[string]any{"id": id, "user": map[string]string{"login": "sebastian"}, "body": body}})
		if rr := postWebhook(in, "issue_comment", b, sign(webhookSecret, b)); rr.Code != http.StatusOK {
			t.Fatalf("comment %d: status %d", id, rr.Code)
		}
	}
	for i, body := range []string{PlanAnswerComment(1, PlanQuestion{Answer: "60 seconds"}), "Answer 2: 30 days", "Answer 1: 5 minutes", "split the web card"} {
		comment(91+i, body)
	}
	store.AddPlanRevision(ctx, "t-plan", json.RawMessage(`{"summary":"two"}`), "sha-2")
	comment(95, PlanAnswerComment(1, PlanQuestion{Answer: "60 seconds"}))
	want := []string{"t-plan human_comment sebastian #0 c92: Answer 2: 30 days", "t-plan human_comment sebastian #0 c93: Answer 1: 5 minutes",
		"t-plan human_comment sebastian #0 c94: split the web card"}
	if got := workflowsOf(in).signals; !slices.Equal(got, want) || len(store.intakeEvents) != 5 || !store.intakeEvents[0].Signalled || !store.intakeEvents[4].Signalled ||
		!slices.Equal(answerEvents(rec, "t-plan"), []string{"sebastian webhook 92", "sebastian webhook 93", "sebastian webhook 94"}) {
		t.Fatalf("signals %q, want %q; intake events %+v; question_answered rows %q", got, want, store.intakeEvents, answerEvents(rec, "t-plan"))
	}
	wantSums(t, sums(t, reader, "factory.human.intervention"), map[string]float64{"kind=escalation_answer,process=none,track=plan": 5})
}

// An answer the agent decided is posted under factory-chat's account, and intake knows that
// comment as the console's echo and counts no intervention. The same words by anyone else
// are no echo: they are recorded untrusted. A human's answer is echoed by the human's own comment.
func TestIntakeKnowsAnAgentsPlanAnswerByItsOwnAccountAlone(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		answeredBy, author string
		echo               bool
		interventions      float64
	}{
		{ChatUser, ChatUser, true, 0},
		{ChatUser, "bob", false, 0},
		{"sebastian", "sebastian", true, 1},
		{"sebastian", "bob", false, 0},
	} {
		in, store, _ := newTestIntake(t)
		m, reader := testMetrics(t)
		in.Metrics = m
		store.tasks["t-plan"] = Task{ID: "t-plan", Repository: "sf/ai-software-factory-code", IssueNumber: 20, Status: "waiting-human", Kind: "agent", Track: policy.TrackPlan}
		raw, sha, _ := planSHA(questionPlan())
		store.AddPlanRevision(ctx, "t-plan", raw, sha)
		store.PutPlanQuestions(ctx, "t-plan", 1, questionPlan().Questions)
		store.AnswerPlanQuestion(ctx, "t-plan", 1, 1, "", "60 seconds", c.answeredBy)
		b, _ := json.Marshal(map[string]any{"action": "created", "issue": map[string]any{"number": 20}, "repository": map[string]any{"full_name": "sf/ai-software-factory-code"},
			"comment": map[string]any{"id": 91, "user": map[string]string{"login": c.author}, "body": PlanAnswerComment(1, PlanQuestion{Answer: "60 seconds"})}})
		if rr := postWebhook(in, "issue_comment", b, sign(webhookSecret, b)); rr.Code != http.StatusOK {
			t.Fatalf("comment by %s: status %d", c.author, rr.Code)
		}
		ev := store.intakeEvents
		if len(ev) != 1 || ev[0].Signalled != c.echo {
			t.Errorf("answered by %s, comment by %s: intake events %+v, want signalled %v", c.answeredBy, c.author, ev, c.echo)
		}
		got := sums(t, reader, "factory.human.intervention")["kind=escalation_answer,process=none,track=plan"]
		if got != c.interventions {
			t.Errorf("answered by %s, comment by %s: %v interventions, want %v", c.answeredBy, c.author, got, c.interventions)
		}
	}
}

// The round's hold-outs are proposed before a question is stored. The questions, the
// confirmation and the zone reach Needs you together, so no answer comes too early.
func TestRequestPlanDraftsTheHoldoutsBeforeItAsks(t *testing.T) {
	r, store, _, _ := newPlanRunner(t, questionPlan())
	plan := store.tasks["t-plan"]
	plan.RequiredCapabilities = []string{policy.ClassCoder}
	store.tasks["t-plan"] = plan
	var seen []int
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		seen = append(seen, len(store.questions["t-plan 1"]))
		http.Error(w, "refused", http.StatusBadRequest)
	}))
	t.Cleanup(model.Close)
	r.supervisor = testSupervisorModel(model.URL)
	if _, err := execActivity(t, r, ActivityRequestPlan, "t-plan", 1, int64(7)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []int{0, 0}) {
		t.Fatalf("questions stored at the hold-out proposal: %v, want its call and the call once more before any", seen)
	}
	if qs, _ := store.PlanQuestions(context.Background(), "t-plan", 1); len(qs) != 3 {
		t.Fatalf("questions %+v, want the planner's two and the confirmation", qs)
	}
}

func (w *signalLog) Terminate(context.Context, string, string, string) error { return nil }

func (w *signalLog) Alive(context.Context, string) (bool, error) { return true, nil }
func (w *signalLog) ExecutionStatus(context.Context, string, string) (string, error) {
	return ExecutionRunning, nil
}
func (w *signalLog) RunningRuns(context.Context) ([]RunningRun, error) { return nil, nil }

// A question's grounds name none of the factory's machinery where the
// planner files them: a name is a finding that names it.
func TestQuestionBoundsRefuseGroundsThatNameMachinery(t *testing.T) {
	q := []PlanQuestion{{Text: "Which rows does the feed read?", Choices: []string{"The 500 newest rows", "Every row"}, Recommended: "The 500 newest rows",
		Grounds: "The feed reads one table, as factory-chat found.", Changes: []string{"The feed reads 500 rows.", "The feed reads every row."}}}
	if got, want := questionBounds(q), []string{`plan: question 1: grounds: The text holds "factory-chat", a name of the factory's own machinery. Say what it means for the reader.`}; !slices.Equal(got, want) {
		t.Errorf("questionBounds = %q, want %q", got, want)
	}
}
