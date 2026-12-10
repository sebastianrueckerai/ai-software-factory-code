package factoryd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const (
	gi  = int64(1) << 30
	mib = int64(1) << 20
)

// A cache's claim requests its project's cap, which infra's setup prunes
// the directory to.
func TestCacheClaimRequestsTheCap(t *testing.T) {
	got := cacheClaim("cache-ci-m", 2)["spec"].(map[string]any)["resources"].(map[string]any)["requests"].(map[string]any)["storage"]
	if got != "2Gi" {
		t.Fatalf("storage request = %v, want 2Gi", got)
	}
}

// The real client reads the schedulable nodes and every live pod of the cluster, page by page, as the
// scheduler counts them. A pod with no node counts on the node an affinity pins it to, and one with an unreadable quantity fills its node.
func TestNodeStorageReadsNodesAndPodRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes":
			fmt.Fprint(w, `{"items":[
			 {"metadata":{"name":"n1"},"spec":{"taints":[{"key":"dedicated","value":"ci","effect":"NoSchedule"}]},"status":{"allocatable":{"ephemeral-storage":"96000000000","cpu":"4","memory":"16Gi"},"conditions":[{"type":"Ready","status":"True"}]}},
			 {"metadata":{"name":"n2"},"status":{"allocatable":{"ephemeral-storage":"80Gi"},"conditions":[{"type":"Ready","status":"True"}]}},
			 {"metadata":{"name":"n3"},"spec":{"unschedulable":true},"status":{"allocatable":{"ephemeral-storage":"90Gi"},"conditions":[{"type":"Ready","status":"True"}]}},
			 {"metadata":{"name":"n4"},"status":{"allocatable":{"ephemeral-storage":"90Gi"},"conditions":[{"type":"Ready","status":"False"}]}}]}`)
		case "/api/v1/pods":
			if got := r.URL.Query().Get("fieldSelector"); got != "status.phase!=Succeeded,status.phase!=Failed" {
				t.Errorf("fieldSelector = %q", got)
			}
			if r.URL.Query().Get("limit") != "200" {
				t.Errorf("limit = %q, want 200", r.URL.Query().Get("limit"))
			}
			switch r.URL.Query().Get("continue") {
			case "":
				fmt.Fprint(w, `{"metadata":{"continue":"page2"},"items":[
				 {"metadata":{"namespace":"factory-agents-1","name":"a"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"ephemeral-storage":"18Gi","cpu":"500m","memory":"1Gi"}}},{"resources":{"requests":{"ephemeral-storage":"2Gi","cpu":"1","memory":"2Gi"}}}],"initContainers":[{"resources":{"requests":{"ephemeral-storage":"18Gi","cpu":"2","memory":"1Gi"}}}]}},
				 {"metadata":{"namespace":"factory-agents-1","name":"b"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"cpu":"1"}}}]}}]}`)
			case "page2":
				fmt.Fprint(w, `{"metadata":{"continue":"page3"},"items":[
				 {"metadata":{"namespace":"factory-agents-1","name":"c"},"spec":{"nodeName":"n2","containers":[{"resources":{"requests":{"ephemeral-storage":"1Gi"}}}],"initContainers":[{"resources":{"requests":{"ephemeral-storage":"22Gi"}}}]}},
				 {"metadata":{"namespace":"factory-agents-1","name":"d"},"spec":{"containers":[{"resources":{"requests":{"ephemeral-storage":"22Gi"}}}]}},
				 {"metadata":{"namespace":"factory-agents-ci-7","name":"ci-runner"},"spec":{"affinity":{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[{"matchFields":[{"key":"metadata.name","operator":"In","values":["n1"]}]}]}}},"containers":[{"resources":{"requests":{"ephemeral-storage":"6Gi","cpu":"1","memory":"1Gi"}}}]}},
				 {"metadata":{"namespace":"factory-agents-1","name":"cordoned"},"spec":{"nodeName":"n3","containers":[{"resources":{"requests":{"ephemeral-storage":"50Gi"}}}]}}]}`)
			case "page3":
				fmt.Fprint(w, `{"metadata":{},"items":[
				 {"metadata":{"namespace":"forgejo","name":"runner"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"ephemeral-storage":"50Gi"}}}]}},
				 {"metadata":{"namespace":"kube-system","name":"dns"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"cpu":"250m","memory":"512Mi"}}}],"overhead":{"cpu":"50m","memory":"64Mi"}}},
				 {"metadata":{"namespace":"factory-agents-1","name":"worker-s-x1"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"ephemeral-storage":"22Gi","cpu":"250m","memory":"4Gi"}}}]}},
				 {"metadata":{"namespace":"forgejo","name":"odd"},"spec":{"nodeName":"n2","containers":[{"resources":{"requests":{"ephemeral-storage":"banana"}}}]}}]}`)
			default:
				t.Errorf("unexpected page %s", r.URL)
			}
		default:
			t.Errorf("unexpected read %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := SaDirForTest(dir)
	t.Cleanup(func() { SaDirForTest(old) })
	nodes, unplaced, err := (&InClusterKube{Host: srv.URL, HTTP: srv.Client()}).NodeStorage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// n1: 20 GiB (a: max(18+2, 18)) + 50 GiB (runner); n2: 22 GiB (c: max(1, 22)),
	// then the unreadable pod fills it; n3 and n4 are no nodes. n1's CPU: pod a
	// max(500m + 1 CPU, 2 CPU init) = 2000m, pod b 1000m, kube-system's dns 250m
	// and its overhead 50m: 3300m; its memory: a max(1Gi + 2Gi, 1Gi) = 3Gi, dns
	// 512Mi and its overhead 64Mi: 3Gi + 576Mi. The session pod worker-s-x1 adds
	// 22 GiB, 250m and 4Gi. Every pod is listed in Pods. The runner pod pinned
	// to n1 adds 6 GiB, 1000m and 1Gi before it has a node: n1 holds 98 GiB,
	// 4550m and 8Gi + 576Mi. d, pinned nowhere, is unplaced.
	want := []NodeStorage{{Name: "n1", Allocatable: 96000000000, Requested: 98 * gi, AllocatableCPU: 4000, RequestedCPU: 4550,
		AllocatableMemory: 16 * gi, RequestedMemory: 8*gi + 576<<20, Pods: []string{"factory-agents-1/a", "factory-agents-1/b", "factory-agents-ci-7/ci-runner", "forgejo/runner", "kube-system/dns", "factory-agents-1/worker-s-x1"},
		Taints: []NodeTaint{{"dedicated", "ci", "NoSchedule"}}},
		{Name: "n2", Allocatable: 80 * gi, Requested: 80 * gi, Pods: []string{"factory-agents-1/c", "forgejo/odd"}}}
	if fmt.Sprint(nodes) != fmt.Sprint(want) || !reflect.DeepEqual(unplaced, []UnplacedPod{{Pod: "factory-agents-1/d", Need: PodNeed{Storage: 22 * gi}}}) {
		t.Fatalf("nodes %v, unplaced %v; want %v and d's 22 GiB", nodes, unplaced, want)
	}
}

