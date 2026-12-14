package session_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/opencodetest"
)

// TestFakeOpencodeServe is the fake server's body, a no-op in a plain run.
func TestFakeOpencodeServe(t *testing.T) {
	fixture := os.Getenv(opencodetest.Env)
	if fixture == "" {
		t.Skip("the fake server runs only when re-executed")
	}
	os.Exit(opencodetest.Serve(fixture))
}

// fakeOpencode is the opencode adapter over the fake serve binary; mode picks
// the server's behaviour ("" replays the fixture).
func fakeOpencode(t *testing.T, mode string) (*factoryd.Opencode, string) {
	t.Helper()
	fixture, err := filepath.Abs(filepath.Join("testdata", "opencode-serve.sse"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(opencodetest.Env, fixture)
	t.Setenv("FAKE_SERVE_MODE", mode)
	dir := t.TempDir()
	stub := filepath.Join(t.TempDir(), "opencode-stub")
	self, _ := os.Executable()
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexec "+self+" -test.run '^TestFakeOpencodeServe$'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("jwt"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &factoryd.Opencode{
		Binary: stub, WorkDir: dir, GatewayURL: "http://127.0.0.1:1", TokenFile: tokenFile,
		Model: "factory/factory-main", Budget: factoryd.TokenBudget{AnswerTokens: 8000, HeadroomTokens: 2000}, Steps: 200,
	}, dir
}
