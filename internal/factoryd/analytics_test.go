package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

func wantSums(t *testing.T, got, want map[string]float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("series = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("series = %v, want %v", got, want)
		}
	}
}

// Finish counts the task's outcome once, labelled with its project and
// merge rule (the repository and human when no project row names it), the
// alias of its last session and its attempts, and records its spend in
// EUR by alias and outcome: merged for a done task with a pull request.
// The merge itself is no outcome: the card counts when its chain ends it.
func TestFinishCountsTheOutcomeAndTheCost(t *testing.T) {
	fj := &prForgejo{labels: map[int64][]string{4: {"agent", "state/in-review"}}, pulls: map[int64]string{7: mergedAt(7, "m7")}}
	merged := prTask
	merged.Status, merged.PRNumber, merged.SpentEUR, merged.ModelAlias = "in-review", 7, 0.42, "big"
	merged.Usage.Attempts = 2
	r, store, _ := newActivityRunner(t, merged, fj)
	m, reader := testMetrics(t)
	r.completion.Metrics = m
	store.projects = []Project{{Name: "demo", Repository: "sf/repo", MergeRule: policy.MergeAuto}}
	if _, err := execActivity(t, r, ActivityFinish, "t1", "done", "pull request merged"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.EndCovered(context.Background(), "t1", 12); err != nil {
			t.Fatal(err)
		}
	}
	report := prTask
	report.ID, report.Status, report.SpentEUR, report.ModelAlias, report.Parent = "t-report", "running", 0.05, "small", "t1"
	report.Usage.Attempts = 1
	store.CreateTask(context.Background(), report)
	if _, err := execActivity(t, r, ActivityFinish, "t-report", "done", "report kept on the task, no issue comment"); err != nil {
		t.Fatal(err)
	}
	roll := prTask
	roll.ID, roll.Status, roll.PRNumber, roll.Source = "t-roll", "in-review", 8, SourceRoll
	store.CreateTask(context.Background(), roll)
	if _, err := execActivity(t, r, ActivityFinish, "t-roll", "done", "pull request merged by factory-merge"); err != nil {
		t.Fatal(err)
	}
	store.projects = []Project{}
	failed := prTask
	failed.ID, failed.Status, failed.SpentEUR, failed.ModelAlias = "t2", "running", 0.1, "small"
	failed.Usage.Attempts = 3
	store.CreateTask(context.Background(), failed)
	if _, err := execActivity(t, r, ActivityFinish, "t2", "failed", "3 attempts exhausted"); err != nil {
		t.Fatal(err)
	}

	wantSums(t, sums(t, reader, "factory.task.outcome"), map[string]float64{
		"attempts=2,merge_rule=auto,model_alias=big,process=none,project=demo,state=done,track=direct":         1,
		"attempts=1,merge_rule=auto,model_alias=small,process=none,project=demo,state=done,track=direct":       1,
		"attempts=0,merge_rule=auto,model_alias=none,process=none,project=demo,state=done,track=direct":        1,
		"attempts=3,merge_rule=human,model_alias=small,process=none,project=sf/repo,state=failed,track=direct": 1,
	})
	got := histograms(t, reader, "factory.task.cost")
	want := map[string]histPoint{
		"model_alias=big,outcome=merged,process=none,track=direct":   {1, 0.42},
		"model_alias=small,outcome=done,process=none,track=direct":   {1, 0.05},
		"model_alias=none,outcome=merged,process=none,track=direct":  {1, 0},
		"model_alias=small,outcome=failed,process=none,track=direct": {1, 0.1},
	}
	if len(got) != len(want) {
		t.Fatalf("cost = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("cost = %v, want %v", got, want)
		}
	}
}

