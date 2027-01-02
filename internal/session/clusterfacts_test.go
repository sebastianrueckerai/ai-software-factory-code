package session_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

var factsNow = time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

// client is the pod's client as NewInClusterKube builds it, pointed at the
// fake server by the service address and the service-account mount.
func client(t *testing.T, s *kubetest.Server) *kube.InClusterKube {
	t.Helper()
	old := kube.SaDirForTest(s.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", s.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", s.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// card stores a running agent card of repository o/app.
func card(t *testing.T, s *factoryd.PGStore, id string) {
	t.Helper()
	if err := s.CreateTask(context.Background(), kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: "running", Repository: "o/app", BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
}

func putDeath(t *testing.T, s *factoryd.PGStore, task, session string, d kube.DeathRecord) {
	t.Helper()
	if err := s.PutPodDeath(t.Context(), kube.PodDeath{Kind: "session", TaskID: task, SessionID: session, Record: d}); err != nil {
		t.Fatal(err)
	}
}

func addIncidents(t *testing.T, s *factoryd.PGStore, in ...kube.PlatformIncident) {
	t.Helper()
	if _, err := s.AddPlatformIncidents(t.Context(), in); err != nil {
		t.Fatal(err)
	}
}

func refusal(t *testing.T, err error) (int, string) {
	t.Helper()
	var no *factoryd.FactsRefusal
	if !errors.As(err, &no) {
		t.Fatalf("err = %v, want a FactsRefusal", err)
	}
	if no.Error() != no.Msg {
		t.Errorf("Error() = %q, want its message %q", no.Error(), no.Msg)
	}
	return no.Status, no.Msg
}

// A session's record reads as its fields, the node as it is now, the
// service restarts and pod events it holds, the incidents on its node in
// its life, and the lines given to the next session.
func TestASessionsFactsHoldEveryFieldOfItsRecord(t *testing.T) {
	s, api := factorydtest.Store(t, "session"), kubetest.New(t)
	card(t, s, "t1")
	at := time.Date(2026, 11, 20, 10, 5, 0, 0, time.UTC)
	started := at.Add(-30 * time.Minute)
	until := at
	addIncidents(t, s,
		kube.PlatformIncident{Key: "k1", At: at.Add(-5 * time.Minute), Kind: kube.IncidentGuardKill, Subject: "pod/a", Node: "n1", Detail: map[string]any{"constraint": "CONSTRAINT_NONE"}},
		kube.PlatformIncident{Key: "k2", At: at.Add(-time.Minute), Until: &until, Kind: kube.IncidentRestart, Subject: "litellm", Node: "n1"},
		kube.PlatformIncident{Key: "k3", At: at.Add(-time.Minute), Kind: kube.IncidentGuardKill, Subject: "pod/b", Node: "n2"},
		kube.PlatformIncident{Key: "k4", At: started.Add(-time.Hour), Kind: kube.IncidentNodeBoot, Subject: "n1", Node: "n1"})
	putDeath(t, s, "t1", "s1", kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleGuardKill, At: at, Started: started, Node: "n1", PodUID: "uid-1",
		ExitCode: 137, Reason: "Error", Container: "agent", Condition: "DisruptionTarget", Resource: "memory", Limit: "2Gi",
		KillSource: "guard", LastCommand: "go test ./...",
		Restarts: []kube.ServiceRestart{{Service: kube.ServiceLiteLLM, From: at.Add(-time.Minute), Until: at, Cause: "guard"},
			{Service: kube.ServiceForgejo, From: at.Add(-2 * time.Minute)}},
		Events: []kube.PodEvent{{Reason: "Killing", Type: "Normal", Message: "secret kubelet text", At: at, Count: 2},
			{Reason: "Evicted", Type: "Warning", Message: "low memory", At: at.Add(time.Second)}},
		Lines: []string{"the platform ended this session", "no fault of yours"}})
	api.Put("/api/v1/nodes/n1", `{"status":{"nodeInfo":{"bootID":"boot-9"},"conditions":[{"type":"Ready","status":"True","lastTransitionTime":"2026-11-18T10:05:00Z"}]}}`)
	r := factoryd.ClusterFactsReader{Store: s, Kube: client(t, api)}
	got, err := r.SessionText(t.Context(), "t1", "s1", factsNow, false)
	want := "class: platform\n" +
		"rule: guard_kill\n" +
		"at: 2026-11-20T10:05:00Z\n" +
		"node: n1\n" +
		"pod: uid-1\n" +
		"exit code: 137 Error\n" +
		"container: agent\n" +
		"condition: DisruptionTarget\n" +
		"resource: memory\n" +
		"limit: 2Gi\n" +
		"kill: memory guard\n" +
		"last command: go test ./...\n" +
		"node now: ready true, since 2026-11-18T10:05:00Z, boot boot-9\n" +
		"service restarts in the session's life:\n" +
		"- litellm 2026-11-20T10:04:00Z to 2026-11-20T10:05:00Z UTC, guard\n" +
		"- forgejo 2026-11-20T10:03:00Z UTC\n" +
		"events of the pod:\n" +
		"- 2026-11-20T10:05:00Z Normal Killing (x2)\n" +
		"- 2026-11-20T10:05:01Z Warning Evicted (x1)\n" +
		"incidents on its node:\n" +
		"- 2026-11-20T10:00:00Z guard_kill pod/a on n1 constraint=CONSTRAINT_NONE\n" +
		"- 2026-11-20T10:04:00Z restart litellm on n1 to 2026-11-20T10:05:00Z\n" +
		"lines given to the next session:\n" +
		"the platform ended this session\n" +
		"no fault of yours"
	if err != nil || got != want {
		t.Fatalf("got (%v)\n%s\nwant\n%s", err, got, want)
	}
}

// A record with no kill says so only when the nodes' kernel logs were read for
// one.
func TestASessionsFactsSayThatNoKillWasLogged(t *testing.T) {
	s := factorydtest.Store(t, "session")
	card(t, s, "t1")
	at := time.Date(2027, 1, 2, 12, 59, 20, 0, time.UTC)
	const line = "kill: no line of the nodes' kernel logs named one"
	for id, read := range map[string]bool{"s1": true, "s2": false} {
		putDeath(t, s, "t1", id, kube.DeathRecord{Class: kube.DeathUnknown, Rule: kube.RuleNone, At: at, Started: at.Add(-time.Hour), ExitCode: 128, Reason: "Error", KernelRead: read})
		got, err := factoryd.ClusterFactsReader{Store: s}.SessionText(t.Context(), "t1", id, factsNow, false)
		if err != nil || strings.Contains(got, line) != read {
			t.Errorf("the kernel logs read %v: got (%v)\n%s", read, err, got)
		}
	}
}

// A window is refused, with a 400 and the fitting ask, when a bound is
// missing, until comes first, it spans more than 24 hours, or it starts
// before the 30 days the log keeps; the exact bounds are taken.
func TestAWindowIsRefusedOutsideItsBounds(t *testing.T) {
	r := factoryd.ClusterFactsReader{Store: factorydtest.Store(t, "session")}
	h := func(d time.Duration) time.Time { return factsNow.Add(d) }
	for _, c := range []struct {
		name         string
		since, until time.Time
		want         string
	}{
		{"until before since", h(-time.Hour), h(-2 * time.Hour), "until comes before since: ask with since before until."},
		{"too wide", h(-26 * time.Hour), h(-time.Hour), "a window holds at most 24 hours: ask with since and until at most 24 hours apart."},
		{"just over 24 hours", h(-24*time.Hour - time.Second), factsNow, "a window holds at most 24 hours: ask with since and until at most 24 hours apart."},
		{"too old", h(-31 * 24 * time.Hour), h(-31*24*time.Hour + time.Hour), "the incident log keeps 30 days: ask for a window after 2026-10-24."},
		{"just too old", h(-kube.IncidentRetention - time.Second), h(-kube.IncidentRetention + time.Hour), "the incident log keeps 30 days: ask for a window after 2026-10-24."},
		{"until missing", h(-time.Hour), time.Time{}, "ask with both since and until, or with a session."},
		{"since missing", time.Time{}, h(-time.Hour), "ask with both since and until, or with a session."},
	} {
		_, err := r.IncidentsText(t.Context(), c.since, c.until, factsNow)
		if code, msg := refusal(t, err); code != 400 || msg != c.want {
			t.Errorf("%s: %d %q, want 400 %q", c.name, code, msg, c.want)
		}
	}
	for name, w := range map[string][2]time.Time{
		"exactly 24 hours":   {h(-24 * time.Hour), factsNow},
		"exactly 30 days":    {h(-kube.IncidentRetention), h(-kube.IncidentRetention + time.Hour)},
		"until equals since": {h(-time.Hour), h(-time.Hour)},
	} {
		if _, err := r.IncidentsText(t.Context(), w[0], w[1], factsNow); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
}
