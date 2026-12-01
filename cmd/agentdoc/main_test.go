package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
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

// The pinned harness is verified before any loop mode drives it: a
// binary of another version would label every loop page with a
// falsehood.
func TestCheckOpencodeVersion(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-opencode")
	write := func(ver string) {
		t.Helper()
		if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"opencode version "+ver+"\"\n"), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	write("1.18.32")
	if err := checkOpencodeVersion(bin, "opencode 1.18.32"); err != nil {
		t.Fatalf("matching version refused: %v", err)
	}
	write("1.18.32 (abc123)")
	if err := checkOpencodeVersion(bin, "opencode 1.18.32"); err != nil {
		t.Fatalf("build metadata rejected: %v", err)
	}
	write("9.9.9")
	if err := checkOpencodeVersion(bin, "opencode 1.18.32"); err == nil {
		t.Fatal("a drifted binary passed as the pinned version")
	}
}

// A dirty tree ships pages under a SHA that does not hold the code they
// were read from; the tool refuses.
func TestRequireCleanTree(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	git("add", "go.mod")
	git("-c", "user.email=t@t", "-c", "user.name=t", "commit", "-qm", "x")
	if err := requireCleanTree(dir); err != nil {
		t.Fatalf("clean tree refused: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stray.go"), []byte("package x\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := requireCleanTree(dir); err == nil {
		t.Fatal("a dirty tree passed as clean")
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

// The sweep walks the agents' folders: a moment file the registry no
// longer names goes, a kept one stays.
func TestSweepRemovesStrayMomentFiles(t *testing.T) {
	out := t.TempDir()
	for _, f := range []string{filepath.Join("coding", "start.md"), filepath.Join("coding", "gone.md"),
		filepath.Join("raw", "coding", "start.json"), filepath.Join("raw", "coding", "gone.json")} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(out, f)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep := map[string]bool{filepath.Join("coding", "start.md"): true, filepath.Join("raw", "coding", "start.json"): true}
	if err := sweep(out, keep); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{filepath.Join("coding", "gone.md"), filepath.Join("raw", "coding", "gone.json")} {
		if _, err := os.Stat(filepath.Join(out, gone)); !os.IsNotExist(err) {
			t.Errorf("%s survived the sweep", gone)
		}
	}
	for _, stays := range []string{filepath.Join("coding", "start.md"), filepath.Join("raw", "coding", "start.json")} {
		if _, err := os.Stat(filepath.Join(out, stays)); err != nil {
			t.Errorf("%s was swept: %v", stays, err)
		}
	}
}

// A label step's page links its label call's raw twin: the ship writes
// it and the sweep spares it.
func TestShipKeepsTheLabelTwinThePageLinks(t *testing.T) {
	_, syms := writeFixtureModule(t)
	rec, spans := pageFixture()
	a := pageAgent()
	a.Label = true
	md, failures := page(a, "deadbeef", "policyhash", syms, rec, spans)
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	out := t.TempDir()
	if err := ship(out, []pageFile{{id: "wired", md: md, raw: rec.Raw, labelRaw: []byte(`{"label":1}`)}}, nil, "# The agent context map\n"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(out, "raw", "wired-label.json")); err != nil || string(got) != `{"label":1}` {
		t.Errorf("raw/wired-label.json = %q, %v; want the label call's body", got, err)
	}
}

// A page that links a file the run does not write refuses the ship before
// anything lands; a link inside a fenced block is quoted text, not a link.
func TestShipRefusesADeadLink(t *testing.T) {
	md := "See [the twin](raw/gone.json#top) and [the body](raw/wired.json), [the code](https://example.org/x.go) and [above](#the-first-request).\n\n" +
		"````text\n```\n[words](path#heading)\n```\n````\n"
	out := t.TempDir()
	err := ship(out, []pageFile{{id: "wired", md: md, raw: []byte("{}")}}, nil, "# The agent context map\n")
	if err == nil {
		t.Fatal("a dead link must refuse the ship")
	}
	if want := "wired.md links raw/gone.json, which is not on disk"; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
	if entries, _ := os.ReadDir(out); len(entries) != 0 {
		t.Errorf("a refused ship landed %d entries", len(entries))
	}
}

func TestDirectCaptureBodies(t *testing.T) {
	chat := agentdoc.Recorded{Raw: []byte("chat")}
	label := agentdoc.Recorded{Raw: []byte("label")}
	labelAgent := Agent{ID: "sizing", Label: true}
	plainAgent := Agent{ID: "checkin"}

	labelRaw, body, err := directCaptureBodies(labelAgent, []agentdoc.Recorded{label, chat})
	if err != nil || string(labelRaw) != "label" || string(body.Raw) != "chat" {
		t.Errorf("label agent: labelRaw/body = %s/%s, err %v; want label/chat, nil", labelRaw, body.Raw, err)
	}
	_, body, err = directCaptureBodies(plainAgent, []agentdoc.Recorded{chat})
	if err != nil || string(body.Raw) != "chat" {
		t.Errorf("plain agent: body = %s, err %v; want chat, nil", body.Raw, err)
	}
	if _, _, err = directCaptureBodies(plainAgent, []agentdoc.Recorded{label, chat}); err == nil {
		t.Errorf("plain agent with two bodies: want the loud refusal, got nil")
	} else if want := "2 calls crossed the wire, want one"; !strings.Contains(err.Error(), want) {
		t.Errorf("plain agent with two bodies: err = %v, want it to name %q", err, want)
	}
	if _, _, err = directCaptureBodies(labelAgent, []agentdoc.Recorded{label}); err == nil {
		t.Errorf("label agent with one body: want the loud refusal, got nil")
	} else if want := "want the label call and the chat request"; !strings.Contains(err.Error(), want) {
		t.Errorf("label agent with one body: err = %v, want it to name %q", err, want)
	}
}
