package kernel_test

import (
	"testing"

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
