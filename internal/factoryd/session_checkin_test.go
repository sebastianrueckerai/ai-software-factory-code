package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// dropWhy is the why of a drop as the tests' answers carry it.
const dropWhy = `"why":"The line at main already declares the function."`

// A drop's evidence is one kind, whole, and a drop and a remark carry their why. Each broken shape is
// refused naming the finding and the field, and a confirm keeps neither evidence nor why.
func TestParseCheckinAnswerChecksTheEvidenceShape(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: "a", Source: "review"}, {Text: "TasksByPR is undefined", Source: "review"}}}
	answer := func(f2 string) string {
		return `{"findings":[{"id":"f1","verdict":"confirmed"},{"id":"f2","` + f2 + `}],"decision":"handover","handover":"n"}`
	}
	const lineAtMain = `"evidence":{"kind":"line","path":"internal/factoryd/store.go","line":672,"ref":"main"}`
	for name, c := range map[string]struct{ verdict, fields, refusal string }{
		"a line at main":                     {CheckDropped, "," + lineAtMain + "," + dropWhy, ""},
		"a confirm without":                  {CheckConfirmed, ``, ""},
		"a confirm with evidence and a why":  {CheckConfirmed, `,"evidence":{"kind":"record","record":3},"why":"Kept."`, ""},
		"a drop without its evidence":        {CheckDropped, `,` + dropWhy, "finding f2: a dropped verdict needs its `evidence`. " + evidenceKindsText},
		"a drop without its why":             {CheckDropped, `,` + lineAtMain, "finding f2: a dropped verdict needs its `why`: one sentence that says how the evidence takes the finding out of the way."},
		"a two-sentence why":                 {CheckDropped, `,"evidence":{"kind":"record","record":3},"why":"One. Two."`, "finding f2: a dropped verdict needs its `why`: one sentence that says how the evidence takes the finding out of the way."},
		"no kind":                            {CheckDropped, `,"evidence":{"path":"x.go","line":1,"ref":"head"},` + dropWhy, "finding f2: `evidence` names the kind \"\". " + evidenceKindsText},
		"an unknown kind":                    {CheckDropped, `,"evidence":{"kind":"command","command":"go test ./..."},` + dropWhy, "finding f2: `evidence` names the kind \"command\". " + evidenceKindsText},
		"a field of another kind":            {CheckDropped, `,"evidence":{"kind":"line","path":"x.go","line":1,"ref":"head","record":3},` + dropWhy, "finding f2: `evidence` of the kind line names `record`, which the kind does not read. " + evidenceKindsText},
		"a line with no path":                {CheckDropped, `,"evidence":{"kind":"line","line":3,"ref":"head"},` + dropWhy, "finding f2: `evidence` names no `path`. " + evidenceKindsText},
		"line 0":                             {CheckDropped, `,"evidence":{"kind":"line","path":"x.go","ref":"head"},` + dropWhy, "finding f2: `evidence` names `line` 0. A line number starts at 1. " + evidenceKindsText},
		"a commit as the ref":                {CheckDropped, `,"evidence":{"kind":"line","path":"x.go","line":3,"ref":"f92f5b6"},` + dropWhy, "finding f2: `evidence` names `ref` \"f92f5b6\". The ref is head or main. " + evidenceKindsText},
		"a path outside the repository":      {CheckDropped, `,"evidence":{"kind":"absent","path":"../x.go","ref":"head"},` + dropWhy, "finding f2: `evidence` names the `path` \"../x.go\", which is no path inside the repository. " + evidenceKindsText},
		"a text absent with no text":         {CheckDropped, `,"evidence":{"kind":"text_absent","ref":"head"},` + dropWhy, "finding f2: `evidence` names no `text`. " + evidenceKindsText},
		"record 0":                           {CheckDropped, `,"evidence":{"kind":"record","record":0},` + dropWhy, "finding f2: `evidence` names `record` 0. A line of the record starts at 1. " + evidenceKindsText},
		"a remark without its why":           {CheckRemark, ``, "finding f2: a remark needs its `why`: one sentence of note on the finding."},
		"a remark with evidence":             {CheckRemark, `,"evidence":{"kind":"record","record":3},"why":"A style preference, not a defect."`, "finding f2: a remark is a note on a finding that still stands: it carries its `why` and no `evidence`."},
		"an evidence that is not one object": {CheckDropped, `,"evidence":"x.go:3 at head",` + dropWhy, "finding f2: `evidence` is not one object with its `kind`: \"x.go:3 at head\". " + evidenceKindsText},
	} {
		t.Run(name, func(t *testing.T) {
			a, err := parseCheckinAnswer(answer(`verdict":"`+c.verdict+`"`+c.fields), ask)
			if got := fmt.Sprint(err); c.refusal == "" && err != nil || c.refusal != "" && got != c.refusal {
				t.Fatalf("refusal = %v, want %q", err, c.refusal)
			}
			if c.refusal != "" {
				return
			}
			got := a.Findings[1]
			switch c.verdict {
			case CheckConfirmed:
				if !got.Evidence.zero() || got.Why != "" {
					t.Fatalf("a confirm kept evidence %+v or why %q", got.Evidence, got.Why)
				}
			case CheckRemark:
				if got.Why != "A style preference, not a defect." {
					t.Fatalf("a remark's why = %q", got.Why)
				}
			default:
				if got.Evidence.Kind != EvidenceLine && got.Evidence.Kind != EvidenceRecord || got.Why != "The line at main already declares the function." {
					t.Fatalf("a drop kept evidence %+v and why %q", got.Evidence, got.Why)
				}
			}
		})
	}
}

// Code reads a drop's evidence at the call, whatever its kind, and the verdict keeps what it read with
// its why. Evidence code cannot read refuses the answer. Only a drop's evidence is read, not a confirm's.
func TestCheckinReadsTheCitedEvidenceAtTheCall(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInGate, ParentSession: "s-1", Findings: []CheckFinding{{Text: "TasksByPR is undefined", Source: "review"}}}
	wrong := `{"findings":[{"id":"f1","verdict":"dropped","evidence":{"kind":"line","path":"internal/factoryd/store.go","line":9999,"ref":"main"},` + dropWhy + `}],"decision":"reverify"}`
	right := `{"findings":[{"id":"f1","verdict":"dropped","evidence":{"kind":"line","path":"internal/factoryd/store.go","line":672,"ref":"main"},` + dropWhy + `}],"decision":"reverify"}`
	line := "internal/factoryd/store.go:672 at main 5aea164: func (s *PGStore) TasksByPR(ctx context.Context) {"
	tools := evidenceTools{"evidence_line line:672 path:internal/factoryd/store.go ref:main": line}
	chat := &scriptedChat{answers: []CheckinResponse{{Text: wrong}, {Text: right}}}
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, tools, 12, 1.5, 1, 2000, time.Hour)
	if out.Decision != ActReverify || chat.calls != 2 {
		t.Fatalf("outcome %q after %d calls, want the reverify read after one repair", out.Decision, chat.calls)
	}
	if got := out.Verdicts["TasksByPR is undefined"]; got.State != CheckDropped || got.Evidence != line || got.Why != "The line at main already declares the function." {
		t.Fatalf("verdict = %+v, want the drop on the line the clone holds, with its why", got)
	}
	want := "finding f1: `evidence` cites no line that the ref holds (internal/factoryd/store.go has 700 lines at main 5aea164, not 9999). Cite evidence that a tool showed you. " + evidenceKindsText
	if !strings.Contains(chat.gots[1].Input, want) {
		t.Fatalf("the repair round lacks %q:\n%s", want, chat.gots[1].Input)
	}
	if strings.Contains(chat.gots[1].Input, "answer `confirmed`") {
		t.Fatalf("the repair round steers the model to confirm a finding whose evidence was refused:\n%s", chat.gots[1].Input)
	}

	// a record citation: code reads the line by its number and keeps its command, exit and output tail
	record := strings.Join([]string{`{"kind":"model_call"}`, `{"kind":"command","detail":{"command":"go build ./...","exit":1,"output":"FAIL"}}`}, "\n")
	ran := `{"findings":[{"id":"f1","verdict":"dropped","evidence":{"kind":"record","record":2},` + dropWhy + `}],"decision":"reverify"}`
	tools = evidenceTools{"evidence_record record:2": "record 2: $ go build ./...\n(exit 1)\nFAIL"}
	out = assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, []byte(record), &scriptedChat{answers: []CheckinResponse{{Text: ran}}}, tools, 12, 1.5, 1, 2000, time.Hour)
	if got := out.Verdicts["TasksByPR is undefined"]; got.Evidence != "record 2: $ go build ./...\n(exit 1)\nFAIL" {
		t.Fatalf("verdict = %+v, want the record line code read", got)
	}

	// a confirm's evidence is not read: the tools would refuse it
	confirmed := `{"findings":[{"id":"f1","verdict":"confirmed","evidence":{"kind":"line","path":"gone.go","line":1,"ref":"head"}}],"decision":"handover","handover":"n"}`
	out = assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, &scriptedChat{answers: []CheckinResponse{{Text: confirmed}}}, evidenceTools{}, 12, 1.5, 1, 2000, time.Hour)
	if out.Decision != CheckHandover || out.Verdicts["TasksByPR is undefined"].State != CheckConfirmed {
		t.Fatalf("outcome %+v, want the confirm read without its evidence", out)
	}
}

// evidenceTools answers the reads of a verdict's evidence from its texts,
// each by its tool and what it cites, and refuses the rest as a 700-line
// file does.
type evidenceTools map[string]string

func (l evidenceTools) Tool(_ context.Context, name string, args map[string]any) (string, bool, error) {
	keys := slices.Sorted(maps.Keys(args))
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + ":" + fmt.Sprint(args[k])
	}
	key := name + " " + strings.Join(parts, " ")
	if out, ok := l[key]; ok {
		return out, false, nil
	}
	if name == evidenceLineTool {
		return "", false, fmt.Errorf("%s has 700 lines at %s 5aea164, not %s", args["path"], args["ref"], args["line"])
	}
	return "", false, errors.New("no evidence reads so")
}

// A record line a verdict cites is kept as the record shows it. A command keeps its exit and the tail
// of its output, with the exit not recorded when the record holds none, and any other line keeps its text.
func TestRecordEvidenceKeepsTheCommandWithItsExitAndOutput(t *testing.T) {
	got := recordEvidence(4, `{"time":"2026-12-03T10:02:00Z","kind":"command","detail":{"command":"go test ./internal/factoryd/","exit":0,"output":"ok  \tfactoryd\t3.1s\n"}}`)
	if want := "record 4: $ go test ./internal/factoryd/\n(exit 0)\nok  \tfactoryd\t3.1s"; got != want {
		t.Fatalf("recordEvidence = %q, want %q", got, want)
	}
	if got := recordEvidence(5, `{"kind":"command","detail":{"command":"go vet ./...","output":"..."}}`); got != "record 5: $ go vet ./...\n(exit not recorded)\n..." {
		t.Fatalf("a command without an exit = %q, want the exit not recorded", got)
	}
	if got := recordEvidence(6, `{"kind":"tool_call","detail":{"tool":"read"}}`); got != `record 6: {"kind":"tool_call","detail":{"tool":"read"}}` {
		t.Fatalf("a tool call's line = %q, want it as the record shows it", got)
	}
	record := []byte("one\ntwo\n")
	if got := recordLines(record); len(got) != 2 || got[0] != "1 one" || got[1] != "2 two" {
		t.Fatalf("recordLines = %q, want each line by its number", got)
	}
	if _, err := recordLine(record, 3); err == nil || err.Error() != "the session's record holds 2 lines, not 3" {
		t.Fatalf("a line past the record = %v, want it refused", err)
	}
}

func TestVerdictGuards(t *testing.T) {
	goodDrop := "internal/factoryd/store.go:672 at main: func (s *PGStore) TasksByPR"
	for _, c := range []struct {
		name     string
		findings []CheckFinding
		verdicts map[string]CheckVerdict
		sessions int
		human    string
		ok       bool
		want     map[string]CheckVerdict
	}{
		{
			name:     "a finding dropped again after a drop goes to the human",
			findings: []CheckFinding{{Text: "the handler leaks", PriorDropped: 1}},
			verdicts: map[string]CheckVerdict{"the handler leaks": {State: CheckDropped, Evidence: goodDrop}},
			sessions: 1,
			human:    "re-raised after a drop",
			want:     map[string]CheckVerdict{"the handler leaks": {State: CheckDropped, Evidence: goodDrop}},
		},
		{
			name:     "a finding confirmed as often as the sessions grant goes to the human",
			findings: []CheckFinding{{Text: "no test covers the handler", PriorConfirmed: 1}},
			verdicts: map[string]CheckVerdict{"no test covers the handler": {State: CheckConfirmed, Evidence: goodDrop}},
			sessions: 1,
			human:    "confirmed 1 times",
			want:     map[string]CheckVerdict{"no test covers the handler": {State: CheckConfirmed, Evidence: goodDrop}},
		},
		{
			name:     "a remark upgrades nothing",
			findings: []CheckFinding{{Text: "the merge rule reads oddly", PriorConfirmed: 3, PriorDropped: 2}},
			verdicts: map[string]CheckVerdict{"the merge rule reads oddly": {State: CheckRemark}},
			sessions: 1,
			ok:       true,
			want:     map[string]CheckVerdict{"the merge rule reads oddly": {State: CheckRemark}},
		},
		{
			name: "a clean set stands as answered",
			findings: []CheckFinding{
				{Text: "TasksByPR is undefined", PriorConfirmed: 1},
				{Text: "the handler leaks"},
			},
			verdicts: map[string]CheckVerdict{
				"TasksByPR is undefined": {State: CheckConfirmed, Evidence: goodDrop},
				"the handler leaks":      {State: CheckDropped, Evidence: goodDrop},
			},
			sessions: 3,
			ok:       true,
			want: map[string]CheckVerdict{
				"TasksByPR is undefined": {State: CheckConfirmed, Evidence: goodDrop},
				"the handler leaks":      {State: CheckDropped, Evidence: goodDrop},
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			human, ok := applyVerdictGuards(c.findings, c.verdicts, c.sessions)
			if human != c.human || ok != c.ok {
				t.Fatalf("applyVerdictGuards = (%q, %v), want (%q, %v)", human, ok, c.human, c.ok)
			}
			if !maps.Equal(c.verdicts, c.want) {
				t.Errorf("verdicts = %v, want %v", c.verdicts, c.want)
			}
		})
	}
}

