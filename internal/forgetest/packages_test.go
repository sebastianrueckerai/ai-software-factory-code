package forgetest_test

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

func read(t *testing.T, f *forgetest.Forgejo, method, path string, admin bool) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, f.URL+path, nil)
	if admin {
		req.SetBasicAuth(f.AdminUser, f.AdminPassword)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// A version's files are listed to a site admin only and go with the version.
func TestAPackageVersionListsItsFilesAndLosesThemWithTheVersion(t *testing.T) {
	f := forgetest.New(t)
	f.AddOrg("upstream", f.AdminUser)
	f.AddPackageFile("upstream", "generic", "osv-database", "2026-03-01", "Go.zip", "go")
	f.AddPackageFile("upstream", "generic", "osv-database", "2026-03-01", "npm.zip", "npm!")
	f.AddPackage("upstream", "generic", "osv-database", "2026-03-02")

	const files = "/api/v1/packages/upstream/generic/osv-database/2026-03-01/files"
	code, body := read(t, f, http.MethodGet, files, true)
	if code != 200 || !strings.Contains(body, `"name":"Go.zip","size":2`) || !strings.Contains(body, `"name":"npm.zip","size":4`) {
		t.Fatalf("files: %d %s, want Go.zip of 2 bytes and npm.zip of 4", code, body)
	}
	if code, body := read(t, f, http.MethodGet, "/api/v1/packages/upstream/generic/osv-database/2026-03-02/files", true); code != 200 || strings.TrimSpace(body) != "[]" {
		t.Fatalf("a version without files: %d %s, want []", code, body)
	}
	if code, _ := read(t, f, http.MethodGet, files, false); code != 403 {
		t.Fatalf("files without admin: %d, want 403", code)
	}
	if code, _ := read(t, f, http.MethodGet, "/api/v1/packages/upstream/generic/osv-database/nope/files", true); code != 404 {
		t.Fatalf("files of an unknown version: %d, want 404", code)
	}
	if got := f.Packages("upstream"); len(got) != 2 || got[0].Version != "2026-03-01" {
		t.Fatalf("packages %+v, want the two versions, the file-holder first", got)
	}
	if code, _ := read(t, f, http.MethodDelete, "/api/v1/packages/upstream/generic/osv-database/2026-03-01", true); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := read(t, f, http.MethodGet, files, true); code != 404 {
		t.Fatalf("files after the delete: %d, want 404", code)
	}
}

// A package file downloads with its body; what was not added is missing
// until HoldDownloads holds the owner's downloads, and Fail still overrides.
func TestPackageDownloadsServeFilesAndHoldWhatTheOwnerHolds(t *testing.T) {
	f := forgetest.New(t)
	f.AddPackageFile("upstream", "generic", "node", "v24", "node.tar.xz", "bytes")
	const file = "/api/packages/upstream/generic/node/v24/node.tar.xz"
	if code, body := read(t, f, http.MethodGet, file, false); code != 200 || body != "bytes" {
		t.Fatalf("download: %d %q, want 200 bytes", code, body)
	}
	if code, _ := read(t, f, http.MethodHead, file, false); code != 200 {
		t.Fatalf("HEAD: %d, want 200", code)
	}
	const other = "/api/packages/upstream/generic/crane/v1/crane.tar.gz"
	const manifest = "/v2/upstream/ghcr.io/x/y/manifests/sha256:abc"
	for _, p := range []string{other, manifest} {
		if code, _ := read(t, f, http.MethodHead, p, false); code != 404 {
			t.Fatalf("%s before holding: %d, want 404", p, code)
		}
	}
	f.HoldDownloads("upstream")
	for _, p := range []string{other, manifest} {
		if code, body := read(t, f, http.MethodHead, p, false); code != 200 || body != "" {
			t.Fatalf("%s held: %d %q, want 200", p, code, body)
		}
	}
	f.Fail("/api/packages/upstream/generic/crane/", 404, "")
	f.Fail("/v2/upstream/ghcr.io/x/y/manifests/sha256:abc", 502, "")
	if code, _ := read(t, f, http.MethodHead, other, false); code != 404 {
		t.Fatalf("a failed download: %d, want 404", code)
	}
	if code, _ := read(t, f, http.MethodHead, manifest, false); code != 502 {
		t.Fatalf("a failed manifest: %d, want 502", code)
	}
	if code, _ := read(t, f, http.MethodGet, file, false); code != 200 {
		t.Fatalf("a download Fail did not name: %d, want 200", code)
	}
	if code, _ := read(t, f, http.MethodHead, "/api/packages/stranger/generic/a/b/c", false); code != 404 {
		t.Fatalf("another owner: %d, want 404", code)
	}
	if got := f.Calls("HEAD"); len(got) != 8 || !strings.HasPrefix(got[0], "HEAD /api/packages/upstream/generic/node/v24/node.tar.xz") {
		t.Fatalf("HEAD calls %q, want the eight reads in order", got)
	}
}

// The archive of a repository's ref is a gzipped tar of its tree under the
// repository's name.
func TestTheArchiveIsTheTreeAtARefUnderTheRepositoryName(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("sf/infra", map[string]string{"a.txt": "one", "dir/b.txt": "two"})
	f.Grant("sf/infra", f.BotUser, "write")
	first := f.Branch("sf/infra", "main")
	f.Commit("sf/infra", "main", "second", map[string]string{"a.txt": "three"})

	untar := func(ref string) map[string]string {
		req, _ := http.NewRequest(http.MethodGet, f.URL+"/api/v1/repos/sf/infra/archive/"+ref+".tar.gz", nil)
		req.SetBasicAuth(f.BotUser, f.BotPassword)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("archive %s: %d", ref, res.StatusCode)
		}
		zr, err := gzip.NewReader(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for tr := tar.NewReader(zr); ; {
			h, err := tr.Next()
			if err != nil {
				return out
			}
			b, _ := io.ReadAll(tr)
			if h.Typeflag == tar.TypeReg {
				out[h.Name] = string(b)
			}
		}
	}
	if got := untar("main"); len(got) != 2 || got["infra/a.txt"] != "three" || got["infra/dir/b.txt"] != "two" {
		t.Fatalf("archive of main %v, want infra/a.txt three and infra/dir/b.txt two", got)
	}
	if got := untar(first); got["infra/a.txt"] != "one" {
		t.Fatalf("archive of the first commit %v, want infra/a.txt one", got)
	}
	if code, _ := read(t, f, http.MethodGet, "/api/v1/repos/sf/infra/archive/nope.tar.gz", true); code != 404 {
		t.Fatalf("archive of an unknown ref: %d, want 404", code)
	}
	if code, _ := read(t, f, http.MethodGet, "/api/v1/repos/sf/none/archive/main.tar.gz", true); code != 404 {
		t.Fatalf("archive of an unknown repository: %d, want 404", code)
	}
}
