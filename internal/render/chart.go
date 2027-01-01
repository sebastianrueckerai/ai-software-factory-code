package render

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"reflect"
	"slices"
	"strings"

	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/chart/loader/archive"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	"helm.sh/helm/v4/pkg/engine"
	"helm.sh/helm/v4/pkg/strvals"
	"sigs.k8s.io/yaml"
)

const (
	// unseen stands for a value from a Secret, and random for one that the
	// chart makes anew in every build.
	unseen = "(a value from a Secret)"
	random = "(a value that the chart makes at random)"
)

// release adds the objects that the chart of Helm release o builds.
func (b *builder) release(out *build, o object) error {
	spec, home := child(o.body, "spec"), text(o.body, "metadata", "namespace")
	files, err := b.chart(out, spec, home)
	if err != nil {
		return err
	}
	values, opaque, err := releaseValues(out, spec, home)
	if err != nil {
		return err
	}
	opts := common.ReleaseOptions{Name: text(spec, "releaseName"), Namespace: text(spec, "targetNamespace"), Revision: 1, IsInstall: true}
	if opts.Namespace == "" {
		opts.Namespace = home
	}
	if opts.Name == "" {
		opts.Name = text(o.body, "metadata", "name")
		if target := text(spec, "targetNamespace"); target != "" {
			opts.Name = target + "-" + opts.Name
		}
	}
	after, err := postRender(spec)
	if err != nil {
		return err
	}
	caps := out.capabilities()
	key, err := json.Marshal([]any{files, values, opts, after, caps.APIVersions})
	if err != nil {
		return err
	}
	sum := sha256.Sum256(key)
	id := hex.EncodeToString(sum[:])
	docs, built := b.releases[id]
	if !built {
		if docs, err = renderTwice(out.tree, files, values, opts, caps, after); err != nil {
			return err
		}
		b.releases[id] = docs
	}
	o.charted = true
	out.objects[fluxHelm+" "+o.id] = o
	return out.add(docs, object{from: o.id, opaque: opaque})
}

// chart is the files of the chart that a release's spec names.
func (b *builder) chart(out *build, spec map[string]any, home string) ([]*archive.BufferedFile, error) {
	source := func(ref map[string]any) (object, error) {
		ns := text(ref, "namespace")
		if ns == "" {
			ns = home
		}
		o, ok := out.find(fluxSource, text(ref, "kind"), ns, text(ref, "name"))
		if !ok {
			return o, fmt.Errorf("no file builds the chart's source %s/%s/%s", ns, text(ref, "kind"), text(ref, "name"))
		}
		return o, nil
	}
	var packed []byte
	if ref := child(spec, "chartRef"); ref != nil {
		src, err := source(ref)
		if err != nil {
			return nil, err
		}
		at := child(src.body, "spec", "ref")
		version := text(at, "digest")
		if version == "" {
			version = text(at, "tag")
		}
		if src.kind() != "OCIRepository" || version == "" {
			return nil, fmt.Errorf("the chart's source %s is no OCIRepository with a digest or a tag", src.id)
		}
		if packed, err = b.store.ociChart(text(src.body, "spec", "url"), version); err != nil {
			return nil, err
		}
		return archive.LoadArchiveFiles(bytes.NewReader(packed))
	}
	of := child(spec, "chart", "spec")
	if of["valuesFiles"] != nil {
		return nil, unbuilt("spec.chart.spec.valuesFiles")
	}
	src, err := source(child(of, "sourceRef"))
	if err != nil {
		return nil, err
	}
	switch src.kind() {
	case "HelmRepository":
		if packed, err = b.store.helmChart(text(src.body, "spec", "url"), text(of, "chart"), text(of, "version")); err != nil {
			return nil, err
		}
		return archive.LoadArchiveFiles(bytes.NewReader(packed))
	case "GitRepository":
		own, err := b.ownSource(out, child(of, "sourceRef"), home)
		if err != nil {
			return nil, err
		}
		dir := strings.TrimPrefix(path.Clean("/"+text(of, "chart")), "/")
		if own {
			return out.tree.chartFiles(dir)
		}
	}
	return nil, fmt.Errorf("the chart's source %s is not one that this check builds from", src.id)
}

