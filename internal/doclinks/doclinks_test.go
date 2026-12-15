package doclinks_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/doclinks"
)

// A card's relative links resolve against the document clone: the exact
// path first, else every file that ends in it; an absolute, external or
// anchor link is no document link, and a fragment is dropped.
func TestLines(t *testing.T) {
	tree := []string{"docs/plans/x.md", "README.md", "docs/README.md", "d/r.md", "c/r.md", "b/r.md", "a/r.md"}
	text := "See [plan](../plans/x.md#phase), [read me](README.md), [r](r.md), [gone](gone.md), " +
		"[web](https://x/y.md), [abs](/abs.md), [here](#anchor) and [plan again](../plans/x.md)."
	want := []string{
		"../plans/x.md is /workspace/docs/docs/plans/x.md",
		"README.md is /workspace/docs/README.md",
		"r.md matches 4 files: a/r.md, b/r.md, c/r.md",
		"gone.md is not among the text files at /workspace/docs",
	}
	if got := doclinks.Lines(text, tree, "/workspace/docs"); !slices.Equal(got, want) {
		t.Fatalf("Lines =\n%q\nwant\n%q", got, want)
	}
}

// HeadingIDs are the renderer's ids, which a link's #heading names.
func TestHeadingIDs(t *testing.T) {
	got := doclinks.HeadingIDs("# The plan\n\nText.\n\n## Phase B: the reader\n")
	if want := []string{"the-plan", "phase-b-the-reader"}; !slices.Equal(got, want) {
		t.Fatalf("HeadingIDs = %q, want %q", got, want)
	}
}
