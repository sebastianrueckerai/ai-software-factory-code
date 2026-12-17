package factoryd

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
)

// HelpersOf are card id's helper tasks among tasks that have not ended,
// oldest first, as the board's reads put them on the card (Helpers).
func HelpersOf(tasks []cardfaces.BoardTask, id string) []cardfaces.BoardTask {
	var out []cardfaces.BoardTask
	for _, h := range tasks {
		if h.Parent == id && kernel.IsReport(h.Task) && !kernel.Final(h.Status) {
			out = append(out, h)
		}
	}
	slices.SortStableFunc(out, func(a, b cardfaces.BoardTask) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	return out
}

// CursorOf is the cursor of t, the last card of a page.
func CursorOf(t kernel.Task) Cursor { return Cursor{At: arrival(t), ID: t.ID} }

// arrival is when finished card t arrived in its column, as the console
// orders it: its finish stamp, else its filing.
func arrival(t kernel.Task) time.Time {
	if t.FinishedAt != nil {
		return *t.FinishedAt
	}
	return t.CreatedAt
}

// SortBoardTasks orders open tasks in memory as BoardTasks' ORDER BY
// does: most urgent first, then by finish time, newest first, a finish
// stamp missing last. The in-memory fakes sort with it, so the test path
// and the store cannot drift apart; ties keep their order, where the SQL
// tie-breaks by id.
func SortBoardTasks(tasks []cardfaces.BoardTask) {
	slices.SortStableFunc(tasks, func(a, b cardfaces.BoardTask) int {
		return cmp.Or(cmp.Compare(b.Priority, a.Priority), byFinish(a.Task, b.Task))
	})
}

// FinishedPage is FinishedTasks over tasks in memory, for the fakes,
// which keep no dependencies: a card without a finish stamp is in the
// window. A done card whose change is not live yet is no finished card, as
// FinishedTasks reads it; the fakes model a chain row as the task's
// ChainState at its arrival. A helper task is no card, and a card whose
// helper has not ended stays past the window with its helpers on it.
func FinishedPage(tasks []cardfaces.BoardTask, q FinishedQuery) ([]cardfaces.BoardTask, int) {
	order := func(a, b kernel.Task) int {
		by := arrival(b).Compare(arrival(a))
		if q.Oldest {
			by = -by
		}
		return cmp.Or(by, cmp.Compare(a.ID, b.ID))
	}
	var out []cardfaces.BoardTask
	for _, t := range tasks {
		t.Helpers = HelpersOf(tasks, t.ID)
		if t.Repository == q.Repository && slices.Contains(q.Statuses, t.Status) && t.Kind != kernel.KindChat && !kernel.IsReport(t.Task) &&
			(t.FinishedAt == nil || t.FinishedAt.After(q.Since) || len(t.Helpers) > 0) && (q.After.ID == "" || order(kernel.Task{ID: q.After.ID, FinishedAt: &q.After.At}, t.Task) < 0) &&
			(t.Status != "done" || DeployLive(tasks, t)) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b cardfaces.BoardTask) int { return order(a.Task, b.Task) })
	rest := len(out)
	if q.Limit > 0 {
		out = out[:min(q.Limit, len(out))]
	}
	return out, rest
}

// byFinish compares two cards by their finish stamps, newest first, a
// stamp missing last.
func byFinish(a, b kernel.Task) int {
	switch {
	case a.FinishedAt == nil && b.FinishedAt == nil:
		return 0
	case a.FinishedAt == nil:
		return 1
	case b.FinishedAt == nil:
		return -1
	}
	return b.FinishedAt.Compare(*a.FinishedAt)
}

// DeployLive is deployLive for the fakes: a card without a pull request,
// or whose chain verdict went green, or that no chain names and that
// arrived before the first chain the set records. A chain that names it
// as not green keeps it waiting.
func DeployLive(tasks []cardfaces.BoardTask, t cardfaces.BoardTask) bool {
	if t.PRNumber == 0 || t.ChainState == "success" {
		return true
	}
	if t.ChainState != "" {
		return false
	}
	for _, o := range tasks {
		if o.ChainState != "" && !arrival(o.Task).After(arrival(t.Task)) {
			return false
		}
	}
	return true
}
