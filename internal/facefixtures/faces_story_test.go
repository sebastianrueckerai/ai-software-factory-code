package facefixtures_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// The card editor's edit of the newest ask stands over the composed face. The headline is
// the ask, no why line stands, and the summary, detail and offers are the edit's. The story
// keeps only texts quoted under their writer. An edit of an older ask leaves the face.
func TestAnEditStandsOverTheComposedFace(t *testing.T) {
	x := fixture(t, facefixtures.GroupCase, string(casekinds.CaseCheckinHuman))
	c := *x.fx.Case
	composed := factoryd.CaseFace(c, x.fx.Task, *x.fx.Ask)
	effects := map[string]string{}
	for i, o := range composed.Offers {
		effects[o.Value] = fmt.Sprintf("Choice %d starts a new step.", i+1)
	}
	c.Edit = &cases.CardEdit{Headline: "The nightly snapshots live in Postgres, which the plan rules out.",
		Summary: "The card was to keep the nightly snapshots.", Effects: effects, Detail: "Where the snapshots live is still open.", AskAt: x.fx.Ask.At}
	face := factoryd.CaseFace(c, x.fx.Task, *x.fx.Ask)
	if face.Ask != c.Edit.Headline || face.Why != "" || face.Summary != c.Edit.Summary || face.Detail != c.Edit.Detail || !face.Edited ||
		face.Money != "It spent 1.12 of 2.00 EUR in 1 session." {
		t.Errorf("ask %q, why %q, summary %q, detail %q, money %q; want the edit's levels and the money line", face.Ask, face.Why, face.Summary, face.Detail, face.Money)
	}
	if len(face.Offers) != len(composed.Offers) || len(face.Offers) == 0 {
		t.Fatalf("offers %v, want the composed %v", face.Offers, composed.Offers)
	}
	for i, o := range face.Offers {
		if want := fmt.Sprintf("Choice %d starts a new step.", i+1); o.Effect != want || o.Label != composed.Offers[i].Label {
			t.Errorf("offer %d: %q / %q, want %q / %q", i, o.Label, o.Effect, composed.Offers[i].Label, want)
		}
	}
	for _, l := range []string{face.Story.Planned, face.Story.Happened, face.Story.Left, face.Story.View, face.Story.Reason} {
		if _, _, quoted := cardfaces.QuotedLine(l); l != "" && !quoted {
			t.Errorf("the edited story holds the composed line %q", l)
		}
	}
	c.Edit.AskAt = x.fx.Ask.At.Add(-time.Minute)
	if stale := factoryd.CaseFace(c, x.fx.Task, *x.fx.Ask); stale.Edited || stale.Ask != composed.Ask || stale.Why != composed.Why {
		t.Errorf("an edit of an older ask shows %q / %q, want the composed %q / %q", stale.Ask, stale.Why, composed.Ask, composed.Why)
	}
}
