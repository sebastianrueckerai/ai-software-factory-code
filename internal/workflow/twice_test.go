package workflow_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// readCardAs rebuilds the runner over a store that reads the card as status,
// and takes the issue's state label, as an attempt that died after the move
// left it.
func (g *workflowWorld) readCardAs(status string) {
	g.t.Helper()
	r, err := factoryd.NewRunner(g.config(), factorydtest.StaleStore{PGStore: g.pg, ID: cardID, Status: status}, kubeFake{}, g.f, nil, g.objects, &factoryd.SupervisorModel{})
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(r.WaitRungs)
	g.r = r
	for _, l := range slices.Clone(g.fj.Issue("sf/app", 1).Labels) {
		g.fj.Label("sf/app", 1, "poster", l, false)
	}
}

// newLabelledCard is newCardWorld whose project has a direct track and whose
// repository has the factory's labels.
func newLabelledCard(t *testing.T) *workflowWorld {
	t.Helper()
	g := newCardWorld(t, nil)
	p := g.tree.Projects["app"]
	p.Process = "maintenance"
	g.tree.Projects["app"] = p
	g.record()
	if _, err := g.f.EnsureLabels(t.Context(), "sf", "app", factoryd.ProjectIssueLabels(g.tree.Processes["maintenance"].Tracks)); err != nil {
		t.Fatal(err)
	}
	return g
}

// wantWait checks that the card and its issue's label stand at status.
func (g *workflowWorld) wantWait(status string) {
	g.t.Helper()
	if got, labels := cardStatus(g.t, g), g.fj.Issue("sf/app", 1).Labels; got != status || !slices.Contains(labels, "state/"+status) {
		g.t.Errorf("card %s, labels %v; want %s on both", got, labels, status)
	}
}

