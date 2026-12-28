package digest_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const boardFindingA = "metricDivideReplans lacks e.repository = $1"

func (b *boardBoard) boardadmitted(id string) {
	b.t.Helper()
	exec(b.t, b.pg, `UPDATE tasks SET admitted_at = $2 WHERE id = $1`, id, b.ago(20*time.Hour))
}

func TestTheBoardDigestRendersLiveCardsQueueSlotsPlansAndCaps(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardPlan("session-metrics", plans.Plan{})
	g.boardPlanCard("t1300", 1300, "closed-plan", 0)
	if _, err := g.pg.Record(t.Context(), kernel.Event{At: g.ago(48 * time.Hour), Repository: "sf/app", TaskID: "t1300", Kind: kernel.EventPlanClosed, Actor: kernel.FactoryDecider}); err != nil {
		t.Fatal(err)
	}
	g.boardCard("t1440", 1440, "done", "", 1, boardChild("k1440"))
	g.boardCard("t1441", 1441, "done", "", 2, boardChild("k1441"))
	g.boardCard("t1451", 1451, "failed", "", 3, boardChild("k1451"))

	g.boardCard("t1410", 1410, "in-review", gateresults.GateApproval, 10, nil)
	g.boardadmitted("t1410")
	g.boardMoved("t1410", "in-review", gateresults.GateApproval, 9*time.Hour+40*time.Minute)
	g.boardLine("t1410", 10*time.Hour, "model_review", map[string]any{"verdict": "concerns", "findings": []string{boardFindingA}, "round": 1})
	floor := g.caseRow(cases.Case{TaskID: "t1410", Kind: casekinds.CaseBudgetFloor, StateKey: "k-floor", Status: cases.CaseAtHuman,
		Money: &cases.CaseMoney{Kind: string(casekinds.CaseBudgetFloor), BudgetEUR: 5, SpentEUR: 4.9}})
	g.caseStep(cases.CaseStep{CaseID: floor, Rung: 2, Outcome: cases.StepHandedUp})

	g.boardCard("t1452", 1452, "waiting-deps", "", 11, func(t *kernel.Task) { boardChild("k1452")(t) })
	g.boardadmitted("t1452")
	g.boardMoved("t1452", "waiting-deps", "", 3*time.Hour+2*time.Minute)
	g.boardCard("t1472", 1472, "running", gateresults.GateSession, 12, boardChild("k1472"))
	g.boardMoved("t1472", "queued", gateresults.GateIntake, 13*time.Minute)
	g.boardMoved("t1472", "running", gateresults.GateSession, 12*time.Minute)

	g.boardCard("t1414", 1414, "queued", gateresults.GateIntake, 20, nil)
	g.boardQueued("t1414", "work bound 3 of 3", 2*time.Hour)
	g.boardCard("t1453", 1453, "queued", gateresults.GateIntake, 21, boardChild("k1453"))
	g.boardQueued("t1453", "waits on #1451", 40*time.Minute)
	g.boardCard("t-noissue", 0, "queued", "", 22, boardChild("k-noissue"))
	g.depends("t1452", "t1451")
	g.depends("t1453", "t1451")
	g.boardLedger("t1472", time.Second, 12.4)

	d := g.boardDigestOf()
	type card struct {
		issue        int
		status, gate string
		age          time.Duration
		slot         bool
		flags        []carddigest.DigestFlag
	}
	var cards []card
	for _, c := range d.Cards {
		cards = append(cards, card{c.Issue, c.Status, c.Gate, c.Age.Truncate(time.Minute), c.SlotHeld, c.Flags})
	}
	wantCards := []card{
		{1410, "in-review", gateresults.GateApproval, 9*time.Hour + 40*time.Minute, false, nil},
		{1452, "waiting-deps", "", 3*time.Hour + 2*time.Minute, false, []carddigest.DigestFlag{{Name: "dependency_failed", Detail: "#1451"}}},
		{1472, "running", gateresults.GateSession, 12 * time.Minute, true, nil},
	}
	if !reflect.DeepEqual(cards, wantCards) {
		t.Errorf("cards =\n%+v\nwant\n%+v", cards, wantCards)
	}
	var queue []string
	for _, q := range d.Queue {
		queue = append(queue, fmt.Sprintf("%d %s %s %v", q.Issue, q.TaskID, q.Reason, q.Age.Truncate(time.Minute)))
	}
	if want := []string{"1414 t1414 work bound 3 of 3 2h0m0s", "1453 t1453 waits on #1451 40m0s", "0 t-noissue " + kernel.QueueNoIssue + " 0s"}; !slices.Equal(queue, want) {
		t.Errorf("queue = %q, want %q", queue, want)
	}
	if d.Slots != (cardfaces.BoardDigestSlots{Held: 1, Bound: 3}) {
		t.Errorf("slots = %+v, want 1 of 3", d.Slots)
	}
	if len(d.Plans) != 1 || d.Plans[0].Issue != 1344 || !maps.Equal(d.Plans[0].Children, map[string]int{"done": 2, "running": 1, "waiting-deps": 1, "queued": 2, "failed": 1}) {
		t.Errorf("plans = %+v, want the open plan #1344 with its cards by status", d.Plans)
	}
	var caps []string
	for _, c := range d.Caps {
		caps = append(caps, fmt.Sprintf("%s %.2f of %.2f", c.Name, c.SpentEUR, c.CapEUR))
	}
	if want := []string{"month 12.40 of 600.00", "day 12.40 of 150.00"}; !slices.Equal(caps, want) {
		t.Errorf("caps = %q, want %q", caps, want)
	}
}

