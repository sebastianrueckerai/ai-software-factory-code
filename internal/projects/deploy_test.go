package projects_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

// deployRig is demo-app, registered, with deploy/ on main and on the branch
// deploy, which registration cut from it.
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

// A roll puts an environment on the run's digest with a copy of the base of
// its own; prod follows staging's digest only, and the shared base goes once
// neither reads it. The same ask again commits nothing. A revert brings back
// the state before the roll, once.
func TestAProjectsRunRollsAndRevertsItsEnvironments(t *testing.T) {
	r := newDeployRig(t)
	first := r.forge.Branch(registerRepo, "main")
	const base, one = "resources:\n  - deployment.yaml\n", "replicas: 1\n"
	staging, promote := r.login(41, "staging", first), r.login(42, "promote", first)

	r.wantAnswer(t, promote, form("prod", digestA), `{"outcome":"staging no longer runs `+digestA+`; the run that rolled it on promotes","superseded":false}`)
	r.wantAnswer(t, staging, form("staging", digestA), `{"outcome":"staging rolled to `+digestA+` on deploy","superseded":false}`)
	r.wantFiles(t, map[string]string{
		"deploy/base/kustomization.yaml": base, "deploy/base/deployment.yaml": one,
		"deploy/staging/kustomization.yaml": deployed("base", digestA), "deploy/staging/base/kustomization.yaml": base, "deploy/staging/base/deployment.yaml": one,
		"deploy/prod/kustomization.yaml": deployed("../base", digestZero),
	})
	rolled := r.forge.Branch(registerRepo, "deploy")
	r.wantAnswer(t, staging, form("staging", digestA), `{"outcome":"staging already runs `+digestA+`","superseded":false}`)
	if got := r.forge.Branch(registerRepo, "deploy"); got != rolled {
		t.Error("the same roll made a second commit")
	}
	r.wantAnswer(t, promote, form("prod", digestA)+"&note=15+minutes", `{"outcome":"prod rolled to `+digestA+` on deploy","superseded":false}`)
	both := map[string]string{
		"deploy/staging/kustomization.yaml": deployed("base", digestA), "deploy/staging/base/kustomization.yaml": base, "deploy/staging/base/deployment.yaml": one,
		"deploy/prod/kustomization.yaml": deployed("base", digestA), "deploy/prod/base/kustomization.yaml": base, "deploy/prod/base/deployment.yaml": one,
	}
	r.wantFiles(t, both)

	// main moves on with a new base: the first run rolls staging no more
	second := r.forge.Commit(registerRepo, "main", "scale", map[string]string{"deploy/base/deployment.yaml": "replicas: 2\n"})
	r.wantAnswer(t, staging, form("staging", digestB), `{"outcome":"main moved past `+first[:7]+`; its own run rolls staging","superseded":true}`)
	r.wantFiles(t, both)
	r.wantAnswer(t, r.login(51, "staging", second), form("staging", digestB), `{"outcome":"staging rolled to `+digestB+` on deploy","superseded":false}`)
	if got, _ := r.forge.File(registerRepo, "deploy", "deploy/staging/base/deployment.yaml"); got != "replicas: 2\n" {
		t.Errorf("staging's base = %q, want main's", got)
	}
	revert := r.login(52, "revert", second)
	r.wantAnswer(t, revert, form("prod", digestB)+"&revert=true", `{"outcome":"prod no longer runs `+digestB+`; nothing to revert","superseded":false}`)
	r.wantAnswer(t, revert, form("staging", digestB)+"&revert=true", `{"outcome":"staging returned from `+digestB+` on deploy","superseded":false}`)
	r.wantFiles(t, both)
	r.wantAnswer(t, r.login(53, "revert", first), form("staging", digestA)+"&revert=true", `{"outcome":"staging's newest commit already reverts a roll; nothing to revert","superseded":false}`)
}

// The first roll's revert brings the shared base back, which the state before
// it reads.
func TestTheRevertOfAFirstRollBringsTheSharedBaseBack(t *testing.T) {
	r := newDeployRig(t)
	main := r.forge.Branch(registerRepo, "main")
	before := map[string]string{}
	for _, path := range []string{"deploy/base/kustomization.yaml", "deploy/base/deployment.yaml", "deploy/staging/kustomization.yaml", "deploy/prod/kustomization.yaml"} {
		before[path], _ = r.forge.File(registerRepo, "main", path)
	}
	r.wantAnswer(t, r.login(41, "staging", main), form("staging", digestA), `{"outcome":"staging rolled to `+digestA+` on deploy","superseded":false}`)
	r.wantAnswer(t, r.login(42, "revert", main), form("staging", digestA)+"&revert=true", `{"outcome":"staging returned from `+digestA+` on deploy","superseded":false}`)
	r.wantFiles(t, before)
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
