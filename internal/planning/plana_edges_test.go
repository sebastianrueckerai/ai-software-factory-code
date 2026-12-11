package planning_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// edges are the filed cards' dependencies: card key to the sorted keys it
// waits for.
func (p planned) edges() map[string][]string {
	p.w.t.Helper()
	out := map[string][]string{}
	for key, c := range p.cards() {
		deps, err := p.w.pg.Dependencies(context.Background(), c.ID)
		if err != nil {
			p.w.t.Fatal(err)
		}
		var keys []string
		for _, d := range deps {
			keys = append(keys, d.Key)
		}
		slices.Sort(keys)
		out[key] = keys
	}
	return out
}

func wantEdges(t *testing.T, got map[string][]string, want map[string][]string) {
	t.Helper()
	for key, w := range want {
		if !slices.Equal(got[key], w) {
			t.Errorf("edges of %s = %v, want %v (all: %v)", key, got[key], w, got)
		}
	}
}

// factoryd, not the model, orders the foundation first and the integration
// last: every card depends on the foundation, the integration on every
// card, besides the edges the planner listed among the features.
func TestFilingAddsFoundationAndIntegrationEdges(t *testing.T) {
	w := newWorld(t)
	p := w.newPlanTask("alice")
	plan := testPlan()
	plan.Cards[1].DependsOn = []string{"foundation"} // listed as well: once
	// the integration card listed first still files last
	plan.Cards = append([]factoryd.PlanCard{plan.Cards[3]}, plan.Cards[:3]...)
	n := p.store(plan)
	p.confirm(n)
	if ref := p.request(n); len(ref.Refused) > 0 {
		t.Fatalf("refused: %q", ref.Refused)
	}
	wantEdges(t, p.edges(), map[string][]string{
		"foundation":  nil,
		"links-api":   {"foundation"},
		"redirects":   {"foundation", "links-api"},
		"integration": {"foundation", "links-api", "redirects"},
	})
	cards := p.cards()
	var order []string
	for _, k := range []string{"foundation", "links-api", "redirects", "integration"} {
		order = append(order, k)
		if k != "foundation" && cards[k].IssueNumber <= cards[order[len(order)-2]].IssueNumber {
			t.Errorf("card %s is issue #%d, not after %s's #%d", k, cards[k].IssueNumber, order[len(order)-2], cards[order[len(order)-2]].IssueNumber)
		}
	}
}

// A card names one of its project's pinned images, default or none: any
// other name is one finding naming the card, the image and the pinned
// names, and with no pins at hand every name but default is one.
func TestRequestPlanRefusesACardWithAnUnpinnedImage(t *testing.T) {
	pins := map[string]policy.ImagePin{
		"video":   {Digest: "sha256:" + strings.Repeat("a", 64), Key: "k-video", Tools: []string{"ffmpeg"}},
		"browser": {Digest: "sha256:" + strings.Repeat("b", 64), Key: "k-browser", Tools: []string{"chromium"}},
	}
	withImages := func(links, redirects string) factoryd.Plan {
		p := testPlan()
		p.Cards[1].Image, p.Cards[2].Image = links, redirects
		return p
	}
	for name, tc := range map[string]struct {
		pinned bool
		plan   factoryd.Plan
		want   []string
	}{
		"a pinned image":   {true, withImages("browser", ""), nil},
		"an unknown image": {true, withImages("browser", "gpu"), []string{`plan: card redirects: image "gpu" is not one of this project's pinned images (browser, video)`}},
		"no pins":          {false, withImages("browser", "default"), []string{`plan: card links-api: image "browser" is not one of this project's pinned images (none)`}},
		"default is none":  {false, withImages("default", "default"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			if tc.pinned {
				w.pin(pins)
			}
			if got := w.refusedFindings(tc.plan); !slices.Equal(got, tc.want) {
				t.Fatalf("findings = %q\nwant %q", got, tc.want)
			}
		})
	}
	t.Run("default files as no image", func(t *testing.T) {
		w := newWorld(t)
		w.pin(pins)
		p := w.newPlanTask("alice")
		n := p.store(withImages("browser", "default"))
		p.confirm(n)
		if ref := p.request(n); len(ref.Refused) > 0 {
			t.Fatalf("refused: %q", ref.Refused)
		}
		cards := p.cards()
		if cards["redirects"].Image != "" || cards["links-api"].Image != "browser" {
			t.Fatalf("images: redirects %q, links-api %q; want \"\" for default and browser kept", cards["redirects"].Image, cards["links-api"].Image)
		}
	})
}
