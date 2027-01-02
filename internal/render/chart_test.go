package render_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
)

// chartArchive packs a chart whose Deployment takes its memory, its image and
// its mode from the values, and whose Secret holds a random value.
func chartArchive(t *testing.T, version string) []byte {
	t.Helper()
	files := map[string]string{
		"app/Chart.yaml":  "apiVersion: v2\nname: app\nversion: " + version + "\n",
		"app/values.yaml": "memory: 1Gi\nmode: fast\npassword: none\n",
		"app/templates/app.yaml": `apiVersion: apps/v1
kind: Deployment
metadata: {name: {{ .Release.Name }}, labels: {chart: "{{ .Chart.Version }}"}, annotations: {checksum/config: {{ toYaml .Values | sha256sum }}}}
spec:
  selector: {matchLabels: {app: app}}
  template:
    metadata: {labels: {app: app}}
    spec:
      containers:
        - name: app
          image: store.example/app:1
          env: [{name: MODE, value: {{ .Values.mode | quote }}}, {name: PASSWORD, value: {{ .Values.password | quote }}}]
          resources: {limits: {memory: {{ .Values.memory }}}}
---
apiVersion: v1
kind: Secret
metadata: {name: made}
data: {key: {{ randAlphaNum 20 | b64enc }}}
`,
	}
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	w := tar.NewWriter(gz)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := errors.Join(w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name]))}), func() error { _, err := w.Write([]byte(files[name])); return err }()); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// chartStore serves the chart at the versions 1.0.0 and 1.1.0 of a Helm
// repository, and the first one in an OCI repository too.
func chartStore(t *testing.T) (store *render.Store, oci string) {
	t.Helper()
	one, two := chartArchive(t, "1.0.0"), chartArchive(t, "1.1.0")
	manifest := fmt.Sprintf(`{"layers": [{"mediaType": "application/vnd.cncf.helm.chart.content.v1.tar+gzip", "digest": %q}]}`, digest(one))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" && r.Header.Get("Authorization") != "Bearer all" {
			t.Errorf("the store got the login %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/charts/app-1.0.0.tgz", "/v2/app/blobs/" + digest(one):
			_, _ = w.Write(one)
		case "/charts/app-1.1.0.tgz":
			_, _ = w.Write(two)
		case "/v2/token":
			_, _ = w.Write([]byte(`{"token": "all"}`))
		case "/v2/app/manifests/" + digest([]byte(manifest)):
			_, _ = w.Write([]byte(manifest))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return render.NewStore(storeHost, srv.URL), digest([]byte(manifest))
}

const releaseFile = "k8s/platform/app.yaml"

// released is files() with a Helm release of the chart.
func released() map[string]string {
	out := files()
	out["k8s/platform/kustomization.yaml"] = strings.Replace(out["k8s/platform/kustomization.yaml"], "web.yaml, ", "web.yaml, app.yaml, ", 1)
	out[releaseFile] = `apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmRepository
metadata: {name: charts, namespace: flux-system}
spec: {url: "https://store.example/charts"}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: app-values, namespace: platform}
data: {values.yaml: "mode: slow\n"}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: app, namespace: platform}
spec:
  interval: 10m
  chart: {spec: {chart: app, version: 1.0.0, sourceRef: {kind: HelmRepository, name: charts, namespace: flux-system}}}
  valuesFrom:
    - {kind: ConfigMap, name: app-values}
    - {kind: Secret, name: app, valuesKey: password, targetPath: password}
  postRenderers: [{kustomize: {patches: [{target: {kind: Deployment, name: app}, patch: '[{"op": "add", "path": "/spec/template/spec/priorityClassName", "value": "high"}]'}]}}]
  values: {memory: 2Gi}
`
	return out
}

func releasedWith(t *testing.T, old, now string) map[string]string {
	t.Helper()
	out := released()
	if strings.Count(out[releaseFile], old) != 1 {
		t.Fatalf("the release holds %q %d times", old, strings.Count(out[releaseFile], old))
	}
	out[releaseFile] = strings.Replace(out[releaseFile], old, now, 1)
	return out
}

// valuesSum is the chart's checksum/config: the hash of all its values as YAML,
// with more between the other keys.
func valuesSum(memory, more string) string {
	return strings.TrimPrefix(digest([]byte(more+"memory: "+memory+"\nmode: slow\npassword: (a value from a Secret)")), "sha256:")
}

// postRenderer is the release's one entry of postRenderers, as JSON.
const postRenderer = `{"kustomize":{"patches":[{"patch":"[{\"op\": \"add\", \"path\": \"/spec/template/spec/priorityClassName\", \"value\": \"%s\"}]","target":{"kind":"Deployment","name":"app"}}]}}`

func TestAChangeOfAReleaseShowsInItsObjects(t *testing.T) {
	const dep, rel = "platform/Deployment/app", "platform/HelmRelease/app"
	const app = spec + "containers/[app]/"
	for name, c := range map[string]struct {
		old, now string
		want     []facts.Fact
	}{
		"the memory is harmless":    {"values: {memory: 2Gi}", "values: {memory: 3Gi}", nil},
		"the interval":              {"interval: 10m", "interval: 20m", []facts.Fact{{Type: facts.ChangesDelivery, Object: rel, Field: "spec/interval", Before: "10m", After: "20m"}}},
		"a value beside the memory": {"values: {memory: 2Gi}", "values: {memory: 3Gi, hidden: 1}", []facts.Fact{{Type: facts.ChangesDelivery, Object: rel, Field: "spec/values/hidden", After: "1"}}},
		"a value over the file's":   {"values: {memory: 2Gi}", "values: {memory: 2Gi, mode: odd}", []facts.Fact{{Type: facts.ChangesSetting, Object: dep, Field: app + "env/[MODE]/value", Before: "slow", After: "odd"}, {Type: facts.ChangesDelivery, Object: rel, Field: "spec/values/mode", After: "odd"}}},
		"the file's value":          {"mode: slow", "mode: odd", []facts.Fact{{Type: facts.ChangesSetting, Object: dep, Field: app + "env/[MODE]/value", Before: "slow", After: "odd"}, {Type: facts.ChangesConfig, Object: "platform/ConfigMap/app-values", Field: "data/values.yaml/mode", Before: "slow", After: "odd"}}},
		"a patch after the chart": {`"value": "high"`, `"value": "low"`, []facts.Fact{{Type: facts.ChangesField, Object: dep, Field: spec + "priorityClassName", Before: "high", After: "low"},
			{Type: facts.ChangesDelivery, Object: rel, Field: "spec/postRenderers/[]", Before: fmt.Sprintf(postRenderer, "high")}, {Type: facts.ChangesDelivery, Object: rel, Field: "spec/postRenderers/[]", After: fmt.Sprintf(postRenderer, "low")}}},
		"a value that shows nowhere": {"values: {memory: 2Gi}", "values: {memory: 2Gi, hidden: 1}", []facts.Fact{{Type: facts.ChangesDelivery, Object: rel, Field: "spec/values/hidden", After: "1"},
			{Type: facts.ChangesLabel, Object: dep, Field: "metadata/annotations/checksum/config", Before: valuesSum("2Gi", ""), After: valuesSum("2Gi", "hidden: 1\n")}}},
		"another key of the Secret": {"valuesKey: password", "valuesKey: admin", []facts.Fact{{Type: facts.ChangesUnseen, Object: rel, Field: "spec/valuesFrom/[app]/valuesKey", Before: "password", After: "admin"}}},
		"another version": {"version: 1.0.0", "version: 1.1.0", []facts.Fact{
			{Type: facts.ChangesDelivery, Object: rel, Field: "spec/chart/spec/version", Before: "1.0.0", After: "1.1.0"},
			{Type: facts.ChangesLabel, Object: dep, Field: "metadata/labels/chart", Before: "1.0.0", After: "1.1.0"}}},
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := chartStore(t)
			got, err := sorted(t, released(), releasedWith(t, c.old, c.now), store)
			if err != nil {
				t.Fatal(err)
			}
			same(t, got, c.want)
		})
	}
}

