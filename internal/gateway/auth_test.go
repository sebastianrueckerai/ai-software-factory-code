package gateway_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"

	"github.com/golang-jwt/jwt/v5"
)

const testAudience = "factory-gateway"

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
}

func publicJWK(kid string, pub *rsa.PublicKey) jwk {
	return jwk{
		Kty: "RSA",
		Kid: kid,
		Alg: "RS256",
		Use: "sig",
		N:   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
}

type tokenOpts struct {
	key   *rsa.PrivateKey
	kid   string
	iss   string
	aud   any // string or []string
	sub   string
	saUID string // "" = claim absent
	pod   string // the pod the token is bound to; "" = claim absent
	exp   time.Time
	noExp bool
	alg   jwt.SigningMethod
	hmac  []byte
}

// authFixture is one issuer: a TLS JWKS server, its signing key, a rogue key,
// the gateway's own SA token file and CA bundle, and a ready Auth.
type authFixture struct {
	auth     *gateway.Auth
	iss      string
	signKey  *rsa.PrivateKey
	wrongKey *rsa.PrivateKey
	mu       sync.Mutex
	bearers  []string
}

func newAuthFixture(t *testing.T) *authFixture {
	t.Helper()
	signKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	wrongKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &authFixture{signKey: signKey, wrongKey: wrongKey}

	ownToken := "gateway-own-projected-token"
	ownPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(ownPath, []byte(ownToken), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/openid/v1/jwks" {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		f.bearers = append(f.bearers, r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"keys": []jwk{publicJWK("test-key-1", &signKey.PublicKey)},
		})
	}))
	t.Cleanup(srv.Close)
	f.iss = srv.URL

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	caPath := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	f.auth, err = gateway.NewAuth(gateway.AuthOptions{
		Audience:     testAudience,
		FetchBase:    "", // tests fetch the issuer as-is
		OwnTokenPath: ownPath,
		CACertPath:   caPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *authFixture) mint(t *testing.T, mod func(*tokenOpts)) string {
	t.Helper()
	o := tokenOpts{
		key:   f.signKey,
		kid:   "test-key-1",
		iss:   f.iss,
		aud:   testAudience,
		sub:   "system:serviceaccount:factory:task-42",
		saUID: "sa-uid-1",
		exp:   time.Now().Add(time.Hour),
		alg:   jwt.SigningMethodRS256,
	}
	if mod != nil {
		mod(&o)
	}
	return mintToken(t, o)
}

func mintToken(t *testing.T, o tokenOpts) string {
	t.Helper()
	claims := jwt.MapClaims{
		"iss": o.iss,
		"sub": o.sub,
		"iat": time.Now().Unix(),
	}
	if o.aud != nil {
		claims["aud"] = o.aud
	}
	if o.saUID != "" {
		k8s := map[string]any{
			"namespace":      "factory",
			"serviceaccount": map[string]any{"name": "task-42", "uid": o.saUID},
		}
		if o.pod != "" {
			k8s["pod"] = map[string]any{"name": o.pod, "uid": "pod-uid-1"}
		}
		claims["kubernetes.io"] = k8s
	}
	if !o.noExp {
		claims["exp"] = o.exp.Unix()
	}
	tok := jwt.NewWithClaims(o.alg, claims)
	tok.Header["kid"] = o.kid
	var signed string
	var err error
	if o.alg == jwt.SigningMethodHS256 {
		signed, err = tok.SignedString(o.hmac)
	} else {
		signed, err = tok.SignedString(o.key)
	}
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func (f *authFixture) bearersSeen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.bearers...)
}

func bearerRequest(raw string) *http.Request {
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if raw != "" {
		r.Header.Set("Authorization", "Bearer "+raw)
	}
	return r
}

