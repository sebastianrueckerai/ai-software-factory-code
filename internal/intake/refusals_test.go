package intake_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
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
	return kernel.Task{ID: id, Status: status, Repository: codeRepo, Kind: "agent", Source: factoryd.SourceWebhook, Track: "direct",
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

// Each holder state names its own way forward, whole, under a key of the
// holder and how it holds the item.
func TestTheRefusalTextNamesTheWayForwardByHolderState(t *testing.T) {
	r := newRig(t, "refusal")
	wait := "Wait for it to end, or close it. The factory looks at this issue again within a day. "
	built := "Change or remove the roadmap item in the card block of this issue's description."
	refile := func(issue int) string {
		return fmt.Sprintf("Add this line to the card block of this issue's description. A comment does not count.\n\n```\nrefile_of: %d\n```", issue)
	}
	for i, tc := range []struct{ status, text, hold string }{
		{"running", "card #1540, running, already builds roadmap item 60 of sf/ai-software-factory-code. " + wait + refile(1540), "open"},
		{"in-review", "card #1541, in review, already builds roadmap item 61 of sf/ai-software-factory-code. " + wait + refile(1541), "open"},
		{"closed", "card #1542, closed, still holds roadmap item 62 of sf/ai-software-factory-code. " + refile(1542), "ended"},
		{"failed", "card #1543, failed, still holds roadmap item 63 of sf/ai-software-factory-code. " + refile(1543), "ended"},
		{"done", "card #1544, done, already built roadmap item 64 of sf/ai-software-factory-code. " + built, "built"},
		{"merged", "card #1545, merged, already built roadmap item 65 of sf/ai-software-factory-code. " + built, "built"},
	} {
		item, body := 60+i, fmt.Sprintf("Build it.%s", refusalBlock(fmt.Sprintf("roadmap_item: %d", 60+i)))
		refusalHolder(t, r.pg, "t-"+tc.status, tc.status, int64(1540+i), item)
		n := refusalIssue(r, writer, body, "agent")
		if rec := r.post("issues", issuePayload("opened", n, writer, "Plan", body, "agent")); rec.Code != http.StatusOK {
			t.Fatalf("%s: webhook %d %s", tc.status, rec.Code, rec.Body)
		}
		want := "The factory made no card for this issue: " + tc.text + "\n\n<!-- factoryd refusal roadmap t-" + tc.status + " " + tc.hold + " -->"
		if got := refusalSaid(r, n); len(got) != 1 || got[0] != want {
			t.Errorf("%s: comments %q, want %q", tc.status, got, want)
		}
	}
}

// Eight deliveries of one refused issue at once post one comment.
func TestConcurrentRefusalsOfOneIssuePostOnce(t *testing.T) {
	r := newRig(t, "refusal")
	refusalHolder(t, r.pg, "t-holder", "running", 1547, 66)
	body := "Build 66." + refusalBlock("roadmap_item: 66")
	n := refusalIssue(r, writer, body, "agent")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if rec := r.post("issues", issuePayload("opened", n, writer, "Plan", body, "agent")); rec.Code != http.StatusOK {
				t.Errorf("webhook %d %s", rec.Code, rec.Body)
			}
		})
	}
	wg.Wait()
	if got := refusalSaid(r, n); len(got) != 1 {
		t.Errorf("comments = %q, want one", got)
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

// The heal pass leaves a refused issue for a day, and takes it up sooner
// when its text changed since the refusal (a lost edit event).
func TestTheHealPassRereadsARefusedIssueADayLaterOrOnceItsTextChanged(t *testing.T) {
	r := newRig(t, "refusal")
	refusalHolder(t, r.pg, "t-holder", "closed", 1547, 66)
	n := refusalIssue(r, writer, "Build 66."+refusalBlock("roadmap_item: 66"), "agent")
	refusalHeal(r)
	refusalExec(t, r.pg, `DELETE FROM tasks WHERE id = 't-holder'`)
	refusalHeal(r)
	if c := refusalCards(t, r.pg); c != 0 {
		t.Fatalf("the heal pass took up a fresh refusal: %d cards", c)
	}
	refusalExec(t, r.pg, `UPDATE intake_refusals SET at = now() - interval '25 hours'`)
	refusalHeal(r)
	if _, ok, err := r.pg.TaskByIssue(context.Background(), codeRepo, n); err != nil || !ok {
		t.Fatalf("the heal pass left a day-old refusal: %v %v", ok, err)
	}

	// a changed text is taken up at once
	r = newRig(t, "refusal")
	refusalHolder(t, r.pg, "t-holder", "closed", 1547, 66)
	n = refusalIssue(r, writer, "Build 66."+refusalBlock("roadmap_item: 66"), "agent")
	refusalHeal(r)
	if c := refusalCards(t, r.pg); c != 1 {
		t.Fatalf("the first pass filed a card: %d cards", c)
	}
	is := r.fj.Issue(codeRepo, n)
	r.fj.Edit(func() { is.Body = "Build 66." + refusalBlock("roadmap_item: 66", "refile_of: 1547") })
	refusalHeal(r)
	if _, ok, err := r.pg.TaskByIssue(context.Background(), codeRepo, n); err != nil || !ok {
		t.Fatalf("the heal pass missed the edit: %v %v", ok, err)
	}
}

// The delivery that loses the one-card-per-issue race has no refusal to
// tell: the issue's card exists, its labels stay the card's, and the
// winner's workflow starts.
func TestTheDeliveryThatLosesTheIssueRaceTellsNothing(t *testing.T) {
	r := newRig(t, "refusal")
	n := refusalIssue(r, writer, "Do it.", "agent")
	head := r.fj.Branch(codeRepo, "main")
	// the winner files between the loser's read of the issue's card and its
	// insert: at the loser's read of the base branch
	r.fj.Handle("GET /api/v1/repos/sf/ai-software-factory-code/branches/main", func(w http.ResponseWriter, _ *http.Request) {
		won := refusalCard("t-winner", "queued", n, 0, "Do it.")
		if err := r.pg.CreateTask(context.Background(), won); err != nil {
			t.Errorf("the winner: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"name":"main","commit":{"id":%q}}`, head)
	})
	refusalHeal(r)
	if got, l := refusalSaid(r, n), refusalLabels(r, n); len(got) != 0 || slices.Contains(l, factoryd.StateRefused) {
		t.Errorf("comments %q, labels %v: the race lost told the issue", got, l)
	}
	if w := r.wf.Started(); !slices.Equal(w, []string{"t-winner"}) {
		t.Errorf("started = %v, want the winner's card", w)
	}
	if c := refusalCards(t, r.pg); c != 1 {
		t.Errorf("cards = %d, want the winner's alone", c)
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

// A second reason on the same issue is told too: the key is the holder
// and how it holds the item.
func TestTheRefusalKeyIsTheHolderAndHowItHoldsTheItem(t *testing.T) {
	a := &factoryd.Refusal{Kind: factoryd.RefusalRoadmap, Holder: "t-a", Status: "running", Item: 1}
	for _, b := range []*factoryd.Refusal{{Kind: factoryd.RefusalRoadmap, Holder: "t-b", Status: "running"},
		{Kind: factoryd.RefusalRoadmap, Holder: "t-a", Status: "closed"}, {Kind: factoryd.RefusalRoadmap, Holder: "t-a", Status: "done"}} {
		if a.Key() == b.Key() {
			t.Errorf("keys %q and %q are one reason", a.Key(), b.Key())
		}
	}
	for _, status := range []string{"in-review", "queued", "waiting-human", "closing"} {
		if b := (&factoryd.Refusal{Kind: factoryd.RefusalRoadmap, Holder: "t-a", Status: status}); a.Key() != b.Key() {
			t.Errorf("keys %q and %q differ for a holder that stays open", a.Key(), b.Key())
		}
	}
	if (&factoryd.Refusal{Kind: factoryd.RefusalRoadmap, Holder: "t-a", Status: "done"}).Key() != (&factoryd.Refusal{Kind: factoryd.RefusalRoadmap, Holder: "t-a", Status: "merged"}).Key() {
		t.Errorf("done and merged hold the item alike")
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

// A closed or failed card frees its roadmap item for the issue that names
// it as its refile, and the refile takes the item over; any other card,
// open or done, and any other issue, still hold it.
func TestARefileTakesTheRoadmapItemOverFromAClosedOrFailedCard(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "refusal")
	for _, c := range []kernel.Task{
		refusalCard("t-closed", "closed", 1547, 66, "plan"),
		refusalCard("t-failed", "failed", 1646, 342, "plan"),
		refusalCard("t-done", "done", 1700, 400, "plan"),
		refusalCard("t-open", "running", 1701, 401, "plan"),
	} {
		if err := s.CreateTask(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(err error, holder string) bool {
		var r *factoryd.Refusal
		return errors.As(err, &r) && r.Kind == factoryd.RefusalRoadmap && r.Holder == holder
	}
	// no refile line: the closed card still holds item 66
	if err := s.CreateTask(ctx, refusalCard("t-a", "queued", 1667, 66, "plan"+refusalBlock("roadmap_item: 66"))); !refused(err, "t-closed") {
		t.Fatalf("a filing without a refile line: %v, want the closed card named", err)
	}
	// a refile line naming another issue frees nothing
	if err := s.CreateTask(ctx, refusalCard("t-b", "queued", 1667, 66, "plan"+refusalBlock("refile_of: 1646"))); !refused(err, "t-closed") {
		t.Fatalf("a refile of another issue: %v, want the closed card named", err)
	}
	// RoadmapHolder, the console's check, agrees
	if h, ok, err := s.RoadmapHolder(ctx, codeRepo, 66, 0); err != nil || !ok || h.ID != "t-closed" || h.Status != "closed" || h.IssueNumber != 1547 {
		t.Fatalf("RoadmapHolder without a refile = %+v %v %v", h, ok, err)
	}
	if _, ok, err := s.RoadmapHolder(ctx, codeRepo, 66, 1547); err != nil || ok {
		t.Fatalf("RoadmapHolder of its refile = %v %v, want the item free", ok, err)
	}
	// done and open cards are not freed by a refile line
	if err := s.CreateTask(ctx, refusalCard("t-c", "queued", 1800, 400, refusalBlock("refile_of: 1700"))); !refused(err, "t-done") {
		t.Fatalf("refile of a done card: %v", err)
	}
	if err := s.CreateTask(ctx, refusalCard("t-d", "queued", 1801, 401, refusalBlock("refile_of: 1701"))); !refused(err, "t-open") {
		t.Fatalf("refile of an open card: %v", err)
	}
	// the refiles of the closed and the failed card file and take their items
	if err := s.CreateTask(ctx, refusalCard("t-1667", "queued", 1667, 66, "plan"+refusalBlock("roadmap_item: 66", "refile_of: 1547"))); err != nil {
		t.Fatalf("the refile of the closed card: %v", err)
	}
	if err := s.CreateTask(ctx, refusalCard("t-1675", "queued", 1675, 342, "plan"+refusalBlock("roadmap_item: 342", "refile_of: 1646"))); err != nil {
		t.Fatalf("the refile of the failed card: %v", err)
	}
	for id, want := range map[string]int{"t-closed": 66, "t-failed": 342, "t-1667": 66, "t-1675": 342} {
		got, _, err := s.Task(ctx, id)
		if err != nil || got.RoadmapItem != want {
			t.Errorf("%s: roadmap item %d, %v; want %d", id, got.RoadmapItem, err, want)
		}
	}
	// the replaced cards keep the item they built and no longer hold it
	if h, ok, err := s.RoadmapHolder(ctx, codeRepo, 66, 0); err != nil || !ok || h.ID != "t-1667" {
		t.Fatalf("RoadmapHolder after the takeover = %+v %v %v, want the refile", h, ok, err)
	}
	// the item is held again: by the refile
	if err := s.CreateTask(ctx, refusalCard("t-e", "queued", 1900, 66, "plan")); !refused(err, "t-1667") {
		t.Fatalf("a third filing of item 66: %v, want the refile named", err)
	}
}

// The refusals of an issue are kept per reason, the least recently refused
// first, and a second record of a reason holds its current reason and hash.
func TestIntakeRefusalsAreKeptPerReasonOldestFirst(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "refusal")
	for _, r := range [][3]string{{"roadmap t-a", "first", "h1"}, {"roadmap t-b", "second", "h1"}, {"roadmap t-a", "again", "h2"}} {
		if err := s.RecordRefusal(ctx, "sf/r", 5, r[0], r[1], r[2]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.IntakeRefusals(ctx, "sf/r", 5)
	if err != nil || len(got) != 2 || got[0].Key != "roadmap t-b" || got[1].Key != "roadmap t-a" ||
		got[1].Reason != "again" || got[1].BodySHA != "h2" || got[0].BodySHA != "h1" || got[1].At.Before(got[0].At) {
		t.Fatalf("refusals = %+v, %v; want t-b then t-a (refused again last), t-a holding the current reason (again) and the new hash", got, err)
	}
	if got, err := s.IntakeRefusals(ctx, "sf/r", 6); err != nil || len(got) != 0 {
		t.Fatalf("another issue's refusals = %+v, %v", got, err)
	}
}
