package forge_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

func pathAfter(r *http.Request, marker string) string {
	_, rest, _ := strings.Cut(r.URL.Path, marker)
	return rest
}

func TestFileContentReadsContentAndBlob(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"dir/a.txt": "one\n", "empty.txt": ""})
	first := f.Branch("sf/r", "main")
	f.Commit("sf/r", "main", "second", map[string]string{"dir/a.txt": "two\n"})
	got, blob, err := c.FileContent(t.Context(), "sf", "r", "main", "dir/a.txt")
	if err != nil || string(got) != "two\n" || blob == "" {
		t.Fatalf("= %q, %q, %v", got, blob, err)
	}
	old, oldBlob, err := c.FileContent(t.Context(), "sf", "r", first, "dir/a.txt")
	if err != nil || string(old) != "one\n" || oldBlob == blob {
		t.Errorf("at the first commit = %q, %q, %v; want the old content and another blob", old, oldBlob, err)
	}
	if empty, _, err := c.FileContent(t.Context(), "sf", "r", "main", "empty.txt"); err != nil || len(empty) != 0 {
		t.Errorf("an empty file = %q, %v", empty, err)
	}
}

func TestFileContentOfNoFileIsNotFound(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"dir/a.txt": "one\n"})
	ctx := t.Context()
	if _, _, err := c.FileContent(ctx, "sf", "r", "main", "missing.txt"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a missing file: %v", err)
	}
	if _, _, err := c.FileContent(ctx, "sf", "r", "nobranch", "dir/a.txt"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a missing ref: %v", err)
	}
	f.Handle("GET /api/v1/repos/sf/lists/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		body := map[string]string{"a": `[]`, "b": `[{"name":"images.yaml","type":"file"}]`, "c": ` [ ]`}[pathAfter(r, "/contents/")]
		_, _ = w.Write([]byte(body))
	})
	for _, path := range []string{"a", "b", "c"} {
		_, _, err := c.FileContent(ctx, "sf", "lists", "main", path)
		if !errors.Is(err, kernel.ErrNotFound) || !strings.Contains(err.Error(), "a directory or an empty repository") {
			t.Errorf("a list for %s: %v, want ErrNotFound", path, err)
		}
	}
	f.AddRepo("sf/fresh", nil)
	f.Grant("sf/fresh", f.BotUser, "read")
	if _, _, err := c.FileContent(ctx, "sf", "fresh", "main", "a"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an empty repository: %v", err)
	}
}

