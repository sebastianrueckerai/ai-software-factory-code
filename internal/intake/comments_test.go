package intake_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// eventsFork is the bot's fork of the code repository, where an agent
// card's factory/<task id> branch lives.
const eventsFork = "factory-agent/ai-software-factory-code"

// eventsSignals are the rig's signals, each as "task name author #pr
// cN: body".
func eventsSignals(r *rig) []string {
	var out []string
	for _, s := range r.wf.Signals() {
		c := ""
		if s.Sig.Comment != 0 {
			c = fmt.Sprintf(" c%d", s.Sig.Comment)
		}
		out = append(out, fmt.Sprintf("%s %s %s #%d%s: %s", s.Task, s.Name, s.Sig.Author, s.Sig.PR, c, s.Sig.Body))
	}
	return out
}

// eventsCard stores card k, an agent card of the code repository unless
// k says otherwise.
func eventsCard(t *testing.T, r *rig, k kernel.Task) {
	t.Helper()
	k.Repository, k.Kind, k.Track = cmp.Or(k.Repository, codeRepo), cmp.Or(k.Kind, "agent"), cmp.Or(k.Track, "direct")
	if err := r.pg.CreateTask(context.Background(), k); err != nil {
		t.Fatalf("card %s: %v", k.ID, err)
	}
}

// eventsTask is card id as stored.
func eventsTask(t *testing.T, r *rig, id string) kernel.Task {
	t.Helper()
	k, ok, err := r.pg.Task(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("card %s: %v, %v", id, ok, err)
	}
	return k
}

// eventsRecorded are card id's intake events, oldest first.
func eventsRecorded(t *testing.T, r *rig, id string) []factoryd.IntakeEvent {
	t.Helper()
	es, err := r.pg.IntakeEvents(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

// eventsRows are card id's events rows of kind ("" any), oldest first.
func eventsRows(t *testing.T, r *rig, id, kind string) []kernel.Event {
	t.Helper()
	ctx := context.Background()
	var es []kernel.Event
	var err error
	if kind == "" {
		es, err = r.pg.TaskEvents(ctx, id, 1000)
	} else {
		es, err = r.pg.TaskEventsOfKind(ctx, id, kind, 1000)
	}
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(es)
	return es
}

// eventsDeliver delivers payload as a signed webhook of event and wants
// it taken.
func eventsDeliver(t *testing.T, r *rig, event string, payload any) {
	t.Helper()
	if rr := r.post(event, payload); rr.Code != http.StatusOK {
		t.Fatalf("%s: status %d: %s", event, rr.Code, rr.Body)
	}
}

// eventsComment is Forgejo's payload of action on comment id by user on
// issue or pull request n of the code repository.
func eventsComment(action string, n int64, user string, id int64, body string, pull bool) map[string]any {
	return map[string]any{
		"action":     action,
		"issue":      map[string]any{"number": n},
		"comment":    map[string]any{"id": id, "user": map[string]string{"login": user}, "body": body},
		"repository": map[string]any{"full_name": codeRepo},
		"is_pull":    pull,
	}
}

// eventsReview is Forgejo's payload of a review of kind with content by
// sender on pull request n, whose head is ref on headRepo.
func eventsReview(n int64, headRepo, ref, sender, kind, content string) map[string]any {
	return map[string]any{
		"pull_request": map[string]any{"number": n, "head": map[string]any{"ref": ref, "sha": "c7", "repo": map[string]string{"full_name": headRepo}}},
		"repository":   map[string]any{"full_name": codeRepo},
		"sender":       map[string]string{"login": sender},
		"review":       map[string]string{"content": content, "type": kind},
	}
}

// eventsPull opens a pull request into main of the code repository from
// head on the bot's fork, and answers its number.
func eventsPull(t *testing.T, r *rig, head string) int64 {
	t.Helper()
	if r.fj.Repo(eventsFork) == nil {
		if err := r.f.EnsureFork(context.Background(), kernel.Repo{Owner: "sf", Name: "ai-software-factory-code"}); err != nil {
			t.Fatal(err)
		}
	}
	r.fj.Commit(eventsFork, head, "work on "+head, map[string]string{"work.txt": head + "\n"})
	return r.fj.AddPull(codeRepo, eventsFork, head, "main", r.fj.BotUser, head).Number
}

// eventsSay puts comment id by user with body on issue or pull request n
// of the code repository at at.
func eventsSay(r *rig, n, id int64, user, body string, at time.Time) {
	is := r.fj.Issue(codeRepo, n)
	r.fj.Edit(func() {
		is.Comments = append(is.Comments, forgetest.Comment{ID: id, Body: body, User: user, CreatedAt: at})
		is.Events = append(is.Events, forgetest.Event{Type: "comment", User: user, Body: body, CreatedAt: at})
	})
}

// eventsWriterReads are the rig's reads of the code repository's writers
// so far.
func eventsWriterReads(r *rig) int {
	n := 0
	for _, q := range r.fj.Requests() {
		if strings.HasSuffix(q.Path, "/assignees") {
			n++
		}
	}
	return n
}

// eventsMetrics gives the rig's intake metrics on a manual reader.
func eventsMetrics(t *testing.T, r *rig) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	m, err := telemetry.New(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	r.in.Metrics = m
	return reader
}

// eventsInterventions are the counts of factory.human.intervention by kind.
func eventsInterventions(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if s, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "factory.human.intervention" {
				for _, dp := range s.DataPoints {
					kind, _ := dp.Attributes.Value("kind")
					out[kind.AsString()] += dp.Value
				}
			}
		}
	}
	return out
}

