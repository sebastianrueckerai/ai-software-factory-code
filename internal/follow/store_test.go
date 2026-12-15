package follow_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/follow"
)

// A move is opened only once the store holds what it moves to. Each move's
// target is asked where scripts/upstream-copy and scripts/upstream-files put
// it, with the bot's login: an image by its digest, a chart by its archive, a
// file by its package path, a file-derived image by its tag. A 404 is
// ErrMissing; any other failure is an error and no verdict. The store's reads
// of a derived digest and of a copy's bytes go with the login too.
func TestTheStoreIsAskedWhereTheCopyScriptsPutEachTarget(t *testing.T) {
	var asked []string
	held := map[string]bool{
		"HEAD /v2/upstream/ghcr.io/berriai/litellm/manifests/" + dg("d"):                       true,
		"HEAD /v2/upstream/docker.io/library/golang/manifests/" + dg("a"):                      true,
		"GET /api/packages/upstream/helm/temporal-1.8.0.tgz":                                   true,
		"HEAD /api/packages/upstream/generic/node/v24.22.3/node-v24.22.3-linux-x64.tar.xz":     true,
		"HEAD /api/packages/upstream/generic/cnpg/v1.30.2/cnpg.yaml":                           true,
		"HEAD /v2/upstream/files/histogram-quantile_linux_amd64.tar.gz/manifests/33997073eb6d": true,
		"GET /api/packages/upstream/generic/cnpg/v1.30.2/cnpg.yaml":                            true,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path)
		if u, p, ok := r.BasicAuth(); !ok || u != "bot" || p != "pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "broken"):
			w.WriteHeader(http.StatusBadGateway)
		case !held[r.Method+" "+r.URL.Path]:
			w.WriteHeader(http.StatusNotFound)
		case strings.Contains(r.URL.Path, "/files/"):
			w.Header().Set("Docker-Content-Digest", dg("9"))
		case r.Method == http.MethodGet:
			_, _ = w.Write(copyBytes)
		}
	}))
	defer srv.Close()
	s := follow.HTTPStore{Base: srv.URL, User: "bot", Password: "pw"}

	files := map[string][]byte{follow.ImagesList: []byte(images()), follow.FilesList: []byte(filesList())}
	targets, err := follow.Targets(files, []follow.Move{
		{Key: "ghcr.io/berriai/litellm", After: "1.108.17"},
		{Key: "docker.io/library/golang:1.26.*-bookworm", After: "1.26.12-bookworm"},
		{Key: "chart temporal", After: "1.8.0"},
		{Key: "file node", After: "v24.22.3"},
		{Key: "copy cnpg", After: "v1.30.2"},
		{Key: "image-of histogram-quantile_linux_amd64.tar.gz", Version: "33997073eb6d"},
	})
	if err != nil || len(targets) != 6 {
		t.Fatalf("targets %+v, %v; want six", targets, err)
	}
	for _, tg := range targets {
		if err := s.Holds(tg); err != nil {
			t.Errorf("%s: %v, want held", tg.Key, err)
		}
	}
	if missing := s.Holds(follow.Target{Kind: follow.KindChart, Path: "helm/missing-1.0.0.tgz"}); !errors.Is(missing, follow.ErrMissing) {
		t.Errorf("a chart the store lacks: %v, want ErrMissing", missing)
	}
	if broken := s.Holds(follow.Target{Kind: follow.KindImage, Path: "x/broken@" + dg("1"), Ref: dg("1")}); broken == nil || errors.Is(broken, follow.ErrMissing) {
		t.Errorf("a store that fails: %v, want an error and no verdict", broken)
	}
	if _, err := follow.Targets(files, []follow.Move{{Key: "no.such/image"}}); err == nil {
		t.Error("a key with no line gave a target")
	}

	if d, err := s.FileImageDigest("histogram-quantile_linux_amd64.tar.gz", "33997073eb6d"); err != nil || d != dg("9") {
		t.Errorf("derived digest %q, %v", d, err)
	}
	f := pins.File{Package: "cnpg", Version: "v1.30.2", Name: "cnpg.yaml"}
	if b, err := s.FileCopy(f); err != nil || string(b) != string(copyBytes) {
		t.Errorf("copy %q, %v", b, err)
	}
	if _, err := (follow.HTTPStore{Base: srv.URL}).FileCopy(f); err == nil {
		t.Error("a read without the login answered")
	}
	if slices.Contains(asked, "HEAD /api/packages/upstream/helm/temporal-1.8.0.tgz") {
		t.Error("a Helm archive was asked with a HEAD, which Forgejo answers 405")
	}
}
