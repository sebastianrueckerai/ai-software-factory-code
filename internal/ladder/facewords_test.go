package ladder_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// TestAMonitorFaceMasksASecretAndNeutralisesAMention: a monitor flag's reason
// is agent-derived, so neither the case's problem nor any word of its face
// carries the configured secret, a bearer token, a mention or a credential
// in a link, and the problem is the flag's own ask.
func TestAMonitorFaceMasksASecretAndNeutralisesAMention(t *testing.T) {
	scrub := redact.New("hunter2-configured-secret")
	reason := "Monitor flag: hunter2-configured-secret Authorization: Bearer abcdefghijklmnop1234567890 @everyone https://user:pass@host.example/x"
	card := kernel.Task{ID: "t-1", Repository: "linkshort/linkshort", IssueNumber: 7}
	c, err := factoryd.TripCase(card, factoryd.CaseFacts{}, factoryd.TripInput{TaskID: card.ID, Reason: reason, Kind: factoryd.CaseMonitorFlag,
		StateKey: "k", Extra: map[string]any{"flag": "wait_over_bound"}}, scrub.String)
	if err != nil {
		t.Fatal(err)
	}
	facts := factoryd.Facts{CaseFacts: factoryd.FactsOf(c), Card: card}
	face := factoryd.FaceOf(c, facts)
	shown := strings.Join([]string{c.Problem, face.Ask, face.Why, face.Story.Planned, face.Story.Happened, face.Story.Left}, "\n")
	for _, leak := range []string{"hunter2-configured-secret", "abcdefghijklmnop1234567890", "@everyone", "user:pass"} {
		if strings.Contains(shown, leak) {
			t.Errorf("the face holds %q:\n%s", leak, shown)
		}
	}
	facts.Case = c
	if want := factoryd.FlagFaces["wait_over_bound"].Ask(facts); c.Problem != want || face.Ask != want {
		t.Errorf("the problem %q and the ask %q, want the flag's own %q", c.Problem, face.Ask, want)
	}
}
