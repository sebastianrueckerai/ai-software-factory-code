package gates_test

import (
	"slices"
	"strings"
	"time"
)

// g3Mark is the mark the criteria gate files its runs under: the plan's revision and the
// states of its cards.
func g3Mark(r *rig) string {
	r.t.Helper()
	var marks []string
	for _, id := range []string{"card-foundation", "t-int"} {
		c, ok, err := r.pg.Task(r.t.Context(), id)
		if err != nil || !ok {
			r.t.Fatalf("card %s: %v %v", id, ok, err)
		}
		m := c.ID + ":" + c.Status
		if c.FinishedAt != nil {
			m += "@" + c.FinishedAt.UTC().Format(time.RFC3339Nano)
		}
		marks = append(marks, m)
	}
	slices.Sort(marks)
	return "rev 1 " + strings.Join(marks, " ")
}
