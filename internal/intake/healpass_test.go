package intake_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// eventsAt is a time of the fake's timelines.
func eventsAt(hour, minute int) time.Time {
	return time.Date(2026, 9, 20, hour, minute, 0, 0, time.UTC)
}

// eventsTimeline makes issue n's timeline events, its state the last
// close's or reopen's.
func eventsTimeline(r *rig, n int64, events ...forgetest.Event) {
	is := r.fj.Issue(codeRepo, n)
	r.fj.Edit(func() {
		is.Events = events
		is.State = "open"
		for _, e := range events {
			switch e.Type {
			case "close":
				is.State = "closed"
			case "reopen":
				is.State = "open"
			}
		}
	})
}

// eventsResync runs the heal pass over card id and wants it to pass.
func eventsResync(t *testing.T, r *rig, id string) {
	t.Helper()
	if err := r.in.Resync(context.Background(), eventsTask(t, r, id)); err != nil {
		t.Fatalf("Resync %s: %v", id, err)
	}
}

// eventsRecord stores intake event e of a card and answers its id.
func eventsRecord(t *testing.T, r *rig, e kernel.IntakeEvent) int64 {
	t.Helper()
	id, err := r.pg.InsertIntakeEvent(context.Background(), e)
	if err != nil || id == 0 {
		t.Fatalf("intake event %+v: %d, %v", e, id, err)
	}
	return id
}

// eventsMissed is card t1 as the heal pass finds it after lost webhooks:
// its pull request merged by sebastian with his comment 90 "please
// rename", its issue closed by closer after his own close and reopen, with
// the bot's comment 79, his comment 80 "answer: do X" and the reader's 81.
func eventsMissed(t *testing.T, r *rig, closer string) (pr, issue int64) {
	t.Helper()
	pr = eventsPull(t, r, "factory/t1")
	eventsMerged(r, pr, writer)
	eventsSay(r, pr, 90, writer, "please rename", eventsAt(10, 5))
	issue = eventsIssue(r)
	eventsSay(r, issue, 79, r.fj.BotUser, "escalation", eventsAt(10, 0))
	eventsSay(r, issue, 80, writer, "answer: do X", eventsAt(10, 1))
	eventsSay(r, issue, 81, reader, "drive-by", eventsAt(10, 2))
	events := []forgetest.Event{{Type: "comment", User: writer, CreatedAt: eventsAt(10, 1)}, {Type: "close", User: writer, CreatedAt: eventsAt(10, 3)},
		{Type: "reopen", User: writer, CreatedAt: eventsAt(10, 4)}}
	if closer != "" {
		events = append(events, forgetest.Event{Type: "close", User: closer, CreatedAt: eventsAt(10, 6)})
	} else {
		events = events[:1]
	}
	eventsTimeline(r, issue, events...)
	if closer == "" {
		r.fj.Edit(func() { r.fj.Issue(codeRepo, issue).State = "closed" })
	}
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "in-review", IssueNumber: issue, PRNumber: pr})
	return pr, issue
}

