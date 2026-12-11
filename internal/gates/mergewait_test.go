package gates_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// TestAMergeRefusedWhileTheForgeChecksMergesOnceItReadsMergeable: the forge answers 405
// while its own check runs, the merge waits on its bound and merges once it reads the pull
// request mergeable, with no refusal on record.
func TestAMergeRefusedWhileTheForgeChecksMergesOnceItReadsMergeable(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1Green(r)
	g1Press(r, factoryd.MergeSpec{RiskClass: "normal", HeadSHA: r.head})
	r.fj.FailTimes("POST /api/v1/repos/"+repoFull+"/pulls/{n}/merge", 1, http.StatusMethodNotAllowed, `{"message":"Please try again later"}`)
	res, err := run[factoryd.MergeResult](t, r, factoryd.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil))
	if err != nil || !res.Merged {
		t.Fatalf("result = %+v, %v; want merged after the wait", res, err)
	}
	if pull := r.fj.Issue(repoFull, r.pr).Pull; !pull.Merged {
		t.Fatalf("pull merged=%t, want the merge of the retried press", pull.Merged)
	}
	for _, c := range r.comments() {
		if strings.Contains(c, "was refused") {
			t.Fatalf("comment %q: the wait refused no merge", c)
		}
	}
}
