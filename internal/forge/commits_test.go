package forge_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// shaOf is the path element after marker: Handle's patterns leave no
// PathValue on the request.
func shaOf(r *http.Request, marker string) string {
	_, rest, _ := strings.Cut(r.URL.Path, marker)
	return strings.TrimSuffix(rest, "/status")
}

// Holds asks Forgejo for a commit of sha's history that head lacks: an
// ancestor of head is held, a commit of a side branch is not.
func TestHoldsIsWhetherHeadHasShaInItsHistory(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/range", map[string]string{"README.md": "r\n"})
	repo := kernel.Repo{Owner: "sf", Name: "range"}
	old := f.Commit("sf/range", "main", "old", map[string]string{"a.go": "a\n"})
	side := f.Commit("sf/range", "side", "side", map[string]string{"side.go": "y\n"})
	head := f.Commit("sf/range", "main", "later", map[string]string{"later.go": "z\n"})
	for _, tc := range []struct {
		name      string
		head, sha string
		want      bool
	}{
		{"an ancestor", head, old, true},
		{"a side commit", head, side, false},
		{"head behind", old, head, false},
	} {
		if got, err := c.Holds(t.Context(), repo, tc.head, tc.sha); err != nil || got != tc.want {
			t.Errorf("%s: Holds = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
}

// k8sHistory serves the git commits and statuses a TestedCommit walk reads
// from a history keyed by sha, and records the reads.
type k8sCommit struct {
	files  []string
	parent string
	status string
}

func k8sHistory(t *testing.T, commits map[string]k8sCommit) (*forge.Forgejo, *[]string) {
	t.Helper()
	f, c := newForge(t)
	var reads []string
	f.Handle("GET /api/v1/repos/sf/code/git/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		sha := shaOf(r, "/git/commits/")
		reads = append(reads, sha)
		cm, ok := commits[sha]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var files, parents []map[string]string
		for _, p := range cm.files {
			files = append(files, map[string]string{"filename": p})
		}
		if cm.parent != "" {
			parents = append(parents, map[string]string{"sha": cm.parent})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha, "files": files, "parents": parents})
	})
	f.Handle("GET /api/v1/repos/sf/code/commits/{sha}/status", func(w http.ResponseWriter, r *http.Request) {
		sha := shaOf(r, "/commits/")
		reads = append(reads, "status "+sha)
		var statuses []map[string]string
		if commits[sha].status != "" {
			statuses = append(statuses, map[string]string{"status": "success", "context": commits[sha].status})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "statuses": statuses})
	})
	return c, &reads
}

func TestTestedCommitWalksPastPushesUnderK8sOnly(t *testing.T) {
	history := map[string]k8sCommit{
		"root":   {},
		"code":   {files: []string{"internal/x.go", "k8s/factoryd.yaml"}, parent: "root", status: "ci / check (push)"},
		"roll":   {files: []string{"k8s/factoryd.yaml", "k8s/gateway.yaml"}, parent: "code"},
		"tested": {files: []string{"k8s/app.yaml"}, parent: "code", status: "ci / check (push)"},
		"copied": {files: []string{"k8s/factoryd.yaml"}, parent: "code", status: "factory/upstream"},
	}
	for _, tc := range []struct {
		head, want string
		reads      []string
	}{
		{"code", "code", []string{"code"}},
		{"roll", "code", []string{"roll", "status roll", "code"}},
		{"tested", "tested", []string{"tested", "status tested"}},
		{"copied", "code", []string{"copied", "status copied", "code"}},
	} {
		t.Run(tc.head, func(t *testing.T) {
			c, reads := k8sHistory(t, history)
			got, err := c.TestedCommit(t.Context(), kernel.Repo{Owner: "sf", Name: "code"}, tc.head)
			if err != nil || got != tc.want {
				t.Fatalf("= %q, %v; want %s", got, err, tc.want)
			}
			if strings.Join(*reads, ",") != strings.Join(tc.reads, ",") {
				t.Errorf("reads %v, want %v", *reads, tc.reads)
			}
		})
	}
}

func TestFileAtEscapesThePathAndReadsTheRef(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a b/ä#1%?_test.go": "package a\n"})
	first := f.Branch("sf/r", "main")
	f.Commit("sf/r", "main", "second", map[string]string{"a b/ä#1%?_test.go": "package b\n"})
	f.Reset()
	got, err := c.FileAt(t.Context(), "sf", "r", first, "a b/ä#1%?_test.go")
	if err != nil || string(got) != "package a\n" {
		t.Fatalf("= %q, %v", got, err)
	}
	if want := "/api/v1/repos/sf/r/raw/a%20b/%C3%A4%231%25%3F_test.go"; f.Requests()[0].Path != want {
		t.Errorf("path %q, want %q", f.Requests()[0].Path, want)
	}
	if f.Requests()[0].Query.Get("ref") != first {
		t.Errorf("query %v", f.Requests()[0].Query)
	}
	if got, err := c.FileAt(t.Context(), "sf", "r", "main", "a b/ä#1%?_test.go"); err != nil || string(got) != "package b\n" {
		t.Errorf("at main = %q, %v", got, err)
	}
	if _, err := c.FileAt(t.Context(), "sf", "r", "main", "missing.go"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a missing file: %v", err)
	}
}
