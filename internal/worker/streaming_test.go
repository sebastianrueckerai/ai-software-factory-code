package worker

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// A model step's stream is the stall detector's sign of life, as opencode 1.19.6's server sends
// it: a reasoning part's deltas are thinking events, a text part's deltas a streaming event at most
// every 5 s, and a tool part going pending (its arguments begin, with no delta of theirs) a
// streaming event at once. Deltas of another session say nothing.
func TestAModelStepsStreamGoesOutAsThrottledSignsOfLife(t *testing.T) {
	m := &serveMapper{session: "ses1"}
	p := &opencodeParser{}
	var got []harness.Event
	t0 := time.UnixMilli(1_797_953_000_000)
	send := func(sec float64, data string) {
		if l := m.event([]byte(data), t0.Add(time.Duration(sec*float64(time.Second)))).line; l != nil {
			p.line(l, func(ev harness.Event) { got = append(got, ev) })
		}
	}
	part := func(id, typ, extra string) string {
		return fmt.Sprintf(`{"type":"message.part.updated","properties":{"part":{"id":%q,"sessionID":"ses1","type":%q%s}}}`, id, typ, extra)
	}
	delta := func(session, id, text string) string {
		return fmt.Sprintf(`{"type":"message.part.delta","properties":{"sessionID":%q,"partID":%q,"field":"text","delta":%q}}`, session, id, text)
	}
	send(0, part("r1", "reasoning", ""))
	send(0, delta("ses1", "r1", "think"))
	send(1, part("x1", "text", ""))
	send(1, delta("ses1", "x1", "a"))
	send(5.9, delta("ses1", "x1", "b"))
	send(6, delta("ses1", "x1", "c"))
	send(6.5, delta("ses2", "x1", "d"))
	send(7, part("t1", "tool", `,"state":{"status":"pending"}`))
	at := func(sec float64) time.Time {
		return time.UnixMilli(t0.Add(time.Duration(sec * float64(time.Second))).UnixMilli())
	}
	want := []harness.Event{
		{Time: at(0), Kind: harness.EventThinking, Detail: map[string]any{"text": "think"}},
		{Time: at(1), Kind: harness.EventStreaming, Detail: map[string]any{"arguments": false}},
		{Time: at(6), Kind: harness.EventStreaming, Detail: map[string]any{"arguments": false}},
		{Time: at(7), Kind: harness.EventStreaming, Detail: map[string]any{"arguments": true}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events =\n%v\nwant\n%v", got, want)
	}
}
