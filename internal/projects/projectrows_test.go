package projects_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The row keeps the sha256 of the webhook secret last set.
func TestHashTokenIsTheSecretsSHA256(t *testing.T) {
	// sha256("abc"), hand-checked against sha256sum
	if got := kernel.HashToken("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("HashToken(abc) = %s", got)
	}
}