// chartFiles are the files of the chart at dir of the tree. Only those that a
// build can show in the objects count as read: a changed schema of the values,
// which this build skips, can stop the release.
func (t *tree) chartFiles(dir string) ([]*archive.BufferedFile, error) {
	var out []*archive.BufferedFile
	for _, name := range slices.Sorted(maps.Keys(t.files)) {
		if rel, ok := strings.CutPrefix(name, dir+"/"); ok {
			top, _, _ := strings.Cut(rel, "/")
			if path.Base(rel) != "values.schema.json" && slices.Contains([]string{"Chart.yaml", "values.yaml", "templates", "crds", "charts"}, top) {
				t.read[name] = true
			}
			out = append(out, &archive.BufferedFile{Name: rel, Data: t.files[name]})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the repository has no chart at %s", dir)
	}
	return out, nil
}

// releaseValues are the values that Flux hands the chart: each of valuesFrom in
// its order, and values over them. A value from a Secret is a stand-in, and a
// Secret of whole values makes the release's objects opaque.
func releaseValues(out *build, spec map[string]any, home string) (map[string]any, bool, error) {
	values, opaque := map[string]any{}, false
	from, _ := spec["valuesFrom"].([]any)
	for _, e := range from {
		ref, _ := e.(map[string]any)
		target, key := text(ref, "targetPath"), text(ref, "valuesKey")
		if key == "" {
			key = "values.yaml"
		}
		content := unseen
		switch text(ref, "kind") {
		case "Secret":
			if target == "" {
				opaque = true
				continue
			}
		case "ConfigMap":
			cm, ok := out.find("", "ConfigMap", home, text(ref, "name"))
			if ok {
				content, ok = child(cm.body, "data")[key].(string)
			}
			if !ok {
				if optional, _ := ref["optional"].(bool); optional {
					continue
				}
				return nil, false, fmt.Errorf("no file builds the values %s of ConfigMap %s/%s", key, home, text(ref, "name"))
			}
		default:
			return nil, false, fmt.Errorf("valuesFrom names the kind %q", text(ref, "kind"))
		}
		if target != "" {
			if err := strvals.ParseIntoString(target+"="+strings.ReplaceAll(content, ",", `\,`), values); err != nil {
				return nil, false, fmt.Errorf("valuesFrom %s: %w", target, err)
			}
			continue
		}
		v := map[string]any{}
		if err := yaml.Unmarshal([]byte(content), &v); err != nil {
			return nil, false, fmt.Errorf("the values %s of ConfigMap %s/%s: %w", key, home, text(ref, "name"), err)
		}
		values = loader.MergeMaps(values, v)
	}
	// with each number as Flux reads it
	inline := map[string]any{}
	j, err := json.Marshal(child(spec, "values"))
	if err == nil {
		err = json.Unmarshal(j, &inline)
	}
	return loader.MergeMaps(values, inline), opaque, err
}

// postRender is the kustomization that Flux runs over a chart's objects.
func postRender(spec map[string]any) (map[string]any, error) {
	out := map[string]any{"resources": []any{"objects.yaml"}}
	steps, _ := spec["postRenderers"].([]any)
	if len(steps) > 1 {
		return nil, errors.New("its field spec.postRenderers has more than one entry, and this check builds one: join them")
	}
	for _, s := range steps {
		step, _ := s.(map[string]any)
		for field, v := range child(step, "kustomize") {
			if field != "patches" && field != "images" {
				return nil, unbuilt("spec.postRenderers.kustomize." + field)
			}
			out[field] = v
		}
	}
	if spec["commonMetadata"] != nil {
		return nil, unbuilt("spec.commonMetadata")
	}
	return out, nil
}

// capabilities are what a chart may ask about the cluster: the versions that
// Kubernetes brings and those of the tree's own resource definitions.
func (b *build) capabilities() *common.Capabilities {
	caps := common.DefaultCapabilities.Copy()
	versions := slices.Clone(caps.APIVersions)
	for _, key := range slices.Sorted(maps.Keys(b.objects)) {
		o := b.objects[key]
		if o.kind() != "CustomResourceDefinition" || o.from != "" {
			continue
		}
		served, _ := child(o.body, "spec")["versions"].([]any)
		for _, v := range served {
			if v, ok := v.(map[string]any); ok && v["served"] == true {
				gv := text(o.body, "spec", "group") + "/" + text(v, "name")
				versions = append(versions, gv, gv+"/"+text(o.body, "spec", "names", "kind"))
			}
		}
	}
	caps.APIVersions = versions
	return caps
}

// renderTwice builds the chart twice, and sets random for each value that
// differs: a chart that makes a certificate would show a change at every build.
func renderTwice(t *tree, files []*archive.BufferedFile, values map[string]any, opts common.ReleaseOptions, caps *common.Capabilities, after map[string]any) ([]map[string]any, error) {
	one, err := renderChart(t, files, values, opts, caps, after)
	if err != nil {
		return nil, err
	}
	two, err := renderChart(t, files, values, opts, caps, after)
	if err != nil {
		return nil, err
	}
	if len(one) != len(two) {
		return nil, errors.New("the chart builds other objects each time")
	}
	for i := range one {
		one[i], _ = steady(one[i], two[i]).(map[string]any)
	}
	return one, nil
}

// steady is a with random for each value that differs from b.
func steady(a, b any) any {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			return random
		}
		for k, v := range x {
			x[k] = steady(v, y[k])
		}
		return x
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return random
		}
		for i, v := range x {
			x[i] = steady(v, y[i])
		}
		return x
	}
	if !reflect.DeepEqual(a, b) {
		return random
	}
	return a
}

