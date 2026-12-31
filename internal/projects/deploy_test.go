package projects_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/projects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

const (
	digestZero = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	digestA    = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB    = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// deployed is an environment's kustomization that reads base and runs digest.
func deployed(base, digest string) string {
	return "kind: Kustomization\nresources: [" + base + "]\nimages:\n- name: git.example/demo-app/demo-app\n  digest: " + digest + "\n"
}

// deployRig is demo-app, registered, with deploy/ on main, and a branch deploy
// without an environment, as registration makes it.
type deployRig struct {
	*registerRig
	h http.Handler
}

func newDeployRig(t *testing.T) *deployRig {
	r := newRegisterRig(t, registerDemoFile(""))
	r.existing(map[string]string{
		"README.md":                         "demo\n",
		"deploy/base/kustomization.yaml":    "resources:\n  - deployment.yaml\n",
		"deploy/base/deployment.yaml":       "replicas: 1\n",
		"deploy/staging/kustomization.yaml": deployed("../base", digestZero),
		"deploy/prod/kustomization.yaml":    deployed("../base", digestZero),
	})
	r.register(t)
	mux := http.NewServeMux()
	route := r.reg.DeployRoute(r.kc)
	mux.Handle(route.Pattern, route.Handler)
	return &deployRig{r, mux}
}

// login makes the login of job for a run of commit and answers its token.
func (r *deployRig) login(id int64, job, commit string) string {
	data := factoryd.RunLogin{Project: "demo-app", Job: job, Commit: commit}.Secret(id)
	enc := map[string]string{}
	for k, v := range data {
		enc[k] = base64.StdEncoding.EncodeToString([]byte(v))
	}
	b, _ := json.Marshal(map[string]any{"data": enc})
	r.kube.Put(fmt.Sprintf("/api/v1/namespaces/factory-agents-ci-%d/secrets/run-logins", id), string(b))
	return data["factory-token"]
}

// ask posts form with token and answers the code and the body.
func (r *deployRig) ask(token, form string) (int, string) {
	req := httptest.NewRequest(http.MethodPost, "/projects/demo-app/deploy", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func (r *deployRig) wantAnswer(t *testing.T, token, form, want string) {
	t.Helper()
	if code, body := r.ask(token, form); code != 200 || body != want {
		t.Fatalf("%s: %d %s, want 200 %s\n%s", form, code, body, want, r.log)
	}
}

// wantFiles compares the files under deploy/ on the branch deploy.
func (r *deployRig) wantFiles(t *testing.T, want map[string]string) {
	t.Helper()
	for _, path := range []string{"deploy/base/kustomization.yaml", "deploy/base/deployment.yaml",
		"deploy/staging/kustomization.yaml", "deploy/staging/base/kustomization.yaml", "deploy/staging/base/deployment.yaml",
		"deploy/prod/kustomization.yaml", "deploy/prod/base/kustomization.yaml", "deploy/prod/base/deployment.yaml"} {
		got, _ := r.forge.File(registerRepo, "deploy", path)
		if got != want[path] {
			t.Errorf("%s on deploy = %q, want %q", path, got, want[path])
		}
	}
}

func form(env, digest string) string { return "env=" + env + "&digest=" + url.QueryEscape(digest) }

// answer is the endpoint's answer with outcome; flags are superseded and held.
func answer(outcome string, flags ...bool) string {
	flags = append(flags, false, false)
	return fmt.Sprintf(`{"outcome":%q,"superseded":%v,"held":%v}`, outcome, flags[0], flags[1])
}

// returned is the endpoint's answer to a revert of env from digest to before.
func returned(env, digest, before string) string {
	return fmt.Sprintf(`{"outcome":"%s returned from %s on deploy","superseded":false,"held":false,"returned":%q}`, env, digest, before)
}

const (
	baseFile = "resources:\n  - deployment.yaml\n"
	oneFile  = "replicas: 1\n"
)

// selfContained are the files of environment env on digest with a base of its
// own that holds deployment.
func selfContained(files map[string]string, env, digest, deployment string) map[string]string {
	dir := "deploy/" + env
	files[dir+"/kustomization.yaml"], files[dir+"/base/kustomization.yaml"], files[dir+"/base/deployment.yaml"] = deployed("base", digest), baseFile, deployment
	return files
}

// A roll puts an environment on the run's digest with a copy of the base of
// its own; prod follows staging's digest only. The same ask again gets the
// same answer and one commit. A revert brings back the state before the run's
// own roll, once, and never another run's.
func TestAProjectsRunRollsAndRevertsItsEnvironments(t *testing.T) {
	r := newDeployRig(t)
	first := r.forge.Branch(registerRepo, "main")
	staging, promote := r.login(41, "staging", first), r.login(42, "promote", first)
	commits := func(what string, want int, do func()) {
		t.Helper()
		before := len(r.forge.Calls("POST"))
		do()
		if got := len(r.forge.Calls("POST")) - before; got != want {
			t.Errorf("%s made %d commits, want %d", what, got, want)
		}
	}
	twice := func(token, form, want string) {
		t.Helper()
		commits(form, 1, func() { r.wantAnswer(t, token, form, want) })
		commits(form+" again", 0, func() { r.wantAnswer(t, token, form, want) })
	}
	wantRefused := func() {
		t.Helper()
		want := "asking again does not help: staging does not hold " + digestA + ", though main is still at " + first[:7] + ". factoryd took this run's roll of staging back. Run the job staging again. It rolls the image, and the job promote follows"
		if code, body := r.ask(promote, form("prod", digestA)); code != 409 || body != want {
			t.Errorf("a roll of prod to an image that staging does not hold: %d %s, want 409 %s", code, body, want)
		}
	}
	wantRefused()
	r.wantFiles(t, map[string]string{})
	twice(staging, form("staging", digestA), answer("staging runs "+digestA+" on deploy"))
	r.wantFiles(t, selfContained(map[string]string{}, "staging", digestA, oneFile))
	twice(promote, form("prod", digestA)+"&note=15+minutes", answer("prod runs "+digestA+" on deploy"))
	both := selfContained(selfContained(map[string]string{}, "staging", digestA, oneFile), "prod", digestA, oneFile)
	r.wantFiles(t, both)

	// main moves on with a new base: the first run rolls staging no more, and
	// an ask it repeats still gets its answer
	second := r.forge.Commit(registerRepo, "main", "scale", map[string]string{"deploy/base/deployment.yaml": "replicas: 2\n"})
	commits("an old run", 0, func() {
		r.wantAnswer(t, staging, form("staging", digestB), answer("main moved past "+first[:7]+"; its own run rolls staging", true))
		r.wantAnswer(t, staging, form("staging", digestA), answer("staging runs "+digestA+" on deploy"))
	})
	revert := r.login(52, "revert", second)
	commits("the revert of a roll that another run made", 0, func() {
		r.wantAnswer(t, revert, form("staging", digestA)+"&revert=true", answer("staging's newest roll is not this run's; nothing to revert"))
	})
	twice(r.login(51, "staging", second), form("staging", digestB), answer("staging runs "+digestB+" on deploy"))
	r.wantFiles(t, selfContained(selfContained(map[string]string{}, "staging", digestB, "replicas: 2\n"), "prod", digestA, oneFile))
	commits("the promote job of a run that a newer one overtook", 0, func() {
		r.wantAnswer(t, r.login(53, "promote", first), form("prod", digestZero), answer("main moved past "+first[:7]+"; its own run rolls prod", true))
	})
	twice(revert, form("staging", digestB)+"&revert=true", returned("staging", digestB, digestA))
	r.wantFiles(t, both)
}

// A roll of prod that its watch judged good is taken back no more, asked by
// whichever job of the run. The next run's roll can be, and brings the judged state
// back.
func TestAJudgedRollOfProdStays(t *testing.T) {
	r := newDeployRig(t)
	first := r.forge.Branch(registerRepo, "main")
	staging, promote, revert := r.login(41, "staging", first), r.login(42, "promote", first), r.login(43, "revert", first)
	judged := form("prod", digestA) + "&judged=true"
	head := func() string { return r.forge.Branch(registerRepo, "deploy") }
	r.wantAnswer(t, promote, judged, answer("prod's newest roll is not this run's; nothing to record"))
	r.wantAnswer(t, staging, form("staging", digestA), answer("staging runs "+digestA+" on deploy"))
	r.wantAnswer(t, promote, form("prod", digestA), answer("prod runs "+digestA+" on deploy"))
	r.wantAnswer(t, promote, judged, answer("prod keeps "+digestA+" on deploy"))
	kept := head()
	if got, _ := r.forge.File(registerRepo, "deploy", "deploy/prod/judged"); got != digestA+"\n" {
		t.Errorf("deploy/prod/judged = %q", got)
	}
	r.wantAnswer(t, promote, judged, answer("prod keeps "+digestA+" on deploy"))
	r.wantAnswer(t, promote, form("prod", digestA), answer("prod runs "+digestA+" on deploy"))
	r.wantAnswer(t, revert, form("prod", digestA)+"&revert=true",
		answer("prod keeps "+digestA+": the watch after this run's roll found no fault; nothing to revert"))
	if head() != kept {
		t.Error("an ask about a judged roll changed deploy")
	}

	second := r.forge.Commit(registerRepo, "main", "next", map[string]string{"README.md": "next\n"})
	r.wantAnswer(t, r.login(51, "staging", second), form("staging", digestB), answer("staging runs "+digestB+" on deploy"))
	r.wantAnswer(t, r.login(52, "promote", second), form("prod", digestB), answer("prod runs "+digestB+" on deploy"))
	if _, ok := r.forge.File(registerRepo, "deploy", "deploy/prod/judged"); ok {
		t.Error("the next roll kept the judgement of the one before")
	}
	r.wantAnswer(t, r.login(53, "revert", second), form("prod", digestB)+"&revert=true", returned("prod", digestB, digestA))
	if got, _ := r.forge.File(registerRepo, "deploy", "deploy/prod/judged"); got != digestA+"\n" {
		t.Errorf("deploy/prod/judged after the revert = %q", got)
	}
}

// A commit that builds the image that already runs rolls it all the same: its run
// has a roll of its own to judge, and its revert takes back only that.
func TestARollToTheImageThatAlreadyRunsIsARollOfItsOwn(t *testing.T) {
	r := newDeployRig(t)
	first := r.forge.Branch(registerRepo, "main")
	r.wantAnswer(t, r.login(41, "staging", first), form("staging", digestA), answer("staging runs "+digestA+" on deploy"))
	second := r.forge.Commit(registerRepo, "main", "docs", map[string]string{"README.md": "more\n"})
	before := r.forge.Branch(registerRepo, "deploy")
	r.wantAnswer(t, r.login(51, "staging", second), form("staging", digestA), answer("staging runs "+digestA+" on deploy"))
	if r.forge.Branch(registerRepo, "deploy") == before {
		t.Error("the second run's roll made no commit")
	}
	if got, _ := r.forge.File(registerRepo, "deploy", "deploy/staging/commit"); got != second+"\n" {
		t.Errorf("deploy/staging/commit = %q, want the second commit", got)
	}
	r.wantAnswer(t, r.login(52, "revert", second), form("staging", digestA)+"&revert=true", returned("staging", digestA, digestA))
	if got, _ := r.forge.File(registerRepo, "deploy", "deploy/staging/commit"); got != first+"\n" {
		t.Errorf("deploy/staging/commit after the revert = %q, want the first commit", got)
	}
}

// While a plan is open on main, a roll of prod is refused and recorded as held,
// whenever the plan opened. Staging rolls.
func TestARollOfProdIsHeldAtTheRoll(t *testing.T) {
	r := newDeployRig(t)
	main := r.forge.Branch(registerRepo, "main")
	r.wantAnswer(t, r.login(41, "staging", main), form("staging", digestA), answer("staging runs "+digestA+" on deploy"))
	asks := &heldRelease{}
	r.reg.Releases = asks
	r.wantAnswer(t, r.login(42, "promote", main), form("prod", digestA),
		answer("production is held: plan #12 is open on main; the factory runs the promote job again once the hold ends", false, true))
	r.wantFiles(t, selfContained(map[string]string{}, "staging", digestA, oneFile))
	if want := registerRepo + " " + main + " true"; asks.recorded != want {
		t.Errorf("recorded %q, want %q", asks.recorded, want)
	}
}

var heldGroups = []gateresults.Group{{Issue: 12}}

// heldRelease is a release that an open plan holds.
type heldRelease struct{ recorded string }

func (h *heldRelease) OpenGroups(context.Context) (map[string][]gateresults.Group, error) {
	return map[string][]gateresults.Group{registerRepo: heldGroups}, nil
}

func (h *heldRelease) Release(context.Context, string) (factoryd.Release, error) {
	return factoryd.Release{}, nil
}

func (h *heldRelease) RecordReleaseAsk(_ context.Context, repository, commit string, held bool, _ time.Time) error {
	h.recorded = fmt.Sprintf("%s %s %v", repository, commit, held)
	return nil
}

// A branch from before factoryd rolled holds main's deploy/: the first roll
// takes an environment off the shared base, which stays while the other reads
// it, and its revert brings the state before back.
func TestTheRevertOfAFirstRollOnAnOldBranch(t *testing.T) {
	r := newDeployRig(t)
	main := r.forge.Branch(registerRepo, "main")
	before := map[string]string{"deploy/base/kustomization.yaml": baseFile, "deploy/base/deployment.yaml": oneFile,
		"deploy/staging/kustomization.yaml": deployed("../base", digestZero), "deploy/prod/kustomization.yaml": deployed("../base", digestZero)}
	r.forge.Commit(registerRepo, "deploy", "as main", before)
	r.wantAnswer(t, r.login(41, "staging", main), form("staging", digestA), answer("staging runs "+digestA+" on deploy"))
	if _, ok := r.forge.File(registerRepo, "deploy", "deploy/base/deployment.yaml"); !ok {
		t.Error("the shared base went while prod reads it")
	}
	r.wantAnswer(t, r.login(42, "revert", main), form("staging", digestA)+"&revert=true", returned("staging", digestA, digestZero))
	r.wantFiles(t, before)
}

// A lost branch comes back at the next roll, protected before it exists and
// without an environment: prod's manifests with the digest of zeros never reach
// it. The first roll on it has nothing to return to.
func TestALostDeployBranchComesBackProtectedAndEmpty(t *testing.T) {
	r := newDeployRig(t)
	main := r.forge.Branch(registerRepo, "main")
	stored := r.forge.Repo(registerRepo)
	r.forge.Edit(func() { delete(stored.Protections, "deploy") })
	if err := r.reg.Forgejo.As(projectsUser, projectsToken).DeleteBranch(t.Context(), "demo-app", "demo-app", "deploy"); err != nil {
		t.Fatal(err)
	}
	before := len(r.forge.Calls())
	r.wantAnswer(t, r.login(41, "staging", main), form("staging", digestA), answer("staging runs "+digestA+" on deploy"))
	r.wantFiles(t, selfContained(map[string]string{}, "staging", digestA, oneFile))
	var writes []string
	for _, c := range r.forge.Calls()[before:] {
		writes = append(writes, strings.Join(strings.Fields(c)[:2], " "))
	}
	const repo = "/api/v1/repos/" + registerRepo
	if want := []string{"POST " + repo + "/branch_protections", "POST " + repo + "/contents", "PATCH " + repo + "/branch_protections/deploy", "POST " + repo + "/contents"}; !slices.Equal(writes, want) {
		t.Errorf("writes %v, want the protection before the branch: %v", writes, want)
	}
	if got := r.forge.Repo(registerRepo).Protections["deploy"]["protected_file_patterns"]; got != projects.ProtectedWorkflows {
		t.Errorf("protected files %v", got)
	}
	code, body := r.ask(r.login(42, "revert", main), form("staging", digestA)+"&revert=true")
	if code != 409 || !strings.Contains(body, "there is no earlier digest to return to") {
		t.Errorf("the revert of the first roll: %d %s, want 409", code, body)
	}
}

// A job asks only for what its place in the run needs, for the commit of its
// run, and only while it lives.
func TestADeployAskIsHeldToItsJob(t *testing.T) {
	r := newDeployRig(t)
	main := r.forge.Branch(registerRepo, "main")
	before := r.forge.Branch(registerRepo, "deploy")
	staging, promote, revert := r.login(41, "staging", main), r.login(42, "promote", main), r.login(43, "revert", main)
	for name, tc := range map[string]struct {
		token, form string
		code        int
	}{
		"no token":                      {"", form("staging", digestA), 401},
		"the token of a job that ended": {strings.Replace(staging, "41.", "44.", 1), form("staging", digestA), 401},
		"staging rolls prod":            {staging, form("prod", digestA), 403},
		"staging reverts":               {staging, form("staging", digestA) + "&revert=true", 403},
		"promote rolls staging":         {promote, form("staging", digestA), 403},
		"staging calls prod judged":     {staging, form("prod", digestA) + "&judged=true", 403},
		"revert calls prod judged":      {revert, form("prod", digestA) + "&judged=true", 403},
		"a revert that is a judgement":  {revert, form("prod", digestA) + "&judged=true&revert=true", 403},
		"revert rolls":                  {revert, form("staging", digestA), 403},
		"an environment it has not":     {revert, form("base", digestA) + "&revert=true", 403},
		"no digest":                     {staging, "env=staging&digest=latest", 400},
		"a digest with a second line":   {staging, form("staging", digestA+"\nresources: [x]"), 400},
	} {
		if code, body := r.ask(tc.token, tc.form); code != tc.code {
			t.Errorf("%s: %d %s, want %d", name, code, body, tc.code)
		}
	}
	if got := r.forge.Branch(registerRepo, "deploy"); got != before {
		t.Error("a refused ask changed deploy")
	}
}

// A kustomization that a roll cannot write is a human's to repair: 409, which
// the job does not ask again.
func TestARollThatMainsFilesDoNotAllowIsNotRetried(t *testing.T) {
	r := newDeployRig(t)
	main := r.forge.Commit(registerRepo, "main", "own", map[string]string{"deploy/staging/kustomization.yaml": "resources: [app.yaml]\n"})
	code, body := r.ask(r.login(41, "staging", main), form("staging", digestA))
	if code != 409 || !strings.Contains(body, "deploy/staging/kustomization.yaml of "+main[:7]+" lacks the line 'resources: [../base]'") {
		t.Errorf("%d %s, want 409 with the line that is missing", code, body)
	}
}