// The heal pass re-reads the card's pull request, issue and comments after
// lost webhooks: a terminal state and a comment are recorded and
// signalled once, a trusted event recorded but not yet signalled is
// signalled now, and one permission read goes to each new author. The next
// pass, while the workflow winds the card down, sends nothing twice and
// reads no permission of an author already granted.
func TestTheHealPassSignalsWhatTheWebhooksMissed(t *testing.T) {
	r := newRig(t)
	pr, _ := eventsMissed(t, r, writer)
	eventsRecord(t, r, kernel.IntakeEvent{TaskID: "t1", Kind: "issue_comment", Author: writer, Body: "answer: do X", CommentID: 80, Trusted: true})
	reads := eventsWriterReads(r)
	eventsResync(t, r, "t1")
	want := []string{
		fmt.Sprintf("t1 pr_merged factoryd heal pass #%d: ", pr),
		fmt.Sprintf("t1 changes_requested sebastian #%d: please rename", pr),
		"t1 issue_closed sebastian #0: ",
		"t1 human_comment sebastian #0 c80: answer: do X",
	}
	if got := eventsSignals(r); !slices.Equal(got, want) {
		t.Fatalf("signals %q, want %q", got, want)
	}
	var recorded []string
	for _, e := range eventsRecorded(t, r, "t1") {
		recorded = append(recorded, fmt.Sprintf("%s %d %s trusted=%v signalled=%v", e.Kind, e.CommentID, e.Author, e.Trusted, e.Signalled))
	}
	wantRecorded := []string{
		"issue_comment 80 sebastian trusted=true signalled=true",
		fmt.Sprintf("pull_request_merged %d factoryd heal pass trusted=true signalled=true", pr),
		"pull_request_comment 90 sebastian trusted=true signalled=true",
		fmt.Sprintf("issue_closed %d sebastian trusted=true signalled=true", eventsTask(t, r, "t1").IssueNumber),
		"issue_comment 81 reader trusted=false signalled=false",
	}
	if !slices.Equal(recorded, wantRecorded) {
		t.Fatalf("intake events %q, want %q", recorded, wantRecorded)
	}
	if n := eventsWriterReads(r) - reads; n != 2 {
		t.Fatalf("permission reads %d, want one per new author (sebastian, reader)", n)
	}
	if rows := eventsRows(t, r, "t1", kernel.EventPullRequestMerged); len(rows) != 1 || rows[0].Detail["by"] != writer {
		t.Fatalf("pull_request_merged rows %+v, want one by sebastian", rows)
	}

	reads = eventsWriterReads(r)
	eventsResync(t, r, "t1")
	if got := eventsSignals(r); !slices.Equal(got, want) {
		t.Fatalf("signals after the second pass %q, want %q", got, want)
	}
	if n, reads := len(eventsRecorded(t, r, "t1")), eventsWriterReads(r)-reads; n != 5 || reads != 0 {
		t.Fatalf("second pass: %d events, %d permission reads; want 5 and 0", n, reads)
	}
}

// Forgejo never retries a failed delivery, so the heal pass lists the open
// issues of every active project and runs each through the webhook's
// intake: an unlinked issue becomes a card, a linked one and the bot's do
// not, on any pass, and a writer's agent label on an outsider's wish counts
// while one no writer added comes off. A project not yet registered and a
// row without a file are not read.
func TestTheHealPassTakesInTheIssuesTheWebhooksMissed(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	waiting := seedProject("waiting/waiting")
	waiting.Objects = policy.ObjectsFactory
	r.setPolicy(treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: seedProject(codeRepo), "waiting": waiting}))
	if _, err := r.pg.DB().ExecContext(ctx, `INSERT INTO projects (name, git_token) VALUES ('gone', 'g')`); err != nil {
		t.Fatal(err)
	}
	issue := func(user, title, body string, labels ...string) int64 {
		return r.fj.AddIssue(codeRepo, user, title, body, labels...).Number
	}
	agent := issue(writer, "Add the runner", "objective body", "agent", "priority/p1")
	issue(r.fj.BotUser, "Filed by the bot", "", "agent")
	linked := issue(writer, "Already a card", "", "agent")
	human := issue(writer, "Needs a decision", "", "human")
	bug := issue("outsider", "Unlabelled", "")
	wish := issue("outsider", "A wish", "", "improvement")
	taken := issue("outsider", "A wish a writer took", "", "improvement")
	r.fj.Label(codeRepo, taken, writer, "agent", true)
	unvouched := issue("outsider", "A wish labelled by no writer", "", "improvement", "agent")
	eventsCard(t, r, kernel.Task{ID: "t-linked", Status: "in-review", IssueNumber: linked})
	for range 2 {
		if err := r.in.ResyncIssues(ctx); err != nil {
			t.Fatalf("ResyncIssues: %v", err)
		}
	}
	for _, q := range r.fj.Requests() {
		if strings.Contains(q.Path, "waiting/waiting") || strings.Contains(q.Path, "gone/") {
			t.Fatalf("read %s", q.Path)
		}
	}
	rows, err := r.pg.DB().QueryContext(ctx, `SELECT issue_number FROM tasks WHERE repository = $1`, codeRepo)
	if err != nil {
		t.Fatal(err)
	}
	byIssue := map[int64]kernel.Task{}
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		k, _, err := r.pg.TaskByIssue(ctx, codeRepo, n)
		if err != nil {
			t.Fatal(err)
		}
		byIssue[n] = k
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	a, h, b, tk := byIssue[agent], byIssue[human], byIssue[bug], byIssue[taken]
	_, hasWish := byIssue[wish]
	_, hasUnvouched := byIssue[unvouched]
	if len(byIssue) != 5 || hasWish || hasUnvouched || a.Kind != "agent" || a.Status != "queued" || a.Track != "direct" ||
		a.Priority != 2 || a.SHA != r.fj.Branch(codeRepo, "main") || a.Objective != "Add the runner\n\nobjective body" || h.Kind != "human" ||
		h.Status != "waiting-agent" || b.Status != "queued" || b.Author != "outsider" || b.AuthorWriter ||
		tk.Track != "direct" || tk.Author != "outsider" || tk.AuthorWriter {
		t.Fatalf("cards %+v, want the linked one's plus agent cards for the runner, the unlabelled issue and the wish a writer took, "+
			"a human one for the decision, none for the other wishes", byIssue)
	}
	got, want := r.wf.Started(), []string{a.ID, b.ID, tk.ID}
	slices.Sort(want)
	if len(got) != 6 || !slices.Equal(slices.Sorted(slices.Values(got[:3])), want) || !slices.Equal(slices.Sorted(slices.Values(got[3:])), want) {
		t.Fatalf("started %q, want the three agent cards' workflows once a pass", got)
	}
	if got := r.fj.Issue(codeRepo, unvouched).Labels; !slices.Equal(got, []string{"improvement"}) {
		t.Errorf("labels of the wish no writer labelled %q, want improvement alone", got)
	}
}

