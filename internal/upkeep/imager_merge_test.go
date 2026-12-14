package upkeep_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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

// The bot merges only a pull request that changes the project file's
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
				alerts := r.Alerts()
				if len(alerts) != 1 {
					t.Fatalf("alerts %+v, want one", alerts)
				}
				a := alerts[0]
				reason, _ := a.Detail["reason"].(string)
				if a.Kind != factoryd.AlertImage || a.Source != "pin" || a.Fingerprint != "demo-app "+c.code || a.Detail["project"] != "demo-app" || a.Detail["pull_request"] != float64(1) {
					t.Fatalf("alert %+v", a)
				}
				switch c.code {
				case "check":
					if !strings.HasPrefix(reason, "the tree at the head of pull request #1 fails the factory's config check: processes/maintenance.yaml: ") {
						t.Fatalf("reason %q", reason)
					}
				case "merge":
					if !strings.HasPrefix(reason, "Forgejo refused the bot's merge of pull request #1: ") || !strings.Contains(reason, "User not allowed to merge PR") {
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

// A refusal that does not repeat, Forgejo's 405 while it checks the pull
// request again, then a 409, raises nothing: the pass after merges.
func TestImagerRetriesATransientRefusal(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
		r.Pass()
		r.Forge.FailTimes(imagerMergePattern, 1, http.StatusMethodNotAllowed, imagerNotAllowed)
		r.Pass()
		r.Forge.Unhandle(imagerMergePattern)
		r.Forge.FailTimes(imagerMergePattern, 1, http.StatusConflict, imagerConflict)
		r.Pass()
		if p := r.Pulls(); len(p) != 1 || p[0].Pull.Merged || len(r.Alerts()) != 0 {
			t.Fatalf("pull requests %+v, alerts %+v; want #1 open after two refusals, none", p, r.Alerts())
		}
		r.Pass()
		if p := r.Pulls(); len(p) != 1 || !p[0].Pull.Merged || len(r.Alerts()) != 0 {
			t.Fatalf("pull requests %+v, alerts %+v; want #1 merged, none", p, r.Alerts())
		}
	})
}

// Forgejo's 405 while main's required checks run on the pull request's
// head is a wait: no refusal counts and no alert rises, however many
// passes it lasts, and the pass after the checks merges.
func TestImagerWaitsForPendingChecks(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
		r.Pass()
		r.Forge.AddStatus(imagerInfra, r.Pulls()[0].Pull.HeadSHA, "ci", "pending")
		r.Forge.Fail(imagerMergePattern, http.StatusMethodNotAllowed, `{"message":"Not all required status checks successful"}`)
		for range 3 {
			r.Pass()
		}
		if p := r.Pulls(); len(p) != 1 || p[0].Pull.Merged || p[0].State != "open" || len(r.Alerts()) != 0 {
			t.Fatalf("pull requests %+v, alerts %+v; want #1 open, none", p, r.Alerts())
		}
		r.Forge.Unhandle(imagerMergePattern)
		r.Pass()
		if p := r.Pulls(); !p[0].Pull.Merged {
			t.Fatalf("pull requests %+v; want #1 merged", p)
		}
	})
}

// A finding that persists across the pull requests main's changes cut
// afresh raises one alert per project and code, whichever pull request
// carries it.
func TestImagerAlertsAPersistentFindingOnce(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		imagerBreakMaintenance(r)
		r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
		r.Pass()
		r.Pass()
		r.Edit(map[string]string{"factory/routines/weekly-bump.md": "a person's edit\n"})
		for range 3 {
			r.Pass()
		}
		pulls, alerts := r.Pulls(), r.Alerts()
		if len(pulls) != 2 || pulls[0].State != "closed" || pulls[1].State != "open" || len(alerts) != 1 || alerts[0].Fingerprint != "demo-app check" {
			t.Fatalf("pull requests %+v, alerts %+v; want #1 closed, #2 open, the one check alert", pulls, alerts)
		}
	})
}

