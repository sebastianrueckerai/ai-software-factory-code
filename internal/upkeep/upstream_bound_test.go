package upkeep_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// upstreamKubeFailingDelete is the cluster with a namespace that will not go.
type upstreamKubeFailingDelete struct{ kube.Kube }

func (upstreamKubeFailingDelete) DeleteNamespace(context.Context, string) error {
	return context.DeadlineExceeded
}

// A run whose caller's deadline falls just before the run's own bound is told as
// the caller's: the error never says the pod overran.

// A pod the cluster never runs ends the run at the longest run plus the start
// grace, with the state the pod is in, and the token goes with it. The clock
// is the test's own: the run's bound passes when every goroutine waits.
func TestACopyWhosePodNeverEndsStopsAtTheLongestRunPlusTheStartGrace(t *testing.T) {
	r := newUpstreamRig(t)
	synctest.Test(t, func(t *testing.T) {
		kube := upstreamKube(t, r.kube)
		kube.HTTP.Transport.(*http.Transport).DisableKeepAlives = true
		r.pod.Kube = kube
		r.pod.Poll = time.Minute
		r.pod.Forgejo.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		_, err := r.pod.Copy(context.Background(), upstreamCopyFiles())
		if err == nil || !strings.Contains(err.Error(), "the copy pod did not end within 27m0s") {
			t.Fatalf("err = %v, want the bound of 25 minutes and 2 of start grace", err)
		}
		if live := r.tokenNames(factoryd.UpstreamUser); len(live) != 0 {
			t.Errorf("live tokens %v, want the run's token revoked", live)
		}
	})
}