func TestCutHandover(t *testing.T) {
	note := strings.Repeat("ü", 1000) + strings.Repeat("n", 2000) // 3,000 runes, 4,000 bytes
	got := cutHandover(note, 2000)
	if want := strings.Repeat("ü", 1000) + strings.Repeat("n", 1000); got != want {
		t.Fatalf("cut handover is not the note's first 2,000 runes")
	}
	if n := utf8.RuneCountInString(got); n != 2000 {
		t.Errorf("cut handover holds %d runes, want 2000", n)
	}
	if !utf8.ValidString(got) {
		t.Error("cut handover cuts mid-UTF-8")
	}
	if got := cutHandover("stamp the test rows, do not drop the check", 2000); got != "stamp the test rows, do not drop the check" {
		t.Errorf("a note under the cap = %q, want it unchanged", got)
	}
}

func TestCheckinStatement(t *testing.T) {
	ask := &CheckInAsk{
		Moment:        CheckInGate,
		ParentSession: "s-parent-9",
		Findings: []CheckFinding{
			{Text: "TasksByPR is undefined", Source: "review"},
			{Text: "no test covers the handler", Source: "review", PriorConfirmed: 1},
		},
		Review: &Review{Verdict: "concerns", Summary: "the handler grows a second cache layer without a test"},
		Gates: &GateResults{
			Policy:       PolicyGate{Class: policy.ClassNormal, Outcome: policy.OutcomeAuto, MergeRule: policy.MergeAuto},
			Reproduction: ReproResult{Ran: true, Command: "go test ./...", Exit: 0},
			ChecksPassed: true,
		},
	}
	tail := strings.Repeat("t", 100)
	s := checkinStatement(ask, []byte(tail), 7, 1.5, 2000)
	for _, want := range []string{
		"The field `handover` holds at most 2000 characters.",
		"reverify: every finding drops and the head is verified again.",
		"f1: TasksByPR is undefined (from review)",
		"f2: no test covers the handler (from review)",
		"confirmed once before",
		"the handler grows a second cache layer without a test",
		"concerns",
		"risk class normal is auto",
		`reproduction "go test ./..." exited 0`,
		"checks green",
		"/workspace/.factory/sessions/s-parent-9.jsonl",
		"<<<SESSION-TAIL>>>\n" + tail + "\nSESSION-TAIL>>>",
		"calls left 7, 1.50 EUR left in the project's judgment budget this month",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("statement lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "<parent>") {
		t.Errorf("statement names the placeholder, not the concrete record:\n%s", s)
	}
	order := []string{
		"The field `handover` holds at most 2000 characters.",
		"TasksByPR is undefined",
		"the handler grows a second cache layer without a test",
		"risk class normal is auto",
		"<<<SESSION-TAIL>>>",
		"calls left 7, 1.50 EUR left",
	}
	for i := 1; i < len(order); i++ {
		earlier, later := strings.Index(s, order[i-1]), strings.Index(s, order[i])
		if earlier < 0 || later < 0 || earlier >= later {
			t.Errorf("section %q (%d) does not come before %q (%d)", order[i-1], earlier, order[i], later)
		}
	}

	t.Run("a finding dropped before keeps its history line", func(t *testing.T) {
		ask := &CheckInAsk{
			Moment: CheckInGate,
			Findings: []CheckFinding{
				{Text: "the handler leaks", Source: "review", PriorDropped: 1},
				{Text: "no test covers the handler", Source: "review", PriorConfirmed: 2},
			},
		}
		s := checkinStatement(ask, nil, 7, 1.5, 2000)
		for _, want := range []string{"dropped before: keep it dropped only against new evidence", "confirmed 2 times before"} {
			if !strings.Contains(s, want) {
				t.Errorf("statement lacks %q:\n%s", want, s)
			}
		}
	})

	t.Run("no parent record", func(t *testing.T) {
		s := checkinStatement(ask, nil, 7, 1.5, 2000)
		if strings.Contains(s, "<<<SESSION-TAIL>>>") {
			t.Error("statement holds the tail markers with no tail")
		}
		if !strings.Contains(s, "record is absent") {
			t.Errorf("statement does not say the record is absent:\n%s", s)
		}
	})
}

// The opening statement carries the deterministic cost and state block
// beside the pace line: the task's settled figures, its model calls and
// tokens, and its status, assembled by factoryd from its store.
func TestCheckinStatementCarriesTheCostState(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInGate, ParentSession: "s-parent-9",
		Pace: &Pace{Lines: 10, BoundLines: 300, SpentEUR: 1.2, BudgetEUR: 4, SpentMinutes: 12, LeftMinutes: 30, Attempt: 1, Sessions: 2},
		CostState: &CostState{BudgetEUR: 4, SpentEUR: 1.2, RemainingEUR: 2.8, Calls: 5,
			PromptTokens: 2000, CachedTokens: 400, OutputTokens: 800, State: "running"}}
	s := checkinStatement(ask, nil, 7, 1.5, 2000)
	want := `Cost and state: {"budget_eur":4,"spent_eur":1.2,"remaining_eur":2.8,"calls":5,"prompt_tokens":2000,"cached_tokens":400,"output_tokens":800,"state":"running"}`
	if !strings.Contains(s, want) {
		t.Fatalf("statement lacks the cost and state block:\n%s", s)
	}
	if strings.Count(s, `"prompt_tokens":2000`) != 1 {
		t.Errorf("the block renders %d times, want once:\n%s", strings.Count(s, `"prompt_tokens":2000`), s)
	}
	// beside the pace line, before the record's tail
	pace, cost, tail := strings.Index(s, "Pace of the card:"), strings.Index(s, "Cost and state:"), strings.Index(s, "record is absent")
	if pace < 0 || cost < 0 || !(pace < cost && cost < tail) {
		t.Errorf("the block does not ride beside the pace: pace %d, cost %d, tail %d", pace, cost, tail)
	}

	t.Run("no block without figures", func(t *testing.T) {
		if s := checkinStatement(&CheckInAsk{Moment: CheckInGate}, nil, 7, 1.5, 2000); strings.Contains(s, "Cost and state:") {
			t.Errorf("statement carries the block with no figures:\n%s", s)
		}
	})
}

// scriptedChat answers a check-in's conversations in order. Fails makes
// the first calls error before the answers apply; delay holds each call,
// honouring the caller's context, so a session's deadline cuts it; onCall
// runs at each call's start.
type scriptedChat struct {
	answers []CheckinResponse
	calls   int
	got     CheckinRequest
	gots    []CheckinRequest
	aliases []string
	fails   int
	delay   time.Duration
	onCall  func()
}

func (c *scriptedChat) Call(ctx context.Context, _, alias string, in CheckinRequest) (CheckinResponse, error) {
	c.got = in
	c.gots = append(c.gots, in)
	c.aliases = append(c.aliases, alias)
	c.calls++
	if c.onCall != nil {
		c.onCall()
	}
	if c.delay > 0 {
		select {
		case <-time.After(c.delay):
		case <-ctx.Done():
			return CheckinResponse{}, ctx.Err()
		}
	}
	if n := c.calls - c.fails; n < 1 || n > len(c.answers) {
		return CheckinResponse{}, errors.New("provider refused")
	}
	return c.answers[c.calls-c.fails-1], nil
}

type scriptedTools struct{ out map[string]string }

// A conversation whose answer call the time cap cuts stops as at the call cap. The evidence call is cut
// where the answer's reserve begins, and the human ask carries the time stop.
func TestCheckinTimeCapIsTheFailedCheckinsStop(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInGate, ParentSession: "s-parent-9"}
	chat := &scriptedChat{delay: time.Second, answers: []CheckinResponse{{ToolName: "grep", ToolArgs: map[string]any{"pattern": "x"}}}}
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 12, 1.5, 1, 2000, 400*time.Millisecond)
	const reason = "check-in time cap reached after 400ms"
	if out.Decision != RungHandUp || out.ReasonKind != CheckTimeCap || out.Reason != reason {
		t.Fatalf("decision = %q, kind %q, reason %q; want the time cap's stop under its own kind", out.Decision, out.ReasonKind, out.Reason)
	}
	if chat.calls != 2 || out.Record.Reason != reason || len(out.Record.Calls) != 2 {
		t.Fatalf("calls = %d, record %+v; want the evidence call the reserve cut and the answer call the cap cut", chat.calls, out.Record)
	}
	if tools, choice := chat.gots[1].Tools, chat.gots[1].ToolChoice; len(tools) != 1 || tools[0].Name != CheckinAnswerTool || choice == nil {
		t.Fatalf("the answer call posts tools %+v with choice %+v, want only the answer tool forced", tools, choice)
	}
}

// toolsUntilLast plays a model that asks for an evidence tool on every
// call that offers them and answers once a call forces the answer tool,
// each call taking delay unless its context ends first.
type toolsUntilLast struct {
	delay time.Duration
	reqs  []CheckinRequest
}

func (c *toolsUntilLast) Call(ctx context.Context, _, _ string, in CheckinRequest) (CheckinResponse, error) {
	c.reqs = append(c.reqs, in)
	select {
	case <-time.After(c.delay):
	case <-ctx.Done():
		return CheckinResponse{}, ctx.Err()
	}
	if in.ToolChoice != nil {
		return CheckinResponse{ToolName: CheckinAnswerTool, ToolArgs: map[string]any{"decision": "handover", "handover": "go on"}}, nil
	}
	return CheckinResponse{ToolName: "grep", ToolArgs: map[string]any{"pattern": "x"}}, nil
}

// A model that would read until its calls run out still answers within the time cap. The answer is due
// before the cap, so no evidence call is started only to be cut, and the last call is the forced answer call.
func TestCheckinTimeCapLeavesTheAnswerCall(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInGate, ParentSession: "s-parent-9"}
	chat := &toolsUntilLast{delay: 180 * time.Millisecond}
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 20, 1.5, 1, 2000, 1400*time.Millisecond)
	if out.Decision != CheckHandover || out.Handover != "go on" {
		t.Fatalf("outcome = %+v, want the answer's handover", out)
	}
	last := chat.reqs[len(chat.reqs)-1]
	if len(last.Tools) != 1 || last.Tools[0].Name != CheckinAnswerTool || last.ToolChoice == nil || !strings.Contains(last.Input, "This is your last call") {
		t.Fatalf("the last call posts tools %+v with choice %+v, want only the answer tool forced after the ask for the answer", last.Tools, last.ToolChoice)
	}
	if n := len(chat.reqs); n != 4 {
		t.Fatalf("%d calls, want 3 evidence calls and the answer", n)
	}
	if !strings.Contains(chat.reqs[0].Input, ", your answer due within ") {
		t.Fatalf("the statement does not name when the answer is due:\n%s", chat.reqs[0].Input)
	}
}

// The answer's reserve is twice the longest call so far, at least the
// policy's per-call time, at most half the cap.
func TestCheckinAnswerDue(t *testing.T) {
	for name, tc := range map[string]struct {
		cap, longest, want time.Duration
	}{
		"no call yet":         {10 * time.Minute, 0, 510 * time.Second},
		"short calls":         {10 * time.Minute, 30 * time.Second, 510 * time.Second},
		"slow calls":          {10 * time.Minute, 95 * time.Second, 410 * time.Second},
		"calls past half cap": {10 * time.Minute, 200 * time.Second, 300 * time.Second},
	} {
		if got := checkinAnswerDue(tc.cap, tc.longest); got != tc.want {
			t.Errorf("%s: checkinAnswerDue(%s, %s) = %s, want %s", name, tc.cap, tc.longest, got, tc.want)
		}
	}
}

func (t scriptedTools) Tool(_ context.Context, name string, _ map[string]any) (string, bool, error) {
	o, _ := t.out[name]
	return o, false, nil
}

func TestCheckinRunnerDropsWithEvidence(t *testing.T) {
	goodDrop := `{"kind":"line","path":"internal/factoryd/store.go","line":672,"ref":"main"},` + dropWhy
	cited := "internal/factoryd/store.go:672 at main 5aea164: func (s *PGStore) TasksByPR {"
	grepOut := "internal/factoryd/store.go:672:func (s *PGStore) TasksByPR {"
	ask := &CheckInAsk{Moment: CheckInGate, ParentSession: "s-parent-9",
		Findings: []CheckFinding{{Text: "TasksByPR is undefined", Source: "review"}}}
	chat := &scriptedChat{answers: []CheckinResponse{
		{ToolName: "grep", ToolArgs: map[string]any{"pattern": "TasksByPR"}, UsageEUR: 0.25},
		{Text: `{"findings":[{"text":"TasksByPR is undefined","verdict":"dropped","evidence":` + goodDrop + `}],"decision":"handover","handover":"the finding is false; build and test as usual"}`, UsageEUR: 0.5},
	}}
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, []byte("the tail"), chat,
		scriptedTools{out: map[string]string{"grep": grepOut, evidenceLineTool: cited}}, 12, 1.5, 1, 2000, time.Hour)
	if out.Decision != CheckHandover {
		t.Fatalf("decision = %q, want handover", out.Decision)
	}
	v, ok := out.Verdicts["TasksByPR is undefined"]
	if !ok || v.State != CheckDropped || v.Evidence != cited {
		t.Fatalf("verdict = %+v, want dropped with its evidence kept", v)
	}
	if out.Handover != "the finding is false; build and test as usual" {
		t.Fatalf("handover = %q", out.Handover)
	}
	rec := out.Record
	if rec == nil {
		t.Fatal("the conversation left no record")
	}
	if rec.Model != "checkin" || rec.ParentSession != "s-parent-9" || rec.Moment != CheckInGate {
		t.Fatalf("record head = %q %q %q", rec.Model, rec.ParentSession, rec.Moment)
	}
	if rec.StatementBytes == 0 || rec.TailBytes != len("the tail") {
		t.Errorf("statement bytes %d tail bytes %d, want a statement and the tail's size", rec.StatementBytes, rec.TailBytes)
	}
	if len(rec.Calls) != 3 {
		t.Fatalf("record holds %d calls, want the two model calls and the tool's execution", len(rec.Calls))
	}
	for i, c := range rec.Calls {
		if c.Duration <= 0 {
			t.Errorf("call %d (%s) has no duration", i, c.Name)
		}
	}
	if rec.Calls[0].Name != "checkin" || rec.Calls[2].Name != "checkin" {
		t.Fatalf("the model calls are not recorded under the alias: %+v", rec.Calls)
	}
	tc := rec.Calls[1]
	if tc.Name != "grep" || tc.ResultBytes != len(grepOut) || tc.Args == "" {
		t.Fatalf("tool call = %+v, want grep with its args and result size", tc)
	}
	if rec.ToolCalls != 1 || rec.CostEUR != 0.75 {
		t.Errorf("tool calls %d cost %v, want 1 and 0.75", rec.ToolCalls, rec.CostEUR)
	}
	if rec.Decision != CheckHandover || rec.Duration <= 0 {
		t.Errorf("record decision %q duration %v, want handover and a duration", rec.Decision, rec.Duration)
	}
	if !strings.Contains(chat.got.Input, grepOut) {
		t.Error("the tool's output never reached the conversation")
	}

	t.Run("the handover is cut at the cap", func(t *testing.T) {
		chat := &scriptedChat{answers: []CheckinResponse{{Text: `{"findings":[{"text":"TasksByPR is undefined","verdict":"dropped","evidence":` + goodDrop + `}],"decision":"handover","handover":"` + strings.Repeat("k", 2500) + `"}`}}}
		out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
		if n := utf8.RuneCountInString(out.Handover); n != 2000 {
			t.Fatalf("handover holds %d runes, want the cap's 2000 runes", n)
		}
	})
}

