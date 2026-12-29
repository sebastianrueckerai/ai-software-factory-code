package factoryd

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// A summary over its cap is no fault of the review's answer: it is cut at a
// word, between characters of more than one byte, while the schema the
// model sees keeps the cap.
func TestALongReviewSummaryIsCutNotRefused(t *testing.T) {
	tool := prompts.AnswerTool(reflect.TypeFor[ReviewAnswer]())
	if got := tool.Parameters["properties"].(map[string]any)["summary"].(map[string]any)["maxLength"]; got != 500 {
		t.Errorf("the schema's summary maxLength %v, want 500", got)
	}
	args, faults, _ := tool.Check([]byte(`{"summary":"`+strings.Repeat("é ", 400)+`","findings":[],"strict_improvement":false}`), false)
	if len(faults) != 0 {
		t.Fatalf("faults %v, want none", faults)
	}
	// 550 characters end on a space: 274 pairs and one é stand before it
	if got, want := parseReview(string(args)).Summary, strings.Repeat("é ", 274)+"é…"; got != want {
		t.Errorf("summary %q, want %q", got, want)
	}
}
