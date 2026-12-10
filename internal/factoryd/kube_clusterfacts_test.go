package factoryd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
)

func putSessionDeath(t *testing.T, s ClusterStore, task, session string, d DeathRecord) {
	t.Helper()
	if err := s.PutPodDeath(context.Background(), PodDeath{Kind: "session", TaskID: task, SessionID: session, Record: d}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckinOffersClusterFacts(t *testing.T) {
	g := skeletonRig(t)
	cs := newFakeClusterStore()
	g.r.cfg.Cluster = cs
	putSessionDeath(t, cs, "t1410", "s-1-41", DeathRecord{Class: DeathPlatform, Rule: RuleNodeRebooted, At: digestAt(55), Node: "n2"})
	putSessionDeath(t, cs, "t1999", "s-other", DeathRecord{Class: DeathPlatform, Rule: RuleNodeRebooted, At: digestAt(55)})
	tools := &runnerTools{r: g.r.session, taskID: "t1410", ask: &CheckInAsk{ParentSession: "s-1-41"}}
	out, cut, err := tools.Tool(t.Context(), "cluster_facts", nil)
	if want := "class: platform\nrule: node_rebooted\nat: 2026-11-01T00:55:00Z\nnode: n2"; out != want || cut || err != nil {
		t.Fatalf("cluster_facts = (%q, %v, %v), want %q", out, cut, err, want)
	}
	_, _, err = tools.Tool(t.Context(), "cluster_facts", map[string]any{"session": "s-other"})
	if err == nil || !strings.HasPrefix(err.Error(), "session s-other has no death record") {
		t.Fatalf("another card's session = %v, want the no-record refusal", err)
	}
}

func TestCheckinReadsItsRunningParentLive(t *testing.T) {
	g := skeletonRig(t)
	g.r.cfg.Cluster = newFakeClusterStore()
	g.store.liveSessions = map[string]LiveSession{"t1410": {TaskID: "t1410", SessionID: "s-live", Namespace: "ns", Pod: "p", StartedAt: digestAt(10)}}
	g.r.kube = &fakeKube{}
	tools := &runnerTools{r: g.r.session, taskID: "t1410", ask: &CheckInAsk{ParentSession: "s-live"}}
	out, _, err := tools.Tool(t.Context(), "cluster_facts", nil)
	if err != nil || !strings.HasPrefix(out, "session s-live is running\n") {
		t.Fatalf("cluster_facts = (%q, %v), want the live read", out, err)
	}
}

func TestRungOneReadsClusterFacts(t *testing.T) {
	g := skeletonRig(t)
	cs := newFakeClusterStore()
	g.r.cfg.Cluster = cs
	g.at(700)
	for id, at := range map[string]int{"s-1-41": 41, "s-5-600": 600} {
		g.store.sessions[id] = Session{ID: id, TaskID: "t1410", CreatedAt: digestAt(at)}
	}
	g.r.objects.Put(t.Context(), "sessions/t1410/s-5-600.jsonl", []byte("{}\n"))
	putSessionDeath(t, cs, "t1410", "s-5-600", DeathRecord{Class: DeathOwnLimit, Rule: RuleMemoryLimit, At: digestAt(610)})
	putSessionDeath(t, cs, "t1999", "s-other", DeathRecord{Class: DeathPlatform, Rule: RuleGuardKill, At: digestAt(610)})
	tools := &CaseTools{r: g.r.ladder, t: Task{ID: "t1410"}}
	out, _, err := tools.Tool(t.Context(), "cluster_facts", nil)
	if want := "class: own_limit\nrule: memory_limit\nat: 2026-11-01T10:10:00Z"; out != want || err != nil {
		t.Fatalf("newest session = (%q, %v), want %q", out, err, want)
	}
	if _, _, err := tools.Tool(t.Context(), "cluster_facts", map[string]any{"session": "s-other"}); err == nil || !strings.HasPrefix(err.Error(), "session s-other has no death record") {
		t.Fatalf("another card's session = %v, want the no-record refusal", err)
	}
}

type failingGet struct{ objects.ObjectStore }

func (failingGet) Get(context.Context, string) ([]byte, error) { return nil, errors.New("s3 down") }

func TestRungOneKeepsTheNewestSessionWhenItsRecordFailsToRead(t *testing.T) {
	g := skeletonRig(t)
	cs := newFakeClusterStore()
	g.r.cfg.Cluster = cs
	g.at(700)
	g.store.sessions["s-5-600"] = Session{ID: "s-5-600", TaskID: "t1410", CreatedAt: digestAt(600)}
	g.r.objects = failingGet{g.r.objects}
	putSessionDeath(t, cs, "t1410", "s-5-600", DeathRecord{Class: DeathOwnLimit, Rule: RuleMemoryLimit, At: digestAt(610)})
	out, _, err := (&CaseTools{r: g.r.ladder, t: Task{ID: "t1410"}}).Tool(t.Context(), "cluster_facts", nil)
	if !strings.HasPrefix(out, "class: own_limit") || err != nil {
		t.Fatalf("got (%q, %v), want the newest session's facts", out, err)
	}
}

func ownLimitRecord() DeathRecord {
	rec := DeathRecord{Class: DeathOwnLimit, Rule: RuleMemoryLimit, At: digestAt(610), LastCommand: "go test ./proofs/key_log"}
	rec.Lines = GateLines(rec, "", true)
	return rec
}

func TestCheckinAndRungOneShowTheCommandAndTheLines(t *testing.T) {
	g := skeletonRig(t)
	cs := newFakeClusterStore()
	g.r.cfg.Cluster = cs
	g.at(700)
	g.store.sessions["s-5-600"] = Session{ID: "s-5-600", TaskID: "t1410", CreatedAt: digestAt(600)}
	putSessionDeath(t, cs, "t1410", "s-5-600", ownLimitRecord())
	checkin := &runnerTools{r: g.r.session, taskID: "t1410", ask: &CheckInAsk{ParentSession: "s-5-600"}}
	rung := &CaseTools{r: g.r.ladder, t: Task{ID: "t1410"}}
	for name, tools := range map[string]interface {
		Tool(context.Context, string, map[string]any) (string, bool, error)
	}{"check-in": checkin, "rung 1": rung} {
		out, _, err := tools.Tool(t.Context(), "cluster_facts", nil)
		if err != nil || !strings.Contains(out, "last command: go test ./proofs/key_log") || !strings.Contains(out, "lines given to the next session:\n") {
			t.Errorf("%s: (%q, %v), want the command and the lines", name, out, err)
		}
	}
}
