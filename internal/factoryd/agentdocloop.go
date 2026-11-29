package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// The loop's seven modes are one session shape — the same brief builder, the
// same sandbox facts, the same markers — with the guide swapped: a coding
// session works, the five report sessions read, the responder answers a
// writer. Each mode is one page of the map; these fixtures build the brief
// each mode's session really reads, and the capture drives the real
// opencode loop on it.

// AgentDocLoopIDs are the loop's six modes.
func AgentDocLoopIDs() []string {
	return []string{"coding", "screening", "repo-map", "planner", "prover", "message-responder"}
}

// AgentDocOpencodeVersion names the pinned harness the loop's captures
// ran on; it is the provenance of every wire part that is opencode's own.
// It is upstream-files.txt's opencode line, the harness the sandbox image
// runs.
var AgentDocOpencodeVersion = "opencode " + strings.TrimPrefix(pins.FileOf("opencode").Version, "v")

// agentDocLoopRepo is the fixture task's repository: a project that is
// no factory repository — no source names one — and says so, so the
// page's repository line labels itself fixture.
const agentDocLoopRepo = "fixture/project"

// agentDocLoopTag is the markers' tag the captures script; a scripted tag
// is what makes the loop's user turn locatable at all.
const agentDocLoopTag = "agentdoc1"

// agentDocLoopAgents is the fixture repository's AGENTS.md: the rules the
// harness reads off the working tree into the system prompt. Fixture
// words, read the way the real ones are.
const agentDocLoopAgents = `Rules of this repository:

- Go code is formatted with gofmt and vetted with go vet; a change that
  fails either is not done.
- Every behaviour change carries a test that failed first.
- Keep commits small; the factory pushes them as they are.
`

// agentDocLoopClass is the policy class the mode's session runs as.
func agentDocLoopClass(id string) string {
	switch id {
	case "screening":
		return "analyzer"
	case "repo-map", "planner":
		return "planner"
	case "prover":
		return policy.ClassProver
	}
	return "coder"
}

// agentDocLoopMap is the repository map the map step's session starts
// from: the worker's map of the fixture repository's root.
var agentDocLoopMap = RepoMap(fstest.MapFS{
	"AGENTS.md":           {Data: []byte(agentDocLoopAgents)},
	"go.mod":              {Data: []byte("module fixture.example/project\n")},
	"internal/store/a.go": {Data: []byte("// Package store keeps the counter's rows.\npackage store\n")},
}, []string{"."})

// agentDocLoopPosters is the fixture issue's 21 author answers as the
// worker's environment carries them: the real envFit cap keeps the newest
// 20 and leaves the note the brief says — the LEFT_OUT state, produced by
// the code that produces it live.
func agentDocLoopPosters() (kept []string, notes []string) {
	answers := make([]string, 21)
	for i := range answers {
		answers[i] = fmt.Sprintf("answer %d: the counter skips the rows the nightly job requeues; the log's last line names them", i+1)
	}
	var f envFit
	raw := f.list("POSTER_INFO", answers, maxCarriedAnswers, true, "oldest", "answers of the issue's author")
	if err := json.Unmarshal([]byte(raw), &kept); err != nil {
		panic(err) // f.list's own marshal always parses
	}
	return kept, f.notes
}

