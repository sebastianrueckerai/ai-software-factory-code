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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	for i, user := range []string{"stranger", "visitor", writer, kernel.ChatUser} {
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
