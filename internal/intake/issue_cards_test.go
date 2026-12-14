package intake_test

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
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

// issuesAsked are the questions of card id's question_asked rows.
func issuesAsked(r *rig, id string) []factoryd.HumanQuestion {
	r.t.Helper()
	rows, err := r.pg.TaskEventsOfKind(context.Background(), id, factoryd.EventQuestionAsked, 10)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []factoryd.HumanQuestion
	for _, e := range rows {
		q := factoryd.HumanQuestion{Choices: factoryd.AskOffers(e.Detail)}
		q.Ask, _ = e.Detail["ask"].(string)
		q.Why, _ = e.Detail["why"].(string)
		q.Info, _ = e.Detail["info"].(string)
		q.Happened, _ = e.Detail["happened"].(string)
		out = append(out, q)
	}
	return out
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
	if task.Kind != "agent" || task.Source != factoryd.SourceWebhook || task.Repository != codeRepo || task.Status != "queued" ||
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

// The card block's carry_pr and roadmap_item reach the card.
func TestTheCardBlockCarriesAPullRequestAndARoadmapItem(t *testing.T) {
	r := newRig(t, "issues")
	carry := issuesOpen(r, writer, "Carry the work", "carry pull request #9's commits to green checks"+issuesBlock("carry_pr: 9"), "agent")
	item := issuesOpen(r, writer, "Build roadmap 276", "the plan's item"+issuesBlock("roadmap_item: 276"), "agent")
	issuesDeliver(r, "issues", carry)
	issuesDeliver(r, "issues", item)
	if got, ok := issuesCard(r, issuesNumber(carry)); !ok || got.CarryPR != 9 {
		t.Fatalf("carry card = %+v (%v), want CarryPR 9", got, ok)
	}
	if got, ok := issuesCard(r, issuesNumber(item)); !ok || got.RoadmapItem != 276 {
		t.Fatalf("roadmap card = %+v (%v), want RoadmapItem 276", got, ok)
	}
}

// A state label the mirror cannot write leaves the delivery answered and
// the card filed.
func TestAFailedStateLabelFailsNoDelivery(t *testing.T) {
	r := newRig(t, "issues")
	p := issuesOpen(r, writer, "Add Z", "body", "agent")
	r.fj.Fail("PUT /api/v1/repos/{owner}/{repo}/issues/{n}/labels", http.StatusInternalServerError, `{"message":"forgejo unavailable"}`)
	issuesDeliver(r, "issues", p)
	if _, ok := issuesCard(r, issuesNumber(p)); !ok || issuesTaskCount(r) != 1 {
		t.Fatalf("card filed %v, %d tasks; want the one card despite the label", ok, issuesTaskCount(r))
	}
}

// A second delivery of the same issue files no second card; the bot's own
// issue files none.
func TestARedeliveryAndTheBotsIssueFileNoCard(t *testing.T) {
	r := newRig(t, "issues")
	p := issuesOpen(r, writer, "Add Y", "body", "agent")
	issuesDeliver(r, "issues", p)
	issuesDeliver(r, "issue_label", p)
	if n := issuesTaskCount(r); n != 1 {
		t.Fatalf("tasks = %d, want one across both deliveries", n)
	}
	issuesDeliver(r, "issues", issuesOpen(r, r.fj.BotUser, "self-filed", "body", "agent"))
	if n := issuesTaskCount(r); n != 1 {
		t.Fatalf("tasks = %d after the bot's issue, want still one", n)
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

// A writer's priority and severity labels set the card's priority, the
// higher of the two.
func TestAWritersLabelsSetThePriority(t *testing.T) {
	r := newRig(t, "issues")
	for _, tc := range []struct {
		labels []string
		want   int
	}{
		{nil, 0},
		{[]string{"priority/p0"}, 3},
		{[]string{"priority/p3"}, 0},
		{[]string{"severity/critical"}, 3},
		{[]string{"severity/low"}, 0},
		{[]string{"priority/p2", "severity/high"}, 2},
		{[]string{"priority/p3", "severity/critical"}, 3},
	} {
		p := issuesOpen(r, writer, "Prioritise", "body", append([]string{"agent"}, tc.labels...)...)
		issuesDeliver(r, "issues", p)
		if got, ok := issuesCard(r, issuesNumber(p)); !ok || got.Priority != tc.want {
			t.Errorf("%v: priority %d (%v), want %d", tc.labels, got.Priority, ok, tc.want)
		}
	}
}

// A writer's agent issue starts its workflow; a human issue starts none.
// A later label event on the agent card's issue retries its start and
// files no second card. An issue without a body has its title alone as
// the objective.
func TestOnlyAnAgentCardStartsAndALabelRetriesItsStart(t *testing.T) {
	r := newRig(t, "issues")
	agent := issuesOpen(r, writer, "Add X", "", "agent")
	human := issuesOpen(r, writer, "Decide", "body", "human")
	issuesDeliver(r, "issues", agent)
	issuesDeliver(r, "issues", human)
	card, _ := issuesCard(r, issuesNumber(agent))
	if card.Objective != "Add X" {
		t.Fatalf("objective = %q, want the title alone", card.Objective)
	}
	if got := r.wf.Started(); !slices.Equal(got, []string{card.ID}) {
		t.Fatalf("started = %v, want the agent card %s alone", got, card.ID)
	}
	issuesDeliver(r, "issue_label", issuesLabelled(agent, writer, "agent"))
	if got := r.wf.Started(); !slices.Equal(got, []string{card.ID, card.ID}) || issuesTaskCount(r) != 2 {
		t.Fatalf("started = %v, tasks %d; want a second start of %s and no new card", got, issuesTaskCount(r), card.ID)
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

// A card's rung comes from its card block's rung line, else cheap. A rung
// said outside a block, or factoryd's own package in the text, sets none.
func TestTheRungIsTheBlocksElseCheap(t *testing.T) {
	r := newRig(t, "issues")
	issuesProject(r, seedProject(codeRepo), "maintenance", directTracks, policy.Budget{TaskDefaultEUR: 5, PlanEUR: 5, TaskMaxEUR: 15, DayEUR: 20, MonthEUR: 50})
	for _, tc := range []struct{ body, rung string }{
		{"Build it." + issuesBlock("rung: frontier", "rung_reason: the queue code is subtle"), factoryd.RungFrontier},
		{"Build it." + issuesBlock("rung: cheap", "rung_reason: a rename"), factoryd.RungCheap},
		{"Fix the roll in internal/factoryd/rolltask.go.", factoryd.RungCheap},
		{"Build it." + issuesBlock("directories: internal/factoryd, cmd/factoryd"), factoryd.RungCheap},
		{"Rung: frontier, said so outside a block", factoryd.RungCheap},
		{"Build it.", factoryd.RungCheap},
	} {
		p := issuesOpen(r, writer, "Add X", tc.body, "agent")
		issuesDeliver(r, "issues", p)
		if got, ok := issuesCard(r, issuesNumber(p)); !ok || got.Rung != tc.rung {
			t.Errorf("%q: rung %q (%v), want %q", tc.body, got.Rung, ok, tc.rung)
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

// A writer's issue with no track label on a spec project is a direct card
// whose track is open, queued at main's head with the direct track's
// class. Its workflow starts and card_created names the track. No comment
// is written.
func TestADirectIssueQueuesAndStarts(t *testing.T) {
	r := newRig(t, "issues")
	p := seedProject(codeRepo)
	p.Process = "spec"
	issuesProject(r, p, "spec", issuesSpecTracks, budget)
	pl := issuesOpen(r, writer, "Fix it", "body", "priority/p1")
	r.fj.Reset()
	issuesDeliver(r, "issues", pl)
	got, ok := issuesCard(r, issuesNumber(pl))
	if !ok || got.Status != "queued" || got.Track != "direct" || got.Process != "spec" || !slices.Equal(got.RequiredCapabilities, []string{policy.ClassCoder}) ||
		got.SHA != r.fj.Branch(codeRepo, "main") || got.Gate != factoryd.GateIntake || !got.TrackOpen {
		t.Fatalf("card = %+v, want a queued direct card of process spec at main's head, its track open", got)
	}
	if !slices.Equal(r.wf.Started(), []string{got.ID}) {
		t.Fatalf("started %v, want %s", r.wf.Started(), got.ID)
	}
	for _, c := range r.fj.Calls("POST") {
		if strings.Contains(c, "/comments") {
			t.Fatalf("calls %q, want no comment", r.fj.Calls("POST"))
		}
	}
	rows, err := r.pg.TaskEventsOfKind(context.Background(), got.ID, factoryd.EventCardCreated, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Detail["track"] != "direct" || rows[0].Detail["by"] != writer {
		t.Fatalf("card_created rows %+v, want one of the direct track by %s", rows, writer)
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

// An issue whose labels file no card leaves no row, comment or start: a
// writer's plan label where the process has no plan track, a backlog and
// an improvement. A writer's agent label on one later files the poster's
// card through the label event.
func TestNoTrackFilesNoCardUntilAWriterLabels(t *testing.T) {
	r := newRig(t, "issues")
	r.fj.Reset()
	var improvement map[string]any
	for _, filed := range []struct {
		poster string
		label  string
	}{{writer, "plan"}, {"alice", "backlog"}, {"alice", "improvement"}} {
		p := issuesOpen(r, filed.poster, "Later", "body", filed.label)
		issuesDeliver(r, "issues", p)
		improvement = p
	}
	if c, started := issuesTaskCount(r), r.wf.Started(); c != 0 || len(started) != 0 || slices.ContainsFunc(r.fj.Calls("POST"), func(c string) bool { return strings.Contains(c, "/comments") }) {
		t.Fatalf("tasks %d, started %v, calls %q: want none", c, started, r.fj.Calls("POST"))
	}
	n := issuesNumber(improvement)
	r.fj.Label(codeRepo, n, writer, "agent", true)
	issuesDeliver(r, "issue_label", issuesLabelled(improvement, writer, "improvement", "agent"))
	if got, ok := issuesCard(r, n); !ok || got.Track != "direct" || got.Status != "queued" || got.Author != "alice" || got.AuthorWriter {
		t.Fatalf("card = %+v (%v), want alice's direct card", got, ok)
	}
}

// A label event on a card filed already moves nothing and calls no
// Forgejo: its track is the filer's. Only a queued card's lost workflow
// start is retried.
func TestALabelOnAFiledCardMovesNothing(t *testing.T) {
	r := newRig(t, "issues")
	ctx := context.Background()
	running := issuesOpen(r, r.fj.BotUser, "A plan's card", "body")
	person := issuesOpen(r, r.fj.BotUser, "An alert", "body")
	queued := issuesOpen(r, writer, "Queued", "body", "agent")
	for _, task := range []kernel.Task{
		{ID: "t-c", Kind: "agent", Status: "running", Track: "direct", Process: "spec", Repository: codeRepo, IssueNumber: issuesNumber(running), Source: factoryd.SourcePlan},
		{ID: "t-h", Kind: "human", Status: "waiting-human", Repository: codeRepo, IssueNumber: issuesNumber(person), Source: factoryd.SourceAlert},
		{ID: "t-q", Kind: "agent", Status: "queued", Track: "direct", Repository: codeRepo, IssueNumber: issuesNumber(queued)},
	} {
		if err := r.pg.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	r.fj.Reset()
	for _, p := range []map[string]any{running, person} {
		issuesDeliver(r, "issue_label", issuesLabelled(p, writer, "plan", "agent"))
	}
	if got, _, _ := r.pg.Task(ctx, "t-c"); got.Track != "direct" || got.Status != "running" {
		t.Fatalf("card = %+v", got)
	}
	if got, _, _ := r.pg.Task(ctx, "t-h"); got.Kind != "human" || got.Status != "waiting-human" {
		t.Fatalf("person's card = %+v", got)
	}
	if started, reqs := r.wf.Started(), r.fj.Requests(); len(started) != 0 || len(reqs) != 0 {
		t.Fatalf("started %v, %d Forgejo calls: want none", started, len(reqs))
	}
	issuesDeliver(r, "issue_label", issuesLabelled(queued, writer, "agent"))
	if got := r.wf.Started(); !slices.Equal(got, []string{"t-q"}) {
		t.Fatalf("started %v, want the queued card's start retried", got)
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

// issuesDeepAsk fails the test unless card id asks want alone.
func issuesDeepAsk(r *rig, id string, want factoryd.HumanQuestion) {
	r.t.Helper()
	if asks := issuesAsked(r, id); len(asks) != 1 || !reflect.DeepEqual(asks[0], want) {
		r.t.Fatalf("asks = %+v, want %+v alone", asks, want)
	}
}
