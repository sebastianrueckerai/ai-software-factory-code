package roll_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A Deploy now that lands between the ask's write and its filing closes the
// ask just filed: the pass reads the row again, and its ask time is gone.
// The ask waits for its face with no issue, so its close is the record.
func TestADeployNowBetweenTheAsksWriteAndItsFilingClosesTheAsk(t *testing.T) {
	r := newRkRig(t)
	r.demoPlan()
	r.pushRun(rkDemo, 21, rkCommit, "success", rkJobs(21)...)
	r.s.afterAsk = func() {
		r.s.afterAsk = nil
		if err := r.s.PGStore.SetDeployNow(context.Background(), rkDemo, rkCommit, rkAt(16, 0), kernel.Event{}); err != nil {
			t.Error(err)
		}
	}
	r.at(16, 0)
	r.pass()
	asks := r.asks(rkDemo)
	if len(asks) != 1 || len(r.f.Repo(rkDemo).Issues) != 0 {
		t.Fatalf("asks %d, issues %d; want the ask filed with no issue", len(asks), len(r.f.Repo(rkDemo).Issues))
	}
	want := factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0), HeldSince: rkAt(16, 0), DeployNow: rkCommit}
	if got := r.row(rkDemo); !rkSame(got, want) {
		t.Errorf("row %+v, want %+v", got, want)
	}
	card, _ := r.card(rkDemo)
	note := "Deploy now sent main at commit 9d9d9d9 to production while this ask was filed. Closing this issue."
	if got := r.factoryCloses(card.ID); len(got) != 1 || got[0] != note {
		t.Errorf("factory closes %q, want the one note %q", got, note)
	}
}
