package factoryd

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// kubeAt is the production client against srv, its token a stub.
func kubeAt(t *testing.T, srv *httptest.Server) *kube.InClusterKube {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldDir := kube.SaDirForTest(dir)
	t.Cleanup(func() { kube.SaDirForTest(oldDir) })
	return &kube.InClusterKube{Host: srv.URL, HTTP: srv.Client()}
}