func TestCheckinRunnerGuardsUpgradeToHuman(t *testing.T) {
	goodDrop := `{"kind":"line","path":"internal/factoryd/store.go","line":672,"ref":"main"},` + dropWhy
	for _, c := range []struct {
		name    string
		finding CheckFinding
		answer  string
		reason  string
	}{
		{
			name:    "confirmed as often as the sessions grant",
			finding: CheckFinding{Text: "no test covers the handler", PriorConfirmed: 1},
			answer:  `{"findings":[{"text":"no test covers the handler","verdict":"confirmed"}],"decision":"handover","handover":"fix it"}`,
			reason:  "confirmed 1 times",
		},
		{
			name:    "dropped again after a drop",
			finding: CheckFinding{Text: "the handler leaks", PriorDropped: 1},
			answer:  `{"findings":[{"text":"the handler leaks","verdict":"dropped","evidence":` + goodDrop + `}],"decision":"handover","handover":"still false"}`,
			reason:  "re-raised after a drop",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			ask := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{c.finding}}
			out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil,
				&scriptedChat{answers: []CheckinResponse{{Text: c.answer}}}, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
			if out.Decision != RungHandUp {
				t.Fatalf("decision = %q, want human", out.Decision)
			}
			if out.ReasonKind != "" || out.Reason != c.reason {
				t.Fatalf("reason = (%q, %q), want (%q, %q)", out.ReasonKind, out.Reason, "", c.reason)
			}
		})
	}
}

func TestCheckinRunnerRefusedCallsEndTheConversation(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: "TasksByPR is undefined", Source: "review"}}}
	chat := &scriptedChat{} // the provider refuses every call
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
	if out.Decision != CheckHandover || out.Handover != "" || len(out.Verdicts) != 0 {
		t.Fatalf("outcome = %+v, want a handover with no note and no verdicts: the round runs as if no check-in existed", out)
	}
	if out.Record == nil || out.Record.Reason != "check-in calls refused: provider refused" {
		t.Fatalf("record = %+v, want the refusal named", out.Record)
	}
	if chat.calls != 1 {
		t.Fatalf("calls = %d, want the conversation ended at the first refusal", chat.calls)
	}
}

func TestCheckinRunnerFinalAnswerShape(t *testing.T) {
	goodDrop := `{"kind":"line","path":"internal/factoryd/store.go","line":672,"ref":"main"},` + dropWhy
	ask := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{
		{Text: "TasksByPR is undefined", Source: "review"},
		{Text: "no test covers the handler", Source: "review"},
	}}
	unreadable := func(t *testing.T, text, want string) {
		t.Helper()
		chat := &scriptedChat{answers: []CheckinResponse{{Text: text}, {Text: text}}}
		out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
		if out.Decision != RungHandUp || !strings.HasPrefix(out.Reason, "check-in answer unreadable: ") {
			t.Fatalf("outcome = %q %q, want a human over the unreadable answer", out.Decision, out.Reason)
		}
		if !strings.Contains(out.Reason, want) {
			t.Errorf("reason %q lacks %q", out.Reason, want)
		}
		if chat.calls != 2 {
			t.Fatalf("calls = %d, want the one repair round before the human", chat.calls)
		}
	}
	t.Run("not JSON", func(t *testing.T) {
		unreadable(t, "the finding is false, take my word", "not one JSON object")
	})
	t.Run("an unknown finding", func(t *testing.T) {
		unreadable(t, `{"findings":[{"text":"a finding never raised","verdict":"confirmed"}],"decision":"handover","handover":"n"}`, `unknown finding "a finding never raised"`)
	})
	t.Run("an unknown verdict", func(t *testing.T) {
		unreadable(t, `{"findings":[{"text":"TasksByPR is undefined","verdict":"maybe"}],"decision":"handover","handover":"n"}`, `unknown verdict "maybe"`)
	})
	t.Run("a verdict missing for a finding the ask named", func(t *testing.T) {
		unreadable(t, `{"findings":[{"text":"TasksByPR is undefined","verdict":"dropped","evidence":`+goodDrop+`}],"decision":"handover","handover":"n"}`, `no verdict for "no test covers the handler"`)
	})
	t.Run("one repair round", func(t *testing.T) {
		chat := &scriptedChat{answers: []CheckinResponse{
			{Text: "not json"},
			{Text: `{"findings":[{"text":"TasksByPR is undefined","verdict":"dropped","evidence":` + goodDrop + `},{"text":"no test covers the handler","verdict":"confirmed"}],"decision":"handover","handover":"drop one, fix the other"}`},
		}}
		out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
		if out.Decision != CheckHandover || out.Verdicts["no test covers the handler"].State != CheckConfirmed {
			t.Fatalf("outcome = %+v, want the repaired answer to stand", out)
		}
		if chat.calls != 2 {
			t.Fatalf("calls = %d, want the repair round", chat.calls)
		}
	})
	t.Run("a mixed dropped_all is a handover", func(t *testing.T) {
		chat := &scriptedChat{answers: []CheckinResponse{{Text: `{"findings":[{"text":"TasksByPR is undefined","verdict":"dropped","evidence":` + goodDrop + `},{"text":"no test covers the handler","verdict":"confirmed"}],"decision":"reverify"}`}}}
		out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
		if out.Decision != CheckHandover {
			t.Fatalf("decision = %q, want handover: a set with a finding left standing verifies nothing", out.Decision)
		}
	})
	t.Run("a paraphrased conflict verdict needs no repair round", func(t *testing.T) {
		conflict := conflictVerdict("the branch conflicts with its base").findings[0]
		ask := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: conflict, Source: "changes"}}}
		chat := &scriptedChat{answers: []CheckinResponse{{Text: `{"findings":[{"id":"f1","text":"the PR stopped merging into main because main moved under it (Forgejo: the branch conflicts with its base). Merge origin/main into the branch, resolve every conflict keeping both main's changes and the task's, run the tests of the touched packages, and end the session. No rebase; leave .forgejo/ as the merge brings it.","verdict":"confirmed"}],"decision":"handover","handover":"merge main into the branch first"}`}}}
		out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
		if out.Decision != CheckHandover || chat.calls != 1 {
			t.Fatalf("outcome %q after %d calls, want the paraphrased verdict read on the first answer", out.Decision, chat.calls)
		}
		if v, ok := out.Verdicts[conflict]; !ok || v.State != CheckConfirmed {
			t.Fatalf("verdicts = %v, want the conflict finding confirmed under its own text", out.Verdicts)
		}
	})
}

func TestParseCheckinAnswerNamesTheFinding(t *testing.T) {
	conflict := conflictVerdict("the branch conflicts with its base").findings[0]
	ask := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: conflict, Source: "changes"}}}

	t.Run("a verdict that paraphrases the conflict finding by its id parses", func(t *testing.T) {
		a, err := parseCheckinAnswer(`{"findings":[{"id":"f1","text":"the pull request stopped merging: main moved under it; merge main in, resolve every conflict keeping both sides and end the session","verdict":"confirmed"}],"decision":"handover","handover":"merge main before anything else"}`, ask)
		if err != nil {
			t.Fatalf("the paraphrased verdict did not parse: %v", err)
		}
		if len(a.Findings) != 1 || a.Findings[0].Text != conflict {
			t.Fatalf("findings = %+v, want the verdict keyed by the ask's own text", a.Findings)
		}
	})
	t.Run("a verdict that re-punctuates the finding parses without its id", func(t *testing.T) {
		repunctuated := strings.ReplaceAll(conflict, ": ", " — ")
		repunctuated = strings.ReplaceAll(repunctuated, "`", "")
		repunctuated = strings.ReplaceAll(repunctuated, ". ", "  ")
		repunctuated = strings.ReplaceAll(repunctuated, ", ", " ; ")
		repunctuated = "The" + repunctuated[3:]
		a, err := parseCheckinAnswer(`{"findings":[{"text":"`+repunctuated+`","verdict":"confirmed"}],"decision":"handover","handover":"merge main"}`, ask)
		if err != nil {
			t.Fatalf("the re-punctuated verdict did not parse: %v", err)
		}
		if len(a.Findings) != 1 || a.Findings[0].Text != conflict {
			t.Fatalf("findings = %+v, want the verdict keyed by the ask's own text", a.Findings)
		}
	})
	t.Run("an answer naming a finding the ask never carried still fails", func(t *testing.T) {
		for _, answer := range []string{
			`{"findings":[{"id":"f2","verdict":"confirmed"}],"decision":"handover","handover":"n"}`,
			`{"findings":[{"id":"f2","text":"a finding never raised","verdict":"confirmed"}],"decision":"handover","handover":"n"}`,
		} {
			if _, err := parseCheckinAnswer(answer, ask); err == nil || !strings.Contains(err.Error(), "unknown finding") {
				t.Errorf("answer %s: err = %v, want the unknown finding", answer, err)
			}
		}
	})
}

// The evidence calls post the answer tool beside the evidence tools. The last call posts only the
// answer tool, forced by tool_choice, and every tool answer tells the judge the calls it has left.
func TestCheckinLastCallForcesTheAnswerTool(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-1", Trip: &TripReport{Detector: TripRepetition}}
	chat := &scriptedChat{answers: []CheckinResponse{
		{ToolName: "card_facts"},
		{ToolName: CheckinAnswerTool, ToolArgs: map[string]any{"decision": "continue", "reason": "research"}},
	}}
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat,
		scriptedTools{out: map[string]string{"card_facts": "budget 2 EUR"}}, 2, 1.5, 1, 2000, time.Hour)
	if len(chat.gots) != 2 {
		t.Fatalf("calls = %d, want the tool round and the answer", len(chat.gots))
	}
	evidence := chat.gots[0].Tools
	if len(evidence) != len(checkinTools)+1 || evidence[len(evidence)-1].Name != CheckinAnswerTool || chat.gots[0].ToolChoice != nil {
		t.Fatalf("the evidence call posts %+v with choice %+v, want the evidence tools with the answer tool appended, unforced", evidence, chat.gots[0].ToolChoice)
	}
	last := chat.gots[1]
	if len(last.Tools) != 1 || last.Tools[0].Name != CheckinAnswerTool {
		t.Fatalf("the last call posts tools %+v, want only the answer tool", last.Tools)
	}
	if !reflect.DeepEqual(last.Tools[0], momentAnswerTool(ask)) {
		t.Fatalf("the last call's tool = %+v, want the moment's answer schema", last.Tools[0])
	}
	decision, _ := last.Tools[0].Parameters.(map[string]any)["properties"].(map[string]any)["decision"].(map[string]any)
	if got, want := decision["enum"], any([]string{"continue", "handover", "hand_up"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the last call's decision enum = %v, want %v", got, want)
	}
	if got, want := last.Tools[0].Parameters.(map[string]any)["required"], any([]string{"decision"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the answer schema requires %v, want %v", got, want)
	}
	if !reflect.DeepEqual(last.ToolChoice, ForcedToolChoice(CheckinAnswerTool)) {
		t.Errorf("the last call's tool_choice = %+v, want the named answer tool", last.ToolChoice)
	}
	if !strings.HasSuffix(last.Input, "\n\nThis is your last call: answer now through the answer tool.") {
		t.Errorf("the last call's input does not end on the ask for the answer:\n%s", last.Input)
	}
	if !strings.Contains(last.Input, "\n(calls left 1, your answer due within ") {
		t.Errorf("the tool answer does not name the calls left:\n%s", last.Input)
	}
	if out.Decision != "continue" {
		t.Fatalf("outcome = %+v, want the last call's continue", out)
	}
}

// An answer that arrives as the answer tool's arguments parses to the
// same outcome as the same JSON as text, and the answer tool itself is
// never executed through the pod's tools.
func TestCheckinAnswerToolCallParsesNeverRuns(t *testing.T) {
	answerJSON := `{"findings":[{"text":"TasksByPR is undefined","verdict":"dropped","evidence":{"kind":"line","path":"store.go","line":1,"ref":"main"},"why":"store.go declares it at main."},{"text":"no test covers the handler","verdict":"confirmed"}],"decision":"handover","handover":"drop one, fix the other"}`
	ask := &CheckInAsk{Moment: CheckInGate, ParentSession: "s-parent-9", Findings: []CheckFinding{
		{Text: "TasksByPR is undefined", Source: "review"},
		{Text: "no test covers the handler", Source: "review"},
	}}
	var args map[string]any
	if err := json.Unmarshal([]byte(answerJSON), &args); err != nil {
		t.Fatal(err)
	}
	asText := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil,
		&scriptedChat{answers: []CheckinResponse{{Text: answerJSON}}}, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
	asTool := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil,
		&scriptedChat{answers: []CheckinResponse{{ToolName: CheckinAnswerTool, ToolArgs: args}}}, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
	if asTool.Decision != asText.Decision || asTool.Handover != asText.Handover ||
		!reflect.DeepEqual(asTool.Verdicts, asText.Verdicts) || !reflect.DeepEqual(asTool.Remarks, asText.Remarks) {
		t.Fatalf("the tool answer's outcome = %+v, want the text answer's %+v", asTool, asText)
	}
	if asTool.Decision != CheckHandover || asTool.Verdicts["no test covers the handler"].State != CheckConfirmed {
		t.Fatalf("the shared outcome = %+v, want the handover with its verdicts", asTool)
	}
	if asTool.Record.ToolCalls != 0 || asText.Record.ToolCalls != 0 {
		t.Fatalf("tool calls ran: %+v %+v", asTool.Record, asText.Record)
	}
}

// A tool asked for on the last call, other than the answer tool, is never
// run: the conversation ends at the call cap's human ask under spend,
// which names the calls it had.
func TestCheckinToolAnswerOnTheLastCallIsTheCapStop(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-1", Trip: &TripReport{Detector: TripRepetition}}
	chat := &scriptedChat{answers: []CheckinResponse{{ToolName: "card_facts"}, {ToolName: "card_facts"}}}
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat,
		scriptedTools{out: map[string]string{"card_facts": "budget 2 EUR"}}, 2, 1.5, 1, 2000, time.Hour)
	if out.Decision != RungHandUp || out.ReasonKind != CheckCallCap || out.Reason != "check-in call cap reached after 2 calls" {
		t.Fatalf("outcome = %+v, want the call cap's stop under its own kind", out)
	}
	if chat.calls != 2 {
		t.Fatalf("calls = %d, want both calls made", chat.calls)
	}
	if out.Record.ToolCalls != 1 {
		t.Errorf("tool calls = %d, want 1: the last call's tool never ran", out.Record.ToolCalls)
	}
}

