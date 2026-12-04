package factoryd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Rung 1 reads a verdict's file evidence in its checkout by the rules the
// pod reads the clone with: a line of a file at a ref under the ref's
// commit, a path the ref lacks, and a text that no line holds as a whole
// word, each refused by name when the ref holds what the evidence says
// is absent. By hand: the fixture's head adds b.go, whose line 2 calls
// Sym and line 3 declares onlyHead, and main holds a.go alone.
func TestCaseToolsReadFileEvidenceInTheCheckout(t *testing.T) {
	dir := gitFixture(t)
	commit := func(ref string) string {
		out, err := git(context.Background(), dir, "", "rev-parse", ref)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	old := CheckoutRefs
	CheckoutRefs = func(context.Context, *Forgejo, Repo, int64, string) (string, []namedRef, func(), error) {
		return dir, []namedRef{{Name: "head", Rev: "head"}, {Name: "main", Rev: "main"}}, func() {}, nil
	}
	t.Cleanup(func() { CheckoutRefs = old })
	tools := &CaseTools{r: &Runner{Scrub: nil}, t: Task{ID: "t1"}, f: CaseFacts{Head: "c1", PR: 9}, repo: Repo{Owner: "demo-app", Name: "demo-app"}}
	defer tools.close()
	at := EvidenceRef{Name: "head", Sha: commit("head")}.at()
	atMain := EvidenceRef{Name: "main", Sha: commit("main")}.at()
	for _, c := range []struct {
		name, tool string
		args       map[string]any
		out, err   string
	}{
		{"a line at the head", EvidenceLine, map[string]any{"path": "b.go", "line": 2.0, "ref": "head"}, "b.go:2 at " + at + ": var _ = Sym", ""},
		{"a path the head lacks", EvidenceAbsent, map[string]any{"path": "c.go", "ref": "head"}, "c.go is absent at " + at, ""},
		{"a text no line of main holds", EvidenceTextAbsent, map[string]any{"text": "onlyHead", "ref": "main"}, `no line of the tree at ` + atMain + ` holds "onlyHead" as a whole word`, ""},
		{"a text no line of a file holds", EvidenceTextAbsent, map[string]any{"path": "a.go", "text": "onlyHead", "ref": "head"}, `no line of a.go at ` + at + ` holds "onlyHead" as a whole word`, ""},
		{"a part of a word", EvidenceTextAbsent, map[string]any{"text": "only", "ref": "head"}, `no line of the tree at ` + at + ` holds "only" as a whole word`, ""},
		{"a path the head holds", EvidenceAbsent, map[string]any{"path": "a.go", "ref": "head"}, "", "a.go is at " + at + ": a file"},
		{"a text a line holds", EvidenceTextAbsent, map[string]any{"text": "onlyHead", "ref": "head"}, "", `a line at ` + at + ` holds "onlyHead": b.go:3:var onlyHead = 0`},
		{"a text a line of the file holds", EvidenceTextAbsent, map[string]any{"path": "b.go", "text": "onlyHead", "ref": "head"}, "", `a line of b.go at ` + at + ` holds "onlyHead"`},
		{"a line past the file's end", EvidenceLine, map[string]any{"path": "a.go", "line": 9.0, "ref": "head"}, "", fmt.Sprintf("a.go has %d lines at %s, not 9", 3, at)},
		{"a file the ref lacks", EvidenceLine, map[string]any{"path": "c.go", "line": 1.0, "ref": "head"}, "", "c.go is no file at " + at},
		{"a ref the checkout lacks", EvidenceAbsent, map[string]any{"path": "c.go", "ref": "tip"}, "", `ref "tip" is not searched here: use head or main`},
	} {
		out, _, err := tools.Tool(context.Background(), evidenceReads[c.tool], c.args)
		if got := fmt.Sprint(err); out != c.out || (c.err == "") != (err == nil) || c.err != "" && got != c.err {
			t.Errorf("%s: = (%q, %v), want (%q, %q)", c.name, out, err, c.out, c.err)
		}
	}
}

// A check's evidence is the check's state and description at the head the
// forge holds, under the head's commit. A head that holds no check of the
// name is refused, naming the checks it holds, and a card with no head is
// refused too.
func TestCheckEvidenceReadsTheChecksResultAtTheHead(t *testing.T) {
	const head = "1a2b3c4d5e6f"
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/repos/demo-app/demo-app/commits/"+head+"/status" {
			fmt.Fprint(w, `{"state":"failure","statuses":[{"status":"success","context":"pr / build","target_url":""},`+
				`{"status":"failure","context":"pr / test","description":"TestSlugTrims failed.","target_url":""}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(forge.Close)
	r := &Runner{forgejo: &Forgejo{BaseURL: forge.URL, BotUser: "factory-agent", BotPassword: "pw"}}
	card := Task{ID: "t1", Repository: "demo-app/demo-app", SHA: head}
	got, err := r.checkEvidence(context.Background(), card, head, "pr / test")
	if err != nil || got != `check "pr / test" at 1a2b3c4: failure, TestSlugTrims failed` {
		t.Fatalf("checkEvidence = (%q, %v), want the failed check at the head", got, err)
	}
	if got, err := r.checkEvidence(context.Background(), card, head, "PR / BUILD"); err != nil || got != `check "pr / build" at 1a2b3c4: success` {
		t.Fatalf("checkEvidence by another case = (%q, %v), want the check's own name kept", got, err)
	}
	if _, err := r.checkEvidence(context.Background(), card, head, "pr / lint"); err == nil || err.Error() != `the head 1a2b3c4 holds no check named "pr / lint"; its checks are pr / build and pr / test` {
		t.Fatalf("a check the head lacks = %v, want the head's checks named", err)
	}
	if _, err := r.checkEvidence(context.Background(), card, "", "pr / test"); err == nil || err.Error() != "the card has no head to read a check at" {
		t.Fatalf("a card with no head = %v, want it refused", err)
	}
}

// Only a drop takes a finding out of the next session's work. A remark is
// a note on a finding that still stands, so the session keeps it as a
// confirmed one, and a finding no rung judged stays too.
func TestSessionPartsKeepARemarkedFinding(t *testing.T) {
	f := CaseFacts{Findings: []string{"a", "b", "c"}, FindingTexts: map[string]string{"a": "the handler leaks the client", "b": "the log names no user", "c": "the test is slow"}}
	in := ActInput{Rung: 1, Res: Resolution{Action: ActHandover, Verdicts: map[string]CheckVerdict{
		"the handler leaks the client": {State: CheckDropped}, "the test is slow": {State: CheckRemark, Why: "a style preference"}}}}
	before, _ := new(Runner).sessionParts(f, in)
	want := []string{"Your one job: the log names no user\nThen, in order:\n- the test is slow"}
	if !slices.Equal(before, want) {
		t.Fatalf("the note's parts = %q, want the remarked finding kept and only the dropped one gone", before)
	}
	in.Res.Verdicts["the log names no user"] = CheckVerdict{State: CheckConfirmed}
	if before, _ = new(Runner).sessionParts(f, in); !slices.Equal(before, want) {
		t.Fatalf("the note's parts = %q, want a confirmed finding kept", before)
	}
}

// A hand_up whose reason kind is change_needs_human_approval is checked
// at the call: the card's change, read from the clone main against the
// head, must touch a path of a risk class the policy reserves for a
// human. A change that touches none, or that code cannot read, refuses
// the kind, naming the other reason kinds, and the refusal reaches the
// model once.
func TestPolicyClassNeedsAPathThePolicyReserves(t *testing.T) {
	risk := policy.Risk{Default: "normal", Classes: []policy.RiskClass{{Name: "normal", Outcome: policy.OutcomeAuto},
		{Name: "high", Outcome: policy.OutcomeRequiresApproval, Human: true}, {Name: "migration", Outcome: policy.OutcomeRequiresApproval, Migration: true}},
		Rules: []policy.RiskRule{{Paths: []string{"internal/policy/**"}, Class: "high"}, {Paths: []string{"migrations/**"}, Class: "migration"}}}
	r := &Runner{cfg: RunnerConfig{Policy: func() policy.Version { return policy.Version{Tree: policy.Tree{Document: policy.Document{Risk: risk}}} }}}
	ask := &CheckInAsk{Moment: CheckInGate, Findings: []CheckFinding{{Text: "a", Source: "review"}}}
	kind := `{"findings":[{"id":"f1","verdict":"confirmed"}],"decision":"hand_up","reason_kind":"%s","reason":"Only a human may approve a change to the policy tree."}`
	other := "Name what else only a human can act on: goal_conflict, spend_above_policy and access_factory_lacks, or answer another decision."
	for _, c := range []struct {
		name, paths, refusal string
		readErr              error
	}{
		{"a change under the policy tree", "internal/console/x.go\ninternal/policy/tree.go", "", nil},
		{"a migration", "migrations/001_x.sql", "", nil},
		{"a change of class normal", "internal/console/x.go", "`reason_kind` change_needs_human_approval: the card's change touches no path of a class the policy reserves for a human. " + other, nil},
		{"a change code cannot read", "", "`reason_kind` change_needs_human_approval could not be checked: the clone holds no main. " + other, errors.New("the clone holds no main")},
	} {
		chat := &scriptedChat{answers: []CheckinResponse{{Text: fmt.Sprintf(kind, CheckPolicyClass)}, {Text: fmt.Sprintf(kind, CheckGoalConflict)}}}
		out := r.runCheckin(context.Background(), "t-1", "checkin", ask, nil, chat, pathTools{paths: c.paths, err: c.readErr}, 12, 1.5, 1, 2000, time.Hour)
		if c.refusal == "" {
			if chat.calls != 1 || out.ReasonKind != CheckPolicyClass {
				t.Errorf("%s: kind %q after %d calls, want the kind kept after one call", c.name, out.ReasonKind, chat.calls)
			}
			continue
		}
		if chat.calls != 2 || !strings.Contains(chat.gots[1].Input, c.refusal) {
			t.Errorf("%s: after %d calls the repair round holds %q, want the refusal %q", c.name, chat.calls, chat.gots[min(chat.calls, len(chat.gots))-1].Input, c.refusal)
		}
	}
}

// pathTools answers the read of the card's changed paths.
type pathTools struct {
	paths string
	err   error
}

func (p pathTools) Tool(context.Context, string, map[string]any) (string, bool, error) {
	return p.paths, false, p.err
}
