package sealed_test

import (
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sealed"
)

var testMaster = []byte("0123456789abcdef0123456789abcdef")

// Sealing is AES-256-GCM with a fresh nonce per value and the row's identity as additional data.
// Two seals of one value differ and both open; a value does not open under another identity,
// label or master key, and what is not a sealed value is ErrSealed, never a plain-text fallback.
func TestSealOpen(t *testing.T) {
	const label = "test-label"
	a, err := sealed.Seal(testMaster, label, "the-token", "row-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := sealed.Seal(testMaster, label, "the-token", "row-a")
	if err != nil {
		t.Fatal(err)
	}
	if a == b || a == "the-token" || b == "the-token" {
		t.Fatalf("two seals of one token are %q and %q: the nonce is not random, or the token is stored in clear", a, b)
	}
	for _, s := range []string{a, b} {
		if got, err := sealed.Open(testMaster, label, s, "row-a"); err != nil || got != "the-token" {
			t.Fatalf("Open(%q) = %q, %v; want the-token", s, got, err)
		}
	}
	other := append([]byte(nil), testMaster...)
	other[len(other)-1] ^= 1
	for name, open := range map[string]func() (string, error){
		"another identity": func() (string, error) { return sealed.Open(testMaster, label, a, "row-b") },
		"another label":    func() (string, error) { return sealed.Open(testMaster, "other-label", a, "row-a") },
		"another master":   func() (string, error) { return sealed.Open(other, label, a, "row-a") },
		"plain text":       func() (string, error) { return sealed.Open(testMaster, label, "the-token", "row-a") },
		"too short":        func() (string, error) { return sealed.Open(testMaster, label, "c2hvcnQ", "row-a") },
	} {
		if got, err := open(); !errors.Is(err, sealed.ErrSealed) || got != "" {
			t.Errorf("%s: Open = %q, %v; want ErrSealed", name, got, err)
		}
	}
}
