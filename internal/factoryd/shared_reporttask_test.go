package factoryd

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Helpers session_report_test.go shared with the factoryd tests that
// remain: moved here unchanged when the report tests moved to the fresh
// suite.

func parentTask() Task {
	return Task{ID: "t-parent", Status: "queued", Objective: "the slug breaks on BAD000", Repository: "sf/r", SHA: "abc123",
		IssueNumber: 5, Author: "visitor", Source: "webhook", Track: policy.TrackDirect, RequiredCapabilities: []string{policy.ClassCoder}}
}

// awaitPod waits for the first pod, or fails with the activity's early end.
func awaitPod(t *testing.T, kube *fakeKube, done chan error) {
	t.Helper()
	for {
		kube.mu.Lock()
		n := len(kube.podOrder)
		kube.mu.Unlock()
		if n > 0 {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("the activity ended before its pod: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
}
