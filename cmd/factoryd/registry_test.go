package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/openbao"
)

// factoryd accepts an image by every version of OpenBao's key, so an image
// signed before a new version still rolls. A version that is no key of the
// signatures' kind is an error, not a version left out.
func TestFactorydReadsEveryVersionOfOpenBaosKey(t *testing.T) {
	versions := map[string]map[string]string{}
	var want []*ecdsa.PublicKey
	for _, v := range []string{"1", "2"} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		versions[v] = map[string]string{"public_key": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))}
		want = append(want, &key.PublicKey)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/auth/kubernetes/login" {
			_, _ = w.Write([]byte(`{"auth":{"client_token":"t","lease_duration":3600}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"keys": versions}})
	}))
	t.Cleanup(srv.Close)
	jwt := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(jwt, []byte("jwt"), 0o600); err != nil {
		t.Fatal(err)
	}
	read := signingKeys(&openbao.Client{BaseURL: srv.URL, AuthRole: "factoryd-images", TokenFile: jwt, HTTP: srv.Client()}, openbao.FactoryImagesKey)
	got, err := read(context.Background())
	if err != nil || len(got) != 2 {
		t.Fatalf("%d keys, %v; want both versions", len(got), err)
	}
	for _, k := range want {
		if !slices.ContainsFunc(got, func(g *ecdsa.PublicKey) bool { return g.Equal(k) }) {
			t.Error("a version of the key is missing")
		}
	}
	versions["3"] = map[string]string{"public_key": "no PEM"}
	if keys, err := read(context.Background()); err == nil {
		t.Errorf("%d keys and no error with a version that does not parse", len(keys))
	}
}

// The manifests lose the old key before the image that reads it does, so a
// factoryd without the variable starts, by OpenBao's key alone.
func TestFactorydStartsWithoutTheOldImagesKey(t *testing.T) {
	t.Setenv("IMAGES_COSIGN_PUB", "")
	if keys := oldImagesKey(); len(keys) != 0 {
		t.Errorf("%d keys without the variable, want none", len(keys))
	}
	pub, err := os.ReadFile("../../k8s/images-cosign.pub")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("IMAGES_COSIGN_PUB", string(pub))
	if keys := oldImagesKey(); len(keys) != 1 {
		t.Errorf("%d keys with it, want the one", len(keys))
	}
}
