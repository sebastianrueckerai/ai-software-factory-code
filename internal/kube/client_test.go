package kube_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// client is the pod's client as NewInClusterKube builds it, pointed at the
// fake server by the service address and the service-account mount.
func client(t *testing.T, s *kubetest.Server) *factoryd.InClusterKube {
	t.Helper()
	old := factoryd.SaDirForTest(s.Dir)
	t.Cleanup(func() { factoryd.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", s.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", s.Port)
	k, err := factoryd.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func at(s string) time.Time {
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return v
}

// The client trusts the mount's CA, and reads the token afresh for each
// request: a projected token rotates without a restart.
func TestTheClientUsesTheMountsCAAndReadsTheTokenEachCall(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	ctx := context.Background()
	if k.Host != "https://"+s.Host+":"+s.Port {
		t.Fatalf("Host = %s", k.Host)
	}
	if _, err := k.NamespacesByLabel(ctx, "a", ""); err != nil {
		t.Fatalf("first call: %v", err)
	}
	s.SetToken("rotated")
	if _, err := k.NamespacesByLabel(ctx, "a", ""); err != nil {
		t.Fatalf("call after the rotation: %v", err)
	}
}

func TestTheClientNeedsTheServiceAddress(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	if _, err := factoryd.NewInClusterKube(); err == nil || !strings.Contains(err.Error(), "KUBERNETES_SERVICE_HOST") {
		t.Fatalf("err = %v, want the missing service address named", err)
	}
}

func TestTheClientNeedsACertificateInTheMount(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	dir := t.TempDir()
	old := factoryd.SaDirForTest(dir)
	t.Cleanup(func() { factoryd.SaDirForTest(old) })
	if _, err := factoryd.NewInClusterKube(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no ca.crt: %v, want the missing file", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := factoryd.NewInClusterKube(); err == nil || !strings.Contains(err.Error(), "ca.crt holds no certificates") {
		t.Errorf("a ca.crt without a certificate: %v", err)
	}
}

func TestACallWithoutATokenFileFails(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	if err := os.Remove(filepath.Join(s.Dir, "token")); err != nil {
		t.Fatal(err)
	}
	if _, err := k.NamespacesByLabel(context.Background(), "a", ""); err == nil || !strings.Contains(err.Error(), "kube in-cluster token") {
		t.Fatalf("err = %v, want the token read named", err)
	}
	if len(s.Requests()) != 0 {
		t.Fatalf("requests = %d, want none without a token", len(s.Requests()))
	}
}

// A 409 is ErrAlreadyExists, a 404 ErrNotFound, a 403 ErrForbidden with
// the method, path and body, and any other failure names its status and
// body.
func TestTheAnswersStatusMapsToItsError(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	ctx := context.Background()
	if err := k.CreateNamespace(ctx, "a", nil); err != nil {
		t.Fatal(err)
	}
	if err := k.CreateNamespace(ctx, "a", nil); err != factoryd.ErrAlreadyExists {
		t.Errorf("a second create: %v, want ErrAlreadyExists", err)
	}
	if err := k.DeletePod(ctx, "a", "gone"); err != kernel.ErrNotFound {
		t.Errorf("a missing pod: %v, want ErrNotFound", err)
	}
	s.Fail(kubetest.Status(http.StatusForbidden, `{"reason":"Forbidden"}`))
	err := k.CreateNamespace(ctx, "b", nil)
	if !errors.Is(err, factoryd.ErrForbidden) || !strings.Contains(err.Error(), `POST /api/v1/namespaces: {"reason":"Forbidden"}`) {
		t.Errorf("a refusal: %v, want ErrForbidden with the request and body", err)
	}
	s.Fail(kubetest.Status(http.StatusInternalServerError, "etcd down"))
	if err := k.DeleteNamespace(ctx, "a"); err == nil || err.Error() != "kube DELETE /api/v1/namespaces/a: status 500: etcd down" {
		t.Errorf("a server error: %v", err)
	}
}

func TestAnAnswerThatIsNotItsObjectIsAnError(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	s.Fail(kubetest.Status(http.StatusOK, "<html>proxy</html>"))
	if _, err := k.NamespacesByLabel(context.Background(), "a", ""); err == nil || !strings.HasPrefix(err.Error(), "kube GET /api/v1/namespaces?labelSelector=a: ") {
		t.Fatalf("err = %v, want the undecodable answer named", err)
	}
}

func TestACutAnswerIsAnError(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	s.Fail(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = io.WriteString(w, "abc")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	if _, err := k.NamespacesByLabel(context.Background(), "a", ""); err == nil || !strings.HasPrefix(err.Error(), "kube GET ") {
		t.Fatalf("err = %v, want the cut read named", err)
	}
}

func TestARequestThatCannotBeBuiltFailsBeforeItIsSent(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	ctx := context.Background()
	if err := k.Create(ctx, "/api/v1/namespaces/a/configmaps", map[string]any{"data": make(chan int)}); err == nil {
		t.Error("a body that does not encode was sent")
	}
	if err := k.DeleteNamespace(ctx, "a\x00b"); err == nil {
		t.Error("a path with a control byte was sent")
	}
	if len(s.Requests()) != 0 {
		t.Fatalf("requests = %d, want none", len(s.Requests()))
	}
}

// Without an HTTP client of its own the client uses a default one, which
// knows no cluster CA: the fake server's certificate is refused.
func TestAClientWithoutItsHTTPClientTrustsNoClusterCA(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	k.HTTP = nil
	if _, err := k.NamespacesByLabel(context.Background(), "a", ""); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("err = %v, want the certificate refused", err)
	}
}

// waits swaps kernel.RetryWait for a recorder that waits no time, unless
// wait answers otherwise.
func waits(t *testing.T, wait func(context.Context, time.Duration) error) *[]time.Duration {
	t.Helper()
	old := kernel.RetryWait
	got := &[]time.Duration{}
	kernel.RetryWait = func(ctx context.Context, d time.Duration) error {
		*got = append(*got, d)
		if wait != nil {
			return wait(ctx, d)
		}
		return nil
	}
	t.Cleanup(func() { kernel.RetryWait = old })
	return got
}

// A 429 with a Retry-After of plain digits is sent again after that wait,
// held to 1 to 5 seconds, up to three times; any other 429 is the error.
func TestAThrottledCallWaitsAndIsSentAgain(t *testing.T) {
	ctx := context.Background()
	t.Run("two throttles then the answer", func(t *testing.T) {
		s := kubetest.New(t)
		k := client(t, s)
		w := waits(t, nil)
		s.Fail(kubetest.Throttle("1"), kubetest.Throttle("1"))
		if _, err := k.NamespacesByLabel(ctx, "a", ""); err != nil {
			t.Fatal(err)
		}
		if n := len(s.Requests()); n != 3 || !slices.Equal(*w, []time.Duration{time.Second, time.Second}) {
			t.Fatalf("requests = %d, waits = %v", n, *w)
		}
	})
	t.Run("always throttled stops after four requests", func(t *testing.T) {
		s := kubetest.New(t)
		k := client(t, s)
		w := waits(t, nil)
		s.Fail(kubetest.Throttle("1"), kubetest.Throttle("1"), kubetest.Throttle("1"), kubetest.Throttle("1"))
		_, err := k.NamespacesByLabel(ctx, "a", "")
		if err == nil || !strings.Contains(err.Error(), "status 429") || !strings.Contains(err.Error(), "TooManyRequests") {
			t.Fatalf("err = %v", err)
		}
		if n := len(s.Requests()); n != 4 || len(*w) != 3 {
			t.Fatalf("requests = %d, waits = %v", n, *w)
		}
	})
	t.Run("another failure is not retried", func(t *testing.T) {
		s := kubetest.New(t)
		k := client(t, s)
		w := waits(t, nil)
		s.Fail(kubetest.Status(http.StatusServiceUnavailable, "busy"))
		if _, err := k.NamespacesByLabel(ctx, "a", ""); err == nil || !strings.Contains(err.Error(), "status 503") {
			t.Fatalf("err = %v", err)
		}
		if n := len(s.Requests()); n != 1 || len(*w) != 0 {
			t.Fatalf("requests = %d, waits = %v", n, *w)
		}
	})
	for _, after := range []string{"", "-3", "+3", "1.5"} {
		t.Run("Retry-After "+after+" is not retried", func(t *testing.T) {
			s := kubetest.New(t)
			k := client(t, s)
			w := waits(t, nil)
			s.Fail(kubetest.Throttle(after))
			if _, err := k.NamespacesByLabel(ctx, "a", ""); err == nil || !strings.Contains(err.Error(), "status 429") {
				t.Fatalf("err = %v", err)
			}
			if n := len(s.Requests()); n != 1 || len(*w) != 0 {
				t.Fatalf("requests = %d, waits = %v", n, *w)
			}
		})
	}
	// 99999999999 passes 2^32: a long wait asked is still the cap.
	for after, want := range map[string]time.Duration{"0": time.Second, "30": 5 * time.Second, "99999999999": 5 * time.Second} {
		t.Run("Retry-After "+after+" waits "+want.String(), func(t *testing.T) {
			s := kubetest.New(t)
			k := client(t, s)
			w := waits(t, nil)
			s.Fail(kubetest.Throttle(after))
			if _, err := k.NamespacesByLabel(ctx, "a", ""); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(*w, []time.Duration{want}) {
				t.Fatalf("waits = %v, want %v", *w, want)
			}
		})
	}
	t.Run("the wait's error ends the call", func(t *testing.T) {
		s := kubetest.New(t)
		k := client(t, s)
		waits(t, func(context.Context, time.Duration) error { return context.Canceled })
		s.Fail(kubetest.Throttle("1"))
		if _, err := k.NamespacesByLabel(ctx, "a", ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want the wait's", err)
		}
		if n := len(s.Requests()); n != 1 {
			t.Fatalf("requests = %d, want 1", n)
		}
	})
	t.Run("a retried POST sends the same body", func(t *testing.T) {
		s := kubetest.New(t)
		k := client(t, s)
		waits(t, nil)
		s.Fail(kubetest.Throttle("1"))
		if err := k.CreateNamespace(ctx, "a", map[string]string{"k": "v"}); err != nil {
			t.Fatal(err)
		}
		reqs := s.Requests()
		if len(reqs) != 2 || string(reqs[0].Body) != string(reqs[1].Body) || !strings.Contains(string(reqs[0].Body), `"name":"a"`) {
			t.Fatalf("bodies = %q", []string{string(reqs[0].Body), string(reqs[1].Body)})
		}
	})
	t.Run("every answer's body is closed", func(t *testing.T) {
		s := kubetest.New(t)
		k := client(t, s)
		waits(t, nil)
		ct := &closeCounter{rt: k.HTTP.Transport}
		k.HTTP = &http.Client{Transport: ct}
		s.Fail(kubetest.Throttle("1"), kubetest.Throttle("1"))
		if _, err := k.NamespacesByLabel(ctx, "a", ""); err != nil {
			t.Fatal(err)
		}
		if ct.opened != 3 || ct.closed != 3 {
			t.Fatalf("bodies opened = %d, closed = %d", ct.opened, ct.closed)
		}
	})
}

// closeCounter counts the answer bodies its transport hands out and how
// many of them are closed.
type closeCounter struct {
	rt             http.RoundTripper
	opened, closed int
}

func (c *closeCounter) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := c.rt.RoundTrip(r)
	if err == nil {
		c.opened++
		res.Body = &countedBody{ReadCloser: res.Body, c: c}
	}
	return res, err
}

type countedBody struct {
	io.ReadCloser
	c *closeCounter
}

func (b *countedBody) Close() error {
	b.c.closed++
	return b.ReadCloser.Close()
}

// captureLog sends the standard logger's lines to the returned buffer
// until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	var b bytes.Buffer
	out := log.Writer()
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(out) })
	return &b
}