func TestFileContentRefusesAnAnswerItCannotRead(t *testing.T) {
	f, c := newForge(t)
	f.Handle("GET /api/v1/repos/sf/odd/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(map[string]string{
			"json": `{`,
			"enc":  `{"encoding":"none","content":"x"}`,
			"b64":  `{"encoding":"base64","content":"!!!"}`,
		}[pathAfter(r, "/contents/")]))
	})
	for path, want := range map[string]string{"json": "forgejo contents json:", "enc": `encoding "none"`, "b64": "illegal base64"} {
		if _, _, err := c.FileContent(t.Context(), "sf", "odd", "main", path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
}

func TestCommitFilesCreatesUpdatesAndDeletes(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"keep.txt": "k\n", "edit.txt": "old\n", "drop.txt": "d\n"})
	_, editBlob, _ := c.FileContent(t.Context(), "sf", "r", "main", "edit.txt")
	_, dropBlob, _ := c.FileContent(t.Context(), "sf", "r", "main", "drop.txt")
	before := f.Branch("sf/r", "main")
	sha, err := c.CommitFiles(t.Context(), "sf", "r", "main", "", factoryd.Attribution{Role: "routine", Task: "t1"}, "agents: three changes", []factoryd.FileChange{
		{Path: "new/n.txt", Content: []byte("n\n")},
		{Path: "edit.txt", Content: []byte("new\n"), Blob: editBlob},
		{Path: "drop.txt", Blob: dropBlob, Delete: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Branch("sf/r", "main"); got != sha {
		t.Errorf("main = %s, want the returned %s", got, sha)
	}
	if p := f.Parents("sf/r", sha); len(p) != 1 || p[0] != before {
		t.Errorf("parents = %v, want one commit, %s", p, before)
	}
	if want := "agents: three changes\n\nFactory-Role: routine\nFactory-Task: t1\n"; f.Message("sf/r", sha) != want {
		t.Errorf("message = %q, want %q", f.Message("sf/r", sha), want)
	}
	for path, want := range map[string]string{"new/n.txt": "n\n", "edit.txt": "new\n", "keep.txt": "k\n"} {
		if got, ok := f.File("sf/r", "main", path); !ok || got != want {
			t.Errorf("%s = %q, %v; want %q", path, got, ok, want)
		}
	}
	if _, ok := f.File("sf/r", "main", "drop.txt"); ok {
		t.Error("drop.txt is still there")
	}
}

func TestCommitFilesOnANewBranchLeavesTheBranch(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	main := f.Branch("sf/r", "main")
	sha, err := c.CommitFiles(t.Context(), "sf", "r", "main", "task", factoryd.Attribution{}, "work", []factoryd.FileChange{{Path: "b", Content: []byte("2")}})
	if err != nil {
		t.Fatal(err)
	}
	if f.Branch("sf/r", "main") != main || f.Branch("sf/r", "task") != sha {
		t.Errorf("main = %s, task = %s; want main kept at %s and task at %s", f.Branch("sf/r", "main"), f.Branch("sf/r", "task"), main, sha)
	}
	if _, err := c.CommitFiles(t.Context(), "sf", "r", "main", "task", factoryd.Attribution{}, "again", []factoryd.FileChange{{Path: "c", Content: []byte("3")}}); err == nil {
		t.Error("a new branch that exists: no error")
	}
}

func TestCommitFilesRefusals(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	ctx := t.Context()
	one := func(ch factoryd.FileChange, branch string) error {
		_, err := c.CommitFiles(ctx, "sf", "r", branch, "", factoryd.Attribution{}, "s", []factoryd.FileChange{ch})
		return err
	}
	if err := one(factoryd.FileChange{Path: "a", Content: []byte("2")}, "main"); !errors.Is(err, kube.ErrRefused) || !errors.Is(err, errors.Unwrap(err)) {
		t.Errorf("creating a file that exists: %v, want ErrRefused (422)", err)
	}
	if err := one(factoryd.FileChange{Path: "zz", Content: []byte("2"), Blob: "abc"}, "main"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("updating a file that is absent: %v, want ErrNotFound", err)
	}
	err := one(factoryd.FileChange{Path: "a", Content: []byte("2"), Blob: "stale"}, "main")
	if err == nil || errors.Is(err, kube.ErrRefused) || !strings.Contains(err.Error(), "status 409") {
		t.Errorf("a stale blob: %v, want the 409 as a plain failure", err)
	}
	if err := one(factoryd.FileChange{Path: "b", Content: []byte("x")}, "nobranch"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a branch that is absent: %v", err)
	}
	if got := f.Branch("sf/r", "main"); got != f.Branch("sf/r", "main") || len(f.Branches("sf/r")) != 1 {
		t.Errorf("a refusal left a trace: %v", f.Branches("sf/r"))
	}
}

func TestCommitFilesAnswerWithoutACommit(t *testing.T) {
	f, c := newForge(t)
	f.Handle("POST /api/v1/repos/sf/odd/contents", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"commit":{}}`))
	})
	_, err := c.CommitFiles(t.Context(), "sf", "odd", "main", "", factoryd.Attribution{}, "s", []factoryd.FileChange{{Path: "a"}})
	if err == nil || !strings.Contains(err.Error(), "forgejo contents commit on sf/odd: no commit in the answer") {
		t.Errorf("err = %v", err)
	}
}

// A commit's answer holds each file again, so its limit grows with the
// request: 30 files of 39000 bytes answer over the usual 1 MiB.
func TestABigCommitAnswersItsSHA(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/big", map[string]string{"a": "1"})
	var changes []factoryd.FileChange
	for i := range 30 {
		changes = append(changes, factoryd.FileChange{Path: fmt.Sprintf("docs/agents/f%02d.md", i), Content: []byte(strings.Repeat("line of text\n", 3000))})
	}
	f.Reset()
	sha, err := c.CommitFiles(t.Context(), "sf", "big", "main", "", factoryd.Attribution{Role: "routine"}, "agents: 30 files", changes)
	if err != nil {
		t.Fatal(err)
	}
	if sha != f.Branch("sf/big", "main") {
		t.Errorf("sha = %s, want the branch head %s", sha, f.Branch("sf/big", "main"))
	}
	if body := f.Requests()[0].Body; len(body) < 1<<20 {
		t.Fatalf("the request is %d bytes: too small to show the bound growing", len(body))
	}
	var answer json.RawMessage
	f.Handle("POST /api/v1/repos/sf/padded/contents", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(answer)
	})
	pad := fmt.Sprintf(`{"commit":{"sha":"abc"},"pad":"%s"}`, strings.Repeat("x", 1<<20+4096))
	answer = json.RawMessage(pad)
	if _, err := c.CommitFiles(t.Context(), "sf", "padded", "main", "", factoryd.Attribution{}, "s", []factoryd.FileChange{{Path: "a", Content: []byte("small")}}); !errors.Is(err, factoryd.ErrAnswerTooLong) {
		t.Errorf("a small request, an answer past 1 MiB: %v, want ErrAnswerTooLong", err)
	}
	big := []factoryd.FileChange{{Path: "a", Content: []byte(strings.Repeat("y", 1<<20))}}
	if got, err := c.CommitFiles(t.Context(), "sf", "padded", "main", "", factoryd.Attribution{}, "s", big); err != nil || got != "abc" {
		t.Errorf("a request as big as the answer: %q, %v", got, err)
	}
}

func TestCreateFilesStartsTheBranchOfAnEmptyRepository(t *testing.T) {
	f, c := newForge(t)
	f.AddRepo("sf/empty", nil)
	f.Grant("sf/empty", f.BotUser, "write")
	f.AddToken("seed-tok", f.BotUser)
	repo := factoryd.Repo{Owner: "sf", Name: "empty"}
	if len(f.Branches("sf/empty")) != 0 {
		t.Fatal("the repository is not empty")
	}
	files := map[string][]byte{".forgejo/workflows/pr.yml": []byte("name: pr\n"), "deploy/base/kustomization.yaml": []byte("resources: []\n")}
	sha, err := c.CreateFiles(t.Context(), "seed-tok", repo, "main", factoryd.Attribution{Role: "registration"}, "Seed from template ts-go (registration)", files)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Branch("sf/empty", "main"); got != sha {
		t.Errorf("main = %q, want %s", got, sha)
	}
	for path, want := range files {
		if got, ok := f.File("sf/empty", "main", path); !ok || got != string(want) {
			t.Errorf("%s = %q, %v", path, got, ok)
		}
	}
	if got := f.Message("sf/empty", sha); got != "Seed from template ts-go (registration)\n\nFactory-Role: registration\n" {
		t.Errorf("message %q", got)
	}
	if len(f.Parents("sf/empty", sha)) != 0 {
		t.Error("the first commit has a parent")
	}
	for _, r := range f.Requests() {
		if r.Method == http.MethodPost && r.Auth != "token seed-tok" {
			t.Errorf("a write went with %q, want the given token", r.Auth)
		}
	}
}

func TestCreateFilesRefusesAFileThatExists(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	f.AddToken("seed-tok", f.BotUser)
	_, err := c.CreateFiles(t.Context(), "seed-tok", factoryd.Repo{Owner: "sf", Name: "r"}, "main", factoryd.Attribution{}, "s", map[string][]byte{"a": []byte("2")})
	if !errors.Is(err, kube.ErrRefused) {
		t.Errorf("err = %v, want ErrRefused", err)
	}
	if got, _ := f.File("sf/r", "main", "a"); got != "1" {
		t.Errorf("a = %q after a refused create", got)
	}
}

func TestTreeEntriesAndWorkflowTreeEntries(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{
		"README.md":                 "r\n",
		".forgejo/workflows/ci.yml": "ci\n",
		".Forgejo/other.yml":        "o\n",
		".github/workflows/old.yml": "g\n",
		"src/deep/f.go":             "package f\n",
	})
	head := f.Branch("sf/r", "main")
	all, err := c.TreeEntries(t.Context(), "sf", "r", head)
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, e := range all {
		paths[e.Path] = e.Type
	}
	for path, typ := range map[string]string{"README.md": "blob", "src": "tree", "src/deep": "tree", "src/deep/f.go": "blob", ".forgejo/workflows/ci.yml": "blob"} {
		if paths[path] != typ {
			t.Errorf("%s is %q in the recursive tree, want %q (all: %v)", path, paths[path], typ, paths)
		}
	}
	dirs, err := c.WorkflowTreeEntries(t.Context(), "sf", "r", head)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 2 || dirs[".forgejo"] == "" || dirs[".github"] == "" || dirs[".gitea"] != "" {
		t.Fatalf("dirs = %v, want .forgejo (twice, any case) and .github", dirs)
	}
	if lines := strings.Split(strings.TrimSpace(dirs[".forgejo"]), "\n"); len(lines) != 2 {
		t.Errorf(".forgejo lists %v, want the directory under both spellings", lines)
	}
	if !strings.HasPrefix(dirs[".github"], ".github ") || !strings.HasSuffix(dirs[".github"], "\n") {
		t.Errorf(".github = %q, want a `path sha` line", dirs[".github"])
	}
}

func TestTreeEntriesReadsEveryPage(t *testing.T) {
	f, c := newForge(t)
	files := map[string]string{}
	for i := range 7 {
		files[fmt.Sprintf("f%d", i)] = "x"
	}
	newRepo(t, f, "sf/r", files)
	f.TreeItems = 3
	f.Reset()
	got, err := c.TreeEntries(t.Context(), "sf", "r", f.Branch("sf/r", "main"))
	if err != nil || len(got) != 7 {
		t.Fatalf("= %d entries, %v; want 7", len(got), err)
	}
	if n := len(f.Requests()); n != 3 {
		t.Errorf("%d reads, want 3 pages of 3, 3 and 1", n)
	}
	if _, err := c.TreeEntries(t.Context(), "sf", "r", "0123456789012345678901234567890123456789"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an unknown commit: %v", err)
	}
}

func TestTreeEntriesOfACutListing(t *testing.T) {
	f, c := newForge(t)
	f.Handle("GET /api/v1/repos/sf/cut/git/trees/{sha}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			_, _ = w.Write([]byte(`{"total_count":3,"tree":[{"path":"a"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"total_count":3,"tree":[]}`))
	})
	f.Handle("GET /api/v1/repos/sf/odd/git/trees/{sha}", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[`)) })
	if _, err := c.TreeEntries(t.Context(), "sf", "cut", "c"); !errors.Is(err, factoryd.ErrTreeCut) || !strings.Contains(err.Error(), "at 1 of 3 entries") {
		t.Errorf("a listing that ends short: %v, want ErrTreeCut at 1 of 3", err)
	}
	if _, err := c.WorkflowTreeEntries(t.Context(), "sf", "odd", "c"); err == nil || !strings.Contains(err.Error(), "forgejo tree sf/odd c") {
		t.Errorf("a broken answer: %v", err)
	}
}
