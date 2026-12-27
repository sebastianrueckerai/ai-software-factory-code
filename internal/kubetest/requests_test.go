package kubetest_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// A create's request shows only once its object exists: a rig that ends each
// pod it finds in Requests never puts the pod ahead of its create, which
// would then answer 409.
func TestARequestShowsOnceItsObjectExists(t *testing.T) {
	s := kubetest.New(t)
	client := &kubetest.Server{URL: s.URL, Dir: s.Dir}
	tok, err := os.ReadFile(filepath.Join(s.Dir, "token"))
	if err != nil {
		t.Fatal(err)
	}
	// SetToken holds the server's lock until its write to the pipe is read
	holds := []string{t.TempDir(), t.TempDir()}
	for _, dir := range holds {
		if err := syscall.Mkfifo(filepath.Join(dir, "token"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	go func() {
		for _, dir := range holds {
			s.Dir = dir
			s.SetToken(strings.TrimSpace(string(tok)))
		}
	}()
	time.Sleep(20 * time.Millisecond)
	// The create waits for the lock first, the reader second. The second
	// hold makes them wait so long that the mutex hands itself over in that
	// order, so the reader comes at the create's first unlock. The server
	// trims the path's slashes, which keeps the create from the lock until
	// the reader has looked for the pod.
	code := make(chan int, 1)
	go func() {
		c, _ := call(t, client, "POST", "/api/v1/namespaces/ns/pods"+strings.Repeat("/", 900_000), "application/json", `{"metadata":{"name":"p"}}`)
		code <- c
	}()
	time.Sleep(50 * time.Millisecond)
	exists := make(chan bool, 1)
	go func() {
		for len(s.Requests()) == 0 {
			time.Sleep(time.Millisecond)
		}
		_, ok := s.Object("/api/v1/namespaces/ns/pods/p")
		exists <- ok
	}()
	for _, dir := range holds {
		time.Sleep(20 * time.Millisecond)
		if _, err := os.ReadFile(filepath.Join(dir, "token")); err != nil {
			t.Fatal(err)
		}
	}
	if !<-exists {
		t.Error("the create's request shows before its pod exists")
	}
	if c := <-code; c != 201 {
		t.Errorf("the create answered %d, want 201", c)
	}
}
