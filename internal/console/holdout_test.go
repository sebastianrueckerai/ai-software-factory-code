package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// confirmText is the confirmation's stored text, factoryd's multi-line
// shape: the decision line, then the spec, the criteria and the later
// rounds, each on its own line.
func confirmText() string {
	return "Confirmation of the spec and the criteria of plan revision 2: Confirm the plan fixes the spec and the criteria; Ask for changes sends your words to the next planner round. The criteria are fixed only when this is confirmed.\n" +
		"Outcome: A door opens only for a key that fits.\n" +
		"Glossary: key: the token that opens a door; log: the record of every key turn\n" +
		"Criteria: door_open (test), key_log (invariant).\n" +
		"Still to plan, in later rounds: the console's own use of the API.\n" +
		"The whole plan is in the plan's comment on this issue."
}

// holdoutsRig is planRig (plan t-plan #1 of linkshort waiting at revision 2)
// with revision 2's confirmation open — its text factoryd's stored shape —
// the plan's hold-out rows, one kept out in round 1 and two proposed in
// round 2, and a revision carrying the spec, two criteria and later rounds,
// so the card's layers hold their lines.
func holdoutsRig(r *rig, confirmation factoryd.PlanQuestion) {
	planRig(r)
	plan, _ := json.Marshal(factoryd.Plan{
		Summary: "The foundation lands first, with its migrations.\n\nOn it, the links API and the acceptance tests close the round.",
		Spec:    &factoryd.Spec{Outcome: "A door opens only for a key that fits.", Glossary: []string{"key: the token that opens a door", "log: the record of every key turn"}},
		Outline: []string{"the console's own use of the API"},
		Criteria: []factoryd.PlanCriterion{
			{ID: "door_open", Kind: factoryd.CriterionTest, Claim: "A door opens only for a key that fits", Inputs: "POST /doors/1/open with key 9", Expected: "403 and the door row still shut"},
			{ID: "key_log", Kind: factoryd.CriterionInvariant, Suite: "./proofs/key_log"},
		},
		Cards: []factoryd.PlanCard{
			{Key: "integration", Role: "integration", Title: "Acceptance tests"},
			{Key: "foundation", Role: "foundation", Title: "Foundation"},
			{Key: "links-api", Role: "feature", Title: "Links API"},
		},
	})
	r.tasks.plans["t-plan"][1].Plan = plan
	confirmation.Text = confirmText()
	r.tasks.questions = map[string][]factoryd.PlanQuestion{"t-plan 2": {confirmation}}
	r.tasks.proofs = map[string][]factoryd.PlanProof{"t-plan": {
		{Idx: 1, Round: 1, ID: "old_door", Origin: factoryd.ProofOriginHoldout, Claim: "The old round's door stays shut", State: factoryd.ProofOkayed},
		{Idx: 2, Round: 2, ID: "door_state", Origin: factoryd.ProofOriginHoldout, Claim: "The door stays shut until a key that fits turns the lock",
			Inputs: "POST /doors/1/open with key 9", Expected: "403 and the door row still shut", State: factoryd.ProofProposed,
			Name: "TestSecret", Code: "func TestSecret(t *testing.T) {}"},
		{Idx: 3, Round: 2, ID: "key_log", Origin: factoryd.ProofOriginHoldout, Claim: "Every key turn lands in the log",
			Inputs: "three turns of key 7", Expected: "three log rows", State: factoryd.ProofProposed},
	}}
}

// planDrawer is the drawer of plan t-plan: the face holds the hold-outs
// only while its confirmation waits, so the full rows sit here.
func planDrawer(t *testing.T, r *rig, ck *http.Cookie) string {
	t.Helper()
	rec := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-plan/drawer?project=linkshort", nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("drawer of t-plan = %d %s", rec.Code, rec.Body)
	}
	return rec.Body.String()
}

// pages are the opened card of plan t-plan at each page of its carousel,
// in order, by its arrows.
func planPages(t *testing.T, r *rig, ck *http.Cookie) []string {
	t.Helper()
	return cardPages(t, r, ck, "t-plan", "linkshort")
}

// Once the round's confirmation is answered, its hold-outs ask nothing. The card holds
// no page of them, the full brief lists them with their state, and a late okay is
// refused.
func TestPlanCardHoldoutsSettleWithTheConfirmation(t *testing.T) {
	r := newRig(t)
	holdoutsRig(r, factoryd.PlanQuestion{Kind: factoryd.QuestionConfirmation,
		Decision: factoryd.DecisionConfirm, AnsweredBy: "sebastian"})
	ck, s := r.loggedIn(t)
	card := planDrawer(t, r, ck)
	if !strings.Contains(card, `<p class="claim">The door stays shut until a key that fits turns the lock <span class="meta">waits for your answer</span></p>`) ||
		strings.Contains(card, `action="/tasks/t-plan/plan/holdout"`) || strings.Contains(card, "Keep this extra promise") {
		t.Errorf("the settled round's card lists the extra promises and asks nothing of them:\n%s", card)
	}
	if !strings.Contains(card, `<p class="answered">Confirmation of the spec and the criteria of plan revision 2: Confirm the plan fixes the spec and the criteria; Ask for changes sends your words to the next planner round. The criteria are fixed only when this is confirmed.: confirm (sebastian)</p>`) {
		t.Errorf("the answered confirmation reads its first line only:\n%s", card)
	}
	rec := r.do(post("/tasks/t-plan/plan/holdout", url.Values{"csrf": {s.csrf}, "revision": {"2"}, "index": {"2"}, "verb": {"okay"},
		"project": {"linkshort"}}), ck)
	if rec.Code != http.StatusConflict || rec.Body.String() != "The confirmation of plan #1 is answered already, and its extra promises are settled.\n" {
		t.Fatalf("okay after the confirmation = %d %q", rec.Code, rec.Body)
	}
}

