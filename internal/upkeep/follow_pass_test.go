package upkeep_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

func TestATargetThatHasItsAttemptInAnyStateIsSkipped(t *testing.T) {
	r := newFollowRig(t, followBehind())
	r.mustRun("cron")
	followClose(t, r, 1)
	res := r.mustRun("cron")
	if res.Outcome != "reported" || !strings.HasPrefix(res.Note, "part cache (human): docker.io/library/registry: 3@000000000000 to 3@888888888888, pull request #2") {
		t.Fatalf("result = %+v", res)
	}
	followClose(t, r, 2)
	before := r.branches()
	res = r.mustRun("cron")
	if res.Outcome != "no change" || res.Note != "2 parts behind, and each target has its attempt already: litellm, cache. A newer version of the lists makes a new target" {
		t.Fatalf("result = %+v", res)
	}
	if got := r.branches(); strings.Join(got, ",") != strings.Join(before, ",") || len(r.moves.Started()) != 2 {
		t.Fatalf("branches %v after %v, started %d: want nothing new", got, before, len(r.moves.Started()))
	}
}

func TestAnOpenAttemptWhoseWorkflowNeverStartedIsAdoptedNotOpenedAgain(t *testing.T) {
	r := newFollowRig(t, followBehind())
	r.moves.fail(errors.New("temporal is away"))
	if _, err := r.run("cron"); err == nil {
		t.Fatal("a run whose workflow did not start succeeded")
	}
	first := r.moves.Started()
	r.moves.fail(nil)
	res := r.mustRun("cron")
	started := r.moves.Started()
	if res.Outcome != "reported" || len(first) != 1 || len(started) != 2 || started[1].PR != first[0].PR || started[1].Head != first[0].Head {
		t.Fatalf("result %+v, started %+v, want the workflow for the same pull request %+v", res, started, first)
	}
	if got := r.moveBranch("litellm"); !followBranchName.MatchString(got) {
		t.Fatalf("branch = %s", got)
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

func TestATargetWhoseCopyTheStoreLacksOpensNoPullRequest(t *testing.T) {
	r := newFollowRig(t, followBehind())
	path := "/v2/upstream/ghcr.io/berriai/litellm/manifests/sha256:" + followZeros("d")
	r.lack(path)
	res := r.mustRun("cron")
	want := "part litellm: the store lacks ghcr.io/berriai/litellm@sha256:" + followZeros("d") + ", which ghcr.io/berriai/litellm moves to: the bump's copy did not run for it, so no pull request opens"
	if res.Outcome != "no change" || res.Note != want {
		t.Fatalf("result = %+v, want %q", res, want)
	}
	if len(r.branches()) != 0 || len(r.moves.Started()) != 0 {
		t.Fatalf("a run with a missing copy filed: %v %v", r.branches(), r.moves.Started())
	}
	if got := r.reads(); len(got) != 1 || got[0] != "HEAD "+path {
		t.Fatalf("store reads = %q", got)
	}
	r.restore(path)
	if res := r.mustRun("cron"); res.Outcome != "reported" {
		t.Fatalf("with the copy in the store: %+v", res)
	}
}

func TestARunHoldsWhileAMoveRuns(t *testing.T) {
	r := newFollowRig(t, followBehind())
	r.moves.hold(&factoryd.FollowMoveInput{Part: "litellm", PR: 40})
	res := r.mustRun("cron")
	if res.Outcome != "held" || res.Note != "held: the move of part litellm runs, pull request #40" {
		t.Fatalf("result = %+v", res)
	}
	if len(r.branches()) != 0 || len(r.moves.Started()) != 0 {
		t.Fatalf("a held run moved: %v %v", r.branches(), r.moves.Started())
	}
}
