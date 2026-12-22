package upkeep_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

var followBranchName = regexp.MustCompile(`^factory/follow-litellm-[0-9a-f]{10}$`)

func followClose(t *testing.T, r *followRig, n int64) {
	t.Helper()
	if err := r.f.ClosePullRequest(context.Background(), "sf", followProject, n); err != nil {
		t.Fatal(err)
	}
}

func TestARunMovesTheFirstBehindPartInItsOwnPullRequest(t *testing.T) {
	r := newFollowRig(t, followBehind())
	res := r.mustRun("cron")
	if res.Outcome != "reported" || res.Note != "part litellm (alone): ghcr.io/berriai/litellm: 1.102.4 to 1.108.17, pull request #1" {
		t.Fatalf("result = %+v", res)
	}
	branch := r.moveBranch("litellm")
	if !followBranchName.MatchString(branch) {
		t.Fatalf("branch = %s", branch)
	}
	if got, ok := r.fj.File(followFork, branch, followLitellm); !ok || got != followLitellmAt("1.108.17", "d") {
		t.Fatalf("file on %s = %q, %v", branch, got, ok)
	}
	pr, err := r.f.PullRequestState(context.Background(), "sf", followProject, 1)
	if err != nil {
		t.Fatal(err)
	}
	followWant(t, pr.Body, "part litellm, lane alone", "- ghcr.io/berriai/litellm: 1.102.4 to 1.108.17", "Release notes: https://example.org/litellm/releases", "merges it once its checks are green")
	want := factoryd.FollowMoveInput{Project: followProject, Routine: "follow", Run: 1, Part: "litellm", Lane: policy.LaneAlone, PR: 1, Head: pr.HeadSHA,
		Moves: []string{"ghcr.io/berriai/litellm: 1.102.4 to 1.108.17"}, Notes: "https://example.org/litellm/releases", After: "The migration does not go back."}
	if started := r.moves.Started(); len(started) != 1 || fmt.Sprint(started[0]) != fmt.Sprint(want) {
		t.Fatalf("started = %+v, want %+v", started, want)
	}
}

func TestAnAttemptPushedByAnotherHandIsNotAdopted(t *testing.T) {
	for name, tc := range map[string]struct {
		push map[string]string
		want string
	}{
		"another byte": {map[string]string{followLitellm: "pushed\n"}, "holds another k8s/platform/litellm/helmrelease.yaml than the program writes"},
		"another file": {map[string]string{"extra.sh": "rm\n"}, "changes [extra.sh k8s/platform/litellm/helmrelease.yaml], and the program writes [k8s/platform/litellm/helmrelease.yaml]"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFollowRig(t, followBehind())
			r.moves.fail(errors.New("temporal is away"))
			_, _ = r.run("cron")
			r.moves.fail(nil)
			r.fj.Commit(followFork, r.moveBranch("litellm"), "pushed", tc.push)
			_, err := r.run("cron")
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(r.moves.Started()) != 1 {
				t.Fatalf("err = %v, started %v; want a refusal with %q", err, r.moves.Started(), tc.want)
			}
		})
	}
}

// followFailed is a rig whose move of litellm, pull request #1, failed with
// its pull request closed: its failure card waits, and the old versions
// stand.
func followFailed(t *testing.T) (*followRig, kernel.Task) {
	t.Helper()
	r, in := followOpened(t, followBehind())
	followClose(t, r, 1)
	followMove(t, r, in)
	card, _, ok := r.failureCard()
	if !ok {
		t.Fatal("no failure card")
	}
	if left := r.partBranches("litellm"); len(left) != 0 {
		t.Fatalf("the closed move left its branches %v on the fork", left)
	}
	return r, card
}

func TestAPartWhoseCardWaitsIsSkippedAndTheNextPartMoves(t *testing.T) {
	t.Run("a failure card", func(t *testing.T) {
		r, card := followFailed(t)
		res := r.mustRun("cron")
		want := "part cache (human): docker.io/library/registry: 3@000000000000 to 3@888888888888, pull request #2; part litellm waits for the failure card " + cases.ShownName(card)
		if res.Outcome != "reported" || res.Note != want {
			t.Fatalf("result = %+v, want %q", res, want)
		}
	})
	t.Run("a card that asks for the merge", func(t *testing.T) {
		files := followBehind()
		files[followLitellm] = followLitellmAt("1.108.17", "d")
		r, cache := followOpened(t, files)
		r.moves.runs(cache)
		if err := r.runner.FollowAsk(context.Background(), cache); err != nil {
			t.Fatal(err)
		}
		if runs := r.wf.Runs(); len(runs) != 1 || runs[0].Trigger != upkeep.TriggerRunNow {
			t.Fatalf("runs after the ask = %+v, want the next run at once", runs)
		}
		r.fj.Commit(followRepo, "main", "litellm falls behind", map[string]string{followLitellm: followLitellmAt("1.102.4", "0")})
		res := r.mustRun("run-now")
		if want := "part litellm (alone): ghcr.io/berriai/litellm: 1.102.4 to 1.108.17, pull request #2; part cache waits for a human on pull request #1"; res.Outcome != "reported" || res.Note != want {
			t.Fatalf("result = %+v, want %q", res, want)
		}
		// the move of litellm is in flight: no run moves, and no human merges cache
		r.moves.runs(cache, r.moves.Started()[1])
		if res := r.mustRun("run-now"); res.Outcome != "held" || res.Note != "held: the move of part litellm runs, pull request #2" {
			t.Fatalf("result = %+v, want held by the move of litellm", res)
		}
		why, err := r.runner.FollowFlight(context.Background(), followRepo)
		if want := "the move of part litellm is in the cluster and not yet judged, pull request #2: merge this one once it ended, so each judgment has one cause"; err != nil || why != want {
			t.Fatalf("flight = %q, %v, want %q", why, err, want)
		}
	})
}

func TestTryAgainMovesTheCardsPartWhileAnotherMoveAsksForItsMerge(t *testing.T) {
	r, card := followFailed(t)
	r.mustRun("cron")
	r.moves.runs(r.moves.Started()[1])
	if err := r.runner.RetryFollow(context.Background(), card); err != nil {
		t.Fatal(err)
	}
	started := r.moves.Started()
	if len(started) != 3 || started[2].Part != "litellm" || started[2].PR != 3 {
		t.Fatalf("started = %+v, want litellm's second attempt as pull request #3", started)
	}
}

func TestAPartWaitsForThePartItNeedsAndNoOther(t *testing.T) {
	r := newFollowRig(t, followBehind(), func(parts []policy.Part) { parts[1].Needs = "litellm" })
	r.mustRun("cron")
	followClose(t, r, 1)
	res := r.mustRun("cron")
	if want := "2 parts behind, and none moves: part cache waits for part litellm, which is behind; the target of litellm has its attempt already, and a newer version of the lists makes a new target"; res.Outcome != "no change" || res.Note != want {
		t.Fatalf("result = %+v, want %q", res, want)
	}
	r.fj.Commit(followRepo, "main", "litellm moved by hand", map[string]string{followLitellm: followLitellmAt("1.108.17", "d")})
	res = r.mustRun("cron")
	if want := "part cache (human): docker.io/library/registry: 3@000000000000 to 3@888888888888, pull request #2"; res.Outcome != "reported" || res.Note != want {
		t.Fatalf("result = %+v, want %q", res, want)
	}
}
