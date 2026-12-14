package intake_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// issuesPersonsCard fails the test unless the card of issue n is a
// person's card waiting on its face, with no track, no class and no
// reproduction command, and nothing started; it is that card.
func issuesPersonsCard(r *rig, n int64) kernel.Task {
	r.t.Helper()
	got, ok := issuesCard(r, n)
	if !ok || got.Kind != "human" || got.Status != "waiting-agent" || got.Track != "" || len(got.RequiredCapabilities) != 0 ||
		got.ReproCommand != "" || got.SHA != "" || got.EnforcedSpent() != 0 {
		r.t.Fatalf("card = %+v (%v), want a person's card waiting on its face", got, ok)
	}
	if started := r.wf.Started(); len(started) != 0 {
		r.t.Fatalf("started %q, want nothing", started)
	}
	return got
}

// A writer's human issue is a person's card: no branch head is read for
// it, its issue mirrors its status, and it asks the issue's title.
func TestAHumanIssueIsAPersonsCard(t *testing.T) {
	r := newRig(t, "issues")
	p := issuesOpen(r, writer, "Needs a decision", "please look", "human")
	n := issuesNumber(p)
	r.fj.Reset()
	issuesDeliver(r, "issues", p)
	task := issuesPersonsCard(r, n)
	for _, req := range r.fj.Requests() {
		if strings.HasSuffix(req.Path, "/branches/main") || req.Path == "/api/v1/repos/"+codeRepo {
			t.Fatalf("Forgejo was read for a branch head: %s %s", req.Method, req.Path)
		}
	}
	if labels := issuesLabels(r, n); !slices.Contains(labels, "state/waiting-agent") {
		t.Fatalf("labels = %v, want state/waiting-agent", labels)
	}
	asks := issuesAsked(r, task.ID)
	if len(asks) != 1 || asks[0].Ask != "Needs a decision" || asks[0].Why != "filed by sebastian for a human, so no agent works on it" ||
		asks[0].Info != "please look" || !slices.Equal(asks[0].Labels(), []string{"I did it", "Have the factory do it", "Not now"}) {
		t.Fatalf("asks = %+v, want the issue asked as the question", asks)
	}
}

