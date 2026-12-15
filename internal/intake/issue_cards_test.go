package intake_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// issuesBlock is a card block of lines, set off from the prose before it.
func issuesBlock(lines ...string) string {
	return "\n\n```card\n" + strings.Join(lines, "\n") + "\n```"
}

// issuesOpen files an issue on codeRepo in the fake Forgejo, posted by
// poster with labels, and is its "issues" opened payload.
func issuesOpen(r *rig, poster, title, body string, labels ...string) map[string]any {
	is := r.fj.AddIssue(codeRepo, poster, title, body, labels...)
	return issuePayload("opened", is.Number, poster, title, body, labels...)
}

// issuesNumber is the issue number of payload p.
func issuesNumber(p map[string]any) int64 {
	return p["issue"].(map[string]any)["number"].(int64)
}

// issuesLabelled is p as Forgejo's issue_label delivery of sender, the
// issue carrying labels.
func issuesLabelled(p map[string]any, sender string, labels ...string) map[string]any {
	is := p["issue"].(map[string]any)
	out := issuePayload("label_updated", is["number"].(int64), is["user"].(map[string]string)["login"], is["title"].(string), is["body"].(string), labels...)
	out["sender"] = map[string]string{"login": sender}
	return out
}

// issuesDeliver posts p as eventType and fails the test on any answer but
// 200.
func issuesDeliver(r *rig, eventType string, p map[string]any) {
	r.t.Helper()
	if rr := r.post(eventType, p); rr.Code != http.StatusOK {
		r.t.Fatalf("%s: status = %d, body = %s", eventType, rr.Code, rr.Body)
	}
}

// issuesCard is the card of issue n of codeRepo, and whether there is one.
func issuesCard(r *rig, n int64) (kernel.Task, bool) {
	r.t.Helper()
	task, ok, err := r.pg.TaskByIssue(context.Background(), codeRepo, n)
	if err != nil {
		r.t.Fatal(err)
	}
	return task, ok
}

// issuesLabels are the labels issue n of codeRepo carries in the fake.
func issuesLabels(r *rig, n int64) []string {
	return slices.Clone(r.fj.Issue(codeRepo, n).Labels)
}

// issuesProject sets the code project, on process with tracks, as the
// policy in force, under the document budget b.
func issuesProject(r *rig, p policy.ProjectConfig, process string, tracks policy.Tracks, b policy.Budget) {
	tree := treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: p})
	tree.Document.Budget = b
	tree.Processes[process] = policy.Process{Tracks: tracks}
	r.setPolicy(tree)
}

// specTracks are a process with the direct track and the plan track.
var issuesSpecTracks = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder},
	Plan: &policy.Track{Class: "planner", Plan: &policy.PlanShape{MinCards: 1, MaxCards: 12, Foundation: true, Integration: true}}}

