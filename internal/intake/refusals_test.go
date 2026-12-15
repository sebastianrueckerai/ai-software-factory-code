package intake_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// refusalRefile is the refusal's instruction for a holder of issue 1547.
const refusalRefile = "Add this line to the card block of this issue's description. A comment does not count.\n\n```\nrefile_of: 1547\n```"

// refusalCard is card id of the code repository in status, on issue,
// citing roadmap item item, its objective body.
func refusalCard(id, status string, issue int64, item int, body string) kernel.Task {
	return kernel.Task{ID: id, Status: status, Repository: codeRepo, Kind: "agent", Source: kernel.SourceWebhook, Track: "direct",
		RoadmapItem: item, IssueNumber: issue, Objective: body}
}

// refusalHolder stores card id in status, holding roadmap item item from
// issue issue.
func refusalHolder(t *testing.T, s *factoryd.PGStore, id, status string, issue int64, item int) {
	t.Helper()
	if err := s.CreateTask(context.Background(), refusalCard(id, status, issue, item, "plan")); err != nil {
		t.Fatalf("the holder %s: %v", id, err)
	}
}

// refusalExec runs query on the rig's database.
func refusalExec(t *testing.T, s *factoryd.PGStore, query string, args ...any) {
	t.Helper()
	if _, err := s.DB().ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// refusalIssue files an issue on the fake as poster, labelled labels, and
// answers its number.
func refusalIssue(r *rig, poster, body string, labels ...string) int64 {
	return r.fj.AddIssue(codeRepo, poster, "Plan", body, labels...).Number
}

// refusalSaid are the bodies of issue n's comments.
func refusalSaid(r *rig, n int64) (bodies []string) {
	is := r.fj.Issue(codeRepo, n)
	r.fj.Edit(func() {
		for _, c := range is.Comments {
			bodies = append(bodies, c.Body)
		}
	})
	return bodies
}

// refusalLabels are issue n's labels.
func refusalLabels(r *rig, n int64) (labels []string) {
	is := r.fj.Issue(codeRepo, n)
	r.fj.Edit(func() { labels = slices.Clone(is.Labels) })
	return labels
}

// refusalEdit gives issue n body, and delivers its "edited" webhook.
func refusalEdit(r *rig, n int64, body string) {
	r.t.Helper()
	is := r.fj.Issue(codeRepo, n)
	var poster string
	r.fj.Edit(func() { is.Body, poster = body, is.User })
	if rec := r.post("issues", issuePayload("edited", n, poster, "Plan", body, refusalLabels(r, n)...)); rec.Code != http.StatusOK {
		r.t.Fatalf("edited webhook: %d %s", rec.Code, rec.Body)
	}
}

// refusalHeal runs the heal pass.
func refusalHeal(r *rig) {
	r.t.Helper()
	if err := r.in.ResyncIssues(context.Background()); err != nil {
		r.t.Fatalf("heal pass: %v", err)
	}
}

// refusalCards is the number of cards in the store.
func refusalCards(t *testing.T, s *factoryd.PGStore) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM tasks`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// An issue that names a roadmap item an open card builds gets one comment
// and the state/refused label, and later passes add none. Once the holder
// closes, an edit with the refile line files the card.
func TestARefusedIssueIsToldOnceAndLeftBe(t *testing.T) {
	r := newRig(t, "refusal")
	refusalHolder(t, r.pg, "t-holder", "running", 1547, 66)
	body := "Build 66." + refusalBlock("roadmap_item: 66")
	n := refusalIssue(r, writer, body, "agent")
	for range 3 {
		refusalHeal(r)
	}
	open := "The factory made no card for this issue: card #1547, running, already builds roadmap item 66 of sf/ai-software-factory-code. " +
		"Wait for it to end, or close it. The factory looks at this issue again within a day. " + refusalRefile
	if got := refusalSaid(r, n); len(got) != 1 || got[0] != open+"\n\n<!-- factoryd refusal roadmap t-holder open -->" {
		t.Fatalf("comments = %q, want exactly one: %s", got, open)
	}
	if l := refusalLabels(r, n); !slices.Contains(l, factoryd.StateRefused) || !slices.Contains(l, "agent") {
		t.Errorf("labels = %v, want agent and %s", l, factoryd.StateRefused)
	}
	if c := refusalCards(t, r.pg); c != 1 {
		t.Errorf("cards = %d, want the holder only", c)
	}
	// a restart and an edit under the same reason add no comment
	r.in = &factoryd.Intake{Store: r.pg, Forgejo: r.f, Workflows: r.wf, BotUser: r.fj.BotUser, Secret: webhookSecret,
		Policy: r.in.Policy, Projects: r.pg, Filings: r.pg, Timeline: r.in.Timeline}
	refusalHeal(r)
	refusalEdit(r, n, body)
	if got := refusalSaid(r, n); len(got) != 1 {
		t.Errorf("comments after a restart and an edit = %q, want still one", got)
	}
	// the holder closes: the heal pass leaves the labelled issue be, an edit
	// without the refile line is refused again with the new instruction
	refusalExec(t, r.pg, `UPDATE tasks SET status = 'closed', finished_at = now() WHERE id = 't-holder'`)
	refusalHeal(r)
	if c := refusalCards(t, r.pg); c != 1 {
		t.Fatalf("the heal pass filed a card for the refused issue: %d cards", c)
	}
	refusalEdit(r, n, body)
	ended := "The factory made no card for this issue: card #1547, closed, still holds roadmap item 66 of sf/ai-software-factory-code. " + refusalRefile
	if got := refusalSaid(r, n); refusalCards(t, r.pg) != 1 || len(got) != 2 || got[1] != ended+"\n\n<!-- factoryd refusal roadmap t-holder ended -->" {
		t.Fatalf("after the close: %d cards, comments %q; want the holder only and a second comment: %s", refusalCards(t, r.pg), got, ended)
	}
	// the refile line files the card, and the state label follows it
	refusalEdit(r, n, "Build 66."+refusalBlock("roadmap_item: 66", "refile_of: 1547"))
	if c, ok, err := r.pg.TaskByIssue(context.Background(), codeRepo, n); err != nil || !ok || c.Status != "queued" || c.RoadmapItem != 66 {
		t.Fatalf("the refile filed %+v %v %v, want a queued card of item 66", c, ok, err)
	}
	if l := refusalLabels(r, n); slices.Contains(l, factoryd.StateRefused) || !slices.Contains(l, "state/queued") {
		t.Errorf("labels after the card = %v, want state/queued in place of %s", l, factoryd.StateRefused)
	}
	if got := refusalSaid(r, n); len(got) != 2 {
		t.Errorf("the refile added a comment: %q", got)
	}
}

// A refusal posted but not yet recorded (a crash between the two) is not
// posted again; a marker planted by another account does not stand for
// the factory's comment.
func TestARefusalPostedButNotRecordedIsNotPostedAgain(t *testing.T) {
	r := newRig(t, "refusal")
	refusalHolder(t, r.pg, "t-holder", "running", 1547, 66)
	n := refusalIssue(r, writer, "Build 66."+refusalBlock("roadmap_item: 66"), "agent")
	marker := "\n\n<!-- factoryd refusal " + (&factoryd.Refusal{Kind: factoryd.RefusalRoadmap, Holder: "t-holder", Status: "running"}).Key() + " -->"
	is := r.fj.Issue(codeRepo, n)
	r.fj.Edit(func() {
		is.Comments = append(is.Comments, forgetest.Comment{ID: 900, User: "mallory", Body: "> " + marker})
	})
	refusalHeal(r)
	if got := refusalSaid(r, n); len(got) != 2 {
		t.Fatalf("a planted marker suppressed the comment: %q", got)
	}
	// the factory's own comment stands, its row is missing
	refusalExec(t, r.pg, `DELETE FROM intake_refusals`)
	r.fj.Edit(func() { is.Labels = []string{"agent"} })
	refusalHeal(r)
	if got := refusalSaid(r, n); len(got) != 2 {
		t.Errorf("a second comment after the crash: %q", got)
	}
	if got, err := r.pg.IntakeRefusals(context.Background(), codeRepo, n); err != nil || len(got) != 1 {
		t.Errorf("the row was not recorded after the crash: %+v %v", got, err)
	}
	if l := refusalLabels(r, n); !slices.Contains(l, factoryd.StateRefused) {
		t.Errorf("labels = %v, want %s again", l, factoryd.StateRefused)
	}
}

// The roadmap_item and refile_of fields count from a writer only: an
// outside account's block that sets one makes no card, and its issue is
// told to delete the line. The closed card keeps its item.
func TestAnOutsidersRoadmapAndRefileFieldsAreRefused(t *testing.T) {
	r := newRig(t, "refusal")
	refusalHolder(t, r.pg, "t-closed", "closed", 1547, 66)
	n := refusalIssue(r, "outsider", "Build 66."+refusalBlock("roadmap_item: 66", "refile_of: 1547"))
	refusalHeal(r)
	if c := refusalCards(t, r.pg); c != 1 {
		t.Fatalf("cards = %d, want the closed card only", c)
	}
	said := refusalSaid(r, n)
	if len(said) != 1 || !strings.Contains(said[0], "Delete the `roadmap_item` line") || !strings.Contains(said[0], "only a writer's issue does") {
		t.Errorf("comments = %q, want one that tells the outsider to delete the line", said)
	}
	if h, ok, err := r.pg.RoadmapHolder(context.Background(), codeRepo, 66, 0); err != nil || !ok || h.ID != "t-closed" {
		t.Errorf("RoadmapHolder = %+v %v %v: the closed card lost its item to an outsider", h.ID, ok, err)
	}
	if c, _, err := r.pg.Task(context.Background(), "t-closed"); err != nil || c.RoadmapItem != 66 {
		t.Errorf("the closed card's item = %d, %v; want 66", c.RoadmapItem, err)
	}
}

// The comment is text a person reads: a credential in the refusal's
// message is masked.
func TestTheRefusalCommentMasksCredentials(t *testing.T) {
	r := newRig(t, "refusal")
	for _, tc := range []struct{ value, masked, leak string }{
		{"https://user:pass@host/x", "[redacted]@host", "user:pass"},
		{"Authorization: Bearer abcdef0123456789abcdef", "Bearer [redacted]", "abcdef0123456789abcdef"},
	} {
		n := refusalIssue(r, writer, "Carry it."+refusalBlock("carry_pr: "+tc.value), "agent")
		refusalHeal(r)
		said := refusalSaid(r, n)
		if len(said) != 1 || strings.Contains(said[0], tc.leak) || !strings.Contains(said[0], tc.masked) ||
			!strings.HasPrefix(said[0], "The factory made no card for this issue: The card block's `carry_pr` is ") {
			t.Errorf("%s: comments %q, want one with the value masked as %s", tc.value, said, tc.masked)
		}
	}
}
