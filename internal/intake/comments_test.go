package intake_test

import (
	"cmp"
	"context"
	"encoding/json"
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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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
func eventsRecorded(t *testing.T, r *rig, id string) []kernel.IntakeEvent {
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
		is.UpdatedAt = at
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

// The trust gate never trusts factory-gate, a writer of the repository: a
// comment it posts is recorded untrusted and steers no card. The bot, a
// writer too, stays trusted.
func TestTheGateUserIsNeverTrusted(t *testing.T) {
	r := newRig(t)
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
	r := newRig(t)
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

// A processed delivery makes a redelivery a no-op, and a delivery whose
// processing failed is processed again: one signal and one intake event,
// keyed by the delivery.
func TestARedeliveryIsProcessedOnce(t *testing.T) {
	r := newRig(t)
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

// A comment on a plan at rest, its cards filed, reaches no planner and
// replans nothing: a writer's gets one reply, however often it is
// delivered, that names who sends the plan back and how, and an approver's
// or the project agent's, which the console posts as their answers and
// closing words, gets none.
func TestACommentOnAPlanAtRestGetsAReplyAndReplansNothing(t *testing.T) {
	for _, tc := range []struct {
		name      string
		approvers []string
		author    string
		reply     []string
	}{
		{"a writer's", []string{"alice"}, writer, []string{"Plan #1 has filed its cards, so no planner reads this comment. " +
			"An approver of the project sends the plan back to the planner with Send back to the planner on the plan's card."}},
		{"an approver's", []string{writer}, writer, nil},
		{"the project agent's", []string{"alice"}, kernel.ChatUser, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.tree.Document.Approvers = tc.approvers
			if tc.author != writer {
				r.fj.AddUser(tc.author, "agent-pw")
				r.fj.Grant(codeRepo, tc.author, "write")
			}
			is := r.fj.AddIssue(codeRepo, writer, "A plan", "The plan.")
			eventsCard(t, r, kernel.Task{ID: "t-pl", Status: "done", Track: "plan", IssueNumber: is.Number})
			eventsDeliver(t, r, "issue_comment", eventsComment("created", is.Number, tc.author, 71, "Quote the labels.", false))
			eventsDeliver(t, r, "issue_comment", eventsComment("created", is.Number, tc.author, 71, "Quote the labels.", false))
			if len(eventsSignals(r)) != 0 {
				t.Fatalf("signals %q, want none", eventsSignals(r))
			}
			var replies []string
			for _, c := range r.fj.Issue(codeRepo, is.Number).Comments {
				replies = append(replies, c.Body)
			}
			if !slices.Equal(replies, tc.reply) {
				t.Fatalf("replies %q, want %q", replies, tc.reply)
			}
		})
	}
}

// A bare close on Forgejo ends no card that a measured fact ends, and none that
// needs a reason: the issue opens again with one comment that says what ends the
// card, at a second close too. A close that an answer on the card drives, and
// the factory's own close once the fact came, end it.
func TestABareCloseEndsNoNotice(t *testing.T) {
	const stays = "A close of this issue does not end the card, so the factory opened the issue again. "
	for source, says := range map[string]string{
		kernel.SourceMonthCap:       stays + "The factory ends the card when the month ends or the limit no longer stops model calls.",
		kernel.SourceFreezeCard:     stays + "The factory ends the card when the provider's limit resets and the model class answers again.",
		kernel.SourceProviderOutage: stays + "The factory ends the card when the model provider answers the project agent again.",
		kernel.SourceChatBudget:     stays + "The factory ends the card when the chat's budget rises or the month ends.",
		kernel.SourcePlatformDeaths: stays + "To end it, take “End the card” on the card in the console and write your reason.",
		kernel.SourceConfig:         "",
	} {
		for _, by := range []string{"a bare close", "an answer", "the factory"} {
			t.Run(source+"/"+by, func(t *testing.T) {
				r := newRig(t)
				ctx := context.Background()
				is := r.fj.AddIssue(codeRepo, r.fj.BotUser, "A notice", "x")
				eventsCard(t, r, kernel.Task{ID: "t1", Kind: "human", Status: "waiting-human", Source: source, IssueNumber: is.Number})
				closer := writer
				switch by {
				case "an answer":
					if _, err := r.in.RecordCloseAnswer(ctx, "t1", writer, "The node is sold."); err != nil {
						t.Fatal(err)
					}
				case "the factory":
					closer = r.fj.BotUser
					if _, err := r.pg.InsertIntakeEvent(ctx, kernel.IntakeEvent{TaskID: "t1", Kind: cases.IntakeFactoryClosed, Author: closer, CommentID: is.Number}); err != nil {
						t.Fatal(err)
					}
				}
				stands := by == "a bare close" && says != ""
				for range 2 {
					r.fj.Edit(func() { is.State = "closed" })
					if rec := r.post("issues", eventsIssueClosed(is.Number, closer)); rec.Code >= 300 {
						t.Fatalf("the close: %d %s", rec.Code, rec.Body)
					}
					if got := eventsTask(t, r, "t1").Status; (got == "waiting-human") != stands {
						t.Fatalf("the card is %s, want it still waiting: %v", got, stands)
					}
				}
				var state string
				var said []string
				r.fj.Edit(func() {
					state = is.State
					for _, c := range is.Comments {
						said = append(said, c.Body)
					}
				})
				if (state == "open") != stands {
					t.Errorf("the issue is %s, want it open: %v", state, stands)
				}
				if stands && (len(said) != 1 || !strings.HasPrefix(said[0], says+"\n")) || !stands && len(said) != 0 {
					t.Errorf("the comments %q, want one %q where the card stays", said, says)
				}
			})
		}
	}
}
