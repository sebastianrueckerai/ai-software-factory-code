package main

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// nameMax is the longest plan name the namer accepts, in runes.
const nameMax = 24

// scriptLine is the line of a card the fake provider reads, whole.
var scriptLine = regexp.MustCompile(`^loadtest: call=(\d+)s 429=(\d+)$`)

func TestCards(t *testing.T) {
	cs := cards()
	var plans, refusedCards int
	titles := map[string]bool{}
	for i, c := range cs {
		if titles[c.title] {
			t.Fatalf("card %d: %q is filed twice", i+1, c.title)
		}
		titles[c.title] = true
		if n := utf8.RuneCountInString(c.title); n < 3 || n > nameMax {
			t.Fatalf("%q has %d runes, the namer takes 3 to %d", c.title, n, nameMax)
		}
		m := scriptLine.FindStringSubmatch(c.line)
		if m == nil || m[1] != strconv.Itoa(int(c.delay/time.Second)) {
			t.Fatalf("card %d: %q is no script line of the delay %s", i+1, c.line, c.delay)
		}
		if (m[2] == "0") != (c.refuse == 0) || !strings.HasSuffix(c.body, "\n\n"+c.line) {
			t.Fatalf("card %d: the body does not end in its script line %q", i+1, c.line)
		}
		switch {
		case c.label == "plan":
			plans++
			if !strings.HasPrefix(c.body, "```card\nsize: medium\n```\n\n") || !strings.Contains(c.body, "foundation card") || !strings.Contains(c.body, "feature card") || !strings.Contains(c.body, "integration card") {
				t.Fatalf("plan card %d does not ask for the three cards the way a writer's medium card does", i+1)
			}
		case c.label == "agent" && strings.Contains(c.body, "load.txt"):
		default:
			t.Fatalf("card %d: label %q", i+1, c.label)
		}
		if c.refuse != 0 {
			refusedCards++
		}
	}
	if len(cs) != 24 || plans != 12 || refusedCards != 3 {
		t.Fatalf("%d cards, %d plan cards, %d with a 429", len(cs), plans, refusedCards)
	}
	for i, want := range []string{"Load test plan 01", "Load test plan 12", "Load test card 13", "Load test card 24"} {
		if got := [...]string{cs[0].title, cs[11].title, cs[12].title, cs[23].title}[i]; got != want {
			t.Fatalf("card %q, want %q", got, want)
		}
	}
}

func TestPendingPods(t *testing.T) {
	now := time.Date(2026, 12, 4, 21, 0, 0, 0, time.UTC)
	var list podList
	err := json.Unmarshal([]byte(`{"items":[
		{"metadata":{"name":"worker-s-1","namespace":"agents","creationTimestamp":"2026-12-04T20:58:50Z"},"status":{"conditions":[{"type":"PodScheduled","status":"False"}]}},
		{"metadata":{"name":"worker-s-2","namespace":"agents","creationTimestamp":"2026-12-04T20:58:50Z"},"status":{"conditions":[{"type":"PodScheduled","status":"True"}]}},
		{"metadata":{"name":"ci-runner-7","namespace":"ci-42","creationTimestamp":"2026-12-04T20:59:40Z"}},
		{"metadata":{"name":"repro-9","namespace":"agents","creationTimestamp":"2026-12-04T20:59:55Z"},"status":{"conditions":[{"type":"Initialized","status":"True"}]}},
		{"metadata":{"name":"temporal-worker-1","namespace":"platform","creationTimestamp":"2026-12-04T20:00:00Z"}}
	]}`), &list)
	if err != nil {
		t.Fatal(err)
	}
	want := []pod{{"agents/worker-s-1", 70 * time.Second}, {"ci-42/ci-runner-7", 20 * time.Second}, {"agents/repro-9", 5 * time.Second}}
	if got := pendingPods(list, now); !reflect.DeepEqual(got, want) {
		t.Fatalf("pending %v, want %v", got, want)
	}
}

func TestScript(t *testing.T) {
	for _, tc := range []struct {
		kind          string
		delay         time.Duration
		source, track string
		sessions      int
		want          time.Duration
	}{
		{"plan", 20 * time.Second, "webhook", "plan", 4, 310 * time.Second},
		{"direct", 15 * time.Second, "webhook", "direct", 1, 60 * time.Second},
		{"child", 0, "plan", "direct", 1, 30 * time.Second},
		{"prover", 40 * time.Second, "prover", "direct", 1, 150 * time.Second},
	} {
		if kind := kindOf(tc.source, tc.track); kind != tc.kind {
			t.Fatalf("%s/%s is a %s card, want %s", tc.source, tc.track, kind, tc.kind)
		}
		if sessions, want := script(tc.kind, tc.delay); sessions != tc.sessions || want != tc.want {
			t.Fatalf("a %s card of %s: %d sessions of %s, want %d of %s", tc.kind, tc.delay, sessions, want, tc.sessions, tc.want)
		}
	}
}

// The task, case and death rows the gates read carry whole seconds, so a
// bound inside the run's first second drops every card filed in it: the
// run of 2026-12-07 lost 9 of its 24 cards that way. The run's bound is
// the whole second it started in, and every query takes it inclusively.
func TestTheRunsBoundTakesItsFirstSecond(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, "_at > '") || strings.Contains(line, " at > '") {
			t.Errorf("main.go:%d bounds a query after the run's own second: %s", i+1, strings.TrimSpace(line))
		}
	}
	if !strings.Contains(string(src), "time.Now().UTC().Truncate(time.Second)") {
		t.Error("main.go: the run's t0 is not the whole second it started in")
	}
}
