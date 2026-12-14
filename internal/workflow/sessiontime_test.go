package workflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// A session's transcript reads as its time rows: bash commands by their
// command class, failed bash by its command, tools by their name, and a
// quiet session by its wall time alone.
func TestSessionTimeOfReadsTheTranscriptIntoTimeRows(t *testing.T) {
	start := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	events := []harness.Event{
		{Time: start, Kind: harness.EventCommand, Detail: map[string]any{"command": "go test ./...", "duration_ms": 12000.0}},
		{Time: start.Add(time.Minute), Kind: harness.EventCommand, Detail: map[string]any{"command": "go build ./...", "duration_ms": 8000.0}},
		{Time: start.Add(2 * time.Minute), Kind: harness.EventCommand, Detail: map[string]any{"command": "go test ./...", "duration_ms": 30000.0, "success": false, "command_line": "go test ./internal/app"}},
		{Time: start.Add(3 * time.Minute), Kind: harness.EventToolCall, Detail: map[string]any{"tool": "bash", "args": map[string]any{"command": "ls"}, "duration_ms": 500.0}},
		{Time: start.Add(4 * time.Minute), Kind: harness.EventToolCall, Detail: map[string]any{"tool": "edit_file", "duration_ms": 1500.0}},
	}
	f := factoryd.SessionTimeOf(events, func(string) string { return "the repo's build" })
	cls := f.Classes["the repo's build"]
	if cls == nil || cls.Total != 50*time.Second+500*time.Millisecond || cls.Count != 4 {
		t.Fatalf("class row = %+v, want the bash commands' total and count", cls)
	}
	if len(cls.Runs) != 4 {
		t.Fatalf("runs = %v, want each command's time in order", cls.Runs)
	}
	if got := f.Tools["edit_file"]; got != 1500*time.Millisecond {
		t.Fatalf("tool row = %v, want edit_file's 1.5s", got)
	}
	quiet := factoryd.SessionTimeOf(nil, func(string) string { return "x" })
	if len(quiet.Classes) != 0 || quiet.Commands != 0 {
		t.Fatalf("a quiet session reads no rows: %+v", quiet)
	}
}
