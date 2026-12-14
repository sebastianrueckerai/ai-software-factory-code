package factoryd

import (
	"context"
	"errors"
	"sync"
	"time"
)

// dropWhy is the why of a drop as the tests' answers carry it.
const dropWhy = `"why":"The line at main already declares the function."`

// scriptedChat answers a check-in's conversations in order. Fails makes
// the first calls error before the answers apply; delay holds each call,
// honouring the caller's context, so a session's deadline cuts it; onCall
// runs at each call's start.
type scriptedChat struct {
	answers []CheckinResponse
	calls   int
	got     CheckinRequest
	gots    []CheckinRequest
	aliases []string
	fails   int
	delay   time.Duration
	onCall  func()
}

func (c *scriptedChat) Call(ctx context.Context, _, alias string, in CheckinRequest) (CheckinResponse, error) {
	c.got = in
	c.gots = append(c.gots, in)
	c.aliases = append(c.aliases, alias)
	c.calls++
	if c.onCall != nil {
		c.onCall()
	}
	if c.delay > 0 {
		select {
		case <-time.After(c.delay):
		case <-ctx.Done():
			return CheckinResponse{}, ctx.Err()
		}
	}
	if n := c.calls - c.fails; n < 1 || n > len(c.answers) {
		return CheckinResponse{}, errors.New("provider refused")
	}
	return c.answers[c.calls-c.fails-1], nil
}

type scriptedTools struct{ out map[string]string }

func (t scriptedTools) Tool(_ context.Context, name string, _ map[string]any) (string, bool, error) {
	o, _ := t.out[name]
	return o, false, nil
}

type liveSpy struct {
	Store
	mu   sync.Mutex
	puts []LiveSession
}

func (s *liveSpy) PutLiveSession(ctx context.Context, l LiveSession) error {
	s.mu.Lock()
	s.puts = append(s.puts, l)
	s.mu.Unlock()
	return s.Store.PutLiveSession(ctx, l)
}

// judgmentRepository is the check-in tests' one project.
const judgmentRepository = "sf/ai-software-factory-infra"
