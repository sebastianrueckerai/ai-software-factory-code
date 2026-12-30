package session_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// specAndCriteria stores t-plan's spec and its one criterion and hands
// each step in.
func (w *world) specAndCriteria(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for _, f := range []struct{ tool, args, step string }{
		{policy.ToolPutSpec, `{"outcome":"A link shortener.","rules_off":[],"summary":"Links first."}`, "planner-spec"},
		{policy.ToolPutCriterion, `{"id":"all_green","kind":"invariant","promise":"The tests stay green.","suite":"./..."}`, "planner-criteria"},
	} {
		if res, err := w.runner.FileAnswer(ctx, "t-plan", f.tool, json.RawMessage(f.args)); err != nil || len(res.Findings) > 0 {
			t.Fatalf("%s: %+v, %v", f.tool, res, err)
		}
		if res, err := w.runner.FilePart(ctx, "t-plan", f.step, json.RawMessage(`{}`)); err != nil || len(res.Findings) > 0 {
			t.Fatalf("%s: %+v, %v", f.step, res, err)
		}
	}
}

// cutBound is the fact a planner session that files cards reads in its
// facts line, at the rig's line bound.
const cutBound = "The direct track's line bound: at most 600 changed lines, added plus deleted, tests included, lock files left out. Size each card you file under it. The gate holds a card to it, plus the lines of the tests it opens to the card, and each session reads its own bound in its own facts, so a brief names none."

// putCard stores t-plan's card row, then its brief unless brief is "".
func (w *world) putCard(t *testing.T, row, brief string) {
	t.Helper()
	ctx := context.Background()
	if res, err := w.runner.FileAnswer(ctx, "t-plan", policy.ToolPutCard, json.RawMessage(row)); err != nil || len(res.Findings) > 0 {
		t.Fatalf("put_card: %+v, %v", res, err)
	}
	if brief == "" {
		return
	}
	var key struct{ Key string }
	_ = json.Unmarshal([]byte(row), &key)
	text, _ := json.Marshal(map[string]string{"key": key.Key, "text": brief})
	if res, err := w.runner.FileAnswer(ctx, "t-plan", policy.ToolWriteBrief, text); err != nil || len(res.Findings) > 0 {
		t.Fatalf("write_brief: %+v, %v", res, err)
	}
}

// A cards session's brief carries the draft's index, its rows and what
// the hand-in still lacks, and no JSON of the draft: not after a session
// that stored a card and had its hand-in refused either. It puts no
// criterion, so the spec's summary stays behind plan_read.
func TestTheCardsSessionsBriefCarriesTheDraftsIndex(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-plan", Status: "running", Objective: "Link shortener\n\nBuild a link shortener.", Repository: repo, SHA: "abc123",
		IssueNumber: 5, Author: "visitor", Process: "spec", Track: policy.TrackPlan, RequiredCapabilities: []string{"planner"}, BudgetEUR: 2}); err != nil {
		t.Fatal(err)
	}
	if err := w.s3.Put(ctx, "sessions/t-plan/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	w.specAndCriteria(t)
	w.putCard(t, `{"key":"links-api","rung":"cheap","role":"feature","title":"Links API","why":"So a human can make short links.","summary":"It serves the links. A test makes one.",`+
		`"acceptance":[{"criterion":"all_green","text":"go test ./... passes"}]}`, "Build the links API.")
	if res, err := w.runner.FilePart(ctx, "t-plan", "planner-cards", json.RawMessage(`{}`)); err != nil || len(res.Findings) == 0 {
		t.Fatalf("file_cards: %+v, %v; want the missing integration card refused", res, err)
	}
	ended := reportFinishedLine(true, "no filing") + "\n" + resultLine(true, "no filing") + "\n"
	synctest.Test(t, func(t *testing.T) {
		bubble := make(chan struct{})
		defer close(bubble)
		go w.runPod(t, bubble, "t-plan", []string{ended})
		env := w.actEnv()
		env.SetTestTimeout(24 * time.Hour)
		if _, err := env.ExecuteActivity(plans.ActivityRunPlan, "t-plan", "factory/small", int64(7), []string(nil), time.Duration(0), time.Duration(0),
			[]string(nil), []int64(nil), time.Duration(0), false); err != nil {
			t.Logf("RunPlan: %v", err)
		}
	})
	if len(w.podEnvs) != 1 {
		t.Fatalf("%d pods, want the cards session's", len(w.podEnvs))
	}
	// the cards step's profile names small and the planner class lists
	// it, so the session compacts on it
	if got := w.podEnvs[0]["COMPACTION_MODEL"]; got != "factory/small" {
		t.Fatalf("COMPACTION_MODEL %q, want factory/small", got)
	}
	// the rig's policy holds tracks.direct.line_bound 600
	if facts := w.podEnvs[0]["FACTS"]; !strings.Contains(facts, cutBound) {
		t.Fatalf("the facts lack the line bound %q:\n%s", cutBound, facts)
	}
	brief := w.podEnvs[0]["FINDINGS"]
	for _, want := range []string{"The plan draft.", "Cards: 1", "links-api", "feature", "The filing would refuse:",
		"plan: 0 cards with role integration; the process wants exactly one"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("the brief lacks %q:\n%s", want, brief)
		}
	}
	for _, not := range []string{"```json", "kept as a draft", `"key"`, "The spec's summary"} {
		if strings.Contains(brief, not) {
			t.Fatalf("the brief holds %q:\n%s", not, brief)
		}
	}
}

