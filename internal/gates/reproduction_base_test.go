package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestAnOrdinaryCardShowsTheBugAtItsStampedBase(t *testing.T) {
	r, c := g8podRig(t, nil)
	r.fj.Commit(repoFull, "main", "main moves on", map[string]string{"later.txt": "x\n"})
	c.script(g8reports(1, "FAIL: TestY"), g8reports(0, "ok"))
	res, err := run[factoryd.ReproResult](t, r, factoryd.ActivityGateReproduction, r.task, r.pr, r.head)
	if err != nil {
		t.Fatal(err)
	}
	if res.BaseExit != 1 || res.Exit != 0 || !res.Reproduced() || res.InTest {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(c.spec(0), `{"name":"CHECKOUT_SHA","value":"`+r.base+`"}`) {
		t.Fatalf("the base pod does not run at the task's stamp %s: %s", r.base, c.spec(0))
	}
}
