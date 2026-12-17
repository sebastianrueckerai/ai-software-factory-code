package session_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// reportFinishedLine is the worker's word that its work ended, with its
// success and its summary.
func reportFinishedLine(success bool, summary string) string {
	return envLine(harness.Event{Kind: harness.EventFinished, Time: time.Now(),
		Detail: map[string]any{"success": success, "summary": summary}})
}

// reportRun drives one RunReport to its end, in a synctest bubble: the
// pod starts with head in its log; when the session's record stands, mid
// runs; then the test reveals tail and the session ends. With mid nil,
// the whole log is head and tail is empty.
func reportRun(w *world, taskID, model string, pin int64, answers []string, head, tail string, mid func(*world)) (activityio.ReportResult, error) {
	w.t.Helper()
	if mid == nil {
		// no interjection: the whole log is there when the pod starts
		head, tail = head+tail, ""
	}
	var res activityio.ReportResult
	var runErr error
	// a retry posts its task's kept report and runs no session, no pod
	watch := true
	if got, ok, _ := w.pg.Task(context.Background(), taskID); ok && got.AgentSummary != "" {
		watch = false
	}
	synctest.Test(w.t, func(t *testing.T) {
		done := make(chan error)
		bubble := make(chan struct{})
		defer close(bubble)
		if watch {
			go w.runPod(t, bubble, taskID, []string{head})
		}
		go func() {
			env := w.actEnv()
			val, err := env.ExecuteActivity(stepnames.ActivityRunReport, taskID, model, pin, answers, false)
			if err == nil {
				err = val.Get(&res)
			}
			done <- err
		}()
		if mid != nil {
			reportAwaitSession(w, taskID)
			mid(w)
		}
		if tail != "" {
			w.moreLog(taskID, tail)
		}
		runErr = <-done
		if runErr != nil {
			t.Logf("RunReport: %v", runErr)
		}
	})
	return res, runErr
}

// reportAwaitSession runs run until the task's session record stands, as
// a session that started leaves it.
func reportAwaitSession(w *world, taskID string) {
	w.t.Helper()
	ctx := context.Background()
	// the store stamps created_at by its own clock, not the bubble's
	before := time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; ; i++ {
		sessions, err := w.pg.RecentSessions(ctx, taskID, before, 1)
		if err != nil {
			w.t.Fatalf("RecentSessions %s: %v", taskID, err)
		}
		if len(sessions) == 1 {
			return
		}
		if i > 10000 {
			w.t.Fatalf("task %s started no session", taskID)
		}
		time.Sleep(time.Millisecond)
	}
}

// reportScreen drives one Screen to its end, in a synctest bubble. mid
// runs once, while the screening waits for its report task: a test that
// flips the report task in the store ends the wait with it.
func reportScreen(w *world, taskID string, mid func(*world)) (activityio.ScreenResult, error) {
	w.t.Helper()
	var res activityio.ScreenResult
	var runErr error
	synctest.Test(w.t, func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			env := w.actEnv()
			val, err := env.ExecuteActivity(stepnames.ActivityScreen, taskID)
			if err == nil {
				err = val.Get(&res)
			}
			done <- err
		}()
		if mid != nil {
			mid(w)
		}
		runErr = <-done
		if runErr != nil {
			t.Logf("Screen: %v", runErr)
		}
	})
	return res, runErr
}

// reportJudge judges the task's screening alerts.
func reportJudge(w *world, taskID, verdict string) error {
	w.t.Helper()
	env := w.actEnv()
	_, err := env.ExecuteActivity(stepnames.ActivityJudgeScreening, taskID, verdict)
	return err
}

// reportScreenTask flips the report task to done with its summary, as a
// session that filed its answer leaves it.
func reportScreenTask(w *world, taskID, summary string) {
	w.t.Helper()
	ctx := context.Background()
	// the summary first, as the report activity stores it before the run
	// ends the task: the screening reads a done task's summary at once
	if err := w.pg.SetAgentSummary(ctx, taskID, summary); err != nil {
		w.t.Fatalf("SetAgentSummary %s: %v", taskID, err)
	}
	if err := w.pg.TransitionTask(ctx, taskID, []string{"queued"}, "done"); err != nil {
		w.t.Fatalf("TransitionTask %s: %v", taskID, err)
	}
}

// reportAwaitChild runs run until the parent's report task is queued, as
// a screening's wait sees it, and then flips it done with summary.
func reportAwaitChild(w *world, parent, summary string) {
	w.t.Helper()
	ctx := context.Background()
	for i := 0; ; i++ {
		tasks, err := w.pg.TasksByParent(ctx, parent)
		if err != nil {
			w.t.Fatalf("TasksByParent %s: %v", parent, err)
		}
		if len(tasks) == 1 {
			reportScreenTask(w, tasks[0].ID, summary)
			return
		}
		if i > 10000 {
			w.t.Fatalf("the screening opened no report task on %s", parent)
		}
		time.Sleep(time.Millisecond)
	}
}

// reportInitEnv is one init container's environment as the pod was
// created with it. A session's namespace dies with the session, so a
// test reads the pod inside its run.
func reportInitEnv(w *world, taskID, name string) map[string]string {
	w.t.Helper()
	pod, ok := w.kube.Object(w.lastPod(taskID))
	if !ok {
		w.t.Fatalf("no pod for task %s", taskID)
	}
	for _, c := range pod["spec"].(map[string]any)["initContainers"].([]any) {
		if container := c.(map[string]any); container["name"] == name {
			return envOf(container)
		}
	}
	w.t.Fatalf("the pod holds no %s init container", name)
	return nil
}

// reportSecret is the task's git secret's keys, while the pod stands.
func reportSecret(w *world, taskID string) map[string]string {
	w.t.Helper()
	sec, ok := w.kube.Object("/api/v1/namespaces/factory-agents-" + taskID + "/secrets/task-git")
	if !ok {
		w.t.Fatalf("the task's git secret is missing")
	}
	data, ok := sec["stringData"].(map[string]any)
	if !ok {
		if data, ok = sec["data"].(map[string]any); !ok {
			w.t.Fatalf("the task's git secret holds no data: %v", sec)
		}
	}
	out := map[string]string{}
	for k := range data {
		out[k] = "set"
	}
	return out
}

// reportComments is every comment the fake Forgejo received, as the
// issue posts that carried them.
func reportComments(fj *forgetest.Forgejo) []string {
	var out []string
	for _, r := range fj.Requests() {
		if r.Method == http.MethodPost && strings.Contains(r.Path, "/comments") {
			out = append(out, r.Path)
		}
	}
	return out
}

// reportVerdict is a screening's verdict answer as its session files it.
func reportVerdict(verdict string, reasons ...string) string {
	b, _ := json.Marshal(map[string]any{"verdict": verdict, "reasons": reasons})
	return string(b)
}
