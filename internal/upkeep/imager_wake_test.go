package upkeep_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A card parked on an image wakes once the image is pinned at the key of the
// merged tool card's file, or the tool card ended without that: a park
// without a tool card once its image is pinned.
func TestImagerWakesParkedCards(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerBothImages, Edit: imagerBothPinned}, func(r *imagerRig) {
		t := r.T
		merged := r.Start.Add(time.Minute)
		r.Park(kernel.Task{ID: "t-a"}, "browser", "chromium", &kernel.Task{ID: "t-tool-a", Status: "merged", IssueNumber: 60, FinishedAt: &merged})
		r.Park(kernel.Task{ID: "t-b"}, "browser", "", nil)
		r.Park(kernel.Task{ID: "t-c"}, "video", "", nil)
		r.Park(kernel.Task{ID: "t-d"}, "browser", "chromium", &kernel.Task{ID: "t-tool-d", Status: "closed", IssueNumber: 61, FinishedAt: &merged})
		r.Park(kernel.Task{ID: "t-e"}, "docs", "pandoc", &kernel.Task{ID: "t-tool-e", Status: "done", IssueNumber: 62, FinishedAt: &merged})
		r.Park(kernel.Task{ID: "t-f"}, "browser", "chromium", &kernel.Task{ID: "t-tool-f", Status: "running", IssueNumber: 63})
		r.Park(kernel.Task{ID: "t-g", Status: "closed"}, "browser", "", nil)

		r.Pass()
		if want := []string{"t-b image_ready browser: ", "t-d image_ready browser: #61 closed without a merge"}; !reflect.DeepEqual(r.Signals.Got(), want) {
			t.Fatalf("a pass before the merges: signals %q, want %q", r.Signals.Got(), want)
		}
		imagerAt(r, 2*time.Minute)
		r.Pass()
		want := []string{"t-b image_ready browser: ", "t-d image_ready browser: #61 closed without a merge",
			"t-a image_ready browser: ", "t-e image_ready docs: #62 merged without declaring image docs"}
		if !reflect.DeepEqual(r.Signals.Got(), want) {
			t.Fatalf("a pass after the merges: signals %q, want %q", r.Signals.Got(), want)
		}
		imagerAt(r, 3*time.Minute)
		r.Pass()
		if !reflect.DeepEqual(r.Signals.Got(), want) {
			t.Fatalf("a third pass: signals %q, want no more", r.Signals.Got())
		}
		parks := r.Parks()
		for _, task := range []string{"t-a", "t-b", "t-c", "t-d", "t-e", "t-f", "t-g"} {
			woken := task == "t-a" || task == "t-b" || task == "t-d" || task == "t-e"
			if got := parks[task].WokenAt != nil; got != woken {
				t.Errorf("park %s woken %v, want %v", task, got, woken)
			}
		}
		if p := parks["t-d"]; p.Refused != "#61 closed without a merge" || p.RefusedKind != factoryd.RefusedClosed {
			t.Fatalf("t-d's park = %+v, want its refusal", p)
		}
		if p := parks["t-e"]; p.Refused != "#62 merged without declaring image docs" || p.RefusedKind != factoryd.RefusedUndeclared {
			t.Fatalf("t-e's park = %+v, want its refusal", p)
		}
		if p := parks["t-a"]; p.Refused != "" || p.RefusedKind != "" {
			t.Fatalf("t-a's park = %+v, want no refusal", p)
		}
		if writes := r.Forge.Calls(); len(writes) != 0 {
			t.Fatalf("writes %q, want none: the pins are at their desired keys", writes)
		}
	})
}

// A pin in force at a key older than a merged tool card's file wakes
// nothing: the pass after the merge reads the new key, which the pin does
// not carry yet.
func TestImagerWaitsForTheMergedKey(t *testing.T) {
	newBrowser := "images:\n  default:\n    apt: [jq]\n  browser:\n    apt: [chromium, ffmpeg]\n    egress: [cdn.example.org]\n"
	imagerTest(t, imagerOpts{Images: newBrowser, Edit: imagerBothPinned}, func(r *imagerRig) {
		t := r.T
		merged := r.Start.Add(-time.Minute)
		r.Park(kernel.Task{ID: "t-a"}, "browser", "ffmpeg", &kernel.Task{ID: "t-tool", Status: "merged", IssueNumber: 60, FinishedAt: &merged})
		r.Pass()
		if got := r.Signals.Got(); len(got) != 0 || r.Parks()["t-a"].WokenAt != nil {
			t.Fatalf("signals %q, park %+v: want none while the pin is at the old key", got, r.Parks()["t-a"])
		}
	})
}

// A tool card that merged an image whose builds fail wakes its parked card
// with the refusal once buildTries builds left no signed image, not
// before: the card goes on to a human with the cause.
func TestImagerWakesAParkWhoseImageNeverBuilds(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerBothImages}, func(r *imagerRig) {
		t := r.T
		merged := r.Start.Add(-time.Minute)
		r.Park(kernel.Task{ID: "t-a"}, "browser", "chromium", &kernel.Task{ID: "t-tool", Status: "merged", IssueNumber: 60, FinishedAt: &merged})
		for n := range 3 {
			imagerAt(r, time.Duration(n)*46*time.Minute)
			r.Pass()
			if got := r.Signals.Got(); len(got) != 0 {
				t.Fatalf("pass %d: signals %q, want none while builds may land", n+1, got)
			}
		}
		imagerAt(r, 3*46*time.Minute)
		r.Pass()
		refusal := "#60 merged, but image browser's build failed 3 times. The builder's run shows why"
		p := r.Parks()["t-a"]
		if want := []string{"t-a image_ready browser: " + refusal}; !reflect.DeepEqual(r.Signals.Got(), want) || p.Refused != refusal || p.RefusedKind != factoryd.RefusedBuildFailed || p.WokenAt == nil {
			t.Fatalf("signals %q, park %+v; want %q", r.Signals.Got(), p, want)
		}
	})
}
