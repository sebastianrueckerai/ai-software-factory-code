package console

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
)

const codeBoard = "/?project=ai-software-factory-code"

// ghostIn is the ghost article of routine name on the code project's board.
func ghostIn(t *testing.T, section, name string) string {
	t.Helper()
	i := strings.Index(section, `data-ghost="ai-software-factory-code/`+name+`"`)
	if i < 0 {
		t.Fatalf("ghost %s missing:\n%s", name, section)
	}
	start := strings.LastIndex(section[:i], "<article")
	return section[start : i+strings.Index(section[i:], "</article>")]
}

// soonBump is the weekly bump 20 minutes before its run, its last card
// #781 done two days after it was filed.
func soonBump() upkeep.RoutineView {
	v := weeklyBump()
	v.Next, v.Soon, v.NextWords, v.NextLayout = time.Now().Add(20*time.Minute+30*time.Second), true, "Mon 06:00", "Mon 15:04"
	filed := time.Now().Add(-7 * 24 * time.Hour)
	v.Last = factoryd.RoutineRun{Project: v.Project, Routine: v.Routine.Name, Run: 14, Started: filed, Ended: filed.Add(50 * time.Hour),
		Trigger: "cron", TaskID: "t-781", Issue: 781, Outcome: "done"}
	return v
}

// audit is an agent routine every 20 merges at 14 of them.
func audit() upkeep.RoutineView {
	return upkeep.RoutineView{Project: "ai-software-factory-code",
		Routine: policy.Routine{Name: "audit", Title: "Audit", Files: policy.FilesAgent, Schedule: []policy.Trigger{{Merges: 20}}},
		State:   upkeep.RoutineState{Project: "ai-software-factory-code", Routine: "audit", Merges: 14}, MergesLeft: 6,
		NextWords: "after 6 more merges", Column: "queued"}
}

// A human who reads the project but does not write it sees the ghosts
// without acts and without a door to the routine's drawer.
func TestGhostsForAReader(t *testing.T) {
	r := newRig(t)
	r.routines.views = []upkeep.RoutineView{audit(), soonBump()}
	ak, _ := r.readerOfCode(t, "anna")
	rec := r.do(httptest.NewRequest(http.MethodGet, codeBoard, nil), ak)
	if rec.Code != http.StatusOK {
		t.Fatalf("anna's board = %d", rec.Code)
	}
	g := ghostIn(t, col(t, rec.Body.String(), "Queued"), "weekly-bump")
	if strings.Contains(g, `class="acts"`) || strings.Contains(g, "/skip") || strings.Contains(g, "/run") || strings.Contains(g, "data-routine") {
		t.Fatalf("a reader is offered the acts or the drawer:\n%s", g)
	}
}
