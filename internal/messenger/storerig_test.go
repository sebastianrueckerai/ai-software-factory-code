package messenger_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
)

// pgStore is the package's emptied store, its seal key set.
func pgStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s := factorydtest.Store(t, "messenger")
	s.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	return s
}
