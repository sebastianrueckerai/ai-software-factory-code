package gateway_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
)

type memAudit struct {
	mu   sync.Mutex
	rows []gateway.AuditRow
}

func (a *memAudit) InsertAudit(_ context.Context, row gateway.AuditRow) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows = append(a.rows, row)
	return nil
}

// The guard resolves a name once and dials the address it checked. A non-public address, one
// of a mixed answer or an IP literal (checked without a lookup) is refused before any dial,
// the host, the address and the rule named, and the refusal is audited.
func TestEgressGuard(t *testing.T) {
	for _, tc := range []struct {
		addr     string
		ips      []string // nil: the address is a literal, no lookup
		rule     string   // "" passes
		wantDial string
	}{
		{"evil.example:443", []string{"127.0.0.1"}, "loopback (127/8, ::1)", ""},
		{"evil.example:443", []string{"10.0.0.5"}, "private (10/8, 172.16/12, 192.168/16, fc00::/7)", ""},
		{"evil.example:443", []string{"fd12:3456:789a::1"}, "private (10/8, 172.16/12, 192.168/16, fc00::/7)", ""},
		{"evil.example:443", []string{"169.254.169.254"}, "the metadata address 169.254.169.254", ""},
		{"evil.example:443", []string{"fd00:ec2::254"}, "the metadata address fd00:ec2::254", ""},
		{"evil.example:443", []string{"fe80::1"}, "link-local (169.254/16, fe80::/10)", ""},
		{"evil.example:443", []string{"100.64.0.7"}, "CGNAT (100.64/10)", ""},
		{"evil.example:443", []string{"0.0.0.0"}, "unspecified (0.0.0.0, ::)", ""},
		{"evil.example:443", []string{"224.0.0.5"}, "multicast (224/4, ff00::/8)", ""},
		{"evil.example:443", []string{"192.0.2.10", "169.254.169.254"}, "the metadata address 169.254.169.254", ""},
		{"[fd00:ec2::254]:443", nil, "the metadata address fd00:ec2::254", ""},
		{"10.0.0.5:8080", nil, "private (10/8, 172.16/12, 192.168/16, fc00::/7)", ""},
		{"provider.example:443", []string{"192.0.2.10"}, "", "192.0.2.10:443"},
		{"provider.example:443", []string{"2001:db8::1"}, "", "[2001:db8::1]:443"},
		{"192.0.2.99:443", nil, "", "192.0.2.99:443"},
	} {
		t.Run(tc.addr+" "+strings.Join(tc.ips, ","), func(t *testing.T) {
			resolve := func(context.Context, string) ([]net.IP, error) {
				if tc.ips == nil {
					t.Fatal("an IP literal must not be resolved")
				}
				var ips []net.IP
				for _, ip := range tc.ips {
					ips = append(ips, net.ParseIP(ip))
				}
				return ips, nil
			}
			var dialed []string
			audit := &memAudit{}
			g := &gateway.EgressGuard{Resolve: resolve, Audit: audit, Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
				dialed = append(dialed, addr)
				a, b := net.Pipe()
				a.Close()
				return b, nil
			}}
			_, err := g.DialContext(context.Background(), "tcp", tc.addr)
			if tc.rule == "" {
				if err != nil || !slices.Equal(dialed, []string{tc.wantDial}) || len(audit.rows) != 0 {
					t.Fatalf("dial = %v, dialed %v, audit %+v; want %s dialed alone", err, dialed, audit.rows, tc.wantDial)
				}
				return
			}
			if err == nil || len(dialed) > 0 {
				t.Fatalf("dial = %v, dialed %v; want the refusal before any dial", err, dialed)
			}
			host, _, _ := net.SplitHostPort(tc.addr)
			if len(audit.rows) != 1 || audit.rows[0].Decision != gateway.RefusedEgress {
				t.Fatalf("audit = %+v, want one %s row", audit.rows, gateway.RefusedEgress)
			}
			for _, text := range []string{err.Error(), audit.rows[0].Reason} {
				for _, want := range []string{host, tc.rule} {
					if !strings.Contains(text, want) {
						t.Fatalf("refusal %q does not name %q", text, want)
					}
				}
			}
		})
	}
}

// The client the guard builds checks every connection it makes, a loopback one included.
func TestEgressGuardClientChecksItsConnections(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)
	client := (&gateway.EgressGuard{}).Client(time.Second)
	_, err := client.Get(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "loopback") || !strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("a client of the guard connected to %s: %v", srv.URL, err)
	}
}
