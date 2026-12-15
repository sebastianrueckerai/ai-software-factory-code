package main

import (
	"strings"
	"testing"
)

// The authored layer is data the tool embeds: every registry agent has exactly one
// blurb and a node in the master diagram. A registry entry that outgrows it fails
// here, not at regeneration.
func TestAuthoredLayerCoversTheRegistry(t *testing.T) {
	for _, a := range registry {
		if b, ok := blurbOf(a.ID); !ok || strings.TrimSpace(b) == "" {
			t.Errorf("%s: no blurb", a.ID)
		}
		if !hasNode(masterDiagram(), a.ID) {
			t.Errorf("%s: no node in the master diagram", a.ID)
		}
	}
}
