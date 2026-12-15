package projects_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A read token is 64 hex characters whose stored hash is the sha256 of it;
// only the right token matches, and an unset hash matches nothing.
func TestAReadTokenMatchesOnlyItsOwnHash(t *testing.T) {
	token, hash := factoryd.NewReadToken()
	if len(token) != 64 || hash == token || len(hash) != 64 {
		t.Fatalf("token %d chars, hash %q", len(token), hash)
	}
	// sha256("abc"), hand-checked against sha256sum
	if got := kernel.HashToken("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("HashToken(abc) = %s", got)
	}
	if kernel.HashToken(token) != hash {
		t.Fatal("NewReadToken's hash is not HashToken of its token")
	}
	p := kernel.Project{ReadTokenHash: hash}
	if !p.ReadTokenMatches(token) || p.ReadTokenMatches(token+"x") || p.ReadTokenMatches("") || p.ReadTokenMatches(hash) {
		t.Fatal("ReadTokenMatches accepts the wrong token or refuses the right one")
	}
	if (kernel.Project{}).ReadTokenMatches("") {
		t.Fatal("an unset hash matches the empty token")
	}
}