// agentDocLoopBrief is the fixture task's brief as the mode's session
// reads it: the direct fixture's task — the same outside issue on the same
// repository — with what a loop session carries: the class's tools,
// factoryd's facts, the mode's guide. The coding session follows one the
// platform ended, so its findings hold the platform's line.
func agentDocLoopBrief(id string, v policy.Version) harness.TaskBrief {
	b := agentDocObjective()
	b.Step = id
	switch id {
	case "message-responder":
		b.Step = "coding"
	case "planner":
		b.Step = stepPlanReplan
	}
	b.IssueURL = "https://git.example/owner/name/issues/7"
	b.Repository = agentDocLoopRepo
	b.Tools = prompts.Offered(b.Step, v.Document.Tools([]string{agentDocLoopClass(id)}, false))
	b.PosterInfo, b.LeftOut = agentDocLoopPosters()
	if id == "coding" || id == "message-responder" {
		b.Facts = SessionFacts{BudgetEUR: 5, SpentEUR: 1.25, ReserveEUR: v.Document.Limits.GateReserve(), TimeLeft: 97 * time.Minute,
			Attempt: 2, Sessions: 3, Size: "medium", LargeLines: v.Document.Risk.LargeLines}.Line()
	} else {
		b.Facts = SessionFacts{BudgetEUR: 5, ReserveEUR: v.Document.Limits.GateReserve(), TimeLeft: 29 * time.Minute}.Line()
	}
	switch id {
	case "coding":
		b.Findings = agentDocDeathLines()
	case "screening":
		b.ReportMode = true
	case "repo-map":
		b.ReportMode, b.Map = true, agentDocLoopMap
	case "planner":
		b.ReportMode, b.Report = true, planGuide(stepPlanReplan, policy.PlanShape{MinCards: 1, MaxCards: 20}, nil, "")
	case "prover":
		b.ReportMode, b.Report = true, proverGuide(agentDocPlan(), []PlanProof{{Idx: 1, ID: "h1", Origin: ProofOriginHoldout,
			Claim: "The counter counts a row the query skips twice.", Inputs: "a table with two skipped rows", Expected: "a count of 2", State: ProofOkayed}}, nil)
	}
	return b
}

// agentDocDeathLines are the lines a coding session reads about the session
// before it, which the node's memory guard killed: GateLines on a fixture
// record.
func agentDocDeathLines() []string {
	return GateLines(DeathRecord{Class: DeathPlatform, Rule: RuleGuardKill, Node: "sf-2", At: time.Date(2026, 11, 21, 14, 2, 0, 0, time.UTC)}, "abc1234", true)
}

// agentDocLoopSpans tiles the mode's brief — the session's first user
// turn — with the builders that render it, every byte claiming one
// provenance. The card's brief claims its builder, CardBrief.AgentText,
// and its author's answers claim fixture: they are the card's own data,
// not the factory's words. A briefText that drifts fails to locate, which
// is the rot signal the map runs on.
func agentDocLoopSpans(id string, b harness.TaskBrief, tag string) []agentdoc.Span {
	b = InboundBrief(b)
	open, closing := "<<<ISSUE-"+tag, "ISSUE-"+tag+">>>"
	popen, pclose := "<<<POSTER-"+tag, "POSTER-"+tag+">>>"
	var notes strings.Builder
	for _, n := range b.LeftOut {
		fmt.Fprintf(&notes, "- %s\n", n)
	}
	var posters strings.Builder
	for _, p := range b.PosterInfo {
		fmt.Fprintf(&posters, "\n%s\n%s\n%s", popen, p, pclose)
	}
	standing := standingLine(b, open, closing, popen, pclose)
	guide, symbol := b.Report, "codingFacts"
	if id == "coding" || id == "message-responder" {
		guide = codingFacts(b)
	} else {
		symbol = map[string]string{
			"planner": "planGuide",
			"prover":  "proverGuide",
		}[id]
	}
	s := []agentdoc.Span{}
	if len(b.LeftOut) > 0 {
		s = append(s, agentdoc.Span{Name: "what the bounds left out", Symbol: "briefText", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: "factoryd left out what is past this brief's bounds; the issue and the card keep it:\n" + notes.String() + "\n"})
	}
	s = append(s, []agentdoc.Span{
		{Name: "the repository line", Symbol: "briefText", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: fmt.Sprintf("Repository: %s at %s\n", b.Repository, b.SHA)},
		{Name: "the session's facts", Symbol: "SessionFacts.Line", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: b.Facts + "\n"},
		{Name: "the sandbox facts", Symbol: "SandboxFacts", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser,
			Text: SandboxFacts(b.Image) + "\n"},
		{Name: "the author's standing", Symbol: "briefText", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: standing},
		{Name: "the brief's opening marker", Symbol: "briefText", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser,
			Text: "\n" + open + "\n"},
		{Name: "the card's brief", Symbol: "CardBrief.AgentText", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: b.Objective},
		{Name: "the brief's closing marker", Symbol: "briefText", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser,
			Text: "\n" + closing},
	}...)
	if b.IssueURL != "" {
		s = append(s, agentdoc.Span{Name: "the issue link", Symbol: "briefText", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: fmt.Sprintf("Issue: %s\n", b.IssueURL)})
	}
	if len(b.PosterInfo) > 0 {
		s = append(s,
			agentdoc.Span{Name: "the poster heading", Symbol: "briefText", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser,
				Text: "\n\nPoster information (oldest first):"},
			agentdoc.Span{Name: "the author's answers", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true,
				Text: posters.String()})
	}
	if len(b.Findings) > 0 {
		var lines strings.Builder
		for _, f := range b.Findings {
			fmt.Fprintf(&lines, "\n- %s", f)
		}
		s = append(s, agentdoc.Span{Name: "the findings", Symbol: "briefText", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: "\nFindings from earlier attempts:" + lines.String() + "\nEnd the session with one line per finding above: fixed, disputed with the reason, or open."})
	}
	if id == "coding" {
		for _, l := range b.Findings {
			s = append(s, agentdoc.Span{Name: "the line on how the session before ended", Symbol: "GateLines", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: l})
		}
	}
	if b.Map != "" {
		s = append(s, agentdoc.Span{Name: "the repository map", Symbol: "RepoMap", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true, Text: "\n\n" + b.Map})
	}
	if len(b.Tools) > 0 {
		s = append(s, agentdoc.Span{Name: "the tools line", Symbol: "toolsLine", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser,
			Text: "\n\n" + toolsLine + strings.Repeat("\n", min(len(guide), 1))})
	}
	if guide == "" {
		return s
	}
	return append(s, agentdoc.Span{Name: "the guide", Symbol: symbol, Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, Text: guide})
}

