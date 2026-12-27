package proofs_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// heldChat is the check-in's model of a factoryd that stops mid-call: its call answers only once released,
// and then with an error, as a call the process lost, or with its context's end.
type heldChat struct{ called, release chan struct{} }

func (h heldChat) Call(ctx context.Context, _, _ string, _ factoryd.CheckinRequest) (factoryd.CheckinResponse, error) {
	select {
	case h.called <- struct{}{}:
	default:
	}
	select {
	case <-h.release:
		return factoryd.CheckinResponse{}, errors.New("the process is gone")
	case <-ctx.Done():
		return factoryd.CheckinResponse{}, ctx.Err()
	}
}

// A factoryd that stops while rung 1 talks leaves the step in progress. The next factoryd runs the
// conversation again when its work starts, on that same step: the case resolves on the answer, the card
// holds one step of rung 1, ended resolved, so the per-card count of rung 1 runs reads 1, not 2.
func TestARestartRunsAnInterruptedCheckinAgainOnItsStep(t *testing.T) {
	ch := &chat{answers: []factoryd.CheckinResponse{extendWith()}}
	g := newCheckinRig(t, ch)
	held := heldChat{called: make(chan struct{}, 1), release: make(chan struct{})}
	g.runner.Checkin = held
	t.Cleanup(func() { close(held.release) })
	ctx := context.Background()
	in := cases.Stop{Reason: "the session cap", Kind: casekinds.CaseSessionCap}.Input()
	in.TaskID, in.Head = g.id, g.head
	val, err := g.activity(ctx, stepnames.ActivityOpenTrip, in)
	if err != nil {
		t.Fatal(err)
	}
	var out cases.TripOutcome
	if err := val.Get(&out); err != nil {
		t.Fatal(err)
	}
	<-held.called
	steps, err := g.pg.CaseSteps(ctx, out.CaseID)
	if err != nil {
		t.Fatal(err)
	}
	first, ok := factoryd.InProgress(steps, 1)
	if !ok {
		t.Fatalf("no step of rung 1 in progress while its call runs: %+v", steps)
	}

	g.build()
	g.runner.Checkin = ch
	g.runner.ResumeRungs(ctx, g.pg)
	await(t, "the case to resolve", func() bool {
		c, _ := g.pg.CaseByID(ctx, out.CaseID)
		return c.Status == cases.CaseResolved
	})
	if got := ch.inputs(); len(got) != 1 {
		t.Fatalf("the model after the restart was asked %d times, want once", len(got))
	}
	var n int
	if err := g.pg.DB().QueryRowContext(ctx, `SELECT count(*) FROM case_steps s JOIN cases c ON c.id = s.case_id WHERE c.task_id = $1 AND s.rung = 1`, g.id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	steps, err = g.pg.CaseSteps(ctx, out.CaseID)
	if err != nil {
		t.Fatal(err)
	}
	i := len(steps) - 1
	if n != 1 || steps[i].ID != first.ID || steps[i].Rung != 1 || steps[i].Outcome != cases.StepResolved {
		t.Fatalf("rung 1's steps on the card = %d, the last step %+v; want the one step %d, resolved", n, steps[i], first.ID)
	}
}

// A step the stopped factoryd left past its due is the expiry's: the next factoryd runs no conversation on
// it, and the step stays in progress for the pass that hands it up.
func TestARestartRunsNoCheckinPastItsDue(t *testing.T) {
	ch := &chat{answers: []factoryd.CheckinResponse{extendWith()}}
	g := newCheckinRig(t, ch)
	held := heldChat{called: make(chan struct{}, 1), release: make(chan struct{})}
	g.runner.Checkin = held
	t.Cleanup(func() { close(held.release) })
	ctx := context.Background()
	in := cases.Stop{Reason: "the session cap", Kind: casekinds.CaseSessionCap}.Input()
	in.TaskID, in.Head = g.id, g.head
	val, err := g.activity(ctx, stepnames.ActivityOpenTrip, in)
	if err != nil {
		t.Fatal(err)
	}
	var out cases.TripOutcome
	if err := val.Get(&out); err != nil {
		t.Fatal(err)
	}
	<-held.called
	steps, err := g.pg.CaseSteps(ctx, out.CaseID)
	if err != nil {
		t.Fatal(err)
	}
	first, ok := factoryd.InProgress(steps, 1)
	if !ok {
		t.Fatalf("no step of rung 1 in progress while its call runs: %+v", steps)
	}
	if _, err := g.pg.DB().ExecContext(ctx, `UPDATE case_steps SET due_at = now() - interval '1 minute' WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}

	g.build()
	g.runner.Checkin = ch
	g.runner.ResumeRungs(ctx, g.pg)
	g.runner.WaitRungs()
	if got := ch.inputs(); len(got) != 0 {
		t.Fatalf("the model after the restart was asked %d times, want none", len(got))
	}
	steps, err = g.pg.CaseSteps(ctx, out.CaseID)
	if err != nil {
		t.Fatal(err)
	}
	if again, ok := factoryd.InProgress(steps, 1); !ok || again.ID != first.ID {
		t.Fatalf("rung 1's step after the restart = %+v, %v; want step %d still in progress", again, ok, first.ID)
	}
}

// A factoryd that shuts down ends its rung 1 conversations before it hands on the work lock: the cut
// conversation writes nothing, so its step stays in progress and its case open for the next factoryd.
func TestAShutdownEndsRung1BeforeTheNextFactorydRunsIt(t *testing.T) {
	g := newCheckinRig(t, &chat{})
	held := heldChat{called: make(chan struct{}, 1), release: make(chan struct{})}
	g.runner.Checkin = held
	t.Cleanup(func() { close(held.release) })
	ctx := context.Background()
	in := cases.Stop{Reason: "the session cap", Kind: casekinds.CaseSessionCap}.Input()
	in.TaskID, in.Head = g.id, g.head
	val, err := g.activity(ctx, stepnames.ActivityOpenTrip, in)
	if err != nil {
		t.Fatal(err)
	}
	var out cases.TripOutcome
	if err := val.Get(&out); err != nil {
		t.Fatal(err)
	}
	<-held.called
	steps, err := g.pg.CaseSteps(ctx, out.CaseID)
	if err != nil {
		t.Fatal(err)
	}
	first, ok := factoryd.InProgress(steps, 1)
	if !ok {
		t.Fatalf("no step of rung 1 in progress while its call runs: %+v", steps)
	}

	stopped := make(chan struct{})
	go func() {
		g.runner.StopRungs(time.Minute)
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("StopRungs waited past the conversation's end")
	}
	steps, err = g.pg.CaseSteps(ctx, out.CaseID)
	if err != nil {
		t.Fatal(err)
	}
	c, err := g.pg.CaseByID(ctx, out.CaseID)
	if err != nil {
		t.Fatal(err)
	}
	if again, ok := factoryd.InProgress(steps, 1); !ok || again.ID != first.ID || c.Status != cases.CaseOpen {
		t.Fatalf("after the stop: rung 1's step %+v (%v), case %s; want step %d in progress on the open case", again, ok, c.Status, first.ID)
	}
}

// A pause of the work, as when the database is away, ends the rung 1 conversations that an activity
// started: the cut one writes nothing, and the work that starts again runs the same step to its answer.
func TestAPauseEndsRung1AndTheNextStartRunsItsStep(t *testing.T) {
	g := newCheckinRig(t, &chat{})
	held := heldChat{called: make(chan struct{}, 1), release: make(chan struct{})}
	g.runner.Checkin = held
	t.Cleanup(func() { close(held.release) })
	ctx := context.Background()
	work := &metrics.WorkStarts{}
	work.Open()
	in := cases.Stop{Reason: "the session cap", Kind: casekinds.CaseSessionCap}.Input()
	in.TaskID, in.Head = g.id, g.head
	val, err := g.activity(work.Context(ctx), stepnames.ActivityOpenTrip, in)
	if err != nil {
		t.Fatal(err)
	}
	var out cases.TripOutcome
	if err := val.Get(&out); err != nil {
		t.Fatal(err)
	}
	<-held.called
	work.Pause()
	g.runner.WaitRungs()
	steps, err := g.pg.CaseSteps(ctx, out.CaseID)
	if err != nil {
		t.Fatal(err)
	}
	first, ok := factoryd.InProgress(steps, 1)
	if !ok {
		t.Fatalf("after the pause rung 1's steps are %+v, want one in progress", steps)
	}
	g.runner.Checkin = &chat{answers: []factoryd.CheckinResponse{extendWith()}}
	g.runner.ResumeRungs(work.Context(ctx), g.pg)
	g.runner.WaitRungs()
	if steps, err = g.pg.CaseSteps(ctx, out.CaseID); err != nil {
		t.Fatal(err)
	}
	if last := steps[len(steps)-1]; last.ID != first.ID || last.Outcome != cases.StepResolved {
		t.Fatalf("rung 1's last step after the start = %+v, want step %d resolved", last, first.ID)
	}
}