// A non-writer's close of a live card's issue is recorded once, keyed by
// the close's time, as an untrusted event that signals nothing and writes
// nothing to the issue: two heal passes make one permission read and one
// note. A reopen and a second close by the same user count again.
func TestTheHealPassRecordsAnUntrustedCloseOnce(t *testing.T) {
	r := newRig(t)
	issue := eventsIssue(r)
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "running", IssueNumber: issue})
	first := forgetest.Event{Type: "close", User: "mallory", CreatedAt: eventsAt(8, 0)}
	eventsTimeline(r, issue, first)
	pass := func(step string, wantReads, wantNotes int) {
		t.Helper()
		before := len(r.fj.Requests())
		eventsResync(t, r, "t1")
		var reads int
		for _, q := range r.fj.Requests()[before:] {
			if strings.HasSuffix(q.Path, "/assignees") {
				reads++
			}
			if q.Method == http.MethodPost || q.Method == http.MethodPatch {
				t.Fatalf("%s: %s %s, want no write to the issue", step, q.Method, q.Path)
			}
		}
		notes := eventsRows(t, r, "t1", kernel.EventIssueClosedWithoutWriteAccess)
		if reads != wantReads || len(notes) != wantNotes || notes[0].Actor != "mallory" {
			t.Fatalf("%s: %d permission reads, %d notes in all; want %d reads this pass and %d notes", step, reads, len(notes), wantReads, wantNotes)
		}
		if got := eventsSignals(r); len(got) != 0 {
			t.Fatalf("%s: signals %q, want none", step, got)
		}
	}
	pass("first pass", 1, 1)
	pass("second pass", 0, 1)
	eventsTimeline(r, issue, first, forgetest.Event{Type: "reopen", User: writer, CreatedAt: eventsAt(9, 0)},
		forgetest.Event{Type: "close", User: "mallory", CreatedAt: eventsAt(10, 0)})
	pass("after a reopen and a second close", 1, 2)
	pass("the pass after", 0, 2)
	var kinds []string
	for _, e := range eventsRecorded(t, r, "t1") {
		kinds = append(kinds, fmt.Sprintf("%s trusted=%v signalled=%v", e.Kind, e.Trusted, e.Signalled))
	}
	if want := []string{"untrusted_close trusted=false signalled=false", "untrusted_close trusted=false signalled=false"}; !slices.Equal(kinds, want) {
		t.Fatalf("intake events %q, want %q", kinds, want)
	}
}

