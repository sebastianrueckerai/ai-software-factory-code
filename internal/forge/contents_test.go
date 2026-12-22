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

// A file of the CNPG operator manifest's 1293413 bytes answers 1724552
// bytes of base64 in its contents answer, past the usual 1 MiB, and reads
// whole with its blob.
func TestAFileOverAMebibyteReadsWhole(t *testing.T) {
	f, c := newForge(t)
	manifest := strings.Repeat("x", 1293413)
	newRepo(t, f, "sf/infra", map[string]string{"k8s/platform/cnpg/operator/manifest.yaml": manifest})
	got, blob, err := c.FileContent(t.Context(), "sf", "infra", "main", "k8s/platform/cnpg/operator/manifest.yaml")
	if err != nil || string(got) != manifest || blob == "" {
		t.Fatalf("read %d bytes, blob %q, %v; want the 1293413 bytes and a blob", len(got), blob, err)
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
