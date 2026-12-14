package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type oneProject struct{ repository string }

func (o oneProject) Projects(context.Context) ([]kernel.Project, error) {
	return []kernel.Project{{Name: "demo", Repository: o.repository, File: true, Objects: policy.ObjectsSeed}}, nil
}

// pollerOnADownForge is a poller whose forge refuses every connection: every tick fails, and the repository still ages.
func pollerOnADownForge(t *testing.T) *factoryd.ChainPoller {
	t.Helper()
	return &factoryd.ChainPoller{
		Forgejo:  &forge.Forgejo{BaseURL: "http://127.0.0.1:1"},
		Store:    pgStore(t, ""),
		Projects: oneProject{"sf/demo"},
		Policy:   func() policy.Version { return policy.Version{} },
		Poll:     time.Hour,
	}
}

// The age is computed at each export: a poller that stopped reads older at every collection.
func TestThePollAgeGaugeGrowsWhileThePollerIsDead(t *testing.T) {
	p := pollerOnADownForge(t)
	m, reader := meter(t)
	if err := p.RegisterPollAge(m); err != nil {
		t.Fatal(err)
	}
	if err := p.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := values(t, reader, "factory.chain.poll_age")
	if len(first) != 1 {
		t.Fatalf("poll ages %v, want the one repository", first)
	}
	a1, ok := first["repository=sf/demo"]
	if !ok || a1 < 0 || a1 > 1 {
		t.Fatalf("age right after a tick = %v, want about 0 for sf/demo", first)
	}
	time.Sleep(200 * time.Millisecond)
	a2 := values(t, reader, "factory.chain.poll_age")["repository=sf/demo"]
	if a2 < a1+0.2 {
		t.Fatalf("age %v after 200ms of silence, want at least %v", a2, a1+0.2)
	}
}

// A poller whose run ended reports no age: another factoryd runs the poll.
func TestAStoppedPollerReportsNoPollAge(t *testing.T) {
	p := pollerOnADownForge(t)
	m, reader := meter(t)
	if err := p.RegisterPollAge(m); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	for deadline := time.Now().Add(5 * time.Second); len(values(t, reader, "factory.chain.poll_age")) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the running poller reported no age")
		}
	}
	cancel()
	<-done
	if got := values(t, reader, "factory.chain.poll_age"); len(got) != 0 {
		t.Fatalf("poll ages %v after the poller stopped, want none", got)
	}
}