// All that the chart of a base layer release builds belongs to the base layer.
func TestABaseLayerReleaseCoversItsObjects(t *testing.T) {
	store, _ := chartStore(t)
	based := func(files map[string]string) map[string]string {
		files[releaseFile] = strings.ReplaceAll(files[releaseFile], "namespace: platform", "namespace: base")
		return files
	}
	got, err := sorted(t, based(released()), based(releasedWith(t, "memory: 2Gi", "memory: 3Gi")), store)
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, []facts.Fact{{Type: facts.ChangesResources, Object: "base/Deployment/app", Base: true, Field: spec + "containers/[app]/resources/limits/memory", Before: "2Gi", After: "3Gi"},
		{Type: facts.ChangesLabel, Object: "base/Deployment/app", Base: true, Field: "metadata/annotations/checksum/config", Before: valuesSum("2Gi", ""), After: valuesSum("3Gi", "")}})
}

// The same chart from the OCI repository builds the same objects.
func TestAChartComesFromAnOCIRepositoryByItsDigest(t *testing.T) {
	store, oci := chartStore(t)
	after := releasedWith(t, "chart: {spec: {chart: app, version: 1.0.0, sourceRef: {kind: HelmRepository, name: charts, namespace: flux-system}}}", "chartRef: {kind: OCIRepository, name: app, namespace: flux-system}")
	after[releaseFile] += "---\napiVersion: source.toolkit.fluxcd.io/v1\nkind: OCIRepository\nmetadata: {name: app, namespace: flux-system}\nspec: {url: \"oci://store.example/app\", ref: {digest: \"" + oci + "\"}}\n"
	got, err := sorted(t, released(), after, store)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range got {
		if f.Object != "platform/HelmRelease/app" && f.Object != "flux-system/OCIRepository/app" {
			t.Errorf("the chart's objects differ: %s", f)
		}
	}
	if len(got) == 0 {
		t.Error("another source of the chart is no fact")
	}
}

