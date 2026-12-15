package console

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const infraProject = "ai-software-factory-infra"

// infraPR seats the fixtures' factory pull request card on the infra
// project, which runs no agents: its case waits at the human with Merge it
// and Reject and close it, and pull request #14's head is abc1234.
// sebastian writes sf/infra and approves it, as he does sf/code.
func infraPR(t *testing.T) (*rig, *http.Cookie, *session, kernel.Task) {
	t.Helper()
	all := facefixtures.All()
	i := slices.IndexFunc(all, func(fx facefixtures.Fixture) bool {
		return fx.Group == facefixtures.GroupCard && fx.Kind == "factory pull request on a project without agents"
	})
	if i < 0 {
		t.Fatal("no factory pull request fixture")
	}
	fx := all[i]
	fx.Task.Repository = "sf/infra"
	k := *fx.Case
	k.Repository = "sf/infra"
	fx.Case = &k
	s := fixtureScene(fx, all)
	s.project = labProject{infraProject, "sf/infra", "sebastian"}
	s.config = &policy.ProjectConfig{Repository: "sf/infra", MergeRule: policy.MergeHuman, Objects: policy.ObjectsSeed, Agents: policy.AgentsNone}
	r := newRig(t)
	ck, sess := r.loggedIn(t)
	r.seedScene(s)
	r.fg.setPullHead("/api/v1/repos/sf/infra/pulls/14", "abc1234")
	return r, ck, sess, fx.Task
}

// A project that runs no agents has its board like any project: the select
// offers it, its status line counts the waiting card, and an approver gets the
// case's Merge and Reject.
func TestAProjectWithoutAgentsHasItsBoard(t *testing.T) {
	r, ck, _, card := infraPR(t)
	rec := r.do(httptest.NewRequest(http.MethodGet, "/?project="+infraProject, nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /?project=%s = %d: %s", infraProject, rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, want := range []string{`<select id="project-filter" name="project">
<option value="ai-software-factory-code">ai-software-factory-code</option>
<option value="ai-software-factory-infra" selected>ai-software-factory-infra</option>
<option value="demo-app">demo-app</option>
</select>`, `data-project="ai-software-factory-infra"`, `<b class="n">1</b> need you`} {
		if !strings.Contains(body, want) {
			t.Errorf("the infra board lacks %s", want)
		}
	}
	if needs := col(t, body, "Needs you"); !strings.Contains(needs, `data-card="`+card.ID+`"`) {
		t.Errorf("Needs you lacks the card %s:\n%s", card.ID, needs)
	}
	opened := drawer(t, r, ck, card.ID, "overview")
	for key, label := range map[string]string{"choice:" + factoryd.ActApproveMerge: "Merge it", "choice:" + factoryd.ActDenyMerge: "Reject and close it"} {
		if f := answerForm(t, opened, key); f.Label != label {
			t.Errorf("the opened card's %s is labelled %q, want %q", key, f.Label, label)
		}
	}
}

// Merge it and Reject and close it on the infra board take the path a
// press on the code project's board takes: Act with the human's merge or
// reason, and the answer leads back to the infra board.
func TestAPressOnAProjectWithoutAgentsActs(t *testing.T) {
	const merge = "POST /api/v1/repos/sf/infra/pulls/14/merge Bearer access-1"
	r, ck, s, card := infraPR(t)
	rec := r.do(post("/tasks/"+card.ID+"/answer", url.Values{"csrf": {s.csrf}, "value": {factoryd.ActApproveMerge}, "head": {"abc1234"}, "project": {infraProject}}), ck)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?project="+infraProject {
		t.Fatalf("Merge it = %d to %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	if got, posts := actedOnce(t, r); got.TaskID != card.ID || got.Res.Action != factoryd.ActApproveMerge || !posts || !slices.Contains(r.fg.calls, merge) {
		t.Errorf("Act took %+v, Forgejo %q; want the merge as the human", got, r.fg.calls)
	}
	if back := r.do(httptest.NewRequest(http.MethodGet, rec.Header().Get("Location"), nil), ck); back.Code != http.StatusOK {
		t.Errorf("the board the press leads to = %d: %s", back.Code, back.Body)
	}

	r, ck, s, card = infraPR(t)
	const reason = "The runner image is not ready for this change."
	rec = r.do(post("/tasks/"+card.ID+"/answer", url.Values{"csrf": {s.csrf}, "value": {factoryd.ActDenyMerge}, "answer": {reason}, "project": {infraProject}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("Reject and close it = %d %q", rec.Code, rec.Body)
	}
	if got, _ := actedOnce(t, r); got.Res.Action != factoryd.ActDenyMerge || got.Res.Note != reason ||
		!slices.Equal(r.fg.closed, []string{"/api/v1/repos/sf/infra/pulls/14 closed"}) || slices.Contains(r.fg.calls, merge) {
		t.Errorf("Act took %+v, closed %v, calls %q; want the rejection with the reason and the pull request closed", got.Res, r.fg.closed, r.fg.calls)
	}
}

// A project without agents takes no card filed from the console: no agent
// would work it, and an issue opened on its repository goes to the human
// lane. No card of it waits on another: its cards wait on a human.
func TestAProjectWithoutAgentsTakesNoFiledCardAndNoDependency(t *testing.T) {
	r, ck, s, card := infraPR(t)
	const want = "Project ai-software-factory-infra runs no agents, so no card is filed on it here. " +
		"A human opens an issue on sf/infra instead, and the issue goes to the human lane.\n"
	for _, track := range []string{policy.TrackDirect, factoryd.LabelHuman} {
		rec := r.do(post("/tasks", url.Values{"csrf": {s.csrf}, "project": {infraProject}, "title": {"Rotate the token"}, "track": {track}}), ck)
		if rec.Code != http.StatusBadRequest || rec.Body.String() != want || len(r.fg.issues) != 0 {
			t.Errorf("filing on track %s = %d %q, %d issues; want 400 %q and none", track, rec.Code, rec.Body, len(r.fg.issues), want)
		}
	}

	other := card
	other.ID, other.IssueNumber = "t-infra-2", card.IssueNumber+1
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: other})
	r.tasks.mu.Unlock()
	_, err := r.c.setDependency(context.Background(), actor{s: s}, card.ID, other.ID, false)
	why := fmt.Sprintf("Card #%d waits on a human: an answer, an approval or a decision, not a card that has not started: one of its choices answers it (answer). Close ends it.", card.IssueNumber)
	if no := refusedWith(err); no == nil || no.status != http.StatusConflict || no.msg != why {
		t.Errorf("a dependency between infra cards: %v, want 409 %q", err, why)
	}
}