// Every review answer counts once by verdict, strict_improvement and
// round; an answer that is no verdict (refused, failed, invalid) counts
// as none, and a roll's review, which asks no model, not at all.
func TestModelReviewCountsEachAnswer(t *testing.T) {
	m, reader := testMetrics(t)
	review := func(task Task, answer string, earlier ...Review) {
		t.Helper()
		r, _, _ := newGateRunner(t, task, &gateForgejo{diff: "diff --git a/x b/x\n+x\n"})
		r.cfg.Metrics = m
		r.supervisor = testSupervisorModel((&fakeLiteLLM{content: answer}).srv(t).URL)
		if _, err := execActivity(t, r, ActivityModelReview, "t1", PullRequest{Number: 9}, "c1", GateResults{}, earlier); err != nil {
			t.Fatal(err)
		}
	}
	concerns := Review{Verdict: "concerns", Summary: "s"}
	review(gateTask, `{"verdict":"concerns","summary":"no test","findings":["x: add a test"],"strict_improvement":false}`)
	review(gateTask, `{"verdict":"approve","summary":"tested","strict_improvement":true,"findings":[]}`, concerns)
	review(gateTask, `{"verdict":"approve","summary":"tested","strict_improvement":false,"findings":[]}`, concerns, concerns)
	review(gateTask, "LGTM")
	roll := gateTask
	roll.Source = SourceRoll
	review(roll, `{"verdict":"approve","summary":"never asked","findings":[],"strict_improvement":false}`)

	wantSums(t, sums(t, reader, "factory.review.verdict"), map[string]float64{
		"process=none,round=1,strict_improvement=false,track=direct,verdict=concerns": 1,
		"process=none,round=2,strict_improvement=true,track=direct,verdict=approve":   1,
		"process=none,round=3,strict_improvement=false,track=direct,verdict=approve":  1,
		"process=none,round=1,strict_improvement=unset,track=direct,verdict=none":     1,
	})
}

// A human's answer to an information request that raised the task's
// agent time, the poster's grant, counts one extra_time intervention; the
// same usage recorded again (a retried activity), usage that only grew by
// the agent's own work and a planner's retry time count none.
func TestRecordUsageCountsATimeGrant(t *testing.T) {
	task := prTask
	task.Usage = TaskUsage{AgentTime: 18 * time.Minute, Attempts: 3}
	r, store, _ := newActivityRunner(t, task, &prForgejo{})
	m, reader := testMetrics(t)
	r.cfg.Metrics = m
	store.Record(context.Background(), Event{TaskID: "t1", Kind: EventQuestionAnswered, Actor: "sebastian"})
	for _, u := range []TaskUsage{
		{AgentTime: 19 * time.Minute, Attempts: 3},
		{AgentTime: 19 * time.Minute, Attempts: 3, ExtraAttempts: 1, PosterAttempts: 1, ExtraTime: 9 * time.Minute},
		{AgentTime: 19 * time.Minute, Attempts: 3, ExtraAttempts: 1, PosterAttempts: 1, ExtraTime: 9 * time.Minute},
		{AgentTime: 25 * time.Minute, Attempts: 4, ExtraAttempts: 1, PosterAttempts: 1, ExtraTime: 9 * time.Minute},
		{AgentTime: 25 * time.Minute, Attempts: 4, ExtraAttempts: 1, PosterAttempts: 1, ExtraTime: 9 * time.Minute, RetryTime: 10 * time.Minute},
	} {
		if _, err := execActivity(t, r, ActivityRecordUsage, "t1", u); err != nil {
			t.Fatal(err)
		}
	}
	wantSums(t, sums(t, reader, "factory.human.intervention"), map[string]float64{"kind=extra_time,process=none,track=direct": 1})
}