// Every form of a Kubernetes quantity reads as bytes, rounded up.
func TestParseBytesReadsEveryQuantityForm(t *testing.T) {
	for q, want := range map[string]int64{
		"": 0, "0": 0, "123": 123, "96000000000": 96000000000, "18Gi": 18 << 30, "1536Mi": 1536 << 20, "1.5Gi": 3 << 29,
		"1k": 1000, "2M": 2e6, "3G": 3e9, "4T": 4e12, "1P": 1e15, "1Pi": 1 << 50, "1e9": 1e9, "129e6": 129e6, "12E3": 12000,
		"1E": 1e18, "500m": 1, "1500m": 2, "1u": 1, "1Ki": 1024,
	} {
		if got, err := parseBytes(q); err != nil || got != want {
			t.Errorf("parseBytes(%q) = %d, %v; want %d", q, got, err, want)
		}
	}
	for _, q := range []string{"banana", "-1Gi", "1Xi", "Gi", "1e30"} {
		if got, err := parseBytes(q); err == nil {
			t.Errorf("parseBytes(%q) = %d, want an error", q, got)
		}
	}
}

// A failed read of the pods fails the whole read, so the job stays queued
// instead of counting without them: a node can hold forgejo's runner of
// 50 GiB.
func TestNodeStorageFailsWhenThePodsCannotBeRead(t *testing.T) {
	pods := http.StatusForbidden
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"n1"},"status":{"allocatable":{"ephemeral-storage":"80Gi"},"conditions":[{"type":"Ready","status":"True"}]}}]}`)
		case "/api/v1/pods":
			if pods != http.StatusOK {
				http.Error(w, "forbidden", pods)
				return
			}
			fmt.Fprint(w, `{"metadata":{},"items":[{"metadata":{"namespace":"forgejo","name":"runner"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"ephemeral-storage":"50Gi"}}}]}}]}`)
		default:
			t.Errorf("unexpected call %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := SaDirForTest(dir)
	t.Cleanup(func() { SaDirForTest(old) })
	k := &InClusterKube{Host: srv.URL, HTTP: srv.Client()}
	if _, _, err := k.NodeStorage(context.Background()); !errors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v, want ErrForbidden from the pods list", err)
	}
	pods = http.StatusOK
	nodes, _, err := k.NodeStorage(context.Background())
	if err != nil || len(nodes) != 1 || nodes[0].Requested != 50*gi {
		t.Fatalf("nodes %v, err %v; want n1 with the runner's 50 GiB", nodes, err)
	}
}

func TestParseMilliReadsCPUQuantities(t *testing.T) {
	for q, want := range map[string]int64{"": 0, "1": 1000, "0.5": 500, "500m": 500, "1500m": 1500, "2": 2000, "0.0005": 1} {
		if got, err := parseMilli(q); err != nil || got != want {
			t.Errorf("parseMilli(%q) = %d, %v; want %d", q, got, err, want)
		}
	}
	for _, q := range []string{"-1", "x", "1Gi"} {
		if got, err := parseMilli(q); err == nil {
			t.Errorf("parseMilli(%q) = %d, want an error", q, got)
		}
	}
}
