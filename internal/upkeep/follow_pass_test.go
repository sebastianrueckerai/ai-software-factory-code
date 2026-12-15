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
