package upkeep_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestImagerstoreTheRemovalCardNamesTheImageAndTheProjectAndStaysCheap(t *testing.T) {
	b := factoryd.ImageRemovalCard("opencode-heavy", "demo")
	if b.Title != "Remove the unused image opencode-heavy" {
		t.Errorf("title %q", b.Title)
	}
	for _, want := range []string{
		"Image opencode-heavy of project demo has been pinned for 30 days",
		"Delete the opencode-heavy entry from factory/images.yaml and change nothing else",
		"- factory/images.yaml no longer declares image opencode-heavy.",
		"- factory/images.yaml passes the factory's check",
	} {
		if !strings.Contains(b.Body, want) {
			t.Errorf("body lacks %q:\n%s", want, b.Body)
		}
	}
	f := factoryd.CardOf(b.Body)
	if f.Rung != factoryd.RungCheap || f.RungReason != "one entry deleted" {
		t.Errorf("card fields %+v, want the cheap rung for 'one entry deleted'", f)
	}
}
