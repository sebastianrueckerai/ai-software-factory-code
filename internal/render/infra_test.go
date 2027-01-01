package render_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const infraRepository = "sf/ai-software-factory-infra"

// infraRisk is the risk of the infra repository at root, by its own policy
// file.
func infraRisk(t *testing.T, root string) policy.Risk {
	t.Helper()
	files, err := policy.ReadDir(filepath.Join(root, "factory"))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	r := tree.Document.Risk.For(infraRepository)
	if r.Objects == nil {
		t.Skip("the infra repository has no risk.objects yet")
	}
	return r
}

// baseFiles are the files of the infra repository that build the base layer.
// The objects of a file's own text are those that it builds.
var baseFiles = []string{
	"clusters/sf/*.yaml", "clusters/sf/flux-system/*.yaml", "k8s/platform/cilium/*.yaml", "k8s/platform/coredns.yaml", "k8s/platform/gateway-api/*.yaml",
	"k8s/platform/cert-manager/*.yaml", "k8s/platform/local-path/*.yaml", "k8s/platform/namespaces.yaml", "k8s/platform/priority-classes.yaml",
	"k8s/platform/gvisor-runtimeclass.yaml", "k8s/platform/workloads-roll.yaml", "k8s/platform/openbao/*.yaml", "k8s/platform/forgejo/*.yaml",
	"k8s/platform/cnpg/*.yaml", "k8s/platform/cnpg/*/*.yaml", "k8s/platform/temporal/*.yaml", "k8s/platform/node-update/*.yaml", "k8s/platform/part-guard/*.yaml",
	"k8s/platform/flux-probe/*.yaml", "k8s/platform/charts.yaml", "k8s/platform/shared-maps.yaml", "k8s/platform/factoryd-reader.yaml", "k8s/platform/cronjobs/forgejo-dump.yaml", "k8s/platform/cronjobs/cnpg-backups.yaml",
}

// Each object that the base layer's files hold is in the base list, and so is
// each ConfigMap that they generate. INFRA_FACTORY_DIR names the folder
// factory/ of a whole checkout of the infra repository.
func TestTheBaseListHoldsEachObjectOfTheBaseLayersFiles(t *testing.T) {
	dir := os.Getenv("INFRA_FACTORY_DIR")
	if dir == "" {
		t.Skip("INFRA_FACTORY_DIR unset")
	}
	root := filepath.Dir(dir)
	if _, err := os.Stat(filepath.Join(root, "clusters/sf")); err != nil {
		t.Skip("INFRA_FACTORY_DIR lies in no whole checkout")
	}
	base := infraRisk(t, root).Objects.Base
	// what a build deletes again: Flux's release holds more than the factory runs
	gone := []string{"image-reflector-controller", "image-automation-controller", "source-watcher"}
	held := func(id string) bool {
		return slices.ContainsFunc(base, func(g string) bool { return policy.GlobMatch(g, id) })
	}
	for _, pattern := range baseFiles {
		files, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil || len(files) == 0 {
			t.Errorf("no file matches %s: %v", pattern, err)
		}
		for _, file := range files {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for doc := range strings.SplitSeq("\n"+string(b), "\n---") {
				var o struct {
					Kind     string
					Metadata struct{ Name, Namespace string }
					Maps     []struct{ Name, Namespace string } `yaml:"configMapGenerator"`
				}
				if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
					t.Fatalf("%s: %v", file, err)
				}
				for _, m := range o.Maps {
					if id := m.Namespace + "/ConfigMap/" + m.Name; !held(id) {
						t.Errorf("%s generates %s, and risk.objects.base does not hold it", file, id)
					}
				}
				if id := o.Metadata.Namespace + "/" + o.Kind + "/" + o.Metadata.Name; o.Metadata.Name != "" && !held(id) && !slices.Contains(gone, o.Metadata.Name) {
					t.Errorf("%s builds %s, and risk.objects.base does not hold it", file, id)
				}
			}
		}
	}
}