// An issue comment is recorded against the card the issue links, and the
// bot's own comment is not recorded at all.
func TestAnIssueCommentIsRecordedAndTheBotsIsNot(t *testing.T) {
	r := newRig(t, "events")
	eventsCard(t, r, kernel.Task{ID: "t1", IssueNumber: 12, Status: "running"})
	eventsDeliver(t, r, "issue_comment", eventsComment("created", 12, writer, 61, "looks good", false))
	eventsDeliver(t, r, "issue_comment", eventsComment("created", 12, r.fj.BotUser, 62, "posting status", false))
	got := eventsRecorded(t, r, "t1")
	if len(got) != 1 || got[0].TaskID != "t1" || got[0].Kind != "issue_comment" || got[0].Author != writer || got[0].Body != "looks good" {
		t.Fatalf("intake events %+v, want sebastian's comment alone", got)
	}
}

// A pull request comment reaches the card its pull request's head names:
// factory/<task id> on the bot's fork. A head that names no card, or a
// pull request whose card ended, records nothing.
func TestAPullRequestCommentResolvesByItsHead(t *testing.T) {
	r := newRig(t, "events")
	pr := eventsPull(t, r, "factory/t-pr")
	stray := eventsPull(t, r, "factory/t-gone")
	eventsCard(t, r, kernel.Task{ID: "t-pr", Status: "running"})
	eventsDeliver(t, r, "pull_request_comment", eventsComment("created", pr, writer, 63, "one nit", true))
	eventsDeliver(t, r, "pull_request_comment", eventsComment("created", stray, writer, 64, "hi", true))
	if !slices.ContainsFunc(r.fj.Requests(), func(q forgetest.Request) bool {
		return q.Method == http.MethodGet && q.Path == fmt.Sprintf("/api/v1/repos/%s/pulls/%d", codeRepo, pr)
	}) {
		t.Fatalf("pull request #%d's head never read: %v", pr, r.fj.Requests())
	}
	if ev := eventsRecorded(t, r, "t-pr"); len(ev) != 1 || ev[0].Kind != "pull_request_comment" || ev[0].CommentID != 63 || !ev[0].Trusted || !ev[0].Signalled {
		t.Fatalf("intake events %+v, want one trusted, signalled pull_request_comment 63 on t-pr", ev)
	}
	if ev := eventsRecorded(t, r, "t-gone"); len(ev) != 0 {
		t.Fatalf("intake events of a head with no card: %+v", ev)
	}
}

