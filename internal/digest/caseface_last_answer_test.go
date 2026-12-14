package digest_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// last_answer_suffix_gone_proven: no part of a case's face carries the
// processed-at line.
func TestNoPartOfACaseFaceCarriesTheProcessedAtLine(t *testing.T) {
	at := time.Date(2026, 11, 1, 21, 40, 0, 0, time.UTC)
	ask := factoryd.CaseAsk{At: at.Add(-time.Hour), Detail: map[string]any{"info": "What each answer does.",
		"recommendation": "handover: a fresh session fixes it", "recommended_by": "the factory agent"}}
	for _, tc := range []struct {
		name string
		c    factoryd.Case
	}{
		{"the ask's info", factoryd.Case{Kind: factoryd.CaseSessionCap, Problem: "#7 used its 3 sessions."}},
		{"the case's edit", factoryd.Case{Kind: factoryd.CaseAgentEscalate, Problem: "Use a replica?",
			Edit: &factoryd.CardEdit{Headline: "Use a replica?", Summary: "Postgres is shared.", AskAt: ask.At}}},
	} {
		face := factoryd.CaseFace(tc.c, kernel.Task{}, ask)
		for _, part := range []string{face.Ask, face.Money, face.Why, face.Info, face.Recommendation, face.Source, face.Summary, face.Detail} {
			if strings.Contains(part, "Last answer processed") {
				t.Errorf("%s: the face carries the processed-at line: %q", tc.name, part)
			}
		}
	}
}
