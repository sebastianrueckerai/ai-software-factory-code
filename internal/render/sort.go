package render

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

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
	return append(out, fileFacts(risk, built[0].tree, built[1].tree)...), nil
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
// names an object, and each namespace of programs runs those alone. A nil store
// leaves the charts out, and with them the entries that only a chart's object
// could match. It counts the objects.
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
	return len(b.objects), errors.Join(bad...)
}
