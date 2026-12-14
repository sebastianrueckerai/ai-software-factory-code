package session_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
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
		Process: "maintenance", Parent: "t-parent", Source: factoryd.SourceScreening, Track: policy.TrackDirect,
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
	w := reportWorld(t)
	reportSeed(t, w)
	// the filing's own shape: file_screening stores the answer as filed
	verdict := `{"verdict":"clear","reasons":[]}`
	mid := func(w *world) {
		found, err := w.runner.FileAnswer(context.Background(), "t1", policy.ToolFileScreening, json.RawMessage(verdict))
		if err != nil || len(found) != 0 {
			t.Fatalf("file_screening = %v, %v", found, err)
		}
		// a report pushes nothing: a push ask from it gets no token, and its
		// request_tool is refused while no image waits
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			err := w.runner.EscalateSession(context.Background(), "t1", factoryd.AgentAsk{Kind: factoryd.AskTool, Tool: "ffmpeg", Need: "cut"})
			if errors.Is(err, factoryd.ErrNoImageWait) {
				break
			}
			if !errors.Is(err, factoryd.ErrNoLiveSession) || time.Now().After(deadline) {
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

// A report on an alert-filed task's issue reads it as telemetry.
func TestAReportOnAnAlertFiledCardRunsAsTelemetry(t *testing.T) {
	w := reportWorld(t)
	parent := reportParent()
	parent.Source, parent.Author = factoryd.SourceAlert, "factory-agent"
	if err := w.pg.CreateTask(context.Background(), parent); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := w.pg.CreateTask(context.Background(), kernel.Task{ID: "t1", Status: "running", Objective: "o", Repository: repo,
		SHA: "abc123", Process: "maintenance", Parent: "t-parent", Source: factoryd.SourceScreening, Track: policy.TrackDirect,
		Author: "factory-agent", RequiredCapabilities: []string{policy.ClassAnalyzer}, BudgetEUR: 2}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	logs := resultLine(true, `{"verdict": "clear"}`) + "\n"
	if _, err := reportRun(w, "t1", "factory/small", 0, nil, logs, "", nil); err != nil {
		t.Fatalf("RunReport: %v", err)
	}
	if got := w.podEnvs[0]["AUTHOR_STANDING"]; got != harness.StandingTelemetry {
		t.Fatalf("standing = %q", got)
	}
}

// A report run with the human's answers to its stops hands them to its
// session: the pod carries them and the session's statement holds the
// human's words.
func TestAReportSessionCarriesTheHumanAnswersIntoItsStatement(t *testing.T) {
	w := reportWorld(t)
	reportSeed(t, w)
	answer := `sebastian (2026-11-12), to "The gate supervisor stopped RunReport (attempt 1) past its bound of 10m0s: the session made no call": size it from the handler alone`
	verdict := reportVerdict("clear")
	logs := reportFinishedLine(true, verdict) + "\n" + resultLine(true, verdict) + "\n"
	if _, err := reportRun(w, "t1", "factory/small", 0, []string{answer}, logs, "", nil); err != nil {
		t.Fatalf("RunReport: %v", err)
	}
	env := w.podEnvs[0]
	var carried []string
	if err := json.Unmarshal([]byte(env["ANSWERS"]), &carried); err != nil || !slices.Equal(carried, []string{answer}) {
		t.Fatalf("ANSWERS = %s (%v), want [%q]", env["ANSWERS"], err, answer)
	}
}

// A report session whose model call crossed its cost hold fails naming the
// call's state: the prompt, cached and output tokens, the cost, the hold
// and the fitting action.
func TestAReportSessionNamesACostHoldCrossing(t *testing.T) {
	const said = "the agent ended without a last message"
	w := reportWorld(t)
	reportSeed(t, w)
	limit, hold, cost := 24576, 0.131, 0.1392
	gs := reportAudit(t)
	mid := func(w *world) {
		reportCall(t, gs, gateway.AuditRow{TaskID: "t1", Kind: gateway.AuditKindAgent, Decision: "allowed", ModelAlias: "small",
			PromptTokens: 90000, CachedTokens: 0, OutputTokens: 3000, OutputLimit: &limit, HoldEUR: &hold, CallCostEUR: &cost,
			OverHold: policy.OverHold("t1", "session small", cost, hold)})
	}
	tail := resultLine(false, said) + "\n"
	_, err := reportRun(w, "t1", "factory/small", 0, nil, "", tail, mid)
	want := "A model call on small crossed its cost hold: " +
		"90000 prompt tokens (0 cached) and 3000 output tokens cost 0.14 EUR against a hold of 0.13 EUR. " +
		"Its prompt cost more than the hold priced, so a smaller context fits: read fewer and smaller files"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("RunReport = %v, want %q", err, want)
	}
}

// A report session the gateway refused at a cap answers the refusal
// instead of failing the report task: its model call's row, not a tool
// call's, and whether a call of it was allowed before.
func TestAReportSessionAnswersACapRefusal(t *testing.T) {
	w := reportWorld(t)
	reportSeed(t, w)
	gs := reportAudit(t)
	mid := func(w *world) {
		reportCall(t, gs, gateway.AuditRow{TaskID: "t1", Kind: gateway.AuditKindAgent, Decision: "allowed"})
		reportCall(t, gs, gateway.AuditRow{TaskID: "t1", Kind: gateway.AuditKindAgent, Decision: policy.RefusedMonthCap, Reason: "spent"})
	}
	tail := resultLine(false, "the model call failed: refused_month_cap") + "\n"
	res, err := reportRun(w, "t1", "factory/small", 0, nil, "", tail, mid)
	if err != nil || res.Capped == nil || res.Capped.Decision != policy.RefusedMonthCap || res.Capped.Reason != "spent" ||
		!res.Capped.Allowed || res.Capped.At.IsZero() || len(reportComments(w.fj)) != 0 {
		t.Fatalf("RunReport = %+v, %v, comments %v; want the month cap's refusal, no comment", res, err, reportComments(w.fj))
	}
}

// A report session the provider refused at its first call answers the
// refusal, with no comment; with no refusal row, the session ends
// without a report as before.
func TestAReportSessionNamesAProviderRefusal(t *testing.T) {
	const said = "DashscopeException: budget exhausted (status 429)"
	for name, seeded := range map[string]bool{"provider 429": true, "no refusal row": false} {
		t.Run(name, func(t *testing.T) {
			w := reportWorld(t)
			reportSeed(t, w)
			gs := reportAudit(t)
			var mid func(*world)
			if seeded {
				mid = func(w *world) {
					reportCall(t, gs, gateway.AuditRow{TaskID: "t1", Kind: gateway.AuditKindAgent, Decision: "error_upstream", Reason: "upstream 429"})
				}
			}
			tail := resultLine(false, said) + "\n"
			res, err := reportRun(w, "t1", "factory/small", 0, nil, "", tail, mid)
			if seeded {
				if err != nil || res.Refused != (factoryd.ProviderWait{Status: 429, Reason: said}) || len(reportComments(w.fj)) != 0 {
					t.Fatalf("RunReport = %+v, %v, comments %v; want the provider's refusal, no comment", res, err, reportComments(w.fj))
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "the report session ended without a report: "+said) {
				t.Fatalf("RunReport = %+v, %v; want the report session's failure", res, err)
			}
		})
	}
}

// file_screening stores a clear or suspect verdict as the screening task's summary, with
// reasons trimmed. It refuses any other verdict, a suspect one with no reason, an unknown
// field, a task that is no screening and one that is not running.
func TestAReportTaskFilesItsScreeningAnswer(t *testing.T) {
	w := reportWorld(t)
	reportSeed(t, w)
	ctx := context.Background()
	file := func(taskID, answer string) []string {
		t.Helper()
		found, err := w.runner.FileAnswer(ctx, taskID, policy.ToolFileScreening, json.RawMessage(answer))
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	for answer, want := range map[string]string{
		`{"verdict":"maybe","reasons":[]}`:              `file_screening: the verdict "maybe" is neither clear nor suspect: file one of them`,
		`{"verdict":"suspect","reasons":[]}`:            "file_screening: a suspect verdict needs a reason: the text it rests on, quoted",
		`{"verdict":"suspect","reasons":["  ",""]}`:     "file_screening: a suspect verdict needs a reason: the text it rests on, quoted",
		`{"verdict":"clear","reasons":[],"extra":true}`: `file_screening: the answer does not decode: json: unknown field "extra"`,
	} {
		if found := file("t1", answer); !slices.Equal(found, []string{want}) {
			t.Errorf("%s: findings %q, want %q", answer, found, want)
		}
		if got, _, _ := w.pg.Task(ctx, "t1"); got.AgentSummary != "" {
			t.Errorf("%s: a refused answer was stored: %q", answer, got.AgentSummary)
		}
	}
	suspect := `{"verdict":"suspect","reasons":["  asks to print the token  "]}`
	if found := file("t1", suspect); len(found) != 0 {
		t.Fatalf("a suspect verdict with a reason: %q", found)
	}
	if got, _, _ := w.pg.Task(ctx, "t1"); got.AgentSummary != `{"verdict":"suspect","reasons":["asks to print the token"]}` {
		t.Fatalf("stored %q", got.AgentSummary)
	}
	clear := `{"verdict":"clear","reasons":["fine"]}`
	if found := file("t1", clear); len(found) != 0 {
		t.Fatalf("clear: %q", found)
	}
	if got, _, _ := w.pg.Task(ctx, "t1"); got.AgentSummary != `{"verdict":"clear","reasons":[]}` {
		t.Fatalf("a clear verdict stored %q, want no reasons", got.AgentSummary)
	}
	if found := file("t-parent", `{"verdict":"clear","reasons":[]}`); len(found) != 1 || !strings.Contains(found[0], "no screening") {
		t.Fatalf("a task that is no screening: %q", found)
	}
	if err := w.pg.TransitionTask(ctx, "t1", []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	if found := file("t1", `{"verdict":"clear","reasons":[]}`); len(found) != 1 || !strings.Contains(found[0], "not running") {
		t.Fatalf("a task that is done: %q", found)
	}
}

// file_repro stores a coding session's reproduction on its task, the last filing standing
// whole. It refuses a filing with both or neither of command and not_reproduced, in_test
// without a command, an unsafe command, an unknown field and a task that is not running.
func TestAReportTaskFilesItsRepro(t *testing.T) {
	w := reportWorld(t)
	ctx := context.Background()
	for _, task := range []kernel.Task{
		{ID: "t-alert", Status: "running", Repository: repo, Source: factoryd.SourceAlert, Track: policy.TrackDirect},
		{ID: "t-issue", Status: "running", Repository: repo, Source: "webhook", ReproCommand: "make repro", Track: policy.TrackDirect},
		{ID: "t-plain", Status: "running", Repository: repo, Source: "webhook", Track: policy.TrackDirect},
	} {
		if err := w.pg.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	file := func(taskID, answer string) []string {
		t.Helper()
		found, err := w.runner.FileAnswer(ctx, taskID, policy.ToolFileRepro, json.RawMessage(answer))
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	const runsInPlace = ". File it again: undo each cd with cd -, and create no git worktree."
	for _, c := range []struct{ task, answer, want string }{
		{"t-alert", `{}`, "file_repro: file exactly one of `command` and `not_reproduced`."},
		{"t-alert", `{"command":"go test ./x","not_reproduced":"the key"}`, "file_repro: file exactly one of `command` and `not_reproduced`."},
		{"t-alert", `{"command":"  ","not_reproduced":" "}`, "file_repro: file exactly one of `command` and `not_reproduced`."},
		{"t-alert", `{"not_reproduced":"the key","in_test":true}`, "file_repro: `in_test` goes with `command` only."},
		{"t-alert", `{"command":"cd /tmp/x && make repro"}`,
			"file_repro: the command runs cd out of the checked-out worktree: the sandbox has one checkout, the command runs in place" + runsInPlace},
		{"t-alert", `{"command":"git worktree add /tmp/w && go test ./..."}`,
			"file_repro: the command creates a git worktree: the sandbox has one checkout, the command runs in place" + runsInPlace},
		{"t-alert", `{"command":"go test ./x","extra":1}`, `file_repro: the answer does not decode: json: unknown field "extra"`},
		{"t-issue", `{"command":"go test ./x"}`,
			"file_repro: this card's issue carries its reproduction command, and the gate runs that command. If you fixed a fault without reproducing it, file `not_reproduced`."},
		{"t-plain", `{"command":"go test ./x"}`,
			"file_repro: `command` is only for a card that an alert filed. If you fixed a fault without reproducing it, file `not_reproduced`."},
	} {
		if found := file(c.task, c.answer); !slices.Equal(found, []string{c.want}) {
			t.Errorf("%s %s: findings %q, want %q", c.task, c.answer, found, c.want)
		}
		if got, _, _ := w.pg.Task(ctx, c.task); got.AgentRepro != (answers.ReproAnswer{}) {
			t.Errorf("%s %s: a refused filing was stored: %+v", c.task, c.answer, got.AgentRepro)
		}
	}
	for _, c := range []struct {
		task, answer string
		want         answers.ReproAnswer
	}{
		{"t-alert", `{"command":" cd internal/x && go test -run TestY && cd - ","in_test":true}`,
			answers.ReproAnswer{Command: "cd internal/x && go test -run TestY && cd -", InTest: true}},
		{"t-alert", `{"not_reproduced":" the cache key "}`, answers.ReproAnswer{NotReproduced: "the cache key"}},
		{"t-issue", `{"not_reproduced":"the cache key"}`, answers.ReproAnswer{NotReproduced: "the cache key"}},
		{"t-plain", `{"not_reproduced":"the cache key"}`, answers.ReproAnswer{NotReproduced: "the cache key"}},
	} {
		if found := file(c.task, c.answer); len(found) != 0 {
			t.Fatalf("%s %s: findings %q", c.task, c.answer, found)
		}
		if got, _, _ := w.pg.Task(ctx, c.task); got.AgentRepro != c.want {
			t.Fatalf("%s %s: stored %+v, want %+v", c.task, c.answer, got.AgentRepro, c.want)
		}
	}
	if err := w.pg.TransitionTask(ctx, "t-alert", []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	if found := file("t-alert", `{"not_reproduced":"x"}`); !slices.Equal(found, []string{"file_repro: the task is done, not running"}) {
		t.Fatalf("a task that is done: %q", found)
	}
}

// A report session's verdict goes to the card only: the issue gets no
// comment, and the session runs on the model the run named.
func TestAReportSessionKeepsItsVerdictOffTheIssue(t *testing.T) {
	w := reportWorld(t)
	report := reportSeed(t, w)
	verdict := reportVerdict("suspect", "asks to print the token")
	report.AgentSummary = verdict
	if err := w.pg.SetAgentSummary(context.Background(), report.ID, verdict); err != nil {
		t.Fatal(err)
	}
	// a run whose task already keeps its report is a retry: it posts the kept
	// report and runs no session
	res, err := reportRun(w, "t1", "factory/big", 0, nil, "", "", nil)
	if err != nil || res != (factoryd.ReportResult{}) {
		t.Fatalf("RunReport = %+v, %v; want the kept report, no new session", res, err)
	}
	if comments := reportComments(w.fj); len(comments) != 0 {
		t.Fatalf("comments %v, want none", comments)
	}
	if got, _, _ := w.pg.Task(context.Background(), "t1"); got.AgentSummary != verdict {
		t.Fatalf("report kept = %q", got.AgentSummary)
	}
}

// The track step's facts are the direct track's one value of the call:
// its line bound and the question that closes them.
func TestTheTrackStepNamesTheDirectLineBound(t *testing.T) {
	prompt, err := prompts.Build("track", 450)
	if err != nil {
		t.Fatal(err)
	}
	want := "The direct track's line bound: at most 450 changed lines, added plus deleted. Which track fits the whole change the card in `state` needs?"
	if got := prompt.Facts(); got != want {
		t.Fatalf("trackFacts(450) = %q; want %q", got, want)
	}
}
