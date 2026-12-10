package kube_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// kernelLog is a KernelSource that answers its kills and records the
// window it was asked.
type kernelLog struct {
	kills    []factoryd.KernelKill
	err      error
	from, to time.Time
	uid      string
}

func (k *kernelLog) KernelLines(_ context.Context, from, to time.Time, podUID string) ([]factoryd.KernelKill, error) {
	k.from, k.to, k.uid = from, to, podUID
	return k.kills, k.err
}

// sweepCluster is a cluster of three nodes, sf-2 not ready since ten
// minutes and sf-3 not ready since a time it never stated, and factoryd's
// pods: one that restarted an hour ago, a failed one, and a Job's.
func sweepCluster(t *testing.T, now time.Time) *kubetest.Server {
	api := kubetest.New(t)
	stamp := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	api.Put("/api/v1/nodes/sf-1", `{"status":{"nodeInfo":{"bootID":"b1"},"conditions":[{"type":"Ready","status":"True"}]}}`)
	api.Put("/api/v1/nodes/sf-2", `{"status":{"nodeInfo":{"bootID":"b2"},"conditions":[{"type":"Ready","status":"False","lastTransitionTime":"`+stamp(-10*time.Minute)+`"}]}}`)
	api.Put("/api/v1/nodes/sf-3", `{"status":{"nodeInfo":{"bootID":"b3"},"conditions":[{"type":"Ready","status":"False"}]}}`)
	api.Put("/api/v1/namespaces/factory/pods/factoryd-1", `{"metadata":{"uid":"uid-f","labels":{"app":"factoryd"}},"spec":{"nodeName":"sf-1"},
		"status":{"phase":"Running","containerStatuses":[
		{"name":"factoryd","restartCount":1,"state":{"running":{"startedAt":"`+stamp(-59*time.Minute)+`"}},
		 "lastState":{"terminated":{"reason":"OOMKilled","exitCode":137,"finishedAt":"`+stamp(-time.Hour)+`"}}},
		{"name":"sidecar","state":{"running":{}}},
		{"name":"ancient","lastState":{"terminated":{"reason":"Error","exitCode":1,"finishedAt":"`+stamp(-40*24*time.Hour)+`"}}}]}}`)
	api.Put("/api/v1/namespaces/factory/pods/migrate-1", `{"metadata":{"uid":"uid-m","labels":{"app":"factoryd"}},"spec":{"nodeName":"sf-1"},
		"status":{"phase":"Failed","containerStatuses":[{"name":"migrate","lastState":{"terminated":{"reason":"Error","exitCode":1,"finishedAt":"`+stamp(-30*time.Minute)+`"}}}]}}`)
	api.Put("/api/v1/namespaces/factory/pods/migrate-2", `{"metadata":{"uid":"uid-j","labels":{"app":"factoryd"},"ownerReferences":[{"kind":"Job","controller":true}]},"spec":{"nodeName":"sf-1"},
		"status":{"phase":"Running","containerStatuses":[{"name":"migrate","lastState":{"terminated":{"reason":"Error","exitCode":1,"finishedAt":"`+stamp(-20*time.Minute)+`"}}}]}}`)
	return api
}

func sweepKills(now time.Time) *kernelLog {
	return &kernelLog{kills: []factoryd.KernelKill{
		{Source: "guard", Node: "sf-2", PodUID: "uid-k", Seq: 711, At: now.Add(-2 * time.Minute)},
		{Source: "kernel", Node: "sf-2", PodUID: "uid-n", Seq: 712, Constraint: "CONSTRAINT_NONE", At: now.Add(-90*time.Second + 250*time.Millisecond)},
		{Source: "kernel", Node: "sf-2", PodUID: "uid-m", Seq: 713, Constraint: "CONSTRAINT_MEMCG", At: now.Add(-80 * time.Second)},
	}}
}

