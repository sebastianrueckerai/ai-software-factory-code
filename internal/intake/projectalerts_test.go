package intake_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// projectalertsRig is GET /projects/{name}/alerts on a Postgres store and a
// fake Kubernetes API: the projects code, demo-app (demo-staging and
// demo-prod, its read token token) and other (other-ns, its read token
// other-token) in force.
type projectalertsRig struct {
	t     *testing.T
	pg    *factoryd.PGStore
	api   *kubetest.Server
	h     http.Handler
	token string
}

// newProjectalertsRig is the rig with the store's roll recorder, or rolls
// when one is given.
func newProjectalertsRig(t *testing.T, rolls ...factoryd.ProjectRollRecorder) *projectalertsRig {
	t.Helper()
	ctx := context.Background()
	pg := pgStore(t, "projectalerts")
	demo := seedProject(demoRepo)
	demo.Namespaces = []string{"demo-staging", "demo-prod"}
	other := seedProject("other/other")
	other.Namespaces = []string{"other-ns"}
	record(t, pg, treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: seedProject(codeRepo), "demo-app": demo, "other": other}))
	if _, err := pg.EnsureProjectRows(ctx, []string{"demo-app", "other"}); err != nil {
		t.Fatal(err)
	}
	token, hash := factoryd.NewReadToken()
	if err := pg.SetProjectTokens(ctx, "demo-app", factoryd.ProjectTokens{ReadTokenHash: hash}); err != nil {
		t.Fatal(err)
	}
	if err := pg.SetProjectTokens(ctx, "other", factoryd.ProjectTokens{ReadTokenHash: kernel.HashToken("other-token")}); err != nil {
		t.Fatal(err)
	}
	api, kube := newKube(t)
	var rec factoryd.ProjectRollRecorder = pg
	if len(rolls) > 0 {
		rec = rolls[0]
	}
	mux := http.NewServeMux()
	mux.Handle("GET /projects/{name}/alerts", factoryd.ProjectAlertsHandler(pg, pg, kube, rec))
	return &projectalertsRig{t: t, pg: pg, api: api, h: mux, token: token}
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
func (r *projectalertsRig) list(path string) []factoryd.ProjectAlert {
	r.t.Helper()
	rec := r.get(path, r.token)
	var got []factoryd.ProjectAlert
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

// insert writes the alerts rows a, in order.
func (r *projectalertsRig) insert(rows ...factoryd.Alert) {
	r.t.Helper()
	for _, a := range rows {
		if _, err := r.pg.InsertAlert(context.Background(), a); err != nil {
			r.t.Fatal(err)
		}
	}
}

// projectalertsRow is a SigNoz alerts row of name in namespace, firing
// since startsAt unless a later resolvedAt follows.
func projectalertsRow(name, fingerprint, namespace, startsAt, resolvedAt, summary string) factoryd.Alert {
	a := factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: name, TaskID: "t-" + fingerprint, Fingerprint: fingerprint,
		Detail: map[string]any{"namespace": namespace, "starts_at": startsAt, "summary": summary}}
	if resolvedAt != "" {
		a.Detail["resolved_at"] = resolvedAt
	}
	return a
}