// An unreadable answer on the last call gets one repair call past the cap;
// a second unreadable answer is the unreadable answer's human ask, not the
// cap's.
func TestCheckinUnreadableLastAnswerSaysSo(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-1", Trip: &TripReport{Detector: TripRepetition}}
	chat := &scriptedChat{answers: []CheckinResponse{{Text: "the session looks fine"}, {Text: "still fine"}}}
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 1, 1.5, 1, 2000, time.Hour)
	if out.Decision != RungHandUp || !strings.HasPrefix(out.Reason, "check-in answer unreadable: ") || strings.HasPrefix(out.Reason, checkinCallCapStop) {
		t.Fatalf("outcome = %+v, want the unreadable answer's human ask", out)
	}
	if out.ReasonKind != CheckUnreadable || out.Record.Reason != out.Reason {
		t.Fatalf("outcome kind %q, record reason %q; want the unreadable kind, not a spend kind, and the reason recorded", out.ReasonKind, out.Record.Reason)
	}
	if chat.calls != 2 {
		t.Fatalf("calls = %d, want the last call and its one repair", chat.calls)
	}
}

// A handover with no note is the shape of a refused session call: the
// repair round asks again, and the handover with its note stands.
func TestCheckinSessionHandoverNeedsItsNote(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-1", Trip: &TripReport{Detector: TripChurn}}
	chat := &scriptedChat{answers: []CheckinResponse{
		{Text: `{"decision":"handover","reason":"the agent circles"}`},
		{Text: `{"decision":"handover","reason":"the agent circles","handover":"start from the failing test"}`},
	}}
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
	if out.Decision != CheckHandover || out.Handover != "start from the failing test" {
		t.Fatalf("outcome = %+v, want the second answer's handover", out)
	}
	if chat.calls != 2 {
		t.Fatalf("calls = %d, want one repair round", chat.calls)
	}
	if !strings.Contains(chat.gots[1].Input, "Your last answer was unreadable: a handover needs the note to the next session. Answer again through the answer tool.") {
		t.Errorf("the repair round does not name the missing note:\n%s", chat.gots[1].Input)
	}
}

// The check-in's card_facts is the card's digest, a blank line, then the
// facts the runner holds, read in factoryd, never posted to the pod.
func TestCheckinCardFactsLeadsWithTheDigest(t *testing.T) {
	g := skeletonRig(t)
	facts := `{"budget_eur":5,"spent_eur":4.92,"attempt":5,"sessions":3}`
	tools := &runnerTools{r: g.r.session, taskID: "t1410", facts: facts}
	out, cut, err := tools.Tool(t.Context(), "card_facts", nil)
	want := "#1410 · plan #1344 session-metrics · budget 5.00 spent 4.92 holds 0.00 EUR · in-review, approval\n" +
		"   1 +0:00   filed by planner       → revision 2, depends on #1402 (done)\n" +
		"   2 +0:41   session 1 small        → pushed a1b2c3d, 0.41 EUR, 23 calls\n" +
		"   3 +0:58   review                 → concerns, findings " + idA + " " + idB + "\n" +
		"   4 +1:02   checkin gate           → confirmed " + idA + " " + idB + ", handover\n" +
		"   5 +2:10   ask                    → session_cap: Card 1410 asks: grant one more session?\n" +
		"   6 +9:40   answer by sebastian    → Grant one session\n" +
		"   7 +9:41   session 4 small        → no push ×2, 0.30 EUR, 2 calls\n" +
		"flags: grant_bought_nothing(session 4), session_no_push(session 4)\n" +
		"\n" + facts
	if out != want || cut || err != nil {
		t.Fatalf("card_facts = (%v, %v)\n%s\nwant\n%s", cut, err, out, want)
	}
}

// A digest that cannot be read leads card_facts with why; the facts
// follow as before.
func TestCheckinCardFactsKeepsTheFactsWhenTheDigestFails(t *testing.T) {
	g := skeletonRig(t)
	g.r.objects = unreadable{g.r.objects, "sessions/t1410/timeline.jsonl"}
	facts := `{"budget_eur":5}`
	tools := &runnerTools{r: g.r.session, taskID: "t1410", facts: facts}
	out, cut, err := tools.Tool(t.Context(), "card_facts", nil)
	if want := "digest unreadable: read the timeline: s3 down\n\n" + facts; out != want || cut || err != nil {
		t.Fatalf("card_facts = (%v, %v)\n%s\nwant\n%s", cut, err, out, want)
	}
}

// The check-in's card_step is one step of the card's digest in full, read in factoryd. A number the
// digest lacks is an error the model reads. A parent session's step points at transcript_read.
func TestCheckinCardStepReturnsOneStep(t *testing.T) {
	g := skeletonRig(t)
	tools := &runnerTools{r: g.r.session, taskID: "t1410", ask: &CheckInAsk{ParentSession: "s-1-41"}}
	out, cut, err := tools.Tool(t.Context(), "card_step", map[string]any{"step": 1.0})
	want := "#1410 step 1 of 8 at 2026-11-01 00:00:00 UTC\n" +
		"   1 +0:00   filed by planner       → revision 2, depends on #1402 (done)\n" +
		"filed by planner, track direct, budget 5.00 EUR\n" +
		"plan #1344 session-metrics, revision 2\n" +
		"depends on #1402 (done)\n"
	if out != want || cut || err != nil {
		t.Fatalf("card_step 1 = (%v, %v)\n%s\nwant\n%s", cut, err, out, want)
	}
	if _, _, err := tools.Tool(t.Context(), "card_step", map[string]any{"step": 9.0}); err == nil || err.Error() != "#1410 has steps 1 to 8; card_facts numbers them" {
		t.Fatalf("card_step 9 = %v, want the range of steps", err)
	}
	parent, _, err := tools.Tool(t.Context(), "card_step", map[string]any{"step": 2.0})
	if err != nil || !strings.HasSuffix(parent, " line 3  pushed: branch factory/t1410, commit a1b2c3d4e5f6a7b8\ntranscript: transcript_read (the parent session's record)\n") {
		t.Fatalf("card_step 2 = (%v)\n%s\nwant the parent session's lines and transcript_read", err, parent)
	}
	other, _, err := tools.Tool(t.Context(), "card_step", map[string]any{"step": 8.0})
	if err != nil || !strings.Contains(other, "session s-5-600, ") || strings.Contains(other, "transcript:") {
		t.Fatalf("card_step 8 = (%v)\n%s\nwant session s-5-600's lines and no transcript read", err, other)
	}
}

// runnerTools answers the transcript and card questions itself and runs the workspace tools through the
// worker's /tool endpoint. A non-200 is seen by the model, long output is cut, and a timeout is named.
func TestRunnerTools(t *testing.T) {
	kube := newFakeKube()
	kube.pods["ns1/p1"] = &fakePod{ns: "ns1", name: "p1"}
	r := assemble(&runnerBase{kube: kube})
	worker := &fakeWorkerEndpoint{status: http.StatusNoContent}
	worker.start(t, r)
	tools := &runnerTools{r: r.session, ns: "ns1", pod: "p1", token: "bearer-7",
		parent: []byte("alpha\nbeta\ngamma\n"), facts: `{"budget_eur":0.3,"spent_eur":0.05,"attempt":1,"sessions":3}`,
		ask: &CheckInAsk{Gates: &GateResults{Pin: 7}}}
	setTool := func(reply func(name string, args map[string]any) (int, string)) {
		worker.mu.Lock()
		worker.onTool = reply
		worker.mu.Unlock()
	}

	if out, cut, err := tools.Tool(t.Context(), "transcript_search", map[string]any{"query": "beta"}); out != "2 beta" || cut || err != nil {
		t.Fatalf("search = (%q, %v, %v), want the matching line", out, cut, err)
	}
	if out, _, _ := tools.Tool(t.Context(), "transcript_search", map[string]any{"query": "zzz"}); out != `no line of the record holds "zzz" (the match is exact and case-sensitive)` {
		t.Fatalf("search without a match = %q, want the miss said, never an empty answer", out)
	}
	if out, cut, err := tools.Tool(t.Context(), "transcript_read", map[string]any{"from": 2.0, "to": 3.0}); out != "2 beta\n3 gamma" || cut || err != nil {
		t.Fatalf("read = (%q, %v, %v), want the span's lines", out, cut, err)
	}
	if _, _, err := tools.Tool(t.Context(), "transcript_read", map[string]any{"from": 9.0, "to": 12.0}); err == nil ||
		!strings.Contains(err.Error(), "the parent record holds 3 lines") {
		t.Fatalf("read past the end = %v, want the record's size named", err)
	}
	if out, _, err := tools.Tool(t.Context(), "gates", nil); err != nil || !strings.Contains(out, `"Pin":7`) {
		t.Fatalf("gates = (%q, %v), want the ask's gates serialized", out, err)
	}

	setTool(func(name string, args map[string]any) (int, string) {
		b, _ := json.Marshal(map[string]any{"output": name + " " + args["path"].(string), "cut": false})
		return http.StatusOK, string(b)
	})
	if out, cut, err := tools.Tool(t.Context(), "read_file", map[string]any{"path": "x.go"}); out != "read_file x.go" || cut || err != nil {
		t.Fatalf("posted tool = (%q, %v, %v), want the worker's answer", out, cut, err)
	}
	worker.mu.Lock()
	asks, auth := slices.Clone(worker.tools), slices.Clone(worker.auth)
	worker.mu.Unlock()
	if !slices.Equal(asks, []string{`read_file {"path":"x.go"}`}) || !slices.Equal(auth, []string{"Bearer bearer-7"}) {
		t.Fatalf("worker got %q with %q, want the tool's ask under the session's bearer", asks, auth)
	}

	setTool(func(string, map[string]any) (int, string) { return http.StatusBadRequest, "unknown tool rm" })
	if _, _, err := tools.Tool(t.Context(), "rm", nil); err == nil ||
		!strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "unknown tool rm") {
		t.Fatalf("a refused tool = %v, want the status and the text the model sees", err)
	}

	setTool(func(string, map[string]any) (int, string) {
		b, _ := json.Marshal(map[string]any{"output": strings.Repeat("k", 40<<10), "cut": false})
		return http.StatusOK, string(b)
	})
	if out, cut, _ := tools.Tool(t.Context(), "read_file", map[string]any{"path": "big"}); len(out) != 32<<10 || !cut {
		t.Fatalf("posted tool = %d bytes cut %v, want the cap's cut", len(out), cut)
	}

	old := checkinToolTimeout
	checkinToolTimeout = 50 * time.Millisecond
	t.Cleanup(func() { checkinToolTimeout = old })
	setTool(func(string, map[string]any) (int, string) { time.Sleep(time.Second); return http.StatusOK, "{}" })
	if _, _, err := tools.Tool(t.Context(), "read_file", map[string]any{"path": "slow"}); err == nil ||
		!strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("a hanging tool = %v, want the deadline named", err)
	}
}

