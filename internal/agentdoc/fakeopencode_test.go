package agentdoc_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/opencodetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// TestFakeOpencodeServe is the fake server's body, a no-op in a plain run.
func TestFakeOpencodeServe(t *testing.T) {
	fixture := os.Getenv(opencodetest.Env)
	if fixture == "" {
		t.Skip("the fake server runs only when re-executed")
	}
	os.Exit(opencodetest.Serve(fixture))
}

func fakeCapture(t *testing.T, id string, v policy.Version, day string) ([]agentdoc.Span, agentdoc.Recorded) {
	t.Helper()
	spans, rec, err := runFake(t, id, v, day)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	return spans, rec
}

func captureError(t *testing.T, id string) error {
	t.Helper()
	_, _, err := runFake(t, id, loopPolicy(), "Wed Nov 04 2026")
	return err
}

func runFake(t *testing.T, id string, v policy.Version, day string) ([]agentdoc.Span, agentdoc.Recorded, error) {
	t.Helper()
	fixture, err := filepath.Abs(filepath.Join("testdata", "opencode-serve.sse"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(opencodetest.Env, fixture)
	t.Setenv("FAKE_SERVE_DATE", day)
	t.Setenv("FAKE_SERVE_MODE", "capture")
	t.Setenv("FAKE_SERVE_SCRIPT", "1")
	stub := filepath.Join(t.TempDir(), "opencode-stub")
	self, _ := os.Executable()
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexec "+self+" -test.run '^TestFakeOpencodeServe$'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return factoryd.AgentDocLoop(context.Background(), id, stub, repoBake(t), v)
}

func repoBake(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "opencode")
	if err := factoryd.AgentDocBake(filepath.Join("..", ".."), dir); err != nil {
		t.Fatal(err)
	}
	return dir
}