// By hand: of the grants RecordUsage sees, only a poster's answer follows
// its own answer row and raises PosterAttempts, so agent time counts an
// extra_time intervention when PosterAttempts rose and the card's newest
// answer is a person's decision. A person's answer or extend counts one.
// The project agent's answer, posted on its own account or decided by it
// in a person's turn, the check-in's and factoryd's own count none, and so
// does a grant with no answer row. Of two answers the newer one decides. A
// grant that raises no poster attempt counts none after any answer: the
// audit's draw and the refunds are the factory's own, and a writer's
// change request at a cap counts in RecordGrant.
func TestRecordUsageCountsAPersonsTimeGrantAlone(t *testing.T) {
	person := Event{Kind: EventQuestionAnswered, Actor: "sebastian"}
	agentInTurn := Event{Kind: EventQuestionAnswered, Actor: "sebastian", Detail: map[string]any{"decider": "agent"}}
	for _, c := range []struct {
		name    string
		answers []Event
		poster  bool
		want    float64
	}{
		{"a person's answer", []Event{person}, true, 1},
		{"a person's extend", []Event{{Kind: EventSessionGranted, Actor: "sebastian"}}, true, 1},
		{"the agent's answer on its account", []Event{{Kind: EventQuestionAnswered, Actor: ChatUser}}, true, 0},
		{"the agent's answer in a person's turn", []Event{agentInTurn}, true, 0},
		{"the agent's extend in a person's turn", []Event{{Kind: EventSessionGranted, Actor: "sebastian", Detail: map[string]any{"decider": "agent"}}}, true, 0},
		{"the check-in's answer", []Event{{Kind: EventQuestionAnswered, Actor: CheckinDecider}}, true, 0},
		{"factoryd's answer", []Event{{Kind: EventQuestionAnswered, Actor: FactoryDecider}}, true, 0},
		{"no answer", nil, true, 0},
		{"a person's answer, then the agent's", []Event{person, agentInTurn}, true, 0},
		{"the agent's answer, then a person's", []Event{agentInTurn, person}, true, 1},
		{"the audit's draw or a refund after a person's answer", []Event{person}, false, 0},
		{"a change request at the cap after a person's extend", []Event{{Kind: EventSessionGranted, Actor: "sebastian"}}, false, 0},
		{"a change request at the cap with no answer row", nil, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			task := prTask
			task.Usage = TaskUsage{AgentTime: 18 * time.Minute, Attempts: 3}
			r, store, _ := newActivityRunner(t, task, &prForgejo{})
			m, reader := testMetrics(t)
			r.cfg.Metrics = m
			for _, e := range c.answers {
				e.TaskID = "t1"
				store.Record(context.Background(), e)
			}
			u := TaskUsage{AgentTime: 19 * time.Minute, Attempts: 3, ExtraAttempts: 1, ExtraTime: 9 * time.Minute}
			if c.poster {
				u.PosterAttempts = 1
			}
			if _, err := execActivity(t, r, ActivityRecordUsage, "t1", u); err != nil {
				t.Fatal(err)
			}
			want := map[string]float64{}
			if c.want > 0 {
				want["kind=extra_time,process=none,track=direct"] = c.want
			}
			wantSums(t, sums(t, reader, "factory.human.intervention"), want)
		})
	}
}

// By hand: a writer's change request at a cap buys its grant through
// RecordGrant, which names the writer. Agent time a person's change request
// bought counts one extra_time intervention, with no answer row before it,
// and once when the activity retries with the grant's identity;
// factory-chat's, the agent's own, counts none, and so does a grant of
// sessions alone.
func TestRecordGrantCountsAPersonsTimeAlone(t *testing.T) {
	for _, c := range []struct {
		name, by string
		d        policy.Draw
		runs     int
		want     float64
	}{
		{"a person's change request with agent time", "sebastian", policy.Draw{Sessions: 1, AgentTime: 9 * time.Minute}, 1, 1},
		{"a person's change request retried with its identity", "sebastian", policy.Draw{Sessions: 1, AgentTime: 9 * time.Minute}, 2, 1},
		{"factory-chat's change request with agent time", ChatUser, policy.Draw{Sessions: 1, AgentTime: 9 * time.Minute}, 1, 0},
		{"a person's change request of a session alone", "sebastian", policy.Draw{Sessions: 1}, 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newFactsRig(t)
			m, reader := testMetrics(t)
			g.r.cfg.Metrics = m
			for range c.runs {
				if err := g.r.RecordGrant(context.Background(), "t1", c.by, c.d, IdentityKey(EventCardExtended, "run-1", "4")); err != nil {
					t.Fatal(err)
				}
			}
			want := map[string]float64{}
			if c.want > 0 {
				want["kind=extra_time,process=none,track=direct"] = c.want
			}
			wantSums(t, sums(t, reader, "factory.human.intervention"), want)
		})
	}
}