// projectalertsDigest is a sha256 digest of the hex digit c repeated.
func projectalertsDigest(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func TestOnlyTheProjectsReadTokenReadsOnlyItsNamespaces(t *testing.T) {
	r := newProjectalertsRig(t)
	wrong := r.token[:63] + "0"
	if wrong == r.token {
		wrong = r.token[:63] + "1"
	}
	for name, tc := range map[string]struct {
		path, token string
		code        int
	}{
		"no bearer":         {"/projects/demo-app/alerts?namespace=demo-staging", "", http.StatusUnauthorized},
		"wrong token":       {"/projects/demo-app/alerts?namespace=demo-staging", wrong, http.StatusUnauthorized},
		"another project's": {"/projects/demo-app/alerts?namespace=demo-staging", "other-token", http.StatusUnauthorized},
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

func TestTheAnswerIsWhatFiresAndLagsInTheNamespaceCachedFor30s(t *testing.T) {
	r := newProjectalertsRig(t)
	rec := r.get("/projects/demo-app/alerts?namespace=demo-staging", r.token)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" ||
		rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("nothing firing = %d %q %v", rec.Code, rec.Body, rec.Header())
	}

	r.insert(
		projectalertsRow("demo 5xx rate", "fp1", "demo-prod", "2026-09-28T17:00:00Z", "", "5xx above 1%"),
		projectalertsRow("Kustomization not Ready", "flux/demo-prod/demo-app", "demo-prod", "2026-09-28T17:05:00Z", "",
			`Secret/demo-prod/db dry-run failed: secrets "db" not found`),
		// resolved after its start: no longer fires
		projectalertsRow("demo p95", "fp2", "demo-prod", "2026-09-28T17:00:00Z", "2026-09-28T17:30:00Z", "p95 above 300 ms"),
		// fired again since its last resolve
		projectalertsRow("demo restarts", "fp3", "demo-prod", "2026-09-28T18:00:00Z", "2026-09-28T17:30:00Z", "restarts"),
		// an older row of a fingerprint whose newest row resolved
		projectalertsRow("demo saturation", "fp4", "demo-prod", "2026-09-28T16:00:00Z", "", "old"),
		projectalertsRow("demo saturation", "fp4", "demo-prod", "2026-09-28T16:00:00Z", "2026-09-28T16:20:00Z", "old"),
		projectalertsRow("staging only", "fp5", "demo-staging", "2026-09-28T17:00:00Z", "", "x"),
		projectalertsRow("runner pods fail to start", "ci/demo-prod/runner", "demo-prod", "2026-09-28T18:30:00Z", "", "3 of 3 starts failed"),
		factoryd.Alert{Kind: factoryd.AlertInfoRequest, Source: "agent", TaskID: "t1", Fingerprint: "fp7",
			Detail: map[string]any{"namespace": "demo-prod", "starts_at": "2026-09-28T17:00:00Z"}},
	)
	r.deploy("demo-prod", kube.DeploymentState{Name: "demo-app", Generation: 4, ObservedGeneration: 4, Replicas: 1, StatusReplicas: 2, UpdatedReplicas: 1, AvailableReplicas: 1})
	r.deploy("demo-prod", kube.DeploymentState{Name: "ready", Generation: 1, ObservedGeneration: 1, Replicas: 1, StatusReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1})
	rec = r.get("/projects/demo-app/alerts?namespace=demo-prod", r.token)
	var got []factoryd.ProjectAlert
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("= %d %s", rec.Code, rec.Body)
	}
	want := []factoryd.ProjectAlert{
		{Name: "demo 5xx rate", Namespace: "demo-prod", Source: "signoz", Since: time.Date(2026, 9, 28, 17, 0, 0, 0, time.UTC), Summary: "5xx above 1%"},
		{Name: "Kustomization not Ready", Namespace: "demo-prod", Source: "flux", Since: time.Date(2026, 9, 28, 17, 5, 0, 0, time.UTC),
			Summary: `Secret/demo-prod/db dry-run failed: secrets "db" not found`},
		{Name: "demo restarts", Namespace: "demo-prod", Source: "signoz", Since: time.Date(2026, 9, 28, 18, 0, 0, 0, time.UTC), Summary: "restarts"},
		{Name: "runner pods fail to start", Namespace: "demo-prod", Source: "factoryd", Since: time.Date(2026, 9, 28, 18, 30, 0, 0, time.UTC), Summary: "3 of 3 starts failed"},
		{Name: "rollout_not_ready", Namespace: "demo-prod", Source: "factoryd", Summary: "deployment demo-app: 1 old replicas pending termination"},
	}
	if len(got) != len(want) {
		t.Fatalf("alerts = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("alert %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	// cached for 30 s: the fix does not show before, and staging's answer
	// was cached empty although staging now has an alert
	rows, err := r.pg.Alerts(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range rows {
		if err := r.pg.MergeAlertDetail(context.Background(), a.ID, map[string]any{"resolved_at": "2026-09-28T19:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	reads := r.deploymentReads("demo-prod") + r.deploymentReads("demo-staging")
	if again := r.get("/projects/demo-app/alerts?namespace=demo-prod", r.token); again.Body.String() != rec.Body.String() {
		t.Fatalf("second read within 30 s differs: %s", again.Body)
	}
	if staged := r.get("/projects/demo-app/alerts?namespace=demo-staging", r.token); strings.TrimSpace(staged.Body.String()) != "[]" {
		t.Fatalf("staging = %s", staged.Body)
	}
	if r.deploymentReads("demo-prod")+r.deploymentReads("demo-staging") != reads {
		t.Fatal("a cached answer read the sources again")
	}
}

// A noise row never holds a promotion, by its verdict: a roll window's own
// restart or an alert a human closed as noise, though either still fires;
// a firing row judged real does.
func TestANoiseVerdictHoldsNothing(t *testing.T) {
	r := newProjectalertsRig(t)
	window := projectalertsRow("5xx rate above 5 %", "fp-window", "demo-prod", "2026-09-28T17:00:00Z", "", "")
	window.Verdict, window.ResolvedBy, window.TaskID = factoryd.VerdictNoise, "factoryd", ""
	closed := projectalertsRow("demo p95", "fp-closed", "demo-prod", "2026-09-28T17:00:00Z", "", "p95 above 300 ms")
	closed.Verdict, closed.ResolvedBy = factoryd.VerdictNoise, "sebastian"
	merged := projectalertsRow("demo 5xx rate", "fp-merged", "demo-prod", "2026-09-28T17:00:00Z", "", "5xx above 1%")
	merged.Verdict, merged.ResolvedBy = factoryd.VerdictReal, "merge"
	r.insert(window, closed, merged)
	got := r.list("/projects/demo-app/alerts?namespace=demo-prod")
	want := factoryd.ProjectAlert{Name: "demo 5xx rate", Namespace: "demo-prod", Source: "signoz", Since: time.Date(2026, 9, 28, 17, 0, 0, 0, time.UTC), Summary: "5xx above 1%"}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("alerts = %+v, want [%+v]", got, want)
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
			want := factoryd.ProjectAlert{Name: "rollout_not_ready", Namespace: "demo-prod", Source: "factoryd", Summary: tc.want}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("alerts = %+v, want [%+v]", got, want)
			}
		})
	}
}

// Two digests for the same namespace do not share a cached answer, or a
// stale [] from a first, matching digest would hide a later mismatch.
func TestTwoDigestsDoNotShareACachedAnswer(t *testing.T) {
	r := newProjectalertsRig(t)
	digest := projectalertsDigest("d")
	r.running("demo-prod", digest)
	if got := r.list("/projects/demo-app/alerts?namespace=demo-prod&digest=" + digest); len(got) != 0 {
		t.Fatalf("running the asked digest = %+v", got)
	}
	got := r.list("/projects/demo-app/alerts?namespace=demo-prod&digest=" + projectalertsDigest("e"))
	if len(got) != 1 || got[0].Name != "rollout_not_ready" {
		t.Fatalf("a different digest reused the first digest's cached answer: %+v", got)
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
