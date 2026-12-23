package factoryd_test

import (
	"maps"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// A session's tools count by call, not by event: one apply_patch that
// writes two files is one call of 10 ms, and a write's file change is
// its one call. The row names each figure by its unit: tool_ms holds
// milliseconds, tool_calls counts.
func TestASessionsToolsCountTheirCalls(t *testing.T) {
	ev := func(kind harness.EventKind, call, tool string, ms float64) harness.Event {
		return harness.Event{Kind: kind, Detail: map[string]any{"call_id": call, "tool": tool, "duration_ms": ms}}
	}
	f := factoryd.SessionTimeOf([]harness.Event{
		ev(harness.EventFileChange, "c1", "edit", 20),
		ev(harness.EventToolCall, "c2", "read", 12),
		ev(harness.EventFileChange, "c3", "write", 30),
		ev(harness.EventFileChange, "c4", "write", 47),
		ev(harness.EventFileChange, "c5", "apply_patch", 10),
		ev(harness.EventFileChange, "c5", "apply_patch", 10),
	}, func(string) string { return "" })
	ms := map[string]time.Duration{"edit": 20 * time.Millisecond, "read": 12 * time.Millisecond, "write": 77 * time.Millisecond, "apply_patch": 10 * time.Millisecond}
	if !maps.Equal(f.ToolTime, ms) {
		t.Errorf("ToolTime = %v, want %v", f.ToolTime, ms)
	}
	if calls := map[string]int{"edit": 1, "read": 1, "write": 2, "apply_patch": 1}; !maps.Equal(f.ToolCalls, calls) {
		t.Errorf("ToolCalls = %v, want %v", f.ToolCalls, calls)
	}
	d := f.Event("t-1", "sf/code", 13, time.Now()).Detail
	if got := d["tool_calls"]; !maps.Equal(got.(map[string]any), map[string]any{"edit": 1, "read": 1, "write": 2, "apply_patch": 1}) {
		t.Errorf("the row's tool_calls = %v", got)
	}
	if got := d["tool_ms"]; !maps.Equal(got.(map[string]any), map[string]any{"edit": int64(20), "read": int64(12), "write": int64(77), "apply_patch": int64(10)}) {
		t.Errorf("the row's tool_ms = %v", got)
	}
	if _, ok := d["tools"]; ok {
		t.Errorf("the row keeps a unitless tools key: %v", d["tools"])
	}
}