// A session records the alias of its model on the task: the last
// session's is the task's.
func TestSessionRecorderKeepsTheModelAlias(t *testing.T) {
	store := newFakeStore()
	store.CreateTask(context.Background(), Task{ID: "t1", Status: "running", Track: "direct"})
	for _, model := range []string{"factory/small", "factory/big"} {
		if _, err := NewSessionRecorder(context.Background(), store, &fakeObjectStore{}, redact.New(), "t1", "s-"+model, "", model); err != nil {
			t.Fatal(err)
		}
	}
	if got, _, _ := store.Task(context.Background(), "t1"); got.ModelAlias != "big" {
		t.Fatalf("model alias = %q, want the last session's", got.ModelAlias)
	}
}

// A comment that answers a task waiting on a human counts once: a
// writer's on a task waiting for a human's answer is an escalation
// answer, the poster's on a task waiting for the poster a poster answer.
// A redelivery, an untrusted stranger, the project agent's factory-chat
// (a writer, but no human) and a comment on a running task count nothing.
func TestAnswersCountAsInterventions(t *testing.T) {
	in, store, _ := newTestIntake(t)
	m, reader := testMetrics(t)
	in.Metrics = m
	store.tasks["t-h"] = Task{ID: "t-h", Repository: "sf/ai-software-factory-code", Status: "waiting-human", IssueNumber: 30, Kind: "agent"}
	store.tasks["t-p"] = Task{ID: "t-p", Repository: "sf/ai-software-factory-code", Status: "waiting-poster", IssueNumber: 31, Kind: "agent", Author: "visitor"}
	store.tasks["t-r"] = Task{ID: "t-r", Repository: "sf/ai-software-factory-code", Status: "running", IssueNumber: 32, Kind: "agent"}
	comment := func(issue int, user string, id int) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{
			"action":     "created",
			"issue":      map[string]any{"number": issue, "user": map[string]string{"login": "visitor"}},
			"comment":    map[string]any{"id": id, "user": map[string]string{"login": user}, "body": "an answer"},
			"repository": map[string]any{"full_name": "sf/ai-software-factory-code"},
		})
		if rr := postWebhook(in, "issue_comment", b, sign(webhookSecret, b)); rr.Code != http.StatusOK {
			t.Fatalf("%s: status %d", user, rr.Code)
		}
	}
	comment(30, "sebastian", 1)
	comment(30, "sebastian", 1)
	comment(30, "mallory", 2)
	comment(31, "visitor", 3)
	comment(31, "stranger", 4)
	comment(31, "sebastian", 5)
	comment(32, "sebastian", 6)
	comment(30, ChatUser, 7)
	comment(31, ChatUser, 8)
	wantSums(t, sums(t, reader, "factory.human.intervention"), map[string]float64{
		"kind=escalation_answer,process=none,track=none": 2,
		"kind=poster_answer,process=none,track=none":     1,
	})
}

// An ending outside a workflow counts its outcome as Finish does: a
// person's card whose issue closed, once.
func TestIntakeEndingsCountTheOutcome(t *testing.T) {
	in, store, _ := newTestIntake(t)
	m, reader := testMetrics(t)
	in.Metrics = m
	store.tasks["t-h"] = Task{ID: "t-h", Repository: "sf/ai-software-factory-code", Status: "waiting-human", IssueNumber: 31, Kind: "human"}
	for _, issue := range []int{31, 31} {
		b, _ := json.Marshal(map[string]any{"action": "closed", "issue": map[string]any{"number": issue, "user": map[string]string{"login": "visitor"}},
			"repository": map[string]any{"full_name": "sf/ai-software-factory-code"}, "sender": map[string]string{"login": "sebastian"}})
		if rr := postWebhook(in, "issues", b, sign(webhookSecret, b)); rr.Code != http.StatusOK {
			t.Fatalf("close #%d: status %d", issue, rr.Code)
		}
	}
	wantSums(t, sums(t, reader, "factory.task.outcome"), map[string]float64{
		"attempts=0,merge_rule=human,model_alias=none,process=none,project=sf-ai-software-factory-code,state=done,track=none": 1,
	})
}

