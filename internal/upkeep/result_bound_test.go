package upkeep_test

import (
	"errors"
	"strings"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
)

// boundSizes are the sizes in bytes of the first entry of a pod's result
// past the read limit of its tar, updateResultBytes (64 MiB), built as that
// entry and one of a byte. Each puts the cut elsewhere: where the second
// entry's header starts (64<<20-512), at the start of the first entry's
// padding (64<<20-511) and inside its content (64<<20). The first two read
// as the archive's end, so without the bound's error the second entry is
// lost without a word.
var boundSizes = []int{64<<20 - 512, 64<<20 - 511, 64 << 20}

// refusedForGood fails the test unless err is what a pod's result past the
// read limit ends its read with: an error for good that names the bound.
func refusedForGood(t *testing.T, size int, err error) {
	t.Helper()
	var app *temporal.ApplicationError
	forGood := err != nil && errors.As(err, &app) && app.NonRetryable()
	if err == nil || !forGood || !strings.Contains(err.Error(), "at most 64 MiB") {
		t.Errorf("a result whose first entry holds %d bytes: err = %v, for good %v; want one for good that names at most 64 MiB", size, err, forGood)
	}
}

// A result past the read limit ends each pod's read with an error for good
// that names the bound.
func TestUpdateBoundsTheResultItReads(t *testing.T) {
	for _, size := range boundSizes {
		r := newScanRigWithRepo(t)
		r.Run(func(scanPod) (string, int32) {
			return updateLog(t, map[string]string{"text": string(make([]byte, size)), "units": "x"}), 0
		})
		_, err := r.Pod.Update(t.Context(), updateRunOf(updateTemplate))
		refusedForGood(t, size, err)
	}
}

func TestScanBoundsTheResultItReads(t *testing.T) {
	for _, size := range boundSizes {
		r := newScanRigWithRepo(t)
		r.Run(func(scanPod) (string, int32) { return scanResultLog(t, string(make([]byte, size)), "x"), 0 })
		_, err := r.Pod.Scan(t.Context(), scanRunOf())
		refusedForGood(t, size, err)
	}
}

func TestCodeReviewBoundsTheResultItReads(t *testing.T) {
	for _, size := range boundSizes {
		r := newScanRigWithRepo(t)
		r.Run(func(scanPod) (string, int32) {
			return scanTarLog(t, "", "code-review: result", "code-review: end", map[string]string{"./changes": string(make([]byte, size)), "./head": "x"}, nil), 0
		})
		_, err := r.Pod.CodeReview(t.Context(), upkeep.CodeReviewRun{Repo: scanRepo, URL: scanRepoURL, Image: scanWorkerImage, Since: "abc", Measured: "old"})
		refusedForGood(t, size, err)
	}
}
