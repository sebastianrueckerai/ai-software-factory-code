package digest_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func flagReadPointer(session string, n int) string { return fmt.Sprintf("read %s n %d", session, n) }

func flagRfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// flagProof is one run as the gate_criteria line records it.
func flagProof(id, kind, suite, name, outcome string, met bool, line, message string) map[string]any {
	return map[string]any{"id": id, "kind": kind, "suite": suite, "name": name, "outcome": outcome, "met": met, "line": line, "message": message}
}

func flagCardStep(g *digestWorld, n int) string {
	g.t.Helper()
	out, err := g.r.CardStep(g.t.Context(), cardID, n, "card", flagReadPointer)
	if err != nil {
		g.t.Fatalf("CardStep(%d): %v", n, err)
	}
	return out
}

// stateGuardLine is the gate's line for a test that failed; its id is the
// first 12 hex of the sha256 of the lowercased text, by sha256sum.
const (
	flagStateGuardLine = "criterion state_guard: TestState in ./internal/auth failed: Failed --- FAIL: TestState (0.01s)"
	flagStateGuardID   = "765189771a32"
)

// The gate writes its rows before its line: the step stands at the line's
// start, before the rows it produced.
func TestADigestShowsTheGatesRunAsAProofsStep(t *testing.T) {
	g := newDigest(t, 60, nil)
	loginLine := "criterion green_login: TestLogin in ./internal/auth passed"
	allGreen := "criterion all_green: suite ./... passed (1200 passed, 14 skipped)"
	g.line(32, "gate_criteria", map[string]any{"pr": 12, "commit": "8e3a1b0c9d", "started": flagRfc3339(g.at(29)),
		"proofs": []map[string]any{
			flagProof("green_login", factoryd.CriterionTest, "./internal/auth", "TestLogin", "passed", true, loginLine, ""),
			flagProof("state_guard", factoryd.CriterionTest, "./internal/auth", "TestState", "failed", false, flagStateGuardLine, "Failed\n--- FAIL: TestState (0.01s)"),
			flagProof("all_green", factoryd.CriterionInvariant, "./...", "", "passed", true, allGreen, "1200 passed, 14 skipped")},
		"holdouts": []map[string]any{{"id": "holdout-1", "verdict": "red"}}, "findings": []string{flagStateGuardLine}})
	if err := g.pg.PutCriteriaVerdicts(t.Context(), cardID, factoryd.CriteriaSourceGate, kernel.FactoryDecider, []factoryd.CriterionVerdict{
		{Criterion: "green_login", Verdict: "met", Evidence: loginLine},
		{Criterion: "state_guard", Verdict: "unmet", Evidence: flagStateGuardLine}}); err != nil {
		t.Fatal(err)
	}
	d := g.digest()
	want := []factoryd.DigestStep{
		{Kind: "proofs", Actor: "gate", Outcome: "at 8e3a1b0: 1 met, 1 unmet, invariant ./... green, findings " + flagStateGuardID,
			Findings: []string{flagStateGuardID}},
		{Kind: "criteria", Actor: "gate", Outcome: "green_login met, state_guard unmet"},
	}
	if len(d.Steps) != 3 || d.Steps[0].Kind != "filed" || !d.Steps[1].At.Equal(g.at(29)) {
		t.Fatalf("Steps = %+v, want filed, proofs at +0:29, criteria", d.Steps)
	}
	for i, w := range want {
		if s := d.Steps[i+1]; s.Kind != w.Kind || s.Actor != w.Actor || s.Outcome != w.Outcome || !slices.Equal(s.Findings, w.Findings) {
			t.Fatalf("step %d = %+v, want %+v", i+2, s, w)
		}
	}
	render := d.Render()
	for _, w := range []string{"proofs by gate", "criteria by gate"} {
		if !strings.Contains(render, w) {
			t.Fatalf("Render =\n%s\nwant it to hold %q", render, w)
		}
	}
	proofs := flagCardStep(g, 2)
	for _, w := range []string{"\npull request #12 at 8e3a1b0c9d\n", "\ngreen_login met: " + loginLine + "\n",
		"\nstate_guard unmet: " + flagStateGuardLine + "\n  Failed\n  --- FAIL: TestState (0.01s)\n",
		"\nall_green met: " + allGreen + "\n  1200 passed, 14 skipped\n"} {
		if !strings.Contains(proofs, w) {
			t.Fatalf("CardStep(2) =\n%s\nwant it to hold\n%s", proofs, w)
		}
	}
	if w, verdicts := "state_guard unmet, source gate\n  evidence: "+flagStateGuardLine, flagCardStep(g, 3); !strings.Contains(verdicts, w) {
		t.Fatalf("CardStep(3) =\n%s\nwant it to hold\n%s", verdicts, w)
	}
	for _, surface := range []string{render, proofs} {
		for _, hidden := range []string{"door_state", "holdout"} {
			if strings.Contains(surface, hidden) {
				t.Fatalf("a digest surface holds %q:\n%s", hidden, surface)
			}
		}
	}
}