// Every issue of a project on agents none is a person's card, its labels
// as filed, and runs nothing. The heal pass ends it when a writer closes
// it, reading writers with the project's own read token. An issue of a
// repository no project names is ignored.
func TestAProjectWithoutAgentsFilesEveryIssueToAHuman(t *testing.T) {
	r := newRig(t, "issues")
	none := seedProject(codeRepo)
	none.Agents = policy.AgentsNone
	issuesProject(r, none, "maintenance", directTracks, budget)
	p := issuesOpen(r, writer, "Rotate the key", "please", "agent", "bug")
	n := issuesNumber(p)
	elsewhere := issuePayload("opened", 22, writer, "Rotate the key", "please", "agent")
	elsewhere["repository"] = map[string]any{"full_name": "sf/elsewhere", "default_branch": "main"}
	issuesDeliver(r, "issues", p)
	issuesDeliver(r, "issues", elsewhere)
	if c := issuesTaskCount(r); c != 1 {
		t.Fatalf("tasks = %d, want the project's issue's alone", c)
	}
	task := issuesPersonsCard(r, n)
	if !task.AuthorWriter {
		t.Fatalf("card = %+v, want its writer author", task)
	}
	r.fj.Close(codeRepo, n, writer)
	if err := r.in.Resync(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := r.pg.Task(context.Background(), task.ID); got.Status != "done" {
		t.Fatalf("after a writer's close: %s, want done", got.Status)
	}
	var auth []string
	for _, req := range r.fj.Requests() {
		if strings.HasSuffix(req.Path, "/collaborators") || strings.HasSuffix(req.Path, "/assignees") {
			auth = append(auth, req.Auth)
		}
	}
	want := "token " + seeded[policy.SecretCIRegistrar]
	if len(auth) == 0 || slices.ContainsFunc(auth, func(a string) bool { return a != want }) {
		t.Fatalf("writers read with %q, want %q alone", auth, want)
	}
}

// A project switched to agents none restarts none of its queued agent
// cards, not on a redelivery and not in the heal pass: they move to the
// human lane, asking their issue's title, in one question_asked row.
func TestQueuedCardsOfAProjectWithoutAgentsMoveToTheHumanLane(t *testing.T) {
	none := seedProject(codeRepo)
	none.Agents = policy.AgentsNone
	want := factoryd.HumanQuestion{Ask: "Add the runner", Why: "filed by sebastian for an agent, and the project runs no agents now", Info: "objective body",
		Choices: []factoryd.QuestionChoice{{Value: factoryd.AnswerDone, Label: "I did it"}, {Value: factoryd.AnswerPark, Label: "Not now"}}}
	for _, via := range []string{"redelivery", "heal pass"} {
		t.Run(via, func(t *testing.T) {
			r := newRig(t, "issues")
			ctx := context.Background()
			p := issuesOpen(r, writer, "Add the runner", "objective body", "agent")
			n := issuesNumber(p)
			if err := r.pg.CreateTask(ctx, kernel.Task{ID: "t-q", Repository: codeRepo, Status: "queued", Kind: "agent", Track: "direct", IssueNumber: n,
				Objective: "Add the runner\n\nobjective body", Author: writer, Source: factoryd.SourceWebhook}); err != nil {
				t.Fatal(err)
			}
			issuesProject(r, none, "maintenance", directTracks, budget)
			if via == "redelivery" {
				issuesDeliver(r, "issues", p)
			} else if err := r.in.ResyncIssues(ctx); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := r.pg.Task(ctx, "t-q"); got.Kind != "human" || got.Status != "waiting-agent" || len(r.wf.Started()) != 0 {
				t.Fatalf("card %+v, started %v", got, r.wf.Started())
			}
			issuesDeepAsk(r, "t-q", want)
			rows, err := r.pg.TaskEventsOfKind(ctx, "t-q", factoryd.EventQuestionAsked, 10)
			if err != nil {
				t.Fatal(err)
			}
			if d := rows[0].Detail; rows[0].Via != factoryd.ViaFactoryd || d["source"] != factoryd.SourceWebhook || !slices.Equal(want.Labels(), []string{"I did it", "Not now"}) ||
				!slices.Equal(issuesStrings(d["choices"]), []string{"I did it", "Not now"}) {
				t.Fatalf("question_asked row %+v", rows[0])
			}
			if labels := issuesLabels(r, n); !slices.Contains(labels, "state/waiting-agent") {
				t.Fatalf("labels = %v, want state/waiting-agent", labels)
			}
			// the heal pass's read of the moved card on its open issue ends nothing
			moved, _, _ := r.pg.Task(ctx, "t-q")
			if err := r.in.Resync(ctx, moved); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := r.pg.Task(ctx, "t-q"); got.Status != "waiting-agent" {
				t.Fatalf("after the heal pass's read: %s, want waiting-agent", got.Status)
			}
		})
	}
}

// issuesStrings is v, a JSON array of strings, as a slice.
func issuesStrings(v any) []string {
	var out []string
	for _, s := range v.([]any) {
		out = append(out, s.(string))
	}
	return out
}

// An issue whose reproduction command breaks the sandbox rule files no
// agent card: a person's card that asks the poster to file it again,
// naming the rule, once.
func TestASandboxBreakingReproFilesAPersonsCard(t *testing.T) {
	for _, tc := range []struct{ label, cmd, rule string }{
		{"agent", "cd /tmp/x && make repro", "runs cd out of the checked-out worktree: the sandbox has one checkout, the command runs in place"},
		{"agent", "git worktree add /tmp/w HEAD", "creates a git worktree: the sandbox has one checkout, the command runs in place"},
		{"bug", "cd /tmp/x && make repro", "runs cd out of the checked-out worktree: the sandbox has one checkout, the command runs in place"},
	} {
		t.Run(tc.label+" "+tc.cmd, func(t *testing.T) {
			r := newRig(t, "issues")
			p := issuesOpen(r, writer, "It breaks", "Fix it.\n\n```repro\n"+tc.cmd+"\n```\n", tc.label)
			issuesDeliver(r, "issues", p)
			got := issuesPersonsCard(r, issuesNumber(p))
			if c := issuesTaskCount(r); c != 1 {
				t.Fatalf("tasks = %d, want one", c)
			}
			issuesDeepAsk(r, got.ID, factoryd.HumanQuestion{
				Ask:      "Write the reproduction command so the sandbox can run it, then file the issue again",
				Why:      "The reproduction command sebastian wrote for “It breaks” breaks the sandbox rule, so no agent works on the issue",
				Happened: "The command " + tc.rule + ".",
				Choices:  []factoryd.QuestionChoice{{Value: factoryd.AnswerDone, Label: "I did it"}, {Value: factoryd.AnswerPark, Label: "Not now"}},
			})
		})
	}
}

// A card whose directories all sit under workflow directories is a
// person's card from its filing, because the worker refuses the push; one
// path elsewhere, or none, files the agent card.
func TestAWorkflowOnlyCardIsAPersonsCard(t *testing.T) {
	for _, tc := range []struct {
		dirs  string
		human bool
	}{
		{".forgejo/workflows/pr.yml", true},
		{".forgejo/workflows/pr.yml, internal/x.go", false},
		{".github/x.yml, .gitea/y.yml", true},
		{"", false},
	} {
		t.Run(tc.dirs, func(t *testing.T) {
			r := newRig(t, "issues")
			body := "Fix the CI."
			if tc.dirs != "" {
				body += issuesBlock("directories: " + tc.dirs)
			}
			p := issuesOpen(r, writer, "A card", body, "agent")
			issuesDeliver(r, "issues", p)
			if !tc.human {
				if got, ok := issuesCard(r, issuesNumber(p)); !ok || got.Kind != "agent" || len(r.wf.Started()) != 1 {
					t.Fatalf("card = %+v, started %q; want the agent card started", got, r.wf.Started())
				}
				return
			}
			got := issuesPersonsCard(r, issuesNumber(p))
			if !strings.Contains(got.Objective, "Fix the CI.") {
				t.Fatalf("objective %q, want the brief in the card's text", got.Objective)
			}
			issuesDeepAsk(r, got.ID, factoryd.HumanQuestion{
				Ask:     "A card",
				Why:     "The factory's push rule keeps agents out of workflow files, so a human does this card",
				Choices: []factoryd.QuestionChoice{{Value: factoryd.AnswerDone, Label: "I did it"}, {Value: factoryd.AnswerPark, Label: "Not now"}},
			})
		})
	}
}
