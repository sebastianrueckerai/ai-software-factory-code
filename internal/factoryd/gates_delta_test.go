package factoryd_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// A delta card names its rung as every planner's card does: an answer
// without one is refused at the answer's check, naming the field.
func TestADeltaCardWithoutARungIsRefused(t *testing.T) {
	tool := prompts.AnswerTool(reflect.TypeOf(factoryd.DeltaAnswer{}))
	card := `{"card":{"title":"Close the gap","why":"A criterion is unmet.","summary":"It adds the missing route.","brief":"Add the route.",` +
		`"directories":["internal/links"],"depends_on":[],"acceptance":[{"criterion":"links_crud","text":"POST /api/links answers 201"}]%s}}`
	_, faults, _ := tool.Check([]byte(fmt.Sprintf(card, "")), false)
	if !slices.ContainsFunc(faults, func(f prompts.Fault) bool { return f.Line == "card.rung: empty" }) {
		t.Fatalf("the faults of a card with no rung: %+v; want card.rung: empty", faults)
	}
	if _, faults, _ := tool.Check([]byte(fmt.Sprintf(card, `,"rung":"frontier","rung_reason":"the route touches the store"`)), false); len(faults) > 0 {
		t.Fatalf("the faults of a card with its rung: %+v; want none", faults)
	}
}
