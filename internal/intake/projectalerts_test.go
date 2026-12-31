package intake_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// projectalertsRig is GET /projects/{name}/alerts on a Postgres store and a
// fake Kubernetes API: the projects code, demo-app (demo-staging and
// demo-prod) and other (other-ns) in force, a live run of each with its token.
type projectalertsRig struct {
	t            *testing.T
	pg           *factoryd.PGStore
	api          *kubetest.Server
	h            http.Handler
	token, other string
}

// newProjectalertsRig is the rig with the store's roll recorder, or rolls
// when one is given.
func newProjectalertsRig(t *testing.T, rolls ...intake.ProjectRollRecorder) *projectalertsRig {
	t.Helper()
	ctx := context.Background()
	pg := factorydtest.Store(t, "intake")
	demo := seedProject(demoRepo)
	demo.Namespaces = []string{"demo-staging", "demo-prod"}
	other := seedProject("other/other")
	other.Namespaces = []string{"other-ns"}
	record(t, pg, treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: seedProject(codeRepo), "demo-app": demo, "other": other}))
	if _, err := pg.EnsureProjectRows(ctx, []string{"demo-app", "other"}); err != nil {
		t.Fatal(err)
	}
	api, kube := newKube(t)
	login := func(id int64, project string) string {
		data := factoryd.RunLogin{Project: project, Job: "staging", Commit: "abc1234"}.Secret(id)
		enc := map[string][]byte{}
		for k, v := range data {
			enc[k] = []byte(v)
		}
		b, _ := json.Marshal(map[string]any{"data": enc})
		api.Put(fmt.Sprintf("/api/v1/namespaces/factory-agents-ci-%d/secrets/run-logins", id), string(b))
		return data["factory-token"]
	}
	var rec intake.ProjectRollRecorder = pg
	if len(rolls) > 0 {
		rec = rolls[0]
	}
	mux := http.NewServeMux()
	mux.Handle("GET /projects/{name}/alerts", intake.ProjectAlertsHandler(pg, kube, pg, kube, rec))
	return &projectalertsRig{t: t, pg: pg, api: api, h: mux, token: login(41, "demo-app"), other: login(42, "other")}
}

// get asks path with the bearer token ("" sends none).
func (r *projectalertsRig) get(path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	return rec
}

// list asks path with the project's token and answers the alerts, failing
// the test unless the answer is 200 and a JSON array.
func (r *projectalertsRig) list(path string) []intake.ProjectAlert {
	r.t.Helper()
	rec := r.get(path, r.token)
	var got []intake.ProjectAlert
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || got == nil {
		r.t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
	}
	return got
}

// deploymentReads is how many times namespace's Deployments were listed.
func (r *projectalertsRig) deploymentReads(namespace string) int {
	n := 0
	for _, q := range r.api.Requests() {
		if q.Method == http.MethodGet && q.Path == "/apis/apps/v1/namespaces/"+namespace+"/deployments" {
			n++
		}
	}
	return n
}

// deploy stores Deployment d in namespace, its spec and status as d says.
func (r *projectalertsRig) deploy(namespace string, d kube.DeploymentState) {
	containers := []map[string]string{}
	for _, img := range d.Images {
		containers = append(containers, map[string]string{"image": img})
	}
	obj, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"generation": d.Generation},
		"spec":     map[string]any{"replicas": d.Replicas, "template": map[string]any{"spec": map[string]any{"containers": containers}}},
		"status": map[string]any{"observedGeneration": d.ObservedGeneration, "replicas": d.StatusReplicas,
			"updatedReplicas": d.UpdatedReplicas, "availableReplicas": d.AvailableReplicas},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.api.Put("/apis/apps/v1/namespaces/"+namespace+"/deployments/"+d.Name, string(obj))
}

// running stores Deployment linkshort in namespace, rolled out on the image
// of digest.
func (r *projectalertsRig) running(namespace, digest string) {
	r.deploy(namespace, kube.DeploymentState{Name: "linkshort", Generation: 1, ObservedGeneration: 1, Replicas: 1, StatusReplicas: 1,
		UpdatedReplicas: 1, AvailableReplicas: 1, Images: []string{"git.example/sf/linkshort@" + digest}})
}

// projectalertsDigest is a sha256 digest of the hex digit c repeated.
func projectalertsDigest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func TestOnlyTheProjectsReadTokenReadsOnlyItsNamespaces(t *testing.T) {
	r := newProjectalertsRig(t)
	wrong := r.token[:len(r.token)-1] + "A"
	if wrong == r.token {
		wrong = r.token[:len(r.token)-1] + "B"
	}
	for name, tc := range map[string]struct {
		path, token string
		code        int
	}{
		"no bearer":         {"/projects/demo-app/alerts?namespace=demo-staging", "", http.StatusUnauthorized},
		"wrong token":       {"/projects/demo-app/alerts?namespace=demo-staging", wrong, http.StatusUnauthorized},
		"another project's": {"/projects/demo-app/alerts?namespace=demo-staging", r.other, http.StatusUnauthorized},
		"unknown project":   {"/projects/nope/alerts?namespace=demo-staging", r.token, http.StatusUnauthorized},
		"hash as the token": {"/projects/demo-app/alerts?namespace=demo-staging", kernel.HashToken(r.token), http.StatusUnauthorized},
		"no token row":      {"/projects/code/alerts?namespace=factory", r.token, http.StatusUnauthorized},
		"foreign namespace": {"/projects/demo-app/alerts?namespace=other-ns", r.token, http.StatusForbidden},
		"factory namespace": {"/projects/demo-app/alerts?namespace=factory", r.token, http.StatusForbidden},
		"no namespace":      {"/projects/demo-app/alerts", r.token, http.StatusForbidden},
		"own namespace":     {"/projects/demo-app/alerts?namespace=demo-prod", r.token, http.StatusOK},
	} {
		rec := r.get(tc.path, tc.token)
		if rec.Code != tc.code {
			t.Errorf("%s: %d, want %d: %s", name, rec.Code, tc.code, rec.Body)
		}
		if tc.code == http.StatusUnauthorized && rec.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("%s: WWW-Authenticate %q, want Bearer", name, rec.Header().Get("WWW-Authenticate"))
		}
	}
	reads := 0
	for _, ns := range []string{"demo-staging", "demo-prod", "other-ns", "factory"} {
		reads += r.deploymentReads(ns)
	}
	if reads != 1 || r.deploymentReads("demo-prod") != 1 {
		t.Fatalf("the sources were read %d times; only the admitted request may read them", reads)
	}
}