func renderChart(t *tree, files []*archive.BufferedFile, values map[string]any, opts common.ReleaseOptions, caps *common.Capabilities, after map[string]any) ([]map[string]any, error) {
	c, err := loader.LoadFiles(files)
	if err != nil {
		return nil, err
	}
	// each build gets values of its own, since the chart's defaults go into them
	own := map[string]any{}
	j, err := json.Marshal(values)
	if err == nil {
		err = json.Unmarshal(j, &own)
	}
	if err != nil {
		return nil, err
	}
	manifest, err := chartManifest(c, own, opts, caps)
	if err != nil {
		return nil, err
	}
	dir, err := scratch(t, "chart", after, map[string][]byte{"objects.yaml": manifest})
	if err != nil {
		return nil, err
	}
	docs, err := kustomize(t, dir)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		if meta := child(d, "metadata"); meta != nil && meta["namespace"] == nil && !clusterScoped(d) {
			meta["namespace"] = opts.Namespace
		}
	}
	return docs, nil
}

// chartManifest is the text of all objects of chart c, its resource definitions
// and hooks among them.
func chartManifest(c *chart.Chart, values map[string]any, opts common.ReleaseOptions, caps *common.Capabilities) ([]byte, error) {
	if err := chartutil.ProcessDependencies(c, values); err != nil {
		return nil, err
	}
	// without the schema: Helm's check opens the files and asks the machines that
	// a $ref of the schema names
	all, err := util.ToRenderValuesWithSchemaValidation(c, values, opts, caps, true)
	if err != nil {
		return nil, err
	}
	rendered, err := engine.Render(c, all)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	for _, crd := range c.CRDObjects() {
		out.WriteString("\n---\n")
		out.Write(crd.File.Data)
	}
	for _, name := range slices.Sorted(maps.Keys(rendered)) {
		if base := path.Base(name); strings.HasPrefix(base, "_") || base == "NOTES.txt" || strings.TrimSpace(rendered[name]) == "" {
			continue
		}
		out.WriteString("\n---\n")
		out.WriteString(rendered[name])
	}
	return out.Bytes(), nil
}