// agentDocLoopMessageText is the fixture writer's words: what the runner's
// composer wraps before the harness carries them into the session.
const agentDocLoopMessageText = "The counter fix reads well. Carry the skipped-row line into the release note before you end."

// agentDocLoopMessage is the responder fixture's second user turn: a
// writer's first message into the running coding session, the guide and
// the chat form over it, as the session reads them the first time — the
// runner's own composer, fixture words.
func agentDocLoopMessage() (prompts.Prompt, []agentdoc.Span, error) {
	p, err := prompts.Build("message-responder", sessionMessage("fixture-writer", agentDocLoopMessageText))
	if err != nil {
		return p, nil, err
	}
	return p, []agentdoc.Span{
		{Name: "the guide and the chat form", Symbol: "prompts.Build", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser,
			Text: p.Standing() + "\n\n"},
		{Name: "the speaker", Symbol: "sessionMessage", Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceUser, PerCard: true,
			Text: strings.TrimSuffix(p.Facts(), agentDocLoopMessageText)},
		{Name: "the writer's message", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: agentDocLoopMessageText},
	}, nil
}

// agentDocLoopWireSpans reads the wire parts of the recorded body: the
// system prompt split around the session step's standing text, which
// replaces the harness's preamble, and the repository's AGENTS.md when the
// step's profile loads it (agents; a step that does not must hold none),
// the scripted turns that follow the brief, and the offered tools —
// opencode's own built-ins beside the gateway's MCP ones. The page shows
// the wire, never a reconstruction.
func agentDocLoopWireSpans(b agentdoc.Body, standing string, agents bool) ([]agentdoc.Span, error) {
	var spans []agentdoc.Span
	for _, m := range b.Messages {
		if m.Role != "system" {
			continue
		}
		sys := loopText(m)
		i := strings.Index(sys, agentDocLoopAgents)
		switch {
		case agents && i < 0:
			return nil, errors.New("the system prompt holds no AGENTS.md")
		case !agents && i >= 0:
			return nil, errors.New("the system prompt holds the repository's AGENTS.md, which the step's profile does not load")
		case !agents:
			i = len(sys)
		}
		pre := sys[:i]
		j := strings.Index(pre, standing)
		if j < 0 {
			return nil, errors.New("the system prompt holds no standing text of the session's step")
		}
		if lead := pre[:j]; lead != "" {
			spans = append(spans, agentdoc.Span{Name: "the harness's lead", Symbol: AgentDocOpencodeVersion,
				Kind: agentdoc.KindHarness, Place: agentdoc.PlaceSystem, Text: lead})
		}
		spans = append(spans, agentdoc.Span{Name: "the profile's texts", Symbol: "prompts.Build",
			Kind: agentdoc.KindBuilder, Place: agentdoc.PlaceSystem, Text: standing})
		if env := pre[j+len(standing):]; env != "" {
			spans = append(spans, agentdoc.Span{Name: "the harness's environment", Symbol: AgentDocOpencodeVersion,
				Kind: agentdoc.KindHarness, Place: agentdoc.PlaceSystem, Text: env})
		}
		if !agents {
			continue
		}
		spans = append(spans, agentdoc.Span{Name: "AGENTS.md", Symbol: "AGENTS.md",
			Kind: agentdoc.KindFile, Place: agentdoc.PlaceSystem, PerCard: true, Text: agentDocLoopAgents})
		if tail := sys[i+len(agentDocLoopAgents):]; tail != "" {
			spans = append(spans, agentdoc.Span{Name: "the harness tail", Symbol: AgentDocOpencodeVersion,
				Kind: agentdoc.KindHarness, Place: agentdoc.PlaceSystem, Text: tail})
		}
	}
	if len(spans) == 0 {
		return nil, errors.New("the body holds no system prompt")
	}
	for _, m := range b.Messages {
		if m.Role == "system" || m.Role == "user" {
			continue // the brief and the writer's message carry their own spans
		}
		if text := loopText(m); text != "" {
			name := "the scripted answer"
			if m.Role == "tool" {
				name = "the scripted tool result"
			}
			spans = append(spans, agentdoc.Span{Name: name, Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: text})
		}
		if calls := m.ToolCallText(); calls != "" {
			spans = append(spans, agentdoc.Span{Name: "the scripted tool call", Kind: agentdoc.KindFixture, Place: agentdoc.PlaceUser, PerCard: true, Text: calls})
		}
	}
	for _, t := range b.Tools {
		sp := agentdoc.Span{Name: "tool " + t.Name, Symbol: AgentDocOpencodeVersion,
			Kind: agentdoc.KindHarness, Place: agentdoc.PlaceTools, Text: string(t.Raw)}
		if strings.HasPrefix(t.Name, "factory-tools_") {
			sp.Symbol, sp.Kind = "gateway.Server.toolServer", agentdoc.KindGateway
		}
		spans = append(spans, sp)
	}
	return spans, nil
}

