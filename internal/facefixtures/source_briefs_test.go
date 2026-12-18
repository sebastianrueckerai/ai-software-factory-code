package facefixtures_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// everyRef resolves every card and every document heading: the fixtures'
// references are the cards and documents they name.
type everyRef struct{}

func (everyRef) Issue(int) (string, string, bool) { return "a card", "open", true }
func (everyRef) Files(path string) []string       { return []string{path} }
func (everyRef) Heading(string, string) bool      { return true }
func (everyRef) SeveralAsks(string) bool          { return false }
func (everyRef) Err() error                       { return nil }

// writtenSources are the card sources whose brief a model or a human
// writes: the rest are Go code's. The architect writes its plan's spec,
// its audit's brief and the briefs of the rework its audit asks for.
var writtenSources = []string{kernel.SourceWebhook, kernel.SourceAPI, kernel.SourcePlan, kernel.SourceDelegate,
	kernel.SourceChat, kernel.SourceSuccessor, kernel.SourceArchitect, kernel.SourceRework}

// Every card source Go code files has its brief in SourceBriefs, and each
// fixture of the source stores that brief, written from the fixture's
// facts, which passes the filing door.
func TestEveryCodeFiledSourceHasABrief(t *testing.T) {
	fixtures := facefixtures.All()
	for _, src := range factoryd.CardSources() {
		if slices.Contains(writtenSources, src) {
			continue
		}
		sourceBrief, ok := cases.SourceBriefs[src]
		if !ok {
			t.Errorf("%s: no entry in SourceBriefs", src)
			continue
		}
		var seen int
		for _, fx := range fixtures {
			if fx.Group != facefixtures.GroupSource || !strings.HasPrefix(fx.Kind, src+"/") {
				continue
			}
			seen++
			want := sourceBrief(fx.Brief)
			k := fx.Task
			got := brief.Text{Title: brief.CardTitle(k), Why: k.Why, Summary: k.Summary}
			if got != (brief.Text{Title: want.Title, Why: want.Why, Summary: want.Summary}) {
				t.Errorf("%s: the fixture stores %+v, SourceBriefs writes %+v", fx.Kind, got, want)
			}
			_, got.Body, _ = strings.Cut(k.Objective, "\n\n")
			if refusals := brief.Check(got, brief.JobOf(k), everyRef{}); len(refusals) > 0 {
				t.Errorf("%s: the door refuses the brief %+v: %q", fx.Kind, got, refusals)
			}
		}
		if seen == 0 {
			t.Errorf("%s: no fixture", src)
		}
	}
}
