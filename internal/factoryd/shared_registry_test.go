package factoryd

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sha256Of(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// An index as main CI's dind pushes it: the linux/amd64 image and its
// provenance attestation.
const (
	testImageManifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"digest":"sha256:c0"},"layers":[]}`
	testIndexTemplate = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:ATT","platform":{"architecture":"unknown","os":"unknown"},` +
		`"annotations":{"vnd.docker.reference.type":"attestation-manifest"}},` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"IMG","platform":{"architecture":"amd64","os":"linux"}}]}`
)

func testRegistry(t *testing.T, manifests map[string]string) (*Registry, *int) {
	t.Helper()
	tokens := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/token":
			tokens++
			if u, p, ok := r.BasicAuth(); !ok || u != "puller" || p != "pull-pw" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"token":"bearer-tok"}`))
		case strings.HasPrefix(r.URL.Path, "/v2/sf/"):
			if r.Header.Get("Authorization") != "Bearer bearer-tok" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="https://elsewhere.example/v2/token"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if !strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json") {
				t.Errorf("accept %q", r.Header.Get("Accept"))
			}
			body, ok := manifests[strings.TrimPrefix(r.URL.Path, "/v2/")]
			if !ok {
				http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, http.StatusNotFound)
				return
			}
			w.Write([]byte(body))
		default:
			t.Errorf("unexpected call %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return &Registry{BaseURL: srv.URL, User: "puller", Password: "pull-pw"}, &tokens
}

// testCosignKey signs the images the roller's tests publish, as main CI's
// key signs them.
var testCosignKey, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)

// cosignSigned is what cosign attaches to repository@digest when it signs
// it with key, as registry entries: the index under the referrers tag,
// the signature manifest, and the bundle, whose DSSE envelope signs the
// in-toto statement of cosign's sign predicate on digest.
func cosignSigned(key *ecdsa.PrivateKey, repository, digest string) map[string]string {
	statement := `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"` + strings.TrimPrefix(digest, "sha256:") +
		`"},"annotations":{}}],"predicateType":"https://sigstore.dev/cosign/sign/v1","predicate":{}}`
	sum := sha256.Sum256(fmt.Appendf(nil, "DSSEv1 28 application/vnd.in-toto+json %d %s", len(statement), statement))
	sig, _ := ecdsa.SignASN1(rand.Reader, key, sum[:])
	bundle := `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{"publicKey":{"hint":"test"}},` +
		`"dsseEnvelope":{"payload":"` + base64.StdEncoding.EncodeToString([]byte(statement)) + `","payloadType":"application/vnd.in-toto+json",` +
		`"signatures":[{"sig":"` + base64.StdEncoding.EncodeToString(sig) + `"}]}}`
	manifest := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json",` +
		`"layers":[{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","digest":"` + sha256Of(bundle) + `"}],"subject":{"digest":"` + digest + `"}}`
	index := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json",` +
		`"digest":"` + sha256Of(manifest) + `","artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json"}]}`
	return map[string]string{
		repository + "/manifests/sha256-" + strings.TrimPrefix(digest, "sha256:"): index,
		repository + "/manifests/" + sha256Of(manifest):                           manifest,
		repository + "/blobs/" + sha256Of(bundle):                                 bundle,
	}
}