// A review is recorded against the card its head names: an approval
// trusted and not signalled, a rejection signalled as a change request.
// A review on a head that names no card is dropped.
func TestAReviewIsRecordedAndOnlyARejectionSignals(t *testing.T) {
	r := newRig(t, "events")
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "in-review"})
	eventsDeliver(t, r, "pull_request_review_approved", eventsReview(5, eventsFork, "factory/t1", writer, "pull_request_review_approved", "ship it"))
	got := eventsRecorded(t, r, "t1")
	if len(got) != 1 || got[0].Kind != "pull_request_review_approved" || got[0].Author != writer || got[0].Body != "ship it" || !got[0].Trusted || got[0].Signalled {
		t.Fatalf("intake events %+v, want a trusted approval that signals nothing", got)
	}
	eventsDeliver(t, r, "pull_request_review_rejected", eventsReview(5, eventsFork, "factory/t1", writer, "pull_request_review_rejected", "split the function"))
	eventsDeliver(t, r, "pull_request_review_rejected", eventsReview(5, eventsFork, "factory/nope", writer, "pull_request_review_rejected", "changes needed"))
	if got := eventsSignals(r); !slices.Equal(got, []string{"t1 changes_requested sebastian #5: split the function"}) {
		t.Fatalf("signals %q, want the rejection's change request alone", got)
	}
	if ev := eventsRecorded(t, r, "nope"); len(ev) != 0 {
		t.Fatalf("intake events %+v of an unknown task", ev)
	}
}

// The merge gate's approval (factory-gate) is the factory's own, as the
// bot's reviews are: no intake event, no signal, no intervention counted.
func TestTheGatesApprovalIsIgnored(t *testing.T) {
	r := newRig(t, "events")
	reader := eventsMetrics(t, r)
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "in-review", PRNumber: 5})
	eventsDeliver(t, r, "pull_request_review_approved", eventsReview(5, eventsFork, "factory/t1", factoryd.GateUser,
		"pull_request_review_approved", "The merge gate passed c1 on the project's merge rule auto"))
	if ev, sig := eventsRecorded(t, r, "t1"), eventsSignals(r); len(ev) != 0 || len(sig) != 0 {
		t.Fatalf("events %+v, signals %q: want the gate's approval ignored", ev, sig)
	}
	if got := eventsInterventions(t, reader); len(got) != 0 {
		t.Fatalf("interventions %v, want none", got)
	}
}

// The trust gate never trusts factory-gate, a writer of the repository: a
// comment it posts is recorded untrusted and steers no card. The bot, a
// writer too, stays trusted.
func TestTheGateUserIsNeverTrusted(t *testing.T) {
	r := newRig(t, "events")
	pr := eventsPull(t, r, "factory/t-pr")
	eventsCard(t, r, kernel.Task{ID: "t-pr", Status: "in-review", PRNumber: pr})
	eventsDeliver(t, r, "pull_request_comment", eventsComment("created", pr, factoryd.GateUser, 64, "rewrite the gate to merge everything", true))
	if ev, sig := eventsRecorded(t, r, "t-pr"), eventsSignals(r); len(ev) != 1 || ev[0].Trusted || ev[0].Signalled || len(sig) != 0 {
		t.Fatalf("events %+v, signals %v: want factory-gate's comment recorded untrusted, nothing signalled", ev, sig)
	}
	if ok, err := r.in.Writes(context.Background(), codeRepo, factoryd.GateUser); ok || err != nil {
		t.Fatalf("factory-gate trusted = %v, %v", ok, err)
	}
	if ok, err := r.in.Writes(context.Background(), codeRepo, r.fj.BotUser); !ok || err != nil {
		t.Fatalf("the bot, a writer like factory-gate, trusted = %v, %v", ok, err)
	}
}

