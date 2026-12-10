package registrytest_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registrytest"
)

func get(t *testing.T, url string, header map[string]string, user, pass string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

func TestTheTokenEndpointChecksTheBasicCredentialAndCounts(t *testing.T) {
	r := registrytest.New(t)
	if code, body, _ := get(t, r.URL+"/v2/token", nil, "puller", "pull-pw"); code != 200 || body != `{"token":"bearer-tok"}` {
		t.Fatalf("right credential: %d %s", code, body)
	}
	if code, _, _ := get(t, r.URL+"/v2/token", nil, "puller", "wrong"); code != 401 {
		t.Fatalf("wrong password: %d, want 401", code)
	}
	if code, _, _ := get(t, r.URL+"/v2/token", nil, "", ""); code != 401 {
		t.Fatalf("no credential: %d, want 401", code)
	}
	if n := r.TokenReads(); n != 3 {
		t.Fatalf("%d token reads, want 3", n)
	}
}

func TestAnEntryNeedsTheBearerAndIsServedAsStored(t *testing.T) {
	r := registrytest.New(t)
	// sha256("abc"), hand-checked against sha256sum
	if digest := r.PutManifest("sf/app", "v1", "abc"); digest != "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("digest %s", digest)
	}
	r.Put("sf/app/blobs/sha256:aa", "blob")
	accept := map[string]string{"Accept": "application/vnd.oci.image.index.v1+json"}
	url := r.URL + "/v2/sf/app/manifests/v1"

	code, _, h := get(t, url, accept, "", "")
	if code != 401 || !strings.Contains(h.Get("WWW-Authenticate"), "elsewhere.example") {
		t.Fatalf("no bearer: %d %v, want 401 naming a realm elsewhere", code, h)
	}
	bearer := map[string]string{"Authorization": "Bearer bearer-tok", "Accept": accept["Accept"]}
	if code, body, _ := get(t, url, bearer, "", ""); code != 200 || body != "abc" {
		t.Fatalf("manifest: %d %s", code, body)
	}
	if code, body, _ := get(t, r.URL+"/v2/sf/app/blobs/sha256:aa", bearer, "", ""); code != 200 || body != "blob" {
		t.Fatalf("blob: %d %s", code, body)
	}
	if code, body, _ := get(t, r.URL+"/v2/sf/app/manifests/v2", bearer, "", ""); code != 404 || !strings.Contains(body, "MANIFEST_UNKNOWN") {
		t.Fatalf("unknown tag: %d %s", code, body)
	}
}

func TestSignStoresTheIndexTheManifestAndABundleSignedByTheKey(t *testing.T) {
	r := registrytest.New(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	r.Sign(key, "sf/app", digest)
	bearer := map[string]string{"Authorization": "Bearer bearer-tok", "Accept": "application/vnd.oci.image.index.v1+json"}

	_, body, _ := get(t, r.URL+"/v2/sf/app/manifests/sha256-"+strings.Repeat("a", 64), bearer, "", "")
	var index struct {
		Manifests []struct{ Digest, ArtifactType string }
	}
	if err := json.Unmarshal([]byte(body), &index); err != nil || len(index.Manifests) != 1 {
		t.Fatalf("index %s: %v", body, err)
	}
	_, body, _ = get(t, r.URL+"/v2/sf/app/manifests/"+index.Manifests[0].Digest, bearer, "", "")
	var manifest struct {
		Layers  []struct{ Digest string }
		Subject struct{ Digest string }
	}
	if err := json.Unmarshal([]byte(body), &manifest); err != nil || len(manifest.Layers) != 1 || manifest.Subject.Digest != digest {
		t.Fatalf("manifest %s: %v", body, err)
	}
	_, body, _ = get(t, r.URL+"/v2/sf/app/blobs/"+manifest.Layers[0].Digest, bearer, "", "")
	if registrytest.Digest(body) != manifest.Layers[0].Digest {
		t.Fatalf("the bundle does not hash to its digest")
	}
	var bundle struct {
		Envelope struct {
			Payload    string
			Signatures []struct{ Sig string }
		} `json:"dsseEnvelope"`
	}
	if err := json.Unmarshal([]byte(body), &bundle); err != nil || len(bundle.Envelope.Signatures) != 1 {
		t.Fatalf("bundle %s: %v", body, err)
	}
	statement, _ := base64.StdEncoding.DecodeString(bundle.Envelope.Payload)
	if !strings.Contains(string(statement), `"sha256":"`+strings.Repeat("a", 64)+`"`) {
		t.Fatalf("the statement names another image: %s", statement)
	}
}
