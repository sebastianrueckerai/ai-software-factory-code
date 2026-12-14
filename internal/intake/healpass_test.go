package intake_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
func eventsRecord(t *testing.T, r *rig, e factoryd.IntakeEvent) int64 {
	t.Helper()
	id, err := r.pg.InsertIntakeEvent(context.Background(), e)
	if err != nil || id == 0 {
		t.Fatalf("intake event %+v: %d, %v", e, id, err)
	}
	return id
}

// eventsAge makes intake event id as old as age.
func eventsAge(t *testing.T, r *rig, id int64, age time.Duration) {
	t.Helper()
	if _, err := r.pg.DB().ExecContext(context.Background(), `UPDATE intake_events SET created_at = $2 WHERE id = $1`, id, time.Now().Add(-age)); err != nil {
		t.Fatal(err)
	}
}

// eventsDecisions are the rig's pr_merged, pr_closed and issue_closed
// signals.
func eventsDecisions(r *rig) []string {
	return slices.DeleteFunc(eventsSignals(r), func(s string) bool {
		return !strings.Contains(s, " pr_merged ") && !strings.Contains(s, " pr_closed ") && !strings.Contains(s, " issue_closed ")
	})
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
	r := newRig(t, "events")
	pr, _ := eventsMissed(t, r, writer)
	eventsRecord(t, r, factoryd.IntakeEvent{TaskID: "t1", Kind: "issue_comment", Author: writer, Body: "answer: do X", CommentID: 80, Trusted: true})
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
	if rows := eventsRows(t, r, "t1", factoryd.EventPullRequestMerged); len(rows) != 1 || rows[0].Detail["by"] != writer {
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

// A decision the webhook delivered is not sent again by the heal pass that
// reads the same closed pull request or issue off Forgejo: the store row
// claims it for whichever path came first.
func TestADecisionIsSignalledOnce(t *testing.T) {
	r := newRig(t, "events")
	pr, issue := eventsMissed(t, r, writer)
	eventsDeliver(t, r, "pull_request", eventsClosedPull(pr, eventsFork, "factory/t1", writer, true))
	eventsDeliver(t, r, "issues", eventsIssueClosed(issue, writer))
	eventsResync(t, r, "t1")
	if got, want := eventsDecisions(r), []string{fmt.Sprintf("t1 pr_merged sebastian #%d: ", pr), "t1 issue_closed sebastian #0: "}; !slices.Equal(got, want) {
		t.Fatalf("decision signals %q, want %q", got, want)
	}
}

// A decision claimed but never signalled is signalled again while the card
// still waits in review, once it is older than a workflow takes to wind
// down; a fresher decision is left to that wind-down.
func TestTheHealPassResignalsAStrandedDecision(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		want bool
	}{
		{"stranded", 16 * time.Minute, true},
		{"fresh", time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, "events")
			pr, issue := eventsMissed(t, r, writer)
			for _, e := range []factoryd.IntakeEvent{
				{TaskID: "t1", Kind: "pull_request_merged", Author: writer, CommentID: pr, Trusted: true, Signalled: true},
				{TaskID: "t1", Kind: "issue_closed", Author: writer, CommentID: issue, Trusted: true, Signalled: true},
			} {
				eventsAge(t, r, eventsRecord(t, r, e), tc.age)
			}
			eventsResync(t, r, "t1")
			var want []string
			if tc.want {
				want = []string{fmt.Sprintf("t1 pr_merged sebastian #%d: ", pr), "t1 issue_closed sebastian #0: "}
			}
			if got := eventsDecisions(r); !slices.Equal(got, want) {
				t.Fatalf("decision signals %q, want %q", got, want)
			}
		})
	}
}

