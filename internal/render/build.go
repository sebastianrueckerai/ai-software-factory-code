package render

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"sigs.k8s.io/kustomize/api/hasher"
	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/api/resmap"
	"sigs.k8s.io/kustomize/kyaml/resid"
	"sigs.k8s.io/yaml"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	fluxKustomize = "kustomize.toolkit.fluxcd.io"
	fluxHelm      = "helm.toolkit.fluxcd.io"
	fluxSource    = "source.toolkit.fluxcd.io"
)

// object is one object of the cluster as its files build it.
type object struct {
	// id is <namespace>/<kind>/<name>, group the API group beside it.
	id, group string
	// from is the id of the Helm release whose chart built the object, and part
	// the id of the Flux part that applies an object of a file.
	from, part string
	// opaque: Flux fills in values of the object after the build.
	opaque bool
	// charted: the object is a Helm release, and its chart's objects are built.
	charted bool
	body    map[string]any
}

func (o object) kind() string { return strings.Split(o.id, "/")[1] }

// build is what one tree comes to. Its objects are keyed by group and id.
type build struct {
	tree    *tree
	objects map[string]object
}

// builder builds trees with the charts of store, and with the charts of the tree
// alone when store is nil. releases holds the charts' objects of the trees before, by all
// that they are built from.
type builder struct {
	lists    policy.RiskObjects
	store    *Store
	releases map[string][]map[string]any
}

func newBuilder(lists policy.RiskObjects, store *Store) *builder {
	return &builder{lists: lists, store: store, releases: map[string][]map[string]any{}}
}

// build is the objects of the tree: those of the root directory, those of each
// Flux part that they name in this repository, and those of each chart.
func (b *builder) build(t *tree) (*build, error) {
	out := &build{tree: t, objects: map[string]object{}}
	parts := map[string]bool{}
	docs, err := kustomize(t, b.lists.Root)
	if err != nil {
		return nil, err
	}
	if err := out.add(docs, object{part: b.lists.Root}); err != nil {
		return nil, err
	}
	for {
		next, ok := out.first(fluxKustomize, "Kustomization", parts)
		if !ok {
			break
		}
		if err := b.part(out, next); err != nil {
			return nil, fmt.Errorf("the Flux part %s: %w", next.id, err)
		}
	}
	done := map[string]bool{}
	for {
		next, ok := out.first(fluxHelm, "HelmRelease", done)
		if !ok {
			break
		}
		if b.store == nil && text(next.body, "spec", "chart", "spec", "sourceRef", "kind") != "GitRepository" {
			continue
		}
		if err := b.release(out, next); err != nil {
			return nil, fmt.Errorf("the Helm release %s: %w", next.id, err)
		}
	}
	if next, ok := out.first(fluxKustomize, "Kustomization", parts); ok {
		return nil, fmt.Errorf("a chart builds the Flux part %s: write it under %s", next.id, b.lists.Root)
	}
	return out, nil
}

// first is the first object of group and kind that done does not hold yet.
func (b *build) first(group, kind string, done map[string]bool) (object, bool) {
	for _, key := range slices.Sorted(maps.Keys(b.objects)) {
		if o := b.objects[key]; !done[key] && o.group == group && o.kind() == kind {
			done[key] = true
			return o, true
		}
	}
	return object{}, false
}

func (b *build) find(group, kind, namespace, name string) (object, bool) {
	o, ok := b.objects[group+" "+namespace+"/"+kind+"/"+name]
	return o, ok
}

// add adds docs as objects that are like kin.
func (b *build) add(docs []map[string]any, kin object) error {
	for _, d := range docs {
		version, kind, namespace, name := text(d, "apiVersion"), text(d, "kind"), text(d, "metadata", "namespace"), text(d, "metadata", "name")
		if version == "" || kind == "" || name == "" {
			return fmt.Errorf("an object has no apiVersion, kind or name: %s", show(d))
		}
		group, _, grouped := strings.Cut(version, "/")
		if !grouped {
			group = ""
		}
		id := namespace + "/" + kind + "/" + name
		if _, twice := b.objects[group+" "+id]; twice {
			return fmt.Errorf("two parts build %s: keep one", id)
		}
		b.objects[group+" "+id] = object{id: id, group: group, from: kin.from, part: kin.part, opaque: kin.opaque, body: d}
	}
	return nil
}

// The fields of a Flux part's spec: those that decide when Flux applies it,
// those that the build takes over, and those whose values code cannot see.
var (
	partTimes  = []string{"dependsOn", "interval", "retryInterval", "timeout", "prune", "wait", "force", "suspend", "serviceAccountName", "healthChecks", "healthCheckExprs", "deletionPolicy", "sourceRef", "path"}
	partBuilds = map[string]string{"patches": "patches", "images": "images", "targetNamespace": "namespace", "namePrefix": "namePrefix", "nameSuffix": "nameSuffix"}
	partUnseen = []string{"postBuild"}
)

