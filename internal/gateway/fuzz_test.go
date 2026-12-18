package gateway_test

import (
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
)

func FuzzParseProviderReset(f *testing.F) {
	f.Add("X-RateLimit-Reset", "2026-03-01T10:00:00Z", `{"error":{"message":"limit reached, reset at 2026-03-01 10:00:00"}}`)
	f.Add("Retry-After", "Sun, 01 Mar 2026 10:00:00 GMT", "")
	f.Add("Retry-After", "120", "reset time: 2026-03-01T10:00:00+08:00")
	f.Fuzz(func(t *testing.T, name, value, body string) {
		h := http.Header{}
		h.Add(name, value)
		gateway.ParseProviderReset(h, []byte(body), nil)
	})
}