// A pull request decision names its own pull request: one on another pull
// request of the card's branch is never sent again as one on the card's
// pull request, and an unsignalled one goes out with its own number.
func TestTheHealPassKeepsADecisionOnItsOwnPullRequest(t *testing.T) {
	r := newRig(t, "events")
	pr := eventsPull(t, r, "factory/t1")
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "in-review", PRNumber: pr})
	for _, e := range []factoryd.IntakeEvent{
		{TaskID: "t1", Kind: "pull_request_closed", Author: writer, CommentID: pr + 100, Trusted: true, Signalled: true},
		{TaskID: "t1", Kind: "pull_request_closed", Author: writer, CommentID: pr + 99, Trusted: true},
	} {
		eventsAge(t, r, eventsRecord(t, r, e), 16*time.Minute)
	}
	eventsResync(t, r, "t1")
	if got, want := eventsDecisions(r), []string{fmt.Sprintf("t1 pr_closed sebastian #%d: ", pr+99)}; !slices.Equal(got, want) {
		t.Fatalf("pr_closed signals %q, want %q: #%d once on its own number, #%d not again", got, want, pr+99, pr+100)
	}
}

// The heal pass reads who closed the issue off its timeline and gates the
// closer as the webhook does: a writer and the bot, where factoryd
// recorded its close, end a human card and signal an agent card; a reader's
// close does neither.
func TestTheHealPassTrustsTheIssueCloser(t *testing.T) {
	r := newRig(t, "events")
	for _, tc := range []struct {
		closer string
		want   bool
	}{{reader, false}, {writer, true}, {r.fj.BotUser, true}} {
		agent, human := "t-agent-"+tc.closer, "t-human-"+tc.closer
		for _, k := range []kernel.Task{{ID: agent, Status: "in-review"}, {ID: human, Kind: "human", Status: "waiting-human"}} {
			k.IssueNumber = eventsIssue(r)
			eventsCard(t, r, k)
			eventsFactoryClosed(t, r, k.ID, k.IssueNumber, "")
			r.fj.Close(codeRepo, k.IssueNumber, tc.closer)
			eventsResync(t, r, k.ID)
		}
		signalled := slices.Equal(eventsSignalsOf(r, agent), []string{agent + " issue_closed " + tc.closer + " #0: "})
		if done := eventsTask(t, r, human).Status == "done"; signalled != tc.want || done != tc.want {
			t.Errorf("closed by %s: agent signals %q, human card %s; want acted on = %v", tc.closer, eventsSignalsOf(r, agent), eventsTask(t, r, human).Status, tc.want)
		}
	}
}

// A closed issue whose timeline names no closer is not acted on, but the
// pass still re-reads and signals its comments, and answers the lookup's
// error after them.
func TestTheHealPassReadsCommentsPastAnUnknownCloser(t *testing.T) {
	r := newRig(t, "events")
	issue := eventsIssue(r)
	eventsSay(r, issue, 80, writer, "answer: do X", eventsAt(10, 1))
	eventsClosedSilently(r, issue)
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "waiting-human", IssueNumber: issue})
	if err := r.in.Resync(context.Background(), eventsTask(t, r, "t1")); err == nil || !strings.Contains(err.Error(), "closed with no close event on its timeline") {
		t.Fatalf("Resync %v, want the issue's missing closer", err)
	}
	if got, want := eventsSignals(r), []string{"t1 human_comment sebastian #0 c80: answer: do X"}; !slices.Equal(got, want) {
		t.Fatalf("signals %q, want %q", got, want)
	}
}

// Comment events recorded before comment ids existed carry id 0 and match
// no re-read comment: a comment no newer than the card's latest such event
// counts as covered, so the heal pass does not record and signal it twice.
func TestTheHealPassSkipsCommentsOlderThanAnIdlessEvent(t *testing.T) {
	r := newRig(t, "events")
	eventsMissed(t, r, writer)
	id := eventsRecord(t, r, factoryd.IntakeEvent{TaskID: "t1", Kind: "issue_comment", Author: writer, Body: "answer: do X", Trusted: true, Signalled: true})
	if _, err := r.pg.DB().ExecContext(context.Background(), `UPDATE intake_events SET created_at = $2 WHERE id = $1`, id, eventsAt(10, 1).Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	eventsResync(t, r, "t1")
	var recorded []string
	for _, e := range eventsRecorded(t, r, "t1") {
		if strings.HasSuffix(e.Kind, "_comment") {
			recorded = append(recorded, fmt.Sprintf("%s %d %s", e.Kind, e.CommentID, e.Author))
		}
	}
	if want := []string{"issue_comment 0 sebastian", "pull_request_comment 90 sebastian", "issue_comment 81 reader"}; !slices.Equal(recorded, want) {
		t.Fatalf("intake events %q, want %q: comment 80 predates the idless event", recorded, want)
	}
	if got := eventsSignals(r); slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "c80") }) {
		t.Fatalf("signals %q, want comment 80 not signalled again", got)
	}
}

