package agentdoc_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// pgStore is a PGStore on database name of this package, after reset ran on it.
func pgStore(t *testing.T, name, reset string) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, name))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if reset != "" {
		if _, err := s.DB().ExecContext(context.Background(), reset); err != nil {
			t.Fatalf("reset %q: %v", reset, err)
		}
	}
	return s
}

func objectStore(t *testing.T) *objects.S3 {
	t.Helper()
	o := objectstest.New(t)
	return &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey}
}

// runPlugin runs driver under node with the baked plugin and args, env on top of the
// environment, and decodes the line it prints into out.
func runPlugin(t *testing.T, plugin, driver string, out any, env []string, args ...string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	bake := t.TempDir()
	if err := factoryd.AgentDocBake(filepath.Join("..", ".."), bake); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "driver.mjs")
	if err := os.WriteFile(script, []byte(driver), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, append([]string{script, filepath.Join(bake, "plugins", plugin)}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	line, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("node: %v\n%s", err, exit.Stderr)
		}
		t.Fatalf("node: %v", err)
	}
	if err := json.Unmarshal(line, out); err != nil {
		t.Fatalf("the driver's line %q: %v", line, err)
	}
}
