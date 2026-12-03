package answers

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// The replan filing replaces the plan's criteria wholesale, so an answer that
// omits the list must be refused, not read as "no criteria".
func TestReplanRequiresItsCriteria(t *testing.T) {
	tool := prompts.AnswerTool(reflect.TypeFor[ReplanAnswer]())
	required, _ := tool.Parameters["required"].([]string)
	if !slices.Contains(required, "criteria") {
		t.Fatalf("file_replan requires %v, want criteria among them", required)
	}
	_, faults, _ := tool.Check([]byte(`{"spec":{},"summary":"s","cards":[]}`), false)
	if !slices.ContainsFunc(faults, func(f prompts.Fault) bool { return strings.Contains(f.Line, "criteria") }) {
		t.Fatalf("an answer without criteria raised %v, want a fault naming criteria", faults)
	}
}