// eventsHeal runs the heal pass over the rig's cards.
func eventsHeal(r *rig) {
	intake.HealPass(context.Background(), r.pg, r.wf, r.in, nil, func(context.Context, string) (bool, error) { return false, nil }, nil)
}

// A card in review at its approval whose merge request a push to another head superseded, with
// none after it, gets ask_again from every heal pass until a request stands; one whose request
// stands, and one whose run is at its checks, get none.
func TestTheHealPassAsksAgainACardWhoseMergeRequestWasWithdrawn(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	for _, c := range []struct{ id, gate, withdrawnBy string }{{"t1", "approval", "pushed"}, {"t2", "approval", ""}, {"t3", "checks", "pushed"}} {
		eventsCard(t, r, kernel.Task{ID: c.id, Status: "in-review"})
		if err := r.pg.SetGate(ctx, c.id, c.gate, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pg.OpenApproval(ctx, kernel.ApprovalRequest{TaskID: c.id, Kind: kernel.ApprovalMerge, Status: "pending", Project: codeRepo,
			Reason: "merge", Spec: []byte(`{"head_sha":"synced"}`)}); err != nil {
			t.Fatal(err)
		}
		if c.withdrawnBy == "" {
			continue
		}
		if err := r.pg.ResolveApprovals(ctx, c.id, kernel.ApprovalMerge, kernel.RequestSuperseded, kernel.FactoryDecider, "withdrawn: superseded by head "+c.withdrawnBy); err != nil {
			t.Fatalf("withdraw %s: %v", c.id, err)
		}
	}
	asks := func() []string {
		var out []string
		for _, s := range r.wf.Signals() {
			if s.Name == stepnames.SignalAskAgain {
				out = append(out, s.Task+" "+s.Sig.Author)
			}
		}
		return out
	}
	eventsHeal(r)
	if got := asks(); !slices.Equal(got, []string{"t1 factoryd"}) {
		t.Fatalf("ask_again %q, want t1's alone", got)
	}
	eventsHeal(r)
	if got := asks(); !slices.Equal(got, []string{"t1 factoryd", "t1 factoryd"}) {
		t.Fatalf("ask_again %q, want t1's again on the next pass", got)
	}
	if _, err := r.pg.OpenApproval(ctx, kernel.ApprovalRequest{TaskID: "t1", Kind: kernel.ApprovalMerge, Status: "pending", Project: codeRepo,
		Reason: "merge", Spec: []byte(`{"head_sha":"pushed"}`)}); err != nil {
		t.Fatal(err)
	}
	eventsHeal(r)
	if got := asks(); len(got) != 2 {
		t.Fatalf("ask_again %q, want none once t1's new request stands", got)
	}
}

// A heal pass whose read of the pull request fails, as while Forgejo is down, signals nothing,
// and the next pass reads it again: the merge the webhook lost reaches the run.
func TestTheHealPassReadsAFailedResyncAgainOnTheNextPass(t *testing.T) {
	r := newRig(t)
	pr := eventsPull(t, r, "factory/t1")
	eventsMerged(r, pr, writer)
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "in-review", PRNumber: pr})
	r.fj.FailTimes(fmt.Sprintf("GET /api/v1/repos/sf/ai-software-factory-code/pulls/%d", pr), 1, http.StatusBadGateway, `{"message":"down"}`)
	eventsHeal(r)
	if got := eventsSignalsOf(r, "t1"); len(got) != 0 {
		t.Fatalf("signals %q after the failed read, want none", got)
	}
	eventsHeal(r)
	if got, want := eventsSignalsOf(r, "t1"), []string{fmt.Sprintf("t1 pr_merged factoryd heal pass #%d: ", pr)}; !slices.Equal(got, want) {
		t.Fatalf("signals %q, want %q", got, want)
	}
}

