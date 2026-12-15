package forge_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// shaOf is the path element after marker: Handle's patterns leave no
// PathValue on the request.
func shaOf(r *http.Request, marker string) string {
	_, rest, _ := strings.Cut(r.URL.Path, marker)
	return strings.TrimSuffix(rest, "/status")
}

// rangeRepo is sf/range with 120 commits on main after start, oldest first
// in made: made[69] is the one that changes docs/changed.md, the others
// src/fNNN.go. A side branch holds side.go and main one more commit,
// later.go, after it.
type rangeRepo struct {
	f                  *forgetest.Forgejo
	c                  *forge.Forgejo
	repo               kernel.Repo
	start, side, later string
	head               string
	made               []string
}

func newRangeRepo(t *testing.T) rangeRepo {
	t.Helper()
	f, c := newForge(t)
	newRepo(t, f, "sf/range", map[string]string{"README.md": "r\n"})
	r := rangeRepo{f: f, c: c, repo: kernel.Repo{Owner: "sf", Name: "range"}, start: f.Branch("sf/range", "main")}
	for i := 1; i <= 120; i++ {
		path := fmt.Sprintf("src/f%03d.go", i)
		if i == 70 {
			path = "docs/changed.md"
		}
		r.made = append(r.made, f.Commit("sf/range", "main", "add "+path+"\n\nbody", map[string]string{path: "x\n"}))
	}
	r.side = f.Commit("sf/range", "side", "side", map[string]string{"side.go": "y\n"})
	r.later = f.Commit("sf/range", "main", "add later.go", map[string]string{"later.go": "z\n"})
	r.head = f.Branch("sf/range", "main")
	return r
}

func TestHoldsIsWhetherHeadHasShaInItsHistory(t *testing.T) {
	r := newRangeRepo(t)
	for _, tc := range []struct {
		name      string
		head, sha string
		want      bool
	}{
		{"an ancestor", r.head, r.made[10], true},
		{"the head", r.head, r.head, true},
		{"the start", r.head, r.start, true},
		{"a side commit", r.head, r.side, false},
		{"head behind", r.made[10], r.head, false},
		{"side's own ancestor", r.side, r.made[10], true},
		{"side lacks the later commit", r.side, r.later, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.c.Holds(t.Context(), r.repo, tc.head, tc.sha)
			if err != nil || got != tc.want {
				t.Errorf("Holds = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// k8sHistory serves the git commits and statuses a TestedCommit walk reads
// from a history keyed by sha, and records the reads.
type k8sCommit struct {
	files  []string
	parent string
	status bool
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
		if commits[sha].status {
			statuses = append(statuses, map[string]string{"status": "success", "context": "ci / check (push)"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "statuses": statuses})
	})
	return c, &reads
}

func TestTestedCommitWalksPastPushesUnderK8sOnly(t *testing.T) {
	history := map[string]k8sCommit{
		"root":   {},
		"code":   {files: []string{"internal/x.go", "k8s/factoryd.yaml"}, parent: "root", status: true},
		"roll":   {files: []string{"k8s/factoryd.yaml", "k8s/gateway.yaml"}, parent: "code"},
		"none":   {parent: "roll"},
		"tested": {files: []string{"k8s/app.yaml"}, parent: "code", status: true},
	}
	for _, tc := range []struct {
		head, want string
		reads      []string
	}{
		{"code", "code", []string{"code"}},
		{"roll", "code", []string{"roll", "status roll", "code"}},
		{"none", "code", []string{"none", "status none", "roll", "status roll", "code"}},
		{"root", "root", []string{"root"}},
		{"tested", "tested", []string{"tested", "status tested"}},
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
	_ = url.Values{}
}
