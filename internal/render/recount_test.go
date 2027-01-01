package render_test

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
)

// history sorts commits of the infra repository by the lists of a checkout:
// INFRA_HISTORY is a clone with the history, INFRA_FACTORY_DIR the folder
// factory/ that holds the lists, and FORGEJO_URL the store. The tests that use
// it run by hand, where the store answers.
type history struct {
	t     *testing.T
	repo  string
	risk  policy.Risk
	store *render.Store
}

func newHistory(t *testing.T) history {
	t.Helper()
	repo, dir, base := os.Getenv("INFRA_HISTORY"), os.Getenv("INFRA_FACTORY_DIR"), os.Getenv("FORGEJO_URL")
	if repo == "" || dir == "" || base == "" {
		t.Skip("INFRA_HISTORY, INFRA_FACTORY_DIR or FORGEJO_URL unset")
	}
	r := infraRisk(t, filepath.Dir(dir))
	return history{t, repo, r, render.NewStore(r.Objects.Store, base)}
}

func (h history) git(args ...string) []byte {
	h.t.Helper()
	cmd := exec.Command("/usr/bin/git", append([]string{"-C", h.repo}, args...)...)
	cmd.Env = []string{"PATH=" + gitPath, "HOME=" + h.t.TempDir(), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*"}
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return out
}

// tree unpacks the files of commit.
func (h history) tree(commit string) string {
	h.t.Helper()
	dir, err := os.MkdirTemp(h.t.TempDir(), "tree-")
	if err != nil {
		h.t.Fatal(err)
	}
	r := tar.NewReader(bytes.NewReader(h.git("archive", commit)))
	for {
		f, err := r.Next()
		if errors.Is(err, io.EOF) {
			return dir
		}
		if err != nil {
			h.t.Fatal(err)
		}
		if f.Typeflag != tar.TypeReg {
			continue
		}
		b, err := io.ReadAll(r)
		if err != nil {
			h.t.Fatal(err)
		}
		p := filepath.Join(dir, f.Name) // #nosec G305 -- the infra repository's own history
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o750), os.WriteFile(p, b, 0o600)); err != nil {
			h.t.Fatal(err)
		}
	}
}

// sort is the class and the facts of commit against its first parent.
func (h history) sort(commit string) (string, []facts.Fact, error) {
	h.t.Helper()
	paths := strings.Split(strings.Trim(string(h.git("diff", "--name-only", "--no-renames", "-z", commit+"^1", commit)), "\x00"), "\x00")
	before, after := h.tree(commit+"^1"), h.tree(commit)
	defer func() { _ = errors.Join(os.RemoveAll(before), os.RemoveAll(after)) }()
	found, err := render.Sort(h.risk, before, after, h.store)
	return facts.Classify(h.risk, h.risk.Classify(paths), found).Class.Name, found, err
}

