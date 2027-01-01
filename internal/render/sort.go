package render

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
)

// Sort gives the facts of the change from the files in directory before to
// those in after, none for a harmless change. risk holds the rules of the
// repository that describes the cluster (policy.Risk.For). An error that wraps
// ErrStore is no fault of the files.
func Sort(risk policy.Risk, before, after string, store *Store) ([]facts.Fact, error) {
	if risk.Objects == nil {
		return nil, errors.New("the policy has no risk.objects for this repository")
	}
	b := newBuilder(*risk.Objects, store)
	var built [2]*build
	for i, dir := range []string{before, after} {
		t, err := loadTree(dir)
		if err != nil {
			return nil, err
		}
		if built[i], err = b.build(t); err != nil {
			return nil, err
		}
	}
	out := sorter{*risk.Objects}.compare(built[0], built[1])
	return cut(append(out, fileFacts(risk, built[0].tree, built[1].tree)...)), nil
}

// maxFacts bounds the facts of one change: they travel as one result.
const maxFacts = 200

// cut is fs with the facts past maxFacts as one that counts them. Those on an
// object of a human and then of the base layer come first.
func cut(fs []facts.Fact) []facts.Fact {
	if len(fs) <= maxFacts {
		return fs
	}
	rank := func(f facts.Fact) int {
		switch {
		case f.Human:
			return 0
		case f.Base:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(fs, func(a, b facts.Fact) int { return cmp.Compare(rank(a), rank(b)) })
	rest := fs[maxFacts-1:]
	more := facts.Fact{Type: facts.AndMore, Object: fmt.Sprintf("%d more", len(rest)), Human: rest[0].Human,
		Base: slices.ContainsFunc(rest, func(f facts.Fact) bool { return f.Base })}
	return append(fs[:maxFacts-1:maxFacts-1], more)
}

// fileFacts are the changed files whose path has the second audit's class, and
// those of a class by their built objects that no build reads.
func fileFacts(risk policy.Risk, a, b *tree) []facts.Fact {
	all := maps.Clone(a.files)
	maps.Copy(all, b.files)
	var out []facts.Fact
	for _, name := range slices.Sorted(maps.Keys(all)) {
		was, had := a.files[name]
		is, has := b.files[name]
		if had == has && bytes.Equal(was, is) {
			continue
		}
		class := risk.Classify([]string{name}).Class.Name
		if class != risk.SecondAuditClass() && (class != policy.ClassHigh || a.read[name] || b.read[name]) {
			continue
		}
		f := facts.Fact{Type: facts.ChangesFile, Object: name}
		if had {
			f.Before = fmt.Sprintf("%d bytes", len(was))
		}
		if has {
			f.After = fmt.Sprintf("%d bytes", len(is))
		}
		out = append(out, f)
	}
	return out
}

// Check builds the tree in dir and holds it to the lists of risk: each entry
// names an object, each object of the base layer's files is in the base list,
// each namespace of programs runs those alone, and a build reads each YAML file
// whose class the built objects decide. A nil store leaves out the charts of the
// store, and with them the first of these. It counts the objects.
func Check(risk policy.Risk, dir string, store *Store) (int, error) {
	if risk.Objects == nil {
		return 0, errors.New("the policy has no risk.objects for this repository")
	}
	t, err := loadTree(dir)
	if err != nil {
		return 0, err
	}
	lists := *risk.Objects
	b, err := newBuilder(lists, store).build(t)
	if err != nil {
		return 0, err
	}
	var bad []error
	for _, list := range []struct {
		key   string
		globs []string
	}{{"human", lists.Human}, {"base", lists.Base}, {"alerts", lists.Alerts}} {
		for _, g := range list.globs {
			if !slices.ContainsFunc(slices.Collect(maps.Values(b.objects)), func(o object) bool { return policy.GlobMatch(g, o.id) }) && store != nil {
				bad = append(bad, fmt.Errorf("risk.objects.%s names %s, and no file builds such an object: correct the entry in factory/policy.yaml", list.key, g))
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(b.objects)) {
		o := b.objects[key]
		namespace, name := o.id[:strings.Index(o.id, "/")], o.id[strings.LastIndex(o.id, "/")+1:]
		if only, ok := lists.Programs[namespace]; ok && slices.Contains([]string{"Deployment", "StatefulSet", "DaemonSet"}, o.kind()) && !slices.Contains(only, name) {
			bad = append(bad, fmt.Errorf("%s is no program that risk.objects.programs lets the namespace %s run: take it out of the build, or add it to factory/policy.yaml", o.id, namespace))
		}
	}
	bad = append(bad, baseFaults(lists, b)...)
	for _, name := range slices.Sorted(maps.Keys(t.files)) {
		if ext := path.Ext(name); (ext == ".yaml" || ext == ".yml") && !t.read[name] && risk.Classify([]string{name}).Class.Name == policy.ClassHigh {
			bad = append(bad, fmt.Errorf("no build reads %s, so Flux never applies it: add it to the resources of a kustomization.yaml, or delete it", name))
		}
	}
	return len(b.objects), errors.Join(bad...)
}

// baseFaults are the built objects that a file of lists.BaseFiles holds and
// lists.Base does not, and the globs of BaseFiles that match no file.
func baseFaults(lists policy.RiskObjects, b *build) []error {
	ids := map[string]bool{}
	for _, o := range b.objects {
		ids[o.id] = true
	}
	s := sorter{lists}
	var bad []error
	for _, g := range lists.BaseFiles {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(b.tree.files)), func(name string) bool { return policy.GlobMatch(g, name) }) {
			bad = append(bad, fmt.Errorf("risk.objects.base_files names %s, and no such file exists: correct the entry in factory/policy.yaml", g))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(b.tree.files)) {
		if !b.tree.read[name] || path.Ext(name) != ".yaml" || !s.in(lists.BaseFiles, name) {
			continue
		}
		for _, id := range idsIn(b.tree.files[name]) {
			if ids[id] && !s.in(lists.Base, id) {
				bad = append(bad, fmt.Errorf("%s builds %s, and risk.objects.base does not hold it: add it in factory/policy.yaml", name, id))
			}
		}
	}
	return bad
}

// idsIn are the objects that a YAML file holds, and the ConfigMaps and Secrets
// that it generates as a kustomization. A chart's template is no YAML and gives
// none: the entry of its release covers what it builds.
func idsIn(file []byte) []string {
	type generated []struct{ Name, Namespace string }
	var out []string
	for dec := yaml.NewDecoder(bytes.NewReader(file)); ; {
		var o struct {
			Kind     string
			Metadata struct{ Name, Namespace string }
			Maps     generated `yaml:"configMapGenerator"`
			Secrets  generated `yaml:"secretGenerator"`
		}
		if dec.Decode(&o) != nil {
			return out
		}
		if o.Metadata.Name != "" {
			out = append(out, o.Metadata.Namespace+"/"+o.Kind+"/"+o.Metadata.Name)
		}
		for _, m := range o.Maps {
			out = append(out, m.Namespace+"/ConfigMap/"+m.Name)
		}
		for _, m := range o.Secrets {
			out = append(out, m.Namespace+"/Secret/"+m.Name)
		}
	}
}