// loopText is a message's text: its plain content, or its parts' texts in
// order when the wire sent parts.
func loopText(m agentdoc.Message) string {
	if m.Parts == nil {
		return m.Content
	}
	var sb strings.Builder
	for _, p := range m.Parts {
		sb.WriteString(p.Text)
	}
	return sb.String()
}

// agentDocLoopAnswer writes one completion the way the gateway's model
// route answers a provider: streamed as SSE when the caller asked for a
// stream, one JSON body otherwise. A tool set answers a tool call; plain
// text ends the session.
func agentDocLoopAnswer(w http.ResponseWriter, stream bool, n int, tool, command, text string) {
	usage := map[string]any{"prompt_tokens": 120, "completion_tokens": 45, "total_tokens": 165}
	finish, delta := "stop", map[string]any{"role": "assistant", "content": text}
	if tool != "" {
		args, _ := json.Marshal(map[string]string{"command": command, "description": "fixture step"})
		finish, delta = "tool_calls", map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"index": 0, "id": fmt.Sprintf("call_%d", n), "type": "function",
			"function": map[string]any{"name": tool, "arguments": string(args)}}}}
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		msg := map[string]any{"role": "assistant", "content": text}
		// #nosec G104 -- the recorder hung up; the truncated capture fails the run it belongs to
		json.NewEncoder(w).Encode(map[string]any{"id": "cmpl", "object": "chat.completion", "created": 1, "model": "factory-main",
			"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": "stop"}}, "usage": usage})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, chunk := range []map[string]any{
		{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}},
		{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}, "usage": usage},
	} {
		chunk["id"], chunk["object"], chunk["created"], chunk["model"] = "cmpl", "chat.completion.chunk", 1, "factory-main"
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// agentDocLoopModel is the capture's scripted model: it answers the
// session's calls — the responder's first with a bash step, so its page
// holds the turn after a writer's message; every call's last answer a
// plain text that ends the session — and records each call's raw body as
// it crossed the wire.
type agentDocLoopModel struct {
	oc      *Opencode
	push    func() (prompts.Prompt, []agentdoc.Span, error)
	mu      sync.Mutex
	calls   []agentdoc.Recorded
	pushErr error
}

func (f *agentDocLoopModel) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req struct {
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, agentdoc.Recorded{Raw: body, Task: agentDocTask, Purpose: "session"})
	n := len(f.calls)
	f.mu.Unlock()
	switch {
	case n == 1 && f.push != nil:
		// the step pushed after the first answer: the runner's composer over
		// a writer's words, or the supervisor's over the check-in's guidance
		msg, _, err := f.push()
		if err == nil {
			err = f.oc.Message(r.Context(), msg)
		}
		if err != nil {
			f.mu.Lock()
			f.pushErr = err
			f.mu.Unlock()
		}
		agentDocLoopAnswer(w, req.Stream, n, "bash", "echo fixture-answer", "")
	default:
		agentDocLoopAnswer(w, req.Stream, n, "", "", "The note names the skipped rows; the session ends here.")
	}
}