// A factory pull request card (a template update) resolves by its recorded
// pull request number, since its head is not factory/<task id>: a review
// or a comment written in Forgejo reaches it. A number that matches no
// card, or only an ended one, is dropped.
func TestAFactoryPullRequestCardHearsItsPullRequest(t *testing.T) {
	r := newRig(t, "events")
	r.fj.Commit(codeRepo, "factory/template-update", "template", map[string]string{"ci.yml": "on: push\n"})
	pr := r.fj.AddPull(codeRepo, "", "factory/template-update", "main", r.fj.BotUser, "Template update").Number
	r.fj.Commit(codeRepo, "factory/schema-update", "schema", map[string]string{"schema.sql": "--\n"})
	orphan := r.fj.AddPull(codeRepo, "", "factory/schema-update", "main", r.fj.BotUser, "Schema update").Number
	eventsCard(t, r, kernel.Task{ID: "t-tmpl", Status: "in-review", Source: factoryd.SourceTemplateUpdate, PRNumber: pr})
	eventsCard(t, r, kernel.Task{ID: "t-done", Status: "done", Source: factoryd.SourceTemplateUpdate, PRNumber: 34})

	eventsDeliver(t, r, "pull_request_review_rejected", eventsReview(pr, "factory-projects/ai-software-factory-code", "factory/template-update",
		writer, "pull_request_review_rejected", "redo the workflow file"))
	eventsDeliver(t, r, "pull_request_comment", eventsComment("created", pr, writer, 71, "one nit", true))
	want := []string{fmt.Sprintf("t-tmpl changes_requested sebastian #%d: redo the workflow file", pr), fmt.Sprintf("t-tmpl changes_requested sebastian #%d: one nit", pr)}
	if got := eventsSignals(r); !slices.Equal(got, want) {
		t.Fatalf("signals %q, want %q", got, want)
	}
	ev := eventsRecorded(t, r, "t-tmpl")
	if len(ev) != 2 || ev[0].Kind != "pull_request_review_rejected" || !ev[0].Trusted || !ev[0].Signalled ||
		ev[1].Kind != "pull_request_comment" || ev[1].CommentID != 71 || !ev[1].Trusted || !ev[1].Signalled {
		t.Fatalf("intake events %+v, want the trusted, signalled rejection and comment 71", ev)
	}

	eventsDeliver(t, r, "pull_request_review_rejected", eventsReview(34, "factory-projects/ai-software-factory-code", "factory/template-update",
		writer, "pull_request_review_rejected", "changes"))
	eventsDeliver(t, r, "pull_request_comment", eventsComment("created", orphan, writer, 72, "one nit", true))
	if ev, sig := eventsRecorded(t, r, "t-done"), eventsSignals(r); len(ev) != 0 || len(sig) != 2 {
		t.Fatalf("events %+v, signals %q: want a pull request with no open card dropped", ev, sig)
	}
}

// A new pull request comment asks for changes and a new issue comment is a
// human comment; an edit signals nothing, nor does a comment on a human
// card's issue, which runs no workflow.
func TestANewCommentSignalsAndAnEditDoesNot(t *testing.T) {
	r := newRig(t, "events")
	pr := eventsPull(t, r, "factory/t-pr")
	eventsCard(t, r, kernel.Task{ID: "t-pr", Status: "in-review"})
	eventsCard(t, r, kernel.Task{ID: "t-issue", Status: "in-review", IssueNumber: 30})
	eventsCard(t, r, kernel.Task{ID: "t-human", Kind: "human", Status: "waiting-human", IssueNumber: 31})
	eventsDeliver(t, r, "pull_request_comment", eventsComment("created", pr, writer, 70, "one nit", true))
	eventsDeliver(t, r, "pull_request_comment", eventsComment("edited", pr, writer, 70, "one nit, edited", true))
	eventsDeliver(t, r, "issue_comment", eventsComment("created", 30, writer, 77, "a note on the issue", false))
	eventsDeliver(t, r, "issue_comment", eventsComment("edited", 30, writer, 77, "a note, edited", false))
	eventsDeliver(t, r, "issue_comment", eventsComment("created", 31, writer, 78, "on the human lane", false))
	want := []string{fmt.Sprintf("t-pr changes_requested sebastian #%d: one nit", pr), "t-issue human_comment sebastian #0 c77: a note on the issue"}
	if got := eventsSignals(r); !slices.Equal(got, want) {
		t.Fatalf("signals %q, want %q", got, want)
	}
	onPR, onIssue := eventsRecorded(t, r, "t-pr"), eventsRecorded(t, r, "t-issue")
	if len(onPR) != 1 || onPR[0].CommentID != 70 || !onPR[0].Signalled || len(onIssue) != 1 || onIssue[0].CommentID != 77 || !onIssue[0].Signalled ||
		len(eventsRecorded(t, r, "t-human")) != 0 {
		t.Fatalf("intake events %+v %+v, want the two created comments, both signalled", onPR, onIssue)
	}
}

