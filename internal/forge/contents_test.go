package forge_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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

func TestCommitFilesCreatesUpdatesAndDeletes(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"keep.txt": "k\n", "edit.txt": "old\n", "drop.txt": "d\n"})
	_, editBlob, _ := c.FileContent(t.Context(), "sf", "r", "main", "edit.txt")
	_, dropBlob, _ := c.FileContent(t.Context(), "sf", "r", "main", "drop.txt")
	before := f.Branch("sf/r", "main")
	sha, err := c.CommitFiles(t.Context(), "sf", "r", "main", "", forge.Attribution{Role: "routine", Task: "t1"}, "agents: three changes", []forge.FileChange{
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

// A commit's answer holds each file again, so its limit grows with the
// request: 30 files of 39000 bytes answer over the usual 1 MiB.
func TestABigCommitAnswersItsSHA(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/big", map[string]string{"a": "1"})
	var changes []forge.FileChange
	for i := range 30 {
		changes = append(changes, forge.FileChange{Path: fmt.Sprintf("docs/agents/f%02d.md", i), Content: []byte(strings.Repeat("line of text\n", 3000))})
	}
	f.Reset()
	sha, err := c.CommitFiles(t.Context(), "sf", "big", "main", "", forge.Attribution{Role: "routine"}, "agents: 30 files", changes)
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
	if _, err := c.CommitFiles(t.Context(), "sf", "padded", "main", "", forge.Attribution{}, "s", []forge.FileChange{{Path: "a", Content: []byte("small")}}); !errors.Is(err, forge.ErrAnswerTooLong) {
		t.Errorf("a small request, an answer past 1 MiB: %v, want ErrAnswerTooLong", err)
	}
	big := []forge.FileChange{{Path: "a", Content: []byte(strings.Repeat("y", 1<<20))}}
	if got, err := c.CommitFiles(t.Context(), "sf", "padded", "main", "", forge.Attribution{}, "s", big); err != nil || got != "abc" {
		t.Errorf("a request as big as the answer: %q, %v", got, err)
	}
}

func TestCreateFilesStartsTheBranchOfAnEmptyRepository(t *testing.T) {
	f, c := newForge(t)
	f.AddRepo("sf/empty", nil)
	f.Grant("sf/empty", f.BotUser, "write")
	f.AddToken("seed-tok", f.BotUser)
	repo := kernel.Repo{Owner: "sf", Name: "empty"}
	if len(f.Branches("sf/empty")) != 0 {
		t.Fatal("the repository is not empty")
	}
	files := map[string][]byte{".forgejo/workflows/pr.yml": []byte("name: pr\n"), "deploy/base/kustomization.yaml": []byte("resources: []\n")}
	sha, err := c.CreateFiles(t.Context(), "seed-tok", repo, "main", forge.Attribution{Role: "registration"}, "Seed from template ts-go (registration)", files)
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