// agentDocLoopAuth answers the identity the proxy's bearer names: the
// fixture task's service account. No token is verified — the gateway on
// the wire is the capture's own loopback, and the bearer is a dummy the
// proxy re-reads from a temp file.
type agentDocLoopAuth struct{}

func (agentDocLoopAuth) Authenticate(r *http.Request) (gateway.Identity, error) {
	return gateway.Identity{
		Subject:   "system:serviceaccount:factory:task-" + agentDocTask,
		Namespace: "factory", TaskID: agentDocTask,
	}, nil
}

// agentDocLoopPrices serves the window and the named model the session
// asks of the gateway for every model it declares before it starts: the
// fake gateway's one window, and its own name behind the alias.
type agentDocLoopPrices struct{}

func (agentDocLoopPrices) Price(_ context.Context, alias string) (policy.Price, error) {
	return policy.Price{Window: agentdoc.Window, Model: "fake/" + alias}, nil
}

// agentDocLoopStore is the capture's task row and policy version: the
// class the mode's session runs as, the repository whose project offers
// the tools, the policy the tool list reads. Holds and audit rows never
// run — the capture answers the model itself.
type agentDocLoopStore struct {
	v     policy.Version
	class string
}

func (s agentDocLoopStore) Task(ctx context.Context, id string) (gateway.Task, bool, error) {
	if id != agentDocTask {
		return gateway.Task{}, false, nil
	}
	return gateway.Task{ID: id, Status: "running", Classes: []string{s.class},
		Repository: agentDocLoopRepo, Source: "github"}, true, nil
}

func (s agentDocLoopStore) TaskCosts(ctx context.Context, id string) (gateway.TaskCosts, bool, error) {
	if id != agentDocTask {
		return gateway.TaskCosts{}, false, nil
	}
	return gateway.TaskCosts{}, true, nil
}

func (s agentDocLoopStore) InsertAudit(ctx context.Context, row gateway.AuditRow) error { return nil }
func (s agentDocLoopStore) InsertEvent(ctx context.Context, row gateway.EventRow) error { return nil }
func (s agentDocLoopStore) FreezeStands(context.Context, string) (string, string, bool, error) {
	return "", "", false, nil
}

func (s agentDocLoopStore) CurrentPolicy(ctx context.Context) (policy.Version, bool, error) {
	return s.v, true, nil
}

func (s agentDocLoopStore) TakeHold(ctx context.Context, r policy.HoldRequest) (policy.Hold, error) {
	return policy.Hold{}, nil
}

func (s agentDocLoopStore) ReleaseHold(ctx context.Context, h policy.Hold, cost *float64, u policy.Usage) (policy.Booking, error) {
	return policy.Booking{}, nil
}

