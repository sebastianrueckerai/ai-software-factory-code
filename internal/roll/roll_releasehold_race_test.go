package roll_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A pass whose ask write lost to a writer that landed after its read files
// no ask: a Deploy now's reset, on a hold's first ask (asked_at still none,
// the clock restarted) as on a later one, or another pass's ask.
func TestAPassWhoseAskWriteLostFilesNoAsk(t *testing.T) {
	ctx := context.Background()
	// rig holds demoRepo since 10:00, last asked at asked (zero: never, else
	// that ask's card closed at 10:30), and passes at 16:30 with race run
	// between the pass's read and its write.
	rig := func(t *testing.T, asked time.Time, race func(*rkRig)) *rkRig {
		r := newRkRig(t)
		r.demoPlan()
		if _, err := r.s.PutReleaseHold(ctx, rkDemo, rkAt(10, 0), asked, time.Time{}, time.Time{}); err != nil {
			t.Fatal(err)
		}
		if !asked.IsZero() {
			r.closedAsk("t-ask0", asked, rkAt(10, 30))
		}
		if race != nil {
			r.s.afterRead = func() { race(r) }
		}
		r.at(16, 30)
		r.pass()
		if n := len(r.f.Repo(rkDemo).Issues); n != 0 {
			t.Fatalf("%d issues, want none: an ask waits for its face", n)
		}
		return r
	}
	deployNow := func(r *rkRig) {
		if err := r.s.PGStore.SetDeployNow(ctx, rkDemo, rkCommit, rkAt(16, 30), kernel.Event{}); err != nil {
			t.Error(err)
		}
	}
	pressed := factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0), HeldSince: rkAt(16, 30), DeployNow: rkCommit}
	for name, asked := range map[string]time.Time{"the first ask": {}, "a later ask": rkAt(10, 20)} {
		t.Run(name, func(t *testing.T) {
			if r := rig(t, asked, nil); len(r.asks(rkDemo)) != 1 {
				t.Fatalf("asks %d with no writer between, want the ask", len(r.asks(rkDemo)))
			}
			r := rig(t, asked, deployNow)
			if asks := r.asks(rkDemo); len(asks) != 0 {
				t.Errorf("asks %+v, want none after a Deploy now landed mid-pass", asks)
			}
			if got := r.row(rkDemo); !rkSame(got, pressed) {
				t.Errorf("row %+v, want the Deploy now's %+v", got, pressed)
			}
		})
	}
	r := rig(t, rkAt(10, 20), func(r *rkRig) {
		if _, err := r.s.PGStore.PutReleaseHold(ctx, rkDemo, rkAt(10, 0), rkAt(16, 30), rkAt(10, 20), rkAt(10, 0)); err != nil {
			t.Error(err)
		}
	})
	if card, _, _ := r.s.ChainCard(ctx, rkDemo, factoryd.SourceProductionHeld); len(r.asks(rkDemo)) != 0 || card.ID != "t-ask0" {
		t.Errorf("asks %+v, newest ask %s; want no ask after another pass asked mid-pass", r.asks(rkDemo), card.ID)
	}
}

// An ask whose filing fails puts its ask time back, so the next pass asks.
func TestAnAskWhoseFilingFailsAsksAgain(t *testing.T) {
	r := newRkRig(t)
	r.demoPlan()
	r.s.createErr = errors.New("insert failed")
	r.at(16, 0)
	if err := r.k.Pass(context.Background()); err == nil || !strings.Contains(r.logs.String(), "release keeper: sf/demo-app: insert failed") {
		t.Fatalf("Pass = %v, log %q; want the failed filing returned and logged", err, r.logs.String())
	}
	if got := r.row(rkDemo).AskedAt; !got.IsZero() {
		t.Fatalf("AskedAt %v after the failed filing, want it put back", got)
	}
	r.at(16, 1)
	r.pass()
	if !r.hasCard(rkDemo) || !r.row(rkDemo).AskedAt.Equal(rkAt(16, 1)) {
		t.Errorf("ask card %v, AskedAt %v; want the ask at 16:01", r.hasCard(rkDemo), r.row(rkDemo).AskedAt)
	}
	if len(r.asks(rkDemo)) != 1 || len(r.f.Repo(rkDemo).Issues) != 0 {
		t.Errorf("asks %d, issues %d; want the one ask, waiting for its face with no issue", len(r.asks(rkDemo)), len(r.f.Repo(rkDemo).Issues))
	}
}

// A stop between the ask's write and its filing, which cancels the pass's
// context, still puts the ask's time back, so the next pass asks.
func TestAStopPutsTheAskTimeBack(t *testing.T) {
	r := newRkRig(t)
	r.demoPlan()
	ctx, cancel := context.WithCancel(context.Background())
	r.s.afterAsk = cancel
	r.at(16, 0)
	if err := r.k.Pass(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Pass = %v, want the filing cancelled", err)
	}
	if got := r.row(rkDemo).AskedAt; !got.IsZero() {
		t.Errorf("AskedAt %v after the stop, want it put back", got)
	}
	r.s.afterAsk = nil
	r.at(16, 1)
	r.pass()
	if n := len(r.asks(rkDemo)); n != 1 {
		t.Errorf("asks %d after the next pass, want the ask", n)
	}
}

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
