package console

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// A human's work card offers its way out and a factory pull request's card its decision.
// "I cannot do this" hands the card back to its plan's planner. "Merge it" merges as the human
// and "Reject and close it" comments the reason and closes. A rejection with no reason is refused.
func TestAHumanCardsWayOutAndItsPullRequest(t *testing.T) {
	all := facefixtures.All()
	seat := func(t *testing.T, kind string) (*rig, *http.Cookie, string, kernel.Task) {
		t.Helper()
		i := slices.IndexFunc(all, func(fx facefixtures.Fixture) bool { return fx.Group == facefixtures.GroupCard && fx.Kind == kind })
		if i < 0 {
			t.Fatalf("no fixture %s", kind)
		}
		r := newRig(t)
		ck, s := r.loggedIn(t)
		r.seedScene(fixtureScene(all[i], all))
		return r, ck, s.csrf, all[i].Task
	}
	answer := func(r *rig, ck *http.Cookie, csrf string, card kernel.Task, value, words string) *httptest.ResponseRecorder {
		return r.do(post("/tasks/"+card.ID+"/answer", url.Values{"csrf": {csrf}, "value": {value}, "answer": {words}}), ck)
	}

	const why = "The runner's build files are not mine to change."
	r, ck, csrf, card := seat(t, "workflow-files card")
	if rec := answer(r, ck, csrf, card, cases.ActHandBack, why); rec.Code != http.StatusSeeOther {
		t.Fatalf("I cannot do this = %d %q", rec.Code, rec.Body)
	}
	if got, _ := actedOnce(t, r); got.TaskID != card.ID || got.Rung != 3 || !reflect.DeepEqual(got.Res, cases.Resolution{Action: cases.ActHandBack, Note: why}) {
		t.Errorf("Act took %+v, want the hand-back with the human's words", got)
	}

	const merge = "POST /api/v1/repos/sf/code/pulls/14/merge Bearer access-1"
	for kind, value := range map[string]string{"workflow-files card": cases.ActHandBack, "factory pull request on a project without agents": cases.ActApproveMerge} {
		r, ck, csrf, card := seat(t, kind)
		r.ledger.approvers = []string{"alice"}
		if rec := answer(r, ck, csrf, card, value, why); rec.Code != http.StatusForbidden || len(r.acted) != 0 || slices.Contains(r.fg.calls, merge) {
			t.Errorf("a writer's %s = %d %q, %d Act calls, Forgejo %q; want 403 and nothing done", value, rec.Code, rec.Body, len(r.acted), r.fg.calls)
		}
	}
	r, ck, csrf, card = seat(t, "factory pull request on a project without agents")
	r.fg.setPullHead("/api/v1/repos/sf/code/pulls/14", "abc1234")
	if rec := r.do(post("/tasks/"+card.ID+"/answer", url.Values{"csrf": {csrf}, "value": {cases.ActApproveMerge}, "head": {"abc1234"}}), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("Merge it = %d %q", rec.Code, rec.Body)
	}
	if got, posts := actedOnce(t, r); got.Res.Action != cases.ActApproveMerge || !posts || !slices.Contains(r.fg.calls, merge) {
		t.Errorf("Act took %+v, Forgejo %q; want the merge as the human", got, r.fg.calls)
	}

	r, ck, csrf, card = seat(t, "factory pull request on a project without agents")
	if rec := answer(r, ck, csrf, card, cases.ActDenyMerge, ""); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Your reason is empty") ||
		len(r.acted) != 0 || len(r.fg.closed) != 0 {
		t.Fatalf("a rejection with no reason = %d %q, %d Act calls, closed %v; want 400 and nothing done", rec.Code, rec.Body, len(r.acted), r.fg.closed)
	}
	const reason = "The template's new CI step needs a runner the project lacks."
	if rec := answer(r, ck, csrf, card, cases.ActDenyMerge, reason); rec.Code != http.StatusSeeOther {
		t.Fatalf("Reject and close it = %d %q", rec.Code, rec.Body)
	}
	got, _ := actedOnce(t, r)
	if got.Res.Action != cases.ActDenyMerge || got.Res.Note != reason || got.Res.Args != nil {
		t.Errorf("Act took %+v, want the rejection with the reason", got.Res)
	}
	if r.fg.comments["/api/v1/repos/sf/code/issues/14/comments"] != "Rejected in the factory console: "+reason ||
		!slices.Equal(r.fg.closed, []string{"/api/v1/repos/sf/code/pulls/14 closed"}) || slices.Contains(r.fg.calls, merge) {
		t.Errorf("Forgejo: comments %v, closed %v, calls %q; want the reason commented and the pull request closed", r.fg.comments, r.fg.closed, r.fg.calls)
	}
}

