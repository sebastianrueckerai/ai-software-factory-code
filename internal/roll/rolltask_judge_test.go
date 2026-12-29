package roll_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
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
	if !ok || r.State != roll.RollRefused || r.TaskID == "" {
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

// The job images publishes every image: its success lets the run roll, and
// none of the run's other jobs does. An image counts as signed by any key that the roller reads, and while
// the keys cannot be read nothing is judged.
func TestARunRollsOnceItsJobImagesIsGreen(t *testing.T) {
	w := newRtWorld(t)
	sha := w.push("feature", map[string]string{"main.go": "package main // 2\n"}, "success", false)
	next := w.pins.with(1, "a", "factory-gateway")
	for _, img := range rtImages {
		w.pushImage(textutil.ShortSHA(sha), img, next[img])
		w.reg.Sign(w.oldKey, "sf/"+img, next[img].digest(img))
	}
	w.f.AddStatus(rtCode, sha, "ci / check (push)", "success")
	w.f.AddStatus(rtCode, sha, rtGreen, "pending")
	w.polls(2)
	if r, ok := w.request(sha); ok {
		t.Fatalf("request = %+v before the job images is green", r)
	}
	w.f.AddStatus(rtCode, sha, rtGreen, "success")
	w.keyErr = errors.New("OpenBao is sealed")
	w.polls(2)
	if r, ok := w.request(sha); ok {
		t.Fatalf("request = %+v while the keys cannot be read", r)
	}
	w.keyErr = nil
	w.polls(2)
	if r, ok := w.request(sha); !ok || r.State == roll.RollRefused || r.TaskID == "" {
		t.Fatalf("request = %+v, %v; want the roll\nlog: %s", r, ok, w.logged())
	}
}
