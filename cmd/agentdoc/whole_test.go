package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The whole file holds each message once, as one fenced block under its
// role, holds no part heading, and names the agent, the moment, the card
// and its pins in a four-line header.
func TestWholeFileHoldsEachMessageOnce(t *testing.T) {
	rec, spans := pageFixture()
	a := pageAgent()
	a.Moments = []Moment{{File: "turn", Card: "code-card"}}
	card := factoryd.ContextFixture{Card: factoryd.ContextCard{Repository: "owner/name", Issue: 42}}
	md, failures := wholeFile(a, a.Moments[0], card, "deadbeef", "policyhash", "opencode 1.19.6", rec, spans)
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	for _, once := range []string{"SYS-A", "USER-B"} {
		if n := strings.Count(md, once); n != 1 {
			t.Errorf("%q appears %d times, want once", once, n)
		}
	}
	if strings.Contains(md, "####") {
		t.Error("a whole file holds no part heading")
	}
	for _, want := range []string{
		"\n\n- agent: wired\n- moment: turn\n- card: `owner/name#42`\n- pins: code `deadbeef`, policy `policyhash`, harness `opencode 1.19.6`\n\n",
		"### system", "### user", "### tools\n\n- `hammer`\n\n"} {
		if !strings.Contains(md, want) {
			t.Errorf("the whole file lacks %q", want)
		}
	}
}

// A whole file fails on a byte no span claims, as a page does: dropping
// "the ask" leaves the trailing bytes unlabelled.
func TestWholeFileFailsOnUnlabelledBytes(t *testing.T) {
	rec, spans := pageFixture()
	spans[1].Text = "USER" // the trailing -B stays unclaimed
	a := pageAgent()
	a.Moments = []Moment{{File: "turn", Card: "code-card"}}
	_, failures := wholeFile(a, a.Moments[0], factoryd.ContextFixture{}, "deadbeef", "policyhash", "opencode 1.19.6", rec, spans)
	if len(failures) == 0 || !strings.Contains(failures[0], "unlabelled") {
		t.Fatalf("failures = %v, want one naming unlabelled bytes", failures)
	}
}

// The file's header says when the store held no card-bound thread and the
// export fell back to the repository's own thread.
func TestWholeFileNamesTheThreadFallback(t *testing.T) {
	rec, spans := pageFixture()
	a := pageAgent()
	a.Moments = []Moment{{File: "card-thread", Card: "code-card", Thread: true}}
	card := factoryd.ContextFixture{Card: factoryd.ContextCard{Repository: "owner/name", Issue: 42},
		Thread: &factoryd.ContextThread{Login: "controller", Conversation: 5}}
	md, failures := wholeFile(a, a.Moments[0], card, "deadbeef", "policyhash", "opencode 1.19.6", rec, spans)
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	if !strings.Contains(md, "\n- card: `owner/name#42` (the store holds no card-bound thread; the thread below is controller's, number 5)\n") {
		t.Errorf("the header does not name the fallback thread:\n%s", md)
	}
}

// The raw-twin link resolves against the file's own folder, where the
// writer lands the twin, not against the tree's root.
func TestWholeFileLinksItsRawTwin(t *testing.T) {
	rec, spans := pageFixture()
	a := pageAgent()
	a.Moments = []Moment{{File: "turn", Card: "code-card"}}
	m := a.Moments[0]
	md, failures := wholeFile(a, m, factoryd.ContextFixture{}, "deadbeef", "policyhash", "opencode 1.19.6", rec, spans)
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	var target string
	for _, line := range strings.Split(md, "\n") {
		if _, rest, ok := strings.Cut(line, "The literal wire body sits in [`"); ok {
			_, rest, _ = strings.Cut(rest, "](")
			target, _, _ = strings.Cut(rest, ")")
		}
	}
	if target == "" {
		t.Fatalf("the whole file names no raw-twin link:\n%s", md)
	}
	out := t.TempDir()
	if err := ship(out, nil, []wholePage{{a.ID, m.File, md, rec.Raw}}, "# The agent context map\n"); err != nil {
		t.Fatalf("ship: %v", err)
	}
	resolved := filepath.Join(filepath.Dir(filepath.Join(out, a.ID, m.File+".md")), target)
	if _, err := os.Stat(resolved); err != nil {
		t.Errorf("the raw-twin link %q resolves to %s, which the tree never holds", target, resolved)
	}
}
