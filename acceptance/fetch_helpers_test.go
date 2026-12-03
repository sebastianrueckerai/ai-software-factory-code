package acceptance

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// fetchCall is Call with a tool_schema call ahead of the first call to each
// rare tool of the project agent, as the agent fetches a schema before it
// calls the tool, and a manual call of the tool's topic ahead of the first
// call to each tool with instructions, as its first call would otherwise
// answer with them. The ids count from first over the fetches and the calls
// together.
func fetchCall(first int, nameArgs ...string) string {
	var out, fetched []string
	for i := 0; i < len(nameArgs); i += 2 {
		if name := nameArgs[i]; isRare(name) && !slices.Contains(fetched, name) {
			fetched = append(fetched, name)
			out = append(out, console.ToolSchemaName, fmt.Sprintf(`{"name":%q}`, name))
		} else if instructed(name) && !slices.Contains(fetched, name) {
			fetched = append(fetched, name)
			out = append(out, policy.ToolManual, fmt.Sprintf(`{"topic":%q}`, name))
		}
	}
	return Call(first, append(out, nameArgs...)...)
}

// instructed is whether the project agent's tool hands out instructions at
// its first call in a thread.
func instructed(tool string) bool {
	_, _, ok := prompts.Gate("project-agent", tool, policy.StepChange{})
	return ok
}

func isRare(tool string) bool {
	profile, _ := prompts.ProfileOf("project-agent", policy.StepChange{})
	return slices.Contains(profile.Tools.Rare, tool)
}

// afterFetch is a turn's stream events without the tool_schema block that
// opens a turn calling a rare tool: it fails when a rare tool's turn does not
// open with that block naming the tool, or a core tool's turn holds one. The
// block's result is the schema in the thread's first turn and a note that it
// stands in a later one, so only its call is asserted.
func afterFetch(t *testing.T, events []string, tool string) []string {
	t.Helper()
	has := len(events) > 0 && strings.HasPrefix(events[0], `tool {"arguments":{"name":"`+tool+`"},"duration_ms":0,"name":"`+console.ToolSchemaName+`"`)
	if has != isRare(tool) {
		t.Fatalf("the turn of %s opens with a tool_schema block = %t, want %t:\n%s", tool, has, isRare(tool), strings.Join(events, "\n"))
	}
	if has {
		events = events[1:]
	}
	read := len(events) > 0 && strings.HasPrefix(events[0], `tool {"arguments":{"topic":"`+tool+`"},"duration_ms":0,"name":"`+policy.ToolManual+`"`)
	if read != instructed(tool) {
		t.Fatalf("the turn of %s opens with a manual block = %t, want %t:\n%s", tool, read, instructed(tool), strings.Join(events, "\n"))
	}
	if read {
		events = events[1:]
	}
	return events
}

// afterFetchSSE is afterFetch over a parsed stream.
func afterFetchSSE(t *testing.T, stream []sseEvent, tool string) []sseEvent {
	t.Helper()
	has := len(stream) > 0 && stream[0].Kind == "tool" && stream[0].Data["name"] == console.ToolSchemaName &&
		stream[0].Data["arguments"].(map[string]any)["name"] == tool
	if has != isRare(tool) {
		t.Fatalf("the turn of %s opens with a tool_schema block = %t, want %t: %v", tool, has, isRare(tool), kindsOf(stream))
	}
	if has {
		stream = stream[1:]
	}
	read := len(stream) > 0 && stream[0].Kind == "tool" && stream[0].Data["name"] == policy.ToolManual &&
		stream[0].Data["arguments"].(map[string]any)["topic"] == tool
	if read != instructed(tool) {
		t.Fatalf("the turn of %s opens with a manual block = %t, want %t: %v", tool, read, instructed(tool), kindsOf(stream))
	}
	if read {
		stream = stream[1:]
	}
	return stream
}