// A replan session's brief carries its draft's index: the copy of the
// newest revision with the card the last session put, and what the
// hand-in would still refuse, the spec's summary whole, which the
// criteria it puts follow, and neither the last plan's JSON nor the
// draft's.
func TestTheReplanSessionsBriefCarriesTheDraftsIndex(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-plan", Status: "running", Objective: "Link shortener\n\nBuild a link shortener.", Repository: repo, SHA: "abc123",
		IssueNumber: 5, Author: "visitor", Process: "spec", Track: policy.TrackPlan, RequiredCapabilities: []string{"planner"}, BudgetEUR: 2}); err != nil {
		t.Fatal(err)
	}
	if err := w.s3.Put(ctx, "sessions/t-plan/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	w.specAndCriteria(t)
	w.putCard(t, `{"key":"links-api","rung":"cheap","role":"integration","title":"Links API","why":"So a human can make short links.","summary":"It serves the links. A test makes one."}`,
		"Build the links API.")
	if res, err := w.runner.FilePart(ctx, "t-plan", "planner-cards", json.RawMessage(`{}`)); err != nil || res.Revision != 1 {
		t.Fatalf("file_cards: %+v, %v; want revision 1", res, err)
	}
	if err := w.runner.Timeline().Append(ctx, "t-plan", "replan", map[string]any{"origin": kernel.ReplanPerson, "by": "visitor", "comment": "Add a page.", "revision": 1}); err != nil {
		t.Fatal(err)
	}
	// a card of revision 1 that ended: its last review settled its finding
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-old", Track: policy.TrackDirect, Parent: "t-plan", PlanKey: "links-old", PlanRevision: 1, Source: kernel.SourcePlan, Kind: "agent", Status: "closed",
		Objective: "Old links", Repository: repo, SHA: "abc123", IssueNumber: 6}); err != nil {
		t.Fatal(err)
	}
	if err := w.s3.Put(ctx, "sessions/t-old/timeline.jsonl", []byte(`{"step":"model_review","verdict":"concerns","findings":["the port is fixed"]}`+"\n"+
		`{"step":"model_review","verdict":"approve"}`+"\n"+`{"step":"stage_findings","stage":"criteria","round":2,"findings":["c1 failed"]}`+"\n"+
		`{"step":"checkin","reason":"c1 is next"}`+"\n")); err != nil {
		t.Fatal(err)
	}
	// an earlier run of the replan started the draft, and its session put the page's row
	if err := w.runner.StartPlanDraft(ctx, "t-plan"); err != nil {
		t.Fatal(err)
	}
	w.putCard(t, `{"key":"links-ui","rung":"cheap","role":"feature","title":"Links page","why":"So a human sees the links.","summary":"It lists the links. A test renders it.",`+
		`"acceptance":[{"criterion":"all_green","text":"go test ./... passes"}]}`, "")
	if res, err := w.runner.FilePart(ctx, "t-plan", "planner-replan", json.RawMessage(`{"summary":"Links, then their page."}`)); err != nil || len(res.Findings) == 0 {
		t.Fatalf("file_replan: %+v, %v; want the missing brief refused", res, err)
	}
	ended := reportFinishedLine(true, "no filing") + "\n" + resultLine(true, "no filing") + "\n"
	synctest.Test(t, func(t *testing.T) {
		bubble := make(chan struct{})
		defer close(bubble)
		go w.runPod(t, bubble, "t-plan", []string{ended})
		env := w.actEnv()
		env.SetTestTimeout(24 * time.Hour)
		if _, err := env.ExecuteActivity(plans.ActivityRunPlan, "t-plan", "factory/small", int64(7), []string(nil), time.Duration(0), time.Duration(0),
			[]string(nil), []int64(nil), time.Duration(0), false); err != nil {
			t.Logf("RunPlan: %v", err)
		}
	})
	if len(w.podEnvs) != 1 {
		t.Fatalf("%d pods, want the replan session's", len(w.podEnvs))
	}
	// the planner reads the code as main holds it now, not the plan's base
	if main := w.fj.Branch(repo, kernel.MainBranch); main == "" || main == "abc123" || w.podEnvs[0]["REPO_SHA"] != main {
		t.Fatalf("the replan session starts at %q, main's head is %q, the plan's base abc123", w.podEnvs[0]["REPO_SHA"], main)
	}
	// the rig's policy holds tracks.direct.line_bound 600
	if facts := w.podEnvs[0]["FACTS"]; !strings.Contains(facts, cutBound) {
		t.Fatalf("the facts lack the line bound %q:\n%s", cutBound, facts)
	}
	brief := w.podEnvs[0]["FINDINGS"]
	for _, want := range []string{"The plan draft, a copy of revision 1.", "Cards: 2", "links-api", "links-ui", "drafted", "brief missing", "The filing would refuse:", "plan: card links-ui has no brief: write it",
		"The spec's summary:\\nLinks first.\\n"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("the brief lacks %q:\n%s", want, brief)
		}
	}
	for _, not := range []string{"```json", "your last plan", `"key"`} {
		if strings.Contains(brief, not) {
			t.Fatalf("the brief holds %q:\n%s", not, brief)
		}
	}
	const record = "\n\n## The newest review's open findings\n- round 2, approve: no finding is open\n\n" +
		"## The stages' open findings\n- criteria, round 2: c1 failed\n\n## Check-in notes\n- check-in: c1 is next\n"
	if files := briefPush(t, w).Files; len(files) != 1 || files[0].Name != "card-6.md" || !strings.HasSuffix(files[0].Text, record) {
		t.Fatalf("the record's files are %+v, want card-6.md ending in %q", files, record)
	}
}