// agentDocLoopEnv points opencode's own config, data and cache at a
// throwaway home for the capture, so nothing of the machine's user or of
// an earlier run leaks into the system prompt, and seeds the home's
// .config/opencode from bake, the way the worker's useHarness fills the
// pod's empty home from the image's. It hands back the restore.
func agentDocLoopEnv(bake string) (func(), error) {
	home, err := os.MkdirTemp("", "agentdoc-home-")
	if err != nil {
		return nil, err
	}
	if err := os.CopyFS(filepath.Join(home, ".config", "opencode"), os.DirFS(bake)); err != nil {
		os.RemoveAll(home) // #nosec G104 -- best-effort scratch cleanup
		return nil, err
	}
	keys := []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"}
	vals := map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"XDG_DATA_HOME":   filepath.Join(home, ".local", "share"),
		"XDG_CACHE_HOME":  filepath.Join(home, ".cache"),
		"XDG_STATE_HOME":  filepath.Join(home, ".local", "state"),
	}
	old := map[string]string{}
	for _, k := range keys {
		old[k] = os.Getenv(k)
		if err := os.Setenv(k, vals[k]); err != nil {
			return nil, err
		}
	}
	return func() {
		for _, k := range keys {
			if v := old[k]; v != "" {
				os.Setenv(k, v) // #nosec G104 -- restoring the prior value; an empty set restores nothing worse
			} else {
				os.Unsetenv(k)
			}
		}
		os.RemoveAll(home) // #nosec G104 -- best-effort scratch cleanup
	}, nil
}

// AgentDocBake fills dir with what the sandbox image bakes into
// /opt/opencode-home/.config/opencode beside the npm packages: the
// plugins of the repository at root and the built-in tools' texts.
func AgentDocBake(root, dir string) error {
	if err := os.CopyFS(filepath.Join(dir, "plugins"), os.DirFS(filepath.Join(root, "opencode-plugin", "plugins"))); err != nil {
		return err
	}
	return os.CopyFS(filepath.Join(dir, "tool-text"), os.DirFS(filepath.Join(root, "internal", "prompts", "tools")))
}

// agentDocLoopSessionModel is the model the mode's session runs on, as the
// runner picks it: the plan session starts on the stronger rung and the
// others on the cheap one, and the class's session_model under the policy
// replaces that for a plan or report class. A code session runs on the
// ladder and takes no session_model, and the map step runs on the small
// alias whatever its class names.
func agentDocLoopSessionModel(id string, v policy.Version) string {
	base := "factory/" + policy.Small
	if id == "repo-map" {
		return base
	}
	if id == "planner" {
		base = "factory/" + policy.Big
	}
	class := agentDocLoopClass(id)
	if v.Document.Classes[class].Session == policy.SessionCode {
		return base
	}
	return sessionModel(v.Document, Task{RequiredCapabilities: []string{class}}, base)
}

// loopDayLine is the harness's environment-block line that carries the
// day of the run.
var loopDayLine = regexp.MustCompile(`Today's date: [A-Za-z]{3} [A-Za-z]{3} [0-9]{2} [0-9]{4}`)

// maskLoopRunTime writes the capture's two run-time values in the recorded
// body as constants: the random working directory the harness names twice
// in its system prompt, and the day it dates it. Two runs of one commit
// then record the same bytes.
func maskLoopRunTime(raw []byte, dir string) []byte {
	raw = bytes.ReplaceAll(raw, []byte(dir), []byte("/workspace"))
	return loopDayLine.ReplaceAll(raw, []byte("Today's date: the day of the run"))
}

// agentDocLoopMux is the gateway the mode's session talks to: the scripted
// model on the chat door, and the real gateway's MCP tools and window ask,
// the window each declared model's limits and compaction run by.
func agentDocLoopMux(model *agentDocLoopModel, v policy.Version, id string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", model.serve)
	gw := gateway.NewServer(gateway.ServerOptions{
		Auth:   agentDocLoopAuth{},
		Store:  agentDocLoopStore{v: v, class: agentDocLoopClass(id)},
		Cloud:  &gateway.Cloud{},
		Prices: agentDocLoopPrices{},
	}).Routes("agentdoc")
	mux.Handle("/mcp", gw)
	mux.Handle("GET /v1/window/{alias}", gw)
	return mux
}

