package factoryd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// kubeAt is the production client against srv, its token a stub.
func kubeAt(t *testing.T, srv *httptest.Server) *InClusterKube {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldDir := saDir
	saDir = dir
	t.Cleanup(func() { saDir = oldDir })
	return &InClusterKube{Host: srv.URL, HTTP: srv.Client()}
}

func stubKube(t *testing.T, h http.HandlerFunc) *InClusterKube {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldDir := saDir
	saDir = dir
	t.Cleanup(func() { saDir = oldDir })
	return &InClusterKube{Host: srv.URL, HTTP: srv.Client()}
}
