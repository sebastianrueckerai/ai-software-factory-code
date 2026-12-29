// Package redact is the factory's one scrubber for text that leaves a
// process: audit log records, git errors, the gate supervisor's bundle,
// the session record.
package redact

import (
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Scrubber replaces PEM blocks, the configured secrets, URL userinfo,
// bearer and basic credentials, Forgejo's "Authorization: token" value, JWTs, sk- keys, chat tokens and any run of 32 or more
// key characters that holds a digit, a + or an = and is not a commit id, a
// sha256 digest or a lowercase path with a marker.
type Scrubber struct {
	mu      sync.RWMutex
	secrets []string
}

var (
	pemBlock   = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]+-----.*?-----END [A-Z ]+-----`)
	userinfo   = regexp.MustCompile(`(\w+://)[^/\s@]+@`)
	credential = regexp.MustCompile(`(?i)\b(bearer|basic)\s+([^\s"',;]+)`)
	// forgejoToken is Forgejo's own scheme, "Authorization: token <value>",
	// in a header, quoted, as JSON or a dict, or as Go prints a header map:
	// the value is a bare 40-hex run, which the 32-character rule keeps as
	// a commit id. Only a value of 20 token characters or more is one.
	forgejoToken = regexp.MustCompile(`(?i)\b(authorization["']?\s*[:=]\s*[\["']*\s*token)\s+[A-Za-z0-9._~+/=-]{20,}`)
	// shortWord is a credential position holding a word ("missing bearer
	// token"), not a credential
	shortWord = regexp.MustCompile(`^[A-Za-z]{1,7}$`)
	keyLike   = regexp.MustCompile(`\beyJ[\w-]+\.[\w-]+\.[\w-]*|\bsk-[\w-]{6,}|` + ChatToken.String())
	longRun   = regexp.MustCompile(`(?:sha256:)?[\w+/=-]{32,}`)
	// gitSHA and digest are what the 32-character rule keeps: a commit id,
	// an image or blob digest
	gitSHA    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digest    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	lowerPath = regexp.MustCompile(`^[a-z0-9/_-]+$`)
	// sha256Hex is a path segment that addresses content by its sha256,
	// as the store's packages do
	sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// minSecret keeps a short configured value from redacting common words.
const minSecret = 8

// New is a scrubber for secrets besides the generic rules; values shorter
// than 8 characters are ignored.
func New(secrets ...string) *Scrubber {
	s := &Scrubber{}
	for _, v := range secrets {
		if len(v) >= minSecret {
			s.secrets = append(s.secrets, v)
		}
	}
	return s
}

// Hold masks secret as well, a token made while the process runs, until release.
func (s *Scrubber) Hold(secret string) (release func()) {
	if s == nil || len(secret) < minSecret {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secrets = append(s.secrets, secret)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if i := slices.Index(s.secrets, secret); i >= 0 {
			s.secrets = slices.Delete(slices.Clone(s.secrets), i, i+1)
		}
	}
}

// String is v with every rule applied; a nil scrubber applies the rules
// with no configured secret.
func (s *Scrubber) String(v string) string {
	v = s.Values(pemBlock.ReplaceAllString(v, "[pem redacted]"))
	v = userinfo.ReplaceAllString(v, "${1}[redacted]@")
	v = credential.ReplaceAllStringFunc(v, func(m string) string {
		p := credential.FindStringSubmatch(m)
		if shortWord.MatchString(p[2]) {
			return m
		}
		return p[1] + " [redacted]"
	})
	v = forgejoToken.ReplaceAllString(v, "$1 [redacted]")
	// a run that holds a key shape goes whole, so no part of the key stays
	v = longRun.ReplaceAllStringFunc(v, func(m string) string {
		if keyLike.MatchString(m) {
			return "[redacted]"
		}
		return m
	})
	v = keyLike.ReplaceAllString(v, "[redacted]")
	return longRun.ReplaceAllStringFunc(v, func(m string) string {
		// a long identifier or a path holds none of the three; a random key
		// of 32 characters almost always does
		if !strings.ContainsAny(strings.TrimPrefix(m, "sha256:"), "0123456789+=") || gitSHA.MatchString(m) || digest.MatchString(m) || repoPath(m) {
			return m
		}
		return "[redacted]"
	})
}

// Values is v with the configured secrets masked and no other rule
// applied: for text that a full scrub judges later, whose hashes must stay
// until then.
func (s *Scrubber) Values(v string) string {
	if s == nil {
		return v
	}
	s.mu.RLock()
	secrets := s.secrets
	s.mu.RUnlock()
	for _, secret := range secrets {
		v = strings.ReplaceAll(v, secret, "[redacted]")
	}
	return v
}

// repoPath is a run that is a lowercase path, every long segment of it
// words joined by - or _, or a sha256 address: a repository, file or URL
// path, not a key. The store addresses a package by the sha256 of its
// lockfile, so without that segment the scrubber cut the whole URL of
// every module fetch out of a build error.
func repoPath(run string) bool {
	if !strings.Contains(run, "/") || !lowerPath.MatchString(run) {
		return false
	}
	for _, seg := range strings.Split(run, "/") {
		if len(seg) >= 32 && !strings.ContainsAny(seg, "-_") && !sha256Hex.MatchString(seg) {
			return false
		}
	}
	return true
}
