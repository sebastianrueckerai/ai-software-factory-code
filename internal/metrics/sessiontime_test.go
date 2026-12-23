package metrics_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
)

// Tool hours are the session_time rows' tool_ms over the window: card
// #3108's third session spent 2724 ms in outline and 388 ms in grep.
func TestToolHoursSumTheRowsMilliseconds(t *testing.T) {
	s := factorydtest.Store(t, "metrics")
	put(t, s, card{id: "k1", repo: "sf/code", created: utc(10, 7, 8, 0), finished: utc(10, 8, 9, 0)})
	exec(t, s, `INSERT INTO events (at, repository, task_id, kind, actor, via, detail) VALUES ($1, 'sf/code', 'k1', 'session_time', 'factoryd', 'factoryd',
		'{"session": "s-1", "attempt": 3, "wall_ms": 1491514, "commands_ms": 315306, "classes": {}, "tool_ms": {"outline": 2724, "grep": 388}, "tool_calls": {"outline": 1, "grep": 10}}')`, utc(10, 8, 8, 0))
	got := reportOf(t, s, "sf/code").SessionTime.ToolHours
	if got["outline"] != 2724.0/3600000 || got["grep"] != 388.0/3600000 || len(got) != 2 {
		t.Errorf("tool hours = %v, want outline 2724 ms and grep 388 ms", got)
	}
}
