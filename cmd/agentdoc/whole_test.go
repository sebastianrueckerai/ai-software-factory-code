package main

import (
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