// A factory pull request's Merge it takes the head the human read, and the merge pins it. A
// push between the reading and the press is refused with the new head and nothing merges.
// Read again, the card names the new head and merges it. A press without a head is refused.
func TestMergeItTakesTheHeadTheHumanRead(t *testing.T) {
	const pull = "/api/v1/repos/sf/code/pulls/14"
	const read, pushed = "abc1234aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "def5678bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	all := facefixtures.All()
	i := slices.IndexFunc(all, func(fx facefixtures.Fixture) bool {
		return fx.Group == facefixtures.GroupCard && fx.Kind == "factory pull request on a project without agents"
	})
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.seedScene(fixtureScene(all[i], all))
	card := all[i].Task
	key := "choice:" + cases.ActApproveMerge
	open := func(head string) answerPost {
		t.Helper()
		body := drawer(t, r, ck, card.ID, "overview")
		if want := `<span class="effect">Merges commit ` + head[:7] + ` as you. The card ends.</span>`; !strings.Contains(body, want) {
			t.Fatalf("the opened card lacks %q:\n%s", want, body)
		}
		form := answerForm(t, body, key)
		if form.Values.Get("head") != head {
			t.Fatalf("Merge it posts head %q, want %q", form.Values.Get("head"), head)
		}
		form.Values.Set("csrf", s.csrf)
		return form
	}

	r.fg.setPullHead(pull, read)
	merge := open(read)
	r.fg.setPullHead(pull, pushed)
	rec := r.do(post(merge.Action, merge.Values), ck)
	if want := "Pull request #14 moved to def5678 after you read it: read it again, then press Merge it."; rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), want) || len(r.fg.merged) != 0 {
		t.Fatalf("a press after a push = %d %q, merged %v; want 409 %q and no merge", rec.Code, rec.Body, r.fg.merged, want)
	}
	merge = open(pushed)
	if rec := r.do(post(merge.Action, merge.Values), ck); rec.Code != http.StatusSeeOther || !slices.Equal(r.fg.merged, []string{pull + " " + pushed}) {
		t.Fatalf("a press on the head read again = %d %q, merged %v; want the merge of %s", rec.Code, rec.Body, r.fg.merged, pushed)
	}

	merge.Values.Del("head")
	if rec := r.do(post(merge.Action, merge.Values), ck); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "Merge it names no head of pull request #14: open the card, read the change, then press Merge it.") {
		t.Fatalf("a press without a head = %d %q, want 400", rec.Code, rec.Body)
	}
}

// Merge it on a pull request whose head branch lies on a fork the human may not write: Forgejo
// merges, then refuses the branch's deletion with 403. The press answers the merge that
// happened, and the merge and the card's end each happen once.
func TestMergeItOnAForeignHeadAnswersTheMerge(t *testing.T) {
	const pull, head = "/api/v1/repos/sf/code/pulls/14", "abc1234aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	all := facefixtures.All()
	i := slices.IndexFunc(all, func(fx facefixtures.Fixture) bool {
		return fx.Group == facefixtures.GroupCard && fx.Kind == "factory pull request on a project without agents"
	})
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.seedScene(fixtureScene(all[i], all))
	r.fg.setPullHead(pull, head)
	r.fg.foreignHead = true
	rec := r.do(post("/tasks/"+all[i].Task.ID+"/answer", url.Values{"csrf": {s.csrf}, "value": {cases.ActApproveMerge}, "head": {head}}), ck)
	if rec.Code != http.StatusSeeOther || !slices.Equal(r.fg.merged, []string{pull + " " + head}) {
		t.Fatalf("Merge it on a foreign head = %d %q, merged %v; want 303 and the one merge of %s", rec.Code, rec.Body, r.fg.merged, head)
	}
	if got, posts := actedOnce(t, r); got.Res.Action != cases.ActApproveMerge || !posts {
		t.Errorf("Act took %+v, want the merge recorded", got)
	}
}

