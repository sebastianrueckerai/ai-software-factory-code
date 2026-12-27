package session_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// TestADeadSessionCheckinHandsItsNoteToTheNextBrief runs a session that
// opens on its predecessor's dead check-in: the conversation judges from
// the parent's record, its handover note becomes the brief the session
// codes on, and the record rides the result.
func TestADeadSessionCheckinHandsItsNoteToTheNextBrief(t *testing.T) {
	w := newWorld(t)
	checkinTask(t, w)
	seedRecord(t, w, "s-dead-1",
		`{"kind":"model_call"}`,
		`{"kind":"command","detail":{"command":"go build ./...","exit":1,"output":"store.go:9:2: undefined: TasksByPR"}}`)
	script := &checkScript{answers: []checkinAnswer{
		answerText(`{"decision":"handover","handover":"start from the failing test"}`),
	}}
	script.start(w)
	res, err := w.run(activityio.SessionInput{
		TaskID: "t1", Attempt: 1, Model: "factory/small", ParentSessionID: "s-dead-1",
		CheckInAsk: &gateresults.CheckInAsk{Moment: sessionfacts.CheckInDead, Stop: "wall clock with the work uncommitted"},
	}, changeLine()+doneLine())
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.Outcome != activityio.OutcomeNoPush || res.Summary != "done" {
		t.Fatalf("result = %+v, want the session run on to its own end", res)
	}
	ck := res.CheckIn
	if ck == nil || ck.Decision != sessionfacts.CheckHandover || ck.Handover != "start from the failing test" {
		t.Fatalf("check-in = %+v, want the answer's handover", ck)
	}
	if ck.Record == nil || ck.Record.Moment != sessionfacts.CheckInDead || ck.Record.ParentSession != "s-dead-1" ||
		ck.Record.Session != res.SessionID || len(ck.Record.Calls) != 1 || ck.Record.Calls[0].Name != "big" {
		t.Fatalf("record = %+v, want the dead moment's one call on the big alias", ck.Record)
	}
	briefs := w.worker.Briefs()
	if len(briefs) != 1 || !strings.Contains(briefs[0], "start from the failing test") {
		t.Fatalf("briefs = %q, want the note as the session's brief", briefs)
	}
	if script.taken() != 1 {
		t.Fatalf("calls = %d, want the one answer call", script.taken())
	}
	in := script.text(0)
	if !strings.Contains(in, "Session s-dead-1 ended without a result: wall clock with the work uncommitted.") {
		t.Fatalf("the statement does not open on the dead session's stop:\n%s", in)
	}
	if !strings.Contains(in, "The parent session's whole record sits at /workspace/.factory/sessions/s-dead-1.jsonl") ||
		!strings.Contains(in, `store.go:9:2: undefined: TasksByPR`) {
		t.Fatalf("the statement lacks the record's path or its tail:\n%s", in)
	}
}

// A factoryd that crashed during the start check-in left a pod that still
// waits for its brief: the next attempt runs the check-in and sends the
// brief. A pod that has its brief gets no second one. A row that says no
// while the worker has its brief, as after a record that failed, buys no
// check-in, and the row then says so.
func TestAReattachedPodGetsTheBriefItLacks(t *testing.T) {
	for name, tc := range map[string]struct {
		briefed, started bool
		want             int
	}{
		"no brief yet":      {want: 1},
		"briefed":           {briefed: true, started: true},
		"the record failed": {started: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			checkinTask(t, w)
			seedRecord(t, w, "s-dead-1", `{"kind":"model_call"}`)
			seedRecord(t, w, "s1")
			ctx := context.Background()
			if err := w.pg.InsertSession(ctx, kernel.Session{ID: "s1", TaskID: "t1", Model: "small"}); err != nil {
				t.Fatal(err)
			}
			const pod = "/api/v1/namespaces/factory-agents-t1/pods/worker-s1"
			w.kube.Put(pod, `{"spec":{"containers":[{"name":"worker","env":[{"name":"REPO_SHA","value":"abc123"}]}]}}`)
			w.kube.SetPodStatus(pod, "Running", "127.0.0.1")
			w.kube.SetLog(pod, changeLine()+doneLine())
			// the bubble's clock starts at midnight UTC 2000-01-01
			began := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Add(-3 * time.Minute)
			if tc.started {
				w.worker.Started()
			}
			if err := w.pg.PutLiveSession(ctx, sessionfacts.LiveSession{TaskID: "t1", SessionID: "s1", Namespace: "factory-agents-t1", Pod: "worker-s1", PodUID: "u1",
				MessageToken: "s1-token", Owner: "crashed-factoryd", Activity: reattachActivity, StartedAt: began, RunningAt: &began, Deadline: began.Add(time.Hour), Briefed: tc.briefed}); err != nil {
				t.Fatal(err)
			}
			script := &checkScript{answers: []checkinAnswer{answerText(`{"decision":"handover","handover":"start from the failing test"}`)}}
			script.start(w)
			res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small", ParentSessionID: "s-dead-1",
				CheckInAsk: &gateresults.CheckInAsk{Moment: sessionfacts.CheckInDead, Stop: "wall clock with the work uncommitted"}})
			if err != nil || res.SessionID != "s1" || res.Summary != "done" {
				t.Fatalf("RunSession = %+v, %v, want s1 run to its own end", res, err)
			}
			briefs := w.worker.Briefs()
			if len(briefs) != tc.want || script.taken() != tc.want || tc.want == 1 && !strings.Contains(briefs[0], "start from the failing test") {
				t.Fatalf("%d check-in calls and the briefs %q, want %d of each", script.taken(), briefs, tc.want)
			}
		})
	}
}
