package bump

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// answer is a recorded answer of a maker's host.
type answer struct {
	header map[string]string
	body   string
	// token: the host answers 401 with challenge to a request without
	// this bearer token
	token, challenge string
}

// fakeWeb serves recorded answers by "METHOD URL" and records each request
// it was asked.
type fakeWeb struct {
	mu      sync.Mutex
	answers map[string]answer
	asked   []string
}

func (f *fakeWeb) RoundTrip(r *http.Request) (*http.Response, error) {
	key := r.Method + " " + r.URL.String()
	f.mu.Lock()
	f.asked = append(f.asked, key)
	a, ok := f.answers[key]
	f.mu.Unlock()
	res := &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Request: r}
	switch {
	case !ok:
		res.StatusCode, res.Status, a.body = http.StatusNotFound, "404 Not Found", "no recorded answer"
	case a.token != "" && r.Header.Get("Authorization") != "Bearer "+a.token:
		res.StatusCode, res.Status, a.body = http.StatusUnauthorized, "401 Unauthorized", ""
		res.Header.Set("Www-Authenticate", a.challenge)
		a.header = nil
	}
	for k, v := range a.header {
		res.Header.Set(k, v)
	}
	if r.Method == http.MethodHead {
		a.body = ""
	}
	res.Body = io.NopCloser(strings.NewReader(a.body))
	return res, nil
}

func newWeb(answers map[string]answer) (*Web, *fakeWeb) {
	f := &fakeWeb{answers: answers}
	tidy := func(_ context.Context, goMod string) (string, string, error) { return goMod, "", nil }
	return &Web{Client: &http.Client{Transport: f}, Tidy: tidy}, f
}

// recorded is a recorded answer's body from testdata/answers.
func recorded(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "answers", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func gzipped(t *testing.T, s string) string {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if _, err := z.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}