// part adds the objects of Flux part o, unless it applies another repository.
func (b *builder) part(out *build, o object) error {
	spec := child(o.body, "spec")
	own, err := b.ownSource(out, child(spec, "sourceRef"), text(o.body, "metadata", "namespace"))
	if err != nil || !own {
		return err
	}
	overlay := map[string]any{}
	opaque := false
	for field, v := range spec {
		switch {
		case slices.Contains(partTimes, field):
		case partBuilds[field] != "":
			overlay[partBuilds[field]] = v
		case slices.Contains(partUnseen, field):
			opaque = true
		default:
			return unbuilt("spec." + field)
		}
	}
	dir := strings.TrimPrefix(path.Clean("/"+text(spec, "path")), "/")
	if dir == b.lists.Root {
		if len(overlay) > 0 || opaque {
			return errors.New("the root part may change no object after the build")
		}
		return nil // its objects are the ones the build starts with
	}
	if len(overlay) > 0 {
		overlay["resources"] = []any{"../../" + dir}
		if dir, err = scratch(out.tree, "part", overlay, nil); err != nil {
			return err
		}
	}
	docs, err := kustomize(out.tree, dir)
	if err != nil {
		return err
	}
	return out.add(docs, object{part: o.id, opaque: opaque})
}

// unbuilt refuses a field whose effect the build leaves out.
func unbuilt(field string) error {
	return fmt.Errorf("its field %s is not built by this check: write the change without it, or call `escalate`", field)
}

// ownSource tells whether ref names the repository that the lists sort.
func (b *builder) ownSource(out *build, ref map[string]any, namespace string) (bool, error) {
	if ns := text(ref, "namespace"); ns != "" {
		namespace = ns
	}
	src, ok := out.find(fluxSource, text(ref, "kind"), namespace, text(ref, "name"))
	if !ok {
		return false, fmt.Errorf("no file builds its source %s/%s/%s", namespace, text(ref, "kind"), text(ref, "name"))
	}
	url := strings.TrimSuffix(text(src.body, "spec", "url"), ".git")
	return src.kind() == "GitRepository" && strings.HasSuffix(url, "/"+b.lists.Repository), nil
}

// scratch writes a kustomization with the files beside it into the tree, in a
// directory of its own two levels below the root, and names the directory.
func scratch(t *tree, name string, kustomization map[string]any, files map[string][]byte) (string, error) {
	dir := ".build/" + name
	for i := 0; t.Exists("/" + dir); i++ {
		dir = fmt.Sprintf(".build/%s-%d", name, i)
	}
	y, err := yaml.Marshal(kustomization)
	if err != nil {
		return "", err
	}
	if err := t.WriteFile("/"+dir+"/kustomization.yaml", y); err != nil {
		return "", err
	}
	for f, content := range files {
		if err := t.WriteFile("/"+dir+"/"+f, content); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// kustomize is what kustomize build prints for dir of the tree. The hash that
// Kustomize adds to the name of a generated ConfigMap or Secret is off again,
// in the name and in each reference to it, so a change of the content is a
// change of one object.
func kustomize(t *tree, dir string) ([]map[string]any, error) {
	m, err := krusty.MakeKustomizer(krusty.MakeDefaultOptions()).Run(t, "/"+dir)
	if err != nil {
		return nil, fmt.Errorf("%s does not build: %w", dir, err)
	}
	return documents(m)
}

func documents(m resmap.ResMap) ([]map[string]any, error) {
	var docs []map[string]any
	plain := map[string]string{}
	for _, r := range m.Resources() {
		if kind := r.GetKind(); kind == "ConfigMap" || kind == "Secret" {
			name := r.GetName()
			if i := strings.LastIndexByte(name, '-'); i > 0 {
				c := r.Copy()
				if err := c.SetName(name[:i]); err != nil {
					return nil, err
				}
				if sum, err := (&hasher.Hasher{}).Hash(c); err == nil && sum == name[i+1:] {
					plain[name] = name[:i]
				}
			}
		}
		j, err := r.MarshalJSON()
		if err != nil {
			return nil, err
		}
		d, err := decode(j)
		if err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	for i, d := range docs {
		docs[i], _ = replaced(d, plain).(map[string]any)
	}
	return docs, nil
}

// decode reads a JSON object with each number as it stands.
func decode(j []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(j))
	dec.UseNumber()
	var d map[string]any
	err := dec.Decode(&d)
	return d, err
}

// replaced is v with each text that is a key of names replaced by its value.
func replaced(v any, names map[string]string) any {
	if len(names) == 0 {
		return v
	}
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			v[k] = replaced(e, names)
		}
	case []any:
		for i, e := range v {
			v[i] = replaced(e, names)
		}
	case string:
		if n, ok := names[v]; ok {
			return n
		}
	}
	return v
}

// clusterScoped tells whether an object of d's version and kind has no
// namespace, as far as Kustomize's list of the built-in kinds knows.
func clusterScoped(d map[string]any) bool {
	group, version := resid.ParseGroupVersion(text(d, "apiVersion"))
	return resid.NewGvk(group, version, text(d, "kind")).IsClusterScoped()
}

func child(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		m, _ = m[k].(map[string]any)
	}
	return m
}

func text(m map[string]any, keys ...string) string {
	s, _ := child(m, keys[:len(keys)-1]...)[keys[len(keys)-1]].(string)
	return s
}
