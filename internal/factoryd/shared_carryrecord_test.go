package factoryd

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

var carryAt = time.Date(2026, 10, 28, 23, 3, 32, 0, time.UTC)

func carryRecord(t *testing.T, evs ...harness.Event) []byte {
	t.Helper()
	var b []byte
	for _, ev := range evs {
		ev.Time = carryAt
		line, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		b = append(b, line...)
		b = append(b, '\n')
	}
	return b
}

func todoEv(todos ...[2]string) harness.Event {
	var l []any
	for _, td := range todos {
		l = append(l, map[string]any{"status": td[0], "content": td[1]})
	}
	d := map[string]any{"tool": "todowrite", "status": "completed", "args": map[string]any{"todos": l}}
	return harness.Event{Kind: harness.EventToolCall, Detail: d}
}

func fileEv(path string) harness.Event {
	return harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": path}}
}
