package kube_test

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// sshServer listens with the host keys and refuses every login; want is
// the first key's type and key.
func sshServer(t *testing.T, keys ...crypto.Signer) (addr, want string) {
	t.Helper()
	cfg := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, ssh.ErrNoAuth }}
	for i, k := range keys {
		s, err := ssh.NewSignerFromKey(k)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			want = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey())))
		}
		cfg.AddHostKey(s)
	}
	return listen(t, func(c net.Conn) { _, _, _, _ = ssh.NewServerConn(c, cfg) }), want
}

// listen serves each connection with serve, then closes it.
func listen(t *testing.T, serve func(net.Conn)) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				serve(c)
			}()
		}
	}()
	return ln.Addr().String()
}

// A scan takes the server's ed25519 key when it offers one, else its RSA
// key, as Forgejo's built-in server offers by default, and answers the two
// fields of a known_hosts line.
func TestAScanTakesTheEd25519KeyBeforeRSA(t *testing.T) {
	_, ed, _ := ed25519.GenerateKey(rand.Reader)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		keys   []crypto.Signer
		prefix string
	}{"both": {[]crypto.Signer{ed, rsaKey}, "ssh-ed25519 "}, "RSA only": {[]crypto.Signer{rsaKey}, "ssh-rsa "}} {
		addr, want := sshServer(t, c.keys...)
		got, err := factoryd.ScanHostKey(context.Background(), addr, 5*time.Second)
		if err != nil || got != want || !strings.HasPrefix(got, c.prefix) || len(strings.Fields(got)) != 2 {
			t.Errorf("%s: %q, %v; want %q", name, got, err, want)
		}
	}
}

// No server, or one that ends the connection before its key, is an error.
func TestAScanWithoutAHostKeyFails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := ln.Addr().String()
	ln.Close()
	if got, err := factoryd.ScanHostKey(context.Background(), closed, time.Second); err == nil || got != "" {
		t.Errorf("no server: %q, %v", got, err)
	}
	silent := listen(t, func(net.Conn) {})
	got, err := factoryd.ScanHostKey(context.Background(), silent, 5*time.Second)
	if err == nil || got != "" || !strings.HasPrefix(err.Error(), "ssh host key scan: no host key\n") {
		t.Errorf("a server that hangs up: %q, %v", got, err)
	}
}