// A writer's agent issue is a queued agent card of the webhook: its
// priority from its label, the issue's time, its repro block's command,
// its title and body as the objective, the head of the payload's default
// branch, the policy's default budget and the direct track's class. Its
// workflow starts, its issue carries state/queued, the log names it, and
// no read asks Forgejo for the default branch the payload named.
func TestAWritersAgentIssueFilesAQueuedCard(t *testing.T) {
	logs := issuesCaptureLog(t)
	r := newRig(t, "issues")
	p := issuesOpen(r, writer, "Add the runner", "objective body\n\n```repro\nmake runner-check\n```", "agent", "priority/p1")
	n := issuesNumber(p)
	r.fj.Reset()
	issuesDeliver(r, "issues", p)
	task, ok := issuesCard(r, n)
	if !ok || issuesTaskCount(r) != 1 {
		t.Fatalf("card of #%d: %v, %d tasks; want one", n, ok, issuesTaskCount(r))
	}
	if task.Kind != "agent" || task.Source != kernel.SourceWebhook || task.Repository != codeRepo || task.Status != "queued" ||
		task.Track != "direct" || task.Author != writer || !task.AuthorWriter || task.Priority != 2 {
		t.Fatalf("card = %+v, want a queued direct agent card of the webhook by the writer at priority 2", task)
	}
	if want := time.Date(2026, 9, 28, 7, 0, 0, 0, time.UTC); !task.CreatedAt.Equal(want) {
		t.Fatalf("created = %s, want the issue's %s", task.CreatedAt, want)
	}
	if task.ReproCommand != "make runner-check" || task.Objective != "Add the runner\n\nobjective body\n\n```repro\nmake runner-check\n```" {
		t.Fatalf("repro %q, objective %q", task.ReproCommand, task.Objective)
	}
	if head := r.fj.Branch(codeRepo, "main"); head == "" || task.SHA != head || task.Gate != factoryd.GateIntake {
		t.Fatalf("sha %q gate %q, want main's head %q at the intake gate", task.SHA, task.Gate, head)
	}
	if task.BudgetEUR != 1.5 || !slices.Equal(task.RequiredCapabilities, []string{policy.ClassCoder}) {
		t.Fatalf("budget %v, capabilities %v; want the policy's 1.5 and [coder]", task.BudgetEUR, task.RequiredCapabilities)
	}
	if got := r.wf.Started(); !slices.Equal(got, []string{task.ID}) {
		t.Fatalf("started = %v, want %s", got, task.ID)
	}
	for _, req := range r.fj.Requests() {
		if req.Path == "/api/v1/repos/"+codeRepo {
			t.Fatalf("the repository was read for its default branch, which the payload named: %s %s", req.Method, req.Path)
		}
	}
	if labels := issuesLabels(r, n); !slices.Contains(labels, "state/queued") {
		t.Fatalf("labels = %v, want state/queued", labels)
	}
	if want := fmt.Sprintf("webhook intake: issue #%d on %s by %s: direct task %s", n, codeRepo, writer, task.ID); !strings.Contains(logs.String(), want) {
		t.Fatalf("log = %q, want %q", logs.String(), want)
	}
}

// Each track through the webhook, from an outside account and a writer:
// the card's status, kind, track and author standing, whether its
// workflow starts, its state label, and an outside account's writer
// labels taken off the issue. An improvement files no card.
func TestAnIssueFilesTheCardItsLabelsAndPosterAskFor(t *testing.T) {
	for _, tc := range []struct {
		poster     string
		labels     []string
		status     string // "" for no card
		kind       string
		track      string
		stateLabel string
	}{
		{"outsider", nil, "queued", "agent", "direct", "state/queued"},
		{"outsider", []string{"bug"}, "queued", "agent", "direct", "state/queued"},
		{"outsider", []string{"improvement"}, "", "", "", ""},
		{writer, []string{"question"}, "queued", "agent", "direct", "state/queued"},
		{writer, []string{"improvement"}, "", "", "", ""},
		{writer, []string{"human"}, "waiting-agent", "human", "", "state/waiting-agent"},
		// Forgejo applies any label an outsider's new-issue form posts:
		// the writers' track labels do not count from them
		{"outsider", []string{"human"}, "queued", "agent", "direct", "state/queued"},
		{"outsider", []string{"improvement", "agent"}, "", "", "", ""},
	} {
		t.Run(fmt.Sprintf("%s %v", tc.poster, tc.labels), func(t *testing.T) {
			r := newRig(t, "issues")
			labels := tc.labels
			if tc.poster == "outsider" {
				labels = append(slices.Clone(labels), "priority/p0")
			}
			p := issuesOpen(r, tc.poster, "It breaks", "body", labels...)
			n := issuesNumber(p)
			issuesDeliver(r, "issues", p)
			task, ok := issuesCard(r, n)
			if ok != (tc.status != "") {
				t.Fatalf("card filed %v, want %v", ok, tc.status != "")
			}
			writes := tc.poster == writer
			if ok && (task.Status != tc.status || task.Kind != tc.kind || task.Track != tc.track || task.Author != tc.poster ||
				task.AuthorWriter != writes || task.Priority != 0) {
				t.Fatalf("card = %+v, want status %s kind %s track %q author %s writer %v priority 0", task, tc.status, tc.kind, tc.track, tc.poster, writes)
			}
			started := r.wf.Started()
			if want := map[bool][]string{true: {task.ID}}[tc.status == "queued"]; !slices.Equal(started, want) {
				t.Fatalf("started = %v, want %v", started, want)
			}
			got := issuesLabels(r, n)
			if tc.stateLabel != "" && !slices.Contains(got, tc.stateLabel) ||
				tc.stateLabel == "" && slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, "state/") }) {
				t.Fatalf("labels = %v, want state label %q", got, tc.stateLabel)
			}
			if tc.poster == "outsider" && slices.ContainsFunc(got, func(l string) bool { return l == "agent" || l == "human" || l == "priority/p0" }) {
				t.Fatalf("labels = %v, want the outsider's agent, human and priority off", got)
			}
		})
	}
}

