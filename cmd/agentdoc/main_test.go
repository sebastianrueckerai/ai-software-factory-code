package main

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The sweep owns the map's directory: pages and raw twins the registry
// no longer names go, everything else stays.
func TestSweepRemovesStrayPages(t *testing.T) {
	out := t.TempDir()
	if err := os.MkdirAll(filepath.Join(out, "raw"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"coding.md", "gone.md", filepath.Join("raw", "coding.json"), filepath.Join("raw", "gone.json"), "notes.txt"} {
		if err := os.WriteFile(filepath.Join(out, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep := map[string]bool{"coding.md": true, "index.md": true, filepath.Join("raw", "coding.json"): true}
	if err := sweep(out, keep); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"gone.md", filepath.Join("raw", "gone.json")} {
		if _, err := os.Stat(filepath.Join(out, gone)); !os.IsNotExist(err) {
			t.Errorf("%s survived the sweep", gone)
		}
	}
	for _, stays := range []string{"coding.md", filepath.Join("raw", "coding.json"), "notes.txt"} {
		if _, err := os.Stat(filepath.Join(out, stays)); err != nil {
			t.Errorf("%s was swept: %v", stays, err)
		}
	}
}

// TestPinnedOpencodeIsTheSandboxs holds the captures' harness to the one
// the agents run: the sandbox image's OPENCODE_VERSION, so a bump of the
// image that leaves the pin behind fails here.
func TestPinnedOpencodeIsTheSandboxs(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	df, err := os.ReadFile(filepath.Join(root, "Dockerfile.sandbox"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^ARG OPENCODE_VERSION=v(\S+)$`).FindSubmatch(df)
	if m == nil {
		t.Fatal("Dockerfile.sandbox sets no ARG OPENCODE_VERSION=v<version>")
	}
	if want := "opencode " + string(m[1]); factoryd.AgentDocOpencodeVersion != want {
		t.Errorf("AgentDocOpencodeVersion = %q, the sandbox runs %q", factoryd.AgentDocOpencodeVersion, want)
	}
}