// A non-writer's close of a live card's issue is recorded once, keyed by
// the close's time, as an untrusted event that signals nothing and writes
// nothing to the issue: two heal passes make one permission read and one
// note. A reopen and a second close by the same user count again.
func TestTheHealPassRecordsAnUntrustedCloseOnce(t *testing.T) {
	r := newRig(t, "events")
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
		notes := eventsRows(t, r, "t1", factoryd.EventIssueClosedWithoutWriteAccess)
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

// eventsFlaky is a Workflows that fails each signal while down.
type eventsFlaky struct {
	*workflows
	down bool
}

func (w *eventsFlaky) Signal(ctx context.Context, id, name string, sig factoryd.TaskSignal) error {
	if w.down {
		return errors.New("temporal down")
	}
	return w.workflows.Signal(ctx, id, name, sig)
}

// The webhook path and the heal pass can both hold the same unsignalled
// event: whoever claims it first signals it, a claim whose signal failed
// is released for the next try, and an event the other path claimed
// between this pass's read and its claim is not sent again.
func TestAClaimedEventIsSignalledOnce(t *testing.T) {
	r := newRig(t, "events")
	ctx := context.Background()
	issue := eventsIssue(r)
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "waiting-human", IssueNumber: issue})
	eventsRecord(t, r, factoryd.IntakeEvent{TaskID: "t1", Kind: "issue_comment", Author: writer, Body: "do X", CommentID: 80, Trusted: true})
	flaky := &eventsFlaky{workflows: r.wf, down: true}
	r.in.Workflows = flaky
	if err := r.in.Resync(ctx, eventsTask(t, r, "t1")); err == nil || eventsRecorded(t, r, "t1")[0].Signalled {
		t.Fatalf("failed signal: err %v, signalled %v; want the error and the claim released", err, eventsRecorded(t, r, "t1")[0].Signalled)
	}
	flaky.down = false
	eventsResync(t, r, "t1")
	eventsResync(t, r, "t1")
	if got := eventsSignals(r); !slices.Equal(got, []string{"t1 human_comment sebastian #0 c80: do X"}) || !eventsRecorded(t, r, "t1")[0].Signalled {
		t.Fatalf("signals %q, signalled %v; want one signal, claimed", got, eventsRecorded(t, r, "t1")[0].Signalled)
	}

	// claimed by the other path between the pass's read and its claim
	id2 := eventsRecord(t, r, factoryd.IntakeEvent{TaskID: "t1", Kind: "issue_comment", Author: writer, Body: "do Y", CommentID: 81, Trusted: true})
	r.fj.Handle(fmt.Sprintf("GET /api/v1/repos/%s/issues/%d/comments", codeRepo, issue), func(w http.ResponseWriter, _ *http.Request) {
		if _, err := r.pg.SetSignalled(ctx, id2, true); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	})
	eventsResync(t, r, "t1")
	if got := eventsSignals(r); len(got) != 1 {
		t.Fatalf("claimed elsewhere: signals %q, want none added", got)
	}
}

