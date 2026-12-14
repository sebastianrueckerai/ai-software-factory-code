package factoryd

import "context"

const gib = int64(1) << 30

// testPlacer places on kube's nodes beside repos' caches. A card on track
// "light" runs small sessions, any other track coding sessions.
func testPlacer(kube *fakeKube, repos ...CIRepo) *Placer {
	r := assemble(&runnerBase{cfg: testRunnerConfig()})
	return &Placer{Kube: kube, Repos: func(context.Context) ([]CIRepo, error) { return repos, nil },
		Need: func(track string) PodNeed {
			if track == "light" {
				return r.sessionNeed("planner-cards")
			}
			return r.sessionNeed("coding-card")
		},
		Namespace: func(id string) string { return "ns-" + id }}
}

// codingNeed is the need of a card's coding session.
var codingNeed = PodNeed{Storage: 7 * gib, CPU: 500, Memory: 4 * gib}