// The three moments share the tail markers and the limits line; the gate
// statement keeps its opening byte for byte, and the session and dead
// statements open on their own sentences, never on another moment's.
func TestCheckinStatementMoments(t *testing.T) {
	const gateOpening = "The field `handover` holds at most 2000 characters.\nreverify: every finding drops and the head is verified again.\n\nFindings:"
	const sessionOpening = "The factory paused session s-live-3. The detector churn found: 4 writes to the same file in 6 minutes.\nThe field `handover` holds at most 2000 characters.\n"
	const deadOpening = "Session s-dead-2 ended without a result: wall clock with the work uncommitted.\nThe field `handover` holds at most 2000 characters."

	gate := checkinStatement(&CheckInAsk{
		Moment: CheckInGate, ParentSession: "s-parent-9",
		Findings: []CheckFinding{{Text: "TasksByPR is undefined", Source: "review"}},
	}, []byte("the tail"), 7, 1.5, 2000)
	if !strings.HasPrefix(gate, gateOpening) {
		t.Fatalf("gate statement lost its opening:\n%s", gate)
	}

	session := checkinStatement(&CheckInAsk{
		Moment: CheckInSession, ParentSession: "s-live-3",
		Trip:     &TripReport{Detector: TripChurn, Detail: "4 writes to the same file in 6 minutes"},
		Messages: []string{"stop rewriting the table; write the test first"},
	}, []byte("the tail"), 7, 1.5, 2000)
	if !strings.HasPrefix(session, sessionOpening) {
		t.Fatalf("session statement does not open on the in-session sentence:\n%s", session)
	}
	for _, want := range []string{
		"Guidance delivered to the agent this session:\n- stop rewriting the table; write the test first",
		"The agent's report per finding is the last message in its record: what it fixed, disputed or left open.\n\n",
	} {
		if !strings.Contains(session, want) {
			t.Errorf("session statement lacks %q:\n%s", want, session)
		}
	}
	if strings.Contains(session, "\nFindings:\n") {
		t.Errorf("session statement renders the findings block:\n%s", session)
	}
	if strings.Contains(session, "/workspace/.factory/sessions/") {
		t.Errorf("session statement claims a pushed record copy the live pod does not hold:\n%s", session)
	}

	dead := checkinStatement(&CheckInAsk{
		Moment: CheckInDead, ParentSession: "s-dead-2",
		Stop: "wall clock with the work uncommitted",
	}, []byte("the tail"), 7, 1.5, 2000)
	if !strings.HasPrefix(dead, deadOpening) {
		t.Fatalf("dead statement does not open on the dead sentence:\n%s", dead)
	}
	if want := "The agent's report per finding is the last message in its record.\n\n"; !strings.Contains(dead, want) {
		t.Errorf("dead statement lacks where the agent's report stands:\n%s", dead)
	}
	if strings.Contains(dead, "\nFindings:\n") {
		t.Errorf("dead statement renders the findings block:\n%s", dead)
	}
	if !strings.Contains(dead, "/workspace/.factory/sessions/s-dead-2.jsonl") {
		t.Errorf("dead statement does not name the pushed parent record:\n%s", dead)
	}
	for _, s := range []struct{ name, text string }{{"gate", gate}, {"session", session}, {"dead", dead}} {
		if !strings.HasSuffix(s.text, "<<<SESSION-TAIL>>>\nthe tail\nSESSION-TAIL>>>\n\ncalls left 7, 1.50 EUR left in the project's judgment budget this month") {
			t.Errorf("%s statement does not end in the shared tail and limits:\n%s", s.name, s.text)
		}
	}
	for _, c := range []struct{ text, other, name string }{
		{session, "reverify", "session statement names the gate's reverify"},
		{dead, "reverify", "dead statement names the gate's reverify"},
		{gate, "the detector", "gate statement names a trip"},
		{dead, "the detector", "dead statement names a trip"},
		{gate, "ended without a result", "gate statement names a stop"},
		{session, "ended without a result", "session statement names a stop"},
	} {
		if strings.Contains(c.text, c.other) {
			t.Error(c.name)
		}
	}
}

// A stuck trip's statement names the stuck rule that held after the guidance, in the factory's words
// only, and what a handover does on it: work moves to the stronger model, or the next session starts from the note.
func TestCheckinStatementNamesTheStuckRule(t *testing.T) {
	const detail = `tool read called 3 times with the same arguments {"filePath":"/w/a.go"} after 2 nudges`
	const stuck = "stuck after the supervisor's message: same_call: " + detail
	const climb = "- on this trip a handover moves the work to the stronger model, with your note as its next instruction.\n"
	const top = "- on this trip a handover ends the session, and the next session starts from your note.\n"
	statement := func(trip TripReport, messages ...string) string {
		return checkinStatement(&CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-4", Trip: &trip, Messages: messages},
			[]byte("the tail"), 7, 1.5, 2000)
	}
	got := statement(TripReport{Detector: TripSameCall, Detail: detail, Stuck: stuck, Climbs: true}, "stop reading")
	if want := "Guidance delivered to the agent this session:\n- stop reading\n" +
		"Stuck rule: after the message, the same_call detector tripped with no file written since.\n" + climb; !strings.Contains(got, want) {
		t.Fatalf("stuck statement lacks %q:\n%s", want, got)
	}
	if n := strings.Count(got, detail); n != 1 {
		t.Fatalf("the trip's detail appears %d times, want once, in the opening line:\n%s", n, got)
	}
	got = statement(TripReport{Detector: TripSameCall, Detail: detail, Stuck: stuck}, "stop reading")
	if want := "Stuck rule: after the message, the same_call detector tripped with no file written since.\n" + top; !strings.Contains(got, want) || strings.Contains(got, climb) {
		t.Fatalf("stuck statement on the top rung lacks %q or names the climb:\n%s", want, got)
	}
	got = statement(TripReport{Detector: TripChurn, Detail: "4 writes to the same file in 6 minutes", Stuck: "stuck after the supervisor's message: churn: 4 writes to the same file in 6 minutes", Climbs: true}, "stop reading")
	if want := "- stop reading\nStuck rule: after a message, the churn detector tripped.\n" + climb; !strings.Contains(got, want) {
		t.Fatalf("churn statement lacks %q:\n%s", want, got)
	}
	if got := statement(TripReport{Detector: TripRepetition, Detail: "60 tool calls and commands without a file change", Climbs: true}, "stop reading"); strings.Contains(got, "Stuck rule:") ||
		strings.Contains(got, climb) || strings.Contains(got, top) {
		t.Fatalf("statement without the stuck fact names it:\n%s", got)
	}
	if got := statement(TripReport{Detector: TripSameCall, Detail: detail, Stuck: stuck, Climbs: true}); strings.Contains(got, "Guidance delivered") ||
		!strings.Contains(got, "Stuck rule: after the message, the same_call detector tripped with no file written since.\n"+climb) {
		t.Fatalf("stuck statement without messages lists guidance or lacks the stuck rule:\n%s", got)
	}
}

// The session check-in's guidance stays inside what the agent's shell tool
// runs: the parser's guard clamps any timeout the guidance names past the
// ceiling.
func TestCheckinGuidanceStaysInToolBounds(t *testing.T) {
	a, err := parseCheckinAnswer(`{"decision":"continue","guidance":"run bash check with a timeout of 1800000 ms"}`,
		&CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-1"})
	if err != nil {
		t.Fatalf("parse = %v, want the answer to land", err)
	}
	if a.Guidance != "run bash check with a timeout of 600000 ms" {
		t.Fatalf("guidance = %q, want its timeout clamped to 600000 ms", a.Guidance)
	}
	a, _ = parseCheckinAnswer(`{"decision":"continue","guidance":"a timeout of 600000 ms stays"}`,
		&CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-1"})
	if a.Guidance != "a timeout of 600000 ms stays" {
		t.Fatalf("guidance = %q, want a timeout within the cap kept", a.Guidance)
	}
}

// The check-in offers repeats only when earlier findings exist: the
// finding item's schema leaves it out otherwise, the schema closed against
// any property it does not name.
func TestCheckinSystemOffersRepeatsOnlyWithPriors(t *testing.T) {
	bare := &CheckInAsk{Moment: CheckInGate}
	with := &CheckInAsk{Moment: CheckInGate, Priors: []PriorFinding{{ID: "f1", Text: "p"}}}
	item := func(a *CheckInAsk) map[string]any {
		return momentAnswerSchema(a)["properties"].(map[string]any)["findings"].(map[string]any)["items"].(map[string]any)
	}
	if got := item(bare)["additionalProperties"]; got != false {
		t.Errorf("no priors: finding item additionalProperties = %v, want false", got)
	}
	if _, ok := item(bare)["properties"].(map[string]any)["repeats"]; ok {
		t.Errorf("no priors: finding item offers repeats")
	}
	if _, ok := item(with)["properties"].(map[string]any)["repeats"]; !ok {
		t.Errorf("priors: finding item lacks repeats")
	}
}

// A last call refused for a repeats the ask never offered still gets its
// repair call, and the repaired answer ends the check-in.
func TestCheckinRepairsALastCallRefusal(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInGate, ParentSession: "s-1", Findings: []CheckFinding{{Text: "f", Source: "review"}}}
	chat := &scriptedChat{answers: []CheckinResponse{
		{Text: `{"findings":[{"id":"f1","verdict":"confirmed","repeats":"f2"}],"decision":"handover","handover":"n"}`},
		{Text: `{"findings":[{"id":"f1","verdict":"confirmed"}],"decision":"handover","handover":"n"}`},
	}}
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 1, 1.5, 1, 2000, time.Hour)
	if out.Decision != CheckHandover || chat.calls != 2 {
		t.Fatalf("decision %q after %d calls (%+v), want handover after 2", out.Decision, chat.calls, out)
	}
}

// The answer's shape follows the moment: the session decides the session's
// next step, a continue carrying the guidance that steers; the dead one
// only writes the handover or asks; the gate keeps today's decisions.
func TestParseCheckinAnswerMoments(t *testing.T) {
	session := &CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-3"}
	a, err := parseCheckinAnswer(`{"decision":"continue","reason":"the write landed twice, not four times"}`, session)
	if err != nil || a.Decision != "continue" {
		t.Fatalf("continue = (%+v, %v), want it to parse", a, err)
	}
	if _, err := parseCheckinAnswer(`{"decision":"continue","guidance":"  ","reason":"redo the test"}`, session); err == nil ||
		err.Error() != "a continue that steers needs its guidance" {
		t.Fatalf("a continue with blank guidance = %v, want it refused", err)
	}
	a, err = parseCheckinAnswer(`{"decision":"continue","guidance":"write the test first","reason":"redo the test"}`, session)
	if err != nil || a.Guidance != "write the test first" {
		t.Fatalf("the folded message = (%+v, %v), want it to parse with its guidance", a, err)
	}
	a, err = parseCheckinAnswer(`{"decision":"handover","handover":"the state is on the branch"}`, session)
	if err != nil || len(a.Findings) != 0 {
		t.Fatalf("handover = (%+v, %v), want it to parse with no findings", a, err)
	}
	for _, ask := range []*CheckInAsk{session, {Moment: CheckInDead, ParentSession: "s-dead-1"}, {Moment: CheckInGate}} {
		for _, text := range []string{`{"decision":"handover","reason":"stuck"}`, `{"decision":"handover","handover":" "}`} {
			if _, err := parseCheckinAnswer(text, ask); err == nil || err.Error() != "a handover needs the note to the next session" {
				t.Errorf("the %s ask's %s = %v, want the missing note named", ask.Moment, text, err)
			}
		}
		for text, want := range map[string]string{
			`{"decision":"hand_up","reason":"the plan and the card disagree"}`:  "a hand_up needs its `reason_kind`: goal_conflict, spend_above_policy, change_needs_human_approval, access_factory_lacks",
			`{"decision":"hand_up","reason_kind":"goal_conflict","reason":" "}`: "a hand_up needs its `reason`: why only a human can act, in one sentence for a human",
		} {
			if _, err := parseCheckinAnswer(text, ask); err == nil || err.Error() != want {
				t.Errorf("the %s ask's %s = %v, want %q", ask.Moment, text, err, want)
			}
		}
	}
	for _, text := range []string{
		`{"decision":"reverify"}`,
		`{"decision":"continue","findings":[{"text":"TasksByPR is undefined","verdict":"confirmed"}]}`,
	} {
		if _, err := parseCheckinAnswer(text, session); err == nil {
			t.Errorf("the session ask parsed %s", text)
		}
	}
	_, err = parseCheckinAnswer(`{"decision":"continue","findings":[{"text":"TasksByPR is undefined","verdict":"confirmed"}]}`, session)
	if err == nil || !strings.Contains(err.Error(), `unknown finding "TasksByPR is undefined"`) {
		t.Fatalf("a session finding = %v, want unknown finding", err)
	}

	dead := &CheckInAsk{Moment: CheckInDead, ParentSession: "s-dead-2"}
	for _, text := range []string{
		`{"decision":"handover","handover":"n"}`,
		`{"decision":"hand_up","reason_kind":"goal_conflict","reason":"r"}`,
	} {
		if _, err := parseCheckinAnswer(text, dead); err != nil {
			t.Errorf("the dead ask refused %s: %v", text, err)
		}
	}
	for _, text := range []string{
		`{"decision":"reverify"}`,
		`{"decision":"handover","findings":[{"text":"f","verdict":"confirmed"}]}`,
	} {
		if _, err := parseCheckinAnswer(text, dead); err == nil {
			t.Errorf("the dead ask parsed %s", text)
		}
	}

	gate := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: "f", Source: "review"}}}
	if _, err := parseCheckinAnswer(`{"decision":"continue","reason":"r"}`, gate); err == nil || !strings.Contains(err.Error(), `unknown decision "continue"`) {
		t.Fatalf("a gate continue = %v, want unknown decision", err)
	}
}

// Every enum the answer chooses in is closed: a decision outside the
// moment's vocabulary, a free-text reason_kind and a verdict outside the
// three are each refused once, each refusal naming what broke.
func TestParseCheckinAnswerRefusesOutsideItsEnums(t *testing.T) {
	moments := map[string]*CheckInAsk{
		"gate":           {Moment: CheckInGate, Findings: []CheckFinding{{Text: "f", Source: "review"}}},
		"session":        {Moment: CheckInSession, ParentSession: "s-live-1"},
		"session-replan": {Moment: CheckInSession, ParentSession: "s-live-2", Replan: true},
		"dead":           {Moment: CheckInDead, ParentSession: "s-dead-1"},
	}
	allowed := map[string]string{
		"gate":           "handover, reverify, hand_up",
		"session":        "continue, handover, hand_up",
		"session-replan": "continue, handover, replan, hand_up",
		"dead":           "handover, hand_up",
	}
	for name, ask := range moments {
		t.Run(name, func(t *testing.T) {
			_, err := parseCheckinAnswer(`{"decision":"teleport","reason":"r"}`, ask)
			if want := `unknown decision "teleport"; allowed: ` + allowed[name]; err == nil || err.Error() != want {
				t.Fatalf("a teleport decision = %v, want %q", err, want)
			}
		})
	}
	// the moments' own names the rungs' vocabulary replaced are refused
	// everywhere: message folded into a continue with its guidance, human
	// into hand_up, dropped_all into reverify
	old := map[string][]string{
		"gate":           {"human", "dropped_all"},
		"session":        {"message"},
		"session-replan": {"message"},
		"dead":           {"human"},
	}
	for name, ask := range moments {
		for _, decision := range old[name] {
			if _, err := parseCheckinAnswer(`{"decision":"`+decision+`","reason":"r"}`, ask); err == nil {
				t.Errorf("the %s ask parsed the old decision %q", name, decision)
			}
		}
	}
	ask := moments["gate"]
	_, err := parseCheckinAnswer(`{"decision":"hand_up","reason_kind":"policy class","reason":"r"}`, ask)
	if err == nil || err.Error() != `unknown reason_kind "policy class"; allowed: goal_conflict, spend_above_policy, change_needs_human_approval, access_factory_lacks` {
		t.Fatalf("a free-text reason_kind = %v, want the reason kind named", err)
	}
}