// A project without agents hands its queued cards to a human. A part's card
// stays the factory's: the factory moves the part itself.
func TestAPartsCardStaysTheFactorysInAProjectWithoutAgents(t *testing.T) {
	r := newRig(t)
	filingNoAgents(r)
	ctx := context.Background()
	want := map[string]string{kernel.SourcePart: "agent", kernel.SourceWebhook: "human"}
	for source := range want {
		n := r.fj.AddIssue(codeRepo, writer, "Move the cache", "words").Number
		if err := r.pg.CreateTask(ctx, kernel.Task{ID: "t-" + source, Kind: "agent", Status: "queued", Track: "direct", Objective: "Move the cache\n\nwords", Repository: codeRepo, Source: source, IssueNumber: n}); err != nil {
			t.Fatal(err)
		}
	}
	eventsHeal(r)
	for source, kind := range want {
		if c, _, err := r.pg.Task(ctx, "t-"+source); err != nil || c.Kind != kind {
			t.Errorf("the queued card of source %s is now %s (%v), want %s", source, c.Kind, err, kind)
		}
	}
}

// A comment on a queued and on a running card, whose webhook came while
// factoryd was away, reaches the run on the next heal pass, once; the comment
// whose webhook arrived is not sent again.
func TestTheHealPassFindsTheCommentsOnQueuedAndRunningCards(t *testing.T) {
	r := newRig(t)
	for i, status := range []string{"queued", "running"} {
		id, issue, arrived, lost := "t-"+status, eventsIssue(r), int64(10*i+80), int64(10*i+81)
		eventsCard(t, r, kernel.Task{ID: id, Status: status, IssueNumber: issue})
		eventsSay(r, issue, arrived, writer, "use tabs", eventsAt(10, 0))
		eventsDeliver(t, r, "issue_comment", eventsComment("created", issue, writer, arrived, "use tabs", false))
		eventsSay(r, issue, lost, writer, "and no emoji", eventsAt(10, 5))
		r.fj.Edit(func() { r.fj.Issue(codeRepo, issue).UpdatedAt = eventsAt(10, 5) })
		want := []string{fmt.Sprintf("%s human_comment sebastian #0 c%d: use tabs", id, arrived), fmt.Sprintf("%s human_comment sebastian #0 c%d: and no emoji", id, lost)}
		for pass := range 2 {
			eventsHeal(r)
			if got := eventsSignalsOf(r, id); !slices.Equal(got, want) {
				t.Fatalf("%s, pass %d: signals %q, want %q", status, pass+1, got, want)
			}
		}
	}
}

// Fifty quiet cards, each with a pull request, cost the pass the list of their
// repository's pull requests beside what a pass without a card asks: the
// second pass reads no card, and a new comment on one has that one read.
func TestTheHealPassReadsNoQuietCardAgain(t *testing.T) {
	r := newRig(t)
	passes := func() int {
		before := len(r.fj.Requests())
		eventsHeal(r)
		return len(r.fj.Requests()) - before
	}
	none := passes()
	var issue int64
	for i := range 50 {
		id := fmt.Sprintf("q%d", i)
		issue = eventsIssue(r)
		eventsCard(t, r, kernel.Task{ID: id, Status: "running", IssueNumber: issue, PRNumber: eventsPull(t, r, "factory/"+id)})
	}
	passes()
	// the fifty issues and fifty pull requests fill a page of 50 each, and the
	// empty page after each ends its list
	if got, want := passes(), none+1+2; got != want {
		t.Fatalf("a pass over 50 quiet cards made %d calls, want %d: %d without a card, one more page of issues and two of pull requests", got, want, none)
	}
	eventsSay(r, issue, 990, writer, "one more thing", eventsAt(12, 0))
	r.fj.Edit(func() { r.fj.Issue(codeRepo, issue).UpdatedAt = eventsAt(12, 0) })
	passes()
	if got, want := eventsSignals(r), []string{"q49 human_comment sebastian #0 c990: one more thing"}; !slices.Equal(got, want) {
		t.Fatalf("signals %q, want %q", got, want)
	}
}