func (g *workflowWorld) count(query string, args ...any) int {
	g.t.Helper()
	var n int
	if err := g.pg.DB().QueryRowContext(g.t.Context(), query, args...).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

// A retry of a state's step after its move holds: the card stays, and the
// move has one event.
func TestSetStateHoldsOnARetryAfterItsMove(t *testing.T) {
	for _, state := range []string{"running", "in-review", "queued", "waiting-deps", "waiting-human", "waiting-poster", "waiting-image"} {
		t.Run(state, func(t *testing.T) {
			g := newLabelledCard(t)
			g.runAct(stepnames.ActivitySetState, cardID, state)
			moves := g.count(`SELECT count(*) FROM events WHERE task_id = $1 AND kind = $2`, cardID, kernel.EventTaskStatus)
			g.runAct(stepnames.ActivitySetState, cardID, state)
			g.wantWait(state)
			if n := g.count(`SELECT count(*) FROM events WHERE task_id = $1 AND kind = $2`, cardID, kernel.EventTaskStatus); n != moves {
				t.Errorf("%d status events after the retry, want the first run's %d", n, moves)
			}
		})
	}
}

// A second attempt of an information request, whether it reads the card
// moved already or read it before the move, answers the first's comment and
// asks the author nothing twice.
func TestRequestInfoHoldsWhenAnotherAttemptMovedTheCard(t *testing.T) {
	g := newLabelledCard(t)
	var first int64
	actOut(t, g.actEnv(), stepnames.ActivityRequestInfo, &first, cardID, "Which version do you use?")
	g.wantWait("waiting-poster")
	for _, read := range []string{"waiting-poster", "running"} {
		g.readCardAs(read)
		var again int64
		actOut(t, g.actEnv(), stepnames.ActivityRequestInfo, &again, cardID, "Which version do you use?")
		g.wantWait("waiting-poster")
		comments := len(g.fj.Issue("sf/app", 1).Comments)
		asks := g.count(`SELECT count(*) FROM events WHERE task_id = $1 AND kind = $2`, cardID, kernel.EventQuestionAsked)
		if again != first || comments != 1 || asks != 1 {
			t.Errorf("read %s: comment %d, the first's %d, %d comments and %d asks; want one of each", read, again, first, comments, asks)
		}
	}
}

// A second attempt of a park, whether it reads the card moved already or read
// it before the move, waits on the same tool card and writes the park's row
// once.
func TestParkForToolHoldsWhenAnotherAttemptMovedTheCard(t *testing.T) {
	g := newLabelledCard(t)
	var first activityio.ToolPark
	actOut(t, g.actEnv(), stepnames.ActivityParkForTool, &first, cardID, "ffmpeg", "cut a clip")
	g.wantWait("waiting-image")
	for _, read := range []string{"waiting-image", "running"} {
		g.readCardAs(read)
		var again activityio.ToolPark
		actOut(t, g.actEnv(), stepnames.ActivityParkForTool, &again, cardID, "ffmpeg", "cut a clip")
		g.wantWait("waiting-image")
		timeline, err := g.objects.Get(t.Context(), "sessions/"+cardID+"/timeline.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		rows, filed := bytes.Count(timeline, []byte(`"step":"image_park"`)), g.count(`SELECT count(*) FROM tasks WHERE id <> $1`, cardID)
		if again.Park.ToolTask == "" || again.Park.ToolTask != first.Park.ToolTask || !again.Park.CreatedAt.Equal(first.Park.CreatedAt) || rows != 1 || filed != 1 {
			t.Errorf("read %s: park %+v, the first's %+v, %d rows, %d tool cards; want the first's park, one row and one card", read, again.Park, first.Park, rows, filed)
		}
	}
}

// A card whose image has no pin parks again once its park was woken, with no
// session between: the new park has a row of its own, and its retry none.
func TestANewParkWithNoSessionBetweenHasItsOwnRow(t *testing.T) {
	g := newLabelledCard(t)
	if _, err := g.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET image = 'browser' WHERE id = $1`, cardID); err != nil {
		t.Fatal(err)
	}
	var first, second, again activityio.ToolPark
	actOut(t, g.actEnv(), stepnames.ActivityParkForTool, &first, cardID, "", "")
	if err := g.pg.WakeImagePark(t.Context(), cardID, first.Park.CreatedAt, "no build", ""); err != nil {
		t.Fatal(err)
	}
	g.runAct(stepnames.ActivitySetState, cardID, "running")
	actOut(t, g.actEnv(), stepnames.ActivityParkForTool, &second, cardID, "", "")
	actOut(t, g.actEnv(), stepnames.ActivityParkForTool, &again, cardID, "", "")
	timeline, err := g.objects.Get(t.Context(), "sessions/"+cardID+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if rows := bytes.Count(timeline, []byte(`"step":"image_park"`)); rows != 2 || second.Park.CreatedAt.Equal(first.Park.CreatedAt) || !again.Park.CreatedAt.Equal(second.Park.CreatedAt) {
		t.Errorf("%d rows for parks %+v, %+v and the retry's %+v; want two parks and a row for each", rows, first.Park, second.Park, again.Park)
	}
}

// diesAtAnchor is a store whose first intake event is never written, as for
// an attempt that died before it.
type diesAtAnchor struct {
	*factoryd.PGStore
	died bool
}

func (s *diesAtAnchor) InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error) {
	if !s.died {
		s.died = true
		return 0, errors.New("the attempt died")
	}
	return s.PGStore.InsertIntakeEvent(ctx, e)
}

// An information request that died between its comment and the comment's
// anchor is followed by one that takes that comment: one comment, one line,
// one anchor.
func TestRequestInfoThatDiedAfterItsCommentPostsNoSecondOne(t *testing.T) {
	g := newLabelledCard(t)
	r, err := factoryd.NewRunner(g.config(), &diesAtAnchor{PGStore: g.pg}, kubeFake{}, g.f, nil, g.objects, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.WaitRungs)
	g.r = r
	if _, err := g.actEnv().ExecuteActivity(stepnames.ActivityRequestInfo, cardID, "Which version do you use?"); err == nil {
		t.Fatal("the first attempt ended well, want it dead before the anchor")
	}
	var id int64
	actOut(t, g.actEnv(), stepnames.ActivityRequestInfo, &id, cardID, "Which version do you use?")
	g.wantWait("waiting-poster")
	timeline, err := g.objects.Get(t.Context(), "sessions/"+cardID+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	said := g.fj.Issue("sf/app", 1).Comments
	lines, anchors := bytes.Count(timeline, []byte(`"step":"info_requested"`)), g.count(`SELECT count(*) FROM intake_events WHERE task_id = $1 AND kind = $2 AND comment_id = $3`, cardID, factoryd.IntakeInfoRequest, id)
	if len(said) != 1 || said[0].ID != id || lines != 1 || anchors != 1 {
		t.Errorf("comment %d of %d, %d lines, %d anchors; want one of each", id, len(said), lines, anchors)
	}
}

// An information request that died between its anchor and its alert is
// followed by one that writes the alert, and a third run writes no other.
func TestRequestInfoThatDiedBeforeItsAlertWritesItOnce(t *testing.T) {
	g := newLabelledCard(t)
	var id int64
	actOut(t, g.actEnv(), stepnames.ActivityRequestInfo, &id, cardID, "Which version do you use?")
	if _, err := g.pg.DB().ExecContext(t.Context(), `DELETE FROM alerts WHERE task_id = $1`, cardID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		g.runAct(stepnames.ActivityRequestInfo, cardID, "Which version do you use?")
		all := g.count(`SELECT count(*) FROM alerts WHERE task_id = $1`, cardID)
		if n := g.count(`SELECT count(*) FROM alerts WHERE task_id = $1 AND kind = 'info_request' AND source = 'agent' AND detail->>'comment' = $2`, cardID, strconv.FormatInt(id, 10)); n != 1 || all != 1 {
			t.Errorf("%d alerts, %d of comment %d; want its one", all, n, id)
		}
	}
}

// diesAtRow is a store whose first card row is never written.
type diesAtRow struct {
	*factoryd.PGStore
	died bool
}

func (s *diesAtRow) CreateTask(ctx context.Context, t kernel.Task) error {
	if !s.died {
		s.died = true
		return errors.New("the attempt died")
	}
	return s.PGStore.CreateTask(ctx, t)
}

// A park that died between its tool card's issue and the card's row is
// followed by one whose tool card takes that issue.
func TestAParkThatDiedAfterItsToolCardsIssueFilesNoSecondOne(t *testing.T) {
	g := newLabelledCard(t)
	r, err := factoryd.NewRunner(g.config(), &diesAtRow{PGStore: g.pg}, kubeFake{}, g.f, nil, g.objects, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.WaitRungs)
	g.r = r
	// a dead attempt closes nothing
	const closes = "PATCH /api/v1/repos/sf/app/issues/2"
	g.fj.Fail(closes, 500, `{"message":"down"}`)
	if _, err := g.actEnv().ExecuteActivity(stepnames.ActivityParkForTool, cardID, "ffmpeg", "cut a clip"); err == nil {
		t.Fatal("the first attempt ended well, want it dead before the row")
	}
	g.fj.Unhandle(closes)
	var p activityio.ToolPark
	actOut(t, g.actEnv(), stepnames.ActivityParkForTool, &p, cardID, "ffmpeg", "cut a clip")
	if n := len(g.fj.Repo("sf/app").Issues); n != 2 || p.Park.ToolIssue != 2 {
		t.Errorf("%d issues, the tool card on #%d; want the card's and the tool card's on #2", n, p.Park.ToolIssue)
	}
}

// A park that asks a human after a refusal spends the refusal. Its retry puts
// the same ask and files no tool card.
func TestAParkThatAsksAHumanPutsTheSameAskOnARetry(t *testing.T) {
	g := newLabelledCard(t)
	var p, first, again activityio.ToolPark
	actOut(t, g.actEnv(), stepnames.ActivityParkForTool, &p, cardID, "ffmpeg", "cut a clip")
	if err := g.pg.WakeImagePark(t.Context(), cardID, p.Park.CreatedAt, "the build failed", ""); err != nil {
		t.Fatal(err)
	}
	g.runAct(stepnames.ActivitySetState, cardID, "running")
	actOut(t, g.actEnv(), stepnames.ActivityParkForTool, &first, cardID, "sox", "cut a sound")
	actOut(t, g.actEnv(), stepnames.ActivityParkForTool, &again, cardID, "sox", "cut a sound")
	timeline, err := g.objects.Get(t.Context(), "sessions/"+cardID+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	asks, filed := bytes.Count(timeline, []byte(`"human":true`)), g.count(`SELECT count(*) FROM tasks WHERE id <> $1`, cardID)
	if first.Ask == "" || again.Ask != first.Ask || asks != 1 || filed != 1 || cardStatus(t, g) != "running" {
		t.Errorf("asks %q and %q, %d lines, %d tool cards, card %s; want the one ask twice, one line, the first park's card and the card running", first.Ask, again.Ask, asks, filed, cardStatus(t, g))
	}
}

// A card whose filing died after its row, before its card_created, gets it
// from its own run, in the timeline and as a row, once however often the
// run's first step runs.
func TestACardsRunRecordsAFilingThatDiedBeforeItDid(t *testing.T) {
	g := newLabelledCard(t)
	for range 2 {
		g.runAct(stepnames.ActivityEnsureIssue, cardID)
	}
	timeline, err := g.objects.Get(t.Context(), "sessions/"+cardID+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Count(timeline, []byte(`"event":"card_created"`))
	rows := g.count(`SELECT count(*) FROM events WHERE task_id = $1 AND kind = $2 AND detail->>'issue' = '1' AND detail->>'track' = 'direct' AND (detail->>'budget_eur')::float8 = 5`, cardID, kernel.EventCardCreated)
	if lines != 1 || rows != 1 {
		t.Errorf("%d timeline lines and %d rows of card_created, want one of each", lines, rows)
	}
}
