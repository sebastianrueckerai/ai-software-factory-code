package forge_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestIssuesPageThroughEveryPage(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	for range 120 {
		f.AddIssue("sf/r", f.BotUser, "i", "b")
	}
	all, err := c.Issues(context.Background(), "sf", "r")
	if err != nil || len(all) != 120 {
		t.Errorf("Issues = %d, %v; want 120 over three pages of 50", len(all), err)
	}
	lists := 0
	for _, r := range f.Requests() {
		if r.Method == http.MethodGet && r.Path == "/api/v1/repos/sf/r/issues" {
			lists++
		}
	}
	if lists != 4 {
		t.Errorf("%d list calls, want 4 (three pages, then the empty one that ends the list)", lists)
	}
}

// A tree past treeBytes ends TreeFiles with an error that names the bound,
// whether the bound cuts a file or falls where the next entry's header
// starts, which reads as the archive's end. A tree below it comes back
// whole.
func TestTreeFilesBoundsTheTreeItReads(t *testing.T) {
	type entry struct {
		name    string
		content []byte
	}
	archive := func(files ...entry) *forge.Forgejo {
		t.Helper()
		var body bytes.Buffer
		zw := gzip.NewWriter(&body)
		tw := tar.NewWriter(zw)
		for _, e := range files {
			if err := tw.WriteHeader(&tar.Header{Name: e.name, Size: int64(len(e.content)), Mode: 0o644}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(e.content); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(body.Bytes())
		}))
		t.Cleanup(srv.Close)
		return &forge.Forgejo{BaseURL: srv.URL}
	}
	r := kernel.Repo{Owner: "factory-agent", Name: "r"}
	tooBig := func(files ...entry) {
		t.Helper()
		if _, err := archive(files...).TreeFiles(t.Context(), r, "main"); err == nil || !strings.Contains(err.Error(), "at most 128 MiB") {
			t.Errorf("TreeFiles of a tree past the bound: err %v, want one naming at most 128 MiB", err)
		}
	}
	// Zeros compress about 1000:1: both archives stay far below doLimit's
	// cap, so only the bound on the tree stops the read.
	tooBig(entry{"r/big", make([]byte, 128<<20+1)})
	// big ends exactly at the bound, so after's header starts there.
	tooBig(entry{"r/big", make([]byte, 128<<20-512)}, entry{"r/after", []byte("x")})
	files, err := archive(entry{"r/README.md", []byte("# r\n")}).TreeFiles(t.Context(), r, "main")
	if err != nil || !bytes.Equal(files["README.md"], []byte("# r\n")) {
		t.Errorf("TreeFiles of a tree below the bound = %v, %v; want README.md's content", files, err)
	}
}