// An outside account's improvement files no card. A writer's agent label
// event files it as the poster's card on the direct track. An outside
// account's label event, one with no sender, the bot's, and a writer's
// edit that is no label event file nothing.
func TestAWritersAgentLabelFilesAnImprovement(t *testing.T) {
	r := newRig(t, "issues")
	p := issuesOpen(r, "outsider", "A wish", "body", "improvement")
	n := issuesNumber(p)
	issuesDeliver(r, "issues", p)
	if c := issuesTaskCount(r); c != 0 {
		t.Fatalf("tasks = %d, want none for an improvement", c)
	}
	r.fj.Label(codeRepo, n, "outsider", "agent", true)
	edited := issuesLabelled(p, writer, "improvement", "agent")
	edited["action"] = "edited"
	issuesDeliver(r, "issues", edited)
	for _, sender := range []string{"outsider", "", r.fj.BotUser} {
		issuesDeliver(r, "issue_label", issuesLabelled(p, sender, "improvement", "agent"))
	}
	if c, started := issuesTaskCount(r), r.wf.Started(); c != 0 || len(started) != 0 {
		t.Fatalf("tasks %d, started %q: an outside account's, no sender's or the bot's label files nothing", c, started)
	}
	r.fj.Label(codeRepo, n, writer, "agent", true)
	issuesDeliver(r, "issue_label", issuesLabelled(p, writer, "improvement", "agent"))
	got, ok := issuesCard(r, n)
	if !ok || got.Status != "queued" || got.Track != "direct" || got.SHA != r.fj.Branch(codeRepo, "main") || got.Gate != factoryd.GateIntake ||
		got.Author != "outsider" || got.AuthorWriter || !slices.Equal(r.wf.Started(), []string{got.ID}) {
		t.Fatalf("card = %+v, started %q: want the outsider's queued card at main's head, its workflow started", got, r.wf.Started())
	}
	if labels := issuesLabels(r, n); !slices.Contains(labels, "state/queued") {
		t.Fatalf("labels = %v, want state/queued", labels)
	}
}

// The card block's budget_eur asks for a budget, else the card takes its
// track's: 5 EUR for a direct card. The project's card maximum and the
// policy's task maximum of 10 cap it. Lines outside the block are prose.
func TestTheCardBudgetIsTheBlocksCappedElseTheTracks(t *testing.T) {
	r := newRig(t, "issues")
	b := policy.Budget{TaskDefaultEUR: 5, PlanEUR: 8, TaskMaxEUR: 10, DayEUR: 20, MonthEUR: 50}
	for _, tc := range []struct {
		body    string
		project float64
		want    float64
	}{
		{"Build it.", 0, 5},
		{"Build it." + issuesBlock("budget_eur: 15"), 15, 10},
		{"Build it." + issuesBlock("budget_eur: 9"), 0, 9},
		{issuesBlock("budget_eur: 40"), 8, 8},
		{issuesBlock("budget_eur: 7", "rung: frontier", "rung_reason: subtle"), 0, 7},
		{issuesBlock("rung: frontier", "rung_reason: the queue code is subtle"), 0, 5},
		{"Budget: 7 EUR\nFix internal/factoryd/rolltask.go", 0, 5},
		{issuesBlock("budget_eur: 1"), 0, 1},
	} {
		p := seedProject(codeRepo)
		if tc.project > 0 {
			p.Budget = &policy.ProjectBudget{MonthEUR: 50, TaskMaxEUR: tc.project}
		}
		issuesProject(r, p, "maintenance", directTracks, b)
		pl := issuesOpen(r, writer, "Add X", tc.body, "agent")
		issuesDeliver(r, "issues", pl)
		if got, ok := issuesCard(r, issuesNumber(pl)); !ok || got.BudgetEUR != tc.want {
			t.Errorf("%q with project maximum %g: budget %g (%v), want %g", tc.body, tc.project, got.BudgetEUR, ok, tc.want)
		}
	}
}