// AgentDocLoop captures one loop mode's chosen request from the wire: the
// pinned opencode binary runs the real session assembly — the brief, the
// identity proxy, the gateway's MCP tool list — against the scripted
// model above, and the capture comes back with the builders' spans plus
// the wire parts read out of the recorded body. The responder's page is
// the call after the writer's message; every other mode's is the first.
// bake is the opencode config directory the session's home starts with.
func AgentDocLoop(ctx context.Context, id, bin, bake string, v policy.Version) ([]agentdoc.Span, agentdoc.Recorded, error) {
	mode := id
	if !slices.Contains(AgentDocLoopIDs(), mode) {
		return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: no loop mode %q", id)
	}
	var push func() (prompts.Prompt, []agentdoc.Span, error)
	if mode == "message-responder" {
		push = agentDocLoopMessage
	}
	spans, rec, err := agentDocLoopRun(ctx, mode, bin, bake, v, agentDocLoopBrief(mode, v), agentDocLoopAgents, push)
	if err != nil || push == nil {
		return spans, rec, err
	}
	_, msgSpans, err := push()
	if err != nil {
		return nil, rec, err
	}
	return append(spans, msgSpans...), rec, nil
}

// agentDocLoopRun drives one session on brief — the fixture task's or a
// real card's — with the repository's AGENTS.md the capture seeds (none
// for a repository that holds none), and, for a capture with a pushed
// step, the call after the push as the recorded one.
func agentDocLoopRun(ctx context.Context, id, bin, bake string, v policy.Version, brief harness.TaskBrief, agentsMD string,
	push func() (prompts.Prompt, []agentdoc.Span, error)) ([]agentdoc.Span, agentdoc.Recorded, error) {
	restore, err := agentDocLoopEnv(bake)
	if err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	defer restore()
	dir, err := os.MkdirTemp("", "agentdoc-loop-")
	if err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	defer os.RemoveAll(dir)
	if agentsMD != "" {
		if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(agentsMD), 0o600); err != nil {
			return nil, agentdoc.Recorded{}, err
		}
	}
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("agentdoc-dummy-jwt"), 0o600); err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	model := &agentDocLoopModel{push: push}
	srv := httptest.NewServer(agentDocLoopMux(model, v, id))
	defer srv.Close()

	model.oc = &Opencode{
		Binary: bin, WorkDir: dir, TokenFile: token,
		Model: agentDocLoopSessionModel(id, v), Stronger: "factory/" + policy.Big,
		Budget:     TokenBudget{AnswerTokens: 8192, HeadroomTokens: 16384},
		Steps:      v.Document.Limits.Steps,
		GatewayURL: srv.URL,
	}
	restoreTag := randomTag
	randomTag = func() string { return agentDocLoopTag }
	prompt, err := model.oc.Text(brief)
	randomTag = restoreTag
	if err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	res := model.oc.Run(ctx, prompt, func(harness.Event) {})
	if !res.Success {
		return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: %s: the session did not end well: %s", id, res.Summary)
	}
	want := 1
	if push != nil {
		want = 2
	}
	model.mu.Lock()
	defer model.mu.Unlock()
	if model.pushErr != nil {
		return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: %s: delivering the pushed step: %v", id, model.pushErr)
	}
	if len(model.calls) != want {
		return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: %s: %d loop calls crossed the wire, want %d", id, len(model.calls), want)
	}
	rec := model.calls[want-1]
	rec.Raw = maskLoopRunTime(rec.Raw, dir)
	body, err := agentdoc.ParseBody(rec.Raw)
	if err != nil {
		return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: %s: %w", id, err)
	}
	profile, _ := prompts.ProfileOf(brief.Step)
	wire, err := agentDocLoopWireSpans(body, prompt.Standing(), profile.AgentsMD && agentsMD != "")
	if err != nil {
		return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: %s: %w", id, err)
	}
	return append(agentDocLoopSpans(id, brief, agentDocLoopTag), wire...), rec, nil
}

// AgentDocLoopIDsOfMoment answers the moments a loop agent's whole-request
// files cover: which file, from which card, with which step pushed after
// the first answer.
var agentDocLoopMoments = map[string][]struct{ file, card, push string }{
	"coding":            {{"start", "code-card", ""}, {"after-checkin", "code-card", "guidance"}},
	"message-responder": {{"turn", "code-card", "writer"}},
	"planner":           {{"spec", "plan-issue", ""}},
	"screening":         {{"issue", "outsider-issue", ""}},
}