// With a digest, a rollout's wait passes only when every Deployment of the
// namespace runs the digest on every image and has rolled out; an empty
// namespace has nothing to wait on and never passes.
func TestADigestPollPassesOnlyOnARolledOutDeploymentOfThatDigest(t *testing.T) {
	asked, old := projectalertsDigest("b"), projectalertsDigest("a")
	for name, tc := range map[string]struct {
		deploys []kube.DeploymentState
		want    string // the one rollout_not_ready's summary, "" for none
	}{
		"no deployment": {nil, "no deployment in demo-prod"},
		"the old digest runs": {[]kube.DeploymentState{{Name: "linkshort", Generation: 1, ObservedGeneration: 1, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
			Images: []string{"git.example/sf/linkshort@" + old}}},
			"deployment linkshort runs " + old + ", not " + asked},
		"an image by tag": {[]kube.DeploymentState{{Name: "linkshort", Generation: 1, ObservedGeneration: 1, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
			Images: []string{"git.example/sf/linkshort@" + asked, "git.example/sf/sidecar:1.2"}}},
			"deployment linkshort runs no digest, not " + asked},
		"no image": {[]kube.DeploymentState{{Name: "linkshort", Generation: 1, ObservedGeneration: 1, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}},
			"deployment linkshort runs no image, not " + asked},
		"the digest runs, not available": {[]kube.DeploymentState{{Name: "linkshort", Generation: 4, ObservedGeneration: 4, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 0,
			Images: []string{"git.example/sf/linkshort@" + asked}}},
			"deployment linkshort runs " + asked + " but is not rolled out: 0 of 1 updated replicas available"},
		"the digest runs, rolled out": {[]kube.DeploymentState{{Name: "linkshort", Generation: 1, ObservedGeneration: 1, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
			Images: []string{"git.example/sf/linkshort@" + asked, "git.example/sf/sidecar@" + asked}}},
			""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newProjectalertsRig(t)
			for _, d := range tc.deploys {
				r.deploy("demo-prod", d)
			}
			got := r.list("/projects/demo-app/alerts?namespace=demo-prod&digest=" + asked)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("alerts = %+v, want none", got)
				}
				return
			}
			want := intake.ProjectAlert{Name: "rollout_not_ready", Namespace: "demo-prod", Source: "factoryd", Summary: tc.want}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("alerts = %+v, want [%+v]", got, want)
			}
		})
	}
}

// A source that cannot be read answers an error, never [] (a promotion
// would pass), and the failure is not cached: the next poll reads again.
func TestASourceThatCannotBeReadNeverAnswersAnEmptyList(t *testing.T) {
	for name, tc := range map[string]struct {
		code        int
		break_, fix func(r *projectalertsRig)
	}{
		"the alerts rows": {http.StatusBadGateway,
			func(r *projectalertsRig) { r.exec(`ALTER TABLE alerts RENAME TO alerts_away`) },
			func(r *projectalertsRig) { r.exec(`ALTER TABLE alerts_away RENAME TO alerts`) }},
		"the Deployments": {http.StatusBadGateway,
			func(r *projectalertsRig) { r.api.Fail(kubetest.Status(http.StatusServiceUnavailable, "etcd down")) },
			func(*projectalertsRig) {}},
		"the project rows": {http.StatusInternalServerError,
			func(r *projectalertsRig) { r.exec(`ALTER TABLE projects RENAME TO projects_away`) },
			func(r *projectalertsRig) { r.exec(`ALTER TABLE projects_away RENAME TO projects`) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newProjectalertsRig(t)
			tc.break_(r)
			if rec := r.get("/projects/demo-app/alerts?namespace=demo-staging", r.token); rec.Code != tc.code || strings.Contains(rec.Body.String(), "[]") {
				t.Fatalf("the source down = %d %s, want %d", rec.Code, rec.Body, tc.code)
			}
			tc.fix(r)
			if got := r.list("/projects/demo-app/alerts?namespace=demo-staging"); len(got) != 0 {
				t.Fatalf("after the repair = %+v", got)
			}
		})
	}
}

// exec runs statement on the rig's database.
func (r *projectalertsRig) exec(statement string) {
	r.t.Helper()
	if _, err := r.pg.DB().ExecContext(context.Background(), statement); err != nil {
		r.t.Fatal(err)
	}
}