// A pull request whose tree fails the check, or whose merge Forgejo refuses,
// on a branch cut before main's head is closed, and the next pass cuts it
// afresh from main, where it merges: once per change of main, never while
// main stays as it was.
func TestImagerRecutsAPullRequestMainMovedPast(t *testing.T) {
	t.Run("main fixed after a cut from a broken main", func(t *testing.T) {
		imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
			t := r.T
			good := imagerBreakMaintenance(r)
			cutFrom := r.Forge.Branch(imagerInfra, "main")
			r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
			r.Passes(3, 0)
			if p, a := r.Pulls(), r.Alerts(); len(p) != 1 || p[0].State != "open" || len(a) != 1 || a[0].Fingerprint != "demo-app check" {
				t.Fatalf("main still broken: pull requests %+v, alerts %+v; want #1 open, one check alert", p, a)
			}
			r.Edit(map[string]string{imagerMaintenance: good})
			fixed := r.Forge.Branch(imagerInfra, "main")
			r.Passes(4, 0)
			pulls := r.Pulls()
			if len(pulls) != 2 || pulls[0].State != "closed" || pulls[0].Pull.Merged || !pulls[1].Pull.Merged || pulls[1].Pull.MergedBy != "factory-agent" {
				t.Fatalf("pull requests %+v; want #1 closed unmerged, #2 merged by the bot", pulls)
			}
			want := append(append([]string{}, imagerPullWrites...),
				"PATCH sf/ai-software-factory-infra/pulls/1 basic factory-agent",
				"POST sf/ai-software-factory-infra/issues/1/comments basic factory-agent",
				"DELETE factory-agent/ai-software-factory-infra/branches/factory-pins%2Fdemo-app basic factory-agent",
				"POST factory-agent/ai-software-factory-infra/sync_fork basic factory-agent",
				imagerPushWrite, imagerOpenWrite,
				"POST sf/ai-software-factory-infra/pulls/2/merge basic factory-agent")
			if got := r.Writes(); !reflect.DeepEqual(got, want) {
				t.Fatalf("writes %q\nwant %q", got, want)
			}
			comments := r.Comments(1)
			prefix := fmt.Sprintf("Closed by the factory: its branch was cut from %s, main is at %s now, and the tree at the head of pull request #1 fails the factory's config check: processes/maintenance.yaml: ",
				cutFrom, fixed)
			if len(comments) != 1 || !strings.HasPrefix(comments[0], prefix) || !strings.HasSuffix(comments[0], "; the next pass cuts it afresh from main.") {
				t.Fatalf("comments %q, want one starting %q", comments, prefix)
			}
			if !strings.Contains(r.File(imagerInfra, "main", imagerDemoFile), "    key: "+imagerKeyDefault+"\n") || len(r.Alerts()) != 1 {
				t.Fatalf("main's project file:\n%s\nalerts %+v", r.File(imagerInfra, "main", imagerDemoFile), r.Alerts())
			}
		})
	})
	t.Run("a conflict after main moved", func(t *testing.T) {
		imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
			t := r.T
			r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
			r.Pass()
			r.Edit(map[string]string{"factory/routines/weekly-bump.md": "a person's edit\n"})
			r.Forge.FailTimes(imagerMergePattern, 1, http.StatusConflict, imagerConflict)
			r.Pass()
			r.Pass()
			r.Pass()
			pulls := r.Pulls()
			if len(pulls) != 2 || pulls[0].State != "closed" || pulls[0].Pull.Merged || !pulls[1].Pull.Merged || len(r.Alerts()) != 0 {
				t.Fatalf("pull requests %+v, alerts %+v; want #1 closed, #2 merged, none", pulls, r.Alerts())
			}
			if got := r.File(imagerInfra, "main", "factory/routines/weekly-bump.md"); got != "a person's edit\n" {
				t.Fatalf("the person's edit is gone: %q", got)
			}
		})
	})
}

// A pin pull request whose block main holds already, as the images file
// went back to what main pins, is closed with a comment saying so.
func TestImagerClosesAnOutdatedPullRequest(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
		r.Pass()
		r.RemoveImages()
		r.Pass()
		r.Pass()
		pulls := r.Pulls()
		if len(pulls) != 1 || pulls[0].State != "closed" || pulls[0].Pull.Merged {
			t.Fatalf("pull requests %+v; want #1 closed unmerged", pulls)
		}
		want := append(append([]string{}, imagerPullWrites...),
			"PATCH sf/ai-software-factory-infra/pulls/1 basic factory-agent",
			"POST sf/ai-software-factory-infra/issues/1/comments basic factory-agent")
		if got := r.Writes(); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(r.Comments(1), []string{"Closed by the factory: main's factory/projects/demo-app.yaml is already what it would make it."}) {
			t.Fatalf("writes %q, comments %q", got, r.Comments(1))
		}
	})
}

// A pull request from the pin branch into another base than main is no pin
// pull request: the pass opens its own into main and merges that one.
func TestImagerLeavesAPullRequestIntoAnotherBase(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		if err := r.Imager.Forgejo.EnsureFork(r.Ctx, kernel.Repo{Owner: "sf", Name: "ai-software-factory-infra"}); err != nil {
			t.Fatal(err)
		}
		r.Forge.Commit(imagerInfra, "release", "a release branch", map[string]string{"RELEASE": "1\n"})
		r.Forge.Commit(imagerFork, imagerPinBranch, "a person's", map[string]string{"NOTES": "a person's\n"})
		r.Forge.AddPull(imagerInfra, imagerFork, imagerPinBranch, "release", r.Forge.BotUser, "a person's")
		r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
		r.Pass()
		r.Pass()
		pulls := r.Pulls()
		if len(pulls) != 2 || pulls[0].State != "open" || pulls[0].Pull.Merged || pulls[1].Pull.Base != "main" || !pulls[1].Pull.Merged {
			t.Fatalf("pull requests %+v; want #1 untouched, #2 into main merged", pulls)
		}
	})
}

// Pins the loader has not read yet, but main already holds, open no pull
// request: the block of main's file is what the pass would write.
func TestImagerOpensNothingForPinsMainHolds(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerDemoImages}, func(r *imagerRig) {
		t := r.T
		r.Publish(imagerDefaultRepo, imagerKeyDefault, r.Key, 1000)
		r.Pass()
		r.Freeze()
		r.Pass()
		writes := len(r.Writes())
		if !strings.Contains(r.File(imagerInfra, "main", imagerDemoFile), "    key: "+imagerKeyDefault+"\n") {
			t.Fatalf("main's project file lacks the pin:\n%s", r.File(imagerInfra, "main", imagerDemoFile))
		}
		r.Pass()
		if got := r.Writes(); len(got) != writes || len(r.Pulls()) != 1 || len(r.Alerts()) != 0 {
			t.Fatalf("writes %q, pull requests %+v, alerts %+v; want the first pull request only", got, r.Pulls(), r.Alerts())
		}
	})
}

// imagerWithoutMerges are writes but the merge requests, which a failed
// merge leaves among them.
func imagerWithoutMerges(writes []string) []string {
	return slices.DeleteFunc(slices.Clone(writes), func(w string) bool { return strings.Contains(w, "/merge ") })
}