// nodesRead is one read of the cluster's nodes.
type nodesRead struct {
	nodes []kube.NodeStorage
	err   error
}

func (n nodesRead) NodeStorage(context.Context) ([]kube.NodeStorage, []kube.PodRequest, error) {
	return n.nodes, nil, n.err
}

// The board digest shows the room on the nodes and which cards wait for it:
// sf-0 holds 16Gi and pods ask for 13Gi, two sessions of 4Gi, a check of
// 4Gi and 1Gi of other pods, so 3Gi are free. #7, never started, stands in
// the queue with its reason and its wait of 20 minutes, and #8, back from a
// wait, on its card's line. Nodes that cannot be read say so.
func TestTheBoardDigestShowsTheNodesMemoryAndTheCardsThatWaitForIt(t *testing.T) {
	const gib = int64(1) << 30
	const why = "waits for a node: a session needs 4Gi of memory, and no node has it free. 1 check and 2 sessions hold the nodes."
	g := newU5Board(t, nil)
	g.boardCard("t7", 7, "queued", "", 0, nil)
	g.boardQueued("t7", why, 20*time.Minute)
	g.boardCard("t8", 8, "queued", "", 1, nil)
	exec(t, g.pg, `UPDATE tasks SET resumed_at = $2, queue_since = $2, queue_reason = $3, queue_factory = true WHERE id = $1`, "t8", g.ago(time.Minute), why)
	pod := func(name string, gi int64) kube.PodRequest {
		return kube.PodRequest{Pod: name, Need: kube.PodNeed{Memory: gi * gib}}
	}
	read := nodesRead{nodes: []kube.NodeStorage{{Name: "sf-0", AllocatableMemory: 16 * gib, RequestedMemory: 13 * gib,
		Pods: []kube.PodRequest{pod("ns-1/worker-s-1", 4), pod("ns-2/worker-s-2", 4), pod("ci-1/ci-runner", 4), pod("platform/db", 1)}}}}
	place := func(n nodesRead) {
		g.r.Placer = &factoryd.Placer{Kube: n, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil }}
	}
	place(read)
	text := g.boardDigestOf().Render()
	for _, want := range []string{
		"#7     " + why + " It has waited 20m.\n",
		"  " + why + "\n",
		"nodes, with the sessions and checks of every project:\nsf-0  memory: pods ask for 13.0Gi of 16.0Gi, 3.0Gi free · 2 sessions · 1 check\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the board digest lacks %q:\n%s", want, text)
		}
	}
	place(nodesRead{err: errors.New("no answer")})
	if text := g.boardDigestOf().Render(); !strings.Contains(text, "nodes: they cannot be read now, so no new session starts until they can\n") {
		t.Errorf("the board digest hides that the nodes cannot be read:\n%s", text)
	}
}

// A card whose digest cannot be read gets a line that says why, and the
// board goes on to the next card, which has run without a step since its
// filing 23 h 59 m ago.
func TestTheBoardDigestNamesACardItCannotDigestAndGoesOn(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardCard("t1410", 1410, "running", gateresults.GateSession, 0, nil)
	g.boardCard("t1472", 1472, "running", gateresults.GateSession, 1, nil)
	g.store.Fail(objectstest.Status(403))
	d := g.boardDigestOf()
	if len(d.Cards) != 2 || d.Cards[0].Issue != 1410 || d.Cards[0].Unreadable == "" {
		t.Fatalf("cards = %+v, want #1410 first, named unreadable", d.Cards)
	}
	if c := d.Cards[1]; c.Issue != 1472 || c.Unreadable != "" || !c.SlotHeld ||
		!slices.Equal(c.Flags, []carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "run_quiet since " + carddigest.ClockText(g.base.Add(-24*time.Hour+time.Minute))}}) {
		t.Fatalf("the next card = %+v, want #1472 read whole with its quiet run flagged", c)
	}
}
