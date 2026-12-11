package signoztest_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
)

func client(s *signoztest.Server) *factoryd.SigNoz {
	return &factoryd.SigNoz{BaseURL: s.URL, Email: s.Email, Password: s.Password}
}

func TestTheClientLogsInOnceAndListsTheFiringAlerts(t *testing.T) {
	s := signoztest.New(t)
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	s.SetAlerts(signoztest.Alert{Labels: map[string]string{"alertname": "5xx"}, StartsAt: at, Fingerprint: "fp1"},
		signoztest.Alert{Labels: map[string]string{"alertname": "silenced"}, StartsAt: at, Fingerprint: "fp2", State: "suppressed"})
	c := client(s)
	for range 2 {
		got, err := c.FiringAlerts(t.Context())
		if err != nil || len(got) != 2 || got[0].Labels["alertname"] != "5xx" || got[0].Fingerprint != "fp1" || !got[0].StartsAt.Equal(at) ||
			got[0].Status.State != "active" || got[1].Fingerprint != "fp2" || got[1].Status.State != "suppressed" {
			t.Fatalf("FiringAlerts = %+v, %v", got, err)
		}
	}
	if s.Logins() != 1 {
		t.Fatalf("logins = %d, want 1", s.Logins())
	}
}

func TestAnExpiredSessionLogsInAgain(t *testing.T) {
	s := signoztest.New(t)
	c := client(s)
	if _, err := c.FiringAlerts(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.Expire()
	if _, err := c.FiringAlerts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.Logins() != 2 {
		t.Fatalf("logins = %d, want 2", s.Logins())
	}
}

func TestAWrongPasswordGetsNoSession(t *testing.T) {
	s := signoztest.New(t)
	c := client(s)
	c.Password = "wrong"
	if _, err := c.FiringAlerts(t.Context()); err == nil {
		t.Fatal("a wrong password listed the alerts")
	}
	if s.Logins() != 0 {
		t.Fatalf("logins = %d, want 0", s.Logins())
	}
}

func TestErrorSpansAreTheServicesOwn(t *testing.T) {
	s := signoztest.New(t)
	s.SetSpans("api", signoztest.Spans{Name: "GET /a", Status: "boom", Count: 2}, signoztest.Spans{Name: "GET /b", Status: "", Count: 5})
	s.SetSpans("web", signoztest.Spans{Name: "GET /", Status: "x", Count: 9})
	now := time.Now()
	got, err := client(s).ErrorSpans(t.Context(), "api", now.Add(-time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	want := []factoryd.ErrorSpans{{Name: "GET /b", Count: 5}, {Name: "GET /a", Status: "boom", Count: 2}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("ErrorSpans = %+v, want %+v", got, want)
	}
}

func TestKernelLinesAreTheWindowsAndTheFilterIsSent(t *testing.T) {
	s := signoztest.New(t)
	uid := "91adbc7d-6406-4a24-ac91-c1979b028d36"
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	kill := `[talos] Sending SIGKILL to cgroup {"component": "controller-runtime", "cgroup": "/sys/fs/cgroup/kubepods/burstable/pod` + uid + `"}`
	s.AddLogs(signoztest.LogRow{Timestamp: at, Body: kill, Node: "n1", Seq: 7},
		signoztest.LogRow{Timestamp: at.Add(2 * time.Hour), Body: kill, Node: "n1", Seq: 9})
	got, err := client(s).KernelLines(t.Context(), at.Add(-time.Minute), at.Add(time.Minute), uid)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Node != "n1" || !got[0].At.Equal(at) {
		t.Fatalf("KernelLines = %+v, want the one line inside the window", got)
	}
	reqs := s.Requests()
	last := reqs[len(reqs)-1]
	if last.Path != "/api/v5/query_range" || last.Auth != "Bearer jwt-1" || !strings.Contains(string(last.Body), "body CONTAINS '"+uid+"'") {
		t.Fatalf("last request = %s %s %s", last.Path, last.Auth, last.Body)
	}
}

func TestAFaultAnswersOneRequest(t *testing.T) {
	s := signoztest.New(t)
	c := client(s)
	s.Fail(nil, nil, signoztest.Status(http.StatusBadGateway, "down"))
	if _, err := c.FiringAlerts(t.Context()); err == nil {
		t.Fatal("a 502 listed the alerts")
	}
	if _, err := c.FiringAlerts(t.Context()); err != nil {
		t.Fatalf("after the fault: %v", err)
	}
}
