// Package objectstest is a fake S3-compatible object store over HTTP for
// tests: path-style buckets, PUT, GET and DELETE of objects, AWS Signature
// Version 4 checked on every request as the real store checks it, and
// scripted faults. A client under test talks to it through its real code.
package objectstest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Store is one fake object store with one bucket.
type Store struct {
	URL       string
	Region    string
	Bucket    string
	AccessKey string
	SecretKey string

	mu       sync.Mutex
	objects  map[string][]byte
	requests []Request
	faults   []Fault
}

// Request is one request the store received, before its fault or answer.
type Request struct {
	Method string
	Key    string // the object key, decoded
	Path   string // the request path as sent, encoded
	Body   []byte
	Header http.Header
	// SignatureErr is the signature check's verdict: nil when it holds.
	SignatureErr error
}

// A Fault answers one request in place of the store.
type Fault func(w http.ResponseWriter, r *http.Request)

// Status answers with the status code and no body.
func Status(code int) Fault {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
}

// Drop closes the connection without an answer.
func Drop() Fault {
	return func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close() // the client sees the dropped connection
		}
	}
}

// Truncate announces a body of ten bytes, sends three and aborts.
func Truncate() Fault {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = io.WriteString(w, "abc") // the client sees the cut body
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
}

// Client is an HTTP client that reaches the store whatever host and port
// its URL names, so a client under test can use an endpoint without a port.
func (s *Store) Client() *http.Client {
	addr := strings.TrimPrefix(s.URL, "http://")
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}}
}

// New starts a store that the test's end stops.
func New(t testing.TB) *Store {
	s := &Store{Region: "fsn1", Bucket: "bucket", AccessKey: "AKIDTEST", SecretKey: "test-secret", objects: map[string][]byte{}}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	// No keep-alives: a session in a synctest bubble cannot carry a
	// connection's idle reader in an IO wait across a bubble wait.
	srv.Config.SetKeepAlivesEnabled(false)
	srv.Start()
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

// Fail answers the next requests with the faults, one each, in order.
func (s *Store) Fail(faults ...Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = append(s.faults, faults...)
}

// Requests are the requests received so far.
func (s *Store) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Object is the stored object's body, and whether it exists.
func (s *Store) Object(key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.objects[key]
	return b, ok
}

// Put stores an object as if a client had.
func (s *Store) Put(key string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = body
}

func (s *Store) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	req := Request{Method: r.Method, Key: key, Path: r.URL.EscapedPath(), Body: body, Header: r.Header.Clone(),
		SignatureErr: Verify(r, body, s.AccessKey, s.SecretKey, s.Region)}
	s.mu.Lock()
	s.requests = append(s.requests, req)
	var fault Fault
	if len(s.faults) > 0 {
		fault, s.faults = s.faults[0], s.faults[1:]
	}
	s.mu.Unlock()
	if fault != nil {
		fault(w, r)
		return
	}
	if req.SignatureErr != nil {
		http.Error(w, "SignatureDoesNotMatch: "+req.SignatureErr.Error(), http.StatusForbidden)
		return
	}
	if bucket != s.Bucket {
		http.Error(w, "NoSuchBucket", http.StatusNotFound)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Method {
	case http.MethodPut:
		s.objects[key] = body
	case http.MethodGet:
		b, ok := s.objects[key]
		if !ok {
			http.Error(w, "NoSuchKey", http.StatusNotFound)
			return
		}
		_, _ = w.Write(b) // a failed write reaches the client as a cut body
	case http.MethodDelete:
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "MethodNotAllowed", http.StatusMethodNotAllowed)
	}
}

// Verify checks the request's AWS Signature Version 4 as S3 does: the
// credential's key and region, the signed headers, the body against
// x-amz-content-sha256, and the signature over the canonical request.
func Verify(r *http.Request, body []byte, accessKey, secretKey, region string) error {
	auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ")
	if !ok {
		return errors.New("no AWS4-HMAC-SHA256 authorization")
	}
	fields := map[string]string{}
	for _, f := range strings.Split(auth, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(f), "=")
		fields[k] = v
	}
	cred := strings.Split(fields["Credential"], "/")
	if len(cred) != 5 || cred[0] != accessKey || cred[2] != region || cred[3] != "s3" || cred[4] != "aws4_request" {
		return fmt.Errorf("credential %q is not %s/<date>/%s/s3/aws4_request", fields["Credential"], accessKey, region)
	}
	amzDate := r.Header.Get("x-amz-date")
	when, err := time.Parse("20060102T150405Z", amzDate)
	if err != nil {
		return fmt.Errorf("x-amz-date %q: %w", amzDate, err)
	}
	if when.Format("20060102") != cred[1] {
		return fmt.Errorf("credential date %s is not the day of x-amz-date %s", cred[1], amzDate)
	}
	sum := sha256.Sum256(body)
	if got := r.Header.Get("x-amz-content-sha256"); got != hex.EncodeToString(sum[:]) {
		return fmt.Errorf("x-amz-content-sha256 %q does not match the body", got)
	}
	names := strings.Split(fields["SignedHeaders"], ";")
	for _, required := range []string{"host", "x-amz-content-sha256", "x-amz-date"} {
		if !slices.Contains(names, required) {
			return fmt.Errorf("signed headers %q leave out %s", fields["SignedHeaders"], required)
		}
	}
	var canonical strings.Builder
	for _, n := range names {
		v := r.Header.Get(n)
		if n == "host" {
			v = r.Host
		}
		fmt.Fprintf(&canonical, "%s:%s\n", n, strings.TrimSpace(v))
	}
	request := strings.Join([]string{r.Method, encodePath(r.URL.Path), r.URL.RawQuery, canonical.String(), fields["SignedHeaders"], hex.EncodeToString(sum[:])}, "\n")
	reqSum := sha256.Sum256([]byte(request))
	toSign := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, strings.Join(cred[1:], "/"), hex.EncodeToString(reqSum[:])}, "\n")
	key := []byte("AWS4" + secretKey)
	for _, part := range []string{cred[1], region, "s3", "aws4_request"} {
		key = mac(key, part)
	}
	if want := hex.EncodeToString(mac(key, toSign)); !hmac.Equal([]byte(want), []byte(fields["Signature"])) {
		return errors.New("the signature does not match the canonical request")
	}
	return nil
}

func mac(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// encodePath percent-encodes every byte but the unreserved characters and
// '/', with capital hex digits, as S3's canonical URI does.
func encodePath(p string) string {
	var b strings.Builder
	for _, c := range []byte(p) {
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte("-._~/", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
