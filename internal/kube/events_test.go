package kube_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

const events = "/api/v1/namespaces/factory-agents-upstream-1-aa/events/"

// event is an Event of the object kind/name, as the API server lists it.
func event(kind, name, fields string) string {
	return `{"kind":"Event","involvedObject":{"kind":"` + kind + `","name":"` + name + `"},` + fields + `}`
}

// NewestPodEvent reads the pod's events alone, by field selector, and takes
// the newest by whichever time an event carries: lastTimestamp, eventTime,
// firstTimestamp or a series' lastObservedTime; "" for a pod with none.
func TestTheNewestPodEventIsByWhicheverTimeItCarries(t *testing.T) {
	s := kubetest.New(t)
	s.Put(events+"p1.scheduled", event("Pod", "p1", `"reason":"Scheduled","message":"Successfully assigned to sf-1","lastTimestamp":"2026-11-12T10:00:00Z","eventTime":null`))
	s.Put(events+"p1.sandbox", event("Pod", "p1", `"reason":"FailedCreatePodSandBox","message":"gvisor: no runsc","lastTimestamp":null,"eventTime":"2026-11-12T10:05:00.123456Z"`))
	s.Put(events+"p1.pulling", event("Pod", "p1", `"reason":"Pulling","message":"Pulling image","lastTimestamp":"2026-11-12T10:01:00Z","series":{"count":4,"lastObservedTime":"2026-11-12T10:09:00.000000Z"}`))
	s.Put(events+"p2.sandbox", event("Pod", "p2", `"reason":"FailedCreatePodSandBox","message":"gvisor: no runsc","eventTime":"2026-11-12T10:05:00Z"`))
	s.Put(events+"p2.first", event("Pod", "p2", `"reason":"Created","message":"m","firstTimestamp":"2026-11-12T10:04:00Z"`))
	s.Put(events+"worker.killing", event("Pod", "worker", `"reason":"Killing","message":"another pod's","lastTimestamp":"2026-11-12T11:00:00Z"`))
	s.Put(events+"p3.claim", event("PersistentVolumeClaim", "p3", `"reason":"Claim","message":"another kind's","lastTimestamp":"2026-11-12T11:00:00Z"`))
	k := client(t, s)
	for pod, want := range map[string]string{
		"p1": "Pulling: Pulling image",
		"p2": "FailedCreatePodSandBox: gvisor: no runsc",
		"p3": "",
	} {
		got, err := k.NewestPodEvent(context.Background(), "factory-agents-upstream-1-aa", pod)
		if err != nil || got != want {
			t.Errorf("NewestPodEvent(%s) = %q, %v; want %q", pod, got, err, want)
		}
	}
	for _, r := range s.Requests() {
		if sel := r.Query.Get("fieldSelector"); !strings.HasPrefix(sel, "involvedObject.kind=Pod,involvedObject.name=p") {
			t.Errorf("fieldSelector = %q, want the pod's kind and name", sel)
		}
	}
	s.Fail(kubetest.Status(500, "down"))
	if _, err := k.NewestPodEvent(context.Background(), "factory-agents-upstream-1-aa", "p1"); err == nil {
		t.Error("a failed read answered an event")
	}
}

// PodEvents are oldest first with type, message whole and count, a
// series' count and last observation over the event's own.
func TestPodEventsAreOldestFirstWithTheirCounts(t *testing.T) {
	s := kubetest.New(t)
	long := strings.Repeat("x", 500)
	s.Put(events+"p.a", event("Pod", "p", `"reason":"Late","type":"Warning","message":"`+long+`","lastTimestamp":"2026-11-12T10:09:00Z","count":3`))
	s.Put(events+"p.b", event("Pod", "p", `"reason":"First","type":"Normal","message":"m","firstTimestamp":"2026-11-12T10:00:00Z"`))
	s.Put(events+"p.c", event("Pod", "p", `"reason":"Mid","type":"Normal","message":"m","eventTime":"2026-11-12T10:05:00Z","count":1,"series":{"count":4,"lastObservedTime":"2026-11-12T10:06:00Z"}`))
	s.Put(events+"p.d", event("Pod", "p", `"reason":"Series","type":"Normal","message":"s","lastTimestamp":"2026-11-12T10:07:00Z","count":2,"series":{}`))
	evs, err := client(t, s).PodEvents(context.Background(), "factory-agents-upstream-1-aa", "p")
	want := []kube.PodEvent{
		{Reason: "First", Type: "Normal", Message: "m", At: at("2026-11-12T10:00:00Z")},
		{Reason: "Mid", Type: "Normal", Message: "m", At: at("2026-11-12T10:06:00Z"), Count: 4},
		{Reason: "Series", Type: "Normal", Message: "s", At: at("2026-11-12T10:07:00Z"), Count: 2},
		{Reason: "Late", Type: "Warning", Message: long, At: at("2026-11-12T10:09:00Z"), Count: 3},
	}
	if err != nil || !reflect.DeepEqual(evs, want) {
		t.Fatalf("PodEvents = %+v, %v\nwant %+v", evs, err, want)
	}
}