// A card's image comes from its card block's image where a writer filed
// it and the project pins that name; default and no line leave the card
// on its project's default image.
func TestTheImageIsTheBlocksPinnedName(t *testing.T) {
	r := newRig(t, "issues")
	p := seedProject(codeRepo)
	p.Images = map[string]policy.ImagePin{"chromium": {Tools: []string{"chromium"}}, "video": {Tools: []string{"ffmpeg"}}}
	issuesProject(r, p, "maintenance", directTracks, budget)
	for _, tc := range []struct{ body, image string }{
		{"Build it." + issuesBlock("image: chromium"), "chromium"},
		{"Build it." + issuesBlock("image: default"), ""},
		{"Image: the screenshot is broken", ""},
		{"Build it.", ""},
	} {
		pl := issuesOpen(r, writer, "Add X", tc.body, "agent")
		issuesDeliver(r, "issues", pl)
		if got, ok := issuesCard(r, issuesNumber(pl)); !ok || got.Image != tc.image {
			t.Errorf("%q: image %q (%v), want %q", tc.body, got.Image, ok, tc.image)
		}
	}
}

// A writer's plan label on a spec project files a plan card: the planner's
// class and the plan track's budget of 8 EUR, its track named. An outside
// account's plan label is taken off its issue, which is a direct card at
// the direct track's 5 EUR, its track open.
func TestAPlanLabelFilesAPlanCardFromAWriterOnly(t *testing.T) {
	r := newRig(t, "issues")
	p := seedProject(codeRepo)
	p.Process = "spec"
	issuesProject(r, p, "spec", issuesSpecTracks, policy.Budget{TaskDefaultEUR: 5, PlanEUR: 8, TaskMaxEUR: 15, DayEUR: 20, MonthEUR: 50})
	plan := issuesOpen(r, writer, "Build it", "body", "plan")
	issuesDeliver(r, "issues", plan)
	if got, _ := issuesCard(r, issuesNumber(plan)); got.Track != "plan" || got.Status != "queued" || !slices.Equal(got.RequiredCapabilities, []string{"planner"}) ||
		got.BudgetEUR != 8 || got.TrackOpen {
		t.Fatalf("writer's plan card = %+v, want queued on the plan track as planner at 8 EUR", got)
	}
	out := issuesOpen(r, "outsider", "Build it", "body", "plan")
	n := issuesNumber(out)
	issuesDeliver(r, "issues", out)
	if got, _ := issuesCard(r, n); got.Track != "direct" || got.Status != "queued" || !slices.Equal(got.RequiredCapabilities, []string{policy.ClassCoder}) ||
		got.BudgetEUR != 5 || !got.TrackOpen {
		t.Fatalf("outsider's card = %+v, want a direct card at 5 EUR, its track open", got)
	}
	if got := issuesLabels(r, n); slices.Contains(got, "plan") {
		t.Fatalf("labels = %v, want plan off", got)
	}
}

// A card block the factory cannot read makes no card: the heal pass's
// read of the issue leaves one comment that names what it found and what
// to change, and the refused state label.
func TestAnUnreadableCardBlockFilesNoCard(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"unknown key", "Build it." + issuesBlock("sizee: small"), "the key `sizee`"},
		{"the size, which no card has", "Build it.\n\n```card\nsize: small\n```", "the key `size`"},
		{"unpinned image", "Build it." + issuesBlock("image: nope"), "pins no sandbox images"},
		{"rung without reason", "Build it." + issuesBlock("rung: cheap"), "gives no reason"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, "issues")
			is := r.fj.AddIssue(codeRepo, writer, "Build", tc.body, "agent")
			if err := r.in.ResyncIssues(context.Background()); err != nil {
				t.Fatal(err)
			}
			if c := issuesTaskCount(r); c != 0 {
				t.Fatalf("tasks = %d, want none", c)
			}
			is = r.fj.Issue(codeRepo, is.Number)
			if len(is.Comments) != 1 || !strings.Contains(is.Comments[0].Body, tc.want) || !strings.Contains(is.Comments[0].Body, "Edit the card block") {
				t.Fatalf("comments = %+v, want one naming %q and the edit", is.Comments, tc.want)
			}
			if !slices.Contains(is.Labels, factoryd.StateRefused) {
				t.Errorf("labels = %v, want %s", is.Labels, factoryd.StateRefused)
			}
		})
	}
}