func incidentsByKey(t *testing.T, s *factoryd.PGStore, now time.Time) map[string]factoryd.PlatformIncident {
	t.Helper()
	in, err := s.PlatformIncidents(t.Context(), now.Add(-60*24*time.Hour), now, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]factoryd.PlatformIncident{}
	for _, p := range in {
		out[p.Key] = p
	}
	return out
}

// A pass records the kernel's kills of its window, the restarts of the
// watched services' running pods but a Job's, each node's boot and a node
// that is not ready. A second pass a minute later reads an overlapping
// window and adds nothing, and a row the retention would prune at once is
// never written.
func TestASweepRecordsEachIncidentOnce(t *testing.T) {
	s := pgStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	api, kernel := sweepCluster(t, now), sweepKills(now)
	rec := &written{ClusterStore: s}
	w := &factoryd.IncidentSweep{Store: rec, Kube: client(t, api), Kernel: kernel, Now: func() time.Time { return now }}
	if err := w.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, k := range rec.keys {
		if strings.Contains(k, "/ancient/") || strings.HasPrefix(k, "notready/sf-3/") {
			t.Errorf("wrote %s, which the retention prunes at once", k)
		}
	}
	if !kernel.to.Equal(now) || !kernel.from.Equal(now.Add(-factoryd.KernelWindow)) || kernel.uid != "" {
		t.Errorf("kernel window %v..%v for pod %q, want every pod's last 15 minutes", kernel.from, kernel.to, kernel.uid)
	}
	later := now.Add(time.Minute)
	w.Now = func() time.Time { return later }
	if err := w.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	byKey := incidentsByKey(t, s, later)
	if len(byKey) != 8 {
		t.Fatalf("%d rows, want 8 (3 kills, 1 restart, 3 boots, 1 not ready): %v", len(byKey), byKey)
	}
	stamp := func(at time.Time) string { return at.Format(time.RFC3339Nano) }
	kill := byKey["kmsg/sf-2/711/"+stamp(now.Add(-2*time.Minute))]
	if kill.Kind != factoryd.IncidentGuardKill || kill.Subject != "uid-k" || kill.PodUID != "uid-k" || kill.Node != "sf-2" || len(kill.Detail) != 0 {
		t.Errorf("guard row %+v", kill)
	}
	oomAt := now.Add(-90*time.Second + 250*time.Millisecond)
	oom := byKey["kmsg/sf-2/712/"+oomAt.Format("2006-01-02T15:04:05")+".25Z"]
	if oom.Kind != factoryd.IncidentKernelOOM || oom.Subject != "uid-n" || oom.Detail["constraint"] != "CONSTRAINT_NONE" || !oom.At.Equal(oomAt) {
		t.Errorf("node oom row %+v", oom)
	}
	if memcg := byKey["kmsg/sf-2/713/"+stamp(now.Add(-80*time.Second))]; memcg.Kind != factoryd.IncidentKernelOOM || memcg.Detail["constraint"] != "CONSTRAINT_MEMCG" {
		t.Errorf("memcg row %+v", memcg)
	}
	fin := now.Add(-time.Hour)
	restart := byKey["restart/uid-f/factoryd/"+stamp(fin)]
	if restart.Kind != factoryd.IncidentRestart || restart.Subject != "factoryd" || restart.Node != "sf-1" || restart.Namespace != "factory" || restart.PodUID != "uid-f" ||
		!restart.At.Equal(fin) || restart.Until == nil || !restart.Until.Equal(now.Add(-59*time.Minute)) ||
		restart.Detail["container"] != "factoryd" || restart.Detail["reason"] != "OOMKilled" || restart.Detail["exit_code"] != float64(137) {
		t.Errorf("restart row %+v", restart)
	}
	for _, k := range []string{"boot/sf-1/b1", "boot/sf-2/b2", "boot/sf-3/b3"} {
		if boot := byKey[k]; boot.Kind != factoryd.IncidentNodeBoot || !boot.At.Equal(now) {
			t.Errorf("%s: %+v, want a boot at the first pass", k, boot)
		}
	}
	if nr := byKey["notready/sf-2/"+stamp(now.Add(-10*time.Minute))]; nr.Kind != factoryd.IncidentNodeNotReady || !nr.At.Equal(now.Add(-10*time.Minute)) || nr.Node != "sf-2" {
		t.Errorf("not ready row %+v", nr)
	}
}

