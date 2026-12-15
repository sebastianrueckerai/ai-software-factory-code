package manual_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
)

// Every status and every gate a card meets has its meaning, and the manual
// a worker session reads carries each: a new one added without its
// sentence leaves an agent reading "an unknown state".
func TestEveryStatusAndGateIsExplained(t *testing.T) {
	text := manual.Text()
	for _, s := range manual.Statuses {
		if m := manual.StatusMeaning(s); m == manual.StatusMeaning("") || !strings.Contains(text, s+": "+m) {
			t.Errorf("status %s: meaning %q, carried by the manual: %v", s, m, strings.Contains(text, s+": "+m))
		}
	}
	for _, g := range manual.Gates {
		if m := manual.GateMeaning(g); m == manual.GateMeaning("") || !strings.Contains(text, g+": "+m) {
			t.Errorf("gate %s: meaning %q, carried by the manual: %v", g, m, strings.Contains(text, g+": "+m))
		}
	}
}
