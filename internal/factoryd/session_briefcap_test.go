package factoryd

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// [brief-cap] The largest brief factoryd can push fits the worker's cap:
// every part at its bound, with proofs of all "<", which JSON escapes to
// six bytes. Behind unexported bounds (recordFileBytes, maxProofCode,
// cutHandover), so it stays an old test of the part.
func TestTheLargestBriefPushFitsTheWorkersCap(t *testing.T) {
	lt := func(n int) string { return strings.Repeat("<", n) }
	var todos [][2]string
	for range 64 {
		todos = append(todos, [2]string{"pending", lt(512)})
	}
	evs := []harness.Event{todoEv(todos...)}
	for i := range 40 {
		evs = append(evs, fileEv(fmt.Sprintf("/workspace/repo/%02d%s", i, lt(4096-len("/workspace/repo/00")))))
	}
	from := carryFrom{Session: "s-1", Commit: "a9e6942145eb01ee34e93103de03907aae7ebeea", Outcome: OutcomeNoPush, Trip: "repetition",
		Stop: lt(1 << 10), DeadEnd: true}
	c := workingState(carryRecord(t, evs...), from)
	if c == nil {
		t.Fatal("no state")
	}
	var files []harness.RecordFile
	for i := range 8 {
		files = append(files, harness.RecordFile{Name: fmt.Sprintf("card-%d.md", i), Text: lt(recordFileBytes)})
	}
	var proofs []harness.ProofFile
	for i := range (512 << 10) / maxProofCode {
		proofs = append(proofs, harness.ProofFile{Path: fmt.Sprintf("proofs/criterion_%02d/criterion_%02d_test.go", i, i), Content: lt(maxProofCode)})
	}
	b, err := json.Marshal(harness.BriefPush{Handover: cutHandover(lt(10000), 8000), Prior: &c.Prior, Files: files, Proofs: proofs})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) >= harness.MaxBriefPush {
		t.Fatalf("the largest brief push is %d bytes, the worker takes %d", len(b), harness.MaxBriefPush)
	}
}
