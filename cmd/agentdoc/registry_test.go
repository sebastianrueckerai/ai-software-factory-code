package main

import (
	"context"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc/capture"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// The registry is hand-maintained; this keeps its shape honest: every
// entry has exactly one driver, every capture the drivers know has its
// page, no entry ships without its descriptive lines or its node in the
// master diagram, and every agent names the registered steps its request
// is built from, or sends no text of ours. Every profile under
// internal/prompts/profiles is a step of some page or one noProfilePage
// gives a reason for, and every text under internal/prompts/steps is the
// paragraph of a profile.
func TestRegistryShape(t *testing.T) {
	ids := make([]string, 0, len(registry))
	for _, a := range registry {
		drivers := 0
		for _, on := range []bool{a.Capture != nil, a.Loop} {
			if on {
				drivers++
			}
		}
		if drivers != 1 {
			t.Errorf("%s: %d drivers, want exactly one", a.ID, drivers)
		}
		if a.ID == "" || a.Job == "" || a.Runs == "" || a.Family == "" || a.Pkg == "" {
			t.Errorf("%s: an inventory line is empty", a.ID)
		}
		if !strings.Contains(masterDiagram(), " "+a.ID+`["`) {
			t.Errorf("%s: no node in master.mmd", a.ID)
		}
		if (a.Capture == nil) != (a.Answer == nil) {
			t.Errorf("%s: a direct capture and its answer come together", a.ID)
		}
		if !slices.Contains(ids, a.ID) {
			ids = append(ids, a.ID)
		} else {
			t.Errorf("%s: listed twice", a.ID)
		}
	}
	for _, id := range capture.LoopIDs() {
		a := agentByID(id)
		if a == nil {
			t.Errorf("loop mode %s has no page", id)
			continue
		}
		if !a.Loop {
			t.Errorf("loop mode %s is not marked Loop", id)
		}
	}
	for _, id := range slices.Concat(capture.DirectIDs(), console.AgentDocConsoleIDs()) {
		if a := agentByID(id); a == nil || a.Capture == nil {
			t.Errorf("the direct capture %s has no page", id)
		}
	}
	registered := map[string]bool{}
	for _, r := range prompts.Registered() {
		registered[r.Step] = true
	}
	for _, a := range registry {
		if len(a.Steps) == 0 && !a.NoPrompt {
			t.Errorf("%s names no step: list the profiles its request is built from, or mark it NoPrompt", a.ID)
		}
		for _, step := range a.Steps {
			if !registered[step] {
				t.Errorf("%s names step %s, which no code registers", a.ID, step)
			}
		}
	}
	paged := map[string]bool{}
	for _, a := range registry {
		for _, step := range a.Steps {
			paged[step] = true
		}
	}
	profiles, paragraphs := map[string]bool{}, map[string]bool{}
	for _, p := range prompts.Profiles() {
		profiles[p.Step], paragraphs[p.Paragraph] = true, true
		why, reasoned := noProfilePage[p.Step]
		switch {
		case paged[p.Step] && reasoned:
			t.Errorf("profile %s has a page and a reason for none (%s)", p.Step, why)
		case !paged[p.Step] && !reasoned:
			t.Errorf("profile %s has no page: add a registry entry whose request it builds, or its reason to noProfilePage", p.Step)
		}
	}
	for _, step := range slices.Sorted(maps.Keys(noProfilePage)) {
		if !profiles[step] {
			t.Errorf("noProfilePage holds %s, which is no profile", step)
		}
	}
	texts, err := os.ReadDir(filepath.Join("..", "..", "internal", "prompts", "steps"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range texts {
		if !paragraphs[strings.TrimSuffix(e.Name(), ".md")] {
			t.Errorf("internal/prompts/steps/%s is the paragraph of no profile, so no page shows it", e.Name())
		}
	}
}

// noProfilePage are the profiles the map gives no page of their own, each
// with why.
var noProfilePage = map[string]string{
	"checkin-gate":        "the check-in at a stalled gate, the checkin page's call on another trip; the page shows the session trip",
	"checkin-dead":        "the check-in on a session that died, the checkin page's call on another trip; the page shows the session trip",
	"coding-card":         "the coding session of a plan's card, the coding page's loop with the card's role in its brief",
	"message-responder":   "the factory's own message to a running session, the message-responder page's turn with the factory as its writer",
	"model-review-part":   "the review of a diff's later part, the model-review page's call on the next part; the page shows the first",
	"security-audit-part": "the audit of a diff's later part, the security-audit page's call on the next part; the page shows the first",
	"planner-spec":        "the planner's spec step, the planner page's loop on another step; the page shows the replan step, the largest",
	"planner-criteria":    "the planner's criteria step, the planner page's loop on another step; the page shows the replan step, the largest",
	"planner-cards":       "the planner's cards step, the planner page's loop on another step; the page shows the replan step, the largest",
	"planner-revert":      "the planner's revert step, the planner page's loop on another step; the page shows the replan step, the largest",
	"supervisor-guidance": "the supervisor's guidance rides the running session as its next turn, the turn the message-responder page shows",
	"nudge":               "the nudge rides the running session as its next turn, the turn the message-responder page shows",
	"limit-note":          "the note on a limit rides the running session as its next turn, the turn the message-responder page shows",
	"workflow-warning":    "the worker's warning on a changed workflow file rides the running session as its next turn, the turn the message-responder page shows",
}

// noPage are the model calls the map gives no page of their own, each
// with why.
var noPage = map[string]string{
	"factoryd.(*session).message":       "the supervisor's guidance rides the running session as its next turn, the turn the message-responder page shows",
	"factoryd.(*session).nudge":         "the nudge rides the running session as its next turn, the turn the message-responder page shows",
	"factoryd.(*session).watchLimits":   "the note on a limit rides the running session as its next turn, the turn the message-responder page shows",
	"gateway.(*Server).replicate":       "the replicate_predict tool runs a hosted model on the session's own arguments, which hold no word of the factory's",
	"gateway.(*Server).fal":             "the fal_run tool runs a hosted model on the session's own arguments, which hold no word of the factory's",
	"gateway.(*Server).digest":          "it hands a session's digest call to factoryd's door, whose call the digest page shows",
	"gateway.(*Server).analyzeImage":    "it hands a session's analyze_image call to factoryd's door, whose call the image-look page shows",
	"factoryd.(*session).describeImage": "it looks at an image of the card's issue for the session's brief as the image-look page's call does, its ask factoryd.issueImageAsk",
}

// captureSites are the map's own captures that call a model client
// themselves: no step of the factory, so they need no page.
var captureSites = []string{"agentdoc/capture.agentDocAudit", "agentdoc/capture.agentDocDelta", "console.AgentDocConsoleMoment",
	"agentdoc/capture.agentDocGateSupervisor", "agentdoc/capture.agentDocJudgement", "agentdoc/capture.agentDocReview", "agentdoc/capture.agentDocFieldRepair"}

// builderCaptures are the direct pages whose capture drives the step's
// builders and its client instead of the function in its Calls, each with
// why: the function makes more calls than the one the page shows, or
// runs on state no fixture stands in for. Each names one call.
var builderCaptures = map[string]string{
	"model-review":    "ModelReview reads the pull request from the forge and makes one call per diff part, and the capture makes the first part's call",
	"security-audit":  "GateAudit reads the pull request from the forge and makes one call per diff part, and the capture makes the first part's call",
	"gate-supervisor": "SuperviseGate runs in a workflow on a stalled gate's live state, and the capture makes its call on a fixture bundle",
	"judgement":       "judgeArtifacts stores each artifact and records each verdict, and the capture makes its call through CallAll on the same JudgementCall",
	"delta-planner":   "draftDelta reads the plan's verdicts and files the delta card, and the capture makes its call on a fixture plan",
	"field-repair":    "repairField runs inside another step's answer ladder, after that step's call, and the capture makes its call through Chat on a fixture ask",
}

// sessionTransports are the walk's transports that start or message a
// harness session: a loop page's call reaches the model through one.
var sessionTransports = []string{"factoryd.(*session).runSession", "factoryd.(*session).messageWorker"}

// Every function that makes a model call, as the walk over the module finds it, is a call some
// page's capture drives, one noPage gives a reason for, or one of the map's own captures. No entry
// or list names a function that makes none.
func TestRegistryHoldsEveryModelCall(t *testing.T) {
	sites, err := agentdoc.ModelCalls(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	for _, a := range registry {
		if len(a.Calls) == 0 {
			t.Errorf("%s names no model call its capture drives", a.ID)
		}
		for _, c := range a.Calls {
			held[c] = true
			site, ok := sites[c]
			switch {
			case !ok:
				t.Errorf("%s names %s, which makes no model call", a.ID, c)
			case a.Loop && !slices.Contains(sessionTransports, site.Via):
				t.Errorf("%s is a loop page and names %s, whose call goes through %s, no harness session", a.ID, c, site.Via)
			}
		}
		if a.Capture == nil {
			continue
		}
		stack := stackOf(t, a)
		why, builders := builderCaptures[a.ID]
		for _, c := range a.Calls {
			switch {
			case builders && len(a.Calls) != 1:
				t.Errorf("%s drives builders (%s) and names %d calls, want one", a.ID, why, len(a.Calls))
			case builders && stack[c]:
				t.Errorf("%s's capture runs through %s: drop it from builderCaptures", a.ID, c)
			case !builders && !stack[c]:
				t.Errorf("%s names %s, which its capture never runs through", a.ID, c)
			}
		}
	}
	for c, why := range noPage {
		if _, ok := sites[c]; !ok {
			t.Errorf("noPage holds %s, which makes no model call (its reason: %s)", c, why)
		}
		if held[c] {
			t.Errorf("%s has a page and a reason for none", c)
		}
		held[c] = true
	}
	for _, c := range captureSites {
		if _, ok := sites[c]; !ok {
			t.Errorf("captureSites holds %s, which makes no model call", c)
		}
		held[c] = true
	}
	for _, c := range slices.Sorted(maps.Keys(sites)) {
		if !held[c] {
			t.Errorf("%s makes a model call at %s that no page captures: add a registry entry whose capture drives it, or its reason to noPage", c, sites[c].Pos)
		}
	}
}

// stackRecorder records the functions on the stack of every model call
// it sends, named as the walk names them.
type stackRecorder struct {
	module string
	root   string
	mu     sync.Mutex
	funcs  map[string]bool
}

func (s *stackRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/chat/completions") {
		pcs := make([]uintptr, 256)
		frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
		s.mu.Lock()
		for more := true; more; {
			var f runtime.Frame
			f, more = frames.Next()
			for _, name := range s.walkNames(f.Function, f.File) {
				s.funcs[name] = true
			}
		}
		s.mu.Unlock()
	}
	return http.DefaultTransport.RoundTrip(r)
}

// closureName is the part of a runtime name a closure adds: its number,
// the numbers of the closures inside it, and the number an inlined
// closure ends on.
var closureName = regexp.MustCompile(`\.(func|gowrap)\d+(\.\d+)*|\.\d+$`)

// walkNames are the functions a runtime frame's name holds, named as the
// walk names them: the package's directory under internal/, the receiver
// and the name. A closure is the function it sits in, and a closure the
// compiler inlined into another names both, as
// pkg.f.func1.(*R).M.1 does. Such a name carries the package of f alone,
// so the innermost function's package is the directory of file, the
// frame's source.
func (s *stackRecorder) walkNames(fn, file string) []string {
	pkg, rest, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(fn, s.module), "internal/"), ".")
	inner := pkg
	if rel, err := filepath.Rel(s.root, filepath.Dir(file)); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		inner = strings.TrimPrefix(filepath.ToSlash(rel), "internal/")
	}
	var out []string
	for _, part := range closureName.Split(rest, -1) {
		if part = strings.Trim(part, "."); part != "" {
			out = append(out, pkg+"."+part)
		}
	}
	if len(out) > 0 {
		out[len(out)-1] = inner + strings.TrimPrefix(out[len(out)-1], pkg)
	}
	return out
}

// captureVersion is the policy every in-process capture runs on: one class
// whose steps all name a model alias.
var captureVersion = policy.Version{Commit: "fixture", Tree: policy.Tree{Document: policy.Document{Version: 1,
	Classes: map[string]policy.Class{"coder": {ReviewModel: "big", SupervisorModel: "big", AuditModel: "big", CheckinModel: "big", VisionModel: "vision"}},
	Limits:  policy.Limits{SupervisorTimeout: 10 * time.Second, AgentTime: time.Hour}}}}

// stackOf runs a's capture against the fake gateway and answers every
// function its model call ran through.
func stackOf(t *testing.T, a Agent) map[string]bool {
	t.Helper()
	mod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	module := strings.TrimSpace(strings.TrimPrefix(strings.SplitN(string(mod), "\n", 2)[0], "module")) + "/"
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	rec := &stackRecorder{module: module, root: root, funcs: map[string]bool{}}
	g := agentdoc.NewGateway(a.Answer(a.ID))
	defer g.Close()
	if _, err := a.Capture(context.Background(), a.ID, g.URL, captureVersion, &http.Client{Transport: rec}); err != nil {
		t.Fatalf("%s: capture: %v", a.ID, err)
	}
	return rec.funcs
}