// Forgejo never retries a failed delivery, so the heal pass lists the open
// issues of every active project and runs each through the webhook's
// intake: an unlinked issue becomes a card, a linked one and the bot's do
// not, on any pass, and a writer's agent label on an outsider's wish counts
// while one no writer added comes off. A project not yet registered and a
// row without a file are not read.
func TestTheHealPassTakesInTheIssuesTheWebhooksMissed(t *testing.T) {
	r := newRig(t, "events")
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

// The heal pass finishes a close factoryd recorded and did not confirm: it
// posts the recorded comment where it is missing, closes the issue and
// confirms the record. It leaves a confirmed record and a young one, only
// confirms an issue a person closed, a deleted issue and a repository that
// does not split, settles a close Forgejo refuses, and keeps the record of
// a close or a read that fails for the next pass, naming its issue.
func TestTheHealPassFinishesTheFactorysUnconfirmedCloses(t *testing.T) {
	r := newRig(t, "events")
	ctx := context.Background()
	const body = "Closing this issue."
	type outcome struct {
		state     string
		comments  int
		confirmed bool
	}
	cases := []struct {
		name      string
		young     bool
		confirmed bool
		closed    bool
		commented bool
		deleted   bool
		repo      string
		fail      string // the method failing on the issue
		status    int
		want      outcome
	}{
		{name: "confirmed", confirmed: true, want: outcome{"open", 0, true}},
		{name: "commented", commented: true, want: outcome{"closed", 1, true}},
		{name: "uncommented", want: outcome{"closed", 1, true}},
		{name: "person-closed", closed: true, want: outcome{"closed", 0, true}},
		{name: "young", young: true, want: outcome{"open", 0, false}},
		{name: "refused", commented: true, fail: http.MethodPatch, status: http.StatusUnprocessableEntity, want: outcome{"open", 1, true}},
		{name: "close-fails", commented: true, fail: http.MethodPatch, status: http.StatusBadGateway, want: outcome{"open", 1, false}},
		{name: "unsplittable", repo: "not-a-repo", want: outcome{"open", 0, true}},
		{name: "deleted", deleted: true, want: outcome{"", 0, true}},
		{name: "read-fails", fail: http.MethodGet, status: http.StatusBadGateway, want: outcome{"open", 0, false}},
	}
	issues := map[string]int64{}
	for _, tc := range cases {
		n := eventsIssue(r)
		if tc.deleted {
			n += 1000
		}
		issues[tc.name] = n
		id := "t-" + tc.name
		eventsCard(t, r, kernel.Task{ID: id, Status: "failed", IssueNumber: n, Repository: cmp.Or(tc.repo, codeRepo)})
		if tc.commented {
			eventsSay(r, n, 7000+n, r.fj.BotUser, body, eventsAt(9, 0))
		}
		if tc.closed {
			r.fj.Close(codeRepo, n, writer)
		}
		row := eventsRecord(t, r, factoryd.IntakeEvent{TaskID: id, Kind: factoryd.IntakeFactoryClosed, Author: factoryd.FactoryDecider, CommentID: n, Body: body})
		eventsAge(t, r, row, map[bool]time.Duration{true: 30 * time.Second, false: 3 * time.Minute}[tc.young])
		if tc.confirmed {
			if err := r.pg.ConfirmFactoryClose(ctx, id, n); err != nil {
				t.Fatal(err)
			}
		}
		if tc.fail != "" {
			r.fj.Fail(fmt.Sprintf("%s /api/v1/repos/%s/issues/%d", tc.fail, codeRepo, n), tc.status, `{"message":"no"}`)
		}
	}
	err := r.in.HealFactoryCloses(ctx)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("#%d ", issues["close-fails"])) || !strings.Contains(err.Error(), fmt.Sprintf("#%d ", issues["read-fails"])) ||
		strings.Count(err.Error(), "close of #") != 2 {
		t.Fatalf("HealFactoryCloses %v, want the failed close's and the failed read's issues named", err)
	}
	open, err := r.pg.UnconfirmedFactoryCloses(ctx, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		n := issues[tc.name]
		got := outcome{confirmed: !slices.ContainsFunc(open, func(e factoryd.IntakeEvent) bool { return e.TaskID == "t-"+tc.name })}
		if is := r.fj.Issue(codeRepo, n); is != nil {
			got.state = is.State
			for _, c := range is.Comments {
				if c.Body == body {
					got.comments++
				}
			}
		}
		if got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