// agentDocMomentBrief is the card's brief as the moment's session reads
// it: the card's own objective, facts, answers, findings and map, the
// moment's step and its guide.
func agentDocMomentBrief(id, moment string, v policy.Version, card ContextFixture) harness.TaskBrief {
	step := id
	switch id {
	case "message-responder":
		step = "coding"
	case "planner":
		step = stepPlanSpec
	}
	b := InboundBrief(harness.TaskBrief{
		Step:           step,
		Objective:      card.Brief.AgentText(),
		Repository:     card.Card.Repository,
		SHA:            card.Card.SHA,
		IssueURL:       card.Card.IssueURL,
		Author:         card.Card.Author,
		AuthorStanding: card.Card.Standing,
		PosterInfo:     card.PosterInfo,
		Findings:       card.Findings,
		Map:            card.Map,
		Facts:          card.Facts.Line(),
	})
	if b.AuthorStanding == "" {
		b.AuthorStanding = harness.StandingOutside
	}
	b.Tools = prompts.Offered(step, v.Document.Tools([]string{agentDocLoopClass(id)}, false))
	switch id {
	case "planner":
		b.ReportMode, b.Report = true, planGuide(stepPlanSpec, policy.PlanShape{MinCards: 1, MaxCards: 20}, nil, "")
	case "screening":
		b.ReportMode = true
	}
	return b
}

// agentDocGuidanceMessage is the step pushed after the first answer of the
// after-checkin moment: the check-in's guidance, as the supervisor's
// message composer wraps it.
func agentDocGuidanceMessage(guidance string) (prompts.Prompt, []agentdoc.Span, error) {
	p, err := prompts.Build("supervisor-guidance", guidance)
	if err != nil {
		return p, nil, err
	}
	spans := []agentdoc.Span{{Name: "the check-in's guidance", Symbol: "factoryd.(*Runner).message", Kind: agentdoc.KindFixture,
		Place: agentdoc.PlaceUser, PerCard: true, Text: guidance}}
	if standing := p.Standing(); standing != "" {
		spans = append(spans, agentdoc.Span{Name: "the guide and the chat form", Symbol: "prompts.Build", Kind: agentdoc.KindBuilder,
			Place: agentdoc.PlaceUser, Text: standing + "\n\n"})
	}
	return p, spans, nil
}

// AgentDocLoopMoment captures one moment of a loop agent's session from a
// real card: the brief the card's session reads, and — for a moment with
// a pushed step — the request after the push, the call the wire records.
// No LLM runs: the scripted model answers, the pinned binary drives.
func AgentDocLoopMoment(ctx context.Context, id, moment, bin, bake string, v policy.Version, card ContextFixture) ([]agentdoc.Span, agentdoc.Recorded, error) {
	var pushKind string
	found := false
	for _, m := range agentDocLoopMoments[id] {
		if m.file == moment {
			pushKind, found = m.push, true
		}
	}
	if !found {
		return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: no moment %s of %s", moment, id)
	}
	var push func() (prompts.Prompt, []agentdoc.Span, error)
	switch pushKind {
	case "guidance":
		if card.CheckIn == nil || card.CheckIn.Guidance == "" {
			return nil, agentdoc.Recorded{}, fmt.Errorf("agentdoc: %s/%s: the card's check-in holds no guidance", id, moment)
		}
		guidance := card.CheckIn.Guidance
		push = func() (prompts.Prompt, []agentdoc.Span, error) { return agentDocGuidanceMessage(guidance) }
	case "writer":
		push = agentDocLoopMessage
	}
	spansMom, rec, err := agentDocLoopRun(ctx, id, bin, bake, v, agentDocMomentBrief(id, moment, v, card), card.AgentsMD, push)
	if err != nil {
		return nil, agentdoc.Recorded{}, err
	}
	if push != nil {
		_, msgSpans, err := push()
		if err != nil {
			return nil, agentdoc.Recorded{}, err
		}
		spansMom = append(spansMom, msgSpans...)
	}
	return spansMom, rec, nil
}
