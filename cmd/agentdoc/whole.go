package main

// One whole-request file: the entire request an agent sends at a named
// moment of a real card's life, message by message as it crossed the wire,
// not part by part — the shape a model reads. The header names the agent,
// the moment, the card and the pins as a list; every message is one fenced
// block under its role; the tools close as a name list.

import (
	"fmt"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc/capture"
)

// wholeFile renders a's moment m of card: the whole captured request, or
// the rot findings a byte no span claims makes.
func wholeFile(a Agent, m Moment, card capture.ContextFixture, sha, policyCommit, opencode string, rec agentdoc.Recorded, spans []agentdoc.Span) (string, []string) {
	d := &doc{agent: a, sha: sha, policy: policyCommit, rec: rec}
	b, err := agentdoc.ParseBody(rec.Raw)
	if err != nil {
		d.fail("%s: %v", a.ID, err)
		return "", d.failures
	}
	d.body = b
	for _, l := range d.locate(spans) {
		for _, c := range l.claims {
			if !c.Unlabelled {
				continue
			}
			d.fail("%s %s message: %d unlabelled bytes %q", a.ID, l.role, c.End-c.Start, clip(sliceOf(l.section, c)))
		}
	}
	var md strings.Builder
	fmt.Fprintf(&md, "<!-- agentdoc: whole id=%s moment=%s -->\n\n# %s — %s\n\n", a.ID, m.File, a.ID, m.File)
	fmt.Fprintf(&md, "- agent: %s\n- moment: %s\n", a.ID, m.File)
	if m.Thread && card.Thread != nil && !card.Thread.Bound {
		fmt.Fprintf(&md, "- card: `%s#%d` (the store holds no card-bound thread; the thread below is %s's, number %d)\n",
			card.Card.Repository, card.Card.Issue, card.Thread.Login, card.Thread.Conversation)
	} else {
		fmt.Fprintf(&md, "- card: `%s#%d`\n", card.Card.Repository, card.Card.Issue)
	}
	fmt.Fprintf(&md, "- pins: code `%s`, policy `%s`, harness `%s`\n\n", sha, policyCommit, opencode)
	md.WriteString("The whole request as it crossed the wire, no part split out. Example input comes from the card above; the rest is fixed text every run carries under the pins.\n\n")
	for _, s := range sectionsOf(b) {
		fmt.Fprintf(&md, "### %s\n\n", s.role)
		f := fence(s.text)
		fmt.Fprintf(&md, "%stext\n%s\n%s\n\n", f, s.text, f)
	}
	if len(b.Tools) > 0 {
		md.WriteString("### tools\n\n")
		for _, t := range b.Tools {
			fmt.Fprintf(&md, "- `%s`\n", t.Name)
		}
		md.WriteString("\n")
	}
	fmt.Fprintf(&md, "The literal wire body sits in [`../raw/%s/%s.json`](../raw/%s/%s.json), byte for byte.\n", a.ID, m.File, a.ID, m.File)
	return md.String(), d.failures
}
