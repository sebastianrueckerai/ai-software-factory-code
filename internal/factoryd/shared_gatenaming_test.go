package factoryd

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Naming and claims helpers of other parts tests, moved unchanged from the deleted gates test files.
// gitFixture is a repository whose main defines Sym at a.go:3 and whose
// branch head adds a call at b.go:2 and onlyHead's declaration at b.go:3.
func gitFixture(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if _, err := git(ctx, dir, "", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q", "-b", "main")
	write("a.go", "package a\n\nfunc Sym() {}\n")
	run("add", ".")
	run("commit", "-q", "-m", "main")
	run("checkout", "-q", "-b", "head")
	write("b.go", "package a\nvar _ = Sym\nvar onlyHead = 0\n")
	run("add", ".")
	run("commit", "-q", "-m", "head")
	return dir
}

// nameAsk is the user message of the naming call i, counted from 1.
func nameAsk(t *testing.T, ll *fakeLiteLLM, i int) string {
	t.Helper()
	if len(ll.chats) < i {
		t.Fatalf("call %d never came; %d did", i, len(ll.chats))
	}
	return userMessage(ll.chats[i-1])
}

func nameVersion() policy.Version {
	return policy.Version{Tree: policy.Tree{Document: policy.Document{
		Limits: policy.Limits{SupervisorTimeout: 6 * time.Minute}}}}
}

func newSignalNameStore(s NameStore) *signalNameStore {
	return &signalNameStore{NameStore: s, named: make(chan struct{}, 4), hold: make(chan struct{})}
}

// signalNameStore tells when a plan's name is stored, so a test waits for
// naming that runs off the filing's path. Its first OpenPlanNames waits
// for hold, which the test closes once the filing has returned: naming on
// the filing's path never reaches that, waits out holdWait and sets
// heldTooLong.
type signalNameStore struct {
	NameStore
	named       chan struct{}
	hold        chan struct{}
	once        sync.Once
	heldTooLong atomic.Bool
}

func (s *signalNameStore) OpenPlanNames(ctx context.Context, projectID, excludeID string) ([]string, error) {
	s.once.Do(func() {
		select {
		case <-s.hold:
		case <-time.After(holdWait):
			s.heldTooLong.Store(true)
		}
	})
	return s.NameStore.OpenPlanNames(ctx, projectID, excludeID)
}

func (s *signalNameStore) SetPlanName(ctx context.Context, id, name string) error {
	// a database write fails on a dead context, as ExecContext does
	err := ctx.Err()
	if err == nil {
		err = s.NameStore.SetPlanName(ctx, id, name)
	}
	s.named <- struct{}{}
	return err
}

// released lets the held naming go and waits for the name; it fails when
// the naming had to wait out the hold, as naming on the filing's path
// does.

// released lets the held naming go and waits for the name; it fails when
// the naming had to wait out the hold, as naming on the filing's path
// does.
func (s *signalNameStore) released(t *testing.T) {
	t.Helper()
	close(s.hold)
	select {
	case <-s.named:
	case <-time.After(10 * time.Second):
		t.Fatal("the plan was not named in 10s")
	}
	if s.heldTooLong.Load() {
		t.Fatal("naming ran before the filing returned")
	}
}

const holdWait = 3 * time.Second
