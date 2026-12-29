package redact_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

const hex = "3f786850e387550fdab836ed7e6dc881de23001b"

// Every credential shape the factory meets leaves a text masked, a key
// shape inside a longer run taking the whole run, and a configured secret
// of 8 characters or more too.
func TestStringMasksEveryCredential(t *testing.T) {
	chat := "sfc_" + strings.Repeat("aBcD-_", 7) + "a"
	s := redact.New("hunter2-master", "short")
	for in, want := range map[string]string{
		`key hash 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08 blocked`:     `key hash [redacted] blocked`,
		`head 3F786850E387550FDAB836ED7E6DC881DE23001B pushed`:                                  `head [redacted] pushed`,
		`id 3f786850e387550fdab836ed7e6dc881de23001b0 seen`:                                     `id [redacted] seen`,
		`digest sha256:9F86D081884C7D659A2FEAA0C55AD015A3BF4F1B2B0B822CD15D6C15B0F00A08 bad`:    `digest [redacted] bad`,
		`callback /hooks/0123456789abcdef0123456789abcdef01234567 failed`:                       `callback [redacted] failed`,
		`secret wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY rejected`:                              `secret [redacted] rejected`,
		`token sf/aB3dE5gH7jK9mN1pQ3sT5vW7yZ9bC1dE3f rejected`:                                  `token [redacted] rejected`,
		`key Xk9vB2mQ7pL4sT8wZ1cF6hJ3nR5yU0eAgDiK2oPq set`:                                      `key [redacted] set`,
		`key abcdefghijklmnop+qrstuvwxyzABCDEFGH set`:                                           `key [redacted] set`,
		"Authorization: Bearer abc.def":                                                         "Authorization: Bearer [redacted]",
		"Authorization: Basic dXNlcjpwYXNzd29yZA==":                                             "Authorization: Basic [redacted]",
		"clone https://x-access-token:ghp_abc123shortpass@git.example/sf/repo.git failed":       "clone https://[redacted]@git.example/sf/repo.git failed",
		"litellm refused key sk-task-key-1: blocked":                                            "litellm refused key [redacted]: blocked",
		"key Q2xhdWRlIGlz/sk-YW4gYWkgbW9kZWwgdGhhdA set":                                        "key [redacted] set",
		"token eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2ln refused":                               "token [redacted] refused",
		"hetzner token 0123456789abcdefghijABCDEFGHIJ0123456789 refused":                        "hetzner token [redacted] refused",
		"fal key 0b7e3f1a-2c4d-4e5f-8a9b-1c2d3e4f5a6b:0123456789abcdef0123456789abcdef refused": "fal key [redacted]:[redacted] refused",
		"replicate token r8_0123456789abcdefghijABCDEFGHIJ01234 refused":                        "replicate token [redacted] refused",
		"firecrawl key fc-0123456789abcdef0123456789abcdef refused":                             "firecrawl key [redacted] refused",
		"openbao token hvs.CAESIJ0123456789abcdefghijklmnopqrstuvwxyz expired":                  "openbao token hvs.[redacted] expired",
		"key -----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW\nQyNTUxOQAAACD=\n-----END OPENSSH PRIVATE KEY----- rejected": "key [pem redacted] rejected",
		"the master key hunter2-master is in use":         "the master key [redacted] is in use",
		`Authorization: token ` + hex:                     `Authorization: token [redacted]`,
		`curl -H "authorization:token ` + hex + `" x`:     `curl -H "authorization:token [redacted]" x`,
		`{"Authorization": "token ` + hex + `"}`:          `{"Authorization": "token [redacted]"}`,
		`Authorization: token glpat-abcdefghijklmnopqrst`: `Authorization: token [redacted]`,
		"sent " + chat + " twice":                         "sent [redacted] twice",
		"TOKEN_" + chat:                                   "[redacted]",
	} {
		if got := s.String(in); got != want {
			t.Errorf("String(%q) = %q, want %q", in, got, want)
		}
	}
}

// What is no credential stays: commit ids, digests, lowercase paths, a
// package address by its sha256, long identifiers, words in a credential's
// position and a configured value under 8 characters.
func TestStringKeepsWhatIsNoCredential(t *testing.T) {
	s := redact.New("hunter2-master", "short")
	for _, in := range []string{
		`head 3f786850e387550fdab836ed7e6dc881de23001b pushed`,
		`image forgejo.example/sf/ci-runner@sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08 pulled`,
		`internal/factoryd/some_really_long_file_name_here_test.go`,
		`GET /api/v1/repos/sf/demo-app-with-a-long-name/pulls/9/files 404`,
		`fetch https://git.example/api/packages/upstream/generic/go-modules/3f9c1b7d2e4a5068b1c3d5e7f90a2b4c6d8e0f1a2b3c4d5e6f708192a3b4c5d6/go-modules.tar.gz failed`,
		`object sessions/t-825ffe3eb92c/steps/01-plan/9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08/out`,
		`go test ./internal/factoryd/ -run TestWorkingStateCutsOnRuneBoundaries -count=1`,
		`wrote /workspace/repo/web/src/components/ProjectBoardDrawer.tsx`,
		`- [pending] name it TestSizeTripSeesACheckpointQueuedBehindAnAnswer`,
		"missing bearer token",
		"a short secret stays short",
		`model "small" is not allowed for capability classes ["coder"] under policy version 3`,
		`401: authorization: token required`,
		`Authorization: token abc123`,
		`head ` + hex + ` pushed`,
		`the token ` + hex + ` was refused`,
	} {
		if got := s.String(in); got != in {
			t.Errorf("String(%q) = %q, want it unchanged", in, got)
		}
	}
}

// Values masks the configured secrets alone: a key shape and a hash stay
// for the full scrub, and a value under 8 characters is no secret.
func TestValuesMasksOnlyTheConfiguredSecrets(t *testing.T) {
	hash := "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	got := redact.New("hunter2-master", "short").Values("key hunter2-master, hash " + hash + ", sk-abcdefghijklmnop1234, short")
	if want := "key [redacted], hash " + hash + ", sk-abcdefghijklmnop1234, short"; got != want {
		t.Fatalf("Values = %q, want %q", got, want)
	}
}

// A token made while the process runs is masked from its making to its end.
func TestHoldMasksATokenUntilItsRelease(t *testing.T) {
	s := redact.New("hunter2-master")
	release := s.Hold(hex)
	if got := s.String("the token " + hex); got != "the token [redacted]" {
		t.Errorf("while it is held: %q", got)
	}
	release()
	if got := s.String("the commit " + hex + " by hunter2-master"); got != "the commit "+hex+" by [redacted]" {
		t.Errorf("after its release: %q", got)
	}
}