// A criteria session cut short loses only the call in flight: the next
// session runs the criteria step again, and its brief carries the spec's
// row with its summary whole and the two criteria the cut session stored,
// not their JSON.
func TestACutCriteriaSessionsNextBriefShowsWhatItStored(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-plan", Status: "running", Objective: "Link shortener\n\nBuild a link shortener.", Repository: repo, SHA: "abc123",
		IssueNumber: 5, Author: "visitor", Process: "spec", Track: policy.TrackPlan, RequiredCapabilities: []string{"planner"}, BudgetEUR: 2}); err != nil {
		t.Fatal(err)
	}
	if err := w.s3.Put(ctx, "sessions/t-plan/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	if res, err := w.runner.FileAnswer(ctx, "t-plan", policy.ToolPutSpec, json.RawMessage(`{"outcome":"A link shortener.","rules_off":[],"summary":"Links first."}`)); err != nil || len(res.Findings) > 0 {
		t.Fatalf("put_spec: %+v, %v", res, err)
	}
	if res, err := w.runner.FilePart(ctx, "t-plan", "planner-spec", json.RawMessage(`{}`)); err != nil || len(res.Findings) > 0 {
		t.Fatalf("file_spec: %+v, %v", res, err)
	}
	for _, c := range []string{
		`{"id":"all_green","kind":"invariant","promise":"The tests stay green.","suite":"./..."}`,
		`{"id":"links_kept","kind":"human","promise":"A link is kept.","claim":"a link survives a restart"}`,
	} {
		if res, err := w.runner.FileAnswer(ctx, "t-plan", policy.ToolPutCriterion, json.RawMessage(c)); err != nil || len(res.Findings) > 0 {
			t.Fatalf("put_criterion: %+v, %v", res, err)
		}
	}
	ended := reportFinishedLine(true, "no filing") + "\n" + resultLine(true, "no filing") + "\n"
	synctest.Test(t, func(t *testing.T) {
		bubble := make(chan struct{})
		defer close(bubble)
		go w.runPod(t, bubble, "t-plan", []string{ended})
		env := w.actEnv()
		env.SetTestTimeout(24 * time.Hour)
		if _, err := env.ExecuteActivity(plans.ActivityRunPlan, "t-plan", "factory/small", int64(7), []string(nil), time.Duration(0), time.Duration(0),
			[]string(nil), []int64(nil), time.Duration(0), false); err != nil {
			t.Logf("RunPlan: %v", err)
		}
	})
	if len(w.podEnvs) != 1 || w.podEnvs[0]["STEP"] != "planner-criteria" {
		t.Fatalf("%d pods, want the criteria session's", len(w.podEnvs))
	}
	if facts := w.podEnvs[0]["FACTS"]; strings.Contains(facts, "line bound") {
		t.Fatalf("the criteria session files no card, but its facts state a line bound:\n%s", facts)
	}
	brief := w.podEnvs[0]["FINDINGS"]
	for _, want := range []string{"Spec: outcome set (17 characters), glossary 0, deploy no, rules off none, summary 12 characters. plan_read spec shows it whole.",
		"Criteria: 2", "all_green", "links_kept", "1 finding", "The filing would refuse:", "plan: criterion links_kept: kind human names its claim and the evidence the approver sees",
		"The spec's summary:\\nLinks first.\\n"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("the brief lacks %q:\n%s", want, brief)
		}
	}
	for _, not := range []string{"```json", "Cards:", `"id"`} {
		if strings.Contains(brief, not) {
			t.Fatalf("the brief holds %q:\n%s", not, brief)
		}
	}
}

