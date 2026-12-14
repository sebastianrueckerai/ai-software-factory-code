package ladder_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func boundOf(n int) func(*policy.Tree) {
	return func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.WorkInProgress = n
		tree.Projects[demoProject] = p
	}
}

// A held card back at the work bound takes no slot: a running or reviewing
// card is parked back as queued, a held waiter neither blocks a fresh card
// nor stands ahead of a resumed one, and the release card's end ends the
// hold on the card's next ask, naming the release.
func TestAHeldCardTakesNoSlotAtTheWorkBound(t *testing.T) {
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	hold := func(t *testing.T, w *world, id, release string) {
		t.Helper()
		if ok, err := w.pg.SetCardHold(t.Context(), id, kernel.CardHold{Reason: "out of the way", Release: release, By: "sebastian", At: at}); err != nil || !ok {
			t.Fatalf("SetCardHold(%s) = %v, %v", id, ok, err)
		}
	}
	park := func(t *testing.T, w *world, id string) {
		t.Helper()
		if moved, err := w.pg.SetResumeWait(t.Context(), id, "on hold: out of the way", at); err != nil || !moved {
			t.Fatalf("SetResumeWait(%s) = %v, %v", id, moved, err)
		}
	}
	task := func(t *testing.T, w *world, id, status string) {
		t.Helper()
		w.card(id, status)
		w.exec(`UPDATE tasks SET source = 'webhook' WHERE id = $1`, id)
	}
	read := func(t *testing.T, w *world, id string) kernel.Task {
		t.Helper()
		c, _, err := w.pg.Task(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	t.Run("a running card is parked back and frees the slot for the card behind it", func(t *testing.T) {
		w := newWorldFor(t, boundOf(1))
		task(t, w, "a", "running")
		task(t, w, "b", "queued")
		hold(t, w, "a", "")
		slot, err := w.r.AdmitResume(t.Context(), "a", at)
		if err != nil || slot.Granted {
			t.Fatalf("AdmitResume = %+v, %v; want not granted", slot, err)
		}
		if a := read(t, w, "a"); a.Status != "queued" || a.ResumedAt == nil || a.QueueReason != "on hold: out of the way" {
			t.Fatalf("the held card = %s, resumed %v, reason %q; want it queued behind its hold", a.Status, a.ResumedAt, a.QueueReason)
		}
		if err := bound(w).Start(t.Context(), "b"); err != nil || !slices.Contains(w.wf.started, "b") || slices.Contains(w.wf.started, "a") {
			t.Fatalf("the card behind started %v (%v), want b admitted and not a", w.wf.started, err)
		}
	})
	t.Run("a held card back from review is parked the same way", func(t *testing.T) {
		w := newWorldFor(t, boundOf(2))
		task(t, w, "a", "in-review")
		w.exec(`UPDATE tasks SET hold_at = $1, hold_by = 'sebastian', hold_reason = 'out of the way' WHERE id = 'a'`, at)
		if slot, err := w.r.AdmitResume(t.Context(), "a", at); err != nil || slot.Granted {
			t.Fatalf("AdmitResume = %+v, %v; want not granted", slot, err)
		}
		if a := read(t, w, "a"); a.Status != "queued" || a.ResumedAt == nil || !a.ResumedAt.Equal(at) {
			t.Fatalf("the held card = %s, resumed %v; want it queued at the hold's moment", a.Status, a.ResumedAt)
		}
	})
	t.Run("a held waiter blocks no fresh card and stands ahead of no resumed one", func(t *testing.T) {
		w := newWorldFor(t, boundOf(2))
		task(t, w, "a", "running")
		task(t, w, "b", "queued")
		hold(t, w, "a", "")
		park(t, w, "a")
		if err := bound(w).Start(t.Context(), "b"); err != nil {
			t.Fatal(err)
		}
		if b := read(t, w, "b"); b.AdmittedAt == nil || b.QueueReason != "" || !slices.Contains(w.wf.started, "b") {
			t.Fatalf("b admitted %v, reason %q, started %v; want it admitted with no reason", b.AdmittedAt, b.QueueReason, w.wf.started)
		}

		w = newWorldFor(t, boundOf(1))
		task(t, w, "a", "running")
		task(t, w, "c", "waiting-human")
		hold(t, w, "a", "")
		park(t, w, "a")
		if moved, err := w.pg.SetResumeWait(t.Context(), "c", "resumed: x", at.Add(time.Minute)); err != nil || !moved {
			t.Fatalf("SetResumeWait(c) = %v, %v", moved, err)
		}
		if slot, err := w.r.AdmitResume(t.Context(), "c", at.Add(time.Minute)); err != nil || !slot.Granted {
			t.Fatalf("AdmitResume(c) = %+v, %v; want granted past the held card", slot, err)
		}
	})
	t.Run("the release card's end ends the parked hold", func(t *testing.T) {
		w := newWorldFor(t, boundOf(1))
		task(t, w, "a", "running")
		task(t, w, "r", "running")
		hold(t, w, "a", "r")
		park(t, w, "a")
		w.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 'r'`)
		if slot, err := w.r.AdmitResume(t.Context(), "a", at); err != nil || !slot.Granted {
			t.Fatalf("AdmitResume = %+v, %v; want granted", slot, err)
		}
		if a := read(t, w, "a"); a.Hold != nil || a.Status != "running" {
			t.Fatalf("a = %s, hold %+v; want running, no hold", a.Status, a.Hold)
		}
		ended := w.rows("a", factoryd.EventCardHoldEnded)
		if len(ended) != 1 || ended[0].Detail["release"] != float64(read(t, w, "r").IssueNumber) {
			t.Fatalf("hold-ended rows = %+v, want one naming the release card's issue", ended)
		}
	})
}
