package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// The factory's own project deploys by its rolls: its deploys are the
// self-deploys (a roll is one deploy however many images), its lead time runs
// from the CI run of the commit a roll card rolled to the roll's last image
// live. A roll with no roll card is a deploy without a lead time.
func TestTheFactorysOwnProjectDeploysByItsRolls(t *testing.T) {
	s := freshStore(t)
	s.SelfRepository = "sf/code"
	ctx := context.Background()
	roll := func(sha, image string, live time.Time) {
		if _, err := s.RecordRoll(ctx, factoryd.Roll{SHA: sha, Image: image, Deployment: image, PushedAt: live.Add(-time.Hour), AppliedAt: live.Add(-30 * time.Minute), LiveAt: live}); err != nil {
			t.Fatal(err)
		}
	}
	roll("s-1", "factoryd", utc(10, 4, 9, 0))
	roll("s-2", "factoryd", utc(10, 7, 8, 0))
	roll("s-2", "gateway", utc(10, 7, 8, 10))
	roll("s-3", "factoryd", utc(9, 22, 11, 0))
	put(t, s, card{id: "r1", repo: "sf/code", source: "roll", sha: "cx", mergeCommit: "s-2", created: utc(10, 3, 10, 0), finished: utc(10, 3, 10, 5)})
	put(t, s, card{id: "r0", repo: "sf/code", source: "roll", sha: "cs3", mergeCommit: "s-3", created: utc(9, 22, 9, 0), finished: utc(9, 22, 9, 5)})
	ciRun(t, s, "sf/code", "cx", utc(10, 2, 10, 0), 240000)
	ciRun(t, s, "sf/code", "cs3", utc(9, 22, 9, 0), 200000)
	projectRoll(t, s, "sf/code", "d-1", "mc", utc(10, 5, 9, 0)) // a project roll: no deploy of the factory itself
	r := reportOf(t, s, "sf/code")
	if r.Deploys != r.SelfDeploys {
		t.Fatalf("deploys = %+v, want the self-deploys %+v", r.Deploys, r.SelfDeploys)
	}
	wantFigure(t, "self deploys", r.SelfDeploys, metrics.Figure{Value: 1, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 1, 1, 1}})
	// s-2: Oct 2 10:00 to the last image live Oct 7 08:10 is 118 h 10 min; s-3: 2 h
	wantFigure(t, "lead time", r.LeadTime, metrics.Figure{Value: 118*hour + 10*minute, Prev: 2 * hour, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 0, 2 * hour, 0, 118*hour + 10*minute}})
}
