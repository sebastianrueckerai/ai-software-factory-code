package session_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

var factsNow = time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

// factsMax is cluster_facts' bound on an answer, 12 KiB.
const factsMax = 12 << 10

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

func pgStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "session"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if err := truncate(s); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return s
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
	s, api := pgStore(t), kubetest.New(t)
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

// An answer past 12 KiB is cut at its last whole line within the bound,
// and says how many bytes it lost.
func TestASessionsFactsAreCutAtTwelveKiB(t *testing.T) {
	s := pgStore(t)
	card(t, s, "t1")
	line := strings.Repeat("x", 99)
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = line
	}
	putDeath(t, s, "t1", "s1", kube.DeathRecord{Class: kube.DeathUnknown, Rule: kube.RuleNone, At: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC), Lines: lines})
	got, err := factoryd.ClusterFactsReader{Store: s}.SessionText(t.Context(), "t1", "s1", factsNow, false)
	head := "class: unknown\nrule: none\nat: 2026-11-20T10:00:00Z\nlines given to the next session:\n"
	total := len(head) + 200*100 - 1
	fit := (factsMax - len(head)) / 100
	kept := len(head) + fit*100 - 1
	want := head + strings.TrimSuffix(strings.Repeat(line+"\n", fit), "\n") + "\n[" + strconv.Itoa(total-kept) + " bytes cut]"
	if err != nil || got != want {
		t.Fatalf("got (%v) %d bytes, tail %q; want %d bytes", err, len(got), got[max(0, len(got)-40):], len(want))
	}
}

