package gates_test

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// proofsWorker is the proofs pod's worker: it takes POST /proofs and
// records the bearer and the list.
type proofsWorker struct {
	mu     sync.Mutex
	status int
	proofs int // the status of POST /proofs when not 0
	auth   []string
	lists  []string
}

// newProofsWorker serves the worker and points cfg's posts at it.
func newProofsWorker(t *testing.T, cfg *factoryd.RunnerConfig) *proofsWorker {
	t.Helper()
	w := &proofsWorker{status: http.StatusNoContent}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		w.mu.Lock()
		defer w.mu.Unlock()
		status := w.status
		if req.URL.Path == "/proofs" {
			w.auth = append(w.auth, req.Header.Get("Authorization"))
			w.lists = append(w.lists, string(bytes.TrimSpace(b)))
			if w.proofs != 0 {
				status = w.proofs
			}
		}
		rw.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	cfg.WorkerPort = srv.Listener.Addr().(*net.TCPAddr).Port
	return w
}