// written records the keys of the incidents handed to the store.
type written struct {
	factoryd.ClusterStore
	keys []string
}

func (w *written) AddPlatformIncidents(ctx context.Context, in []factoryd.PlatformIncident) (int, error) {
	for _, p := range in {
		w.keys = append(w.keys, p.Key)
	}
	return w.ClusterStore.AddPlatformIncidents(ctx, in)
}

// A source that fails is named in the pass's error, and the other sources
// are still recorded; a pass without a kernel source reads none.
func TestASweepKeepsGoingWhenOneSourceFails(t *testing.T) {
	s := pgStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	api, kernel := sweepCluster(t, now), sweepKills(now)
	kernel.err = errors.New("signoz is down")
	api.Fail(kubetest.Status(500, "apiserver busy"))
	w := &factoryd.IncidentSweep{Store: s, Kube: client(t, api), Kernel: kernel, Now: func() time.Time { return now }}
	err := w.Run(t.Context())
	if !errors.Is(err, kernel.err) || !strings.Contains(err.Error(), "kernel log: signoz is down") || !strings.Contains(err.Error(), "service factoryd: kube GET") {
		t.Fatalf("Run = %v, want the kernel's and factoryd's errors", err)
	}
	if n := len(incidentsByKey(t, s, now)); n != 4 {
		t.Errorf("%d rows, want the four node rows", n)
	}
	w.Kernel = nil
	if err := w.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := len(incidentsByKey(t, s, now)); n != 5 {
		t.Errorf("%d rows, want the restart beside the node rows", n)
	}
}

// A store that refuses every write and the prune fails the pass, naming
// each.
func TestASweepNamesEveryWriteTheStoreRefused(t *testing.T) {
	s := pgStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	w := &factoryd.IncidentSweep{Store: s, Kube: client(t, sweepCluster(t, now)), Kernel: sweepKills(now)}
	s.Close()
	err := w.Run(t.Context())
	for _, want := range []string{"kernel log: ", "service factoryd: ", "nodes: ", "prune: "} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Run = %v, want %q named", err, want)
		}
	}
}

// The sweep watches factoryd, the gateway, LiteLLM, OpenBao, Forgejo and
// the API server, each by its namespace and selector.
func TestTheSweepWatchesThePlatformsServices(t *testing.T) {
	want := []factoryd.WatchedService{
		{Name: "factoryd", Namespace: "factory", Selector: "app=factoryd"},
		{Name: "factory-gateway", Namespace: "factory", Selector: "app=factory-gateway"},
		{Name: "litellm", Namespace: "platform", Selector: "app.kubernetes.io/name=litellm,app.kubernetes.io/instance=litellm"},
		{Name: "openbao", Namespace: "platform", Selector: "app.kubernetes.io/name=openbao,app.kubernetes.io/instance=openbao"},
		{Name: "forgejo", Namespace: "forgejo", Selector: "app.kubernetes.io/name=forgejo,app.kubernetes.io/instance=forgejo"},
		{Name: "kube-apiserver", Namespace: "kube-system", Selector: "k8s-app=kube-apiserver"},
	}
	if len(factoryd.WatchedServices) != len(want) {
		t.Fatalf("%d services, want %d", len(factoryd.WatchedServices), len(want))
	}
	for i, w := range want {
		if factoryd.WatchedServices[i] != w {
			t.Errorf("service %d = %+v, want %+v", i, factoryd.WatchedServices[i], w)
		}
	}
}
