package factoryd

import (
	"context"
	"fmt"
	"sync"
)

// fakeEventRecorder is the events table of a Timeline in tests: it keeps
// every row and drops a question_answered duplicate the way the partial
// unique index on (task_id, detail->>'comment') does.
type fakeEventRecorder struct {
	mu   sync.Mutex
	rows []Event
}

func (f *fakeEventRecorder) Record(_ context.Context, e Event) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e.Kind == EventQuestionAnswered && e.Detail != nil && e.Detail["comment"] != nil {
		comment := e.Detail["comment"]
		for _, r := range f.rows {
			if r.TaskID == e.TaskID && r.Kind == EventQuestionAnswered && r.Detail != nil && r.Detail["comment"] == comment {
				return 0, nil
			}
		}
	}
	f.rows = append(f.rows, e)
	return int64(len(f.rows)), nil
}

// answerEvents is recorder's question_answered rows of task id, as
// "actor via comment".
func answerEvents(rec *fakeEventRecorder, id string) []string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var out []string
	for _, e := range rec.rows {
		if e.TaskID == id && e.Kind == EventQuestionAnswered {
			c, _ := e.Detail["comment"].(int64)
			out = append(out, fmt.Sprintf("%s %s %d", e.Actor, e.Via, c))
		}
	}
	return out
}
