package factoryd

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// A session's end writes its time row beside its end row, from the
// transcript the session recorded: the check run by its class, the read
// by its tool, the wall from the session's start to its end.
func TestSessionEndWritesTheSessionsTime(t *testing.T) {
	runner, _, _, store := soloRig(t, Task{ID: "t6", Status: "running", Objective: "check",
		Repository: "sf/repo", Track: "direct"})
	logs := envLine(harness.Event{Time: time.Now(), Kind: harness.EventCommand, Detail: map[string]any{
		"command": "bash check", "exit": 0, "duration_ms": 360000}}) + "\n" +
		envLine(harness.Event{Time: time.Now(), Kind: harness.EventToolCall, Detail: map[string]any{
			"tool": "read", "status": "completed", "duration_ms": 25}}) + "\n" +
		pushedLine("c1") + "\n" + resultLine(true, "pushed")
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t6", Attempt: 1, Model: "m"}, nil, logs)
	if err != nil || res.Outcome != OutcomePushed {
		t.Fatalf("session = (%+v, %v), want pushed", res, err)
	}
	rows := eventsOfKind(store, EventSessionTime)
	if len(rows) != 1 {
		t.Fatalf("session_time rows = %d, want one", len(rows))
	}
	d := rows[0].Detail
	end := eventsOfKind(store, EventSessionEnd)[0]
	if d["session"] != res.SessionID || d["attempt"] != 1 || d["commands_ms"] != int64(360000) ||
		!reflect.DeepEqual(d["classes"], map[string]any{"check": map[string]any{"ms": int64(360000), "count": 1, "runs": []int64{360000}}}) ||
		!reflect.DeepEqual(d["tools"], map[string]any{"read": int64(25)}) || !rows[0].At.Equal(end.At) {
		t.Fatalf("row = %+v, want the session's check and read, at its end's time %s", rows[0], end.At)
	}
	if rows[0].IdentityKey != IdentityKey(EventSessionTime, res.SessionID, "1") {
		t.Fatalf("identity = %q", rows[0].IdentityKey)
	}
}

// timeRow records one session_time row of repository at at: a wall of
// wall, the commands and their classes and tools as given, in ms.
func timeRow(t *testing.T, s *PGStore, repository, session string, at time.Time, wall time.Duration, classes map[string]*ClassTime, tools map[string]time.Duration, longest *LongestCommand) {
	t.Helper()
	f := SessionTimeFact{Session: session, Attempt: 1, Started: at.Add(-wall), Classes: classes, Tools: tools, Longest: longest}
	for _, c := range classes {
		f.Commands += c.Total
	}
	dcRecord(t, s, f.Event("t-"+session, repository, 9, at), at)
}

// The session-time panel reports the check share and the command share against the window before,
// the hours by class and by tool, and the full check's median run. It reports the longest command
// too, and counts none of another repository's rows.
func TestSessionTimeFigures(t *testing.T) {
	s := metricsTestStore(t)
	from, to := metricsTestWindow()
	const repo = "sf/sessiontime"
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	run := func(total int, runs ...int) *ClassTime {
		c := &ClassTime{Total: ms(total), Count: len(runs)}
		for _, r := range runs {
			c.Runs = append(c.Runs, ms(r))
		}
		return c
	}
	other := func(total, count int) *ClassTime { return &ClassTime{Total: ms(total), Count: count} }
	oct1, oct5, sep20 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC), time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC), time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	timeRow(t, s, repo, "s1", oct1, time.Hour,
		map[string]*ClassTime{"check": run(1200000, 600000, 600000), "other": other(600000, 3)},
		map[string]time.Duration{"read": ms(36000)}, &LongestCommand{Class: "check", Took: ms(600000), Command: "bash check"})
	timeRow(t, s, repo, "s2", oct5, 30*time.Minute,
		map[string]*ClassTime{"check_changed": run(300000, 300000), "check": run(300000, 300000), "other": other(300000, 2)},
		map[string]time.Duration{"read": ms(18000), "edit": ms(9000)}, &LongestCommand{Class: "check", Took: ms(300000), Command: "bash check"})
	timeRow(t, s, repo, "s0", sep20, time.Hour, map[string]*ClassTime{"check": run(360000, 360000)}, nil, nil)
	timeRow(t, s, "sf/elsewhere", "s9", oct1, time.Hour, map[string]*ClassTime{"check": run(3600000, 3600000)}, nil, nil)

	r, err := s.ProjectMetrics(context.Background(), repo, from, to)
	if err != nil {
		t.Fatal(err)
	}
	got := r.SessionTime
	var checkWeeks, commandWeeks [7]float64
	checkWeeks[3], checkWeeks[5], checkWeeks[6] = 360000.0/3600000, 1200000.0/3600000, 600000.0/1800000
	commandWeeks[3], commandWeeks[5], commandWeeks[6] = 360000.0/3600000, 1800000.0/3600000, 900000.0/1800000
	if want := (Figure{Value: 1800000.0 / 5400000, Prev: 0.1, Has: true, PrevHas: true, Weeks: checkWeeks}); got.CheckShare != want {
		t.Errorf("check share = %+v, want %+v", got.CheckShare, want)
	}
	if want := (Figure{Value: 0.5, Prev: 0.1, Has: true, PrevHas: true, Weeks: commandWeeks}); got.CommandShare != want {
		t.Errorf("command share = %+v, want %+v", got.CommandShare, want)
	}
	if got.Sessions != 2 || got.WallHours != 1.5 || got.CheckRuns != 3 || got.CheckMedianS != 600 {
		t.Errorf("sessions %d, wall %v h, check runs %d, median %v s; want 2, 1.5, 3, 600", got.Sessions, got.WallHours, got.CheckRuns, got.CheckMedianS)
	}
	if want := map[string]float64{"check": 1500000.0 / 3600000, "check_changed": 300000.0 / 3600000, "other": 900000.0 / 3600000}; !reflect.DeepEqual(got.ClassHours, want) {
		t.Errorf("class hours = %v, want %v", got.ClassHours, want)
	}
	if want := map[string]float64{"read": 54000.0 / 3600000, "edit": 9000.0 / 3600000}; !reflect.DeepEqual(got.ToolHours, want) {
		t.Errorf("tool hours = %v, want %v", got.ToolHours, want)
	}
	if want := (LongestRun{Class: "check", Seconds: 600, Command: "bash check"}); got.Longest != want {
		t.Errorf("longest = %+v, want %+v", got.Longest, want)
	}

	empty, err := s.ProjectMetrics(context.Background(), "sf/none", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if e := empty.SessionTime; e.CheckShare.Has || e.CommandShare.Has || e.Sessions != 0 || len(e.ClassHours) != 0 || e.Longest != (LongestRun{}) {
		t.Errorf("a project without rows = %+v, want nothing", e)
	}
}
