package upkeep_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// The pod runs in the project's own image with the whole history, reaches
// the forge alone, holds a read token of the bot that is revoked at its end,
// and returns the file changes of its result untouched.
func TestCodeReviewPodReadsTheHistoryInTheProjectImageWithForgeOnlyEgress(t *testing.T) {
	r := newScanRigWithRepo(t)
	r.Run(func(scanPod) (string, int32) {
		return scanTarLog(t, "", "code-review: result", "code-review: end", map[string]string{"./changes": "raw numstat", "./head": "abc123\n", "./numbers": "[]", "./measure.err": "x\ny\n", "./measure.exit": "0\n"}, nil), 0
	})
	got, err := r.Pod.CodeReview(t.Context(), upkeep.CodeReviewRun{Repo: scanRepo, URL: scanRepoURL, Image: scanWorkerImage, Since: "abc", Measured: "old"})
	if err != nil || string(got.Changes) != "raw numstat" || got.Head != "abc123" || !got.Ran || string(got.Numbers) != "[]" || got.Exit != 0 || got.ErrLines != "x\ny" {
		t.Fatalf("CodeReview = %+v, %v", got, err)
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
	for _, want := range []string{
		"git -C repo checkout -q --detach FETCH_HEAD",
		"grep -E '^# modes:.*[[:space:]]measure([[:space:]]|$)'",
		"timeout 600 env -i PATH=\"$PATH\" HOME=\"$HOME\" GOPROXY=\"${GOPROXY:-}\" GOSUMDB=\"${GOSUMDB:-}\" GOFLAGS=\"${GOFLAGS:-}\" bash check measure > ../out/numbers 2> ../measure.err",
		"tail -c 4096 measure.err > out/measure.err",
	} {
		if !strings.Contains(prog, want) {
			t.Errorf("program lacks %s", want)
		}
	}
	env, _ := json.Marshal(c["env"])
	if want := `[{"name":"HOME","value":"/home/worker"},{"name":"GOPROXY","value":"http://` + worker.AthensHost + `:3000"},{"name":"GOSUMDB","value":"sum.golang.org+033de0ae+Ac4zctda0e5eza+HJyk9SxEdh+s3Ux18htTTAD8OuAn8 http://` + worker.AthensHost + `:3000/sumdb/sum.golang.org"},{"name":"REPO_URL","value":"` + scanRepoURL + `"},{"name":"SINCE_COMMIT","value":"abc"},{"name":"MEASURED_COMMIT","value":"old"}]`; string(env) != want {
		t.Errorf("env %s, want %s", env, want)
	}
	limits, _ := json.Marshal(c["resources"].(map[string]any)["limits"])
	if string(limits) != `{"cpu":"2","memory":"2Gi"}` {
		t.Errorf("limits %s", limits)
	}
	if secs := p.spec["spec"].(map[string]any)["activeDeadlineSeconds"]; secs != float64(20*60) {
		t.Errorf("deadline %v seconds, want 1200", secs)
	}
	scanSameJSON(t, "the pod's policy", r.Egress(p), scanPolicy("code-review", scanForgeRule, scanAthenRule, scanDNSRule(`{"matchName":"`+scanForgeHost+`"},{"matchName":"`+scanAthens+`"}`)))
	if left := r.Forge.Tokens(r.Forge.BotUser); len(left) != 0 {
		t.Errorf("tokens left after the run: %+v", left)
	}
}

// The findings pod has the review pod's image, limits, deadline and egress
// under a name of its own, fetches one commit and runs the mode deep.
func TestCodeFindingsPodIsTheReviewPodOnOneCommitRunningDeep(t *testing.T) {
	r := newScanRigWithRepo(t)
	r.Run(func(scanPod) (string, int32) {
		return scanTarLog(t, "", "code-findings: result", "code-findings: end", map[string]string{"./findings.sarif": "{}", "./deep.err": "x\ny\n", "./deep.exit": "0\n"}, nil), 0
	})
	got, err := r.Pod.CodeFindings(t.Context(), upkeep.CodeReviewRun{Repo: scanRepo, URL: scanRepoURL, Image: scanWorkerImage})
	if err != nil || !got.Ran || string(got.Sarif) != "{}" || got.Exit != 0 || got.ErrLines != "x\ny" {
		t.Fatalf("CodeFindings = %+v, %v", got, err)
	}
	p := r.Pods()[0]
	c := p.container()
	if p.name != "code-findings" || c["image"] != scanWorkerImage {
		t.Errorf("pod %s on image %v", p.name, c["image"])
	}
	prog := c["command"].([]any)[2].(string)
	for _, want := range []string{"fetch -q --no-tags --depth 1", "grep -E '^# modes:.*[[:space:]]deep([[:space:]]|$)'", "timeout 900 env -i PATH=\"$PATH\" HOME=\"$HOME\" GOPROXY=\"${GOPROXY:-}\" GOSUMDB=\"${GOSUMDB:-}\" GOFLAGS=\"${GOFLAGS:-}\" bash check deep > ../out/findings.sarif 2> ../deep.err",
		"tail -c 4096 deep.err > out/deep.err"} {
		if !strings.Contains(prog, want) {
			t.Errorf("program lacks %s", want)
		}
	}
	limits, _ := json.Marshal(c["resources"].(map[string]any)["limits"])
	if string(limits) != `{"cpu":"2","memory":"2Gi"}` {
		t.Errorf("limits %s", limits)
	}
	if secs := p.spec["spec"].(map[string]any)["activeDeadlineSeconds"]; secs != float64(20*60) {
		t.Errorf("deadline %v seconds, want 1200", secs)
	}
	scanSameJSON(t, "the pod's policy", r.Egress(p), scanPolicy("code-findings", scanForgeRule, scanAthenRule, scanDNSRule(`{"matchName":"`+scanForgeHost+`"},{"matchName":"`+scanAthens+`"}`)))
	if left := r.Forge.Tokens(r.Forge.BotUser); len(left) != 0 {
		t.Errorf("tokens left after the run: %+v", left)
	}
	r.Run(func(scanPod) (string, int32) {
		return scanTarLog(t, "", "code-findings: result", "code-findings: end", map[string]string{}, nil), 0
	})
	if got, err := r.Pod.CodeFindings(t.Context(), upkeep.CodeReviewRun{Repo: scanRepo, URL: scanRepoURL, Image: scanWorkerImage}); err != nil || got.Ran {
		t.Errorf("a script with no mode: %+v, %v", got, err)
	}
}