func TestAChartThatDoesNotBuildIsAnError(t *testing.T) {
	for name, c := range map[string]struct{ old, now, want string }{
		"no such version":      {"version: 1.0.0", "version: 9.9.9", "the store has no /charts/app-9.9.9.tgz"},
		"another store":        {"https://store.example/charts", "https://evil.example/charts", "every chart comes from the factory's store"},
		"no such source":       {"name: charts, namespace: flux-system}}}", "name: gone, namespace: flux-system}}}", "no file builds the chart's source"},
		"values of no file":    {"{kind: ConfigMap, name: app-values}", "{kind: ConfigMap, name: gone}", "no file builds the values"},
		"a value that breaks":  {"values: {memory: 2Gi}", `values: {memory: "{["}`, "does not build"},
		"a field left unbuilt": {"  interval: 10m\n", "  interval: 10m\n  commonMetadata: {labels: {a: b}}\n", "spec.commonMetadata is not built"},
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := chartStore(t)
			got, err := sorted(t, released(), releasedWith(t, c.old, c.now), store)
			if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, render.ErrStore) {
				t.Fatalf("facts %v, error %v, want an error that says %q and no fault of the store", got, err, c.want)
			}
		})
	}
}

// The schema of a chart's values can name a file of this machine or another
// machine. The build opens neither, and a changed schema is a fact, since it can
// stop the release in the cluster.
func TestTheSchemaOfAChartReachesNothing(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	own := func(schema string) map[string]string {
		out := releasedWith(t, "chart: {spec: {chart: app, version: 1.0.0, sourceRef: {kind: HelmRepository, name: charts, namespace: flux-system}}}", "chart: {spec: {chart: ./k8s/platform/app, sourceRef: {kind: GitRepository, name: flux-system, namespace: flux-system}}}")
		out["k8s/platform/app/Chart.yaml"] = "apiVersion: v2\nname: app\nversion: 1.0.0\n"
		out["k8s/platform/app/templates/app.yaml"] = "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: app}\nspec: {template: {spec: {restartPolicy: Always}}}\n"
		out["k8s/platform/app/charts/sub/Chart.yaml"] = "apiVersion: v2\nname: sub\nversion: 1.0.0\n"
		if schema != "" {
			out["k8s/platform/app/values.schema.json"] = schema
			out["k8s/platform/app/charts/sub/values.schema.json"] = schema
		}
		return out
	}
	// a file that is no JSON: a build that opened it would end with an error
	secret := filepath.Join(write(t, map[string]string{"secret": "not JSON"}), "secret")
	for _, ref := range []string{srv.URL + "/schema.json", "file://" + secret} {
		schema := `{"$ref": "` + ref + `"}`
		got, err := sorted(t, own(""), own(schema), nil)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		size := fmt.Sprintf("%d bytes", len(schema))
		same(t, got, []facts.Fact{{Type: facts.ChangesFile, Object: "k8s/platform/app/values.schema.json", After: size},
			{Type: facts.ChangesFile, Object: "k8s/platform/app/charts/sub/values.schema.json", After: size}})
	}
	if n := asked.Load(); n > 0 {
		t.Errorf("the build asked the other machine %d times", n)
	}
}

// A chart whose bytes are not what its digest names is never built.
func TestAChartIsHeldToItsDigest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/token" {
			_, _ = w.Write([]byte(`{"token": "all"}`))
			return
		}
		_, _ = w.Write([]byte(`{"layers": []}`))
	}))
	defer srv.Close()
	files := releasedWith(t, "chart: {spec: {chart: app, version: 1.0.0, sourceRef: {kind: HelmRepository, name: charts, namespace: flux-system}}}", "chartRef: {kind: OCIRepository, name: app, namespace: flux-system}")
	files[releaseFile] += "---\napiVersion: source.toolkit.fluxcd.io/v1\nkind: OCIRepository\nmetadata: {name: app, namespace: flux-system}\nspec: {url: \"oci://store.example/app\", ref: {digest: \"" + digest([]byte("another")) + "\"}}\n"
	if _, err := sorted(t, files, files, render.NewStore(storeHost, srv.URL)); err == nil || !strings.Contains(err.Error(), "is not what its digest names") {
		t.Fatalf("error %v, want one on the digest", err)
	}
}

// No field of a release whose values lie in a Secret as a whole is harmless.
func TestAReleaseWithUnseenValuesHasNoHarmlessChange(t *testing.T) {
	store, _ := chartStore(t)
	hide := func(files map[string]string) map[string]string {
		files[releaseFile] = strings.Replace(files[releaseFile], ", valuesKey: password, targetPath: password}", "}", 1)
		return files
	}
	got, err := sorted(t, hide(released()), hide(releasedWith(t, "memory: 2Gi", "memory: 3Gi")), store)
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, []facts.Fact{{Type: facts.ChangesResources, Object: "platform/Deployment/app", Field: spec + "containers/[app]/resources/limits/memory", Before: "2Gi", After: "3Gi"}})
}

// A store that is away is no fault of the change.
func TestAStoreThatIsAwayIsAFaultOfItsOwn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer srv.Close()
	if _, err := sorted(t, released(), released(), render.NewStore(storeHost, srv.URL)); !errors.Is(err, render.ErrStore) {
		t.Fatalf("error %v, want ErrStore", err)
	}
}
