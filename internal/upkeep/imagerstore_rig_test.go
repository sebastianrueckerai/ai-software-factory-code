package upkeep_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

var imagerstoreCount atomic.Int64

var imagerstoreT0 = time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)

func newImagerstore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.Scratch(t, fmt.Sprintf("imagerstore%d", imagerstoreCount.Add(1))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