// A human's decision on a factory pull request counts when its webhook
// event is new (a redelivery, under the same or a new delivery id, is not), from the console (which acts as the human in Forgejo) and
// from Forgejo alike: an approving review, a review asking for changes,
// and a close without a merge. The bot's close, a merge, an untrusted
// reviewer and the reviews of the project agent's factory-chat, the
// agent's decision, count nothing.
func TestIntakeCountsPullRequestDecisions(t *testing.T) {
	in, store, _ := newTestIntake(t)
	m, reader := testMetrics(t)
	in.Metrics = m
	store.tasks["t-pr"] = Task{ID: "t-pr", Repository: "sf/ai-software-factory-code", Status: "in-review", Kind: "agent", PRNumber: 21}
	send := func(event, action, sender string, merged bool, delivery string) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{
			"action": action,
			"pull_request": map[string]any{"number": 21, "merged": merged,
				"head": map[string]any{"ref": "factory/t-pr", "sha": "h1", "repo": map[string]any{"full_name": "factory-agent/ai-software-factory-code"}}},
			"repository": map[string]any{"full_name": "sf/ai-software-factory-code"},
			"sender":     map[string]string{"login": sender},
			"review":     map[string]any{"content": "r"},
		})
		req := httptest.NewRequest(http.MethodPost, "/webhooks/forgejo", bytes.NewReader(b))
		req.Header.Set("X-Forgejo-Event-Type", event)
		req.Header.Set("X-Forgejo-Signature", sign(webhookSecret, b))
		req.Header.Set("X-Forgejo-Delivery", delivery)
		rr := httptest.NewRecorder()
		in.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s %s: status %d: %s", event, sender, rr.Code, rr.Body)
		}
	}
	send("pull_request_review_approved", "reviewed", "sebastian", false, "d1")
	send("pull_request_review_approved", "reviewed", "sebastian", false, "d1")
	// Forgejo's redelivery sends the same review under a new delivery id
	send("pull_request_review_approved", "reviewed", "sebastian", false, "d1-redelivered")
	send("pull_request_review_approved", "reviewed", "mallory", false, "d2")
	send("pull_request_review_rejected", "reviewed", "sebastian", false, "d3")
	send("pull_request", "closed", "factory-agent", false, "d4")
	send("pull_request", "closed", "sebastian", false, "d5")
	send("pull_request", "closed", "sebastian", false, "d6")
	send("pull_request_review_approved", "reviewed", ChatUser, false, "d7")
	send("pull_request_review_rejected", "reviewed", ChatUser, false, "d8")
	wantSums(t, sums(t, reader, "factory.human.intervention"), map[string]float64{
		"kind=approve,process=none,track=none": 1, "kind=request_changes,process=none,track=none": 1, "kind=reject,process=none,track=none": 1,
	})
}

