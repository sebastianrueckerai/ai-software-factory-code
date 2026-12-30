package openbao_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/openbao"
)

type fakeBao struct {
	mu        sync.Mutex
	calls     []string
	logins    []map[string]string
	signs     []map[string]string
	tokens    []string
	forbidOne bool
	kvAnswer  string
	ended     []string
}

func newFakeBao(t *testing.T) (*fakeBao, *openbao.Client) {
	t.Helper()
	f := &fakeBao{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/ssh-client-signer/public_key":
			io.WriteString(w, "ssh-rsa AAAACAKEY\n")
		case "POST /v1/auth/kubernetes/login":
			f.logins = append(f.logins, body)
			io.WriteString(w, `{"auth":{"client_token":"tok-`+string(rune('0'+len(f.logins)))+`","lease_duration":3600}}`)
		case "POST /v1/ssh-client-signer/sign/factory-agent":
			f.tokens = append(f.tokens, r.Header.Get("X-Vault-Token"))
			if f.forbidOne {
				f.forbidOne = false
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, `{"errors":["permission denied"]}`)
				return
			}
			f.signs = append(f.signs, body)
			io.WriteString(w, `{"data":{"serial_number":"1","signed_key":"ssh-ed25519-cert-v01@openssh.com AAAACERT\n"}}`)
		case "GET /v1/factory/data/forgejo-admin":
			if f.forbidOne {
				f.forbidOne = false
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, `{"errors":["permission denied"]}`)
				return
			}
			io.WriteString(w, f.kvAnswer)
		case "POST /v1/auth/token/create/main-images":
			f.tokens = append(f.tokens, r.Header.Get("X-Vault-Token"))
			io.WriteString(w, `{"auth":{"client_token":"signing-1","lease_duration":4500}}`)
		case "POST /v1/auth/token/revoke-self":
			token := r.Header.Get("X-Vault-Token")
			if slices.Contains(f.ended, token) {
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, `{"errors":["permission denied"]}`)
				return
			}
			f.ended = append(f.ended, token)
			w.WriteHeader(http.StatusNoContent)
		case "GET /v1/transit/keys/factory-images":
			io.WriteString(w, `{"data":{"latest_version":2,"keys":{"1":{"public_key":"PEM-1"},"2":{"public_key":"PEM-2"}}}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte("sa-jwt\n"), 0o600)
	return f, &openbao.Client{BaseURL: srv.URL, AuthRole: "factory-gateway", SSHRole: "factory-agent", TokenFile: tokenFile, HTTP: srv.Client()}
}

// The gateway logs in once with its service account's token under its role,
// signs an agent's key for its principal, ttl and key id, and fetches the
// CA key once; a 403 logs in again once.
func TestOpenBaoSignsWithKubernetesLogin(t *testing.T) {
	f, bao := newFakeBao(t)
	ctx := context.Background()
	for range 2 {
		key, err := bao.CAPublicKey(ctx)
		if err != nil || key != "ssh-rsa AAAACAKEY" {
			t.Fatalf("ca key = %q, %v", key, err)
		}
	}
	cert, err := bao.Sign(ctx, "ssh-ed25519 AAAAPUB agent", "root", 30*time.Minute, "task=t1 resource=5")
	if err != nil || cert != "ssh-ed25519-cert-v01@openssh.com AAAACERT" {
		t.Fatalf("cert = %q, %v", cert, err)
	}
	f.mu.Lock()
	f.forbidOne = true
	f.mu.Unlock()
	if _, err := bao.Sign(ctx, "ssh-ed25519 AAAAPUB agent", "root", 10*time.Minute, "task=t1 resource=5"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.logins) != 2 || f.logins[0]["role"] != "factory-gateway" || f.logins[0]["jwt"] != "sa-jwt" {
		t.Fatalf("logins = %v", f.logins)
	}
	want := map[string]string{"public_key": "ssh-ed25519 AAAAPUB agent", "valid_principals": "root", "cert_type": "user",
		"ttl": "1800s", "key_id": "task=t1 resource=5"}
	for k, v := range want {
		if f.signs[0][k] != v {
			t.Fatalf("sign body %s = %q, want %q", k, f.signs[0][k], v)
		}
	}
	if f.signs[1]["ttl"] != "600s" || strings.Join(f.tokens, ",") != "tok-1,tok-1,tok-2" {
		t.Fatalf("second sign = %v, tokens %v", f.signs[1], f.tokens)
	}
	if n := strings.Count(strings.Join(f.calls, ","), "public_key"); n != 1 {
		t.Fatalf("ca key fetched %d times", n)
	}
}

// KV reads a kv-v2 secret's fields at <mount>/data/<rest>, logged in as the
// client's role. An answer that is not a map of strings is an error that
// never quotes the answer: it may hold the secret.
func TestOpenBaoReadsKV(t *testing.T) {
	f, bao := newFakeBao(t)
	bao.AuthRole = "factoryd"
	f.kvAnswer = `{"data":{"data":{"username":"sebastian","password":"pw"},"metadata":{"version":1}}}`
	ctx := context.Background()
	got, err := bao.KV(ctx, "factory/forgejo-admin")
	if err != nil || len(got) != 2 || got["username"] != "sebastian" || got["password"] != "pw" {
		t.Fatalf("KV = %v, %v", got, err)
	}
	if len(f.logins) != 1 || f.logins[0]["role"] != "factoryd" {
		t.Fatalf("logins %v", f.logins)
	}
	f.kvAnswer = `{"data":{"data":{"username":"sebastian","password":["s3cret-value"]}}}`
	if _, err := bao.KV(ctx, "factory/forgejo-admin"); err == nil || strings.Contains(err.Error(), "s3cret-value") {
		t.Fatalf("err = %v, want an error that does not quote the answer", err)
	}
}

// factoryd makes a signing token with its own login. The token ends itself by
// its own right, and a second end of it, or the end of one that expired, is no
// error. The roller reads the public half of every version of the key.
func TestOpenBaoMakesAndEndsASigningToken(t *testing.T) {
	f, bao := newFakeBao(t)
	bao.AuthRole = "factoryd-images"
	ctx := context.Background()
	token, err := bao.SigningToken(ctx, "main-images")
	if err != nil || token != "signing-1" {
		t.Fatalf("signing token = %q, %v", token, err)
	}
	for range 2 {
		if err := bao.EndToken(ctx, token); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := bao.SigningKeys(ctx, openbao.FactoryImagesKey)
	slices.Sort(keys)
	if err != nil || !slices.Equal(keys, []string{"PEM-1", "PEM-2"}) {
		t.Fatalf("signing keys = %v, %v", keys, err)
	}
	if f.logins[0]["role"] != "factoryd-images" || !slices.Equal(f.tokens, []string{"tok-1"}) || !slices.Equal(f.ended, []string{"signing-1"}) {
		t.Fatalf("logins %v, made with %v, ended %v", f.logins, f.tokens, f.ended)
	}
	bao.BaseURL = "http://127.0.0.1:1"
	if err := bao.EndToken(ctx, token); err == nil {
		t.Fatal("an OpenBao that does not answer ends no token, want an error")
	}
}
