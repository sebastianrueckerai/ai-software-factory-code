package gates_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
)

func TestTheCriteriaGateFailsWhenItCannotStoreOrReadBackItsArtifacts(t *testing.T) {
	pp := storedCriterion(1, "reads_calm")
	pp.Artifact = "calm.txt"
	plan := gateRigCriteria(factoryd.PlanCriterion{ID: "reads_calm", Kind: factoryd.CriterionJudgement, Claim: "The sizes page reads calm", Inputs: "the sizes page", Prompt: "Calm?"})

	t.Run("the artifact store refuses the write", func(t *testing.T) {
		r := newGateRig(t, plan, pp)
		o := objectstest.New(t)
		o.Fail(objectstest.Status(http.StatusInternalServerError), objectstest.Status(http.StatusInternalServerError), objectstest.Status(http.StatusInternalServerError))
		r.objects = &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey}
		r.gateRigBuild()
		r.gateway.answer(`{"verdict":"met","reason":"calm"}`)
		r.g5commit(map[string]string{pp.Path: pp.Code})
		r.cluster.script(proofsRuns(proofLog(harness.ProofRun{ID: "reads_calm", Started: true, Artifacts: map[string][]byte{"calm.txt": []byte("sizes")}})))
		_, err := r.gate()
		if err == nil || !strings.Contains(err.Error(), "store the artifact of reads_calm") {
			t.Fatalf("err = %v, want the artifact write's", err)
		}
	})

	t.Run("the read of the rows after them fails", func(t *testing.T) {
		r := newGateRig(t, gateRigCriteria(factoryd.PlanCriterion{ID: "human_eye", Kind: factoryd.CriterionHuman, Claim: "c", Evidence: "e"}))
		exec(t, r.pg, `ALTER TABLE criteria_verdicts RENAME TO criteria_verdicts_away`)
		t.Cleanup(func() {
			_, _ = r.pg.DB().ExecContext(context.Background(), `ALTER TABLE criteria_verdicts_away RENAME TO criteria_verdicts`)
		})
		_, err := r.gate()
		if err == nil || !strings.Contains(err.Error(), "criteria_verdicts") {
			t.Fatalf("err = %v, want the rows read's", err)
		}
	})
}