// A merge's risk class may name its approvers. Only an approver the class lists may approve
// its merge or press a factory pull request's Merge it, and the other is refused with the
// class and its approvers. A class that names none lets both approve.
func TestMergeApproverReadsTheClass(t *testing.T) {
	const refused = "Pull request #%d is risk class prompts, and only sebastian may approve its merge. Leave the card waiting for them."
	all := facefixtures.All()
	i := slices.IndexFunc(all, func(fx facefixtures.Fixture) bool {
		return fx.Group == facefixtures.GroupCard && fx.Kind == "factory pull request on a project without agents"
	})
	seat := func(t *testing.T, user string, scene bool) (*rig, *http.Cookie, *session) {
		t.Helper()
		r := newRig(t)
		if scene {
			r.seedScene(fixtureScene(all[i], all))
		}
		r.repoWriters["sf/code"] = []string{"sebastian", "controller"}
		r.forgetWriters()
		r.ledger.approvers = []string{"sebastian", "controller"}
		r.ledger.risk = policy.Risk{Classes: []policy.RiskClass{
			{Name: "prompts", Outcome: policy.OutcomeRequiresApproval, Human: true, Approvers: []string{"sebastian"}},
			{Name: policy.ClassNormal, Outcome: policy.OutcomeAuto}},
			Rules:   []policy.RiskRule{{Class: "prompts", Paths: []string{"internal/prompts/**"}}},
			Default: policy.ClassNormal}
		ck, s := memberLogin(t, r, user)
		return r, ck, s
	}

	approve := func(t *testing.T, user, class string) (*rig, *httptest.ResponseRecorder) {
		t.Helper()
		r, ck, s := seat(t, user, false)
		q := r.approval(t, 4)
		var spec map[string]any
		if err := json.Unmarshal(q.Spec, &spec); err != nil {
			t.Fatal(err)
		}
		spec["risk_class"] = class
		var err error
		if q.Spec, err = json.Marshal(spec); err != nil {
			t.Fatal(err)
		}
		r.request(t, q)
		r.fg.calls = nil
		return r, r.do(post("/tasks/t-m/resolve", r.askForm(t, s.csrf, 4, cases.ActApproveMerge)), ck)
	}
	r, rec := approve(t, "controller", "prompts")
	if want := fmt.Sprintf(refused, 9); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), want) || slices.ContainsFunc(r.fg.calls, func(c string) bool {
		return strings.HasPrefix(c, "SIGNAL") || strings.Contains(c, "/reviews")
	}) {
		t.Errorf("controller's approval of class prompts = %d %q, calls %q; want 403 %q and no review or signal", rec.Code, rec.Body, r.fg.calls, want)
	}
	for _, tc := range []struct{ user, class string }{{"sebastian", "prompts"}, {"controller", policy.ClassNormal}, {"sebastian", policy.ClassNormal}} {
		if r, rec := approve(t, tc.user, tc.class); rec.Code != http.StatusSeeOther || !slices.Contains(r.fg.calls, "SIGNAL approved t-m #9 by "+tc.user) {
			t.Errorf("%s's approval of class %s = %d %q, calls %q; want the signal", tc.user, tc.class, rec.Code, rec.Body, r.fg.calls)
		}
	}

	const pull = "/api/v1/repos/sf/code/pulls/14"
	mergeIt := func(t *testing.T, user, file string) (*rig, *httptest.ResponseRecorder) {
		t.Helper()
		r, ck, s := seat(t, user, true)
		r.fg.setPullHead(pull, "abc1234")
		r.fg.pullFiles = map[string]string{pull + "/files": `[{"filename":"` + file + `","status":"modified","additions":3,"deletions":1}]`}
		return r, r.do(post("/tasks/"+all[i].Task.ID+"/answer", url.Values{"csrf": {s.csrf}, "value": {cases.ActApproveMerge}, "head": {"abc1234"}}), ck)
	}
	r, rec = mergeIt(t, "controller", "internal/prompts/steps/x.md")
	if want := fmt.Sprintf(refused, 14); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), want) || len(r.fg.merged) != 0 {
		t.Errorf("controller's Merge it of class prompts = %d %q, merged %v; want 403 %q and no merge", rec.Code, rec.Body, r.fg.merged, want)
	}
	for _, tc := range []struct{ user, file string }{{"sebastian", "internal/prompts/steps/x.md"}, {"controller", "README.md"}, {"sebastian", "README.md"}} {
		if r, rec := mergeIt(t, tc.user, tc.file); rec.Code != http.StatusSeeOther || !slices.Equal(r.fg.merged, []string{pull + " abc1234"}) {
			t.Errorf("%s's Merge it of %s = %d %q, merged %v; want the merge", tc.user, tc.file, rec.Code, rec.Body, r.fg.merged)
		}
	}
}

