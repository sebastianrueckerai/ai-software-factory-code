// Package registrytest is a fake OCI registry over HTTP for tests: the
// bearer token endpoint with Basic credentials, and manifests and blobs
// under their repository, read with that bearer. Entries are served as
// stored: a body that does not hash to its digest is served as it is, for
// a test of a client that refuses one. A client under test talks to it
// through its real code.
package registrytest

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

const bearerToken = "bearer-tok"

// Registry is one fake registry holding images under the repositories of
// the owner "sf".
type Registry struct {
	URL        string
	User       string
	Password   string
	t          testing.TB
	mu         sync.Mutex
	entries    map[string]string
	tokenReads int
	requests   []Request
	specs      map[string]http.HandlerFunc
	handlers   *http.ServeMux
}

// Request is one request the registry received.
type Request struct {
	Method string
	Path   string // the path as sent, escaped
}

// String is "METHOD path".
func (r Request) String() string { return r.Method + " " + r.Path }

// New starts a registry that the test's end stops. Its credential is
// User "puller" with Password "pull-pw".
func New(t testing.TB) *Registry {
	t.Helper()
	r := &Registry{User: "puller", Password: "pull-pw", t: t, entries: map[string]string{}, handlers: http.NewServeMux()}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	r.URL = srv.URL
	return r
}

// ServeHTTP records the request, then answers it with what Handle set for
// its path, or as the registry does.
func (r *Registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.requests = append(r.requests, Request{Method: req.Method, Path: req.URL.EscapedPath()})
	h, pattern := r.handlers.Handler(req)
	r.mu.Unlock()
	if pattern != "" {
		h.ServeHTTP(w, req)
		return
	}
	r.serve(w, req)
}

// Requests are the requests received so far, the token endpoint's too.
func (r *Registry) Requests() []Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}

// Handle answers the requests that pattern (a net/http ServeMux pattern)
// matches with h, in place of the registry. The request is recorded first.
func (r *Registry) Handle(pattern string, h http.HandlerFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.specs == nil {
		r.specs = map[string]http.HandlerFunc{}
	}
	r.specs[pattern] = h
	r.handlers.HandleFunc(pattern, h)
}

// Unhandle ends what Handle, Fail or FailTimes set for pattern: its
// requests reach the registry again.
func (r *Registry) Unhandle(pattern string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.specs, pattern)
	r.handlers = http.NewServeMux()
	for p, h := range r.specs {
		r.handlers.HandleFunc(p, h)
	}
}

// Fail answers the requests that pattern matches with the status and body.
func (r *Registry) Fail(pattern string, status int, body string) {
	r.Handle(pattern, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body) // a failed write reaches the client as a cut body
	})
}

// FailTimes answers the first n requests that pattern matches with the
// status and body, and the later ones as the registry does.
func (r *Registry) FailTimes(pattern string, n int, status int, body string) {
	var mu sync.Mutex
	r.Handle(pattern, func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		fail := n > 0
		n--
		mu.Unlock()
		if !fail {
			r.serve(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body) // a failed write reaches the client as a cut body
	})
}

// Digest is the sha256 digest of body, as "sha256:<hex>".
func Digest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Put stores body at path, relative to /v2/: "sf/app/manifests/<tag or
// digest>" or "sf/app/blobs/<digest>".
func (r *Registry) Put(path, body string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries[path] = body
}

// PutManifest stores body as repository's manifest under reference and
// answers its digest.
func (r *Registry) PutManifest(repository, reference, body string) string {
	r.Put(repository+"/manifests/"+reference, body)
	return Digest(body)
}

// TokenReads is how many times the token endpoint was asked, refused or
// not.
func (r *Registry) TokenReads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tokenReads
}

// Sign stores what cosign attaches to repository@digest when it signs it
// with key, as Forgejo serves it: the index under the tag sha256-<hex> of
// the digest, the signature manifest, and the bundle, whose DSSE envelope
// signs the in-toto statement of cosign's sign predicate on digest.
func (r *Registry) Sign(key *ecdsa.PrivateKey, repository, digest string) {
	r.t.Helper()
	statement := `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":"` + strings.TrimPrefix(digest, "sha256:") +
		`"},"annotations":{}}],"predicateType":"https://sigstore.dev/cosign/sign/v1","predicate":{}}`
	sum := sha256.Sum256(fmt.Appendf(nil, "DSSEv1 28 application/vnd.in-toto+json %d %s", len(statement), statement))
	sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		r.t.Fatal(err)
	}
	bundle := `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{"publicKey":{"hint":"test"}},` +
		`"dsseEnvelope":{"payload":"` + base64.StdEncoding.EncodeToString([]byte(statement)) + `","payloadType":"application/vnd.in-toto+json",` +
		`"signatures":[{"sig":"` + base64.StdEncoding.EncodeToString(sig) + `"}]}}`
	manifest := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json",` +
		`"layers":[{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","digest":"` + Digest(bundle) + `"}],"subject":{"digest":"` + digest + `"}}`
	index := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json",` +
		`"digest":"` + Digest(manifest) + `","artifactType":"application/vnd.dev.sigstore.bundle.v0.3+json"}]}`
	r.Put(repository+"/manifests/sha256-"+strings.TrimPrefix(digest, "sha256:"), index)
	r.Put(repository+"/manifests/"+Digest(manifest), manifest)
	r.Put(repository+"/blobs/"+Digest(bundle), bundle)
}

func (r *Registry) serve(w http.ResponseWriter, req *http.Request) {
	switch {
	case req.URL.Path == "/v2/token":
		r.mu.Lock()
		r.tokenReads++
		r.mu.Unlock()
		if u, p, ok := req.BasicAuth(); !ok || u != r.User || p != r.Password {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, `{"token":%q}`, bearerToken)
	case strings.HasPrefix(req.URL.Path, "/v2/sf/"):
		if req.Header.Get("Authorization") != "Bearer "+bearerToken {
			// a realm elsewhere: a client that follows it leaves the registry
			w.Header().Set("WWW-Authenticate", `Bearer realm="https://elsewhere.example/v2/token"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !strings.Contains(req.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json") {
			r.t.Errorf("registrytest: accept %q lacks the OCI index", req.Header.Get("Accept"))
		}
		r.mu.Lock()
		body, ok := r.entries[strings.TrimPrefix(req.URL.Path, "/v2/")]
		r.mu.Unlock()
		if !ok {
			http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body)) // a failed write reaches the client as a cut body
	default:
		r.t.Errorf("registrytest: unexpected call %s", req.URL)
		http.NotFound(w, req)
	}
}