// While a merge conflict stands on the head, the gate's check-in is offered no reverify. Its decision
// enum and persona hold handover and hand_up alone, a reverify that drops every finding is refused, and the statement names the conflict.
func TestGateCheckinOffersNoReverifyOnAMergeConflict(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: "f", Source: "review"}}}
	dropped := `{"findings":[{"text":"f","verdict":"dropped","evidence":{"kind":"line","path":"internal/factoryd/store.go","line":672,"ref":"main"},` + dropWhy + `}],"decision":"reverify"}`
	if _, err := parseCheckinAnswer(dropped, ask); err != nil {
		t.Fatalf("no conflict: the reverify = %v, want it taken", err)
	}
	ask.Conflict = "the branch conflicts with its base: status 409"
	props := momentAnswerSchema(ask)["properties"].(map[string]any)
	if got := props["decision"].(map[string]any)["enum"].([]string); !slices.Equal(got, []string{CheckHandover, RungHandUp}) {
		t.Fatalf("the decision enum = %v, want handover and hand_up alone", got)
	}
	if _, err := parseCheckinAnswer(dropped, ask); err == nil || err.Error() != `unknown decision "reverify"; allowed: handover, hand_up` {
		t.Fatalf("conflict: the reverify = %v, want it refused naming handover and hand_up", err)
	}
	said := "The pull request does not merge into main: the branch conflicts with its base: status 409.\n"
	if got := checkinStatement(ask, nil, 3, 1, 500); !strings.Contains(got, said) || strings.Contains(got, "reverify") {
		t.Fatalf("statement lacks %q or names a reverify:\n%s", said, got)
	}
}

// A replan's reason holds the model's words alone, and code puts the card's gate fact before them. On
// the criteria-gate trigger the planner reads the pull request's number. Any other pull request adds nothing.
func TestReplanReasonNamesTheGateTriggerFromCode(t *testing.T) {
	answer := `{"decision":"replan","reason":"the rest of the card is two packages"}`
	for name, c := range map[string]struct {
		pr   *CheckInPRFacts
		want string
	}{
		"the trigger": {&CheckInPRFacts{Number: 1946, Checks: ChecksSuccess, GateTrigger: true},
			"The card's pull request #1946 is the plan's criteria-gate trigger: its merge press runs the plan's criteria gate on its head. the rest of the card is two packages"},
		"no trigger": {&CheckInPRFacts{Number: 12, Checks: ChecksSuccess}, "the rest of the card is two packages"},
		"no PR":      {nil, "the rest of the card is two packages"},
	} {
		t.Run(name, func(t *testing.T) {
			ask := &CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-9", Replan: true,
				Trip: &TripReport{Detector: TripSize, Detail: "the card's remaining work against its bounds"}, PR: c.pr}
			out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil,
				&scriptedChat{answers: []CheckinResponse{{Text: answer}}}, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
			if out.Decision != CheckReplan || out.Reason != c.want {
				t.Fatalf("outcome (%q, %q), want (replan, %q)", out.Decision, out.Reason, c.want)
			}
			if out.Record.Reason != "the rest of the card is two packages" {
				t.Fatalf("the record's reason = %q, want the check-in's words", out.Record.Reason)
			}
		})
	}
}

// No moment's check-in has a tool that runs a command: a judge needs no
// shell, and the pod's token is readable from one.
func TestCheckinToolsHoldNoRun(t *testing.T) {
	for _, tool := range checkinTools {
		if tool.Name == "run" {
			t.Fatal("the check-in's tools hold run")
		}
	}
}

// The gateway's request body carries tool_choice in the named-function form when the call forces a
// tool, and leaves it out otherwise. A call made for a card names the card's classes.
func TestCheckinGatewayPostsToolChoice(t *testing.T) {
	var bodies [][]byte
	var cards []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, raw)
		cards = append(cards, r.Header.Get(gateway.HeaderFactoryCard))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"hi"}}],"usage":{"cost":0.01}}`))
	}))
	defer srv.Close()
	g := &checkinGateway{URL: srv.URL, Token: "bearer"}
	card := forCard(context.Background(), Task{RequiredCapabilities: []string{policy.ClassCoder, "reviewer"}})
	if _, err := g.Call(card, "t-1", "checkin", CheckinRequest{
		System: "s", Input: "i",
		Tools:      []CheckinTool{momentAnswerTool(&CheckInAsk{Moment: CheckInGate})},
		ToolChoice: ForcedToolChoice(CheckinAnswerTool),
	}); err != nil {
		t.Fatalf("the forced call = %v", err)
	}
	if _, err := g.Call(context.Background(), "t-1", "checkin", CheckinRequest{System: "s", Input: "i"}); err != nil {
		t.Fatalf("the unforced call = %v", err)
	}
	if want := []string{"coder,reviewer", ""}; !slices.Equal(cards, want) {
		t.Fatalf("the calls named the cards %q, want %q: the card's classes on the call made for it, none on the other", cards, want)
	}
	var forced map[string]any
	if err := json.Unmarshal(bodies[0], &forced); err != nil {
		t.Fatalf("the forced call's body is not JSON: %v", err)
	}
	choice, ok := forced["tool_choice"].(map[string]any)
	if !ok || choice["type"] != "function" {
		t.Fatalf("tool_choice = %v, want the named-function form", forced["tool_choice"])
	}
	fn, _ := choice["function"].(map[string]any)
	if fn["name"] != CheckinAnswerTool {
		t.Fatalf("tool_choice names %q, want the answer tool", fn["name"])
	}
	var unforced map[string]any
	if err := json.Unmarshal(bodies[1], &unforced); err != nil {
		t.Fatalf("the unforced call's body is not JSON: %v", err)
	}
	if _, ok := unforced["tool_choice"]; ok {
		t.Error("a call that forces no tool posts tool_choice")
	}
}

func TestCheckinStatementCarriesThePace(t *testing.T) {
	const line = "Pace of the card: 640 changed lines so far against its bound of 600; 3.10 EUR spent, 1.90 left; 52 minutes of agent time spent, 68 left; session 2 of 3."
	const unmeasured = "Pace of the card: changed lines are not measured at this moment; 3.10 EUR spent, 1.90 left; 52 minutes of agent time spent, 68 left; session 2 of 3."
	pace := Pace{Lines: 640, BoundLines: 600, SpentEUR: 3.1, BudgetEUR: 5, SpentMinutes: 52, LeftMinutes: 68, Attempt: 2, Sessions: 3}
	asks := map[string]CheckInAsk{
		"session": {Moment: CheckInSession, ParentSession: "s1", Trip: &TripReport{Detector: TripChurn, Detail: "d"}},
		"gate":    {Moment: CheckInGate, ParentSession: "s1", Findings: []CheckFinding{{Text: "f", Source: "review"}}},
		"dead":    {Moment: CheckInDead, ParentSession: "s1", Stop: "wall clock"},
	}
	for name, ask := range asks {
		t.Run(name, func(t *testing.T) {
			ask.Pace = &pace
			got := checkinStatement(&ask, []byte("the tail"), 7, 1.5, 2000)
			at := strings.Index(got, line)
			if at < 0 || at > strings.Index(got, "<<<SESSION-TAIL>>>") {
				t.Fatalf("statement lacks the pace line before the tail:\n%s", got)
			}
			p := pace
			p.Lines = -1
			ask.Pace = &p
			if got := checkinStatement(&ask, []byte("the tail"), 7, 1.5, 2000); !strings.Contains(got, unmeasured) {
				t.Fatalf("statement lacks the unmeasured wording:\n%s", got)
			}
			ask.Pace = nil
			if got := checkinStatement(&ask, []byte("the tail"), 7, 1.5, 2000); strings.Contains(got, "Pace of the card") {
				t.Fatalf("nil pace left text:\n%s", got)
			}
		})
	}
}

func TestPaceLineFloorsTheSpendLeftAtZero(t *testing.T) {
	got := Pace{Lines: 10, BoundLines: 300, SpentEUR: 5.5, BudgetEUR: 5, SpentMinutes: 1, LeftMinutes: 2, Attempt: 1, Sessions: 1}.Line()
	if !strings.Contains(got, "5.50 EUR spent, 0.00 left;") {
		t.Fatalf("line = %q", got)
	}
}

// A session past its deadline has no minutes left, not a negative count.
func TestPaceLineFloorsTheMinutesLeftAtZero(t *testing.T) {
	got := Pace{Lines: 10, BoundLines: 300, SpentEUR: 1, BudgetEUR: 5, SpentMinutes: 23, LeftMinutes: -3, Attempt: 1, Sessions: 1}.Line()
	if !strings.Contains(got, "23 minutes of agent time spent, 0 left;") {
		t.Fatalf("line = %q", got)
	}
}

func TestCheckinStatementOfASizeTripAsksWhetherTheRestFits(t *testing.T) {
	const question = "The size trip asks: will the rest of the card fit its bound, budget and time?"
	statement := func(detector TripKind) string {
		return checkinStatement(&CheckInAsk{Moment: CheckInSession, ParentSession: "s1", Replan: true,
			Trip: &TripReport{Detector: detector, Detail: "d"}}, []byte("the tail"), 7, 1.5, 2000)
	}
	if got := statement(TripSize); !strings.Contains(got, question) {
		t.Fatalf("size statement lacks the question:\n%s", got)
	}
	if got := statement(TripRepetition); strings.Contains(got, "The size trip asks") {
		t.Fatalf("repetition statement carries the size question:\n%s", got)
	}
}

func TestCheckinStatementOfAnAgentCutAsksWhetherTheCutHolds(t *testing.T) {
	const question = "The agent asks to cut the card. Answer replan if the cut holds. Answer continue, with its guidance, if the card should finish as one card.\n"
	statement := func(detector TripKind) string {
		return checkinStatement(&CheckInAsk{Moment: CheckInSession, ParentSession: "s1", Replan: true,
			Trip: &TripReport{Detector: detector, Detail: "the agent asks to cut the card: r. Its parts: 1. a; 2. b"}}, []byte("the tail"), 7, 1.5, 2000)
	}
	if got := statement(TripAgentCut); !strings.Contains(got, question) || !strings.Contains(got, "The detector agent_cut found: the agent asks to cut the card: r. Its parts: 1. a; 2. b.") {
		t.Fatalf("cut statement lacks the question or the ask:\n%s", got)
	}
	if got := statement(TripRepetition); strings.Contains(got, "The agent asks to cut") {
		t.Fatalf("repetition statement carries the cut's question:\n%s", got)
	}
}

// The session check-in offers replan only where the card can be cut: the
// rule after the human line, the persona's answer shape, and the parser
// all follow the ask's Replan.
func TestCheckinOffersReplanOnlyWhenTheCardCanBeCut(t *testing.T) {
	const rule = "replan: the session stops, its work is pushed and kept, and the planner cuts the card's remaining work into smaller cards, the first of which lands what the branch holds. guidance may name the parts.\n"
	statement := func(replan bool) string {
		return checkinStatement(&CheckInAsk{Moment: CheckInSession, ParentSession: "s1", Replan: replan,
			Trip: &TripReport{Detector: TripRepetition, Detail: "d"}}, []byte("the tail"), 7, 1.5, 2000)
	}
	if got := statement(true); !strings.Contains(got, "at most 2000 characters.\n"+rule) {
		t.Fatalf("a cuttable card's statement lacks the replan line right after the handover bound:\n%s", got)
	}
	if got := statement(false); strings.Contains(got, "replan:") {
		t.Fatalf("an uncuttable card's statement offers replan:\n%s", got)
	}
	enum := func(a *CheckInAsk) []string {
		return momentAnswerSchema(a)["properties"].(map[string]any)["decision"].(map[string]any)["enum"].([]string)
	}
	if got := enum(&CheckInAsk{Moment: CheckInSession, Replan: true}); !slices.Contains(got, CheckReplan) {
		t.Fatalf("a cuttable card's decisions %q lack replan", got)
	}
	if got := enum(&CheckInAsk{Moment: CheckInSession}); slices.Contains(got, CheckReplan) {
		t.Fatalf("an uncuttable card's decisions %q offer replan", got)
	}
	for _, moment := range []string{CheckInGate, CheckInDead} {
		if !slices.Equal(enum(&CheckInAsk{Moment: moment, Replan: true}), enum(&CheckInAsk{Moment: moment})) {
			t.Errorf("the %s decisions follow replan", moment)
		}
	}

	const answer = `{"decision":"replan","reason":"two packages left"}`
	a, err := parseCheckinAnswer(answer, &CheckInAsk{Moment: CheckInSession, ParentSession: "s1", Replan: true})
	if err != nil || a.Decision != CheckReplan || a.Reason != "two packages left" {
		t.Fatalf("replan offered = (%+v, %v), want it to parse with its reason", a, err)
	}
	if _, err := parseCheckinAnswer(answer, &CheckInAsk{Moment: CheckInSession, ParentSession: "s1"}); err == nil || err.Error() != `unknown decision "replan"; allowed: continue, handover, hand_up` {
		t.Fatalf("replan not offered = %v, want unknown decision", err)
	}
	if _, err := parseCheckinAnswer(`{"decision":"replan","reason":""}`, &CheckInAsk{Moment: CheckInSession, ParentSession: "s1", Replan: true}); err == nil || err.Error() != "a replan needs its reason" {
		t.Fatalf("replan without a reason = %v, want the missing reason named", err)
	}
}

// The session check-in offers close only where code measured that the
// session changed nothing (Close): the line after the handover bound, the
// answer's enum, and the parser follow it. An agent's request_close gets
// its question, or the word that the card cannot close.
func TestCheckinOffersCloseOnlyWhenTheSessionChangedNothing(t *testing.T) {
	const rule = "close: the session changed no file. Decide close when the card needs no change, because its fault is gone or its work is already on main. The session stops, and the card ends closed. Write the evidence in `reason`.\n"
	const asks = "The agent asks to close the card. Answer close if the record and the repository show that the card needs no change. Answer continue, with its guidance, if the card needs a change.\n"
	const refused = "The agent asks to close the card, but the session changed files, so the card cannot close. Answer continue, with its guidance.\n"
	statement := func(detector TripKind, close bool) string {
		return checkinStatement(&CheckInAsk{Moment: CheckInSession, ParentSession: "s1", Close: close,
			Trip: &TripReport{Detector: detector, Detail: "d"}}, []byte("the tail"), 7, 1.5, 2000)
	}
	if got := statement(TripRepetition, true); !strings.Contains(got, "at most 2000 characters.\n"+rule) || strings.Contains(got, "The agent asks to close") {
		t.Fatalf("an unchanged session's statement lacks the close line right after the handover bound, or asks:\n%s", got)
	}
	if got := statement(TripRepetition, false); strings.Contains(got, "close:") {
		t.Fatalf("a changed session's statement offers close:\n%s", got)
	}
	if got := statement(TripAgentClose, true); !strings.Contains(got, asks) || strings.Contains(got, refused) {
		t.Fatalf("an unchanged session's close ask lacks its question:\n%s", got)
	}
	if got := statement(TripAgentClose, false); !strings.Contains(got, refused) || strings.Contains(got, asks) {
		t.Fatalf("a changed session's close ask lacks the word that the card cannot close:\n%s", got)
	}
	enum := func(a *CheckInAsk) []string {
		return momentAnswerSchema(a)["properties"].(map[string]any)["decision"].(map[string]any)["enum"].([]string)
	}
	for _, tc := range []struct {
		ask  CheckInAsk
		want []string
	}{
		{CheckInAsk{Moment: CheckInSession, Close: true}, []string{"continue", "handover", "close", "hand_up"}},
		{CheckInAsk{Moment: CheckInSession, Close: true, Replan: true}, []string{"continue", "handover", "replan", "close", "hand_up"}},
		{CheckInAsk{Moment: CheckInSession}, []string{"continue", "handover", "hand_up"}},
		{CheckInAsk{Moment: CheckInDead, Close: true}, []string{"handover", "hand_up"}},
		{CheckInAsk{Moment: CheckInGate, Close: true}, []string{"handover", "reverify", "hand_up"}},
	} {
		if got := enum(&tc.ask); !slices.Equal(got, tc.want) {
			t.Errorf("%s with close %v, replan %v: decisions %q, want %q", tc.ask.Moment, tc.ask.Close, tc.ask.Replan, got, tc.want)
		}
	}

	const answer = `{"decision":"close","reason":"the gateway serves again since 04:09"}`
	a, err := parseCheckinAnswer(answer, &CheckInAsk{Moment: CheckInSession, ParentSession: "s1", Close: true})
	if err != nil || a.Decision != ActClose || a.Reason != "the gateway serves again since 04:09" {
		t.Fatalf("close offered = (%+v, %v), want it to parse with its reason", a, err)
	}
	if _, err := parseCheckinAnswer(answer, &CheckInAsk{Moment: CheckInSession, ParentSession: "s1"}); err == nil || err.Error() != `unknown decision "close"; allowed: continue, handover, hand_up` {
		t.Fatalf("close not offered = %v, want unknown decision", err)
	}
	if _, err := parseCheckinAnswer(`{"decision":"close","reason":" "}`, &CheckInAsk{Moment: CheckInSession, ParentSession: "s1", Close: true}); err == nil || err.Error() != "a close needs its reason" {
		t.Fatalf("close without a reason = %v, want the missing reason named", err)
	}
}

// The size trip's question has the card's own answer: replan when the rest
// will not fit, and the wrap-up instruction riding the continue.
func TestSizeTripAsksForReplanWhenItWillNotFit(t *testing.T) {
	const question = "The size trip asks: will the rest of the card fit its bound, budget and time? Answer continue if it will, with guidance if the agent should wrap up. Answer replan if it will not."
	statement := func(replan bool) string {
		return checkinStatement(&CheckInAsk{Moment: CheckInSession, ParentSession: "s1", Replan: replan,
			Trip: &TripReport{Detector: TripSize, Detail: "d"}}, []byte("the tail"), 7, 1.5, 2000)
	}
	if got := statement(true); !strings.Contains(got, question) {
		t.Fatalf("size statement lacks the replan question:\n%s", got)
	}
	got := statement(false)
	if !strings.Contains(got, "with guidance if the agent should wrap up.\n") || strings.Contains(got, "Answer replan") {
		t.Fatalf("size statement of a card that cannot be cut offers replan:\n%s", got)
	}
}

// A malformed answer in the answer tool's arguments reaches the parser as
// text: one repair round, last call or not, then the human, never the
// silent handover of a refused call.
func TestCheckinGatewayTruncatedAnswerArgumentsGetTheRepairRound(t *testing.T) {
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, raw)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":null,"tool_calls":[{"function":{"name":"answer","arguments":"{\"decision\":\"handover\",\"handover\":\"go"}}]}}],"usage":{"cost":0.01}}`))
	}))
	defer srv.Close()
	ask := &CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-1", Trip: &TripReport{Detector: TripRepetition}}
	for _, callsLeft := range []int{1, 12} {
		bodies = nil
		out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, &checkinGateway{URL: srv.URL, Token: "b"}, scriptedTools{}, callsLeft, 1.5, 1, 2000, time.Hour)
		if out.Decision != RungHandUp || !strings.HasPrefix(out.Reason, "check-in answer unreadable: ") {
			t.Fatalf("callsLeft %d: outcome = %+v, want the human with the unreadable answer", callsLeft, out)
		}
		if len(bodies) != 2 {
			t.Fatalf("callsLeft %d: %d calls, want 2 (one repair round, past the cap too)", callsLeft, len(bodies))
		}
	}
}

