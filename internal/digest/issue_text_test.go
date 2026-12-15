package digest_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The issue mirror opens with the why line and the summary when set, then the full text after a rule, and reads back as it
// was written; a body of any other shape reads as all text.
func TestTheIssueMirrorOfABriefReadsBackAsItWasWritten(t *testing.T) {
	for _, b := range []factoryd.BriefText{
		{Why: "So it loads.", Summary: "It caches. A test reads it.", Body: "The text.\n\n---\n\nwith its own rule"},
		{Why: "So it loads.", Body: "The text."},
		{Summary: "It caches. A test reads it.", Body: "The text."},
		{Body: "The text alone."},
	} {
		text := factoryd.IssueText(b)
		why, summary, body := factoryd.ParseIssueText(text)
		if why != b.Why || summary != b.Summary || body != b.Body {
			t.Errorf("%q reads back as %q, %q, %q", text, why, summary, body)
		}
	}
	for _, c := range []struct {
		b    factoryd.BriefText
		want string
	}{
		{factoryd.BriefText{Why: "So it\nloads.", Summary: "It caches.\n\nA test\nreads it.", Body: "The text."}, "Why: So it loads.\n\nSummary: It caches. A test reads it.\n\n---\n\nThe text."},
		{factoryd.BriefText{Summary: "It caches.", Body: "The text."}, "Summary: It caches.\n\n---\n\nThe text."},
		{factoryd.BriefText{Body: "The text."}, "The text."},
	} {
		if got := factoryd.IssueText(c.b); got != c.want {
			t.Errorf("the mirror of %+v = %q, want %q", c.b, got, c.want)
		}
	}
}
