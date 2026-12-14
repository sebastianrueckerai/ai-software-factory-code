package gates_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// g1Reply is what g1Server answers one call with.
type g1Reply struct {
	args     string // the answer tool's arguments
	content  string // plain content, when args is empty
	status   int    // a refusal's status; 0 = the answer
	body     string // the refusal's body
	finish   string // the answer's finish reason
	decision string // the gateway's decision header on a refusal
}

// g1Server is the model gateway that answers every call by the part its input names: the part
// calls of one review run in parallel, so the queue of the shared fake cannot route them. It
// counts the calls in the handler, the most at once in peak.
type g1Server struct {
	URL    string
	mu     sync.Mutex
	atOnce int
	peak   int
	seen   []call
	answer func(user string) g1Reply
	// hold is the number of calls the handler lets arrive before it answers
	// any; a test of parallel calls sets it
	hold int
}

func newG1Server(t *testing.T, answer func(user string) g1Reply) *g1Server {
	t.Helper()
	g := &g1Server{answer: answer}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.atOnce++
		g.peak = max(g.peak, g.atOnce)
		g.mu.Unlock()
		defer func() {
			g.mu.Lock()
			g.atOnce--
			g.mu.Unlock()
		}()
		g.meet()
		var body struct {
			Messages []struct {
				Role, Content string
			} `json:"messages"`
			Model string `json:"model"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		var user string
		for _, m := range body.Messages {
			if m.Role == "user" {
				user = m.Content
				break
			}
		}
		c := call{model: body.Model, user: user, task: r.Header.Get(gateway.HeaderFactoryTask), purpose: r.Header.Get(gateway.HeaderFactoryPurpose)}
		for _, m := range body.Messages {
			if m.Role == "system" {
				c.system += m.Content
			}
		}
		if n := len(body.Messages); n > 0 {
			c.last = body.Messages[n-1].Content
		}
		g.mu.Lock()
		g.seen = append(g.seen, c)
		g.mu.Unlock()
		rp := g.answer(user)
		if rp.status != 0 {
			if rp.decision != "" {
				w.Header().Set(gateway.HeaderDecision, rp.decision)
			}
			w.WriteHeader(rp.status)
			_, _ = io.WriteString(w, rp.body)
			return
		}
		msg := map[string]any{"content": rp.content}
		if rp.args != "" {
			msg = map[string]any{"content": "", "tool_calls": []any{map[string]any{"type": "function",
				"function": map[string]any{"name": prompts.AnswerToolName, "arguments": rp.args}}}}
		}
		choice := map[string]any{"message": msg}
		if rp.finish != "" {
			choice["finish_reason"] = rp.finish
		}
		out, _ := json.Marshal(map[string]any{"choices": []any{choice}})
		_, _ = w.Write(out)
	}))
	t.Cleanup(srv.Close)
	g.URL = srv.URL
	return g
}

// g1PartRig is a rig whose pull request carries diff and whose review calls are answered by
// answer, by the part each call's input names.
func g1PartRig(t *testing.T, diff string, answer func(user string) g1Reply) (*rig, *g1Server) {
	t.Helper()
	r := newRig(t, g1Classes(0))
	g1Edit(r, nil, map[string]string{"README.md": "x\n"}, diff)
	r.fj.AddStatus(repoFull, r.head, "ci / check", "success")
	g := newG1Server(t, answer)
	g1Build(r, &factoryd.SupervisorModel{GatewayURL: g.URL, Token: "gw-token", Budget: worker.TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000}})
	return r, g
}

// asked is every call so far, oldest first.
func (g *g1Server) asked() []call {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]call(nil), g.seen...)
}

// meet holds a call until hold calls are in their handlers at once, so that
// parallel calls meet under any load. A call that still sees fewer when its
// bound is over goes on, and the test reads the smaller peak.
func (g *g1Server) meet() {
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		g.mu.Lock()
		here := g.atOnce
		g.mu.Unlock()
		if here >= g.hold || time.Now().After(deadline) {
			return
		}
	}
}

// g1PartOf is the number in a call input's part label, 0 without one.
func g1PartOf(user string) int {
	label := g1PartLabel(user)
	if i := strings.LastIndex(label, "part "); i >= 0 {
		var k int
		fmt.Sscanf(label[i:], "part %d", &k)
		return k
	}
	return 0
}

func TestAReviewOfOnePartCarriesNoLabelAndItsCommentSaysSo(t *testing.T) {
	r, g := g1PartRig(t, g1DiffFile("a.go", 2<<10), func(string) g1Reply { return g1Reply{content: g1Approve} })
	rv, err := g1Review(r, factoryd.GateResults{})
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "approve" || rv.Summary != "ok" || rv.StrictImprovement == nil || *rv.StrictImprovement {
		t.Fatalf("review = %+v", rv)
	}
	calls := g.asked()
	if len(calls) != 1 || strings.Contains(calls[0].user, `"part"`) || strings.Contains(calls[0].user, `"files"`) || !strings.Contains(calls[0].user, `"concurrency":"none"`) {
		t.Fatalf("calls %d, user %s", len(calls), calls[0].user)
	}
	if !strings.Contains(r.comments()[0], "Read in 1 part, 1 file, 2 KiB.") {
		t.Fatalf("comments = %q", r.comments())
	}
}

func TestAnInvalidPartsNoteNamesThePartAndEveryPartsCallIsMade(t *testing.T) {
	r, g := g1PartRig(t, g1FourParts, func(user string) g1Reply {
		if strings.Contains(user, "part 3 of 4") {
			return g1Reply{args: "LGTM"}
		}
		return g1Reply{content: g1Approve}
	})
	rv, err := g1Review(r, factoryd.GateResults{})
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "" || rv.Findings != nil || !strings.HasPrefix(rv.Note, "part 3 of 4: model review answer invalid: step model-review-part on card t1: no answer of its shape after 3 calls") {
		t.Fatalf("review = %+v", rv)
	}
	if calls := g.asked(); len(calls) != 6 {
		t.Fatalf("calls = %d, want the three valid parts and part 3's ladder of 3", len(calls))
	}
}

func TestThePartsCallsRunInParallelAndEachNamesItsPart(t *testing.T) {
	r, g := g1PartRig(t, g1FourParts, func(string) g1Reply { return g1Reply{content: g1Approve} })
	g.hold = 4
	rv, err := g1Review(r, factoryd.GateResults{})
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "approve" || g.peak != 4 {
		t.Fatalf("review = %+v, %d calls at once: want approve, four calls at once", rv, g.peak)
	}
	var parts []string
	for _, c := range g1ByPart(g.asked()) {
		parts = append(parts, g1PartLabel(c.user))
	}
	if want := []string{"file 1 of 4, part 1 of 4", "file 2 of 4, part 2 of 4", "file 3 of 4, part 3 of 4", "file 4 of 4, part 4 of 4"}; !slices.Equal(parts, want) {
		t.Fatalf("calls on %q, want %q", parts, want)
	}
}

// g1PartLabel is a call input's part label.
func g1PartLabel(user string) string {
	var in struct {
		Part string `json:"part"`
	}
	_ = json.Unmarshal([]byte(user), &in)
	return in.Part
}

func TestARefusedPartsBatchRunsAgainOneByOneAndTheRefusalIsTheNote(t *testing.T) {
	refusal := func() g1Reply {
		return g1Reply{status: http.StatusTooManyRequests, decision: policy.RefusedBudget,
			body: `{"error":{"message":"task headroom 0.000000 EUR","type":"budget_exceeded"}}`}
	}
	r, g := g1PartRig(t, g1FourParts, func(string) g1Reply { return refusal() })
	rv, err := g1Review(r, factoryd.GateResults{})
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "" || !strings.HasPrefix(rv.Note, "parts 1 to 4 of 4: model review refused by the gateway (refused_budget)") {
		t.Fatalf("review = %+v", rv)
	}
	if calls := len(g.asked()); calls < 2 || calls > 5 {
		t.Fatalf("%d calls, want the first pass and one call of the retry", calls)
	}
	normal := factoryd.PolicyGate{Class: policy.ClassNormal, Outcome: policy.OutcomeAuto, MergeRule: policy.MergeAuto, PolicyVersion: 7}
	ok, _, unmet := factoryd.AutoMerge(factoryd.GateResults{Policy: normal, ChecksPassed: true, Reproduction: factoryd.ReproResult{Ran: true, BaseExit: 2}}, rv, "api")
	if ok || !slices.Contains(unmet, "no model review verdict: "+rv.Note) {
		t.Fatalf("AutoMerge = %t, unmet %q: want no merge without the review's verdict", ok, unmet)
	}
}

func TestFourFilesOfFortyKibAreFourPartsWithoutACap(t *testing.T) {
	r, g := g1PartRig(t, g1FourParts, func(string) g1Reply { return g1Reply{content: g1Approve} })
	rv, err := g1Review(r, factoryd.GateResults{})
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "approve" || rv.Note != "" || len(g.asked()) != 4 {
		t.Fatalf("review = %+v after %d calls", rv, len(g.asked()))
	}
	if c := r.comments(); len(c) != 1 || !strings.HasSuffix(c[0], "Read in 4 parts, 4 files, 160 KiB.") {
		t.Fatalf("comments = %q", c)
	}
}

// g1Hunks is a modified file's diff of that many hunks, each about hunkBytes: 100 added lines of
// 102 bytes for 10 KiB, after one context line.
func g1Hunks(path string, hunks, hunkBytes int) string {
	n := hunkBytes / 102
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n", path, path, path, path)
	for i := range hunks {
		fmt.Fprintf(&b, "@@ -%d,1 +%d,%d @@\n c\n", 10*i+1, 10*i+1+i*n, n+1)
		b.WriteString(strings.Repeat("+"+strings.Repeat("x", 100)+"\n", n))
	}
	return b.String()
}

func TestEveryPartsCallReadsTheOtherPartsNames(t *testing.T) {
	diff := g1DiffFile("a.go", 30<<10, "func (s *Store) TasksByPR(ctx int) {}") + g1DiffFile("b.go", 30<<10, "func useIt() {")
	r, g := g1PartRig(t, diff, func(string) g1Reply { return g1Reply{content: g1Approve} })
	if _, err := g1Review(r, factoryd.GateResults{Policy: factoryd.PolicyGate{Class: "normal"}}); err != nil {
		t.Fatal(err)
	}
	calls := g1ByPart(g.asked())
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
	first := calls[0].user
	if !strings.Contains(first, `"names_in_other_parts":"functions: useIt"`) {
		t.Fatalf("part 1 lacks part 2's names: %s", first[:min(len(first), 600)])
	}
	second := calls[1].user
	if !strings.Contains(second, `"names_in_other_parts":"functions: TasksByPR"`) {
		t.Fatalf("part 2 lacks part 1's names: %s", second[:min(len(second), 600)])
	}
}

func TestAHeadThatMovesWhileTheReviewReadsIsANoteNamingWhereItMoved(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1Edit(r, nil, map[string]string{"README.md": "x\n"}, g1Makefile)
	moved := r.fj.Commit(repoFull, "g1-branch", "a push lands while the review reads", map[string]string{"y.go": "package y\n"})
	pr := r.pr
	r.fj.Before(fmt.Sprintf("GET /api/v1/repos/%s/pulls/%d.diff", repoFull, pr), func(int) {
		r.fj.SetBranch(repoFull, "g1-branch", moved)
	})
	r.gateway.answer(g1Approve)
	// round 0: the review counts the round itself
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, factoryd.GateResults{}, []factoryd.Review(nil), 0)
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "" || len(r.gateway.asked()) != 0 || rv.MovedTo != moved ||
		!strings.Contains(rv.Note, "head moved to "+moved+" after its checks passed on "+r.head) {
		t.Fatalf("review = %+v after %d calls, want the moved head's note and no call", rv, len(r.gateway.asked()))
	}
	if step := r.timelineStep("model_review"); step["round"] != float64(1) {
		t.Fatalf("model_review step = %v, want round 1 counted", step)
	}
}
