package hcloudtest

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
)

// Intercept puts fn in front of every request that comes after it: fn
// answers it itself, or calls next, which is the project as it was, and may
// change what next answered. It moves URL to the new front; a client made
// before keeps the old address and is not intercepted. The test's end stops
// the front. fn runs outside the project's lock, so it may call back into
// the project's methods.
func (c *Cloud) Intercept(t testing.TB, fn func(w http.ResponseWriter, r *http.Request, next http.Handler)) {
	t.Helper()
	back, err := url.Parse(c.URL)
	if err != nil {
		t.Fatal(err)
	}
	next := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: back.Scheme, Host: back.Host})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fn(w, r, next) }))
	t.Cleanup(front.Close)
	c.URL = front.URL + back.Path
}