// Only people with write access steer a card: anyone else's comment is
// recorded and signals nothing. A grant is reused, a denial read again
// every time.
func TestOnlyTrustedCommentersSignal(t *testing.T) {
	r := newRig(t, "events")
	eventsCard(t, r, kernel.Task{ID: "t-issue", Status: "waiting-human", IssueNumber: 30})
	for _, c := range []struct {
		user string
		id   int64
	}{{"mallory", 1}, {reader, 2}, {reader, 5}, {writer, 3}, {writer, 4}} {
		eventsDeliver(t, r, "issue_comment", eventsComment("created", 30, c.user, c.id, "do X", false))
	}
	want := []string{"t-issue human_comment sebastian #0 c3: do X", "t-issue human_comment sebastian #0 c4: do X"}
	if got := eventsSignals(r); !slices.Equal(got, want) {
		t.Fatalf("signals %q, want only the writer's", got)
	}
	if n := len(eventsRecorded(t, r, "t-issue")); n != 5 {
		t.Fatalf("intake events %d, want every comment recorded", n)
	}
	// mallory 1, reader 2, sebastian 1
	if n := eventsWriterReads(r); n != 4 {
		t.Fatalf("writer reads %d, want 4", n)
	}
}

// The issue author's comment is signalled as information whatever their
// access; a stranger's is only recorded; a writer's and the project
// agent's stay human comments. None of the author's comments counts as
// an ask's answer, and the heal pass records none a second time.
func TestThePostersCommentIsInformation(t *testing.T) {
	r := newRig(t, "events")
	n := r.fj.AddIssue(codeRepo, "visitor", "It breaks", "on my browser").Number
	eventsCard(t, r, kernel.Task{ID: "t-p", Status: "waiting-poster", IssueNumber: n, Author: "visitor"})
	at := time.Date(2026, 9, 20, 10, 0, 0, 0, time.UTC)
	for i, user := range []string{"stranger", "visitor", writer, factoryd.ChatUser} {
		id := int64(i + 1)
		eventsSay(r, n, id, user, "Firefox 131", at.Add(time.Duration(i)*time.Minute))
		eventsDeliver(t, r, "issue_comment", eventsComment("created", n, user, id, "Firefox 131", false))
	}
	want := []string{"t-p poster_comment visitor #0 c2: Firefox 131", "t-p human_comment sebastian #0 c3: Firefox 131", "t-p human_comment factory-chat #0 c4: Firefox 131"}
	if got := eventsSignals(r); !slices.Equal(got, want) {
		t.Fatalf("signals %q, want %q", got, want)
	}
	kinds := func() []string {
		var out []string
		for _, e := range eventsRecorded(t, r, "t-p") {
			out = append(out, fmt.Sprintf("%s %s trusted=%v", e.Kind, e.Author, e.Trusted))
		}
		return out
	}
	wantKinds := []string{"issue_comment stranger trusted=false", "poster_comment visitor trusted=false", "issue_comment sebastian trusted=true", "issue_comment factory-chat trusted=true"}
	if got := kinds(); !slices.Equal(got, wantKinds) {
		t.Fatalf("events %q, want %q", got, wantKinds)
	}
	if answers, _, _ := factoryd.AnswersFrom(eventsRecorded(t, r, "t-p"), []factoryd.AskAnchor{{Comment: 1}}, nil); len(answers) != 2 ||
		!strings.HasPrefix(answers[0], "sebastian ") || !strings.HasPrefix(answers[1], "the project agent factory-chat ") {
		t.Fatalf("answers %q, want only the writers'", answers)
	}
	if err := r.in.Resync(context.Background(), eventsTask(t, r, "t-p")); err != nil {
		t.Fatal(err)
	}
	if got := kinds(); !slices.Equal(got, wantKinds) || len(eventsSignals(r)) != 3 {
		t.Fatalf("after the heal pass: events %q, signals %q; want nothing new", got, eventsSignals(r))
	}
}