// Keep it and Drop it store the decision from their page and show the board again. A
// second press, a press on no row, a stale revision and an unknown verb are refused.
// Once both are decided and the plan confirmed, no page of them stands.
func TestPlanHoldoutClicksDecideTheRound(t *testing.T) {
	r := newRig(t)
	holdoutsRig(r, factoryd.PlanQuestion{Kind: factoryd.QuestionConfirmation})
	ck, s := r.loggedIn(t)
	click := func(revision, index, verb string) *httptest.ResponseRecorder {
		return r.do(post("/tasks/t-plan/plan/holdout", url.Values{"csrf": {s.csrf}, "revision": {revision}, "index": {index}, "verb": {verb},
			"project": {"linkshort"}}), ck)
	}
	keep := answerForm(t, planDrawer(t, r, ck), factoryd.AnswerKeepHoldout)
	keep.Values.Set("csrf", s.csrf)
	keep.Values.Set("project", "linkshort")
	if rec := r.do(post(keep.Action, keep.Values), ck); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?project=linkshort" ||
		!slices.Contains(r.fg.calls, "SIGNAL holdout_decided t-plan 2 2 okay by sebastian") || len(r.fg.comments) != 0 ||
		!slices.ContainsFunc(r.events.rows, func(e kernel.Event) bool { return e.Kind == kernel.EventHoldoutDecided }) {
		t.Fatalf("Keep it: %d to %q, calls %v, comments %v; body %s", rec.Code, rec.Header().Get("Location"), r.fg.calls, r.fg.comments, rec.Body)
	}
	if pages := planPages(t, r, ck); len(pages) != 2 || !strings.Contains(pages[0], "<li>The extra promise: Every key turn lands in the log.</li>") ||
		!strings.Contains(pages[1], `<p class="claim">The door stays shut until a key that fits turns the lock <span class="meta">kept</span></p>`) {
		t.Errorf("after Keep it the card holds %d pages:\n%s", len(pages), strings.Join(pages, "\n----\n"))
	}
	for _, tc := range []struct {
		revision, index, verb string
		status                int
		want                  string
	}{
		{"2", "2", "okay", http.StatusConflict, "the hold-out takes no such click now"},
		{"2", "9", "drop", http.StatusConflict, "no such hold-out"},
		{"1", "1", "drop", http.StatusConflict, "the plan changed to revision 2; reload"},
		{"2", "3", "keep", http.StatusBadRequest, "okay or drop is required"},
	} {
		if rec := click(tc.revision, tc.index, tc.verb); rec.Code != tc.status || rec.Body.String() != tc.want+"\n" {
			t.Errorf("click %s %s %s = %d %q; want %d %q", tc.verb, tc.revision, tc.index, rec.Code, rec.Body, tc.status, tc.want)
		}
	}
	drop := r.do(htmxPost("/tasks/t-plan/plan/holdout", url.Values{"csrf": {s.csrf}, "revision": {"2"}, "index": {"3"}, "verb": {"drop"},
		"project": {"linkshort"}}), ck)
	if !pressRefreshes(drop) {
		t.Fatalf("drop by htmx: %d %s", drop.Code, drop.Body)
	}
	answer := r.do(htmxPost("/tasks/t-plan/plan/answer", url.Values{"csrf": {s.csrf}, "revision": {"2"}, "index": {"1"}, "decision": {"confirm"},
		"project": {"linkshort"}}), ck)
	if !pressRefreshes(answer) {
		t.Fatalf("the confirmation's answer by htmx: %d %s", answer.Code, answer.Body)
	}
	if card := planDrawer(t, r, ck); strings.Contains(card, `action="/tasks/t-plan/plan/holdout"`) || !strings.Contains(card, `<span class="meta">dropped</span>`) {
		t.Errorf("the card after the drop:\n%s", card)
	}
}

// A Confirm answered while the round's extra promises wait is refused with their count
// and where they are, on the card's press and in a chat batch.
func TestRefusalNamesTheCount(t *testing.T) {
	refuse := func(t *testing.T, r *rig, ck *http.Cookie, s *session, want string) {
		t.Helper()
		press := r.do(post("/tasks/t-plan/plan/answer", url.Values{"csrf": {s.csrf}, "project": {"linkshort"}, "revision": {"2"},
			"index": {"1"}, "decision": {"confirm"}}), ck)
		if press.Code != http.StatusConflict || press.Body.String() != want+"\n" {
			t.Errorf("the press: %d %q; want 409 %q", press.Code, press.Body, want)
		}
		_, err := r.c.doAnswerPlanQuestions(context.Background(), actor{s: s, via: "chat"}, "t-plan", 2,
			[]PlanAnswerInput{{Question: 1, Decision: factoryd.DecisionConfirm}})
		var ref *refusal
		if !errors.As(err, &ref) || ref.status != http.StatusConflict || ref.msg != want {
			t.Errorf("the batch: %v; want 409 %q", err, want)
		}
	}
	r := newRig(t)
	holdoutsRig(r, factoryd.PlanQuestion{Kind: factoryd.QuestionConfirmation})
	ck, s := r.loggedIn(t)
	refuse(t, r, ck, s, "2 extra promises of plan #1 wait for Keep it or Drop it on their pages before the confirmation.")
	one := newRig(t)
	holdoutsRig(one, factoryd.PlanQuestion{Kind: factoryd.QuestionConfirmation})
	one.tasks.proofs["t-plan"][2].State = factoryd.ProofDropped
	ck1, s1 := one.loggedIn(t)
	refuse(t, one, ck1, s1, "1 extra promise of plan #1 waits for Keep it or Drop it on its page before the confirmation.")
}
