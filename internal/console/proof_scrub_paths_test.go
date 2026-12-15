package console

import (
	"errors"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

const ()

// A Forgejo token is 40 hex characters, which the generic rules keep as a
// commit id: only the boot secrets the Config carries mask it.
func TestErrTextMasksTheConfiguredSecret(t *testing.T) {
	const secret = "0123456789abcdef0123456789abcdef01234567"
	r := newRig(t)
	cfg := r.c.cfg
	if got := errText(errors.New("forgejo said " + secret)); !strings.Contains(got, secret) {
		t.Fatalf("the default scrubber already masks the commit-id-shaped %q: %q", secret, got)
	}
	cfg.Scrub = redact.New(secret)
	if _, err := New(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { scrubber.Store(redact.New()) })
	got := errText(errors.New("forgejo said " + secret))
	if strings.Contains(got, secret) || got != "forgejo said [redacted]" {
		t.Errorf("errText = %q, want the configured secret masked", got)
	}
}

// reason is Forgejo's JSON message when there is one, else the status
// text, and never the raw body.
func TestAPIErrorReasonNeverShowsTheRawBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"a JSON message", 409, `{"message":"the branch is protected"}`, "the branch is protected"},
		{"an empty body", 502, ``, "502 Bad Gateway"},
		{"an HTML page", 502, `<html><body>upstream sent https://bob:hunter2@git.example/x</body></html>`, "502 Bad Gateway"},
		{"JSON without a message", 500, `{"errors":["x"]}`, "500 Internal Server Error"},
		{"a status with no text", 599, `nope`, "599"},
	} {
		got := (&apiError{method: "GET", path: "/x", status: tc.status, body: []byte(tc.body)}).reason()
		if got != tc.want {
			t.Errorf("%s: reason = %q, want %q", tc.name, got, tc.want)
		}
	}
}