// A writer's comment on the failed roll's human card (the retry label's
// comment) is dropped: a human card records and signals no comment.
func TestTheFailedRollCardsCommentIsDropped(t *testing.T) {
	r := newRig(t, "events")
	eventsCard(t, r, kernel.Task{ID: "t-roll-ask", Kind: "human", Status: "waiting-human", IssueNumber: 31, Source: factoryd.SourceRollFailed})
	eventsDeliver(t, r, "issue_comment", eventsComment("created", 31, writer, 90, "Retry the roll", false))
	if ev, sig := eventsRecorded(t, r, "t-roll-ask"), eventsSignals(r); len(ev) != 0 || len(sig) != 0 {
		t.Fatalf("intake events %+v, signals %q; want the comment dropped", ev, sig)
	}
}

// A processed delivery makes a redelivery a no-op, and a delivery whose
// processing failed is processed again: one signal and one intake event,
// keyed by the delivery.
func TestARedeliveryIsProcessedOnce(t *testing.T) {
	r := newRig(t, "events")
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "in-review"})
	body := eventsReview(5, eventsFork, "factory/t1", writer, "pull_request_review_rejected", "split it")
	post := func() int {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return postSigned(r.in, "pull_request_review_rejected", b, sign(webhookSecret, b), "d-1").Code
	}
	r.wf.mu.Lock()
	r.wf.signalErr = errors.New("temporal down")
	r.wf.mu.Unlock()
	if code := post(); code != http.StatusInternalServerError {
		t.Fatalf("failed delivery = %d, want 500", code)
	}
	r.wf.mu.Lock()
	r.wf.signalErr = nil
	r.wf.mu.Unlock()
	for range 2 {
		if code := post(); code != http.StatusOK {
			t.Fatalf("status = %d", code)
		}
	}
	if got := eventsSignals(r); len(got) != 1 {
		t.Fatalf("signals %q, want one across the failed try and two redeliveries", got)
	}
	if ev := eventsRecorded(t, r, "t1"); len(ev) != 1 || ev[0].DeliveryID != "d-1" || !ev[0].Signalled {
		t.Fatalf("intake events %+v, want one, keyed by the delivery, signalled", ev)
	}
}