// The class and the kinds of facts of commits of December 2026, read from their
// diffs by hand. "*" leaves the facts open.
func TestNamedCommitsGetTheirClassAndTheirFacts(t *testing.T) {
	h := newHistory(t)
	for _, c := range []struct {
		commit, what, class string
		facts               []string
	}{
		{"858f85a", "a comment of a storage class", "high", nil},
		{"d0a76ae", "a comment of a Helm release", "high", nil},
		{"c1b4808", "ClickHouse's memory", "high", nil},
		{"46e3d1d", "the times of a health check", "high", nil},
		// its rule file lay in the tree, and no build read it: the commit adds it
		{"2327398", "a new alert rule", "high", nil},
		{"0e404ef", "a capability of the log agent", "cluster", []string{"changes-host-access k8s-infra/DaemonSet/k8s-infra-otel-agent"}},
		{"fcd6833", "a network rule", "cluster", []string{"changes-network-rule platform/CiliumNetworkPolicy/athens"}},
		{"0ae0cf8", "a variable of a job", "cluster", []string{"changes-setting forgejo/CronJob/forgejo-buckets"}},
		{"992a97c", "a right of a role", "cluster", []string{"changes-right platform/Role/forgejo-packages"}},
		{"74efc61", "the path of a health check", "cluster", []string{"changes-health-check platform/Deployment/athens"}},
		{"4616e3b", "an annotation that keeps an object", "cluster", []string{"changes-label factory/ConfigMap/cluster-facts"}},
		{"5e53088", "a network rule and the README", "cluster", []string{"changes-file README.md", "changes-network-rule forgejo/CiliumNetworkPolicy/build-cache-ingress"}},
		{"f9acb03", "a second copy, with a rule that spreads them", "cluster", []string{"adds-object platform/PodDisruptionBudget/athens", "changes-config platform/ConfigMap/athens", "changes-file README.md", "changes-label platform/Deployment/athens"}},
		{"590bd1e", "a rule file that no build reads", "cluster", []string{"changes-file README.md", "changes-file k8s/platform/signoz/alerts/node-gone.json"}},
		{"f85860c", "the README", "cluster", []string{"changes-file README.md"}},
		{"0f73846", "a runbook", "cluster", []string{"changes-file docs/reseed-runbook.md"}},
		{"e3618c5", "the list of pinned files", "cluster", []string{"changes-file upstream-files.txt"}},
		{"d38d4de", "the database's memory", "cluster", []string{"changes-resources platform/Cluster/sf-cluster (base)"}},
		{"e86b026", "the database's backup folder", "cluster", []string{"changes-field platform/Cluster/sf-cluster (base)"}},
		{"80f57a1", "a priority class and a patch of Flux", "cluster", []string{"adds-object /PriorityClass/factory-ci-main (base)", "changes-delivery flux-system/Kustomization/factory (base)", "changes-guard /PriorityClass/factory-ci-main (base)"}},
		{"b5a3974", "LiteLLM's model settings", "policy", []string{"changes-config platform/ConfigMap/litellm-config (human)", "changes-label platform/Deployment/litellm", "changes-label platform/Job/litellm-migrations"}},
		{"6d132a3", "a project file", "policy", nil},
		{"359c5a9", "a script of a local session", "local", nil},
		{"b101e93", "the local base and its README", "local", []string{"changes-file bases/local/README.md"}},
		{"ba3a7f3", "a workflow beside other files", "forbidden", []string{"*"}},
	} {
		t.Run(c.commit, func(t *testing.T) {
			h := h
			h.t = t
			class, found, err := h.sort(c.commit)
			if err != nil {
				t.Fatal(err)
			}
			set := map[string]bool{}
			for _, f := range found {
				s := string(f.Type) + " " + f.Object
				if f.Base {
					s += " (base)"
				}
				if f.Human {
					s += " (human)"
				}
				set[s] = true
			}
			if got := slices.Sorted(maps.Keys(set)); class != c.class || !slices.Equal(got, c.facts) && !slices.Equal(c.facts, []string{"*"}) {
				t.Errorf("%s: class %s with the facts\n  %s\nwant class %s with\n  %s", c.what, class, strings.Join(got, "\n  "), c.class, strings.Join(c.facts, "\n  "))
			}
		})
	}
}

// TestRecount prints the class of each commit of a range and the count of each
// class: RECOUNT holds the arguments of git log, such as
// "--since=2026-12-01 --until=2027-01-01 origin/main".
func TestRecount(t *testing.T) {
	h := newHistory(t)
	args := strings.Fields(os.Getenv("RECOUNT"))
	if len(args) == 0 {
		t.Skip("RECOUNT unset")
	}
	count := map[string]int{}
	for line := range strings.Lines(string(h.git(append([]string{"log", "--first-parent", "--format=%h %an"}, args...)...))) {
		commit, author, _ := strings.Cut(strings.TrimSpace(line), " ")
		if author == "factory-agent" {
			count["the factory"]++
			continue
		}
		class, found, err := h.sort(commit)
		if err != nil {
			class = "error: " + err.Error()
		}
		base := slices.ContainsFunc(found, func(f facts.Fact) bool { return f.Base })
		object := slices.ContainsFunc(found, func(f facts.Fact) bool { return f.Type != facts.ChangesFile })
		if class == "cluster" {
			switch {
			case base:
				class += ", base layer"
			case object:
				class += ", another object"
			default:
				class += ", a file alone"
			}
		}
		count[class]++
		t.Logf("%s %s: %d facts", commit, class, len(found))
		for i, f := range found {
			if i == 6 {
				t.Logf("    and %d more", len(found)-i)
				break
			}
			t.Logf("    %.200s", f)
		}
	}
	for _, class := range slices.Sorted(maps.Keys(count)) {
		t.Logf("%4d %s", count[class], class)
	}
}