// The agent never approves a GitHub sync's pull request, because a human approves the GitHub
// commits it carries. At merge rule auto, in a wake and in a human's turn, the approval refuses
// before any call. A human's approval passes, and so does the agent's of a factory pull request.
func TestAgentCannotApproveAFactoryPullRequest(t *testing.T) {
	factoryRig := func(t *testing.T, source string) *rig {
		t.Helper()
		r := newRig(t)
		r.set(t, "", kernel.Task{ID: "t-m", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 5, PRNumber: 9, Source: source})
		q := r.approval(t, 4)
		q.Spec = json.RawMessage(`{"risk_class":"high","head_sha":"abc123","factory":true}`)
		r.request(t, q)
		return r
	}
	at := func(s *session, wake bool, decider string) actor {
		return actor{s: s, repository: "sf/code", via: kernel.ViaChat, wake: wake, decider: decider, level: policy.AutonomyAutonomous, mergeRule: policy.MergeAuto}
	}
	inWake := func(t *testing.T, r *rig) actor {
		t.Helper()
		s, err := r.c.wakeSession(kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code"}, "sebastian")
		if err != nil {
			t.Fatal(err)
		}
		return at(s, true, "agent")
	}
	inTurn := func(t *testing.T, r *rig, decider string) actor {
		t.Helper()
		_, s := r.loggedIn(t)
		r.fg.calls = nil
		return at(s, false, decider)
	}
	for _, tc := range []struct {
		name  string
		actor func(*testing.T, *rig) actor
	}{
		{"in a wake", inWake},
		{"in a human's turn the agent decided", func(t *testing.T, r *rig) actor { return inTurn(t, r, "agent") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := factoryRig(t, kernel.SourceGitHubSync)
			_, err := r.c.doApprove(t.Context(), tc.actor(t, r), 4)
			var no *refusal
			if !errors.As(err, &no) || no.status != http.StatusForbidden || no.msg != "A human approves a factory pull request that carries GitHub commits: record what you found with `attach_analysis`." {
				t.Fatalf("the agent's approval = %v, want 403 naming the human", err)
			}
			if q := r.approval(t, 4); q.Status != "pending" || len(r.fg.calls) != 0 {
				t.Fatalf("request 4 %s, calls %q: want it pending and no call", q.Status, r.fg.calls)
			}
		})
	}
	t.Run("the human", func(t *testing.T) {
		r := factoryRig(t, kernel.SourceGitHubSync)
		note, err := r.c.doApprove(t.Context(), inTurn(t, r, "member"), 4)
		if err != nil || note != "Approved pull request #9; factoryd merges it." ||
			!slices.Equal(r.fg.calls, []string{"POST /api/v1/repos/sf/code/pulls/9/reviews Bearer access-1", "SIGNAL approved t-m #9 by sebastian"}) {
			t.Fatalf("the human's approval = %q, %v, calls %q: want their review and their approval", note, err, r.fg.calls)
		}
	})
	t.Run("a template update in a wake", func(t *testing.T) {
		r := factoryRig(t, kernel.SourceTemplateUpdate)
		note, err := r.c.doApprove(t.Context(), inWake(t, r), 4)
		if err != nil || note != "Approved pull request #9; factoryd merges it." || !slices.Equal(r.fg.calls, []string{"SIGNAL approved t-m #9 by factory-chat"}) {
			t.Fatalf("the agent's approval = %q, %v, calls %q: want it signalled as factory-chat's", note, err, r.fg.calls)
		}
	})
}

// overruleCard seats fundRig's t-e at the deadlock ask: its live case 1
// holds two review findings and a red check's on head a1b2c3d.
func overruleCard(t *testing.T) *rig {
	t.Helper()
	r := fundRig(t)
	seatAsk(t, r, "t-e", casekinds.CaseFindingsRepeated, roomyFacts(func(f *cases.CaseFacts) {
		f.Head, f.PR, f.PROpen, f.Checks = "a1b2c3d", 9, true, "red"
		f.Findings, f.ReviewFindings = []string{"c1", "r1", "r2"}, []string{"r1", "r2"}
		f.FindingTexts = map[string]string{"c1": "checks: TestFlag failed", "r1": "rename the flag", "r2": "the flag lacks a test"}
	}))
	return r
}

// overruleOf is the resolution an overrule of overruleCard's review with
// reason takes: a re-verify with a drop verdict on each review finding, the
// reason the human's, and none on the red check's.
func overruleOf(reason string) cases.Resolution {
	drop := sessionfacts.CheckVerdict{State: sessionfacts.CheckDropped, Evidence: "the human overruled the review: " + reason}
	return cases.Resolution{Action: cases.ActReverify, Note: reason,
		Verdicts: map[string]sessionfacts.CheckVerdict{"rename the flag": drop, "the flag lacks a test": drop}}
}

// A case's form posts the answer its button names with its note. The overrule re-verifies
// with its drops and End the card closes with the note. An overrule with no note, or with a
// note past the answer's bound, is refused with no Act.
func TestAFacePressAnswersAsItsAnswer(t *testing.T) {
	press := func(t *testing.T, action, note string) (*rig, *httptest.ResponseRecorder) {
		t.Helper()
		r := overruleCard(t)
		ck, s := r.loggedIn(t)
		return r, r.do(post("/tasks/t-e/resolve", url.Values{"csrf": {s.csrf}, "case_id": {strconv.FormatInt(r.ownCase(t, "t-e", casekinds.CaseFindingsRepeated).ID, 10)}, "action": {action}, action + ".note": {note}}), ck)
	}
	r, rec := press(t, cases.ActReverify+"/overrule", "the spec names the flag")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the overrule = %d: %s", rec.Code, rec.Body)
	}
	if got, _ := actedOnce(t, r); !reflect.DeepEqual(got.Res, overruleOf("the spec names the flag")) {
		t.Fatalf("the overrule took %+v", got.Res)
	}
	r, rec = press(t, cases.ActClose, "done here")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the close = %d: %s", rec.Code, rec.Body)
	}
	if got, _ := actedOnce(t, r); got.Res.Action != cases.ActClose || got.Res.Note != "done here" {
		t.Fatalf("the close took %+v, want a close with the note", got.Res)
	}
	r, rec = press(t, cases.ActReverify+"/overrule", "")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Your reason is empty") || len(r.acted) != 0 {
		t.Fatalf("an overrule with no note = %d %q with %d Act calls; want 400 naming the field, none", rec.Code, rec.Body, len(r.acted))
	}
	r, rec = press(t, cases.ActReverify+"/overrule", strings.Repeat("x", activityio.MaxAnswer+1))
	if rec.Code != http.StatusBadRequest || len(r.acted) != 0 || len(r.fg.comments) != 0 {
		t.Fatalf("an overrule with a note past the answer's bound = %d with %d Act calls and %d comments; want 400, none, none", rec.Code, len(r.acted), len(r.fg.comments))
	}
	ck, _ := r.loggedIn(t)
	if ask := escalationOf(t, r, ck, "t-e"); !strings.Contains(ask, `name="`+cases.ActReverify+`/overrule.note" rows="2" maxlength="4000"`) {
		t.Errorf("the overrule's reason is not bounded at the answer's 4000 bytes:\n%s", ask)
	}
	r, rec = press(t, "no_such_answer", "")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Press one of the card's answers.") || strings.Contains(rec.Body.String(), "no_such_answer") || len(r.acted) != 0 {
		t.Fatalf("an unknown answer = %d %q with %d Act calls; want 400 saying what to press, none", rec.Code, rec.Body, len(r.acted))
	}
}