func TestAuthenticate(t *testing.T) {
	f := newAuthFixture(t)

	tests := []struct {
		name    string
		req     *http.Request
		wantID  gateway.Identity
		wantErr string // "" with fails=false means success; "" with fails=true means any error
		fails   bool
	}{
		{
			name: "happy path",
			req:  bearerRequest(f.mint(t, nil)),
			wantID: gateway.Identity{
				Subject:   "system:serviceaccount:factory:task-42",
				Namespace: "factory",
				TaskID:    "42",
				SAUID:     "sa-uid-1",
			},
		},
		{
			// the API server signs the pod a projected token is bound to:
			// a session's worker pod names the session (roadmap 243)
			name: "bound to a session's worker pod",
			req:  bearerRequest(f.mint(t, func(o *tokenOpts) { o.pod = "worker-s-965ff579e0e1" })),
			wantID: gateway.Identity{
				Subject:   "system:serviceaccount:factory:task-42",
				Namespace: "factory",
				TaskID:    "42",
				SAUID:     "sa-uid-1",
				Session:   "s-965ff579e0e1",
			},
		},
		{
			name: "bound to a pod of no session",
			req:  bearerRequest(f.mint(t, func(o *tokenOpts) { o.pod = "repro-965ff579e0e1" })),
			wantID: gateway.Identity{
				Subject:   "system:serviceaccount:factory:task-42",
				Namespace: "factory",
				TaskID:    "42",
				SAUID:     "sa-uid-1",
			},
		},
		{
			name:    "service account uid missing",
			req:     bearerRequest(f.mint(t, func(o *tokenOpts) { o.saUID = "" })),
			wantErr: "uid",
			fails:   true,
		},
		{
			name:    "expired",
			req:     bearerRequest(f.mint(t, func(o *tokenOpts) { o.exp = time.Now().Add(-time.Minute) })),
			wantErr: "expired",
			fails:   true,
		},
		{
			name:    "expiration missing",
			req:     bearerRequest(f.mint(t, func(o *tokenOpts) { o.noExp = true })),
			wantErr: "exp",
			fails:   true,
		},
		{
			name:    "foreign audience",
			req:     bearerRequest(f.mint(t, func(o *tokenOpts) { o.aud = "other-svc" })),
			wantErr: "aud",
			fails:   true,
		},
		{
			name:    "wrong subject shape",
			req:     bearerRequest(f.mint(t, func(o *tokenOpts) { o.sub = "system:serviceaccount:factory:worker-1" })),
			wantErr: "sub",
			fails:   true,
		},
		{
			name: "unknown signing key kid",
			req: bearerRequest(f.mint(t, func(o *tokenOpts) {
				o.key, o.kid = f.wrongKey, "rogue-kid"
			})),
			fails: true,
		},
		{
			name: "signed by rogue key under known kid",
			req: bearerRequest(f.mint(t, func(o *tokenOpts) {
				o.key = f.wrongKey
			})),
			fails: true,
		},
		{
			name: "hs256 confusion attack",
			req: bearerRequest(f.mint(t, func(o *tokenOpts) {
				o.alg = jwt.SigningMethodHS256
				o.hmac = x509.MarshalPKCS1PublicKey(&f.signKey.PublicKey)
			})),
			fails: true,
		},
		{
			name:    "no bearer header",
			req:     bearerRequest(""),
			wantErr: "bearer",
			fails:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := f.auth.Authenticate(tt.req)
			if tt.fails {
				if err == nil {
					t.Fatalf("Authenticate succeeded with %+v, want error", id)
				}
				if tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Authenticate error = %q, want it to contain %q", err.Error(), tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Authenticate: %v", err)
			}
			if id != tt.wantID {
				t.Fatalf("identity = %+v, want %+v", id, tt.wantID)
			}
		})
	}

	bearers := f.bearersSeen()
	if len(bearers) == 0 {
		t.Fatal("JWKS server never fetched")
	}
	for _, b := range bearers {
		if b != "Bearer gateway-own-projected-token" {
			t.Fatalf("JWKS fetch Authorization = %q, want the gateway's own mounted SA token", b)
		}
	}
}

// The in-cluster JWKS fetch verifies against the pod's CA bundle at the API
// Service's address, and an absent bundle fails construction (fail-fast boot).
func TestInClusterAuthNeedsTheCABundle(t *testing.T) {
	if gateway.InClusterCACertPath != "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt" {
		t.Fatalf("InClusterCACertPath = %q, want the mounted serviceaccount CA path", gateway.InClusterCACertPath)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	if got := gateway.InClusterFetchBase(); got != "https://10.96.0.1:443" {
		t.Fatalf("InClusterFetchBase = %q, want the API Service address", got)
	}

	absent := gateway.AuthOptions{Audience: testAudience, FetchBase: gateway.InClusterFetchBase(), CACertPath: filepath.Join(t.TempDir(), "absent.crt")}
	if _, err := gateway.NewAuth(absent); err == nil {
		t.Fatal("absent CA bundle must fail NewAuth, want fail-fast boot")
	}
}