// A window is refused, with a 400 and the fitting ask, when a bound is
// missing, until comes first, it spans more than 24 hours, or it starts
// before the 30 days the log keeps; the exact bounds are taken.
func TestAWindowIsRefusedOutsideItsBounds(t *testing.T) {
	r := factoryd.ClusterFactsReader{Store: pgStore(t)}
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

// A call names a session or a window: both is a 400, a session alone reads
// the session, a window alone the window. A session neither recorded nor
// running is a 404, and a factory that keeps no facts answers 409.
func TestACallReadsASessionOrAWindowNotBoth(t *testing.T) {
	s := pgStore(t)
	card(t, s, "t1")
	putDeath(t, s, "t1", "s1", kube.DeathRecord{Class: kube.DeathUnknown, Rule: kube.RuleNone, At: factsNow})
	addIncidents(t, s, kube.PlatformIncident{Key: "a", At: factsNow.Add(-time.Minute), Kind: kube.IncidentNodeBoot, Subject: "n1"})
	r := factoryd.ClusterFactsReader{Store: s, Live: s}
	_, err := r.Text(t.Context(), "t1", "s1", factsNow.Add(-time.Hour), factsNow, factsNow, false)
	if code, msg := refusal(t, err); code != 400 || msg != "ask for a session or for a window, not both." {
		t.Errorf("both: %d %q", code, msg)
	}
	if got, err := r.Text(t.Context(), "t1", "s1", time.Time{}, time.Time{}, factsNow, false); err != nil || got != "class: unknown\nrule: none\nat: 2026-11-23T12:00:00Z" {
		t.Errorf("session = (%q, %v)", got, err)
	}
	if got, err := r.Text(t.Context(), "t1", "", factsNow.Add(-time.Hour), factsNow, factsNow, false); err != nil || got != "2026-11-23T11:59:00Z node_boot n1" {
		t.Errorf("window = (%q, %v)", got, err)
	}
	_, err = r.Text(t.Context(), "t1", "s9", time.Time{}, time.Time{}, factsNow, false)
	if code, msg := refusal(t, err); code != 404 || msg != "session s9 has no death record on this card: it pushed or reported, never began its work, was cancelled, "+
		"ended before the factory recorded deaths, or is no session of this card. Read card_step for its end." {
		t.Errorf("no record: %d %q", code, msg)
	}
	_, err = factoryd.ClusterFactsReader{Store: s}.SessionText(t.Context(), "t1", "s9", factsNow, false)
	if code, _ := refusal(t, err); code != 404 {
		t.Errorf("no record without a live reader: %d", code)
	}
	for name, call := range map[string]func(factoryd.ClusterFactsReader) error{
		"session": func(r factoryd.ClusterFactsReader) error {
			_, err := r.SessionText(t.Context(), "t1", "s1", factsNow, false)
			return err
		},
		"window": func(r factoryd.ClusterFactsReader) error {
			_, err := r.IncidentsText(t.Context(), factsNow.Add(-time.Hour), factsNow, factsNow)
			return err
		},
	} {
		if code, msg := refusal(t, call(factoryd.ClusterFactsReader{})); code != 409 || msg != "the factory keeps no cluster facts here" {
			t.Errorf("%s without a store: %d %q", name, code, msg)
		}
	}
}

// A read the store fails is the call's error, not a refusal.
func TestAStoresFailureIsTheCallsError(t *testing.T) {
	s := pgStore(t)
	card(t, s, "t1")
	putDeath(t, s, "t1", "s1", kube.DeathRecord{Class: kube.DeathUnknown, Rule: kube.RuleNone, At: factsNow, Node: "n1"})
	r := factoryd.ClusterFactsReader{Store: s}
	s.Close()
	var no *factoryd.FactsRefusal
	for name, call := range map[string]func() error{
		"record": func() error { _, err := r.SessionText(t.Context(), "t1", "s1", factsNow, false); return err },
		"window": func() error {
			_, err := r.IncidentsText(t.Context(), factsNow.Add(-time.Hour), factsNow, factsNow)
			return err
		},
	} {
		if err := call(); err == nil || errors.As(err, &no) {
			t.Errorf("%s: %v, want the store's error", name, err)
		}
	}
}

// A running session reads as its pod now: phase, reason, node, containers,
// the node's state, and the incidents on its node since it started.
func TestARunningSessionsFactsReadItsPodAndNodeNow(t *testing.T) {
	s, api := pgStore(t), kubetest.New(t)
	card(t, s, "t1")
	started := factsNow.Add(-20 * time.Minute)
	addIncidents(t, s,
		kube.PlatformIncident{Key: "on", At: started.Add(5 * time.Minute), Kind: kube.IncidentGuardKill, Subject: "pod/x", Node: "n1", Detail: map[string]any{"source": "guard"}},
		kube.PlatformIncident{Key: "other", At: started.Add(5 * time.Minute), Kind: kube.IncidentGuardKill, Subject: "pod/y", Node: "n2"},
		kube.PlatformIncident{Key: "before", At: started.Add(-time.Minute), Kind: kube.IncidentGuardKill, Subject: "pod/z", Node: "n1"})
	if err := s.PutLiveSession(t.Context(), factoryd.LiveSession{TaskID: "t1", SessionID: "s1", Namespace: "ns", Pod: "p", StartedAt: started, Deadline: factsNow.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	api.Put("/api/v1/namespaces/ns/pods/p", `{"spec":{"nodeName":"n1"},"status":{"phase":"Running","reason":"Terminated","containerStatuses":[
		{"name":"agent","state":{"running":{}}},{"name":"sidecar","restartCount":3,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}`)
	api.Put("/api/v1/nodes/n1", `{"status":{"nodeInfo":{"bootID":"b1"},"conditions":[{"type":"Ready","status":"True","lastTransitionTime":"2026-11-23T10:40:00Z"}]}}`)
	r := factoryd.ClusterFactsReader{Store: s, Live: s, Kube: client(t, api)}
	got, err := r.SessionText(t.Context(), "t1", "s1", factsNow, false)
	want := "session s1 is running\n" +
		"pod phase: Running\n" +
		"pod reason: Terminated\n" +
		"node: n1\n" +
		"container agent: running, restarts 0\n" +
		"container sidecar: waiting CrashLoopBackOff, restarts 3\n" +
		"node now: ready true, since 2026-11-23T10:40:00Z, boot b1\n" +
		"incidents on its node since 2026-11-23T11:40:00Z:\n" +
		"- 2026-11-23T11:45:00Z guard_kill pod/x on n1 source=guard"
	if err != nil || got != want {
		t.Fatalf("got (%v)\n%s\nwant\n%s", err, got, want)
	}
	_, err = r.SessionText(t.Context(), "t1", "s2", factsNow, false)
	if code, _ := refusal(t, err); code != 404 {
		t.Fatalf("another session of the card: %d, want 404", code)
	}
}
