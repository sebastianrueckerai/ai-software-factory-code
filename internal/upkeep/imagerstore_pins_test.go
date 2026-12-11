package upkeep_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func imagerstorePins(t *testing.T, s *factoryd.PGStore) []factoryd.ImagePinRow {
	t.Helper()
	got, err := s.ImagePins(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i := range got {
		got[i].Since = got[i].Since.UTC()
		if !got[i].UnpinnedAt.IsZero() {
			got[i].UnpinnedAt = got[i].UnpinnedAt.UTC()
		}
		if !got[i].CheckedAt.IsZero() {
			got[i].CheckedAt = got[i].CheckedAt.UTC()
		}
	}
	return got
}

func TestImagerstoreNoPinsListsNothing(t *testing.T) {
	s := newImagerstore(t)
	if got := imagerstorePins(t, s); len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestImagerstorePinsComeBackWholeOrderedByProjectThenImage(t *testing.T) {
	ctx := context.Background()
	s := newImagerstore(t)
	t0 := imagerstoreT0
	def := factoryd.ImagePinRow{Project: "pins", Image: "default", Key: "k-1", Digest: "sha256:1", Since: t0, Retained: true}
	browser := factoryd.ImagePinRow{Project: "pins", Image: "browser", Key: "k-2", Digest: "sha256:2", Since: t0.Add(time.Hour)}
	other := factoryd.ImagePinRow{Project: "other", Image: "default", Key: "k-9", Digest: "sha256:9", Since: t0}
	full := factoryd.ImagePinRow{Project: "zeta", Image: "default", Key: "k-3", Digest: "sha256:3", PreviousKey: "k-1", PreviousDigest: "sha256:1",
		Since: t0, UnpinnedAt: t0.Add(2 * time.Hour), Retained: true, RemovalTask: "t-remove", CheckedAt: t0.Add(3 * time.Hour)}
	for _, r := range []factoryd.ImagePinRow{def, full, browser, other} {
		if err := s.SaveImagePin(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	want := []factoryd.ImagePinRow{other, browser, def, full}
	if got := imagerstorePins(t, s); !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%+v\nwant\n%+v", got, want)
	}
}

func TestImagerstoreSavingAPinAgainReplacesEveryFieldOfItsRow(t *testing.T) {
	ctx := context.Background()
	s := newImagerstore(t)
	t0 := imagerstoreT0
	first := factoryd.ImagePinRow{Project: "pins", Image: "default", Key: "k-1", Digest: "sha256:1", Since: t0, Retained: true,
		UnpinnedAt: t0.Add(time.Hour), RemovalTask: "t-old", CheckedAt: t0.Add(2 * time.Hour)}
	second := factoryd.ImagePinRow{Project: "pins", Image: "default", Key: "k-3", Digest: "sha256:3", PreviousKey: "k-1", PreviousDigest: "sha256:1", Since: t0.Add(time.Minute)}
	for _, r := range []factoryd.ImagePinRow{first, second} {
		if err := s.SaveImagePin(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	want := []factoryd.ImagePinRow{second}
	if got := imagerstorePins(t, s); !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%+v\nwant\n%+v (zero times and empty task stored again as none)", got, want)
	}
}

func TestImagerstoreDeletingAPinLeavesTheOtherImagesOfTheProject(t *testing.T) {
	ctx := context.Background()
	s := newImagerstore(t)
	for _, image := range []string{"default", "browser"} {
		if err := s.SaveImagePin(ctx, factoryd.ImagePinRow{Project: "pins", Image: image, Key: "k", Digest: "d", Since: imagerstoreT0}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteImagePin(ctx, "pins", "browser"); err != nil {
		t.Fatal(err)
	}
	got := imagerstorePins(t, s)
	if len(got) != 1 || got[0].Image != "default" {
		t.Fatalf("got %+v, want only the default pin", got)
	}
	if err := s.DeleteImagePin(ctx, "pins", "browser"); err != nil {
		t.Fatalf("a delete of a pin that is gone: %v", err)
	}
}

func TestImagerstoreDeletingAProjectsImagesCountsItsPinsAndBuildsAndSparesOthers(t *testing.T) {
	ctx := context.Background()
	s := newImagerstore(t)
	t0 := imagerstoreT0
	for _, p := range []factoryd.ImagePinRow{
		{Project: "pins", Image: "default", Key: "k-3", Digest: "d3", Since: t0},
		{Project: "pins", Image: "browser", Key: "k-4", Digest: "d4", Since: t0},
		{Project: "other", Image: "default", Key: "k-9", Digest: "d9", Since: t0},
	} {
		if err := s.SaveImagePin(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordImageRead(ctx, "pins", "default", "k-3", t0); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordImageDispatch(ctx, "other", "default", "k-9", t0); err != nil {
		t.Fatal(err)
	}
	n, err := s.DeleteProjectImages(ctx, "pins")
	if err != nil || n != 3 {
		t.Fatalf("deleted %d, %v; want 3: two pins and one build", n, err)
	}
	got := imagerstorePins(t, s)
	if len(got) != 1 || got[0].Project != "other" {
		t.Fatalf("pins left %+v, want only other's", got)
	}
	if _, c, _ := s.ImageDispatches(ctx, "other", "default", "k-9"); c != 1 {
		t.Fatalf("other's build lost: dispatches %d, want 1", c)
	}
	if n, err := s.DeleteProjectImages(ctx, "pins"); err != nil || n != 0 {
		t.Fatalf("a second delete: %d, %v; want 0", n, err)
	}
}