// A follow move's card merges the head its checks judged and no other: a
// press that names another head is refused with both, and nothing merges.
// A press while another part's move is in flight is refused with factoryd's
// reason. A press on the judged head then merges it, pinned.
func TestFollowCardMergesOnlyTheJudgedHead(t *testing.T) {
	const pull = "/api/v1/repos/sf/code/pulls/14"
	const judged, pushed = "abc1234aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "def5678bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	all := facefixtures.All()
	i := slices.IndexFunc(all, func(fx facefixtures.Fixture) bool {
		return fx.Group == facefixtures.GroupCard && fx.Kind == "factory pull request on a project without agents"
	})
	fx := all[i]
	fx.Task.Source, fx.Task.SHA = kernel.SourceFollow, judged
	r := newRig(t)
	ck, s := r.loggedIn(t)
	r.seedScene(fixtureScene(fx, all))
	press := func(head string) *httptest.ResponseRecorder {
		r.fg.setPullHead(pull, head)
		return r.do(post("/tasks/"+fx.Task.ID+"/answer", url.Values{"csrf": {s.csrf}, "value": {cases.ActApproveMerge}, "head": {head}}), ck)
	}
	want := "Pull request #14 is at def5678, and its checks judged abc1234: the factory merges only the judged head."
	if rec := press(pushed); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), want) || len(r.fg.merged) != 0 {
		t.Fatalf("a press on a pushed head = %d %q, merged %v; want 409 %q and no merge", rec.Code, rec.Body, r.fg.merged, want)
	}
	r.followFlight = "the move of part litellm is in flight"
	if rec := press(judged); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Pull request #14 waits: the move of part litellm is in flight.") || len(r.fg.merged) != 0 {
		t.Fatalf("a press in another move's flight = %d %q, merged %v; want 409 naming the flight and no merge", rec.Code, rec.Body, r.fg.merged)
	}
	r.followFlight = ""
	if rec := press(judged); rec.Code != http.StatusSeeOther || !slices.Equal(r.fg.merged, []string{pull + " " + judged}) {
		t.Fatalf("a press on the judged head = %d %q, merged %v; want the merge of %s", rec.Code, rec.Body, r.fg.merged, judged)
	}
}

// An agent's comment on a plan is refused with the one door the plan's
// state takes words through: a running plan's planner session reads a
// tell_card, and a plan that waits on its confirmation or rests takes a
// change request.
func TestAnAgentsCommentOnAPlanNamesTheDoorOfItsState(t *testing.T) {
	const head = "A comment on plan #7 is a change request its planner reads: "
	for status, want := range map[string]string{
		"running":       head + "tell its running or next planner session with `tell_card`.",
		"waiting-human": head + "ask for one with `request_changes`.",
		"done":          head + "ask for one with `request_changes`.",
	} {
		err := commentCheck(actor{decider: "agent"}, kernel.Task{Track: policy.TrackPlan, Status: status, IssueNumber: 7}, "Add the docs.")
		if err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", status, err, want)
		}
	}
}
