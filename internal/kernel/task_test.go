package kernel_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestAHoldHoldsUntilTheCardEnds(t *testing.T) {
	hold := &kernel.CardHold{Reason: "release first", By: "sebastian"}
	for status, want := range map[string]bool{"queued": true, "running": true, "in-review": true, "done": false, "failed": false, "closed": false} {
		if got := (kernel.Task{Status: status, Hold: hold}).Held(); got != want {
			t.Errorf("a hold on a %s card: Held = %v, want %v", status, got, want)
		}
	}
	if (kernel.Task{Status: "queued"}).Held() {
		t.Error("a card with no hold is held")
	}
}

func TestAMomentIsSaidOnceAndATextKeepsOnlyTheMomentsItSays(t *testing.T) {
	at := time.Date(2026, 11, 16, 5, 12, 0, 0, time.FixedZone("CET", 3600))
	var m kernel.Moments
	if got := m.Say(at, kernel.LayoutWords); got != "16 November at 04:12 UTC" {
		t.Fatalf("Say(LayoutWords) = %q", got)
	}
	if got := m.Say(at.Add(30*time.Second), kernel.LayoutWords); got != "16 November at 04:12 UTC" {
		t.Fatalf("Say of the same minute = %q", got)
	}
	if got := m.Say(at, kernel.LayoutRFC3339); got != "2026-11-16T04:12:00Z" {
		t.Fatalf("Say(LayoutRFC3339) = %q", got)
	}
	if len(m) != 2 {
		t.Fatalf("Say kept %d moments, want 2: the same words count once", len(m))
	}
	want := kernel.Moments{{At: at.UTC(), Layout: kernel.LayoutRFC3339}}
	if got := m.In("since 2026-11-16T04:12:00Z"); !reflect.DeepEqual(got, want) {
		t.Fatalf("In = %+v, want %+v", got, want)
	}
}

func TestARepositorySplitsOnlyIntoOwnerAndName(t *testing.T) {
	if r, err := kernel.SplitRepo("sf/ai-software-factory-code"); err != nil || r != (kernel.Repo{Owner: "sf", Name: "ai-software-factory-code"}) || r.String() != "sf/ai-software-factory-code" {
		t.Fatalf("SplitRepo = %+v, %v", r, err)
	}
	for _, bad := range []string{"", "sf", "/app", "sf/", "sf/app/extra"} {
		if _, err := kernel.SplitRepo(bad); err == nil {
			t.Errorf("SplitRepo(%q) answered no error", bad)
		}
	}
}