// factory-projects' close of a factory pull request (closeTemplateUpdate)
// is factoryd's own, and factory-chat's the project agent's: its card's
// workflow hears it, but it counts no reject. A person's close of another
// counts one.
func TestIntakeCountsNoRejectByTheProjectsAccount(t *testing.T) {
	in, store, _ := newTestIntake(t)
	m, reader := testMetrics(t)
	in.Metrics, in.ProjectsUser = m, "factory-projects"
	for id, pr := range map[string]int64{"t-tu1": 21, "t-tu2": 22, "t-tu3": 23} {
		store.tasks[id] = Task{ID: id, Repository: "sf/ai-software-factory-code", Status: "in-review", Kind: "agent", Source: SourceTemplateUpdate, PRNumber: pr}
	}
	for _, c := range []struct {
		pr     int
		sender string
	}{{21, "factory-projects"}, {22, "sebastian"}, {23, ChatUser}} {
		b, _ := json.Marshal(map[string]any{
			"action": "closed",
			"pull_request": map[string]any{"number": c.pr, "merged": false,
				"head": map[string]any{"ref": "factory/template-update", "sha": "h1", "repo": map[string]any{"full_name": "factory-projects/ai-software-factory-code"}}},
			"repository": map[string]any{"full_name": "sf/ai-software-factory-code"},
			"sender":     map[string]string{"login": c.sender},
		})
		if rr := postWebhook(in, "pull_request", b, sign(webhookSecret, b)); rr.Code != http.StatusOK {
			t.Fatalf("%s closed #%d: status %d", c.sender, c.pr, rr.Code)
		}
	}
	if got, want := workflowsOf(in).signals, []string{"t-tu1 pr_closed factory-projects #21: ", "t-tu2 pr_closed sebastian #22: ", "t-tu3 pr_closed factory-chat #23: "}; !slices.Equal(got, want) {
		t.Fatalf("signals %q, want %q", got, want)
	}
	wantSums(t, sums(t, reader, "factory.human.intervention"), map[string]float64{"kind=reject,process=none,track=none": 1})
}