// An answer cut at its limit (finish_reason length) is unreadable for that cause. The repair round
// tells the model so, and a second cut sends the check-in to the human naming the cause and the limit.
func TestCheckinGatewayCutAnswerNamesItsLimit(t *testing.T) {
	var inputs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		inputs = append(inputs, body.Messages[1].Content)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(gateway.HeaderOutputLimit, "24576")
		w.Write([]byte(`{"choices":[{"message":{"content":null,"tool_calls":[{"function":{"name":"answer","arguments":"{\"decision\":\"hand"}}]},"finish_reason":"length"}]}`))
	}))
	defer srv.Close()
	ask := &CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-1", Trip: &TripReport{Detector: TripRepetition}}
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, &checkinGateway{URL: srv.URL, Token: "b"}, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
	const cause = "the model used its whole answer limit of 24576 tokens before it answered"
	if out.Decision != RungHandUp || out.ReasonKind != CheckUnreadable || out.Reason != "check-in answer unreadable: "+cause {
		t.Fatalf("outcome = %+v, want the human with the cut named", out)
	}
	if len(inputs) != 2 || !strings.Contains(inputs[1], "Your last answer was unreadable: "+cause+".") {
		t.Fatalf("%d calls, the repair input %q; want one repair round that names the cut", len(inputs), inputs)
	}
}

// The check-in names no output limit: the gateway holds the call at the
// alias's whole limit, which leaves a reasoning model room to think and
// then answer.
func TestCheckinGatewayPostsNoOutputLimit(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"hi"}}]}`))
	}))
	defer srv.Close()
	g := &checkinGateway{URL: srv.URL, Token: "b"}
	if _, err := g.Call(context.Background(), "t-1", "checkin", CheckinRequest{System: "s", Input: "i", ToolChoice: ForcedToolChoice(CheckinAnswerTool)}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"max_tokens", "max_completion_tokens"} {
		if _, ok := body[k]; ok {
			t.Errorf("the check-in call posts %s, which would cap the reasoning", k)
		}
	}
}

// A malformed call of an evidence tool comes back to the model as that
// tool's error, scrubbed, and the next call within the cap can correct it.
func TestCheckinGatewayMalformedEvidenceCallIsAToolError(t *testing.T) {
	var inputs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		inputs = append(inputs, body.Messages[1].Content)
		w.Header().Set("Content-Type", "application/json")
		if len(inputs) == 1 {
			w.Write([]byte(`{"choices":[{"message":{"content":null,"tool_calls":[{"function":{"name":"read_file","arguments":"{\"path\":\"https://user:pass@host/x Authorization: Bearer abcdef123456789"}}]}}]}`))
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":null,"tool_calls":[{"function":{"name":"answer","arguments":"{\"decision\":\"handover\",\"handover\":\"start from the failing test\"}"}}]}}]}`))
	}))
	defer srv.Close()
	ask := &CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-1", Trip: &TripReport{Detector: TripRepetition}}
	out := assemble(&runnerBase{}).runCheckin(context.Background(), "t-1", "checkin", ask, nil, &checkinGateway{URL: srv.URL, Token: "b"}, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
	if out.Decision != CheckHandover || out.Handover != "start from the failing test" {
		t.Fatalf("outcome = %+v reason %q, want the answer after the corrected call", out, out.Record.Reason)
	}
	if len(inputs) != 2 {
		t.Fatalf("%d calls, want 2", len(inputs))
	}
	in := inputs[1]
	if !strings.Contains(in, "tool read_file") || !strings.Contains(in, "tool error: the arguments are not one JSON object") ||
		!strings.Contains(in, "call read_file again with one JSON object of its parameters: path (required)") {
		t.Errorf("the second call lacks the tool error:\n%s", in)
	}
	for _, leak := range []string{"user:pass", "abcdef123456789"} {
		if strings.Contains(in, leak) {
			t.Errorf("the tool error leaks %q", leak)
		}
	}
}

// The excerpt of a malformed call is scrubbed before it is cut, so a secret
// that straddles the cut leaves no part of itself behind; the record keeps
// the scrubbed excerpt as the call's arguments.
func TestCheckinMalformedCallExcerptIsScrubbedBeforeItIsCut(t *testing.T) {
	const token = "a1b2c3d4e5f6g7h8i9j0k1l2m3n4o5p6q7r8s9t0"
	raw := `{"path":"` + strings.Repeat("x ", 90) + token
	if i := strings.Index(raw, token); i >= 200 || i+len(token) <= 200 {
		t.Fatalf("the token sits at %d..%d, want it across byte 200", i, i+len(token))
	}
	ask := &CheckInAsk{Moment: CheckInSession, ParentSession: "s-live-1", Trip: &TripReport{Detector: TripRepetition}}
	chat := &scriptedChat{answers: []CheckinResponse{
		{ToolName: "read_file", ToolErr: "unexpected end of JSON input", ToolRaw: raw},
		{ToolName: CheckinAnswerTool, ToolArgs: map[string]any{"decision": "handover", "handover": "n"}},
	}}
	r := assemble(&runnerBase{Scrub: redact.New()})
	out := r.runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, scriptedTools{}, 12, 1.5, 1, 2000, time.Hour)
	if out.Decision != CheckHandover {
		t.Fatalf("outcome = %+v", out)
	}
	if in := chat.gots[1].Input; strings.Contains(in, token[:10]) || !strings.Contains(in, "[redacted]") {
		t.Errorf("the second call holds part of the token or no mask:\n%s", in)
	}
	var args string
	for _, c := range out.Record.Calls {
		if c.Name == "read_file" {
			args = c.Args
		}
	}
	if args == "" || strings.Contains(args, token[:10]) {
		t.Errorf("the record's args = %q, want the scrubbed excerpt", args)
	}
}

// The pace's left is the room of a session, the gate reserve held out:
// 5.00 - 3.10 - 0.40 = 1.50.
func TestPaceLineHoldsTheReserveOut(t *testing.T) {
	got := Pace{Lines: 10, BoundLines: 300, SpentEUR: 3.1, BudgetEUR: 5, ReserveEUR: 0.4, SpentMinutes: 1, LeftMinutes: 2, Attempt: 1, Sessions: 1}.Line()
	if want := "Pace of the card: 10 changed lines so far against its bound of 300; 3.10 EUR spent, 1.50 left; 1 minutes of agent time spent, 2 left; session 1 of 1."; got != want {
		t.Fatalf("Line = %q, want %q", got, want)
	}
}

// The cost block and the pace read the same room: budget 5.00 with 1.80
// settled and 0.40 held leaves 2.80, the 0.40 reserve leaves 2.40 for a
// session, and the block names the reserve.
func TestCostStateAndPaceAgreeOnTheSessionRoom(t *testing.T) {
	store := newFakeStore()
	task := Task{ID: "t1", Status: "running", Track: "direct", BudgetEUR: 5, SpentEUR: 1.8, HeldEUR: 0.4}
	if err := store.CreateTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	r := assemble(&runnerBase{store: store})
	c := r.costState(context.Background(), task, 0.4)
	if c.RemainingEUR != 2.4 || c.ReserveEUR != 0.4 || c.SpentEUR != 1.8 || c.HeldEUR != 0.4 {
		t.Fatalf("cost block = %+v, want remaining 2.40 with reserve 0.40, spent 1.80 and held 0.40", c)
	}
	pace := Pace{Lines: -1, SpentEUR: task.EnforcedSpent(), BudgetEUR: 5, ReserveEUR: 0.4}
	if !strings.Contains(pace.Line(), "2.20 EUR spent, 2.40 left;") {
		t.Fatalf("pace = %q, want 2.40 left", pace.Line())
	}
}

