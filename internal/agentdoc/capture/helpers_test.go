package capture_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
)

func objectStore(t *testing.T) *objects.S3 {
	t.Helper()
	o := objectstest.New(t)
	return &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey}
}