// The four task metrics carry the task row's process and track, none where
// the row holds none (a roll's process): the outcome and the cost at
// Finish, the review answer, and a human's intervention from the
// workflow's usage and from the intake.
func TestMetricsCarryProcessAndTrack(t *testing.T) {
	ctx := context.Background()
	m, reader := testMetrics(t)
	card := prTask
	card.Status, card.PRNumber, card.SpentEUR, card.ModelAlias, card.Process = "in-review", 7, 0.3, "small", "spec"
	card.Usage = TaskUsage{AgentTime: 18 * time.Minute, Attempts: 1}
	r, store, _ := newActivityRunner(t, card, &prForgejo{labels: map[int64][]string{4: {"agent", "state/in-review"}}, pulls: map[int64]string{7: mergedAt(7, "m7")}})
	r.cfg.Metrics, r.completion.Metrics = m, m
	store.projects = []Project{{Name: "linkshort", Repository: "sf/repo"}}
	store.Record(ctx, Event{TaskID: "t1", Kind: EventQuestionAnswered, Actor: "sebastian"})
	if _, err := execActivity(t, r, ActivityRecordUsage, "t1", TaskUsage{AgentTime: 19 * time.Minute, Attempts: 1, PosterAttempts: 1, ExtraTime: 9 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := execActivity(t, r, ActivityFinish, "t1", "done", "pull request merged"); err != nil {
		t.Fatal(err)
	}
	if err := r.EndCovered(ctx, "t1", 12); err != nil {
		t.Fatal(err)
	}
	roll := prTask
	roll.ID, roll.Status, roll.Source = "t-roll", "in-review", SourceRoll
	store.CreateTask(ctx, roll)
	if _, err := execActivity(t, r, ActivityFinish, "t-roll", "failed", "checks red"); err != nil {
		t.Fatal(err)
	}
	wantSums(t, sums(t, reader, "factory.task.outcome"), map[string]float64{
		"attempts=1,merge_rule=human,model_alias=small,process=spec,project=linkshort,state=done,track=direct":  1,
		"attempts=0,merge_rule=human,model_alias=none,process=none,project=linkshort,state=failed,track=direct": 1,
	})
	if got, want := histograms(t, reader, "factory.task.cost"), map[string]histPoint{
		"model_alias=small,outcome=merged,process=spec,track=direct": {1, 0.3},
		"model_alias=none,outcome=failed,process=none,track=direct":  {1, 0},
	}; !maps.Equal(got, want) {
		t.Fatalf("cost = %v, want %v", got, want)
	}

	reviewed := gateTask
	reviewed.Process = "maintenance"
	g, _, _ := newGateRunner(t, reviewed, &gateForgejo{diff: "diff --git a/x b/x\n+x\n"})
	g.cfg.Metrics = m
	g.supervisor = testSupervisorModel((&fakeLiteLLM{content: `{"verdict":"concerns","summary":"no test","findings":[],"strict_improvement":false}`}).srv(t).URL)
	if _, err := execActivity(t, g, ActivityModelReview, "t1", PullRequest{Number: 9}, "c1", GateResults{}, []Review(nil)); err != nil {
		t.Fatal(err)
	}
	wantSums(t, sums(t, reader, "factory.review.verdict"), map[string]float64{
		"process=maintenance,round=1,strict_improvement=false,track=direct,verdict=concerns": 1,
	})

	in, istore, _ := newTestIntake(t)
	in.Metrics = m
	istore.tasks["t-pr"] = Task{ID: "t-pr", Repository: "sf/ai-software-factory-code", Status: "in-review", Kind: "agent", PRNumber: 21, Track: "direct", Process: "maintenance"}
	b, _ := json.Marshal(map[string]any{
		"action": "reviewed",
		"pull_request": map[string]any{"number": 21,
			"head": map[string]any{"ref": "factory/t-pr", "sha": "h1", "repo": map[string]any{"full_name": "factory-agent/ai-software-factory-code"}}},
		"repository": map[string]any{"full_name": "sf/ai-software-factory-code"},
		"sender":     map[string]string{"login": "sebastian"},
		"review":     map[string]any{"content": "r"},
	})
	post(t, in, "pull_request_review_approved", b)
	wantSums(t, sums(t, reader, "factory.human.intervention"), map[string]float64{
		"kind=extra_time,process=spec,track=direct":     1,
		"kind=approve,process=maintenance,track=direct": 1,
	})
}

// A report task's row holds its own track and no process; its metrics
// carry its parent's process and track.
func TestReportMetricsTakeParentTrack(t *testing.T) {
	ctx := context.Background()
	m, reader := testMetrics(t)
	parent := prTask
	parent.Track, parent.Process = "plan", "spec"
	r, store, _ := newActivityRunner(t, parent, &prForgejo{labels: map[int64][]string{4: {"plan", "state/running"}}})
	r.completion.Metrics = m
	store.projects = []Project{{Name: "demo", Repository: "sf/repo"}}
	store.CreateTask(ctx, Task{ID: "t-direct", Status: "running", Repository: "sf/repo", IssueNumber: 5, Track: "direct", Process: "maintenance"})
	for _, report := range []Task{
		{ID: "t-screen-plan", Parent: "t1", IssueNumber: 4},
		{ID: "t-screen-direct", Parent: "t-direct", IssueNumber: 5},
	} {
		report.Status, report.Repository, report.Source, report.Track, report.ModelAlias, report.SpentEUR = "running", "sf/repo", SourceScreening, "direct", "small", 0.05
		report.Usage.Attempts = 1
		if err := store.CreateTask(ctx, report); err != nil {
			t.Fatal(err)
		}
		if _, err := execActivity(t, r, ActivityFinish, report.ID, "done", "report posted"); err != nil {
			t.Fatal(err)
		}
	}
	wantSums(t, sums(t, reader, "factory.task.outcome"), map[string]float64{
		"attempts=1,merge_rule=human,model_alias=small,process=spec,project=demo,state=done,track=plan":          1,
		"attempts=1,merge_rule=human,model_alias=small,process=maintenance,project=demo,state=done,track=direct": 1,
	})
	if got, want := histograms(t, reader, "factory.task.cost"), map[string]histPoint{
		"model_alias=small,outcome=done,process=spec,track=plan":          {1, 0.05},
		"model_alias=small,outcome=done,process=maintenance,track=direct": {1, 0.05},
	}; !maps.Equal(got, want) {
		t.Fatalf("cost = %v, want %v", got, want)
	}
}