// A finding the review worded anew, named by the check-in as a repeat, counts the earlier finding's
// verdicts as its own priors. Enough earlier confirmations hand it to the human, and the verdict keeps the repeated id.
func TestCheckinAnswerRepeatsCountTowardTheBound(t *testing.T) {
	const earlier = "0123456789ab"
	ask := &CheckInAsk{Moment: CheckInGate,
		Findings: []CheckFinding{{Text: "the guard drops the row", Source: "review"}},
		Priors:   []PriorFinding{{ID: earlier, Text: "notRunRow skips the audit row", Confirmed: 2}}}
	answer := func(repeats string) string {
		return `{"findings":[{"id":"f1","verdict":"confirmed","evidence":{"kind":"line","path":"workflow_stages.go","line":776,"ref":"head"},"repeats":"` + repeats + `"}],"decision":"handover","handover":"fix it"}`
	}
	a, err := parseCheckinAnswer(answer(strings.ToUpper(earlier)), ask)
	if err != nil {
		t.Fatal(err)
	}
	out := checkinOutcome(&CheckInRecord{}, ask, a, 2000, 2)
	if out.Decision != RungHandUp || out.Reason != "confirmed 2 times" || out.Verdicts["the guard drops the row"].Repeats != earlier {
		t.Fatalf("outcome = %+v, want the human at two confirmations and the verdict keeping the id it repeats", out)
	}
	plain, err := parseCheckinAnswer(strings.Replace(answer(""), `,"repeats":""`, "", 1), ask)
	if err != nil {
		t.Fatal(err)
	}
	if out := checkinOutcome(&CheckInRecord{}, ask, plain, 2000, 2); out.Decision != CheckHandover {
		t.Fatalf("without repeats: decision %q, want the handover as answered", out.Decision)
	}
}

// An id that is none of the earlier findings' is refused with the ids the
// answer may use, so the check-in corrects itself.
func TestCheckinAnswerRepeatsRefusesAnUnknownID(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: "x"}},
		Priors: []PriorFinding{{ID: "0123456789ab", Text: "old"}, {ID: "ba9876543210", Text: "older"}}}
	_, err := parseCheckinAnswer(`{"findings":[{"id":"f1","verdict":"confirmed","repeats":"ffffffffffff"}],"decision":"handover","handover":"n"}`, ask)
	if err == nil || err.Error() != `unknown repeats "ffffffffffff"; earlier findings you may name: 0123456789ab, ba9876543210` {
		t.Fatalf("err = %v, want the unknown id and the ids it may use", err)
	}
	ask.Priors = nil
	_, err = parseCheckinAnswer(`{"findings":[{"id":"f1","verdict":"confirmed","repeats":"0123456789ab"}],"decision":"handover","handover":"n"}`, ask)
	if err == nil || !strings.Contains(err.Error(), "there are no earlier findings") {
		t.Fatalf("err = %v, want the absence of earlier findings said", err)
	}
}

// The statement lists the earlier findings with their ids and counts.
func TestCheckinStatementListsEarlierFindings(t *testing.T) {
	ask := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: "x", Source: "review"}},
		Priors: []PriorFinding{{ID: "0123456789ab", Text: "old finding", Confirmed: 2, Dropped: 1}}}
	if s := checkinStatement(ask, nil, 5, 1, 2000); !strings.Contains(s, "Earlier findings, judged before:\n0123456789ab: old finding (confirmed 2, dropped 1)\n") {
		t.Fatalf("statement lacks the earlier findings:\n%s", s)
	}
}

// The answer tool offers repeats only when the statement lists earlier
// findings, as an enum of their ids: with none listed, the field is absent.
func TestMomentAnswerSchemaOffersRepeatsOnlyWithPriors(t *testing.T) {
	item := func(ask *CheckInAsk) map[string]any {
		findings := momentAnswerSchema(ask)["properties"].(map[string]any)["findings"].(map[string]any)
		return findings["items"].(map[string]any)["properties"].(map[string]any)
	}
	if _, ok := item(&CheckInAsk{Moment: CheckInGate})["repeats"]; ok {
		t.Fatal("repeats is offered with no earlier findings")
	}
	got := item(&CheckInAsk{Moment: CheckInGate, Priors: []PriorFinding{{ID: "aaaaaaaaaaaa"}, {ID: "bbbbbbbbbbbb"}}})["repeats"].(map[string]any)
	if !reflect.DeepEqual(got["enum"], []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"}) {
		t.Fatalf("repeats = %v, want the enum of the listed ids", got)
	}
}

// Each moment's answer schema takes its decision enum from the rungs' one action list: the names
// Offered gives for the moment's facts plus hand_up, and none of the moments' own old names.
func TestMomentAnswerSchemaEnumsAreOfferedsNamesForTheFacts(t *testing.T) {
	running := CaseFacts{Running: true}
	stopped := CaseFacts{Attempts: 1, SessionCap: 3, AgentTimeS: 60, AgentTimeCapS: 3600, SessionLeastS: 600, LeftEUR: 5, FloorEUR: 1}
	cuttable := CaseFacts{Plan: "p"}
	head := CaseFacts{PROpen: true, Head: "c1"}
	for _, tc := range []struct {
		name  string
		ask   *CheckInAsk
		want  []string
		facts map[string]CaseFacts
	}{
		{"session cuttable", &CheckInAsk{Moment: CheckInSession, ParentSession: "s-1", Replan: true},
			[]string{ActContinue, CheckHandover, CheckReplan, RungHandUp},
			map[string]CaseFacts{ActContinue: running, CheckHandover: stopped, CheckReplan: cuttable}},
		{"session uncut", &CheckInAsk{Moment: CheckInSession, ParentSession: "s-1"},
			[]string{ActContinue, CheckHandover, RungHandUp},
			map[string]CaseFacts{ActContinue: running, CheckHandover: stopped}},
		{"gate with findings", &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: "f", Source: "review"}}},
			[]string{CheckHandover, ActReverify, RungHandUp},
			map[string]CaseFacts{CheckHandover: stopped, ActReverify: head}},
		{"dead", &CheckInAsk{Moment: CheckInDead, ParentSession: "s-2"},
			[]string{CheckHandover, RungHandUp},
			map[string]CaseFacts{CheckHandover: stopped}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			props := momentAnswerSchema(tc.ask)["properties"].(map[string]any)
			got := props["decision"].(map[string]any)["enum"].([]string)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("the decision enum = %v, want %v", got, tc.want)
			}
			for _, old := range []string{"message", "human", "dropped_all"} {
				if slices.Contains(got, old) {
					t.Errorf("the enum offers the moment's old decision %q", old)
				}
			}
			for _, decision := range tc.want {
				if decision == RungHandUp {
					continue
				}
				if f, ok := tc.facts[decision]; !ok || !slices.Contains(offeredNames(f, 1), decision) {
					t.Errorf("decision %q is not one of the names Offered lists for the rungs on the moment's facts", decision)
				}
			}
		})
	}
}

// Each moment's answer schema enum equals the names Offered lists for the moment's facts, plus hand_up
// below them, in the action table's order. The want list is read off the table itself.
func TestMomentAnswerSchemaEnumsEqualOfferedsNamesForTheFactsPlusHandUp(t *testing.T) {
	running := CaseFacts{Running: true}
	stopped := CaseFacts{Attempts: 1, SessionCap: 3, AgentTimeS: 60, AgentTimeCapS: 3600, SessionLeastS: 600, LeftEUR: 5, FloorEUR: 1}
	cuttable := CaseFacts{Plan: "p"}
	head := CaseFacts{PROpen: true, Head: "c1"}
	for _, tc := range []struct {
		name  string
		ask   *CheckInAsk
		facts map[string]CaseFacts
	}{
		{"session under the cut", &CheckInAsk{Moment: CheckInSession, ParentSession: "s-1", Replan: true},
			map[string]CaseFacts{ActContinue: running, CheckHandover: stopped, CheckReplan: cuttable}},
		{"session past the cut", &CheckInAsk{Moment: CheckInSession, ParentSession: "s-1"},
			map[string]CaseFacts{ActContinue: running, CheckHandover: stopped}},
		{"gate with findings", &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: "f", Source: "review"}}},
			map[string]CaseFacts{CheckHandover: stopped, ActReverify: head}},
		{"dead", &CheckInAsk{Moment: CheckInDead, ParentSession: "s-2"},
			map[string]CaseFacts{CheckHandover: stopped}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			props := momentAnswerSchema(tc.ask)["properties"].(map[string]any)
			got, ok := props["decision"].(map[string]any)["enum"].([]string)
			if !ok {
				t.Fatalf("the decision part holds no enum of strings: %v", props["decision"])
			}
			var want []string
			for _, a := range Actions {
				f, named := tc.facts[a.Name]
				if !named || !slices.Contains(offeredNames(f, 1), a.Name) {
					continue
				}
				want = append(want, a.Name)
			}
			if len(want) != len(tc.facts) {
				t.Fatalf("the facts offer %v of the moment's %d decisions: the facts under which the rungs take them are wrong", want, len(tc.facts))
			}
			want = append(want, RungHandUp)
			if !slices.Equal(got, want) {
				t.Fatalf("the decision enum = %v, want Offered's names for the moment's facts plus hand_up: %v", got, want)
			}
		})
	}
}

// The worker's bound on one tool sits under the runner's, so the worker's
// refusal, which names the next step, arrives before the runner's deadline.
func TestCheckinToolBoundsNestWorkerUnderRunner(t *testing.T) {
	if !(harness.CheckinToolTimeout < checkinToolTimeout) {
		t.Fatalf("worker bound %s is not under the runner's %s", harness.CheckinToolTimeout, checkinToolTimeout)
	}
}

// A run restarted from the timeline keeps the claim results of each review:
// the dropped findings with their evidence, the unsettled claims and the
// upheld runs ride the review's timeline row.
func TestStageMemoryKeepsTheReviewsClaimResults(t *testing.T) {
	tl := `{"step":"model_review","verdict":"concerns","summary":"s","findings":["a"],"round":1,` +
		`"dropped":[{"finding":"c","kind":"test_outcome","symbol":"TestC","evidence":"ev"}],"unsettled":["u"],"upheld":["a: run"]}`
	var st RunState
	stageMemoryOf([]byte(tl), &st)
	want := Review{Verdict: "concerns", Summary: "s", Findings: []string{"a"},
		Dropped: []Dropped{{Finding: "c", Kind: "test_outcome", Symbol: "TestC", Evidence: "ev"}}, Unsettled: []string{"u"}, Upheld: []string{"a: run"}}
	if len(st.Reviews) != 1 || !reflect.DeepEqual(st.Reviews[0], want) {
		t.Fatalf("reviews = %+v, want %+v", st.Reviews, want)
	}
}

// lineSentence is the first sentence of the line form.
const lineSentence = "This text is one short line or one short paragraph that a human reads on a card."

// Each moment's prompt carries no form: a hand up's reason is the answer's
// field, and the line form's text no human reads.
func TestCheckinCarriesNoForm(t *testing.T) {
	for _, moment := range []string{CheckInGate, CheckInSession, CheckInDead} {
		if text := testPrompt(t, checkinPromptStep(moment), nil).Text(); strings.Contains(text, lineSentence) {
			t.Errorf("the %s prompt carries a form:\n%s", moment, text)
		}
	}
}

// The case check-in carries the line form.
func TestCaseCheckinCarriesTheLineForm(t *testing.T) {
	if text := testPrompt(t, "case-checkin", nil).Text(); !strings.Contains(text, lineSentence) {
		t.Errorf("the case check-in's prompt does not carry the line form:\n%s", text)
	}
}

// No prompt and no statement of a check-in lists its tools: their
// descriptions ride in the same call.
func TestNoCheckinToolsLine(t *testing.T) {
	texts := map[string]string{"case-checkin": testPrompt(t, "case-checkin", nil).Text()}
	for _, ask := range []*CheckInAsk{
		{Moment: CheckInGate, Findings: []CheckFinding{{Text: "f", Source: "review"}}},
		{Moment: CheckInSession, Trip: &TripReport{Detector: TripSize, Detail: "d"}, Replan: true},
		{Moment: CheckInDead, Stop: "wall clock"},
	} {
		texts[ask.Moment+" prompt"] = testPrompt(t, checkinPromptStep(ask.Moment), nil).Text()
		texts[ask.Moment+" statement"] = checkinStatement(ask, nil, 3, 1, 500)
	}
	for name, text := range texts {
		if strings.Contains(text, "Your tools:") {
			t.Errorf("the %s lists its tools:\n%s", name, text)
		}
	}
}

// The answer tool's schema carries the decision's meanings, which the
// persona spelled before, each description in 35 words or fewer.
func TestMomentAnswerSchemaDescribesTheDecision(t *testing.T) {
	props := momentAnswerSchema(&CheckInAsk{Moment: CheckInSession})["properties"].(map[string]any)
	decision, _ := props["decision"].(map[string]any)["description"].(string)
	for _, name := range []string{"continue:", "handover:", "hand_up:"} {
		if !strings.Contains(decision, name) {
			t.Errorf("the decision's description %q lacks %s", decision, name)
		}
	}
	for _, ask := range []*CheckInAsk{{Moment: CheckInDead}, {Moment: CheckInGate}} {
		d, _ := momentAnswerSchema(ask)["properties"].(map[string]any)["decision"].(map[string]any)["description"].(string)
		if strings.Contains(d, "continue") || !strings.Contains(d, "handover:") || !strings.Contains(d, "hand_up:") {
			t.Errorf("the %s decision's description %q must name handover and hand_up and not continue", ask.Moment, d)
		}
	}
	for _, field := range []string{"decision", "reason_kind", "reason", "handover", "guidance"} {
		d, _ := props[field].(map[string]any)["description"].(string)
		if n := len(strings.Fields(d)); n == 0 || n > 35 {
			t.Errorf("the %s description holds %d words, want 1 to 35: %q", field, n, d)
		}
	}
}

// A check-in's paragraph spells no answer as JSON: it names the answer's
// fields, and the schema carries their shape.
func TestCheckinPersonaCarriesNoShape(t *testing.T) {
	for _, step := range []string{"checkin-gate", "checkin-session", "checkin-dead", "case-checkin"} {
		p := testPrompt(t, step, nil)
		if p.Parts().Paragraph == 0 {
			t.Errorf("step %s has no paragraph", step)
		}
		if text := p.Text(); strings.Contains(text, `"decision":`) {
			t.Errorf("step %s spells the answer's shape:\n%s", step, text)
		}
	}
}
