package upkeep_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

const (
	imagerMergePattern  = "POST /api/v1/repos/sf/ai-software-factory-infra/pulls/{n}/merge"
	imagerLinkshortFile = "factory/projects/linkshort.yaml"
	imagerNotAllowed    = `{"message":"User not allowed to merge PR"}`
	imagerConflict      = `{"message":"merge conflict"}`
)

// imagerBreakMaintenance breaks a process file of main the way a person's
// push might, which the loader refuses; it answers the file as it was.
func imagerBreakMaintenance(r *imagerRig) (good string) {
	good = r.File(imagerInfra, "main", imagerMaintenance)
	r.Edit(map[string]string{imagerMaintenance: good + "unknown_key: 1\n"})
	return good
}

// imagerPullWrites are the writes of a pin pull request's first cut: the
// fork, the fork's switch to private with Actions off, the branch and the
// pull request.
var imagerPullWrites = []string{imagerForkWrites, imagerForkPatch, imagerPushWrite, imagerOpenWrite}

// The factory merges only a pull request that changes the project file's
// images block and nothing else, at a head whose tree passes the config
// check. Anything else, or Forgejo's repeated refusal, leaves it open with
// one alert naming why, and nothing is cut again.
func TestImagerAutoMergeRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		// before runs before the pull request is cut, tamper after it is
		// open and before it is judged.
		before, tamper func(r *imagerRig)
		code           string
		reason         string
	}{
		{name: "a second file", code: "files",
			tamper: func(r *imagerRig) {
				r.Forge.Commit(imagerFork, imagerPinBranch, "tamper", map[string]string{imagerLinkshortFile: "# yaml-language-server: $schema=../schema/project.schema.json\n"})
			},
			reason: "pull request #1 changes factory/projects/demo-app.yaml, factory/projects/linkshort.yaml; an image pin changes factory/projects/demo-app.yaml only"},
		{name: "another field", code: "fields",
			tamper: func(r *imagerRig) {
				r.Forge.Commit(imagerFork, imagerPinBranch, "tamper", map[string]string{
					imagerDemoFile: strings.Replace(r.File(imagerFork, imagerPinBranch, imagerDemoFile), "process: maintenance", "process: other", 1)})
			},
			reason: "pull request #1 changes factory/projects/demo-app.yaml beyond its images block"},
		{name: "a failing tree", code: "check", before: func(r *imagerRig) { imagerBreakMaintenance(r) }},
		{name: "a refused merge", code: "merge", tamper: func(r *imagerRig) {
			r.Forge.Fail(imagerMergePattern, http.StatusMethodNotAllowed, imagerNotAllowed)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
				t := r.T
				if c.before != nil {
					c.before(r)
				}
				r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
				r.Pass()
				if c.tamper != nil {
					c.tamper(r)
				}
				r.Pass()
				if first := len(r.Alerts()); first != 1 && c.code != "merge" || first != 0 && c.code == "merge" {
					t.Fatalf("after the first judgement: alerts %+v; a refusal alerts only once it repeats", r.Alerts())
				}
				r.Pass()
				pulls := r.Pulls()
				if len(pulls) != 1 || pulls[0].State != "open" || pulls[0].Pull.Merged {
					t.Fatalf("pull requests %+v; want #1 open, unmerged", pulls)
				}
				if got := imagerWithoutMerges(r.Writes()); len(got) != len(imagerPullWrites) {
					t.Fatalf("writes %q, want the pull request's cut only", r.Writes())
				}
				raised := r.Alerts()
				if len(raised) != 1 {
					t.Fatalf("alerts %+v, want one", raised)
				}
				a := raised[0]
				reason, _ := a.Detail["reason"].(string)
				if a.Kind != alerts.AlertImage || a.Source != "pin" || a.Fingerprint != "demo-app "+c.code || a.Detail["project"] != "demo-app" || a.Detail["pull_request"] != float64(1) {
					t.Fatalf("alert %+v", a)
				}
				switch c.code {
				case "check":
					if !strings.HasPrefix(reason, "the tree at the head of pull request #1 fails the factory's config check: processes/maintenance.yaml: ") {
						t.Fatalf("reason %q", reason)
					}
				case "merge":
					if reviews := r.Pulls()[0].Pull.Reviews; len(reviews) != 1 {
						t.Fatalf("reviews %+v after two tries at one head, want one", reviews)
					}
					if !strings.HasPrefix(reason, "the merge of pull request #1 was refused: ") || !strings.Contains(reason, "User not allowed to merge PR") {
						t.Fatalf("reason %q", reason)
					}
				default:
					if reason != c.reason {
						t.Fatalf("reason %q, want %q", reason, c.reason)
					}
				}
			})
		})
	}
}

// imagerWithoutMerges are writes but the approval and the merge requests, which
// a failed merge leaves among them.
func imagerWithoutMerges(writes []string) []string {
	return slices.DeleteFunc(slices.Clone(writes), func(w string) bool { return strings.Contains(w, "/merge ") || w == imagerGateWrite })
}
