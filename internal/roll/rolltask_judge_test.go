package roll_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// status is the roller's verdict on sha, "" when none was posted.
func (w *rtWorld) status(sha string) (state, description string) {
	w.t.Helper()
	got, err := w.fj.CombinedStatus(context.Background(), "sf", "ai-software-factory-code", sha)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, s := range got.Statuses {
		if s.Context == "factory/roll" {
			return s.State, s.Description
		}
	}
	return "", ""
}

func (w *rtWorld) request(sha string) (factoryd.RollRequest, bool) {
	w.t.Helper()
	var r factoryd.RollRequest
	err := w.store.DB().QueryRowContext(context.Background(), `SELECT sha, state, coalesce(task_id, ''), run_id FROM roll_requests WHERE sha = $1`, sha).Scan(&r.SHA, &r.State, &r.TaskID, &r.RunID)
	return r, err == nil
}

// A commit whose images are main's pins rolls nothing: it is judged
// skipped, no task is filed, and its commit reads live.
func TestACommitThatChangesNoImageIsSkippedAndReadsLive(t *testing.T) {
	w := newRtWorld(t)
	sha := w.push("docs only", map[string]string{"README.md": "more\n"}, "success", true)
	w.publishCommit(sha, w.pins)
	w.polls(2)
	if r, ok := w.request(sha); !ok || r.State != factoryd.RollSkipped || r.TaskID != "" {
		t.Fatalf("request = %+v, %v; want skipped with no task", r, ok)
	}
	if st, d := w.status(sha); st != "success" || !strings.Contains(d, "no image changed") {
		t.Fatalf("status = %q %q", st, d)
	}
	if _, open, _ := w.store.OpenRollTask(context.Background(), rtCode); open {
		t.Fatal("a roll task was filed")
	}
}

// A run whose images are not all green is not judged yet.
func TestARunWhoseImagesAreNotGreenIsNotJudged(t *testing.T) {
	w := newRtWorld(t)
	sha := w.push("feature", map[string]string{"main.go": "package main // 2\n"}, "running", false)
	w.publishCommit(sha, w.pins.with(1, "a", "factory-gateway"))
	w.polls(2)
	if _, ok := w.request(sha); ok {
		t.Fatal("a commit with no green image jobs was judged")
	}
}

// A run is judged while it still runs, once its three image jobs are green.
func TestARunIsRolledWhileItRunsOnceItsImagesAreGreen(t *testing.T) {
	w := newRtWorld(t)
	sha := w.push("feature", map[string]string{"main.go": "package main // 2\n"}, "running", true)
	w.publishCommit(sha, w.pins.with(1, "a", "factory-gateway"))
	w.polls(2)
	if r, ok := w.request(sha); !ok || r.State != factoryd.RollOpened || r.TaskID == "" {
		t.Fatalf("request = %+v, %v; want an opened roll", r, ok)
	}
}

// Of several green runs the newest is rolled, and the older ones are not
// judged: the roll cut at the newest carries them.
func TestTheNewestOfSeveralGreenRunsIsTheOneRolled(t *testing.T) {
	w := newRtWorld(t)
	older := w.push("one", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(older, w.pins.with(1, "a", "factory-gateway"))
	newer := w.push("two", map[string]string{"b.go": "package b\n"}, "success", true)
	w.publishCommit(newer, w.pins.with(2, "b", "factory-gateway"))
	w.polls(2)
	if r, ok := w.request(newer); !ok || r.State != factoryd.RollOpened {
		t.Fatalf("newest = %+v, %v", r, ok)
	}
	if r, ok := w.request(older); ok {
		t.Fatalf("the older run was judged too: %+v", r)
	}
}

// An image main CI published without the factory's signature refuses the
// commit: a human card says which image, nothing rolls, and the commit
// reads failed.
func TestAnUnsignedImageRefusesTheCommitWithAHumanCard(t *testing.T) {
	w := newRtWorld(t)
	sha := w.push("feature", map[string]string{"main.go": "package main // 2\n"}, "success", true)
	next := w.pins.with(1, "a", "factory-gateway")
	for _, img := range rtImages {
		w.pushImage(textutil.ShortSHA(sha), img, next[img])
		if img != "factory-gateway" {
			w.reg.Sign(w.key, "sf/"+img, next[img].digest(img))
		}
	}
	w.polls(2)
	r, ok := w.request(sha)
	if !ok || r.State != factoryd.RollRefused || r.TaskID == "" {
		t.Fatalf("request = %+v, %v; want refused with its card", r, ok)
	}
	card, _, err := w.store.Task(context.Background(), r.TaskID)
	if err != nil || card.Source != kernel.SourceRollRefused || card.Kind != "human" {
		t.Fatalf("card = %+v, %v", card, err)
	}
	if st, d := w.status(sha); st != "failure" || !strings.Contains(d, "gateway") || !strings.Contains(d, "not signed") {
		t.Fatalf("status = %q %q", st, d)
	}
}

// A commit older than the live pins names no roll: it is skipped and reads
// live, rather than rolling main back.
func TestACommitTheLivePinsHoldIsSkippedAsOlder(t *testing.T) {
	w := newRtWorld(t)
	sha := w.push("feature", map[string]string{"main.go": "package main // 2\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "a", "factory-gateway"))
	// a hand roll pins this commit's images
	w.f.Commit(rtCode, "main", "roll "+textutil.ShortSHA(sha)+": hand\n\nMain CI's push run 99 published", rtManifests(w.pins.with(1, "a", "factory-gateway"), sha))
	w.polls(2)
	if r, ok := w.request(sha); !ok || r.State != factoryd.RollSkipped {
		t.Fatalf("request = %+v, %v; want skipped", r, ok)
	}
	if st, d := w.status(sha); st != "success" || !strings.Contains(d, "older than the live pins") {
		t.Fatalf("status = %q %q", st, d)
	}
}
