package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
)

// stale names every map file that a regeneration adds, drops or changes
// beyond the pins, and the flow file when its block moved. The code SHA, the
// policy hash and a permalink's line move with every commit and do not count;
// a builder that moved to another file does.
func TestStaleNamesTheFilesThatMoved(t *testing.T) {
	committed, fresh := t.TempDir(), t.TempDir()
	write := func(dir, rel, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pinned := func(sha, policy, line string) string {
		return "Code SHA `" + strings.Repeat(sha, 40) + "`, policy `" + strings.Repeat(policy, 12) + "`.\n" +
			"[`factoryd.Sizing`](https://github.com/sebastianrueckerai/ai-software-factory-code/blob/" + strings.Repeat(sha, 40) +
			"/internal/factoryd/sizing.go#L" + line + ") · internal/factoryd/sizing.go:" + line + " · 120 bytes\n"
	}
	write(committed, "same.md", pinned("a", "1", "53"))
	write(fresh, "same.md", pinned("b", "2", "60"))
	write(committed, "moved.md", pinned("a", "1", "53"))
	write(fresh, "moved.md", strings.ReplaceAll(pinned("b", "2", "60"), "sizing.go", "size.go"))
	write(committed, "changed.md", "120 bytes\n")
	write(fresh, "changed.md", "121 bytes\n")
	write(committed, filepath.Join("raw", "gone.json"), "{}")
	write(fresh, filepath.Join("coding", "start.md"), "new\n")
	write(committed, "notes.txt", "not the map's")
	flowDir, freshFlowDir := t.TempDir(), t.TempDir()
	write(flowDir, "card-flow.md", "<!-- card-flow:begin -->\nold\n<!-- card-flow:end -->\n")
	write(freshFlowDir, "card-flow.md", "<!-- card-flow:begin -->\nnew\n<!-- card-flow:end -->\n")
	got, err := stale(committed, fresh, filepath.Join(flowDir, "card-flow.md"), filepath.Join(freshFlowDir, "card-flow.md"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(committed, "changed.md") + ": changed",
		filepath.Join(committed, "coding", "start.md") + ": new",
		filepath.Join(committed, "moved.md") + ": changed",
		filepath.Join(committed, "raw", "gone.json") + ": gone",
		filepath.Join(flowDir, "card-flow.md") + ": changed",
	}
	if !slices.Equal(got, want) {
		t.Errorf("stale =\n%q\nwant\n%q", got, want)
	}
}

// With -result the check hands back every map file a regeneration writes that differs byte for
// byte, and the flow file when it differs. It also hands back the map's files it drops, and an
// equal file or a file that is not the map's stays out.
func TestRegeneratedHandsBackWhatDiffers(t *testing.T) {
	committed, fresh := t.TempDir(), t.TempDir()
	write := func(dir, rel, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pinA, pinB := "Code SHA `"+strings.Repeat("a", 40)+"`.\n", "Code SHA `"+strings.Repeat("b", 40)+"`.\n"
	write(committed, "pins.md", pinA)
	write(fresh, "pins.md", pinB)
	write(committed, "equal.md", "equal\n")
	write(fresh, "equal.md", "equal\n")
	write(committed, filepath.Join("raw", "gone.json"), "{}")
	write(fresh, filepath.Join("coding", "start.md"), "")
	write(committed, "notes.txt", "not the map's")
	flowDir, freshFlowDir := t.TempDir(), t.TempDir()
	write(flowDir, "card-flow.md", "old\n")
	write(freshFlowDir, "card-flow.md", "new\n")
	got, err := regenerated(committed, fresh, filepath.Join(flowDir, "card-flow.md"), filepath.Join(freshFlowDir, "card-flow.md"))
	if err != nil {
		t.Fatal(err)
	}
	want := agentdoc.Result{Files: map[string]string{
		filepath.Join(committed, "pins.md"):            pinB,
		filepath.Join(committed, "coding", "start.md"): "",
		filepath.Join(flowDir, "card-flow.md"):         "new\n",
	}, Gone: []string{filepath.Join(committed, "raw", "gone.json")}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("regenerated =\n%q\nwant\n%q", got, want)
	}
	// a regeneration equal byte for byte hands back nothing
	if got, err := regenerated(committed, committed, filepath.Join(flowDir, "card-flow.md"), filepath.Join(flowDir, "card-flow.md")); err != nil ||
		len(got.Files) != 0 || len(got.Gone) != 0 {
		t.Errorf("an equal regeneration: %q, %v", got, err)
	}
}