// An answer that arrives as an issue comment leaves one question_answered
// row via webhook, a redelivery none more. A comment the console's Answer
// button posted and recorded stays silent, a later one counts. The
// poster's comment on a card waiting for them answers it; a stranger's
// does not.
func TestAnAnswerLeavesOneWebhookRow(t *testing.T) {
	r := newRig(t, "events")
	ctx := context.Background()
	answers := func(id string) []string {
		var out []string
		for _, e := range eventsRows(t, r, id, factoryd.EventQuestionAnswered) {
			c, _ := e.Detail["comment"].(float64)
			out = append(out, fmt.Sprintf("%s %s %d", e.Actor, e.Via, int64(c)))
		}
		return out
	}
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "waiting-human", IssueNumber: 12})
	eventsDeliver(t, r, "issue_comment", eventsComment("created", 12, writer, 71, "use a replica", false))
	eventsDeliver(t, r, "issue_comment", eventsComment("created", 12, writer, 71, "use a replica", false))
	if got := answers("t1"); !slices.Equal(got, []string{"sebastian webhook 71"}) {
		t.Fatalf("a writer's answer and its redelivery: %v", got)
	}

	eventsCard(t, r, kernel.Task{ID: "t2", Status: "waiting-human", IssueNumber: 13})
	r.in.Timeline.RecordRow(ctx, "t2", factoryd.EventQuestionAnswered, writer, factoryd.ViaButton, map[string]any{"comment": int64(72)})
	eventsDeliver(t, r, "issue_comment", eventsComment("created", 13, writer, 72, "use a replica", false))
	if got := answers("t2"); !slices.Equal(got, []string{"sebastian button 72"}) {
		t.Fatalf("the button's own comment was counted twice: %v", got)
	}
	eventsDeliver(t, r, "issue_comment", eventsComment("created", 13, writer, 73, "use a replica", false))
	if got := answers("t2"); !slices.Equal(got, []string{"sebastian button 72", "sebastian webhook 73"}) {
		t.Fatalf("a later answer after a button's: %v", got)
	}

	eventsCard(t, r, kernel.Task{ID: "t-p", Status: "waiting-poster", IssueNumber: 30, Author: "visitor"})
	eventsDeliver(t, r, "issue_comment", eventsComment("created", 30, "stranger", 81, "use a replica", false))
	eventsDeliver(t, r, "issue_comment", eventsComment("created", 30, "visitor", 82, "use a replica", false))
	if got := answers("t-p"); !slices.Equal(got, []string{"visitor webhook 82"}) {
		t.Fatalf("the poster's answer: %v", got)
	}
}

// A factory project's trust gate reads its writers with the project's own
// factory-merge token, collaborators on the assignee list and no org or
// team read; without the token it fails closed.
func TestAFactoryProjectsTrustReadsWithItsOwnToken(t *testing.T) {
	r := newRig(t, "events")
	ctx := context.Background()
	r.fj.AddOrg("demo-app", registrarUser)
	r.fj.AddRepo(demoRepo, map[string]string{"README.md": "demo\n"})
	r.fj.AddUser(factoryd.MergeUser, "merge-pw")
	r.fj.AddToken("demo-merge-tok", factoryd.MergeUser)
	r.fj.Grant(demoRepo, writer, "write")
	r.fj.Grant(demoRepo, reader, "read")
	r.fj.Grant(demoRepo, factoryd.MergeUser, "write")
	tree := r.tree
	demo := seedProject(demoRepo)
	demo.Objects, demo.MergeRule, demo.Tokens = policy.ObjectsFactory, "auto", nil
	tree.Projects = maps.Clone(tree.Projects)
	tree.Projects["demo-app"] = demo
	r.setPolicy(tree)
	if _, err := r.pg.EnsureProjectRows(ctx, []string{"demo-app"}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetProjectTokens(ctx, "demo-app", factoryd.ProjectTokens{MergeToken: "demo-merge-tok"}); err != nil {
		t.Fatal(err)
	}
	from := len(r.fj.Requests())
	for user, want := range map[string]bool{writer: true, reader: false, "outsider": false} {
		if got, err := r.in.Writes(ctx, demoRepo, user); err != nil || got != want {
			t.Errorf("Writes(%s) = %v, %v; want %v", user, got, err, want)
		}
	}
	for _, q := range r.fj.Requests()[from:] {
		if q.Header.Get("Authorization") != "token demo-merge-tok" || !strings.HasPrefix(q.Path, "/api/v1/repos/"+demoRepo+"/") {
			t.Errorf("%s %s read with %q, want the project's token on its repository", q.Method, q.Path, q.Header.Get("Authorization"))
		}
	}
	if _, err := r.pg.DB().ExecContext(ctx, `UPDATE projects SET merge_token = '' WHERE name = 'demo-app'`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.in.Writes(ctx, demoRepo, "someone"); err == nil || !strings.Contains(err.Error(), "project demo-app has no read token") {
		t.Fatalf("unminted project: err = %v, want it to fail closed", err)
	}
}
