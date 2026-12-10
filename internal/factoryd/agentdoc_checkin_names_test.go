package factoryd

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// Every name in backticks in a check-in's prompt is a tool, a field or a
// value of the request that moment sends, the same as the map's pages hold
// for the moment they capture.
func TestCheckinPromptNamesAreOnTheWire(t *testing.T) {
	for _, ask := range []*CheckInAsk{
		{Moment: CheckInSession, ParentSession: "s-1", Trip: &TripReport{Detector: TripChurn, Detail: "15 file changes"}, Replan: true},
		{Moment: CheckInGate, ParentSession: "s-1", Findings: []CheckFinding{{Text: "the counter skips rows", Source: "review"}},
			Gates: &GateResults{ChecksPassed: true}},
		{Moment: CheckInDead, ParentSession: "s-1", Stop: "the pod was killed for memory"},
	} {
		g := agentdoc.NewGateway(AgentDocDirectAnswer("checkin"))
		(assemble(&runnerBase{})).runCheckin(context.Background(), agentDocTask, "big", ask, []byte("a line\n"),
			&checkinGateway{URL: g.URL, Token: "t"}, agentDocPodTools{}, 3, 1, 1, 800, time.Minute)
		recs := g.Bodies()
		g.Close()
		if len(recs) == 0 {
			t.Fatalf("%s: no call crossed the wire", ask.Moment)
		}
		b, err := agentdoc.ParseBody(recs[0].Raw)
		if err != nil {
			t.Fatal(err)
		}
		system, err := prompts.Build(checkinPromptStep(ask.Moment), nil)
		if err != nil {
			t.Fatal(err)
		}
		if unknown := agentdoc.UnknownNames(b, []agentdoc.Span{agentDocStanding(system)}); len(unknown) > 0 {
			t.Errorf("%s: the prompt names %q, which no tool, field or value of its request is", ask.Moment, unknown)
		}
	}
}
