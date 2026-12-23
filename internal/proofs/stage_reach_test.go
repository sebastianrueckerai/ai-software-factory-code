package proofs_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// boardPlan is the first stage of a plan of two, as the whiteboard's was:
// stage board-format builds internal/board, and the import route is
// boards-api's, a stage ahead with no cards yet.
func boardPlan() plans.Plan {
	return plans.Plan{Spec: &plans.Spec{Outcome: "A board is one markdown file with a mermaid block."}, Stage: "board-format",
		Stages: []plans.Stage{
			{ID: "board-format", Title: "Board text", Summary: "Package board parses and writes the board text."},
			{ID: "boards-api", Title: "Boards API", Summary: "The routes under /api/boards, POST /api/boards/import among them.", After: []string{"board-format"}}},
		Cards: []plans.PlanCard{
			{Key: "board-model", Role: kernel.RoleFoundation, Stage: "board-format", Summary: "The model, Parse and Text", Directories: []string{"internal/board"}},
			{Key: "board-format-integration", Role: kernel.RoleIntegration, Stage: "board-format", Summary: "Round trip and the go.mod guard", Directories: []string{"internal/board", "deploy/"}}}}
}

// The prover's guide names the running stage and what its gate's head
// holds, board-format's cards in internal/board, and puts the import route
// among the stages ahead, which no test reaches.
func TestTheProversGuideNamesWhatTheHeadOfItsStagesGateHolds(t *testing.T) {
	holdout := gateresults.PlanProof{Idx: 3, ID: "class_unknown_id", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed,
		Claim: "A class line naming an id that no node declares is refused, naming the line and the id."}
	guide := factoryd.ProverGuide(boardPlan(), []gateresults.PlanProof{holdout}, nil)
	built, ahead, found := strings.Cut(guide, "The stages ahead build only after that gate, so no test reaches their work:\n")
	if !found {
		t.Fatalf("the guide names no stage ahead:\n%s", guide)
	}
	want := "The plan runs in stages, and this is stage 1 of 2, board-format (Board text). Every test runs at that stage's integration card's gate, on main with the work of the cards below, so it must pass there and reach only what main and these cards build:\n" +
		"- board-model, in internal/board: The model, Parse and Text.\n" +
		"- board-format-integration, in internal/board, deploy/: Round trip and the go.mod guard.\n"
	if !strings.HasSuffix(built, want) {
		t.Errorf("the guide does not end its built part with\n%s\nin\n%s", want, guide)
	}
	if strings.Contains(built, "/api/boards/import") {
		t.Errorf("the guide lists the import route as built:\n%s", guide)
	}
	if want := "- boards-api (Boards API): The routes under /api/boards, POST /api/boards/import among them."; ahead != want {
		t.Errorf("the stages ahead = %q, want %q", ahead, want)
	}
}

// The judgment reads the stages up to the running one: boards-api, ahead,
// and its route stay out of its input, so a test that needs them has no
// card of its input that builds them.
func TestTheJudgmentReadsNoStageAhead(t *testing.T) {
	raw, err := json.Marshal(factoryd.JudgmentInput(boardPlan(), nil))
	if err != nil {
		t.Fatal(err)
	}
	var in struct{ Stages []plans.Stage }
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range in.Stages {
		ids = append(ids, s.ID)
	}
	if !slices.Equal(ids, []string{"board-format"}) || strings.Contains(string(raw), "/api/boards/import") {
		t.Fatalf("the judgment reads stages %q, want board-format alone and no import route: %s", ids, raw)
	}
}
