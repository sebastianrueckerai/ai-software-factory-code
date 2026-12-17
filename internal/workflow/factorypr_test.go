package workflow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

func factoryPRCard(h *rig, st activityio.RunState) {
	st.FactoryPR, st.PR, st.Head = true, gateresults.PullRequest{Number: 9, URL: "https://git.example/sf/r/pulls/9"}, "c7"
	if st.Source == "" {
		st.Source = kernel.SourceTemplateUpdate
	}
	h.state = st
}

// A card of a pull request the factory opened runs that pull request through
// the gates from running to review and starts no session, writes no branch and
// opens no pull request, whether it starts queued or the heal restarts it
// while it waits; one with no pull request linked fails at once.
func TestAFactoryPullRequestCardRunsItsGatesAndNoSession(t *testing.T) {
	for name, st := range map[string]activityio.RunState{
		"queued":          {Status: "queued", Source: kernel.SourceSchemaCopy},
		"github sync":     {Status: "queued", Source: kernel.SourceGitHubSync},
		"waiting human":   {Status: "waiting-human", Source: kernel.SourceSchemaCopy, Question: "the review's supervisor asks whether the copy may merge"},
		"waiting poster":  {Status: "waiting-poster", Source: kernel.SourceSchemaCopy, InfoRequest: 651, InfoAnswered: true},
		"template update": {Status: "queued", Source: kernel.SourceTemplateUpdate},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRig(t, func(h *rig) { factoryPRCard(h, st) })
			h.signalAfter(time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			if final := h.run(); final != "done" {
				t.Fatalf("final = %q, finals %v", final, h.finals)
			}
			if !slices.Equal(h.states, []string{"running", "in-review"}) || len(h.sessions) != 0 || h.rollCuts != 0 || len(h.prsOpened) != 0 {
				t.Fatalf("states %v, sessions %d, roll cuts %d, pull requests opened %v: want the gates from running and no work", h.states, len(h.sessions), h.rollCuts, h.prsOpened)
			}
			if !slices.Equal(h.checksRead, []string{"c7"}) || !slices.Equal(h.merges, []string{"9 c7 sebastian"}) {
				t.Fatalf("checks read %v, merges %v: want the adopted head's checks and its approved merge", h.checksRead, h.merges)
			}
		})
	}
	h := newRig(t, func(h *rig) {
		h.state = activityio.RunState{Status: "queued", FactoryPR: true, Source: kernel.SourceSchemaCopy}
	})
	if final := h.run(); final != "failed" || h.finals[0][1] != "factory pull request: none is linked to the card" || len(h.states) != 0 || len(h.sessions) != 0 {
		t.Fatalf("final %q, finals %v, states %v: want a failed card at once", final, h.finals, h.states)
	}
}
