package agentdoc_test

import (
	"context"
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

func objectStore(t *testing.T) (*objects.S3, *objectstest.Store) {
	t.Helper()
	o := objectstest.New(t)
	return &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey}, o
}
