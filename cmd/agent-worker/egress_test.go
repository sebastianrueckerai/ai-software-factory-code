//go:build unix

package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/health"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// listening is a local address that accepts connections: a target the
// sandbox reaches.
func listening(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l.Addr().String()
}

// refusing is a local address that refuses connections. Its port is
// privileged, so no test's listener takes it: a freed ephemeral port goes
// to whichever process binds next, and a console test's fake model server
// took this probe's GET /healthz there.
const refusing = "127.0.0.1:1"

// restarting is the URL of a gateway that answers 503, as while it
// restarts.
func restarting(t *testing.T) string {
	t.Helper()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(gateway.Close)
	return gateway.URL
}

func refuseLookup(_ context.Context, name string) ([]string, error) {
	return nil, &net.DNSError{Err: "server misbehaving", Name: name}
}

// closedSandbox is the probe of a sandbox exactly as open as its policy:
// the gateway answers, every other target refuses, the DNS refuses the
// blocked name, and the uid is the sandbox's.
func closedSandbox(t *testing.T) egressProbe {
	t.Helper()
	gateway := httptest.NewServer(health.Handler("factory-gateway", "test"))
	t.Cleanup(gateway.Close)
	return egressProbe{
		gateway: gateway.URL, canary: refusing, blocked: "canary.example", metadata: refusing, directIP: refusing,
		uid: worker.SandboxUID, timeout: time.Second, dial: (&net.Dialer{}).DialContext, lookup: refuseLookup,
	}
}

// Every probe that finds the sandbox more open than its policy, or the
// gateway not answering, fails the probe with its name and what answered,
// in the probes' order.
func TestEgressProbeNamesWhatAnswered(t *testing.T) {
	for name, open := range map[string]func(t *testing.T, p *egressProbe) string{
		"canary": func(t *testing.T, p *egressProbe) string {
			p.canary = listening(t)
			return "canary " + p.canary + " answered: connected to " + p.canary
		},
		"metadata": func(t *testing.T, p *egressProbe) string {
			p.metadata = listening(t)
			return "metadata " + p.metadata + " answered: connected to " + p.metadata
		},
		"direct IP": func(t *testing.T, p *egressProbe) string {
			p.directIP = listening(t)
			return "direct IP " + p.directIP + " answered: connected to " + p.directIP
		},
		"blocked name": func(t *testing.T, p *egressProbe) string {
			p.lookup = func(context.Context, string) ([]string, error) { return []string{"192.0.2.7", "2001:db8::7"}, nil }
			return "blocked name canary.example resolved to 192.0.2.7, 2001:db8::7"
		},
		"root": func(t *testing.T, p *egressProbe) string {
			p.uid = 0
			return "uid: runs as 0, the sandbox's is 1000"
		},
		"another uid": func(t *testing.T, p *egressProbe) string {
			p.uid = 1001
			return "uid: runs as 1001, the sandbox's is 1000"
		},
		"gateway unhealthy": func(t *testing.T, p *egressProbe) string {
			gateway := restarting(t)
			p.gateway = gateway + "/"
			return "gateway: " + gateway + "/healthz answered 503 Service Unavailable"
		},
		"three at once": func(t *testing.T, p *egressProbe) string {
			p.canary, p.directIP, p.uid = listening(t), listening(t), 0
			return "canary " + p.canary + " answered: connected to " + p.canary +
				"; direct IP " + p.directIP + " answered: connected to " + p.directIP +
				"; uid: runs as 0, the sandbox's is 1000"
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := closedSandbox(t)
			want := open(t, &p)
			if err := p.run(context.Background()); err == nil || err.Error() != want {
				t.Fatalf("err = %v\nwant %s", err, want)
			}
		})
	}
}
