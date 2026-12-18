package upkeep_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
)

// The pod runs in the project's own image with the whole history, reaches
// the forge alone, holds a read token of the bot that is revoked at its end,
// and returns the file changes of its result untouched.
func TestCodeReviewPodReadsTheHistoryInTheProjectImageWithForgeOnlyEgress(t *testing.T) {
	r := newScanRigWithRepo(t)
	r.Run(func(scanPod) (string, int32) {
		return scanTarLog(t, "", "code-review: result", "code-review: end", map[string]string{"./changes": "raw numstat"}, nil), 0
	})
	got, err := r.Pod.CodeReview(t.Context(), upkeep.CodeReviewRun{Repo: scanRepo, URL: scanRepoURL, Image: scanWorkerImage, Since: "abc"})
	if err != nil || string(got) != "raw numstat" {
		t.Fatalf("CodeReview = %q, %v", got, err)
	}
	p := r.Pods()[0]
	c := p.container()
	if p.name != "code-review" || c["image"] != scanWorkerImage {
		t.Errorf("pod %s on image %v", p.name, c["image"])
	}
	prog := c["command"].([]any)[2].(string)
	if strings.Contains(prog, "--depth") || !strings.Contains(prog, "$SINCE_COMMIT..FETCH_HEAD") || !strings.Contains(prog, "log --first-parent -m -M -z --numstat --format='format:%x00commit %H %cI'") {
		t.Errorf("program %s", prog)
	}
	env, _ := json.Marshal(c["env"])
	if want := `[{"name":"HOME","value":"/home/worker"},{"name":"REPO_URL","value":"` + scanRepoURL + `"},{"name":"SINCE_COMMIT","value":"abc"}]`; string(env) != want {
		t.Errorf("env %s, want %s", env, want)
	}
	limits, _ := json.Marshal(c["resources"].(map[string]any)["limits"])
	if string(limits) != `{"cpu":"2","memory":"2Gi"}` {
		t.Errorf("limits %s", limits)
	}
	if secs := p.spec["spec"].(map[string]any)["activeDeadlineSeconds"]; secs != float64(20*60) {
		t.Errorf("deadline %v seconds, want 1200", secs)
	}
	scanSameJSON(t, "the pod's policy", r.Egress(p), scanPolicy("code-review", scanForgeRule, scanDNSRule(`{"matchName":"`+scanForgeHost+`"}`)))
	if left := r.Forge.Tokens(r.Forge.BotUser); len(left) != 0 {
		t.Errorf("tokens left after the run: %+v", left)
	}
}
