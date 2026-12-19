package session_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

func commandLine(tool string, exit int, output string) string {
	d := map[string]any{"command": "bash check", "exit": exit, "output": output}
	if tool != "" {
		d["tool"] = tool
	}
	return envLine(harness.Event{Kind: harness.EventCommand, Detail: d}) + "\n"
}

// Session one fails the check two times and then passes it: the agent corrected both rules, so no row. Session two
// fails its last check on rule a (two lines) and rule b, and a bash command after it names rule c, which is no
// check: one row each for a and b. Session three ends on a again: a 2, b 1. With the table gone the session still
// ends well.
func TestASessionStoresTheRefusalsOfItsLastCheck(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "fix it", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	ctx := context.Background()
	count := func(rule string) int {
		t.Helper()
		n, err := codehealth.NewStore(w.pg.DB()).RefusalCount(ctx, "t1", rule)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	run := func(attempt int, parts ...string) {
		t.Helper()
		if _, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: attempt, Model: "factory/small"}, strings.Join(parts, "")+resultLine(true, "done")); err != nil {
			t.Fatalf("RunSession %d: %v", attempt, err)
		}
	}
	run(1,
		commandLine("check", 1, "structure/a: one\nstructure/a: two\n"),
		commandLine("check", 1, "structure/a: one\nstructure/b: three\n"),
		commandLine("check", 0, "structure/c: passing\n"))
	if a, b, c := count("structure/a"), count("structure/b"), count("structure/c"); a != 0 || b != 0 || c != 0 {
		t.Fatalf("rows after session one: a %d, b %d, c %d, want 0, 0, 0", a, b, c)
	}
	run(2,
		commandLine("check", 1, "structure/b: three\n"),
		commandLine("check", 1, "structure/a: one\nstructure/a: two\nstructure/b: three\n"),
		commandLine("", 1, "structure/c: shell\n"))
	if a, b, c := count("structure/a"), count("structure/b"), count("structure/c"); a != 1 || b != 1 || c != 0 {
		t.Fatalf("rows after session two: a %d, b %d, c %d, want 1, 1, 0", a, b, c)
	}
	run(3, commandLine("check", 2, "structure/a: again\n"))
	if a, b := count("structure/a"), count("structure/b"); a != 2 || b != 1 {
		t.Fatalf("rows after session three: a %d, b %d, want 2, 1", a, b)
	}
	if _, err := w.pg.DB().ExecContext(ctx, `DROP TABLE structure_refusals`); err != nil {
		t.Fatal(err)
	}
	run(4, commandLine("check", 1, "structure/a: lost\n"))
}