// A planner step's session runs on past a put and a list, and its passed hand-in ends it: factoryd
// posts the worker's /end with the filing's line, a step before the last as well.
func TestAPlannerSessionEndsAtItsHandInAndNotAtAPut(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-plan", Status: "running", Objective: "Link shortener\n\nBuild a link shortener.", Repository: repo, SHA: "abc123",
		IssueNumber: 5, Author: "visitor", Process: "spec", Track: policy.TrackPlan, RequiredCapabilities: []string{"planner"}, BudgetEUR: 2}); err != nil {
		t.Fatal(err)
	}
	if err := w.s3.Put(ctx, "sessions/t-plan/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	ends := func() []string {
		var out []string
		for _, p := range w.worker.Posts() {
			if strings.HasPrefix(p, "POST /end") {
				out = append(out, p)
			}
		}
		return out
	}
	synctest.Test(t, func(t *testing.T) {
		bubble := make(chan struct{})
		defer close(bubble)
		done := make(chan struct{})
		go w.runPod(t, bubble, "t-plan", []string{""})
		go func() {
			defer close(done)
			env := w.actEnv()
			env.SetTestTimeout(24 * time.Hour)
			if _, err := env.ExecuteActivity(plans.ActivityRunPlan, "t-plan", "factory/small", int64(7), []string(nil), time.Duration(0), time.Duration(0),
				[]string(nil), []int64(nil), time.Duration(0), false); err != nil {
				t.Logf("RunPlan: %v", err)
			}
		}()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			err := w.runner.EscalateSession(ctx, "t-plan", cases.AgentAsk{Kind: cases.AskTool, Tool: "ffmpeg", Need: "cut"})
			if errors.Is(err, factoryd.ErrNoImageWait) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no live session: %v", err)
			}
		}
		for _, f := range []struct{ tool, args string }{
			{policy.ToolPutSpec, `{"outcome":"A link shortener.","rules_off":[],"summary":"Links first."}`},
			{policy.ToolPlanList, `{}`},
		} {
			if res, err := w.runner.FileAnswer(ctx, "t-plan", f.tool, json.RawMessage(f.args)); err != nil || len(res.Findings) > 0 {
				t.Fatalf("%s: %+v, %v", f.tool, res, err)
			}
			if got := ends(); len(got) != 0 {
				t.Fatalf("after %s the worker got %q, want no end", f.tool, got)
			}
		}
		if res, err := w.runner.FileAnswer(ctx, "t-plan", policy.ToolFileSpec, json.RawMessage(`{}`)); err != nil || len(res.Findings) > 0 {
			t.Fatalf("file_spec: %+v, %v", res, err)
		}
		if got := ends(); !slices.Equal(got, []string{"POST /end file_spec stored"}) {
			t.Fatalf("after file_spec the worker got %q, want the end with the filing's line", got)
		}
		w.moreLog("t-plan", reportFinishedLine(true, "file_spec stored")+"\n"+resultLine(true, "file_spec stored")+"\n")
		<-done
	})
}
