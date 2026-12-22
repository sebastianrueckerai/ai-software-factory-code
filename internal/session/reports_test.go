package session_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// reportParent is the card a report task reads: the webhook's task of an
// outsider on the repository.
func reportParent() kernel.Task {
	return kernel.Task{ID: "t-parent", Status: "queued", Objective: "the slug breaks on BAD000", Repository: repo, SHA: "abc123",
		IssueNumber: 5, Author: "visitor", Source: "webhook", Track: policy.TrackDirect, RequiredCapabilities: []string{policy.ClassCoder}}
}

// reportSeed seeds the parent card and its running screening report task.
func reportSeed(t *testing.T, w *world) kernel.Task {
	t.Helper()
	if err := w.pg.CreateTask(context.Background(), reportParent()); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	report := kernel.Task{ID: "t1", Status: "running", Objective: "the slug breaks on BAD000", Repository: repo, SHA: "abc123",
		Process: "maintenance", Parent: "t-parent", Source: kernel.SourceScreening, Track: policy.TrackDirect,
		Author: "visitor", RequiredCapabilities: []string{policy.ClassAnalyzer}, BudgetEUR: 2}
	if err := w.pg.CreateTask(context.Background(), report); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return report
}

// A report session holds the read token only. No push token is minted, and the worker
// runs in report mode with no guide and no push URL. Its last message is kept on the
// report task, a request of its tool is refused, and a screening's verdict goes to the
// card and nowhere on the issue.
func TestAReportSessionHoldsTheReadTokenOnly(t *testing.T) {
	w := newWorld(t)
	reportSeed(t, w)
	// the filing's own shape: file_screening stores the answer as filed
	verdict := `{"verdict":"clear","reasons":[]}`
	mid := func(w *world) {
		res, err := w.runner.FileAnswer(context.Background(), "t1", policy.ToolFileScreening, json.RawMessage(verdict))
		if err != nil || len(res.Findings) != 0 {
			t.Fatalf("file_screening = %v, %v", res.Findings, err)
		}
		// a report pushes nothing: a push ask from it gets no token, and its
		// request_tool is refused while no image waits
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			err := w.runner.EscalateSession(context.Background(), "t1", cases.AgentAsk{Kind: cases.AskTool, Tool: "ffmpeg", Need: "cut"})
			if errors.Is(err, factoryd.ErrNoImageWait) {
				break
			}
			if !errors.Is(err, sessionfacts.ErrNoLiveSession) || time.Now().After(deadline) {
				t.Fatalf("a report session's request_tool = %v, want ErrNoImageWait", err)
			}
		}
	}
	tail := pushAskLine("c1", 1) + "\n" + reportFinishedLine(true, verdict) + "\n" + resultLine(true, verdict) + "\n"
	var clone, sec map[string]string
	wrap := func(w *world) { mid(w); clone, sec = reportInitEnv(w, "t1", "clone"), reportSecret(w, "t1") }
	if _, err := reportRun(w, "t1", "factory/small", 0, nil, "", tail, wrap); err != nil {
		t.Fatalf("RunReport: %v", err)
	}
	mints := mintsOf(t, w.fj)
	if len(mints) != 1 || mints[0].name != "task-t1-base" || !slices.Equal(mints[0].scopes, []string{"read:repository"}) ||
		!slices.Contains(mints[0].repos, repo) {
		t.Fatalf("minted %+v, want the read token only", mints)
	}
	env := w.podEnvs[0]
	if _, guided := env["REPORT_GUIDE"]; env["MODE"] != "report" || guided || env["PUSH_URL"] != "" || env["PUSH_TOKEN"] != "" {
		t.Fatalf("pod env = %v", env)
	}
	// the clone init container reads the repository only: a report has no fork
	if clone["MODE"] != "clone" || clone["REPO_TOKEN"] != "secret:task-git/REPO_TOKEN" || clone["REPO_SHA"] != "abc123" || clone["PUSH_URL"] != "" {
		t.Fatalf("clone env = %v", clone)
	}
	if _, pushed := sec["PUSH_TOKEN"]; pushed {
		t.Fatalf("task-git secret carries a push token: %v", sec)
	}
	if comments := reportComments(w.fj); len(comments) != 0 {
		t.Fatalf("comments %v, want none: a screening's verdict stays on the card", comments)
	}
	if got, _, _ := w.pg.Task(context.Background(), "t1"); got.AgentSummary != verdict {
		t.Fatalf("report kept = %q", got.AgentSummary)
	}
}

// A report session whose agent time runs out before it reports ends with
// that cause in words, the session's 10m of the rig's policy, and the way
// on: the worker's own end says only that it was stopped.
func TestAReportSessionThatRunsOutOfTimeSaysSo(t *testing.T) {
	w := newWorld(t)
	reportSeed(t, w)
	_, err := reportRun(w, "t1", "factory/small", 0, nil, "", "", nil)
	if err == nil || !strings.Contains(err.Error(), "the session's 10m of agent time ran out before it reported: report early") {
		t.Fatalf("RunReport = %v, want the run-out agent time named", err)
	}
}
